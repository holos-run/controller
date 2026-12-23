package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// GroupReference names the Group whose remote membership this
// binding manages. An omitted namespace defaults to the membership CR's
// namespace. Cross-namespace references are authorized by a security.holos.run
// ReferenceGrant in the Group's namespace.
type GroupReference struct {
	// Name is the metadata.name of the Group resource.
	//
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	// Namespace of the Group. When omitted the group is resolved in the
	// membership CR's namespace. When set to a different namespace, the reference
	// must be authorized by a security.holos.run ReferenceGrant in the group's
	// namespace.
	//
	// +optional
	Namespace string `json:"namespace,omitempty"`
}

// GroupMembershipMember declares one Keycloak user, by email, that
// should be a member of the referenced group. Users are provisioned separately by
// User; this Kind never creates users.
type GroupMembershipMember struct {
	// Email is the Keycloak user's email address.
	//
	// +kubebuilder:validation:MinLength=1
	Email string `json:"email"`
}

// ClientReference names a Client in the same namespace as the
// referrer or, with a security.holos.run ReferenceGrant, in another one.
type ClientReference struct {
	// Name is the metadata.name of the Client resource.
	//
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

	// Namespace of the Client. When omitted the client is resolved in the
	// referrer's namespace. When set to a different namespace, the reference
	// must be authorized by a security.holos.run ReferenceGrant in the client's
	// namespace.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=63
	Namespace string `json:"namespace,omitempty"`
}

// ServiceAccountMember declares the service account user of one Client
// as a member of the referenced group.
type ServiceAccountMember struct {
	// ClientRef names the Client whose service account user joins the group.
	// The Client must be Ready, must set serviceAccounts, and must reference the
	// same Instance as the membership.
	ClientRef ClientReference `json:"clientRef"`
}

// ManagedServiceAccountMember records one remote group membership of a
// Client's service account user that this CR owns.
type ManagedServiceAccountMember struct {
	// Client is the referenced Client as namespace/name, with the namespace
	// defaulted to the membership's namespace.
	//
	// +kubebuilder:validation:MinLength=1
	Client string `json:"client"`

	// UserID is the immutable Keycloak UUID of the client's service account
	// user.
	//
	// +kubebuilder:validation:MinLength=1
	UserID string `json:"userID"`
}

// ManagedGroupMember records one remote group membership this CR owns.
// The email ties the status entry back to spec.members, while userID lets the
// reconciler safely prune only the exact Keycloak user it previously added.
type ManagedGroupMember struct {
	// Email is the member email from spec.members.
	//
	// +kubebuilder:validation:MinLength=1
	Email string `json:"email"`

	// UserID is the immutable Keycloak UUID of the resolved user.
	//
	// +kubebuilder:validation:MinLength=1
	UserID string `json:"userID"`
}

// GroupMembershipSpec defines the desired state of one membership
// binding: a single target Group plus the users this CR should ensure are
// members of that group.
type GroupMembershipSpec struct {
	// InstanceRef references the Instance this membership is reconciled
	// against. It is immutable. The reconciler also requires the referenced
	// Group's instanceRef, after namespace defaulting, to match this value
	// exactly; a mismatch is Ready=False with reason InstanceMismatch and no
	// Keycloak mutation.
	//
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="instanceRef is immutable"
	InstanceRef InstanceReference `json:"instanceRef"`

	// GroupRef names the Group whose membership this CR manages. It is
	// immutable. An omitted namespace defaults to this CR's namespace; a
	// cross-namespace reference requires a security.holos.run ReferenceGrant in
	// the group's namespace.
	//
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="groupRef is immutable"
	GroupRef GroupReference `json:"groupRef"`

	// Members is the desired set of Keycloak users, by email, this CR should add
	// to the referenced group. A member email with no corresponding Keycloak user
	// reports Ready=False with reason MemberNotFound; users are not created here.
	//
	// +optional
	// +listType=map
	// +listMapKey=email
	Members []GroupMembershipMember `json:"members,omitempty"`

	// ServiceAccountMembers is the desired set of Client service account users
	// this CR should add to the referenced group, each named by a reference to
	// its Client. The controller reads the user with Keycloak's
	// service-account-user endpoint of the client. A member whose Client is
	// missing, not Ready, or does not set serviceAccounts reports Ready=False,
	// with reason ClientNotReady or ServiceAccountsDisabled, until it is; the
	// other members are still reconciled. A Client in another namespace needs a
	// security.holos.run ReferenceGrant in that namespace. An entry that names
	// the same Client as an earlier one is ignored. Members are removed and
	// finalized as members are.
	//
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=64
	ServiceAccountMembers []ServiceAccountMember `json:"serviceAccountMembers,omitempty"`

	// DeletionPolicy controls how the controller handles the group memberships
	// this resource manages when the resource is deleted. Delete removes the
	// managed memberships unless another membership resource still declares the
	// same user for the same group. Orphan leaves all Keycloak memberships
	// untouched. When omitted, the controller removes managed memberships, matching
	// Delete.
	//
	// A resource that is deleted after the ReferenceGrant for its instanceRef is
	// gone is released without a cleanup, whatever the policy, so that it does
	// not block the delete of its namespace. The controller names the members it
	// left in a Warning event and in its log. Delete the resource before the
	// grant to remove the memberships.
	//
	// +optional
	DeletionPolicy DeletionPolicy `json:"deletionPolicy,omitempty"`
}

// GroupMembershipStatus defines the observed state of a
// GroupMembership. It follows the Gateway-API status convention and the
// drift-observability timestamp contract for external-resource CRs.
type GroupMembershipStatus struct {
	// Conditions represent the latest available observations of the membership
	// binding's state.
	//
	// +optional
	// +listType=map
	// +listMapKey=type
	// +patchStrategy=merge
	// +patchMergeKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty" patchStrategy:"merge" patchMergeKey:"type"`

	// ObservedGeneration is the most recent generation observed for this
	// GroupMembership by the controller.
	//
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// GroupID is the immutable Keycloak UUID of the referenced group at the time
	// this membership was reconciled. It lets pruning and finalization verify
	// they are still touching the same remote group, not a replacement at the same
	// path.
	//
	// +optional
	GroupID string `json:"groupID,omitempty"`

	// ManagedMembers records the remote memberships this CR has added and may
	// later prune. The list is controller-owned; users should not edit it. Entries
	// are structured so the reconciler can match desired email identity to the
	// exact remote Keycloak user UUID without delimiter parsing.
	//
	// +optional
	// +listType=map
	// +listMapKey=email
	ManagedMembers []ManagedGroupMember `json:"managedMembers,omitempty"`

	// ManagedServiceAccountMembers records the service account memberships this
	// CR has added and may later prune, keyed by the namespace/name of the
	// Client. The list is controller-owned; users should not edit it.
	//
	// +optional
	// +listType=map
	// +listMapKey=client
	ManagedServiceAccountMembers []ManagedServiceAccountMember `json:"managedServiceAccountMembers,omitempty"`

	// LastValidatedTime is the last time the controller successfully read
	// Keycloak and confirmed or restored the declared membership state. It is not
	// advanced on failed remote reads or failed verification, so stale values
	// remain visible.
	//
	// +optional
	LastValidatedTime *metav1.Time `json:"lastValidatedTime,omitempty"`

	// LastMutatedTime is the last time the controller actually changed Keycloak
	// for this membership binding, such as adding or removing a member.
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
// +kubebuilder:printcolumn:name="Group",type=string,JSONPath=`.spec.groupRef.name`
// +kubebuilder:printcolumn:name="Instance",type=string,JSONPath=`.spec.instanceRef.name`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:printcolumn:name="Validated",type=date,priority=1,JSONPath=`.status.lastValidatedTime`

// GroupMembership is the Schema for the groupmemberships API.
// It manages the members this CR declares for one Group.
type GroupMembership struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   GroupMembershipSpec   `json:"spec,omitempty"`
	Status GroupMembershipStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// GroupMembershipList contains a list of GroupMembership.
type GroupMembershipList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []GroupMembership `json:"items"`
}

func init() {
	SchemeBuilder.Register(&GroupMembership{}, &GroupMembershipList{})
}
