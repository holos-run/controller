// Package substrate holds the reconciler of the substrate.holos.run API group:
// the Atespace reconciler, which makes, heals and deletes an atespace and its
// access policy through Agent Substrate's gRPC Control service.
package substrate

import (
	"context"
	"errors"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	substratev1alpha1 "go.holos.run/controller/api/substrate/v1alpha1"
	ctrlshared "go.holos.run/controller/internal/controller/shared"
	"go.holos.run/controller/internal/substrate"
	ateapi "go.holos.run/controller/internal/substrate/ateapi/v1"
)

// The Atespace reconciler's rights on its own kind. They are cluster-wide like
// every holos.run kind's, but the manager's cache holds Atespaces of the one
// served namespace only (CacheByObject), so an Atespace elsewhere is never
// seen. The right to call Substrate as its global owner is not here: it is
// create on serviceaccounts/token for ate-client alone, which the deployment
// grants with a Role in the served namespace (ServiceAccountTokenSource).
//
// +kubebuilder:rbac:groups=substrate.holos.run,resources=atespaces,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=substrate.holos.run,resources=atespaces/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=substrate.holos.run,resources=atespaces/finalizers,verbs=update

// atespaceFinalizer holds an Atespace until its deletion policy has run.
const atespaceFinalizer = "atespace.substrate.holos.run/finalizer"

// accessPolicyName is the name of every atespace's one access policy.
const accessPolicyName = "default"

const (
	// requeueImmediately re-enqueues right after adding the finalizer.
	requeueImmediately = time.Millisecond
	// requeueDeleting is how long to wait for Substrate to finish removing an
	// atespace's actors before DeleteAtespace is tried again.
	requeueDeleting = 5 * time.Second
	// resync is the steady-state check of a Ready atespace, which puts back a
	// policy changed through the API, or an atespace deleted there.
	resync = 10 * time.Minute
	// listPageSize is the page size of the List calls the finalizer makes.
	listPageSize = 100
)

// Control is the part of Substrate's API the reconciler calls, with Close.
type Control interface {
	ateapi.ControlClient
	Close() error
}

// AtespaceReconciler reconciles a substrate.holos.run Atespace: it creates the
// atespace in Substrate, or adopts one that exists, then creates its access
// policy or heals the bindings the spec names, and on deletion runs the
// deletion policy.
type AtespaceReconciler struct {
	client.Client
	// Recorder emits an Event on each condition transition.
	Recorder record.EventRecorder
	// Namespace is the one namespace whose Atespaces are served. An Atespace
	// in any other is ignored.
	Namespace string
	// Tokens is the credential for Substrate's API. The reconciler asks for a
	// token before it connects, so a missing credential is reported as such.
	Tokens substrate.TokenSource
	// Connect opens a connection to Substrate's API.
	Connect func(ctx context.Context) (Control, error)
	// APIReader is the manager's non-caching reader. The reconciler reads its
	// Atespace through it, and through it re-reads it before a status write,
	// so a reconcile never decides ownership from a copy older than the
	// previous reconcile's status write, which recorded the atespace's uid.
	// Nil reads through Client.
	APIReader client.Reader
}

// reader is APIReader, or Client where none is set.
func (r *AtespaceReconciler) reader() client.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
}

// conflictError is an existing atespace this resource may not take: it has
// not recorded it as its own, and spec.adopt is not set.
type conflictError struct{ message string }

func (e *conflictError) Error() string { return e.message }

// CacheByObject restricts the manager's Atespace informer to namespace, so
// the API server sends no Atespace of any other namespace.
func CacheByObject(namespace string) cache.ByObject {
	return cache.ByObject{Namespaces: map[string]cache.Config{namespace: {}}}
}

// Reconcile drives one Atespace.
func (r *AtespaceReconciler) Reconcile(ctx context.Context, req ctrl.Request) (result ctrl.Result, retErr error) {
	defer func() { ctrlshared.RecordReconcile("substrate", "atespace", retErr) }()

	if req.Namespace != r.Namespace {
		log.FromContext(ctx).Info("ignoring an Atespace outside the served namespace", "served", r.Namespace)
		return ctrl.Result{}, nil
	}

	obj := &substratev1alpha1.Atespace{}
	if err := r.reader().Get(ctx, req.NamespacedName, obj); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if !obj.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, obj)
	}

	if controllerutil.AddFinalizer(obj, atespaceFinalizer) {
		if err := r.Update(ctx, obj); err != nil {
			return ctrl.Result{}, fmt.Errorf("adding finalizer: %w", err)
		}
		return ctrl.Result{RequeueAfter: requeueImmediately}, nil
	}

	api, err := r.connect(ctx)
	if err != nil {
		return r.fail(ctx, obj, err, nil)
	}
	defer func() { _ = api.Close() }()

	before := obj.DeepCopy()
	var m mutation
	reason, err := r.ensureAtespace(ctx, api, obj, &m)
	var cerr *conflictError
	if errors.As(err, &cerr) {
		return r.conflict(ctx, obj, cerr)
	}
	if err != nil {
		return r.fail(ctx, obj, err, &m)
	}
	if err := r.ensurePolicy(ctx, api, obj, &m); err != nil {
		return r.fail(ctx, obj, err, &m)
	}

	now := metav1.Now()
	obj.Status.LastValidatedTime = &now
	r.stamp(before, obj, &m)
	if !m.any && reason != substratev1alpha1.ReasonCreated {
		reason = substratev1alpha1.ReasonReconciled
	}
	message := fmt.Sprintf("atespace %q and its access policy match the spec", obj.Name)
	markConditions(obj, metav1.ConditionTrue, metav1.ConditionTrue, reason, message)
	if err := r.writeStatus(ctx, before, obj, corev1.EventTypeNormal, reason, message); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: resync}, nil
}

// mutation records what the reconcile changed in Substrate, for the status
// stamp.
type mutation struct {
	any   bool
	drift bool
}

// connect gets a token, so a missing credential is reported as one, then opens
// the connection.
func (r *AtespaceReconciler) connect(ctx context.Context) (Control, error) {
	if _, err := r.Tokens.Token(ctx); err != nil {
		return nil, err
	}
	api, err := r.Connect(ctx)
	if err != nil {
		return nil, fmt.Errorf("connecting to Substrate's API: %w", err)
	}
	return api, nil
}

// ensureAtespace creates the atespace, or, where it exists, keeps the one this
// resource recorded (status.uid) or adopts another where spec.adopt is set,
// and records its uid and whether this resource created it. An existing
// atespace that is neither recorded nor to be adopted is a conflictError.
func (r *AtespaceReconciler) ensureAtespace(ctx context.Context, api Control, obj *substratev1alpha1.Atespace, m *mutation) (string, error) {
	created, err := api.CreateAtespace(ctx, &ateapi.CreateAtespaceRequest{
		Atespace: &ateapi.Atespace{Metadata: &ateapi.ResourceMetadata{Name: obj.Name}},
	})
	switch {
	case err == nil:
		// An atespace this resource had already recorded is gone from
		// Substrate and made again: that is drift put back.
		m.any = true
		m.drift = m.drift || obj.Status.UID != ""
		obj.Status.UID = created.GetMetadata().GetUid()
		// Ownership is recorded once. An adopted atespace deleted in
		// Substrate and made again here stays adopted, so an omitted
		// deletionPolicy still orphans it rather than turning into Delete.
		if obj.Status.Created == nil {
			obj.Status.Created = ptr(true)
		}
		return substratev1alpha1.ReasonCreated, nil
	case substrate.IsAlreadyExists(err):
		got, err := api.GetAtespace(ctx, &ateapi.GetAtespaceRequest{Atespace: &ateapi.ObjectRef{Name: obj.Name}})
		if err != nil {
			return "", fmt.Errorf("reading atespace %q: %w", obj.Name, err)
		}
		uid := got.GetMetadata().GetUid()
		if obj.Status.UID != uid {
			// Not the atespace this resource recorded: another's, unless
			// spec.adopt takes it.
			if !obj.Spec.Adopt {
				if obj.Status.UID == "" {
					return "", &conflictError{fmt.Sprintf("atespace %q already exists in Substrate and was not created by this resource; set spec.adopt to take it over", obj.Name)}
				}
				return "", &conflictError{fmt.Sprintf("atespace %q in Substrate is not the one this resource recorded (uid %s, recorded %s); set spec.adopt to take it over", obj.Name, uid, obj.Status.UID)}
			}
			// Adopted, and never deleted by an omitted deletionPolicy.
			if obj.Status.UID != "" || obj.Status.Created == nil {
				obj.Status.Created = ptr(false)
			}
			obj.Status.UID = uid
		}
		if obj.Status.Created != nil && *obj.Status.Created {
			return substratev1alpha1.ReasonCreated, nil
		}
		return substratev1alpha1.ReasonAdopted, nil
	default:
		return "", fmt.Errorf("creating atespace %q: %w", obj.Name, err)
	}
}

// conflict records Accepted, Programmed and Ready False with the reason
// Conflict and does not requeue: a change to the spec, such as setting
// spec.adopt, reconciles again. Status keeps what it recorded before.
func (r *AtespaceReconciler) conflict(ctx context.Context, obj *substratev1alpha1.Atespace, cerr *conflictError) (ctrl.Result, error) {
	before := obj.DeepCopy()
	markConditions(obj, metav1.ConditionFalse, metav1.ConditionFalse, substratev1alpha1.ReasonConflict, cerr.message)
	if err := r.writeStatus(ctx, before, obj, corev1.EventTypeWarning, substratev1alpha1.ReasonConflict, cerr.message); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

// ensurePolicy creates the atespace's access policy, or heals the bindings
// the spec names in the one that exists, with its uid and version.
func (r *AtespaceReconciler) ensurePolicy(ctx context.Context, api Control, obj *substratev1alpha1.Atespace, m *mutation) error {
	desired := desiredBindings(obj.Spec)
	ref := &ateapi.ObjectRef{Name: obj.Name}
	policy, err := api.GetAtespaceAccessPolicy(ctx, &ateapi.GetAtespaceAccessPolicyRequest{Atespace: ref, Name: accessPolicyName})
	switch {
	case substrate.IsNotFound(err):
		if _, err := api.CreateAtespaceAccessPolicy(ctx, &ateapi.CreateAtespaceAccessPolicyRequest{
			Atespace: ref,
			AccessPolicy: &ateapi.AccessPolicy{
				Metadata: &ateapi.ResourceMetadata{Name: accessPolicyName},
				Bindings: toAPIBindings(desired),
			},
		}); err != nil {
			return fmt.Errorf("creating the access policy of atespace %q: %w", obj.Name, err)
		}
		m.any = true
		// A policy this resource had managed and that is gone was deleted
		// through the API.
		m.drift = m.drift || len(obj.Status.ManagedBindings) > 0
		// Every member of a policy the controller creates is its own.
		obj.Status.ManagedBindings = desired
	case err != nil:
		return fmt.Errorf("reading the access policy of atespace %q: %w", obj.Name, err)
	default:
		bindings, changed, managed := mergeBindings(policy.GetBindings(), desired, obj.Status.ManagedBindings)
		if changed {
			if _, err := api.UpdateAtespaceAccessPolicy(ctx, &ateapi.UpdateAtespaceAccessPolicyRequest{
				Atespace: ref,
				AccessPolicy: &ateapi.AccessPolicy{
					Metadata: &ateapi.ResourceMetadata{
						Name:    accessPolicyName,
						Uid:     policy.GetMetadata().GetUid(),
						Version: policy.GetMetadata().GetVersion(),
					},
					Bindings: bindings,
				},
			}); err != nil {
				return fmt.Errorf("updating the access policy of atespace %q: %w", obj.Name, err)
			}
			m.any = true
		}
		obj.Status.ManagedBindings = managed
	}
	return nil
}

// reconcileDelete runs the deletion policy and then removes the finalizer.
func (r *AtespaceReconciler) reconcileDelete(ctx context.Context, obj *substratev1alpha1.Atespace) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(obj, atespaceFinalizer) {
		return ctrl.Result{}, nil
	}
	if effectivePolicy(obj) == substratev1alpha1.DeletionPolicyDelete {
		done, err := r.deleteAtespace(ctx, obj)
		if err != nil {
			return r.fail(ctx, obj, err, nil)
		}
		if !done {
			before := obj.DeepCopy()
			message := fmt.Sprintf("waiting for Substrate to remove the actors and tags of atespace %q", obj.Name)
			markConditions(obj, metav1.ConditionTrue, metav1.ConditionFalse, substratev1alpha1.ReasonDeleting, message)
			if err := r.writeStatus(ctx, before, obj, corev1.EventTypeNormal, substratev1alpha1.ReasonDeleting, message); err != nil {
				return ctrl.Result{}, err
			}
			return ctrl.Result{RequeueAfter: requeueDeleting}, nil
		}
	}
	controllerutil.RemoveFinalizer(obj, atespaceFinalizer)
	if err := r.Update(ctx, obj); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	return ctrl.Result{}, nil
}

// effectivePolicy is the spec's deletion policy, or, where it is omitted,
// Delete for an atespace this resource created and Orphan for any other.
func effectivePolicy(obj *substratev1alpha1.Atespace) substratev1alpha1.DeletionPolicy {
	if obj.Spec.DeletionPolicy != "" {
		return obj.Spec.DeletionPolicy
	}
	if obj.Status.Created != nil && *obj.Status.Created {
		return substratev1alpha1.DeletionPolicyDelete
	}
	return substratev1alpha1.DeletionPolicyOrphan
}

// deleteAtespace deletes the atespace's actor templates first, which takes
// each one's golden actor and tag with it and stops the template reconciler
// making them again, then its actors, then its tags, then the atespace. It
// reports done when the atespace is gone, and not done while Substrate still
// holds an actor or a tag, as DeleteAtespace refuses then. An atespace whose
// uid is not the one recorded was made again by someone else, and is left.
func (r *AtespaceReconciler) deleteAtespace(ctx context.Context, obj *substratev1alpha1.Atespace) (bool, error) {
	api, err := r.connect(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = api.Close() }()

	name := obj.Name
	got, err := api.GetAtespace(ctx, &ateapi.GetAtespaceRequest{Atespace: &ateapi.ObjectRef{Name: name}})
	if substrate.IsNotFound(err) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading atespace %q: %w", name, err)
	}
	uid := got.GetMetadata().GetUid()
	if uid != obj.Status.UID {
		// Never recorded, as after a Conflict, or made again by someone
		// else: not this resource's to delete.
		log.FromContext(ctx).Info("leaving an atespace this resource did not record", "atespace", name, "uid", uid, "recorded", obj.Status.UID)
		return true, nil
	}

	if err := eachPage(func(token string) (string, error) {
		resp, err := api.ListActorTemplates(ctx, &ateapi.ListActorTemplatesRequest{Atespace: name, Options: listOptions(token)})
		if err != nil {
			return "", fmt.Errorf("listing the actor templates of atespace %q: %w", name, err)
		}
		for _, t := range resp.GetActorTemplates() {
			ref := &ateapi.ObjectRef{Atespace: name, Name: t.GetMetadata().GetName()}
			if _, err := api.DeleteActorTemplate(ctx, &ateapi.DeleteActorTemplateRequest{ActorTemplate: ref}); err != nil && !substrate.IsNotFound(err) {
				return "", fmt.Errorf("deleting actor template %s/%s: %w", name, ref.Name, err)
			}
		}
		return resp.GetNextPageToken(), nil
	}); err != nil {
		return false, err
	}

	if err := eachPage(func(token string) (string, error) {
		resp, err := api.ListActors(ctx, &ateapi.ListActorsRequest{Atespace: name, Options: listOptions(token)})
		if err != nil {
			return "", fmt.Errorf("listing the actors of atespace %q: %w", name, err)
		}
		for _, a := range resp.GetActors() {
			ref := &ateapi.ObjectRef{Atespace: name, Name: a.GetMetadata().GetName()}
			if _, err := api.DeleteActor(ctx, &ateapi.DeleteActorRequest{Actor: ref}); err != nil && !substrate.IsNotFound(err) {
				return "", fmt.Errorf("deleting actor %s/%s: %w", name, ref.Name, err)
			}
		}
		return resp.GetNextPageToken(), nil
	}); err != nil {
		return false, err
	}

	if err := eachPage(func(token string) (string, error) {
		resp, err := api.ListTags(ctx, &ateapi.ListTagsRequest{Atespace: name, Options: listOptions(token)})
		if err != nil {
			return "", fmt.Errorf("listing the tags of atespace %q: %w", name, err)
		}
		for _, t := range resp.GetTags() {
			ref := &ateapi.ObjectRef{Atespace: name, Name: t.GetMetadata().GetName()}
			if _, err := api.DeleteTag(ctx, &ateapi.DeleteTagRequest{Tag: ref}); err != nil && !substrate.IsNotFound(err) {
				return "", fmt.Errorf("deleting tag %s/%s: %w", name, ref.Name, err)
			}
		}
		return resp.GetNextPageToken(), nil
	}); err != nil {
		return false, err
	}

	_, err = api.DeleteAtespace(ctx, &ateapi.DeleteAtespaceRequest{
		Atespace: &ateapi.ObjectRef{Name: name},
		Options:  &ateapi.DeleteOptions{Uid: uid},
	})
	switch {
	case err == nil, substrate.IsNotFound(err):
		return true, nil
	case substrate.IsFailedPrecondition(err):
		return false, nil
	default:
		return false, fmt.Errorf("deleting atespace %q: %w", name, err)
	}
}

// eachPage calls page with each page token until it returns an empty one.
func eachPage(page func(token string) (string, error)) error {
	token := ""
	for {
		next, err := page(token)
		if err != nil {
			return err
		}
		if next == "" || next == token {
			return nil
		}
		token = next
	}
}

func listOptions(token string) *ateapi.ListOptions {
	return &ateapi.ListOptions{PageSize: listPageSize, PageToken: token}
}

// stamp records the mutation, if the reconcile made one.
func (r *AtespaceReconciler) stamp(before, obj *substratev1alpha1.Atespace, m *mutation) {
	if m == nil || !m.any {
		return
	}
	ready := ctrlshared.GenerationReady(before.Status.Conditions, substratev1alpha1.ConditionReady, obj.Generation)
	now, reason, drift := ctrlshared.MutationStamp(before.Status.ObservedGeneration, obj.Generation, ready, m.drift)
	obj.Status.LastMutatedTime = &now
	obj.Status.LastMutationReason = substratev1alpha1.MutationReason(reason)
	if drift {
		obj.Status.LastDriftTime = &now
	}
}

// fail reports err as Ready=False, keeping any mutation the reconcile made
// before it, and returns it so the request is retried with backoff.
func (r *AtespaceReconciler) fail(ctx context.Context, obj *substratev1alpha1.Atespace, err error, m *mutation) (ctrl.Result, error) {
	before := obj.DeepCopy()
	r.stamp(before, obj, m)
	reason := substratev1alpha1.ReasonSubstrateError
	var cerr *credentialError
	if errors.As(err, &cerr) {
		reason = substratev1alpha1.ReasonCredentialsNotFound
	}
	markConditions(obj, metav1.ConditionTrue, metav1.ConditionFalse, reason, err.Error())
	if statusErr := r.writeStatus(ctx, before, obj, corev1.EventTypeWarning, reason, err.Error()); statusErr != nil {
		log.FromContext(ctx).Error(statusErr, "updating status after a failure")
	}
	return ctrl.Result{}, err
}

// markConditions sets Accepted, and Programmed and Ready together.
func markConditions(obj *substratev1alpha1.Atespace, accepted, ready metav1.ConditionStatus, reason, message string) {
	gen := obj.Generation
	meta.SetStatusCondition(&obj.Status.Conditions, metav1.Condition{Type: substratev1alpha1.ConditionAccepted, Status: accepted, Reason: reason, Message: message, ObservedGeneration: gen})
	meta.SetStatusCondition(&obj.Status.Conditions, metav1.Condition{Type: substratev1alpha1.ConditionProgrammed, Status: ready, Reason: reason, Message: message, ObservedGeneration: gen})
	meta.SetStatusCondition(&obj.Status.Conditions, metav1.Condition{Type: substratev1alpha1.ConditionReady, Status: ready, Reason: reason, Message: message, ObservedGeneration: gen})
}

// writeStatus stamps observedGeneration and patches status, and emits an
// Event only when a condition changed.
func (r *AtespaceReconciler) writeStatus(ctx context.Context, before, obj *substratev1alpha1.Atespace, eventType, reason, message string) error {
	obj.Status.ObservedGeneration = obj.Generation
	if ctrlshared.ConditionsTransitioned(before.Status.Conditions, obj.Status.Conditions,
		substratev1alpha1.ConditionAccepted, substratev1alpha1.ConditionProgrammed, substratev1alpha1.ConditionReady) {
		r.Recorder.Event(obj, eventType, reason, message)
	}
	return ctrlshared.PatchStatusFrom(ctx, r.reader(), r.Client, before.DeepCopy(), obj, "Atespace")
}

// SetupWithManager registers the reconciler. The manager's cache must hold
// Atespaces of r.Namespace only (CacheByObject).
func (r *AtespaceReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if r.Namespace == "" {
		return errors.New("the Atespace reconciler needs the namespace it serves")
	}
	if r.Tokens == nil || r.Connect == nil {
		return errors.New("the Atespace reconciler needs a token source and a connection to Substrate's API")
	}
	if r.Recorder == nil {
		r.Recorder = mgr.GetEventRecorderFor("atespace-controller")
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&substratev1alpha1.Atespace{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Complete(r)
}

func ptr[T any](v T) *T { return &v }
