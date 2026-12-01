package keycloak

import (
	"context"
	"fmt"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	ctrlreconcile "sigs.k8s.io/controller-runtime/pkg/reconcile"

	keycloakv1alpha1 "go.holos.run/controller/api/keycloak/v1alpha1"
	ctrlshared "go.holos.run/controller/internal/controller/shared"
	"go.holos.run/controller/internal/keycloak"
	"go.holos.run/controller/internal/referencegrant"
)

const (
	groupAttributeFinalizer = "groupattribute.keycloak.holos.run/finalizer"
	groupAttributeKind      = "GroupAttribute"

	// groupAttributeResync is shorter than the hour the other Keycloak
	// reconcilers use. Keycloak's PUT /groups/{id} replaces the whole attribute
	// map and has no ETag, so any writer that reads a group, changes it and
	// writes it back (the Group reconciler setting its owner marker, an admin
	// in the console, another tool) can drop a value this CR added. The resync
	// puts such a value back within minutes, for one GET per GroupAttribute.
	groupAttributeResync = 5 * time.Minute
)

// GroupAttributeClient is the seam the GroupAttribute reconciler drives
// Keycloak through. The concrete *keycloak.Client satisfies it; tests inject
// the package fake.
type GroupAttributeClient interface {
	GetGroupByPath(ctx context.Context, path string) (*keycloak.Group, error)
	AddGroupAttributeValue(ctx context.Context, groupID, key, value string) (bool, error)
	RemoveGroupAttributeValue(ctx context.Context, groupID, key, value string) (bool, error)
}

type GroupAttributeClientFactory func(cred *keycloakCredential, url, realm string, caBundle []byte) GroupAttributeClient

func NewGroupAttributeClient(cred *keycloakCredential, url, realm string, caBundle []byte) GroupAttributeClient {
	return newClient(cred, url, realm, caBundle)
}

var _ GroupAttributeClient = (*keycloak.Client)(nil)

// GroupAttributeReconciler reconciles one GroupAttribute CR into one value of
// one attribute key on a referenced Group's Keycloak group. It reads the group,
// adds the value when it is missing and writes the group back in one reconcile,
// keeping every other attribute, the holos.run/owner-uid marker included. It
// runs one worker, so two GroupAttributes on the same group never race each
// other's read and write; a periodic resync puts back a value another writer
// dropped.
type GroupAttributeReconciler struct {
	client.Client
	APIReader client.Reader
	Recorder  record.EventRecorder
	Namespace string
	NewClient GroupAttributeClientFactory
}

func (r *GroupAttributeReconciler) Reconcile(ctx context.Context, req ctrl.Request) (result ctrl.Result, retErr error) {
	logger := log.FromContext(ctx)
	defer func() { recordReconcile(kindGroupAttribute, retErr) }()

	// Read the resource from the API server, not the cache: a cached copy can
	// lag the status the previous reconcile wrote.
	attr := &keycloakv1alpha1.GroupAttribute{}
	if err := r.APIReader.Get(ctx, req.NamespacedName, attr); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if !attr.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, logger, attr)
	}

	if controllerutil.AddFinalizer(attr, groupAttributeFinalizer) {
		if err := r.Update(ctx, attr); err != nil {
			return ctrl.Result{}, fmt.Errorf("adding finalizer: %w", err)
		}
		return ctrl.Result{RequeueAfter: requeueImmediately}, nil
	}

	return r.reconcileNormal(ctx, logger, attr)
}

func (r *GroupAttributeReconciler) reconcileNormal(ctx context.Context, logger logr.Logger, attr *keycloakv1alpha1.GroupAttribute) (ctrl.Result, error) {
	instance, result, err := r.resolveInstance(ctx, attr)
	if instance == nil || err != nil {
		return result, err
	}

	group, result, err := r.resolveGroup(ctx, attr)
	if group == nil || err != nil {
		return result, err
	}
	if !sameInstanceRef(attr.Namespace, attr.Spec.InstanceRef, group.Namespace, group.Spec.InstanceRef) {
		message := fmt.Sprintf("groupAttribute instanceRef does not match referenced Group %s/%s instanceRef", group.Namespace, group.Name)
		return r.reject(ctx, attr, ReasonInstanceMismatch, message)
	}

	cred, err := resolveCredential(ctx, r.APIReader, r.Namespace, instance.Spec.CredentialsSecretRef)
	if err != nil {
		return r.handleCredentialError(ctx, attr, err)
	}
	if err := keycloak.ValidateCABundle(instance.Spec.CABundle); err != nil {
		return r.fail(ctx, attr, err, false)
	}

	kc := r.NewClient(cred, instance.Spec.URL, instance.Spec.Realm, instance.Spec.CABundle)
	remoteGroup, err := kc.GetGroupByPath(ctx, group.Spec.Path)
	recordKeycloakAPI(opGetGroupByPath, err)
	if err != nil {
		return r.fail(ctx, attr, fmt.Errorf("resolving Keycloak group %q: %w", group.Spec.Path, err), false)
	}
	// Write only to the group the Group CR owns. A group at the path with a
	// different UUID is a replacement the Group reconciler has not claimed (it
	// reports Conflict), so wait rather than write to a foreign group.
	if group.Status.GroupID != "" && remoteGroup.ID != group.Status.GroupID {
		message := fmt.Sprintf("Keycloak group at %q has ID %q, not the ID %q referenced Group %s/%s recorded; waiting for the Group to reconcile it",
			group.Spec.Path, remoteGroup.ID, group.Status.GroupID, group.Namespace, group.Name)
		return r.notReady(ctx, attr, ReasonGroupNotReady, message)
	}

	key, value := attr.Spec.Key, attr.Spec.Value
	status := &attr.Status
	sameGroup := status.GroupID == remoteGroup.ID
	statusChanged := false
	mutated := false

	// A changed spec.key or spec.value moves this CR's value: remove the one
	// it last ensured on this group, unless a peer still declares it. A value
	// recorded on a different (replaced) group is left alone.
	if status.ManagedKey != "" && (status.ManagedKey != key || status.ManagedValue != value) {
		if sameGroup && !r.peerStillDesires(ctx, attr, status.ManagedKey, status.ManagedValue) {
			removed, rmErr := kc.RemoveGroupAttributeValue(ctx, remoteGroup.ID, status.ManagedKey, status.ManagedValue)
			recordKeycloakAPI(opRemoveGroupAttributeValue, ignoreNotFound(rmErr))
			if rmErr != nil && !keycloak.IsNotFound(rmErr) {
				return r.fail(ctx, attr, fmt.Errorf("removing previous value of attribute %q from Keycloak group %q: %w", status.ManagedKey, group.Spec.Path, rmErr), false)
			}
			mutated = removed
		}
		status.ManagedKey, status.ManagedValue = "", ""
		statusChanged = true
	}

	healedDrift := sameGroup && status.ManagedKey == key && status.ManagedValue == value
	added, err := kc.AddGroupAttributeValue(ctx, remoteGroup.ID, key, value)
	recordKeycloakAPI(opAddGroupAttributeValue, err)
	if err != nil {
		if mutated {
			r.stampMutation(attr, false)
		}
		return r.fail(ctx, attr, fmt.Errorf("adding value to attribute %q of Keycloak group %q: %w", key, group.Spec.Path, err), statusChanged || mutated)
	}
	mutated = mutated || added
	if mutated {
		r.stampMutation(attr, added && healedDrift)
	}
	status.GroupID = remoteGroup.ID
	status.ManagedKey, status.ManagedValue = key, value
	now := metav1.Now()
	status.LastValidatedTime = &now

	message := fmt.Sprintf("reconciled Keycloak group attribute %q on %s", key, group.Spec.Path)
	// Persist lastValidatedTime on every successful validation.
	return r.succeed(ctx, logger, attr, ReasonReconciled, message, true)
}

func (r *GroupAttributeReconciler) reconcileDelete(ctx context.Context, logger logr.Logger, attr *keycloakv1alpha1.GroupAttribute) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(attr, groupAttributeFinalizer) {
		return ctrl.Result{}, nil
	}
	if attr.Spec.DeletionPolicy == keycloakv1alpha1.DeletionPolicyOrphan {
		r.Recorder.Event(attr, corev1.EventTypeNormal, ReasonReleased,
			fmt.Sprintf("orphaned GroupAttribute %s/%s (deletionPolicy Orphan; value left in Keycloak)", attr.Namespace, attr.Name))
		logger.Info("orphaned GroupAttribute", "namespace", attr.Namespace, "name", attr.Name)
		return r.removeFinalizer(ctx, attr)
	}
	status := attr.Status
	if status.GroupID == "" || status.ManagedKey == "" || status.ManagedValue == "" {
		return r.removeFinalizer(ctx, attr)
	}
	if r.peerStillDesires(ctx, attr, status.ManagedKey, status.ManagedValue) {
		return r.removeFinalizer(ctx, attr)
	}

	// The Group CR is not needed here: the value is removed from the group
	// recorded in status, so deleting the Group first does not block this.
	instance, result, err := r.resolveInstance(ctx, attr)
	if instance == nil {
		return result, err
	}
	cred, err := resolveCredential(ctx, r.APIReader, r.Namespace, instance.Spec.CredentialsSecretRef)
	if err != nil {
		return r.handleCredentialError(ctx, attr, err)
	}
	if err := keycloak.ValidateCABundle(instance.Spec.CABundle); err != nil {
		r.Recorder.Event(attr, corev1.EventTypeWarning, ReasonKeycloakError, err.Error())
		return ctrl.Result{}, err
	}

	kc := r.NewClient(cred, instance.Spec.URL, instance.Spec.Realm, instance.Spec.CABundle)
	_, rmErr := kc.RemoveGroupAttributeValue(ctx, status.GroupID, status.ManagedKey, status.ManagedValue)
	recordKeycloakAPI(opRemoveGroupAttributeValue, ignoreNotFound(rmErr))
	// A missing group holds no value: removal is done.
	if rmErr != nil && !keycloak.IsNotFound(rmErr) {
		return ctrl.Result{}, fmt.Errorf("removing value of attribute %q from Keycloak group %q during finalization: %w", status.ManagedKey, status.GroupID, rmErr)
	}

	r.Recorder.Event(attr, corev1.EventTypeNormal, ReasonReleased,
		fmt.Sprintf("released GroupAttribute %s/%s", attr.Namespace, attr.Name))
	logger.Info("released GroupAttribute", "namespace", attr.Namespace, "name", attr.Name)
	return r.removeFinalizer(ctx, attr)
}

func (r *GroupAttributeReconciler) resolveInstance(ctx context.Context, attr *keycloakv1alpha1.GroupAttribute) (*keycloakv1alpha1.Instance, ctrl.Result, error) {
	ref := attr.Spec.InstanceRef
	instanceNamespace := defaultedInstanceNamespace(attr.Namespace, ref)

	if instanceNamespace != attr.Namespace {
		allowed, err := referencegrant.Allowed(ctx, r.Client,
			referencegrant.FromRef{Group: keycloakv1alpha1.GroupVersion.Group, Kind: groupAttributeKind, Namespace: attr.Namespace},
			referencegrant.ToRef{Group: keycloakv1alpha1.GroupVersion.Group, Kind: "Instance", Namespace: instanceNamespace, Name: ref.Name},
		)
		if err != nil {
			return nil, ctrl.Result{}, fmt.Errorf("checking ReferenceGrant for Instance %s/%s: %w", instanceNamespace, ref.Name, err)
		}
		if !allowed {
			message := fmt.Sprintf("cross-namespace reference to Instance %s/%s is not authorized by a security.holos.run ReferenceGrant", instanceNamespace, ref.Name)
			result, rerr := r.notReady(ctx, attr, ReasonReferenceNotGranted, message)
			return nil, result, rerr
		}
	}

	instance := &keycloakv1alpha1.Instance{}
	key := types.NamespacedName{Namespace: instanceNamespace, Name: ref.Name}
	if err := r.Get(ctx, key, instance); err != nil {
		if apierrors.IsNotFound(err) {
			message := fmt.Sprintf("referenced Instance %s/%s does not exist", instanceNamespace, ref.Name)
			result, rerr := r.notReady(ctx, attr, ReasonInstanceNotReady, message)
			return nil, result, rerr
		}
		return nil, ctrl.Result{}, fmt.Errorf("resolving Instance %s/%s: %w", instanceNamespace, ref.Name, err)
	}
	if !instanceReady(instance) {
		message := fmt.Sprintf("referenced Instance %s/%s is not Ready", instanceNamespace, ref.Name)
		result, rerr := r.notReady(ctx, attr, ReasonInstanceNotReady, message)
		return nil, result, rerr
	}
	return instance, ctrl.Result{}, nil
}

func (r *GroupAttributeReconciler) resolveGroup(ctx context.Context, attr *keycloakv1alpha1.GroupAttribute) (*keycloakv1alpha1.Group, ctrl.Result, error) {
	groupNS := defaultedGroupNamespace(attr.Namespace, attr.Spec.GroupRef)
	name := attr.Spec.GroupRef.Name
	if groupNS != attr.Namespace {
		allowed, err := referencegrant.Allowed(ctx, r.Client,
			referencegrant.FromRef{Group: keycloakv1alpha1.GroupVersion.Group, Kind: groupAttributeKind, Namespace: attr.Namespace},
			referencegrant.ToRef{Group: keycloakv1alpha1.GroupVersion.Group, Kind: "Group", Namespace: groupNS, Name: name},
		)
		if err != nil {
			return nil, ctrl.Result{}, fmt.Errorf("checking ReferenceGrant for Group %s/%s: %w", groupNS, name, err)
		}
		if !allowed {
			message := fmt.Sprintf("cross-namespace reference to Group %s/%s is not authorized by a security.holos.run ReferenceGrant", groupNS, name)
			result, rerr := r.notReady(ctx, attr, ReasonReferenceNotGranted, message)
			return nil, result, rerr
		}
	}

	group := &keycloakv1alpha1.Group{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: groupNS, Name: name}, group); err != nil {
		if apierrors.IsNotFound(err) {
			message := fmt.Sprintf("referenced Group %s/%s does not exist", groupNS, name)
			result, rerr := r.notReady(ctx, attr, ReasonGroupNotReady, message)
			return nil, result, rerr
		}
		return nil, ctrl.Result{}, fmt.Errorf("resolving Group %s/%s: %w", groupNS, name, err)
	}
	if !groupReady(group) {
		message := fmt.Sprintf("referenced Group %s/%s is not Ready", groupNS, name)
		result, rerr := r.notReady(ctx, attr, ReasonGroupNotReady, message)
		return nil, result, rerr
	}
	return group, ctrl.Result{}, nil
}

// peerStillDesires reports whether another live, authorized GroupAttribute on
// the same instance and group declares key=value, so this CR must not remove
// it. A failed list errs toward keeping the value.
func (r *GroupAttributeReconciler) peerStillDesires(ctx context.Context, attr *keycloakv1alpha1.GroupAttribute, key, value string) bool {
	var list keycloakv1alpha1.GroupAttributeList
	if err := r.List(ctx, &list); err != nil {
		log.FromContext(ctx).Error(err, "listing peer GroupAttributes before removing a value")
		return true
	}
	for i := range list.Items {
		peer := &list.Items[i]
		if peer.Namespace == attr.Namespace && peer.Name == attr.Name {
			continue
		}
		if !peer.DeletionTimestamp.IsZero() {
			continue
		}
		if peer.Spec.Key != key || peer.Spec.Value != value {
			continue
		}
		if !sameInstanceRef(attr.Namespace, attr.Spec.InstanceRef, peer.Namespace, peer.Spec.InstanceRef) ||
			defaultedGroupRef(attr.Namespace, attr.Spec.GroupRef) != defaultedGroupRef(peer.Namespace, peer.Spec.GroupRef) {
			continue
		}
		if !r.referencesAuthorized(ctx, peer) {
			continue
		}
		return true
	}
	return false
}

func (r *GroupAttributeReconciler) referencesAuthorized(ctx context.Context, attr *keycloakv1alpha1.GroupAttribute) bool {
	if !r.referenceAuthorized(ctx, attr.Namespace, "Instance", defaultedInstanceNamespace(attr.Namespace, attr.Spec.InstanceRef), attr.Spec.InstanceRef.Name) {
		return false
	}
	return r.referenceAuthorized(ctx, attr.Namespace, "Group", defaultedGroupNamespace(attr.Namespace, attr.Spec.GroupRef), attr.Spec.GroupRef.Name)
}

func (r *GroupAttributeReconciler) referenceAuthorized(ctx context.Context, fromNamespace, toKind, toNamespace, toName string) bool {
	if toNamespace == fromNamespace {
		return true
	}
	allowed, err := referencegrant.Allowed(ctx, r.Client,
		referencegrant.FromRef{Group: keycloakv1alpha1.GroupVersion.Group, Kind: groupAttributeKind, Namespace: fromNamespace},
		referencegrant.ToRef{Group: keycloakv1alpha1.GroupVersion.Group, Kind: toKind, Namespace: toNamespace, Name: toName},
	)
	if err != nil {
		log.FromContext(ctx).Error(err, "checking peer GroupAttribute ReferenceGrant", "fromNamespace", fromNamespace, "toKind", toKind, "toNamespace", toNamespace, "toName", toName)
		return false
	}
	return allowed
}

func (r *GroupAttributeReconciler) stampMutation(attr *keycloakv1alpha1.GroupAttribute, healedDrift bool) {
	ready := ctrlshared.GenerationReady(attr.Status.Conditions, ConditionReady, attr.Generation)
	now, reason, drift := ctrlshared.MutationStamp(attr.Status.ObservedGeneration, attr.Generation, ready, healedDrift)
	attr.Status.LastMutatedTime = &now
	attr.Status.LastMutationReason = keycloakv1alpha1.MutationReason(reason)
	if drift {
		attr.Status.LastDriftTime = &now
	}
}

func (r *GroupAttributeReconciler) succeed(ctx context.Context, logger logr.Logger, attr *keycloakv1alpha1.GroupAttribute, reason, message string, extraChanged bool) (ctrl.Result, error) {
	transitioned := markReady(&attr.Status.Conditions, reason, message, attr.Generation)
	changed := transitioned || extraChanged || attr.Status.ObservedGeneration != attr.Generation
	if !changed {
		return ctrl.Result{RequeueAfter: groupAttributeResync}, nil
	}
	if transitioned {
		r.Recorder.Event(attr, corev1.EventTypeNormal, reason, message)
		logger.Info("reconciled GroupAttribute", "namespace", attr.Namespace, "name", attr.Name, "reason", reason)
	}
	if err := r.updateStatus(ctx, attr); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: groupAttributeResync}, nil
}

func (r *GroupAttributeReconciler) notReady(ctx context.Context, attr *keycloakv1alpha1.GroupAttribute, reason, message string) (ctrl.Result, error) {
	if changed := markNotReady(&attr.Status.Conditions, reason, message, attr.Generation); changed {
		r.Recorder.Event(attr, corev1.EventTypeWarning, reason, message)
		if err := r.updateStatus(ctx, attr); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{RequeueAfter: requeueDependency}, nil
}

func (r *GroupAttributeReconciler) reject(ctx context.Context, attr *keycloakv1alpha1.GroupAttribute, reason, message string) (ctrl.Result, error) {
	if changed := markNotReady(&attr.Status.Conditions, reason, message, attr.Generation); changed || attr.Status.ObservedGeneration != attr.Generation {
		r.Recorder.Event(attr, corev1.EventTypeWarning, reason, message)
		if err := r.updateStatus(ctx, attr); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{}, nil
}

func (r *GroupAttributeReconciler) handleCredentialError(ctx context.Context, attr *keycloakv1alpha1.GroupAttribute, err error) (ctrl.Result, error) {
	if !isMissingCredential(err) {
		return ctrl.Result{}, err
	}
	if changed := markNotReady(&attr.Status.Conditions, ReasonCredentialsNotFound, err.Error(), attr.Generation); changed {
		r.Recorder.Event(attr, corev1.EventTypeWarning, ReasonCredentialsNotFound, err.Error())
		if statusErr := r.updateStatus(ctx, attr); statusErr != nil {
			return ctrl.Result{}, statusErr
		}
	}
	return ctrl.Result{}, err
}

func (r *GroupAttributeReconciler) fail(ctx context.Context, attr *keycloakv1alpha1.GroupAttribute, err error, extraChanged bool) (ctrl.Result, error) {
	changed := markNotReady(&attr.Status.Conditions, ReasonKeycloakError, err.Error(), attr.Generation)
	if changed || extraChanged {
		if changed {
			r.Recorder.Event(attr, corev1.EventTypeWarning, ReasonKeycloakError, err.Error())
		}
		if statusErr := r.updateStatus(ctx, attr); statusErr != nil {
			log.FromContext(ctx).Error(statusErr, "updating status after Keycloak error")
		}
	}
	return ctrl.Result{}, err
}

func (r *GroupAttributeReconciler) removeFinalizer(ctx context.Context, attr *keycloakv1alpha1.GroupAttribute) (ctrl.Result, error) {
	controllerutil.RemoveFinalizer(attr, groupAttributeFinalizer)
	if err := r.Update(ctx, attr); err != nil {
		return ctrl.Result{}, fmt.Errorf("removing finalizer: %w", err)
	}
	return ctrl.Result{}, nil
}

func (r *GroupAttributeReconciler) updateStatus(ctx context.Context, attr *keycloakv1alpha1.GroupAttribute) error {
	base := attr.DeepCopy()
	attr.Status.ObservedGeneration = attr.Generation
	return ctrlshared.PatchStatusFrom(ctx, r.APIReader, r.Client, base, attr, groupAttributeKind)
}

// SetupWithManager registers the reconciler with one worker: Keycloak's group
// update replaces the whole attribute map, so two concurrent reconciles of
// GroupAttributes on the same group would each drop the other's value.
func (r *GroupAttributeReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if r.APIReader == nil {
		r.APIReader = mgr.GetAPIReader()
	}
	if r.Recorder == nil {
		r.Recorder = mgr.GetEventRecorderFor("groupattribute-controller")
	}
	if r.Namespace == "" {
		r.Namespace = controllerNamespace()
	}
	if r.NewClient == nil {
		r.NewClient = NewGroupAttributeClient
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&keycloakv1alpha1.GroupAttribute{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Watches(&keycloakv1alpha1.Instance{}, handler.EnqueueRequestsFromMapFunc(r.attributesForInstance)).
		Watches(&keycloakv1alpha1.Group{}, handler.EnqueueRequestsFromMapFunc(r.attributesForGroup)).
		WithOptions(controller.Options{MaxConcurrentReconciles: 1}).
		Complete(r)
}

func (r *GroupAttributeReconciler) attributesForInstance(ctx context.Context, obj client.Object) []ctrlreconcile.Request {
	instance, ok := obj.(*keycloakv1alpha1.Instance)
	if !ok {
		return nil
	}
	return r.attributesMatching(ctx, func(a *keycloakv1alpha1.GroupAttribute) bool {
		return a.Spec.InstanceRef.Name == instance.Name && defaultedInstanceNamespace(a.Namespace, a.Spec.InstanceRef) == instance.Namespace
	})
}

func (r *GroupAttributeReconciler) attributesForGroup(ctx context.Context, obj client.Object) []ctrlreconcile.Request {
	group, ok := obj.(*keycloakv1alpha1.Group)
	if !ok {
		return nil
	}
	return r.attributesMatching(ctx, func(a *keycloakv1alpha1.GroupAttribute) bool {
		return a.Spec.GroupRef.Name == group.Name && defaultedGroupNamespace(a.Namespace, a.Spec.GroupRef) == group.Namespace
	})
}

func (r *GroupAttributeReconciler) attributesMatching(ctx context.Context, match func(*keycloakv1alpha1.GroupAttribute) bool) []ctrlreconcile.Request {
	var list keycloakv1alpha1.GroupAttributeList
	if err := r.List(ctx, &list); err != nil {
		log.FromContext(ctx).Error(err, "listing GroupAttributes to map a change")
		return nil
	}
	var requests []ctrlreconcile.Request
	for i := range list.Items {
		a := &list.Items[i]
		if match(a) {
			requests = append(requests, ctrlreconcile.Request{NamespacedName: types.NamespacedName{Namespace: a.Namespace, Name: a.Name}})
		}
	}
	return requests
}
