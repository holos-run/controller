package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Condition types surfaced on every substrate.holos.run kind's status, in the
// Gateway API vocabulary the other holos.run groups use.
const (
	// ConditionAccepted reports whether the spec was accepted and claimed by
	// this resource.
	ConditionAccepted = "Accepted"
	// ConditionProgrammed reports whether the desired state was written into
	// Substrate.
	ConditionProgrammed = "Programmed"
	// ConditionReady reports whether the resource is fully provisioned in
	// Substrate.
	ConditionReady = "Ready"
)

// Condition reasons surfaced on substrate.holos.run status conditions.
const (
	// ReasonCreated means the controller created the atespace.
	ReasonCreated = "Created"
	// ReasonAdopted means the atespace already existed and the controller took
	// it over.
	ReasonAdopted = "Adopted"
	// ReasonReconciled means Substrate reflects the spec.
	ReasonReconciled = "Reconciled"
	// ReasonCredentialsNotFound means the controller could not obtain a token
	// for Substrate's API.
	ReasonCredentialsNotFound = "CredentialsNotFound"
	// ReasonSubstrateError means a call to Substrate's API failed.
	ReasonSubstrateError = "SubstrateError"
	// ReasonDeleting means the controller is emptying and deleting the
	// atespace, and waits for Substrate to finish.
	ReasonDeleting = "Deleting"
	// ReasonConflict means an atespace of the resource's name exists in
	// Substrate, this resource has not recorded it as its own, and
	// spec.adopt is not set, so the controller leaves it alone.
	ReasonConflict = "Conflict"
)

// MutationReason classifies the cause of the last change the controller made
// in Substrate. The values are the ones every holos.run API group uses.
type MutationReason string

const (
	// MutationReasonSpecChange means the controller changed Substrate to match
	// a new spec generation.
	MutationReasonSpecChange MutationReason = "SpecChange"
	// MutationReasonDriftRemediation means the controller put back a change
	// made in Substrate while the spec was unchanged.
	MutationReasonDriftRemediation MutationReason = "DriftRemediation"
)

// DeletionPolicy controls what the controller does to the atespace in
// Substrate when the resource is deleted.
//
// +kubebuilder:validation:Enum=Delete;Orphan
type DeletionPolicy string

const (
	// DeletionPolicyDelete deletes the atespace's actor templates, actors and
	// tags, then the atespace.
	DeletionPolicyDelete DeletionPolicy = "Delete"
	// DeletionPolicyOrphan leaves the atespace and everything in it as it is.
	DeletionPolicyOrphan DeletionPolicy = "Orphan"
)

// Principal is a member of an atespace access policy binding, written as
// Substrate writes it: a kind prefix and an identity, such as
// user:system:serviceaccount:my-project:ate-client.
//
// +kubebuilder:validation:MinLength=6
// +kubebuilder:validation:MaxLength=512
// +kubebuilder:validation:Pattern=`^user:\S+$`
type Principal string

// AtespaceSpec is the desired state of an atespace in Substrate: who owns it,
// who edits it, and what happens to it when this resource is deleted. The
// atespace's name is this resource's metadata.name.
type AtespaceSpec struct {
	// Owners are the principals the controller binds to the owner role of the
	// atespace's access policy, named default. At least one is required. The
	// controller adds each one that is missing and leaves every other member
	// of the binding, so an owner added through Substrate's API stays. A
	// principal removed from this list is removed from the binding only if
	// the controller added it there; one that was already bound when this
	// list first named it is left in place.
	//
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=100
	// +listType=set
	Owners []Principal `json:"owners"`

	// Editors are the principals the controller binds to the editor role of
	// the atespace's access policy, with the same rules as owners. When
	// omitted, the controller binds no editor, and removes from the editor
	// binding only an editor it bound before.
	//
	// +optional
	// +kubebuilder:validation:MaxItems=100
	// +listType=set
	Editors []Principal `json:"editors,omitempty"`

	// Adopt opts in to taking over an atespace of this resource's name that
	// already exists in Substrate and that this resource has not recorded as
	// its own, with its actors, templates and access policy. It defaults to
	// false: without it, such an atespace is a Conflict, Ready is False, and
	// the controller neither changes it nor, when this resource is deleted,
	// deletes it. An atespace this resource created, or one it already
	// recorded as adopted (status.uid), stays its own whatever this field says.
	//
	// +optional
	Adopt bool `json:"adopt,omitempty"`

	// DeletionPolicy controls what happens to the atespace in Substrate when
	// this resource is deleted. Delete deletes the atespace's actor templates,
	// actors and tags, and then the atespace, whoever made them, but only the
	// atespace this resource created or adopted (status.uid): one it never
	// recorded is left. Orphan leaves
	// the atespace and everything in it, and removes only the finalizer, so
	// another resource of the same name can adopt it later. When omitted, the
	// behavior follows how the controller came to own the atespace: one this
	// resource created is deleted, and one it adopted is orphaned.
	//
	// +optional
	DeletionPolicy DeletionPolicy `json:"deletionPolicy,omitempty"`
}

// AtespaceBinding records the members of one access policy role the
// controller manages.
type AtespaceBinding struct {
	// Role is the access policy role, owner or editor.
	Role string `json:"role"`

	// Members are the principals the controller bound to the role.
	//
	// +listType=set
	Members []Principal `json:"members"`
}

// AtespaceStatus is the observed state of an atespace.
type AtespaceStatus struct {
	// Conditions are the current Accepted, Programmed and Ready observations.
	// They are omitted until the controller has reconciled the resource.
	//
	// +optional
	// +listType=map
	// +listMapKey=type
	// +patchStrategy=merge
	// +patchMergeKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty" patchStrategy:"merge" patchMergeKey:"type"`

	// ObservedGeneration is the latest metadata.generation the controller has
	// reconciled. It is omitted until the first status write.
	//
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// UID is the atespace's uid in Substrate. It is omitted until the
	// controller has created or adopted the atespace.
	//
	// +optional
	UID string `json:"uid,omitempty"`

	// Created records whether this resource created the atespace. True means
	// an omitted deletionPolicy deletes it; false means the atespace already
	// existed and was adopted, so an omitted deletionPolicy orphans it. It is
	// recorded once: an adopted atespace that is deleted in Substrate and made
	// again by the controller stays adopted. It is omitted until the
	// controller has recorded ownership.
	//
	// +optional
	Created *bool `json:"created,omitempty"`

	// ManagedBindings are the access policy members the controller itself
	// added, by role, and still keeps, as of the last successful reconcile.
	// A member listed here and no longer in the spec is removed from the
	// policy. A member the spec names that was already in the policy before
	// the controller bound it, such as one an owner added through the API,
	// is not listed, and is never removed. Omitted until the policy has been
	// reconciled, or while the controller has added no member.
	//
	// +optional
	// +listType=map
	// +listMapKey=role
	ManagedBindings []AtespaceBinding `json:"managedBindings,omitempty"`

	// LastValidatedTime is the last time the controller read Substrate and
	// confirmed or restored the atespace and its access policy. It is omitted
	// until the first successful validation.
	//
	// +optional
	LastValidatedTime *metav1.Time `json:"lastValidatedTime,omitempty"`

	// LastMutatedTime is the last time the controller changed Substrate for
	// this atespace: created it, or created or updated its access policy. It
	// is omitted until the first change.
	//
	// +optional
	LastMutatedTime *metav1.Time `json:"lastMutatedTime,omitempty"`

	// LastMutationReason says why the last change happened. It is written
	// with lastMutatedTime and omitted until the first change.
	//
	// +optional
	LastMutationReason MutationReason `json:"lastMutationReason,omitempty"`

	// LastDriftTime is the last time the controller put back a change made in
	// Substrate. It is omitted until the first such repair.
	//
	// +optional
	LastDriftTime *metav1.Time `json:"lastDriftTime,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced,categories={holos,substrate}
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Deletion",type=string,JSONPath=`.spec.deletionPolicy`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:printcolumn:name="Validated",type=date,priority=1,JSONPath=`.status.lastValidatedTime`
// +kubebuilder:validation:XValidation:rule="size(self.metadata.name) <= 63 && self.metadata.name.matches('^[a-z0-9]([-a-z0-9]*[a-z0-9])?$')",message="metadata.name is the atespace's name, and must be a DNS label of at most 63 characters"

// Atespace declares an atespace in Agent Substrate and its access policy,
// created, kept and deleted by the platform controller. The atespace's name
// is this resource's name.
//
// The controller serves this kind in one namespace only, the one it is
// configured with, because an atespace is global in Substrate and making one
// takes Substrate's global owner: the controller does not watch any other
// namespace, so an Atespace there has no status and changes nothing. Whoever
// may write an Atespace in that namespace may create, take over and delete
// any atespace.
//
// An atespace that already exists and that this resource did not create is
// a Conflict unless spec.adopt is set, so a resource of the same name as an
// atespace another tool made, such as one an instance of a
// ResourceGraphDefinition writes, cannot take it over or delete it. Substrate
// keeps no field an owner marker could go in, so the record of ownership is
// status.uid and status.created alone, and the controller reads the resource
// from the API server, not its cache, before it decides.
type Atespace struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Spec is the desired state of the atespace.
	Spec AtespaceSpec `json:"spec"`

	// Status is the observed state of the atespace.
	//
	// +optional
	Status AtespaceStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// AtespaceList contains a list of Atespace.
type AtespaceList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Atespace `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Atespace{}, &AtespaceList{})
}
