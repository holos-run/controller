package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ClientRoleReference names a client role a group confers on its members: the
// role named by Role scoped to a Keycloak client. A member of a group carrying
// this reference holds that client role, which reaches the named client's token
// via that client's per-client client-role mapper. It is shared by
// Group (the roles a group confers) and Client (the roles a
// client defines).
//
// The target client is named by EXACTLY ONE of ClientRef (a same-namespace
// Client CR) or ClientID (a Keycloak clientId directly). The reconciler is
// transparent: a reference may name ANY client and confer ANY role name
// — the controller reserves and refuses nothing on org-policy grounds. ClientID is
// the path for conferring a role on a client that has no same-namespace
// Client CR (e.g. a platform client such as the in-cluster Quay client
// https://quay.holos.internal), so the role surfaces in that client's token via its
// per-client client-role mapper.
//
// +kubebuilder:validation:XValidation:rule="has(self.clientRef) != has(self.clientId)",message="exactly one of clientRef or clientId must be set"
type ClientRoleReference struct {
	// ClientRef is the metadata.name of the Client resource the role is
	// scoped to — a Kubernetes object name, not the client's URL-shaped clientId.
	// The reconciler resolves the named Client CR in the referring
	// resource's namespace and derives the Keycloak clientId from its
	// spec.clientId, mirroring how a Repository resolves its OrganizationRef to an
	// Organization's spec.name (api/quay/v1alpha1). This keeps the reference a
	// valid object name even though the underlying Keycloak clientId is a URL.
	// Mutually exclusive with ClientID.
	//
	// +optional
	// +kubebuilder:validation:MinLength=1
	ClientRef string `json:"clientRef,omitempty"`

	// ClientID names the target Keycloak clientId directly (e.g.
	// https://quay.holos.internal), bypassing same-namespace Client CR
	// resolution. It is the mechanism for conferring a role on a client that has no
	// same-namespace Client CR (such as a platform client). It may name any
	// client and confer any role name — the controller reserves nothing.
	// Mutually exclusive with ClientRef.
	//
	// +optional
	// +kubebuilder:validation:MinLength=1
	ClientID string `json:"clientId,omitempty"`

	// Role is the client role name (e.g. owner, editor, viewer — the primitive
	// triad).
	//
	// +kubebuilder:validation:MinLength=1
	Role string `json:"role"`
}

// CustodianReference names a custodian group that may manage the membership of
// the group declaring it (the custodian-approved membership model).
// Members of the referenced custodian group may open the declaring group by ID
// or path through the Admin API and add or remove its memberships; they cannot
// list or search groups (see GroupSpec.Custodians). They may
// also view existing users throughout the realm and details of other delegated
// role groups to find membership candidates. Group rosters are not granted.
// Membership writes require both the candidate-user and target-group grants;
// delegation does not grant user administration or writes to other groups.
// The referent is a Keycloak group path; this API group does not depend on any
// Keycloak type.
type CustodianReference struct {
	// Path is the Keycloak group path of the custodian group whose members may
	// manage the declaring group's membership (e.g.
	// projects/my-project/custodians/owner).
	//
	// +kubebuilder:validation:MinLength=1
	Path string `json:"path"`
}

// GroupSpec defines the desired state of a Group: a (possibly
// nested) Keycloak group, the client roles its members hold, and the custodian
// group(s) that may manage its membership. Keycloak realm groups are a
// single global namespace while this CR is Kubernetes-namespaced, so ownership
// is tracked via a durable claim marker on status (the claim model quay.holos.run's
// Organization uses).
type GroupSpec struct {
	// Path is the group's full Keycloak group path (e.g.
	// projects/my-project/roles/owner). It is the group's durable identity and is
	// immutable: renaming it would target a different Keycloak group, breaking the
	// ownership claim. Use a nested path for the idiomatic
	// projects/<project>/roles/{owner,editor,viewer} layout.
	//
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="path is immutable"
	Path string `json:"path"`

	// InstanceRef references the Instance this group is provisioned in. A
	// cross-namespace reference (Namespace set to a different namespace) is gated
	// by a security.holos.run ReferenceGrant in the instance's namespace.
	InstanceRef InstanceReference `json:"instanceRef"`

	// ClientRoles optionally lists the client roles every member of this group
	// holds. Each entry names its target client by EXACTLY ONE of clientRef (a
	// same-namespace Client CR) or clientId (a Keycloak clientId directly —
	// the Quay use case, for the platform-reserved Quay client where no
	// tenant CR exists), plus the role name. A member of the group thereby holds the
	// named client roles, which reach the target client's token via that client's
	// per-client client-role mapper. The direct clientId path may name any
	// client and any role; the controller reserves nothing, though Keycloak
	// may refuse the mapping (with FGAP v2 enabled it refuses to map any
	// realm-management role unless the controller's credential is a realm
	// admin).
	// Cross-service relying parties key on the group name in the
	// shared groups claim, not on these roles.
	//
	// +optional
	// +listType=atomic
	ClientRoles []ClientRoleReference `json:"clientRoles,omitempty"`

	// Custodians optionally lists the custodian group(s) whose members may manage
	// this group's membership (the custodian model). An empty or omitted list
	// means no delegated custodian management is configured for this group.
	//
	// Custodians require Keycloak fine-grained admin permissions v2 (FGAP v2)
	// on the realm (adminPermissionsEnabled: true), because delegation is
	// written as policies and permissions on the realm's admin-permissions
	// client, which exists only when FGAP v2 is enabled. Without it the group
	// reports Ready=False and nothing is granted. Writing those policies needs
	// the realm-management manage-realm role on the controller's credential.
	// A group without custodians needs neither.
	//
	// A custodian reaches a delegated group by ID (GET /groups/{id}) or by
	// path (GET /group-by-path/...), not by search: listing and searching
	// groups (GET /groups, /groups/count, a parent's /children) answer 403.
	// Searching would take the realm-management query-groups role as well, and
	// with FGAP v2 enabled only a realm admin may map realm-management roles;
	// the controller is deliberately not given realm-admin.
	//
	// +optional
	// +listType=atomic
	Custodians []CustodianReference `json:"custodians,omitempty"`

	// Adopt opts in to taking ownership of a pre-existing, externally-created
	// Keycloak group at the same path (the claim model, as quay.holos.run's
	// Organization uses it). Default false: a group this CR did not create and
	// does not already own is a Conflict (Ready=False, reason Conflict) and is never
	// silently seized — Keycloak realm groups are a single global namespace while
	// this CR is Kubernetes-namespaced, so without this guard a namespaced tenant
	// CR could take over a platform or another tenant's group by path. Set adopt:
	// true to deliberately claim such a group. When this resource is deleted, an
	// adopted group is released unless deletionPolicy is Delete.
	//
	// +optional
	Adopt bool `json:"adopt,omitempty"`

	// DeletionPolicy controls how the controller handles the Keycloak group when
	// this resource is deleted. Delete removes the group after verifying the live
	// group still has the UUID recorded in status. Orphan leaves the group and all
	// controller-added Keycloak side effects untouched. When omitted, a group this
	// resource created is deleted, while an adopted group is released after
	// pruning the roles and custodian delegation added by this resource.
	//
	// +optional
	DeletionPolicy DeletionPolicy `json:"deletionPolicy,omitempty"`
}

// GroupStatus defines the observed state of a Group, following
// the Gateway-API status convention plus the durable ownership marker the claim
// model requires (as quay.holos.run's Organization does).
type GroupStatus struct {
	// Conditions represent the latest available observations of the group's
	// state.
	//
	// +optional
	// +listType=map
	// +listMapKey=type
	// +patchStrategy=merge
	// +patchMergeKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty" patchStrategy:"merge" patchMergeKey:"type"`

	// ObservedGeneration is the most recent generation observed for this
	// Group by the controller.
	//
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Created is the durable ownership marker of the claim model (as
	// quay.holos.run's Organization keeps it): it records whether this CR
	// created the Keycloak group (true) versus adopted or has not yet provisioned one (false). It is the controller-managed
	// owner record persisted on the resource's own status so it survives
	// controller restarts; the finalizer deletes the Keycloak group only when
	// Created is true, never an adopted group. A group this resource creates also
	// carries the attribute holos.run/owner-uid set to this resource's UID, so
	// the record of the create survives a lost status write: a group with that
	// attribute is treated as created by this resource, including by the
	// finalizer, and one carrying another UID is not.
	//
	// +optional
	Created bool `json:"created,omitempty"`

	// Adopted records whether this CR adopted a pre-existing Keycloak group at the
	// same path (spec.adopt: true) rather than creating it. An adopted group is
	// released, never deleted, on CR removal — so adoption is non-destructive to a
	// group the platform did not create. Created and Adopted are mutually
	// exclusive outcomes of the claim model.
	//
	// +optional
	Adopted bool `json:"adopted,omitempty"`

	// GroupID is the immutable Keycloak UUID of the group this CR provisioned or
	// adopted. It is the durable ownership identity the claim model verifies: a
	// Keycloak group path is reusable (a group can be deleted and a different one
	// recreated at the same path out of band), but its UUID is not, so before
	// reconciling an owned group or deleting it on finalization the controller
	// confirms the group currently at the path still carries this UUID. A mismatch
	// means the original group was replaced by a foreign group, which is treated as
	// a Conflict (and never deleted) rather than silently seized.
	//
	// +optional
	GroupID string `json:"groupID,omitempty"`

	// ManagedClientRoles records the client roles this CR has conferred on the
	// group, each an opaque controller-owned key encoding a (clientId, role) pair, so
	// a role dropped from spec.clientRoles is unassigned from the Keycloak group on
	// the next reconcile rather than left active (the conferral is reconciled to the
	// desired set, not add-only). The encoding is an internal detail and not a stable
	// API; do not parse these entries.
	//
	// +optional
	// +listType=atomic
	ManagedClientRoles []string `json:"managedClientRoles,omitempty"`

	// ManagedCustodians records the custodian group paths this CR has wired FGAP v2
	// delegation for, so a custodian dropped from spec.custodians has its
	// delegation removed from the aggregate policies and permissions on the next
	// reconcile rather than left able to manage membership. Delegation is
	// reconciled to the desired set, not add-only.
	//
	// +optional
	// +listType=atomic
	ManagedCustodians []string `json:"managedCustodians,omitempty"`

	// LastValidatedTime is the last time the controller successfully read
	// Keycloak and confirmed or restored the declared group state. It is not
	// advanced on failed remote reads or failed verification, so stale values
	// remain visible.
	//
	// +optional
	LastValidatedTime *metav1.Time `json:"lastValidatedTime,omitempty"`

	// LastMutatedTime is the last time the controller actually changed Keycloak
	// for this group, such as creating the group, assigning or removing a client
	// role, or changing custodian delegation.
	//
	// +optional
	LastMutatedTime *metav1.Time `json:"lastMutatedTime,omitempty"`

	// LastMutationReason classifies the cause of the last remote mutation. It is
	// written together with lastMutatedTime.
	//
	// +optional
	// +kubebuilder:validation:Enum=SpecChange;DriftRemediation
	LastMutationReason MutationReason `json:"lastMutationReason,omitempty"`

	// LastDriftTime is the last time the controller remediated out-of-band drift.
	// It is set with LastMutationReason=DriftRemediation and preserved across
	// later spec-driven mutations.
	//
	// +optional
	LastDriftTime *metav1.Time `json:"lastDriftTime,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced,categories={holos,keycloak}
// +kubebuilder:printcolumn:name="Path",type=string,JSONPath=`.spec.path`
// +kubebuilder:printcolumn:name="Instance",type=string,JSONPath=`.spec.instanceRef.name`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:printcolumn:name="Validated",type=date,priority=1,JSONPath=`.status.lastValidatedTime`

// Group is the Schema for the groups API. It manages a (possibly
// nested) Keycloak group, the client roles its members hold, and the custodian
// group(s) that may manage its membership.
type Group struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   GroupSpec   `json:"spec,omitempty"`
	Status GroupStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// GroupList contains a list of Group.
type GroupList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Group `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Group{}, &GroupList{})
}
