package keycloak

import (
	"context"
	"fmt"
	"sort"
	"strings"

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
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	ctrlreconcile "sigs.k8s.io/controller-runtime/pkg/reconcile"

	keycloakv1alpha1 "go.holos.run/controller/api/keycloak/v1alpha1"
	ctrlshared "go.holos.run/controller/internal/controller/shared"
	"go.holos.run/controller/internal/keycloak"
	"go.holos.run/controller/internal/referencegrant"
)

// groupFinalizer guards Keycloak-side cleanup: while it is present, deleting the
// Group CR runs the finalizer (which deletes the Keycloak group only when
// this CR created it) before the CR is removed from the API server. Its value is
// the resource's qualified name so it is unambiguous among any other finalizers.
const groupFinalizer = "group.keycloak.holos.run/finalizer"

// adminPermissionsClientID is the clientId of the realm-management client that
// hosts Fine-Grained Admin Permissions v2 (FGAP v2) Authorization Services. The
// group reconciler resolves it once via FindClientByClientID to program custodian
// delegation as three authorization objects on it — a group policy naming the
// custodian group, and permissions over the role group and existing realm users — while Keycloak
// derives the backing per-group resource itself (Keycloak's
// FGAP v2 group scope).
const adminPermissionsClientID = "admin-permissions"

// GroupClient is the seam the Group reconciler drives Keycloak through.
// It is the subset of internal/keycloak.Client's group, client-role, and FGAP v2
// operations the reconciler needs, named as an interface so tests inject a fake
// without HTTP. The concrete *keycloak.Client satisfies it.
type GroupClient interface {
	// GetGroupByPath fetches the group at the given full path; a missing group
	// returns an error for which keycloak.IsNotFound reports true.
	GetGroupByPath(ctx context.Context, path string) (*keycloak.Group, error)
	// EnsureGroupByPathCreated idempotently ensures every node along the path exists
	// and returns the leaf group's UUID plus whether the leaf was freshly created by
	// this call (false when it already existed or a concurrent creator won a 409
	// race). The created flag is the claim-model signal that lets the reconciler
	// avoid seizing a group another actor created in the race window.
	//
	// The leaf, when this call creates it, is created with leafAttributes, so the
	// reconciler's OwnerUIDAttr marker is on the group from the moment it exists.
	EnsureGroupByPathCreatedWithAttributes(ctx context.Context, path string, leafAttributes map[string][]string) (string, bool, error)
	// GetGroup fetches the group by UUID with its attributes, which the
	// reconciler reads for the OwnerUIDAttr marker.
	GetGroup(ctx context.Context, id string) (*keycloak.Group, error)
	// SetGroupAttribute sets one attribute of the group, keeping its others.
	SetGroupAttribute(ctx context.Context, groupID, key, value string) error
	// DeleteGroupByPathIfExists deletes the group at the path, treating an
	// already-absent group as success (idempotent) — the finalizer's cleanup.
	DeleteGroupByPathIfExists(ctx context.Context, path string) error
	// DeleteGroup deletes the group by immutable UUID. The finalizer uses this
	// after verifying the current path still resolves to the claimed UUID, avoiding
	// a second path lookup before a destructive delete.
	DeleteGroup(ctx context.Context, id string) error

	// FindClientByClientID returns the OIDC client whose clientId matches, or nil
	// when none exists (an absent client is not an error). Used to resolve the
	// consumer client a conferred role is scoped to, and the admin-permissions
	// client hosting FGAP v2.
	FindClientByClientID(ctx context.Context, clientID string) (*keycloak.OIDCClient, error)
	// GetClientRole fetches one client role by name (notably its UUID, needed to
	// assign it to a group); a missing role reports keycloak.IsNotFound.
	GetClientRole(ctx context.Context, clientUUID, roleName string) (*keycloak.ClientRole, error)
	// EnsureClientRole returns the client role, creating it first when it is
	// missing (idempotent). It reads before it creates, so an existing role on an
	// internal client such as realm-management, where Keycloak forbids the create,
	// still resolves. The group reconciler ensures the conferred role on the direct
	// clientId path, where no Client CR is responsible for creating the role.
	EnsureClientRole(ctx context.Context, clientUUID string, role keycloak.ClientRole) (*keycloak.ClientRole, error)
	// AssignClientRoleToGroup grants the client role to the group; re-assigning an
	// already-held role is idempotent on Keycloak's side.
	AssignClientRoleToGroup(ctx context.Context, groupID, clientUUID string, role keycloak.ClientRole) error
	// ListGroupClientRoles returns the client roles currently mapped to the group
	// for the given client, so the reconciler can prune roles no longer desired.
	ListGroupClientRoles(ctx context.Context, groupID, clientUUID string) ([]keycloak.ClientRole, error)
	// RemoveClientRoleFromGroup unassigns the client role from the group; removing
	// a role the group does not hold is idempotent on Keycloak's side.
	RemoveClientRoleFromGroup(ctx context.Context, groupID, clientUUID string, role keycloak.ClientRole) error

	// EnsureGroupPolicy converges the custodian policy, returning its ID and whether it mutated.
	EnsureGroupPolicy(ctx context.Context, permClientUUID string, policy keycloak.GroupPolicy) (string, bool, error)
	// EnsureScopePermission converges managed permission scopes and associations.
	EnsureScopePermission(ctx context.Context, permClientUUID string, permission keycloak.ScopePermission) (string, bool, error)
	// ListScopePermissions enumerates and hydrates every owned target permission.
	ListScopePermissions(ctx context.Context, permClientUUID, prefix string) ([]keycloak.ScopePermission, error)
	GetGroupPolicy(ctx context.Context, permClientUUID, id string) (*keycloak.GroupPolicy, error)
	// FindPolicyByName returns the UUID of the group policy with the exact name, or
	// "" when none exists — used to recover a policy's id after a 409 create so it
	// can be pruned later by id.
	FindPolicyByName(ctx context.Context, permClientUUID, name string) (string, error)
	// FindPermissionByName returns the UUID of the scope permission with the exact
	// name, or "" when none exists — the permission analog of FindPolicyByName.
	FindPermissionByName(ctx context.Context, permClientUUID, name string) (string, error)
	// DeleteScopePermissionIfExists deletes an FGAP v2 scope permission or group
	// policy by its UUID (Keycloak's generic policy endpoint deletes either),
	// treating an already-absent object as success — used to prune the delegation
	// for a custodian dropped from spec.custodians.
	DeleteScopePermissionIfExists(ctx context.Context, permClientUUID, permissionID string) error
}

// GroupClientFactory builds a GroupClient from a resolved Keycloak credential,
// the instance URL/realm, and the CA bundle the instance spec carries. The
// default factory returns a real *keycloak.Client; tests substitute a fake.
type GroupClientFactory func(cred *keycloakCredential, url, realm string, caBundle []byte) GroupClient

// NewGroupClient is the production GroupClientFactory.
func NewGroupClient(cred *keycloakCredential, url, realm string, caBundle []byte) GroupClient {
	return newClient(cred, url, realm, caBundle)
}

// Compile-time assertion that the real Keycloak client satisfies the reconciler's
// seam.
var _ GroupClient = (*keycloak.Client)(nil)

// GroupReconciler reconciles a keycloak.holos.run Group against the
// Keycloak realm of its referenced Instance: it ensures the nested group
// exists, confers the declared client roles, configures custodian delegation, and
// on delete runs a finalizer that deletes only a group it created. Status follows
// the Gateway-API convention and meaningful transitions emit Events.
type GroupReconciler struct {
	// Client is the manager's cached client for the Group CR and status,
	// and for resolving the referenced Instance and Client CRs.
	client.Client
	// APIReader is the manager's non-caching reader, used to Get the credential
	// Secret without a cluster-wide Secret cache.
	APIReader client.Reader
	// Recorder emits Kubernetes Events for created/adopted/failed/deleted
	// transitions.
	Recorder record.EventRecorder
	// Namespace is the controller's own namespace, where credential Secrets are
	// resolved. Defaults to DefaultControllerNamespace via controllerNamespace().
	Namespace string
	// NewClient builds the Keycloak client from a resolved credential. Defaults to
	// NewGroupClient; tests override it with a fake factory.
	NewClient GroupClientFactory
}

// Reconcile drives a Group toward its desired state. Loop shape: fetch CR
// → ensure finalizer → on delete run Keycloak delete then remove finalizer →
// resolve instance (+ReferenceGrant) → resolve credential →
// ensure/adopt the nested group (claim model) → confer client roles → configure
// custodian delegation → mark Ready. The reconciler is transparent: it manages
// exactly the group path, client IDs, and role names declared in the spec,
// reserving and refusing nothing on org-policy grounds. Recoverable
// errors map to a False condition with an actionable reason and a Warning event,
// and return an error so the request requeues with backoff.
func (r *GroupReconciler) Reconcile(ctx context.Context, req ctrl.Request) (result ctrl.Result, retErr error) {
	logger := log.FromContext(ctx)
	defer func() { recordReconcile(kindGroup, retErr) }()

	// Read the resource from the API server, not the cache: a cached copy can
	// lag the status the previous reconcile wrote, and a status computed from it
	// would overwrite that write, losing status.created.
	group := &keycloakv1alpha1.Group{}
	if err := r.APIReader.Get(ctx, req.NamespacedName, group); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if !group.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, logger, group)
	}

	if controllerutil.AddFinalizer(group, groupFinalizer) {
		if err := r.Update(ctx, group); err != nil {
			return ctrl.Result{}, fmt.Errorf("adding finalizer: %w", err)
		}
		return ctrl.Result{RequeueAfter: requeueImmediately}, nil
	}

	return r.reconcileNormal(ctx, logger, group)
}

// reconcileNormal resolves the instance and credential, then creates or adopts
// the Keycloak group and reconciles its roles and custodians. It provisions the
// group at exactly the declared spec.path, reserving and refusing no paths.
func (r *GroupReconciler) reconcileNormal(ctx context.Context, logger logr.Logger, group *keycloakv1alpha1.Group) (ctrl.Result, error) {
	instance, result, err := r.resolveInstance(ctx, group)
	if instance == nil || err != nil {
		return result, err
	}

	cred, err := resolveCredential(ctx, r.APIReader, r.Namespace, instance.Spec.CredentialsSecretRef)
	if err != nil {
		return r.handleCredentialError(ctx, group, err)
	}
	if err := keycloak.ValidateCABundle(instance.Spec.CABundle); err != nil {
		return r.fail(ctx, group, err)
	}

	kc := r.NewClient(cred, instance.Spec.URL, instance.Spec.Realm, instance.Spec.CABundle)

	// Claim model: a group this CR did not create and
	// does not already own is a Conflict unless spec.adopt opts in. Ownership is
	// recorded by status.Created. GET the group and branch.
	_, getErr := kc.GetGroupByPath(ctx, group.Spec.Path)
	recordKeycloakAPI(opGetGroupByPath, ignoreNotFound(getErr))
	switch {
	case keycloak.IsNotFound(getErr):
		return r.reconcileCreate(ctx, logger, kc, instance, group)
	case getErr == nil:
		return r.reconcileExisting(ctx, logger, kc, instance, group)
	default:
		return r.fail(ctx, group, fmt.Errorf("getting Keycloak group %q: %w", group.Spec.Path, getErr))
	}
}

// reconcileCreate provisions the nested group when the initial GET reported it
// absent. EnsureGroupByPathCreated reports whether THIS call created the leaf: a
// clean create records ownership (status.Created + the immutable status.GroupID)
// and reconciles roles/custodians. If the leaf already existed — a concurrent
// actor won the create race in the window after the not-found GET —
// EnsureGroupByPathCreated returns created=false, and the group is re-evaluated
// against the claim model (reconcileExisting: adopt or Conflict) rather than being
// silently seized despite spec.adopt=false.
func (r *GroupReconciler) reconcileCreate(ctx context.Context, logger logr.Logger, kc GroupClient, instance *keycloakv1alpha1.Instance, group *keycloakv1alpha1.Group) (ctrl.Result, error) {
	groupID, created, err := kc.EnsureGroupByPathCreatedWithAttributes(ctx, group.Spec.Path,
		map[string][]string{keycloak.OwnerUIDAttr: {string(group.UID)}})
	recordKeycloakAPI(opEnsureGroupByPath, err)
	if err != nil {
		return r.fail(ctx, group, fmt.Errorf("creating Keycloak group %q: %w", group.Spec.Path, err))
	}
	if !created {
		// Lost the create race: the group now exists but this CR did not create it.
		// Re-evaluate against the claim model rather than claiming ownership.
		return r.reconcileExisting(ctx, logger, kc, instance, group)
	}
	group.Status.Created = true
	group.Status.Adopted = false
	group.Status.GroupID = groupID
	return r.reconcileMembershipThenSucceed(ctx, logger, kc, instance, group, groupID, true, ReasonCreated,
		fmt.Sprintf("created Keycloak group %q", group.Spec.Path))
}

// reconcileExisting handles a Keycloak group that already exists. When this CR
// already owns it (status.Created) it verifies the group's immutable UUID still
// matches status.GroupID — a mismatch means the original group was deleted and a
// foreign group recreated at the same path, which is a Conflict (never reconciled
// or deleted) rather than a silent seizure. Otherwise it adopts (spec.adopt,
// status.Adopted=true, never deleted on removal) or records a terminal Conflict.
func (r *GroupReconciler) reconcileExisting(ctx context.Context, logger logr.Logger, kc GroupClient, instance *keycloakv1alpha1.Instance, group *keycloakv1alpha1.Group) (ctrl.Result, error) {
	groupID, err := r.resolveGroupID(ctx, kc, group)
	if err != nil {
		return r.fail(ctx, group, err)
	}

	// Read the owner marker of every group this resource did not adopt: it
	// tells a group this resource created from a foreign one when the status
	// write that recorded the create was lost, and shows a created group that
	// still needs the marker.
	marked := false
	if !group.Status.Adopted {
		current, err := kc.GetGroup(ctx, groupID)
		recordKeycloakAPI(opGetGroup, err)
		if err != nil {
			return r.fail(ctx, group, fmt.Errorf("reading Keycloak group %q: %w", group.Spec.Path, err))
		}
		marked = keycloak.AttributeValue(current.Attributes, keycloak.OwnerUIDAttr) == string(group.UID)
	}
	if !group.Status.Created && !group.Status.Adopted && marked {
		// The group carries this resource's UID: this resource created it, and
		// the status write that recorded the create was lost. Claim it as created.
		group.Status.Created = true
		group.Status.GroupID = groupID
		return r.reconcileMembershipThenSucceed(ctx, logger, kc, instance, group, groupID, false, ReasonCreated,
			fmt.Sprintf("reconciled Keycloak group %q, which carries this resource's %s attribute", group.Spec.Path, keycloak.OwnerUIDAttr))
	}

	// Already claimed by this CR (created or adopted): confirm the group at the path
	// is still the same object (UUID match) before reconciling it. The check applies
	// to both outcomes — an adopted group can be deleted and a foreign one recreated
	// at the same path just as a created one can, and reconciling roles/custodians
	// onto the replacement would be a silent seizure.
	if group.Status.Created || group.Status.Adopted {
		if group.Status.GroupID != "" && group.Status.GroupID != groupID {
			return r.groupReplaced(ctx, logger, group, groupID)
		}
		group.Status.GroupID = groupID
		if group.Status.Created && !marked {
			// A group created before the marker existed, or whose marker was
			// removed out of band. The marker records ownership, not declared
			// state, so writing it is not stamped as a mutation, and a failure
			// to write it is logged and counted but does not make the resource
			// unready: status still records the create, and the next reconcile
			// tries again.
			err := kc.SetGroupAttribute(ctx, groupID, keycloak.OwnerUIDAttr, string(group.UID))
			recordKeycloakAPI(opSetGroupAttribute, err)
			if err != nil {
				logger.Error(err, "marking Keycloak group as created by this resource",
					"path", group.Spec.Path, "attribute", keycloak.OwnerUIDAttr)
			}
		}
		reason, message := ReasonCreated, fmt.Sprintf("reconciled Keycloak group %q", group.Spec.Path)
		if group.Status.Adopted {
			reason = ReasonAdopted
		}
		return r.reconcileMembershipThenSucceed(ctx, logger, kc, instance, group, groupID, false, reason, message)
	}

	if group.Spec.Adopt {
		group.Status.Created = false
		group.Status.Adopted = true
		group.Status.GroupID = groupID
		return r.reconcileMembershipThenSucceed(ctx, logger, kc, instance, group, groupID, false, ReasonAdopted,
			fmt.Sprintf("adopted existing Keycloak group %q", group.Spec.Path))
	}

	message := fmt.Sprintf("Keycloak group %q already exists and was not created by this resource; set spec.adopt to claim it", group.Spec.Path)
	return r.recordConflict(ctx, logger, group, message)
}

// groupReplaced records a Conflict when the group at the spec path no longer
// carries the UUID this CR created (status.GroupID) — the original group was
// deleted and a foreign one recreated at the same path. The replacement is never
// reconciled into or deleted; an operator must resolve the collision.
func (r *GroupReconciler) groupReplaced(ctx context.Context, logger logr.Logger, group *keycloakv1alpha1.Group, actualID string) (ctrl.Result, error) {
	message := fmt.Sprintf("Keycloak group %q now has UUID %q but this resource created UUID %q; the group was replaced out of band and is not reconciled or deleted", group.Spec.Path, actualID, group.Status.GroupID)
	return r.recordConflict(ctx, logger, group, message)
}

// recordConflict sets a terminal Conflict condition and emits a Warning, writing
// status only on a change so an already-recorded conflict does not spin a watch
// loop.
func (r *GroupReconciler) recordConflict(ctx context.Context, logger logr.Logger, group *keycloakv1alpha1.Group, message string) (ctrl.Result, error) {
	changed := setConflict(&group.Status.Conditions, message, group.Generation)
	changed = changed || group.Status.ObservedGeneration != group.Generation
	if !changed {
		return ctrl.Result{}, nil
	}
	r.Recorder.Event(group, corev1.EventTypeWarning, ReasonConflict, message)
	logger.Info("Group conflict", "path", group.Spec.Path)
	if err := r.updateStatus(ctx, group); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

// resolveGroupID looks up the leaf group's UUID by its full path.
func (r *GroupReconciler) resolveGroupID(ctx context.Context, kc GroupClient, group *keycloakv1alpha1.Group) (string, error) {
	g, err := kc.GetGroupByPath(ctx, group.Spec.Path)
	recordKeycloakAPI(opGetGroupByPath, err)
	if err != nil {
		return "", fmt.Errorf("resolving Keycloak group %q: %w", group.Spec.Path, err)
	}
	return g.ID, nil
}

// reconcileMembershipThenSucceed reconciles the declared client roles and
// custodian delegation to their desired sets (assigning new ones AND pruning ones
// dropped from the spec), then marks the resource Ready. It is the single funnel
// every success path runs so roles and custodians are reconciled only after the
// group itself is provisioned. The pruning is what makes conferral
// reconcile-to-desired-set rather than add-only: a role or custodian removed from
// the spec is actively unassigned in Keycloak so a downgrade in Kubernetes does
// not leave a stale privilege active.
func (r *GroupReconciler) reconcileMembershipThenSucceed(ctx context.Context, logger logr.Logger, kc GroupClient, instance *keycloakv1alpha1.Instance, group *keycloakv1alpha1.Group, groupID string, created bool, reason, message string) (ctrl.Result, error) {
	// Snapshot the ownership/managed-set status fields before reconciling so a
	// change to any of them (e.g. a GroupID backfill on an already-current object,
	// or a pruned role/custodian) is persisted even when Ready and observedGeneration
	// are unchanged — without this, succeed() would skip the write on a steady-state
	// reconcile and lose the ownership/managed-set record.
	beforeGroupID := group.Status.GroupID
	beforeRoles := append([]string(nil), group.Status.ManagedClientRoles...)
	beforeCustodians := append([]string(nil), group.Status.ManagedCustodians...)

	roleMutated, err := r.conferClientRoles(ctx, kc, group, groupID)
	if err != nil {
		return r.fail(ctx, group, err, created || roleMutated)
	}
	custodianMutated, err := r.configureCustodians(ctx, kc, group, groupID)
	if err != nil {
		return r.fail(ctx, group, err, created || roleMutated || custodianMutated)
	}

	extraChanged := beforeGroupID != group.Status.GroupID ||
		!equalStrings(beforeRoles, group.Status.ManagedClientRoles) ||
		!equalStrings(beforeCustodians, group.Status.ManagedCustodians)
	mutated := created || roleMutated || custodianMutated
	if mutated {
		r.stampMutation(group)
	}
	now := metav1.Now()
	group.Status.LastValidatedTime = &now
	return r.succeed(ctx, logger, group, reason, message, extraChanged)
}

// equalStrings reports whether two string slices are element-wise equal.
func equalStrings(a, b []string) bool {
	return ctrlshared.StringSlicesEqual(a, b)
}

// stringSet is a small ordered-output set used to track managed-side-effect status
// entries as each external mutation succeeds, so a mid-reconcile failure leaves the
// status reflecting exactly what currently exists in Keycloak.
type stringSet struct {
	m map[string]bool
}

func newStringSet(items []string) *stringSet {
	s := &stringSet{m: make(map[string]bool, len(items))}
	for _, i := range items {
		s.m[i] = true
	}
	return s
}

func (s *stringSet) add(item string)    { s.m[item] = true }
func (s *stringSet) remove(item string) { delete(s.m, item) }

// sorted returns the set's members in deterministic (sorted) order, or nil when
// empty so the status field round-trips as omitempty.
func (s *stringSet) sorted() []string {
	if len(s.m) == 0 {
		return nil
	}
	out := make([]string, 0, len(s.m))
	for k := range s.m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// conferClientRoles reconciles the group's client-role assignments to the desired
// set declared in spec.clientRoles: it assigns every declared (client, role) and
// unassigns any role this CR previously managed (recorded in
// status.managedClientRoles) that is no longer desired — so a role removed from
// the spec is actively revoked rather than left active (the add-only gap). Each
// declared entry resolves its target clientId (a same-namespace Client CR
// via clientRef, or a named clientId directly via clientId), finds the OIDC
// client, gets the named client role, and assigns it (the join that makes a member
// of the group hold the client role the client's role mapper emits into the groups
// claim). The conferral is transparent: a clientRoles[] entry may name any
// client by clientId and confer any role name — no client or role is reserved or
// refused on org-policy grounds. status.managedClientRoles is rewritten
// to the new desired set so the next reconcile knows what it owns.
func (r *GroupReconciler) conferClientRoles(ctx context.Context, kc GroupClient, group *keycloakv1alpha1.Group, groupID string) (bool, error) {
	mutated := false
	// Resolve the desired roles, keyed by managedRoleKey (the NUL-separated
	// "<clientId>\x00<role>" encoding), to the OIDC client UUID and the role
	// representation needed to assign or remove them.
	type roleTarget struct {
		clientUUID string
		role       keycloak.ClientRole
	}
	desired := map[string]roleTarget{}
	desiredKeys := make([]string, 0, len(group.Spec.ClientRoles))
	for _, ref := range group.Spec.ClientRoles {
		clientID, err := r.resolveClientID(ctx, group.Namespace, ref)
		if err != nil {
			return mutated, err
		}
		// The direct clientId path names a client that may have no Client CR
		// of its own (e.g. a platform client), so this reconciler ensures the conferred
		// role exists below. The clientRef path defers role creation to the referenced
		// Client's own reconciler (get-only resolution). Either path may name
		// any client and confer any role name — conferral is transparent.
		directTarget := ref.ClientID != ""
		oidc, err := kc.FindClientByClientID(ctx, clientID)
		recordKeycloakAPI(opFindClientByClientID, err)
		if err != nil {
			return mutated, fmt.Errorf("finding Keycloak client %q for role %q: %w", clientID, ref.Role, err)
		}
		if oidc == nil {
			return mutated, fmt.Errorf("no Keycloak client %q (from %s) exists", clientID, clientRefDescription(ref))
		}
		// Ensure the conferred role exists ONLY on the direct path. A client named
		// directly by clientId may have no Client CR to create the role, so
		// the group reconciler creates it (idempotent). For a clientRef target the
		// referenced Client's own reconciler owns its role vocabulary
		// (spec.clientRoles); the group must NOT silently expand it, so the role is
		// resolved get-only and a missing role is a hard error the operator fixes by
		// declaring it on the Client.
		var role *keycloak.ClientRole
		if directTarget {
			role, err = kc.EnsureClientRole(ctx, oidc.ID, keycloak.ClientRole{Name: ref.Role})
			recordKeycloakAPI(opCreateClientRole, err)
			if err != nil {
				return mutated, fmt.Errorf("ensuring client role %q on Keycloak client %q: %w", ref.Role, clientID, err)
			}
		} else {
			role, err = kc.GetClientRole(ctx, oidc.ID, ref.Role)
			recordKeycloakAPI(opGetClientRole, err)
			if err != nil {
				return mutated, fmt.Errorf("getting client role %q on Keycloak client %q: %w", ref.Role, clientID, err)
			}
		}
		key := managedRoleKey(clientID, ref.Role)
		desired[key] = roleTarget{clientUUID: oidc.ID, role: *role}
		desiredKeys = append(desiredKeys, key)
	}

	// Track the managed set as a live set seeded from what is already recorded, and
	// update it as each external side effect succeeds — adding a role the instant its
	// assignment lands and removing a stale one the instant its unassign lands. This
	// keeps status.managedClientRoles accurate even if a later step fails mid-loop:
	// an early-return on failure leaves status reflecting exactly the roles currently
	// bound, so a subsequent adopted-release prune (which trusts this set) does not
	// miss an already-assigned role (the partial-failure leak).
	// Canonicalize the recorded entries to the current NUL encoding before any
	// comparison against the (NUL-encoded) desired keys. A legacy "<clientId>/<role>"
	// entry must collapse onto the same key managedRoleKey produces for a still-desired
	// role; otherwise the legacy key would miss desired[prev] in the prune loop below
	// and revoke a role the spec still declares (the upgrade-path leak). A malformed
	// entry that does not decode is dropped here rather than carried forward.
	managed := newStringSet(canonicalManagedRoles(group.Status.ManagedClientRoles))
	defer func() { group.Status.ManagedClientRoles = managed.sorted() }()

	// Assign every desired role (idempotent on Keycloak's side).
	for _, key := range desiredKeys {
		t := desired[key]
		current, listErr := kc.ListGroupClientRoles(ctx, groupID, t.clientUUID)
		recordKeycloakAPI(opListGroupClientRoles, listErr)
		if listErr != nil {
			return mutated, fmt.Errorf("listing client roles on Keycloak group %q: %w", group.Spec.Path, listErr)
		}
		if !containsClientRole(current, t.role) {
			assignErr := kc.AssignClientRoleToGroup(ctx, groupID, t.clientUUID, t.role)
			recordKeycloakAPI(opAssignClientRole, assignErr)
			if assignErr != nil {
				return mutated, fmt.Errorf("assigning client role %q to Keycloak group %q: %w", t.role.Name, group.Spec.Path, assignErr)
			}
			mutated = true
		}
		managed.add(key)
	}

	// Prune roles this CR previously managed but that are no longer desired. Entries
	// are canonical NUL-encoded keys (see canonicalManagedRoles above), so a
	// still-desired role matches desired[prev] and is skipped; resolve the client and
	// remove the role only for entries the spec no longer declares.
	for _, prev := range managed.sorted() {
		if _, ok := desired[prev]; ok {
			continue
		}
		clientID, roleName, ok := splitManagedRole(prev)
		if !ok {
			managed.remove(prev)
			continue
		}
		oidc, err := kc.FindClientByClientID(ctx, clientID)
		recordKeycloakAPI(opFindClientByClientID, err)
		if err != nil {
			return mutated, fmt.Errorf("finding Keycloak client %q to prune role %q: %w", clientID, roleName, err)
		}
		if oidc == nil {
			// The client is gone; the role mapping went with it. Stop tracking it.
			managed.remove(prev)
			continue
		}
		role, err := kc.GetClientRole(ctx, oidc.ID, roleName)
		recordKeycloakAPI(opGetClientRole, ignoreNotFound(err))
		if keycloak.IsNotFound(err) {
			// The role no longer exists; nothing to remove.
			managed.remove(prev)
			continue
		}
		if err != nil {
			return mutated, fmt.Errorf("getting client role %q to prune on Keycloak client %q: %w", roleName, clientID, err)
		}
		rmErr := kc.RemoveClientRoleFromGroup(ctx, groupID, oidc.ID, *role)
		recordKeycloakAPI(opRemoveClientRole, rmErr)
		if rmErr != nil {
			return mutated, fmt.Errorf("unassigning stale client role %q from Keycloak group %q: %w", roleName, group.Spec.Path, rmErr)
		}
		mutated = true
		managed.remove(prev)
	}
	return mutated, nil
}

func containsClientRole(roles []keycloak.ClientRole, want keycloak.ClientRole) bool {
	for _, role := range roles {
		if role.ID != "" && want.ID != "" && role.ID == want.ID {
			return true
		}
		if role.Name == want.Name {
			return true
		}
	}
	return false
}

// managedRoleSep separates the clientId and role in a status.managedClientRoles
// entry. It is a NUL byte, which cannot appear in a Keycloak OIDC clientId or
// client-role name, so the encoding round-trips unambiguously even when the role
// name (now fully general) or the clientId (a URL) contains slashes.
// The earlier "<clientId>/<role>" encoding split on the LAST slash, which mis-split
// a role name containing a slash — resolving the wrong role on prune/release and
// leaving a stale Keycloak role mapping. splitManagedRole still accepts that legacy
// form for entries written before this fix (which, under the now-removed
// <project>-<leaf> exact-match guard, could only have had slash-free role names, so
// LastIndex was unambiguous for them).
const managedRoleSep = "\x00"

// managedRoleKey encodes a (clientId, role) pair into a status.managedClientRoles
// entry using the unambiguous NUL separator.
func managedRoleKey(clientID, role string) string {
	return clientID + managedRoleSep + role
}

// canonicalManagedRoles re-encodes recorded status.managedClientRoles entries to
// the current NUL encoding, so a legacy "<clientId>/<role>" entry collapses onto
// the exact key managedRoleKey produces for the same pair. Without this, after an
// upgrade a legacy entry for a still-desired role would not match the NUL-encoded
// desired key in the prune loop and the role would be revoked despite remaining in
// the spec. An entry that does not decode is dropped (it could not be acted on
// anyway). The result is de-duplicated by the caller's stringSet.
func canonicalManagedRoles(entries []string) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		clientID, role, ok := splitManagedRole(e)
		if !ok {
			continue
		}
		out = append(out, managedRoleKey(clientID, role))
	}
	return out
}

// splitManagedRole splits a managed-role key back into its clientId and role. It
// prefers the unambiguous NUL-separated encoding managedRoleKey writes; for a
// legacy "<clientId>/<role>" entry (no NUL) it falls back to splitting on the LAST
// slash, which is unambiguous for the slash-free role names the legacy guard
// permitted. It reports false for a malformed key.
func splitManagedRole(key string) (clientID, role string, ok bool) {
	if idx := strings.IndexByte(key, 0); idx >= 0 {
		if idx == 0 || idx == len(key)-1 {
			return "", "", false
		}
		return key[:idx], key[idx+1:], true
	}
	idx := strings.LastIndex(key, "/")
	if idx <= 0 || idx == len(key)-1 {
		return "", "", false
	}
	return key[:idx], key[idx+1:], true
}

// clientRefDescription renders a human-readable description of which field named
// the target client, for error messages (clientId X or clientRef Y).
func clientRefDescription(ref keycloakv1alpha1.ClientRoleReference) string {
	if ref.ClientID != "" {
		return fmt.Sprintf("clientId %q", ref.ClientID)
	}
	return fmt.Sprintf("clientRef %q", ref.ClientRef)
}

// resolveClientID resolves a ClientRoleReference to the underlying Keycloak
// clientId (see ClientRoleReference). When ref.ClientID is set it names the
// Keycloak clientId directly (e.g. conferring a role on a client that has no
// same-namespace Client CR, such as the platform Quay client). Otherwise
// ref.ClientRef names a same-namespace Client CR whose spec.clientId is
// the target, so the reference stays a valid Kubernetes object name even though
// the Keycloak clientId is a URL. The CRD CEL rule guarantees exactly one of the
// two is set. The controller reserves no client ID or role name; the
// conferral mechanics still differ by path (see conferClientRoles: the direct
// clientId path ensures the role exists, the clientRef path resolves it get-only).
func (r *GroupReconciler) resolveClientID(ctx context.Context, namespace string, ref keycloakv1alpha1.ClientRoleReference) (string, error) {
	if ref.ClientID != "" {
		return ref.ClientID, nil
	}
	clientRef := ref.ClientRef
	kclient := &keycloakv1alpha1.Client{}
	key := types.NamespacedName{Namespace: namespace, Name: clientRef}
	if err := r.Get(ctx, key, kclient); err != nil {
		if apierrors.IsNotFound(err) {
			return "", fmt.Errorf("client %s/%s referenced by clientRef does not exist", namespace, clientRef)
		}
		return "", fmt.Errorf("resolving Client %s/%s: %w", namespace, clientRef, err)
	}
	if kclient.Spec.ClientID == "" {
		return "", fmt.Errorf("client %s/%s has an empty spec.clientId", namespace, clientRef)
	}
	return kclient.Spec.ClientID, nil
}

// managedCustodianSep separates the fields of a status.managedCustodians entry,
// which records "<custodianPath>|<permissionID>|<policyID>" so a custodian dropped
// from spec.custodians can have its scope permission and group policy deleted by
// id on the next reconcile.
const managedCustodianSep = "|"

// Each target owns one group policy (OR of its custodians) and one membership
// permission. Shared read grants use a single union group policy: Keycloak's
// partial evaluator does not honor OR between separately associated policies.
const (
	custodianTargetPolicyPrefix     = "holos:custodians:"
	custodianTargetPermissionPrefix = "holos:membership:"
	custodianDirectoryPolicy        = "holos:custodian-directory"
	custodianUsersPermission        = "holos:custodian-users"
	custodianGroupsPermission       = "holos:custodian-groups"
)

func (r *GroupReconciler) configureCustodians(ctx context.Context, kc GroupClient, group *keycloakv1alpha1.Group, groupID string) (mutated bool, retErr error) {
	previous := parseManagedCustodians(group.Status.ManagedCustodians)
	if len(previous) == 0 && len(group.Spec.Custodians) == 0 {
		return false, nil
	}
	managed := map[string]managedCustodian{}
	for path, entry := range previous {
		managed[path] = entry
	}
	defer func() { group.Status.ManagedCustodians = serializeManagedCustodians(managed) }()
	permClient, err := kc.FindClientByClientID(ctx, adminPermissionsClientID)
	recordKeycloakAPI(opFindClientByClientID, err)
	if err != nil {
		return false, err
	}
	if permClient == nil {
		if len(group.Spec.Custodians) > 0 {
			return false, fmt.Errorf("the %q client is not present; FGAP v2 must be enabled to configure custodians", adminPermissionsClientID)
		}
		clear(managed)
		return false, nil
	}
	desired := map[string]bool{}
	members := map[string]keycloak.GroupPolicyMember{}
	for _, custodian := range group.Spec.Custodians {
		found, err := kc.GetGroupByPath(ctx, custodian.Path)
		recordKeycloakAPI(opGetGroupByPath, err)
		if err != nil {
			return mutated, fmt.Errorf("resolving custodian %q: %w", custodian.Path, err)
		}
		desired[custodian.Path] = true
		members[found.ID] = keycloak.GroupPolicyMember{ID: found.ID}
	}
	policyName := custodianTargetPolicyPrefix + group.Spec.Path
	permissionName := custodianTargetPermissionPrefix + group.Spec.Path
	if len(desired) > 0 {
		policyID, changed, err := kc.EnsureGroupPolicy(ctx, permClient.ID, keycloak.GroupPolicy{Name: policyName, Groups: sortedPolicyMembers(members)})
		recordKeycloakAPI(opEnsureGroupPolicy, err)
		mutated = mutated || changed
		if err != nil {
			return mutated, err
		}
		// Persist newly created policy ownership before any later permission can fail.
		for path := range desired {
			managed[path] = managedCustodian{path: path, policyID: policyID, permID: previous[path].permID}
		}
		permissionID, changed, err := kc.EnsureScopePermission(ctx, permClient.ID, keycloak.ScopePermission{Name: permissionName, ResourceType: "Groups", Resources: []string{groupID}, Scopes: []string{keycloak.ScopeManageMembership}, Policies: []string{policyID}})
		recordKeycloakAPI(opEnsureScopePermission, err)
		mutated = mutated || changed
		if err != nil {
			return mutated, err
		}
		for path := range desired {
			managed[path] = managedCustodian{path: path, policyID: policyID, permID: permissionID}
		}
	} else {
		changed, err := r.deleteCustodianObject(ctx, kc, permClient.ID, permissionName, false)
		mutated = mutated || changed
		if err != nil {
			return mutated, err
		}
		changed, err = r.deleteCustodianObject(ctx, kc, permClient.ID, policyName, true)
		mutated = mutated || changed
		if err != nil {
			return mutated, err
		}
	}
	// Remove legacy per-custodian permissions/policies on both upgrade and removal.
	// Names are recomputed: status IDs may refer to deleted/recreated objects.
	for path := range managed {
		for _, old := range []struct {
			name   string
			policy bool
		}{
			{fmt.Sprintf("holos:custodian-perm:%s:%s", group.Spec.Path, path), false},
			{fmt.Sprintf("holos:custodian-users:%s:%s", group.Spec.Path, path), false},
			{fmt.Sprintf("holos:custodian:%s:%s", group.Spec.Path, path), true},
		} {
			changed, err := r.deleteCustodianObject(ctx, kc, permClient.ID, old.name, old.policy)
			mutated = mutated || changed
			if err != nil {
				return mutated, err
			}
		}
	}
	changed, err := r.syncCustodianDirectory(ctx, kc, permClient.ID)
	mutated = mutated || changed
	if err != nil {
		return mutated, err
	}
	// Keep removed entries tracked until shared cleanup succeeds, so retrying a
	// failed last-custodian deletion still removes the shared authorization.
	for path := range managed {
		if !desired[path] {
			delete(managed, path)
		}
	}
	return mutated, nil
}

func sortedPolicyMembers(members map[string]keycloak.GroupPolicyMember) []keycloak.GroupPolicyMember {
	ids := make([]string, 0, len(members))
	for id := range members {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]keycloak.GroupPolicyMember, 0, len(ids))
	for _, id := range ids {
		out = append(out, members[id])
	}
	return out
}

func (r *GroupReconciler) deleteCustodianObject(ctx context.Context, kc GroupClient, clientID, name string, policy bool) (bool, error) {
	var id string
	var err error
	if policy {
		id, err = kc.FindPolicyByName(ctx, clientID, name)
	} else {
		id, err = kc.FindPermissionByName(ctx, clientID, name)
	}
	recordKeycloakAPI(opFindAuthz, err)
	if err != nil || id == "" {
		return false, err
	}
	err = kc.DeleteScopePermissionIfExists(ctx, clientID, id)
	recordKeycloakAPI(opDeleteScopePermission, err)
	return err == nil, err
}

// Shared read grants derive only from extant owned target permission/policy
// pairs, not orphan policies. The controller's single worker and deployment's
// leader election serialize this read/compute/write sequence within the realm.
func (r *GroupReconciler) syncCustodianDirectory(ctx context.Context, kc GroupClient, clientID string) (mutated bool, retErr error) {
	permissions, err := kc.ListScopePermissions(ctx, clientID, custodianTargetPermissionPrefix)
	recordKeycloakAPI(opFindAuthz, err)
	if err != nil {
		return false, err
	}
	members := map[string]keycloak.GroupPolicyMember{}
	resources := map[string]bool{}
	for _, permission := range permissions {
		if permission.ResourceType != "Groups" || len(permission.Resources) != 1 || len(permission.Policies) != 1 || len(permission.Scopes) != 1 || permission.Scopes[0] != keycloak.ScopeManageMembership {
			continue
		}
		policy, err := kc.GetGroupPolicy(ctx, clientID, permission.Policies[0])
		recordKeycloakAPI(opFindAuthz, err)
		if keycloak.IsNotFound(err) {
			continue
		}
		if err != nil {
			return mutated, err
		}
		expected := custodianTargetPolicyPrefix + strings.TrimPrefix(permission.Name, custodianTargetPermissionPrefix)
		if policy.Name != expected || len(policy.Groups) == 0 {
			continue
		}
		resources[permission.Resources[0]] = true
		for _, member := range policy.Groups {
			members[member.ID] = keycloak.GroupPolicyMember{ID: member.ID}
		}
	}
	if len(members) == 0 || len(resources) == 0 {
		for _, object := range []struct {
			name   string
			policy bool
		}{{custodianUsersPermission, false}, {custodianGroupsPermission, false}, {custodianDirectoryPolicy, true}} {
			changed, err := r.deleteCustodianObject(ctx, kc, clientID, object.name, object.policy)
			mutated = mutated || changed
			if err != nil {
				return mutated, err
			}
		}
		return mutated, nil
	}
	policyID, changed, err := kc.EnsureGroupPolicy(ctx, clientID, keycloak.GroupPolicy{Name: custodianDirectoryPolicy, Groups: sortedPolicyMembers(members)})
	recordKeycloakAPI(opEnsureGroupPolicy, err)
	mutated = mutated || changed
	if err != nil {
		return mutated, err
	}
	ids := make([]string, 0, len(resources))
	for id := range resources {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, permission := range []keycloak.ScopePermission{
		{Name: custodianGroupsPermission, ResourceType: "Groups", Resources: ids, Scopes: []string{keycloak.ScopeView}, Policies: []string{policyID}},
		{Name: custodianUsersPermission, ResourceType: "Users", Scopes: []string{keycloak.ScopeView, keycloak.ScopeManageGroupMembership}, Policies: []string{policyID}},
	} {
		_, changed, err := kc.EnsureScopePermission(ctx, clientID, permission)
		recordKeycloakAPI(opEnsureScopePermission, err)
		mutated = mutated || changed
		if err != nil {
			return mutated, err
		}
	}
	return mutated, nil
}

// managedCustodian is the parsed form of a status.managedCustodians entry.
type managedCustodian struct {
	path     string
	permID   string
	policyID string
}

// parseManagedCustodians decodes status.managedCustodians ("path|permID|policyID"
// entries) into a map keyed by custodian path.
func parseManagedCustodians(entries []string) map[string]managedCustodian {
	out := map[string]managedCustodian{}
	for _, e := range entries {
		parts := strings.Split(e, managedCustodianSep)
		if len(parts) != 3 || parts[0] == "" {
			continue
		}
		out[parts[0]] = managedCustodian{path: parts[0], permID: parts[1], policyID: parts[2]}
	}
	return out
}

// serializeManagedCustodians encodes the managed custodian set back to the
// "path|permID|policyID" status slice, sorted by path for stable, deterministic
// output (and nil when empty so the omitempty status field round-trips cleanly).
func serializeManagedCustodians(managed map[string]managedCustodian) []string {
	if len(managed) == 0 {
		return nil
	}
	paths := make([]string, 0, len(managed))
	for p := range managed {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		mc := managed[p]
		out = append(out, strings.Join([]string{mc.path, mc.permID, mc.policyID}, managedCustodianSep))
	}
	return out
}

// reconcileDelete runs the finalizer. Per the claim model the Keycloak group
// itself is deleted only when this CR created it (status.Created); an adopted group
// is released (the finalizer drops without deleting the group), so removing a CR
// that merely claimed a pre-existing group never destroys it. In BOTH cases the
// reconciler first revokes the side effects this CR added — the conferred client
// roles and FGAP custodian delegation — so deleting the CR does not leave stale
// privileges behind: a created group's delete cascades them, but an adopted group's
// release must prune them explicitly (it does not delete the surviving group). A
// Keycloak error during cleanup fails the reconcile and requeues, so the finalizer
// is not removed until cleanup succeeds.
func (r *GroupReconciler) reconcileDelete(ctx context.Context, logger logr.Logger, group *keycloakv1alpha1.Group) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(group, groupFinalizer) {
		return ctrl.Result{}, nil
	}
	if group.Spec.DeletionPolicy == keycloakv1alpha1.DeletionPolicyOrphan {
		r.Recorder.Event(group, corev1.EventTypeNormal, ReasonReleased,
			fmt.Sprintf("orphaned Keycloak group %q (deletionPolicy Orphan; nothing removed from Keycloak)", group.Spec.Path))
		return r.removeFinalizer(ctx, group)
	}

	// A Group with no record of a create or adoption first consults the owner
	// marker, in case the status write that recorded its create was lost
	// (deleteIfMarked); it never waits on an instance that does not resolve.
	// Drop the finalizer immediately whenever there is no Keycloak-side cleanup to
	// do, rather than resolving a Ready instance + credential (which would fail
	// forever and strand the CR undeletable). Nothing needs cleanup when:
	//   - the CR never created or adopted a group (blocked on a missing/not-ready
	//     instance, a denied ReferenceGrant, or a missing credential), OR
	//   - the CR adopted a group but added no side effects (no managed roles or
	//     custodians) — release is a no-op since an adopted group is never deleted.
	// A created group always needs its delete (and any custodian prune), so it is
	// never short-circuited here.
	noManaged := len(group.Status.ManagedClientRoles) == 0 && len(group.Status.ManagedCustodians) == 0
	deleteAdopted := group.Spec.DeletionPolicy == keycloakv1alpha1.DeletionPolicyDelete && group.Status.Adopted
	if !group.Status.Created && !deleteAdopted && noManaged {
		if !group.Status.Adopted {
			return r.deleteIfMarked(ctx, group)
		}
		return r.removeFinalizer(ctx, group)
	}

	// Both created and adopted groups need the credential to clean up in Keycloak
	// (delete the group, or prune the roles/custodians off an adopted group), so
	// resolve the instance and credential up front for either path.
	instance, result, err := r.resolveInstance(ctx, group)
	if instance == nil {
		// The instance is unresolvable (missing, not ready, or reference denied).
		// Do not strand the CR by dropping the finalizer when cleanup could not run;
		// resolveInstance has already surfaced the condition and requeues.
		return result, err
	}

	cred, err := resolveCredential(ctx, r.APIReader, r.Namespace, instance.Spec.CredentialsSecretRef)
	if err != nil {
		return r.handleCredentialError(ctx, group, err)
	}
	if err := keycloak.ValidateCABundle(instance.Spec.CABundle); err != nil {
		r.Recorder.Event(group, corev1.EventTypeWarning, ReasonKeycloakError, err.Error())
		return ctrl.Result{}, err
	}

	kc := r.NewClient(cred, instance.Spec.URL, instance.Spec.Realm, instance.Spec.CABundle)

	// The FGAP custodian delegation (the group policy and the scope permission)
	// lives on the admin-permissions client, NOT on the role group, so deleting it
	// does NOT cascade it. Prune the controller-added custodian delegation FIRST, on
	// every delete path (created, adopted, gone, or replaced), so it never leaks —
	// it is keyed by deterministic name + stored id, independent of the role group's
	// current existence.
	custodianMutated, err := r.pruneManagedCustodians(ctx, kc, group)
	if err != nil {
		return r.fail(ctx, group, err, custodianMutated)
	}
	if custodianMutated {
		r.stampMutation(group)
		if err := r.updateStatus(ctx, group); err != nil {
			return ctrl.Result{}, err
		}
	}

	// Resolve the group currently at the path. If it is gone there is nothing more to
	// clean up (its role mappings went with it); if its UUID no longer matches
	// status.GroupID, the original was replaced by a foreign group — release without
	// touching it (its role mappings, if any, belong to that foreign group).
	current, getErr := kc.GetGroupByPath(ctx, group.Spec.Path)
	recordKeycloakAPI(opGetGroupByPath, ignoreNotFound(getErr))
	switch {
	case keycloak.IsNotFound(getErr):
		return r.removeFinalizer(ctx, group)
	case getErr != nil:
		r.Recorder.Event(group, corev1.EventTypeWarning, ReasonKeycloakError,
			fmt.Sprintf("verifying Keycloak group %q before cleanup: %v", group.Spec.Path, getErr))
		return ctrl.Result{}, fmt.Errorf("verifying Keycloak group %q before cleanup: %w", group.Spec.Path, getErr)
	}
	if group.Status.GroupID != "" && current.ID != group.Status.GroupID {
		r.Recorder.Event(group, corev1.EventTypeNormal, ReasonReleased,
			fmt.Sprintf("released Keycloak group %q without changes (UUID %q no longer matches the claimed UUID %q; replaced by another actor)", group.Spec.Path, current.ID, group.Status.GroupID))
		return r.removeFinalizer(ctx, group)
	}

	deleteGroup := group.Status.Created || deleteAdopted
	if !deleteGroup {
		// Adopted group → release: prune the remaining side effect this CR added
		// (the conferred client roles), never deleting the surviving group the
		// platform did not create. (Custodians were already pruned above.)
		if err := r.pruneManagedClientRoles(ctx, kc, group, current.ID); err != nil {
			r.Recorder.Event(group, corev1.EventTypeWarning, ReasonKeycloakError, err.Error())
			return ctrl.Result{}, err
		}
		r.Recorder.Event(group, corev1.EventTypeNormal, ReasonReleased,
			fmt.Sprintf("released adopted Keycloak group %q (pruned controller-added roles and custodians, group not deleted)", group.Spec.Path))
		return r.removeFinalizer(ctx, group)
	}

	// Created group or explicitly-deleted adopted group → delete by the verified
	// UUID, not by path. A fresh by-path lookup here would reopen the window where
	// a foreign group recreated at the same path could be deleted.
	delErr := kc.DeleteGroup(ctx, current.ID)
	recordKeycloakAPI(opDeleteGroup, ignoreNotFound(delErr))
	if delErr != nil && !keycloak.IsNotFound(delErr) {
		r.Recorder.Event(group, corev1.EventTypeWarning, ReasonKeycloakError,
			fmt.Sprintf("deleting Keycloak group %q: %v", group.Spec.Path, delErr))
		return ctrl.Result{}, fmt.Errorf("deleting Keycloak group %q: %w", group.Spec.Path, delErr)
	}

	r.Recorder.Event(group, corev1.EventTypeNormal, "Deleted",
		fmt.Sprintf("deleted Keycloak group %q", group.Spec.Path))
	return r.removeFinalizer(ctx, group)
}

// deleteIfMarked runs the finalizer of a Group whose status records neither a
// create nor an adoption and no managed roles or custodians: never
// provisioned, in Conflict, or a create whose status write was lost. When the
// Keycloak group at the path carries this resource's UID in OwnerUIDAttr, this
// resource created it, and it is deleted as a created group. Any other group is
// left alone. When the Instance or credential does not resolve, the marker
// cannot be read and the finalizer is dropped without touching Keycloak, as
// before the marker existed.
func (r *GroupReconciler) deleteIfMarked(ctx context.Context, group *keycloakv1alpha1.Group) (ctrl.Result, error) {
	cleanup, err := resolveMarkerCleanup(ctx, r.Client, r.APIReader, r.Namespace, "Group", group, group.Spec.InstanceRef)
	if err != nil {
		return ctrl.Result{}, err
	}
	if cleanup == nil {
		return r.removeFinalizer(ctx, group)
	}
	kc := r.NewClient(cleanup.cred, cleanup.instance.Spec.URL, cleanup.instance.Spec.Realm, cleanup.instance.Spec.CABundle)
	byPath, err := kc.GetGroupByPath(ctx, group.Spec.Path)
	recordKeycloakAPI(opGetGroupByPath, ignoreNotFound(err))
	if keycloak.IsNotFound(err) {
		return r.removeFinalizer(ctx, group)
	}
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("reading Keycloak group %q before cleanup: %w", group.Spec.Path, err)
	}
	current, err := kc.GetGroup(ctx, byPath.ID)
	recordKeycloakAPI(opGetGroup, ignoreNotFound(err))
	if keycloak.IsNotFound(err) {
		return r.removeFinalizer(ctx, group)
	}
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("reading Keycloak group %q before cleanup: %w", group.Spec.Path, err)
	}
	if keycloak.AttributeValue(current.Attributes, keycloak.OwnerUIDAttr) != string(group.UID) {
		return r.removeFinalizer(ctx, group)
	}
	delErr := kc.DeleteGroup(ctx, current.ID)
	recordKeycloakAPI(opDeleteGroup, ignoreNotFound(delErr))
	if delErr != nil && !keycloak.IsNotFound(delErr) {
		r.Recorder.Event(group, corev1.EventTypeWarning, ReasonKeycloakError,
			fmt.Sprintf("deleting Keycloak group %q: %v", group.Spec.Path, delErr))
		return ctrl.Result{}, fmt.Errorf("deleting Keycloak group %q: %w", group.Spec.Path, delErr)
	}
	r.Recorder.Event(group, corev1.EventTypeNormal, "Deleted",
		fmt.Sprintf("deleted Keycloak group %q, which carries this resource's %s attribute", group.Spec.Path, keycloak.OwnerUIDAttr))
	return r.removeFinalizer(ctx, group)
}

// pruneManagedClientRoles revokes every client role this CR conferred
// (status.managedClientRoles) from the group identified by groupID, then clears the
// managed-roles status. It is used on adopted release, where the surviving group is
// not deleted so its role mappings must be removed explicitly. (For a created group
// the group delete cascades its role mappings, so this is not called there.) The
// caller persists the cleared status by removing the finalizer.
func (r *GroupReconciler) pruneManagedClientRoles(ctx context.Context, kc GroupClient, group *keycloakv1alpha1.Group, groupID string) error {
	for _, entry := range group.Status.ManagedClientRoles {
		clientID, roleName, ok := splitManagedRole(entry)
		if !ok {
			continue
		}
		oidc, err := kc.FindClientByClientID(ctx, clientID)
		recordKeycloakAPI(opFindClientByClientID, err)
		if err != nil {
			return fmt.Errorf("finding Keycloak client %q to revoke role %q on release: %w", clientID, roleName, err)
		}
		if oidc == nil {
			continue
		}
		role, err := kc.GetClientRole(ctx, oidc.ID, roleName)
		recordKeycloakAPI(opGetClientRole, ignoreNotFound(err))
		if keycloak.IsNotFound(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("getting client role %q to revoke on release: %w", roleName, err)
		}
		rmErr := kc.RemoveClientRoleFromGroup(ctx, groupID, oidc.ID, *role)
		recordKeycloakAPI(opRemoveClientRole, rmErr)
		if rmErr != nil {
			return fmt.Errorf("revoking client role %q from Keycloak group %q on release: %w", roleName, group.Spec.Path, rmErr)
		}
	}
	group.Status.ManagedClientRoles = nil
	return nil
}

// pruneManagedCustodians deletes every FGAP v2 custodian delegation this CR created
// (status.managedCustodians — the scope permission + group policy on the
// admin-permissions client), then clears the managed-custodians status. It is
// group-independent: the FGAP objects live on the admin-permissions client, NOT on
// the role group, so deleting the role group does not cascade them — they must be
// pruned explicitly on EVERY delete path (created, adopted, gone, or replaced) or
// they leak. The caller persists the cleared status by removing the finalizer.
func (r *GroupReconciler) pruneManagedCustodians(ctx context.Context, kc GroupClient, group *keycloakv1alpha1.Group) (bool, error) {
	// Reuse the same revocation path for spec removal and every finalizer path.
	desired := group.Spec.Custodians
	group.Spec.Custodians = nil
	defer func() { group.Spec.Custodians = desired }()
	return r.configureCustodians(ctx, kc, group, "")
}

// resolveInstance resolves the Instance referenced by the group's
// instanceRef. When the reference crosses a namespace boundary it enforces a
// security.holos.run ReferenceGrant in the instance's namespace; a denied
// reference sets Ready=False (reason ReferenceNotGranted) and requeues. A missing
// or not-yet-Ready instance sets Ready=False (reason InstanceNotReady) and
// requeues. On success it returns the resolved instance and a zero result; on any
// non-success path it returns a nil instance plus the result/error the caller
// should return verbatim.
func (r *GroupReconciler) resolveInstance(ctx context.Context, group *keycloakv1alpha1.Group) (*keycloakv1alpha1.Instance, ctrl.Result, error) {
	ref := group.Spec.InstanceRef
	instanceNamespace := ref.Namespace
	if instanceNamespace == "" {
		instanceNamespace = group.Namespace
	}

	// Cross-namespace reference: require a ReferenceGrant in the instance namespace.
	if instanceNamespace != group.Namespace {
		allowed, err := referencegrant.Allowed(ctx, r.Client,
			referencegrant.FromRef{
				Group:     keycloakv1alpha1.GroupVersion.Group,
				Kind:      "Group",
				Namespace: group.Namespace,
			},
			referencegrant.ToRef{
				Group:     keycloakv1alpha1.GroupVersion.Group,
				Kind:      "Instance",
				Namespace: instanceNamespace,
				Name:      ref.Name,
			},
		)
		if err != nil {
			return nil, ctrl.Result{}, fmt.Errorf("checking ReferenceGrant for Instance %s/%s: %w", instanceNamespace, ref.Name, err)
		}
		if !allowed {
			// A missing grant is recoverable: creating the grant later must unblock
			// the group. Use notReady (recoverable, requeue + watch-driven recovery),
			// not reject (terminal), so it self-heals when the grant appears.
			message := fmt.Sprintf("cross-namespace reference to Instance %s/%s is not authorized by a security.holos.run ReferenceGrant", instanceNamespace, ref.Name)
			result, rerr := r.notReady(ctx, group, ReasonReferenceNotGranted, message)
			return nil, result, rerr
		}
	}

	instance := &keycloakv1alpha1.Instance{}
	key := types.NamespacedName{Namespace: instanceNamespace, Name: ref.Name}
	if err := r.Get(ctx, key, instance); err != nil {
		if apierrors.IsNotFound(err) {
			message := fmt.Sprintf("referenced Instance %s/%s does not exist", instanceNamespace, ref.Name)
			result, rerr := r.notReady(ctx, group, ReasonInstanceNotReady, message)
			return nil, result, rerr
		}
		return nil, ctrl.Result{}, fmt.Errorf("resolving Instance %s/%s: %w", instanceNamespace, ref.Name, err)
	}
	if !instanceReady(instance) {
		message := fmt.Sprintf("referenced Instance %s/%s is not Ready", instanceNamespace, ref.Name)
		result, rerr := r.notReady(ctx, group, ReasonInstanceNotReady, message)
		return nil, result, rerr
	}
	return instance, ctrl.Result{}, nil
}

// instanceReady reports whether the Instance's Ready condition is True AND
// reflects the instance's current generation. Requiring the condition's
// observedGeneration to match the instance generation prevents a stale Ready=True
// (left over from an older spec whose new URL/realm/credential has not been
// accepted yet) from letting a group reconcile against an unverified instance.
func instanceReady(instance *keycloakv1alpha1.Instance) bool {
	return ctrlshared.GenerationReady(instance.Status.Conditions, ConditionReady, instance.Generation)
}

// succeed stamps Ready/Programmed/Accepted true, emits a Normal event, and writes
// status only when something actually changed — a condition flipped,
// observedGeneration advanced, or extraChanged is set. extraChanged is load-bearing
// for the ownership/managed-set status fields (GroupID, ManagedClientRoles,
// ManagedCustodians): a backfill or prune that does not flip Ready or bump the
// generation must still be persisted, otherwise the round-1 ownership/pruning fixes
// would be silently dropped on an already-current object.
func (r *GroupReconciler) succeed(ctx context.Context, logger logr.Logger, group *keycloakv1alpha1.Group, reason, message string, extraChanged bool) (ctrl.Result, error) {
	validationChanged := true
	changed := markReady(&group.Status.Conditions, reason, message, group.Generation)
	changed = changed || extraChanged || validationChanged || group.Status.ObservedGeneration != group.Generation
	if !changed {
		return ctrl.Result{RequeueAfter: keycloakExternalResourceResync}, nil
	}
	r.Recorder.Event(group, corev1.EventTypeNormal, reason, message)
	logger.Info("reconciled Group", "path", group.Spec.Path, "reason", reason)
	if err := r.updateStatus(ctx, group); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: keycloakExternalResourceResync}, nil
}

func (r *GroupReconciler) stampMutation(group *keycloakv1alpha1.Group) {
	now, reason, drift := ctrlshared.MutationStamp(group.Status.ObservedGeneration, group.Generation, groupReady(group), false)
	group.Status.LastMutatedTime = &now
	group.Status.LastMutationReason = keycloakv1alpha1.MutationReason(reason)
	if drift {
		group.Status.LastDriftTime = &now
	}
}

// notReady records a recoverable not-ready condition (Programmed/Ready False,
// Accepted untouched) for a declarative dependency that is not yet satisfied — the
// referenced Instance is missing or not Ready, or a cross-namespace
// ReferenceGrant is absent — and requeues on the requeueDependency backoff so the
// reconcile retries once the dependency appears (backstopping the watch-driven
// recovery SetupWithManager wires). It writes status + emits a Warning only on a
// change, so a persistently-unsatisfied dependency does not re-emit identical
// events on every retry.
func (r *GroupReconciler) notReady(ctx context.Context, group *keycloakv1alpha1.Group, reason, message string) (ctrl.Result, error) {
	if changed := markNotReady(&group.Status.Conditions, reason, message, group.Generation); changed {
		r.Recorder.Event(group, corev1.EventTypeWarning, reason, message)
		if err := r.updateStatus(ctx, group); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{RequeueAfter: requeueDependency}, nil
}

// handleCredentialError maps a credential-resolution error to a reconcile result,
// mirroring the instance reconciler: a missing Secret/key sets CredentialsNotFound
// and requeues; a transient API error requeues with backoff.
func (r *GroupReconciler) handleCredentialError(ctx context.Context, group *keycloakv1alpha1.Group, err error) (ctrl.Result, error) {
	if !isMissingCredential(err) {
		return ctrl.Result{}, err
	}
	if changed := markNotReady(&group.Status.Conditions, ReasonCredentialsNotFound, err.Error(), group.Generation); changed {
		r.Recorder.Event(group, corev1.EventTypeWarning, ReasonCredentialsNotFound, err.Error())
		if statusErr := r.updateStatus(ctx, group); statusErr != nil {
			return ctrl.Result{}, statusErr
		}
	}
	return ctrl.Result{}, err
}

// fail records a Keycloak error as a False condition + Warning event and returns
// the error so the request requeues with backoff, writing status only on a change.
func (r *GroupReconciler) fail(ctx context.Context, group *keycloakv1alpha1.Group, err error, mutation ...bool) (ctrl.Result, error) {
	mutated := len(mutation) > 0 && mutation[0]
	// Stamp while the previous Ready state is still available for drift attribution.
	if mutated {
		r.stampMutation(group)
	}
	changed := markNotReady(&group.Status.Conditions, ReasonKeycloakError, err.Error(), group.Generation)
	if changed {
		r.Recorder.Event(group, corev1.EventTypeWarning, ReasonKeycloakError, err.Error())
	}
	// A repeat of the same failure can follow a successful external mutation;
	// persist its provenance and managed IDs even when conditions did not change.
	if changed || mutated {
		if statusErr := r.updateStatus(ctx, group); statusErr != nil {
			log.FromContext(ctx).Error(statusErr, "updating status after Keycloak error")
		}
	}
	return ctrl.Result{}, err
}

// removeFinalizer drops the group finalizer and persists the change so the API
// server can delete the CR.
func (r *GroupReconciler) removeFinalizer(ctx context.Context, group *keycloakv1alpha1.Group) (ctrl.Result, error) {
	controllerutil.RemoveFinalizer(group, groupFinalizer)
	if err := r.Update(ctx, group); err != nil {
		return ctrl.Result{}, fmt.Errorf("removing finalizer: %w", err)
	}
	return ctrl.Result{}, nil
}

// updateStatus stamps observedGeneration and patches the status subresource from
// a live merge base.
func (r *GroupReconciler) updateStatus(ctx context.Context, group *keycloakv1alpha1.Group) error {
	base := group.DeepCopy()
	group.Status.ObservedGeneration = group.Generation
	return ctrlshared.PatchStatusFrom(ctx, r.APIReader, r.Client, base, group, "Group")
}

// SetupWithManager wires the reconciler into the manager.
func (r *GroupReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if r.APIReader == nil {
		r.APIReader = mgr.GetAPIReader()
	}
	if r.Recorder == nil {
		r.Recorder = mgr.GetEventRecorderFor("group-controller")
	}
	if r.Namespace == "" {
		r.Namespace = controllerNamespace()
	}
	if r.NewClient == nil {
		r.NewClient = NewGroupClient
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&keycloakv1alpha1.Group{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		// Re-enqueue dependent groups when their referenced Instance changes
		// (e.g. it transitions to Ready), so a group blocked on InstanceNotReady
		// recovers promptly rather than only on the requeueDependency backoff.
		Watches(
			&keycloakv1alpha1.Instance{},
			handler.EnqueueRequestsFromMapFunc(r.groupsForInstance),
		).
		Complete(r)
}

// groupsForInstance maps a changed Instance to reconcile requests for
// every Group that references it. A group references the instance either
// in its own namespace (instanceRef.namespace empty) or cross-namespace
// (instanceRef.namespace set to the instance's namespace), so both forms are
// matched by name + effective namespace.
func (r *GroupReconciler) groupsForInstance(ctx context.Context, obj client.Object) []ctrlreconcile.Request {
	instance, ok := obj.(*keycloakv1alpha1.Instance)
	if !ok {
		return nil
	}
	var groups keycloakv1alpha1.GroupList
	if err := r.List(ctx, &groups); err != nil {
		log.FromContext(ctx).Error(err, "listing Groups to map an Instance change")
		return nil
	}
	var requests []ctrlreconcile.Request
	for i := range groups.Items {
		g := &groups.Items[i]
		refNamespace := g.Spec.InstanceRef.Namespace
		if refNamespace == "" {
			refNamespace = g.Namespace
		}
		if g.Spec.InstanceRef.Name == instance.Name && refNamespace == instance.Namespace {
			requests = append(requests, ctrlreconcile.Request{NamespacedName: types.NamespacedName{Namespace: g.Namespace, Name: g.Name}})
		}
	}
	return requests
}
