package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// GroupAttributeSpec defines the desired state of one attribute value on a
// Keycloak group: a single target Group, an attribute key, and one value this
// CR ensures the key's list holds. Several GroupAttributes may name the same
// group and key; each adds and removes only its own value.
type GroupAttributeSpec struct {
	// InstanceRef references the Instance this attribute value is reconciled
	// against. It is immutable. The reconciler also requires the referenced
	// Group's instanceRef, after namespace defaulting, to match this value
	// exactly; a mismatch is Ready=False with reason InstanceMismatch and no
	// Keycloak mutation.
	//
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="instanceRef is immutable"
	InstanceRef InstanceReference `json:"instanceRef"`

	// GroupRef names the Group whose Keycloak group carries the attribute. It
	// is immutable. An omitted namespace defaults to this CR's namespace; a
	// cross-namespace reference requires a security.holos.run ReferenceGrant in
	// the group's namespace that allows the GroupAttribute kind.
	//
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="groupRef is immutable"
	GroupRef GroupReference `json:"groupRef"`

	// Key is the name of the Keycloak group attribute, e.g. temporal.io/namespaces.
	// The controller's own owner marker, holos.run/owner-uid, is reserved and
	// refused. Changing the key moves this CR's value: the reconciler removes
	// the value from the old key, unless another GroupAttribute declares it,
	// and adds it to the new one.
	//
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=255
	// +kubebuilder:validation:XValidation:rule="self != 'holos.run/owner-uid'",message="holos.run/owner-uid is reserved for the controller's owner marker"
	Key string `json:"key"`

	// Value is the one value this CR ensures the key's list holds. Other values
	// of the key, written by other GroupAttributes or out of band, are left
	// alone. Changing the value removes the old one, unless another
	// GroupAttribute declares it, and adds the new one.
	//
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=255
	Value string `json:"value"`

	// DeletionPolicy controls what the controller does to the attribute value
	// this resource manages when the resource is deleted. Delete removes the
	// value from the key's list, unless another GroupAttribute still declares
	// the same value for the same group and key, and removes the key when its
	// list becomes empty. Orphan leaves the value in Keycloak. When omitted, the
	// controller removes the value, matching Delete. A value that was already in
	// the key's list when this resource was created is treated as managed by it
	// and is removed too, unless deletionPolicy is Orphan or another
	// GroupAttribute declares it. A Keycloak group that no
	// longer exists counts as removed, so deleting the Group first does not
	// block the deletion.
	//
	// +optional
	DeletionPolicy DeletionPolicy `json:"deletionPolicy,omitempty"`
}

// GroupAttributeStatus defines the observed state of a GroupAttribute. It
// follows the Gateway-API status convention and the drift-observability
// timestamp contract for external-resource CRs.
type GroupAttributeStatus struct {
	// Conditions represent the latest available observations of the attribute
	// value's state.
	//
	// +optional
	// +listType=map
	// +listMapKey=type
	// +patchStrategy=merge
	// +patchMergeKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty" patchStrategy:"merge" patchMergeKey:"type"`

	// ObservedGeneration is the most recent generation observed for this
	// GroupAttribute by the controller.
	//
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// GroupID is the immutable Keycloak UUID of the group this CR last wrote its
	// value to. Finalization removes the value from this group, so a replacement
	// group at the same path is never touched.
	//
	// +optional
	GroupID string `json:"groupID,omitempty"`

	// ManagedKey is the attribute key this CR last ensured its value under.
	// Together with managedValue it records what finalization, or a later
	// change of spec.key or spec.value, removes. Controller-owned.
	//
	// +optional
	ManagedKey string `json:"managedKey,omitempty"`

	// ManagedValue is the attribute value this CR last ensured under managedKey.
	// Controller-owned.
	//
	// +optional
	ManagedValue string `json:"managedValue,omitempty"`

	// LastValidatedTime is the last time the controller successfully read
	// Keycloak and confirmed or restored the declared attribute value. It is not
	// advanced on failed remote reads or writes, so stale values remain visible.
	//
	// +optional
	LastValidatedTime *metav1.Time `json:"lastValidatedTime,omitempty"`

	// LastMutatedTime is the last time the controller actually changed Keycloak
	// for this attribute value, by adding or removing it.
	//
	// +optional
	LastMutatedTime *metav1.Time `json:"lastMutatedTime,omitempty"`

	// LastMutationReason classifies the cause of the last remote mutation. It is
	// written together with lastMutatedTime.
	//
	// +optional
	// +kubebuilder:validation:Enum=SpecChange;DriftRemediation
	LastMutationReason MutationReason `json:"lastMutationReason,omitempty"`

	// LastDriftTime is the last time the controller put back a value another
	// writer had dropped. It is set with LastMutationReason=DriftRemediation and
	// preserved across later spec-driven mutations.
	//
	// +optional
	LastDriftTime *metav1.Time `json:"lastDriftTime,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced,categories={holos,keycloak}
// +kubebuilder:printcolumn:name="Group",type=string,JSONPath=`.spec.groupRef.name`
// +kubebuilder:printcolumn:name="Key",type=string,JSONPath=`.spec.key`
// +kubebuilder:printcolumn:name="Value",type=string,JSONPath=`.spec.value`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:printcolumn:name="Instance",type=string,priority=1,JSONPath=`.spec.instanceRef.name`
// +kubebuilder:printcolumn:name="Validated",type=date,priority=1,JSONPath=`.status.lastValidatedTime`

// GroupAttribute is the Schema for the groupattributes API. It ensures one
// value is in the list of one attribute key on the Keycloak group of a Group,
// without patching the Group itself, and removes only that value when it is
// deleted. A value already in the list when the resource is created is treated
// as its own and removed on deletion, unless deletionPolicy is Orphan or
// another GroupAttribute declares it.
//
// It writes any key and value on any group it can reach. The editor role is
// therefore not aggregated to tenants: the platform renders GroupAttributes.
// A consumer that maps group attributes to permissions must not let a tenant
// write them.
type GroupAttribute struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   GroupAttributeSpec   `json:"spec,omitempty"`
	Status GroupAttributeStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// GroupAttributeList contains a list of GroupAttribute.
type GroupAttributeList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []GroupAttribute `json:"items"`
}

func init() {
	SchemeBuilder.Register(&GroupAttribute{}, &GroupAttributeList{})
}
