package keycloak

import (
	"context"
	"fmt"
	"sort"
	"strings"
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
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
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
	membershipFinalizer = "membership.keycloak.holos.run/finalizer"
	membershipResync    = time.Hour
)

// MembershipClient is the seam the GroupMembership reconciler drives
// Keycloak through. The concrete *keycloak.Client satisfies it; tests inject the
// package fake.
type MembershipClient interface {
	GetGroupByPath(ctx context.Context, path string) (*keycloak.Group, error)
	FindUserByEmail(ctx context.Context, email string) (*keycloak.User, error)
	ListUserGroups(ctx context.Context, userID string) ([]keycloak.Group, error)
	AddUserToGroup(ctx context.Context, userID, groupID string) error
	RemoveUserFromGroupIfMember(ctx context.Context, userID, groupID string) error
	// GetServiceAccountUser returns the service account user of the client
	// with the given UUID.
	GetServiceAccountUser(ctx context.Context, clientUUID string) (*keycloak.User, error)
}

type MembershipClientFactory func(cred *keycloakCredential, url, realm string, caBundle []byte) MembershipClient

func NewMembershipClient(cred *keycloakCredential, url, realm string, caBundle []byte) MembershipClient {
	return newClient(cred, url, realm, caBundle)
}

var _ MembershipClient = (*keycloak.Client)(nil)

// MembershipReconciler reconciles one GroupMembership CR into membership
// edges on a referenced Group. It owns only the members recorded in
// status.managedMembers and leaves out-of-band or peer-owned memberships alone.
type MembershipReconciler struct {
	client.Client
	APIReader client.Reader
	Recorder  record.EventRecorder
	Namespace string
	NewClient MembershipClientFactory
}

func (r *MembershipReconciler) Reconcile(ctx context.Context, req ctrl.Request) (result ctrl.Result, retErr error) {
	logger := log.FromContext(ctx)
	defer func() { recordReconcile(kindMembership, retErr) }()

	// Read the resource from the API server, not the cache: a cached copy can
	// lag the status the previous reconcile wrote, and a status computed from it
	// would overwrite that write.
	membership := &keycloakv1alpha1.GroupMembership{}
	if err := r.APIReader.Get(ctx, req.NamespacedName, membership); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if !membership.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, logger, membership)
	}

	if controllerutil.AddFinalizer(membership, membershipFinalizer) {
		if err := r.Update(ctx, membership); err != nil {
			return ctrl.Result{}, fmt.Errorf("adding finalizer: %w", err)
		}
		return ctrl.Result{RequeueAfter: requeueImmediately}, nil
	}

	return r.reconcileNormal(ctx, logger, membership)
}

func (r *MembershipReconciler) reconcileNormal(ctx context.Context, logger logr.Logger, membership *keycloakv1alpha1.GroupMembership) (ctrl.Result, error) {
	instance, result, err := r.resolveInstance(ctx, membership)
	if instance == nil || err != nil {
		return result, err
	}

	group, result, err := r.resolveGroup(ctx, membership)
	if group == nil || err != nil {
		return result, err
	}
	if !sameInstanceRef(membership.Namespace, membership.Spec.InstanceRef, group.Namespace, group.Spec.InstanceRef) {
		message := fmt.Sprintf("membership instanceRef does not match referenced Group %s/%s instanceRef", group.Namespace, group.Name)
		return r.reject(ctx, membership, ReasonInstanceMismatch, message)
	}

	cred, err := resolveCredential(ctx, r.APIReader, r.Namespace, instance.Spec.CredentialsSecretRef)
	if err != nil {
		return r.handleCredentialError(ctx, membership, err)
	}
	if err := keycloak.ValidateCABundle(instance.Spec.CABundle); err != nil {
		return r.fail(ctx, membership, err, false)
	}

	kc := r.NewClient(cred, instance.Spec.URL, instance.Spec.Realm, instance.Spec.CABundle)
	remoteGroup, err := kc.GetGroupByPath(ctx, group.Spec.Path)
	recordKeycloakAPI(opGetGroupByPath, err)
	if err != nil {
		return r.fail(ctx, membership, fmt.Errorf("resolving Keycloak group %q: %w", group.Spec.Path, err), false)
	}
	beforeGroupID := membership.Status.GroupID

	serviceAccounts, blocked, err := r.resolveServiceAccountMembers(ctx, kc, membership)
	if err != nil {
		return r.fail(ctx, membership, err, false)
	}

	changed, mutation, missing, err := r.reconcileMembers(ctx, kc, membership, serviceAccounts, beforeGroupID, remoteGroup.ID)
	if err != nil {
		if changed || mutation.Mutated {
			membership.Status.GroupID = remoteGroup.ID
		}
		if mutation.Mutated {
			r.stampMutation(membership, mutation.HealedDrift)
		}
		return r.fail(ctx, membership, err, changed || mutation.Mutated)
	}
	membership.Status.GroupID = remoteGroup.ID

	if len(missing) > 0 {
		if mutation.Mutated {
			r.stampMutation(membership, mutation.HealedDrift)
		}
		message := fmt.Sprintf("Keycloak users not found for member email(s): %s", strings.Join(missing, ", "))
		return r.waitForMembers(ctx, membership, ReasonMemberNotFound, message, changed || mutation.Mutated || beforeGroupID != remoteGroup.ID)
	}
	if len(blocked) > 0 {
		if mutation.Mutated {
			r.stampMutation(membership, mutation.HealedDrift)
		}
		messages := make([]string, 0, len(blocked))
		for _, b := range blocked {
			messages = append(messages, b.message)
		}
		return r.waitForMembers(ctx, membership, blocked[0].reason, strings.Join(messages, "; "), changed || mutation.Mutated || beforeGroupID != remoteGroup.ID)
	}

	if mutation.Mutated {
		r.stampMutation(membership, mutation.HealedDrift)
	}
	now := metav1.Now()
	membership.Status.LastValidatedTime = &now

	extraChanged := true // Persist lastValidatedTime on every successful validation.
	message := fmt.Sprintf("reconciled Keycloak group membership for %s/%s", membership.Namespace, membership.Name)
	return r.succeed(ctx, logger, membership, ReasonReconciled, message, extraChanged)
}

type membershipMutation struct {
	Mutated     bool
	HealedDrift bool
}

// resolvedMember is one desired member whose Keycloak user is known: key is
// the member's email, or the namespace/name of the Client of a service account
// member, and label names the member in messages.
type resolvedMember struct {
	key    string
	label  string
	userID string
}

// blockedMember is a service account member whose Client cannot be used yet.
type blockedMember struct {
	key     string
	reason  string
	message string
}

// reconcileMembers converges the email members and the service account
// members of the spec into the group, and prunes the managed members the spec
// no longer lists. serviceAccounts holds the resolved service account members;
// one the spec lists that is not among them is waited for and kept, not
// pruned. missing lists the member emails with no Keycloak user.
func (r *MembershipReconciler) reconcileMembers(ctx context.Context, kc MembershipClient, membership *keycloakv1alpha1.GroupMembership, serviceAccounts []resolvedMember, previousGroupID, groupID string) (changed bool, mutation membershipMutation, missing []string, retErr error) {
	managed := managedMembersByEmail(membership.Status.ManagedMembers)
	managedSA := managedServiceAccountsByClient(membership.Status.ManagedServiceAccountMembers)
	defer func() {
		membership.Status.ManagedMembers = serializeManagedMembers(managed)
		membership.Status.ManagedServiceAccountMembers = serializeManagedServiceAccounts(managedSA)
	}()

	desired := map[string]bool{}
	var resolved []resolvedMember
	for _, member := range membership.Spec.Members {
		desired[member.Email] = true
	}
	for _, member := range membership.Spec.Members {
		user, err := kc.FindUserByEmail(ctx, member.Email)
		recordKeycloakAPI(opFindUserByEmail, err)
		if err != nil {
			return changed, mutation, missing, fmt.Errorf("looking up Keycloak user by email %q: %w", member.Email, err)
		}
		if user == nil {
			missing = append(missing, member.Email)
			continue
		}
		resolved = append(resolved, resolvedMember{key: member.Email, label: member.Email, userID: user.ID})
	}
	sort.Strings(missing)

	changed, err := r.convergeMembers(ctx, kc, managed, desired, resolved, func(email string) bool {
		return r.peerStillDesires(ctx, membership, func(peer *keycloakv1alpha1.GroupMembership) bool {
			for _, member := range peer.Spec.Members {
				if member.Email == email {
					return true
				}
			}
			return false
		})
	}, previousGroupID, groupID, &mutation)
	if err != nil {
		return changed, mutation, missing, err
	}

	desiredSA := map[string]bool{}
	for _, member := range membership.Spec.ServiceAccountMembers {
		desiredSA[serviceAccountKey(membership.Namespace, member.ClientRef)] = true
	}
	saChanged, err := r.convergeMembers(ctx, kc, managedSA, desiredSA, serviceAccounts, func(key string) bool {
		return r.peerStillDesires(ctx, membership, func(peer *keycloakv1alpha1.GroupMembership) bool {
			for _, member := range peer.Spec.ServiceAccountMembers {
				if serviceAccountKey(peer.Namespace, member.ClientRef) != key {
					continue
				}
				ns, name, _ := strings.Cut(key, "/")
				return r.referenceAuthorized(ctx, peer.Namespace, "Client", ns, name)
			}
			return false
		})
	}, previousGroupID, groupID, &mutation)
	return changed || saChanged, mutation, missing, err
}

// convergeMembers adds each resolved member's user to the group, records it in
// managed, and removes from the group each managed member that desired no
// longer holds, unless a peer membership still declares it or the group was
// replaced. It reports whether managed changed.
func (r *MembershipReconciler) convergeMembers(ctx context.Context, kc MembershipClient, managed map[string]string, desired map[string]bool, resolved []resolvedMember, peerDesires func(key string) bool, previousGroupID, groupID string, mutation *membershipMutation) (changed bool, err error) {
	for _, member := range resolved {
		groups, err := kc.ListUserGroups(ctx, member.userID)
		recordKeycloakAPI(opListUserGroups, err)
		if err != nil {
			return changed, fmt.Errorf("listing Keycloak groups for user %q: %w", member.label, err)
		}
		if !containsGroupID(groups, groupID) {
			if managed[member.key] == member.userID {
				mutation.HealedDrift = true
			}
			addErr := kc.AddUserToGroup(ctx, member.userID, groupID)
			recordKeycloakAPI(opAddUserToGroup, addErr)
			if addErr != nil {
				return changed, fmt.Errorf("adding Keycloak user %q to group %q: %w", member.label, groupID, addErr)
			}
			mutation.Mutated = true
		}
		if managed[member.key] != member.userID {
			changed = true
		}
		managed[member.key] = member.userID
	}

	keys := make([]string, 0, len(managed))
	for key := range managed {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		userID := managed[key]
		if desired[key] {
			continue
		}
		if peerDesires(key) {
			delete(managed, key)
			changed = true
			continue
		}
		if previousGroupID != "" && previousGroupID != groupID {
			delete(managed, key)
			changed = true
			continue
		}
		groups, err := kc.ListUserGroups(ctx, userID)
		recordKeycloakAPI(opListUserGroups, ignoreNotFound(err))
		if keycloak.IsNotFound(err) {
			delete(managed, key)
			changed = true
			continue
		}
		if err != nil {
			return changed, fmt.Errorf("listing Keycloak groups for managed user %q: %w", key, err)
		}
		if containsGroupID(groups, groupID) {
			rmErr := kc.RemoveUserFromGroupIfMember(ctx, userID, groupID)
			recordKeycloakAPI(opRemoveUserFromGroup, rmErr)
			if rmErr != nil {
				return changed, fmt.Errorf("removing Keycloak user %q from group %q: %w", key, groupID, rmErr)
			}
			mutation.Mutated = true
		}
		delete(managed, key)
		changed = true
	}
	return changed, nil
}

// resolveServiceAccountMembers resolves the service account user of the
// Client of each spec.serviceAccountMembers entry. A member whose Client is in
// another namespace without a ReferenceGrant, is missing, references another
// Instance, does not set serviceAccounts, or is not Ready for its current
// generation is returned in blocked instead, to be waited for. An error is a
// failed read of Kubernetes or Keycloak.
func (r *MembershipReconciler) resolveServiceAccountMembers(ctx context.Context, kc MembershipClient, membership *keycloakv1alpha1.GroupMembership) (resolved []resolvedMember, blocked []blockedMember, err error) {
	seen := map[string]bool{}
	for _, member := range membership.Spec.ServiceAccountMembers {
		ref := member.ClientRef
		ns := defaultedClientNamespace(membership.Namespace, ref)
		key := ns + "/" + ref.Name
		if seen[key] {
			continue
		}
		seen[key] = true
		if ns != membership.Namespace {
			allowed, err := referencegrant.Allowed(ctx, r.Client,
				referencegrant.FromRef{Group: keycloakv1alpha1.GroupVersion.Group, Kind: "GroupMembership", Namespace: membership.Namespace},
				referencegrant.ToRef{Group: keycloakv1alpha1.GroupVersion.Group, Kind: "Client", Namespace: ns, Name: ref.Name},
			)
			if err != nil {
				return nil, nil, fmt.Errorf("checking ReferenceGrant for Client %s: %w", key, err)
			}
			if !allowed {
				blocked = append(blocked, blockedMember{key: key, reason: ReasonReferenceNotGranted,
					message: fmt.Sprintf("cross-namespace reference to Client %s is not authorized by a security.holos.run ReferenceGrant", key)})
				continue
			}
		}
		kclient := &keycloakv1alpha1.Client{}
		if err := r.Get(ctx, types.NamespacedName{Namespace: ns, Name: ref.Name}, kclient); err != nil {
			if !apierrors.IsNotFound(err) {
				return nil, nil, fmt.Errorf("resolving Client %s: %w", key, err)
			}
			blocked = append(blocked, blockedMember{key: key, reason: ReasonClientNotReady,
				message: fmt.Sprintf("referenced Client %s does not exist", key)})
			continue
		}
		if !sameInstanceRef(membership.Namespace, membership.Spec.InstanceRef, kclient.Namespace, kclient.Spec.InstanceRef) {
			blocked = append(blocked, blockedMember{key: key, reason: ReasonInstanceMismatch,
				message: fmt.Sprintf("referenced Client %s references another Instance than this membership", key)})
			continue
		}
		if kclient.Spec.ServiceAccounts == nil || !*kclient.Spec.ServiceAccounts {
			blocked = append(blocked, blockedMember{key: key, reason: ReasonServiceAccountsDisabled,
				message: fmt.Sprintf("referenced Client %s does not set serviceAccounts", key)})
			continue
		}
		if !clientReady(kclient) || kclient.Status.ClientUUID == "" {
			blocked = append(blocked, blockedMember{key: key, reason: ReasonClientNotReady,
				message: fmt.Sprintf("referenced Client %s is not Ready", key)})
			continue
		}
		user, err := kc.GetServiceAccountUser(ctx, kclient.Status.ClientUUID)
		if keycloak.IsBadRequest(err) || keycloak.IsNotFound(err) {
			// Keycloak refuses the read when the client has no service account,
			// such as one turned off out of band while the Client is still
			// Ready, or when the client is gone. Wait for the Client to restore
			// it; the member is kept, not pruned.
			recordKeycloakAPI(opGetServiceAccountUser, nil)
			blocked = append(blocked, blockedMember{key: key, reason: ReasonServiceAccountsDisabled,
				message: fmt.Sprintf("Keycloak client %q of Client %s has no service account user: %v", kclient.Spec.ClientID, key, err)})
			continue
		}
		recordKeycloakAPI(opGetServiceAccountUser, err)
		if err != nil {
			return nil, nil, fmt.Errorf("reading the service account user of Keycloak client %q (Client %s): %w", kclient.Spec.ClientID, key, err)
		}
		resolved = append(resolved, resolvedMember{key: key, label: "service account of Client " + key, userID: user.ID})
	}
	sort.Slice(blocked, func(i, j int) bool { return blocked[i].key < blocked[j].key })
	return resolved, blocked, nil
}

func (r *MembershipReconciler) reconcileDelete(ctx context.Context, logger logr.Logger, membership *keycloakv1alpha1.GroupMembership) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(membership, membershipFinalizer) {
		return ctrl.Result{}, nil
	}
	if membership.Spec.DeletionPolicy == keycloakv1alpha1.DeletionPolicyOrphan {
		r.Recorder.Event(membership, corev1.EventTypeNormal, ReasonReleased,
			fmt.Sprintf("orphaned GroupMembership %s/%s (deletionPolicy Orphan; no memberships removed from Keycloak)", membership.Namespace, membership.Name))
		logger.Info("orphaned GroupMembership", "namespace", membership.Namespace, "name", membership.Name)
		return r.removeFinalizer(ctx, membership)
	}
	if (len(membership.Status.ManagedMembers) == 0 && len(membership.Status.ManagedServiceAccountMembers) == 0) || membership.Status.GroupID == "" {
		return r.removeFinalizer(ctx, membership)
	}

	// Without its ReferenceGrant the membership can never reach the Instance to
	// clean up, and waiting for one strands it: the delete of a namespace whose
	// grant went first would never finish. The grants are read from the API
	// server, since a cached list that lags a new grant would leave the members
	// behind for good.
	granted, err := r.instanceGranted(ctx, r.APIReader, membership)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !granted {
		return r.releaseWithoutGrant(ctx, logger, membership)
	}

	instance, result, err := r.resolveInstance(ctx, membership)
	if instance == nil {
		return result, err
	}
	cred, err := resolveCredential(ctx, r.APIReader, r.Namespace, instance.Spec.CredentialsSecretRef)
	if err != nil {
		return r.handleCredentialError(ctx, membership, err)
	}
	if err := keycloak.ValidateCABundle(instance.Spec.CABundle); err != nil {
		r.Recorder.Event(membership, corev1.EventTypeWarning, ReasonKeycloakError, err.Error())
		return ctrl.Result{}, err
	}

	kc := r.NewClient(cred, instance.Spec.URL, instance.Spec.Realm, instance.Spec.CABundle)
	type finalized struct{ key, userID string }
	var members []finalized
	for _, member := range membership.Status.ManagedMembers {
		email := member.Email
		if r.peerStillDesires(ctx, membership, func(peer *keycloakv1alpha1.GroupMembership) bool {
			for _, m := range peer.Spec.Members {
				if m.Email == email {
					return true
				}
			}
			return false
		}) {
			continue
		}
		members = append(members, finalized{key: member.Email, userID: member.UserID})
	}
	for _, member := range membership.Status.ManagedServiceAccountMembers {
		key := member.Client
		if r.peerStillDesires(ctx, membership, func(peer *keycloakv1alpha1.GroupMembership) bool {
			for _, m := range peer.Spec.ServiceAccountMembers {
				if serviceAccountKey(peer.Namespace, m.ClientRef) == key {
					ns, name, _ := strings.Cut(key, "/")
					return r.referenceAuthorized(ctx, peer.Namespace, "Client", ns, name)
				}
			}
			return false
		}) {
			continue
		}
		members = append(members, finalized{key: "service account of Client " + member.Client, userID: member.UserID})
	}
	for _, member := range members {
		groups, err := kc.ListUserGroups(ctx, member.userID)
		recordKeycloakAPI(opListUserGroups, ignoreNotFound(err))
		if keycloak.IsNotFound(err) {
			continue
		}
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("listing Keycloak groups for managed user %q during finalization: %w", member.key, err)
		}
		if !containsGroupID(groups, membership.Status.GroupID) {
			continue
		}
		rmErr := kc.RemoveUserFromGroupIfMember(ctx, member.userID, membership.Status.GroupID)
		recordKeycloakAPI(opRemoveUserFromGroup, rmErr)
		if rmErr != nil {
			return ctrl.Result{}, fmt.Errorf("removing Keycloak user %q from group %q during finalization: %w", member.key, membership.Status.GroupID, rmErr)
		}
	}

	r.Recorder.Event(membership, corev1.EventTypeNormal, ReasonReleased,
		fmt.Sprintf("released GroupMembership %s/%s", membership.Namespace, membership.Name))
	logger.Info("released GroupMembership", "namespace", membership.Namespace, "name", membership.Name)
	return r.removeFinalizer(ctx, membership)
}

// maxReleasedMembersInEvent bounds the members the event of releaseWithoutGrant
// names; the log line names them all.
const maxReleasedMembersInEvent = 10

// releaseWithoutGrant drops the finalizer of a membership whose reference to its
// Instance is no longer authorized, and removes nothing from Keycloak. It names
// the members it leaves in a Warning event and in the log, since the API server
// refuses a new event in a namespace that is being deleted.
func (r *MembershipReconciler) releaseWithoutGrant(ctx context.Context, logger logr.Logger, membership *keycloakv1alpha1.GroupMembership) (ctrl.Result, error) {
	var members []string
	for _, m := range membership.Status.ManagedMembers {
		members = append(members, m.Email)
	}
	for _, m := range membership.Status.ManagedServiceAccountMembers {
		members = append(members, "service account of Client "+m.Client)
	}
	named := strings.Join(members, ", ")
	if extra := len(members) - maxReleasedMembersInEvent; extra > 0 {
		named = fmt.Sprintf("%s and %d more", strings.Join(members[:maxReleasedMembersInEvent], ", "), extra)
	}
	instance := defaultedInstanceNamespace(membership.Namespace, membership.Spec.InstanceRef) + "/" + membership.Spec.InstanceRef.Name
	group := defaultedGroupRef(membership.Namespace, membership.Spec.GroupRef)

	// Released only once the finalizer is gone, so a retry does not repeat the
	// event.
	result, err := r.removeFinalizer(ctx, membership)
	if err != nil {
		return result, err
	}
	r.Recorder.Event(membership, corev1.EventTypeWarning, ReasonReferenceNotGranted,
		fmt.Sprintf("released GroupMembership %s/%s without removing its members from Keycloak: no security.holos.run ReferenceGrant authorizes its reference to Instance %s any more. If the Keycloak group %s of Group %s still exists, it keeps: %s",
			membership.Namespace, membership.Name, instance, membership.Status.GroupID, group, named))
	logger.Info("released GroupMembership without removing its members from Keycloak: its reference to the Instance is not granted",
		"namespace", membership.Namespace, "name", membership.Name, "instance", instance,
		"group", group, "groupID", membership.Status.GroupID, "members", members)
	return result, nil
}

// instanceGranted reports whether the membership may refer to its Instance: the
// Instance is in the membership's namespace, or a ReferenceGrant that reader
// reads from the Instance's namespace allows it.
func (r *MembershipReconciler) instanceGranted(ctx context.Context, reader client.Reader, membership *keycloakv1alpha1.GroupMembership) (bool, error) {
	ref := membership.Spec.InstanceRef
	namespace := defaultedInstanceNamespace(membership.Namespace, ref)
	if namespace == membership.Namespace {
		return true, nil
	}
	allowed, err := referencegrant.Allowed(ctx, reader,
		referencegrant.FromRef{Group: keycloakv1alpha1.GroupVersion.Group, Kind: "GroupMembership", Namespace: membership.Namespace},
		referencegrant.ToRef{Group: keycloakv1alpha1.GroupVersion.Group, Kind: "Instance", Namespace: namespace, Name: ref.Name},
	)
	if err != nil {
		return false, fmt.Errorf("checking ReferenceGrant for Instance %s/%s: %w", namespace, ref.Name, err)
	}
	return allowed, nil
}

func (r *MembershipReconciler) resolveInstance(ctx context.Context, membership *keycloakv1alpha1.GroupMembership) (*keycloakv1alpha1.Instance, ctrl.Result, error) {
	ref := membership.Spec.InstanceRef
	instanceNamespace := defaultedInstanceNamespace(membership.Namespace, ref)

	granted, err := r.instanceGranted(ctx, r.Client, membership)
	if err != nil {
		return nil, ctrl.Result{}, err
	}
	if !granted {
		message := fmt.Sprintf("cross-namespace reference to Instance %s/%s is not authorized by a security.holos.run ReferenceGrant", instanceNamespace, ref.Name)
		result, rerr := r.notReady(ctx, membership, ReasonReferenceNotGranted, message)
		return nil, result, rerr
	}

	instance := &keycloakv1alpha1.Instance{}
	key := types.NamespacedName{Namespace: instanceNamespace, Name: ref.Name}
	if err := r.Get(ctx, key, instance); err != nil {
		if apierrors.IsNotFound(err) {
			message := fmt.Sprintf("referenced Instance %s/%s does not exist", instanceNamespace, ref.Name)
			result, rerr := r.notReady(ctx, membership, ReasonInstanceNotReady, message)
			return nil, result, rerr
		}
		return nil, ctrl.Result{}, fmt.Errorf("resolving Instance %s/%s: %w", instanceNamespace, ref.Name, err)
	}
	if !instanceReady(instance) {
		message := fmt.Sprintf("referenced Instance %s/%s is not Ready", instanceNamespace, ref.Name)
		result, rerr := r.notReady(ctx, membership, ReasonInstanceNotReady, message)
		return nil, result, rerr
	}
	return instance, ctrl.Result{}, nil
}

func (r *MembershipReconciler) resolveGroup(ctx context.Context, membership *keycloakv1alpha1.GroupMembership) (*keycloakv1alpha1.Group, ctrl.Result, error) {
	groupNS := membership.Spec.GroupRef.Namespace
	if groupNS == "" {
		groupNS = membership.Namespace
	}
	if groupNS != membership.Namespace {
		allowed, err := referencegrant.Allowed(ctx, r.Client,
			referencegrant.FromRef{Group: keycloakv1alpha1.GroupVersion.Group, Kind: "GroupMembership", Namespace: membership.Namespace},
			referencegrant.ToRef{Group: keycloakv1alpha1.GroupVersion.Group, Kind: "Group", Namespace: groupNS, Name: membership.Spec.GroupRef.Name},
		)
		if err != nil {
			return nil, ctrl.Result{}, fmt.Errorf("checking ReferenceGrant for Group %s/%s: %w", groupNS, membership.Spec.GroupRef.Name, err)
		}
		if !allowed {
			message := fmt.Sprintf("cross-namespace reference to Group %s/%s is not authorized by a security.holos.run ReferenceGrant", groupNS, membership.Spec.GroupRef.Name)
			result, rerr := r.notReady(ctx, membership, ReasonReferenceNotGranted, message)
			return nil, result, rerr
		}
	}

	group := &keycloakv1alpha1.Group{}
	key := types.NamespacedName{Namespace: groupNS, Name: membership.Spec.GroupRef.Name}
	if err := r.Get(ctx, key, group); err != nil {
		if apierrors.IsNotFound(err) {
			message := fmt.Sprintf("referenced Group %s/%s does not exist", groupNS, membership.Spec.GroupRef.Name)
			result, rerr := r.notReady(ctx, membership, ReasonGroupNotReady, message)
			return nil, result, rerr
		}
		return nil, ctrl.Result{}, fmt.Errorf("resolving Group %s/%s: %w", groupNS, membership.Spec.GroupRef.Name, err)
	}
	if !groupReady(group) {
		message := fmt.Sprintf("referenced Group %s/%s is not Ready", groupNS, membership.Spec.GroupRef.Name)
		result, rerr := r.notReady(ctx, membership, ReasonGroupNotReady, message)
		return nil, result, rerr
	}
	return group, ctrl.Result{}, nil
}

func groupReady(group *keycloakv1alpha1.Group) bool {
	return ctrlshared.GenerationReady(group.Status.Conditions, ConditionReady, group.Generation)
}

func sameInstanceRef(leftNS string, left keycloakv1alpha1.InstanceReference, rightNS string, right keycloakv1alpha1.InstanceReference) bool {
	lns := left.Namespace
	if lns == "" {
		lns = leftNS
	}
	rns := right.Namespace
	if rns == "" {
		rns = rightNS
	}
	return left.Name == right.Name && lns == rns
}

func managedMembersByEmail(entries []keycloakv1alpha1.ManagedGroupMember) map[string]string {
	out := map[string]string{}
	for _, e := range entries {
		if e.Email == "" || e.UserID == "" {
			continue
		}
		out[e.Email] = e.UserID
	}
	return out
}

func serializeManagedMembers(managed map[string]string) []keycloakv1alpha1.ManagedGroupMember {
	if len(managed) == 0 {
		return nil
	}
	emails := make([]string, 0, len(managed))
	for email := range managed {
		emails = append(emails, email)
	}
	sort.Strings(emails)
	out := make([]keycloakv1alpha1.ManagedGroupMember, 0, len(emails))
	for _, email := range emails {
		out = append(out, keycloakv1alpha1.ManagedGroupMember{Email: email, UserID: managed[email]})
	}
	return out
}

func managedServiceAccountsByClient(entries []keycloakv1alpha1.ManagedServiceAccountMember) map[string]string {
	out := map[string]string{}
	for _, e := range entries {
		if e.Client == "" || e.UserID == "" {
			continue
		}
		out[e.Client] = e.UserID
	}
	return out
}

func serializeManagedServiceAccounts(managed map[string]string) []keycloakv1alpha1.ManagedServiceAccountMember {
	if len(managed) == 0 {
		return nil
	}
	keys := make([]string, 0, len(managed))
	for key := range managed {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]keycloakv1alpha1.ManagedServiceAccountMember, 0, len(keys))
	for _, key := range keys {
		out = append(out, keycloakv1alpha1.ManagedServiceAccountMember{Client: key, UserID: managed[key]})
	}
	return out
}

// serviceAccountKey is the namespace/name of the Client a service account
// member references, the namespace defaulted to the membership's.
func serviceAccountKey(namespace string, ref keycloakv1alpha1.ClientReference) string {
	return defaultedClientNamespace(namespace, ref) + "/" + ref.Name
}

func defaultedClientNamespace(namespace string, ref keycloakv1alpha1.ClientReference) string {
	if ref.Namespace != "" {
		return ref.Namespace
	}
	return namespace
}

func containsGroupID(groups []keycloak.Group, groupID string) bool {
	for _, g := range groups {
		if g.ID == groupID {
			return true
		}
	}
	return false
}

// peerStillDesires reports whether another live, authorized GroupMembership of
// the same group declares the member desires matches. A failed list is taken
// as yes, so a member is never pruned on a read failure.
func (r *MembershipReconciler) peerStillDesires(ctx context.Context, membership *keycloakv1alpha1.GroupMembership, desires func(peer *keycloakv1alpha1.GroupMembership) bool) bool {
	var list keycloakv1alpha1.GroupMembershipList
	if err := r.List(ctx, &list); err != nil {
		log.FromContext(ctx).Error(err, "listing peer GroupMemberships before prune")
		return true
	}
	for i := range list.Items {
		peer := &list.Items[i]
		if peer.Namespace == membership.Namespace && peer.Name == membership.Name {
			continue
		}
		if !peer.DeletionTimestamp.IsZero() {
			continue
		}
		if !sameMembershipTarget(membership, peer) {
			continue
		}
		if !r.membershipReferencesAuthorized(ctx, peer) {
			continue
		}
		if desires(peer) {
			return true
		}
	}
	return false
}

func sameMembershipTarget(a, b *keycloakv1alpha1.GroupMembership) bool {
	return sameInstanceRef(a.Namespace, a.Spec.InstanceRef, b.Namespace, b.Spec.InstanceRef) &&
		defaultedGroupRef(a.Namespace, a.Spec.GroupRef) == defaultedGroupRef(b.Namespace, b.Spec.GroupRef)
}

func defaultedGroupRef(namespace string, ref keycloakv1alpha1.GroupReference) string {
	ns := ref.Namespace
	if ns == "" {
		ns = namespace
	}
	return ns + "/" + ref.Name
}

func (r *MembershipReconciler) membershipReferencesAuthorized(ctx context.Context, membership *keycloakv1alpha1.GroupMembership) bool {
	if !r.referenceAuthorized(ctx, membership.Namespace, "Instance", defaultedInstanceNamespace(membership.Namespace, membership.Spec.InstanceRef), membership.Spec.InstanceRef.Name) {
		return false
	}
	return r.referenceAuthorized(ctx, membership.Namespace, "Group", defaultedGroupNamespace(membership.Namespace, membership.Spec.GroupRef), membership.Spec.GroupRef.Name)
}

func (r *MembershipReconciler) referenceAuthorized(ctx context.Context, fromNamespace, toKind, toNamespace, toName string) bool {
	if toNamespace == fromNamespace {
		return true
	}
	allowed, err := referencegrant.Allowed(ctx, r.Client,
		referencegrant.FromRef{Group: keycloakv1alpha1.GroupVersion.Group, Kind: "GroupMembership", Namespace: fromNamespace},
		referencegrant.ToRef{Group: keycloakv1alpha1.GroupVersion.Group, Kind: toKind, Namespace: toNamespace, Name: toName},
	)
	if err != nil {
		log.FromContext(ctx).Error(err, "checking peer GroupMembership ReferenceGrant", "fromNamespace", fromNamespace, "toKind", toKind, "toNamespace", toNamespace, "toName", toName)
		return false
	}
	return allowed
}

func defaultedInstanceNamespace(namespace string, ref keycloakv1alpha1.InstanceReference) string {
	if ref.Namespace != "" {
		return ref.Namespace
	}
	return namespace
}

func defaultedGroupNamespace(namespace string, ref keycloakv1alpha1.GroupReference) string {
	if ref.Namespace != "" {
		return ref.Namespace
	}
	return namespace
}

func (r *MembershipReconciler) stampMutation(membership *keycloakv1alpha1.GroupMembership, healedDrift bool) {
	now, reason, drift := ctrlshared.MutationStamp(membership.Status.ObservedGeneration, membership.Generation, membershipReady(membership), healedDrift)
	membership.Status.LastMutatedTime = &now
	membership.Status.LastMutationReason = keycloakv1alpha1.MutationReason(reason)
	if drift {
		membership.Status.LastDriftTime = &now
	}
}

func membershipReady(membership *keycloakv1alpha1.GroupMembership) bool {
	return ctrlshared.GenerationReady(membership.Status.Conditions, ConditionReady, membership.Generation)
}

func (r *MembershipReconciler) succeed(ctx context.Context, logger logr.Logger, membership *keycloakv1alpha1.GroupMembership, reason, message string, extraChanged bool) (ctrl.Result, error) {
	changed := markReady(&membership.Status.Conditions, reason, message, membership.Generation)
	changed = changed || extraChanged || membership.Status.ObservedGeneration != membership.Generation
	if !changed {
		return ctrl.Result{RequeueAfter: membershipResync}, nil
	}
	r.Recorder.Event(membership, corev1.EventTypeNormal, reason, message)
	logger.Info("reconciled GroupMembership", "namespace", membership.Namespace, "name", membership.Name, "reason", reason)
	if err := r.updateStatus(ctx, membership); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: membershipResync}, nil
}

func (r *MembershipReconciler) notReady(ctx context.Context, membership *keycloakv1alpha1.GroupMembership, reason, message string) (ctrl.Result, error) {
	if changed := markNotReady(&membership.Status.Conditions, reason, message, membership.Generation); changed {
		r.Recorder.Event(membership, corev1.EventTypeWarning, reason, message)
		if err := r.updateStatus(ctx, membership); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{RequeueAfter: requeueDependency}, nil
}

func (r *MembershipReconciler) reject(ctx context.Context, membership *keycloakv1alpha1.GroupMembership, reason, message string) (ctrl.Result, error) {
	if changed := markNotReady(&membership.Status.Conditions, reason, message, membership.Generation); changed || membership.Status.ObservedGeneration != membership.Generation {
		r.Recorder.Event(membership, corev1.EventTypeWarning, reason, message)
		if err := r.updateStatus(ctx, membership); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{}, nil
}

// waitForMembers records Ready=False with reason for members that cannot be
// reconciled yet, after the others were, and requeues on the dependency
// backoff.
func (r *MembershipReconciler) waitForMembers(ctx context.Context, membership *keycloakv1alpha1.GroupMembership, reason, message string, extraChanged bool) (ctrl.Result, error) {
	conditionChanged := markNotReady(&membership.Status.Conditions, reason, message, membership.Generation)
	changed := conditionChanged || extraChanged || membership.Status.ObservedGeneration != membership.Generation
	if changed {
		if conditionChanged {
			r.Recorder.Event(membership, corev1.EventTypeWarning, reason, message)
		}
		if err := r.updateStatus(ctx, membership); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{RequeueAfter: requeueDependency}, nil
}

func (r *MembershipReconciler) handleCredentialError(ctx context.Context, membership *keycloakv1alpha1.GroupMembership, err error) (ctrl.Result, error) {
	if !isMissingCredential(err) {
		return ctrl.Result{}, err
	}
	if changed := markNotReady(&membership.Status.Conditions, ReasonCredentialsNotFound, err.Error(), membership.Generation); changed {
		r.Recorder.Event(membership, corev1.EventTypeWarning, ReasonCredentialsNotFound, err.Error())
		if statusErr := r.updateStatus(ctx, membership); statusErr != nil {
			return ctrl.Result{}, statusErr
		}
	}
	return ctrl.Result{}, err
}

func (r *MembershipReconciler) fail(ctx context.Context, membership *keycloakv1alpha1.GroupMembership, err error, extraChanged bool) (ctrl.Result, error) {
	changed := markNotReady(&membership.Status.Conditions, ReasonKeycloakError, err.Error(), membership.Generation)
	if changed || extraChanged {
		r.Recorder.Event(membership, corev1.EventTypeWarning, ReasonKeycloakError, err.Error())
		if statusErr := r.updateStatus(ctx, membership); statusErr != nil {
			log.FromContext(ctx).Error(statusErr, "updating status after Keycloak error")
		}
	}
	return ctrl.Result{}, err
}

func (r *MembershipReconciler) removeFinalizer(ctx context.Context, membership *keycloakv1alpha1.GroupMembership) (ctrl.Result, error) {
	controllerutil.RemoveFinalizer(membership, membershipFinalizer)
	if err := r.Update(ctx, membership); err != nil {
		return ctrl.Result{}, fmt.Errorf("removing finalizer: %w", err)
	}
	return ctrl.Result{}, nil
}

func (r *MembershipReconciler) updateStatus(ctx context.Context, membership *keycloakv1alpha1.GroupMembership) error {
	base := membership.DeepCopy()
	membership.Status.ObservedGeneration = membership.Generation
	return ctrlshared.PatchStatusFrom(ctx, r.APIReader, r.Client, base, membership, "GroupMembership")
}

func (r *MembershipReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if r.APIReader == nil {
		r.APIReader = mgr.GetAPIReader()
	}
	if r.Recorder == nil {
		r.Recorder = mgr.GetEventRecorderFor("groupmembership-controller")
	}
	if r.Namespace == "" {
		r.Namespace = controllerNamespace()
	}
	if r.NewClient == nil {
		r.NewClient = NewMembershipClient
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&keycloakv1alpha1.GroupMembership{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Watches(&keycloakv1alpha1.Instance{}, handler.EnqueueRequestsFromMapFunc(r.membershipsForInstance)).
		Watches(&keycloakv1alpha1.Group{}, handler.EnqueueRequestsFromMapFunc(r.membershipsForGroup)).
		// A service account member waits for its Client to be Ready with
		// serviceAccounts, so a Client change re-enqueues the memberships that
		// reference it.
		Watches(&keycloakv1alpha1.Client{}, handler.EnqueueRequestsFromMapFunc(r.membershipsForClient),
			builder.WithPredicates(clientMembershipRelevantChange())).
		Complete(r)
}

func (r *MembershipReconciler) membershipsForInstance(ctx context.Context, obj client.Object) []ctrlreconcile.Request {
	instance, ok := obj.(*keycloakv1alpha1.Instance)
	if !ok {
		return nil
	}
	var memberships keycloakv1alpha1.GroupMembershipList
	if err := r.List(ctx, &memberships); err != nil {
		log.FromContext(ctx).Error(err, "listing GroupMemberships to map an Instance change")
		return nil
	}
	var requests []ctrlreconcile.Request
	for i := range memberships.Items {
		m := &memberships.Items[i]
		refNamespace := m.Spec.InstanceRef.Namespace
		if refNamespace == "" {
			refNamespace = m.Namespace
		}
		if m.Spec.InstanceRef.Name == instance.Name && refNamespace == instance.Namespace {
			requests = append(requests, ctrlreconcile.Request{NamespacedName: types.NamespacedName{Namespace: m.Namespace, Name: m.Name}})
		}
	}
	return requests
}

func (r *MembershipReconciler) membershipsForGroup(ctx context.Context, obj client.Object) []ctrlreconcile.Request {
	group, ok := obj.(*keycloakv1alpha1.Group)
	if !ok {
		return nil
	}
	var memberships keycloakv1alpha1.GroupMembershipList
	if err := r.List(ctx, &memberships); err != nil {
		log.FromContext(ctx).Error(err, "listing GroupMemberships to map a Group change")
		return nil
	}
	var requests []ctrlreconcile.Request
	for i := range memberships.Items {
		m := &memberships.Items[i]
		refNamespace := m.Spec.GroupRef.Namespace
		if refNamespace == "" {
			refNamespace = m.Namespace
		}
		if m.Spec.GroupRef.Name == group.Name && refNamespace == group.Namespace {
			requests = append(requests, ctrlreconcile.Request{NamespacedName: types.NamespacedName{Namespace: m.Namespace, Name: m.Name}})
		}
	}
	return requests
}

func (r *MembershipReconciler) membershipsForClient(ctx context.Context, obj client.Object) []ctrlreconcile.Request {
	kclient, ok := obj.(*keycloakv1alpha1.Client)
	if !ok {
		return nil
	}
	var memberships keycloakv1alpha1.GroupMembershipList
	if err := r.List(ctx, &memberships); err != nil {
		log.FromContext(ctx).Error(err, "listing GroupMemberships to map a Client change")
		return nil
	}
	want := kclient.Namespace + "/" + kclient.Name
	var requests []ctrlreconcile.Request
	for i := range memberships.Items {
		m := &memberships.Items[i]
		for _, member := range m.Spec.ServiceAccountMembers {
			if serviceAccountKey(m.Namespace, member.ClientRef) == want {
				requests = append(requests, ctrlreconcile.Request{NamespacedName: types.NamespacedName{Namespace: m.Namespace, Name: m.Name}})
				break
			}
		}
	}
	return requests
}

// clientMembershipRelevantChange passes a Client event only when it can change
// what a service account member resolves to: a create or delete, a new
// generation, a flip of its Ready condition status, or a new clientUUID. The
// Client's frequent lastValidatedTime writes are filtered out.
func clientMembershipRelevantChange() predicate.Predicate {
	return predicate.Funcs{
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldClient, ok1 := e.ObjectOld.(*keycloakv1alpha1.Client)
			newClient, ok2 := e.ObjectNew.(*keycloakv1alpha1.Client)
			if !ok1 || !ok2 {
				return true
			}
			return clientMembershipRelevant(oldClient, newClient)
		},
	}
}

func clientMembershipRelevant(oldClient, newClient *keycloakv1alpha1.Client) bool {
	if oldClient.Generation != newClient.Generation || oldClient.Status.ClientUUID != newClient.Status.ClientUUID {
		return true
	}
	return clientReady(oldClient) != clientReady(newClient)
}
