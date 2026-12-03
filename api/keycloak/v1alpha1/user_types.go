package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// IdentityProviderLink configures the federated-identity link the controller
// sets on a pre-provisioned user so first federated login auto-links the
// existing record rather than creating a duplicate. It pairs an
// Admin-API pre-create with the realm's first-broker-login flow (Detect Existing
// Broker User + Automatically Set Existing User + Trust Email), the realm/IdP
// half of which is owned by the platform realm config (keycloak-config-cli), not
// this CR.
//
// Security tradeoff: email-based auto-link trusts the IdP's asserted
// email, so it is only safe when the IdP verifies email. The CR owns the user
// record and its IdP link; the realm must be configured to trust the email.
type IdentityProviderLink struct {
	// Alias is the Keycloak identity-provider alias to link the user to (the IdP
	// configured on the realm, e.g. an upstream OIDC/SAML broker).
	//
	// +kubebuilder:validation:MinLength=1
	Alias string `json:"alias"`

	// UserID is the user identifier at the upstream identity provider (the
	// federated identity's subject). When omitted the link is keyed by email via
	// the first-broker-login auto-link flow rather than a pre-known subject.
	//
	// +optional
	UserID string `json:"userId,omitempty"`

	// UserName is the username at the upstream identity provider, recorded on the
	// federated-identity link. Optional; informational when the subject (UserID)
	// is the authoritative key.
	//
	// +optional
	UserName string `json:"userName,omitempty"`
}

// UserPasswordSecretLabel is the label, set to "true", that makes the controller
// watch a password Secret. A User's passwordSecretRef Secret that carries it
// has a rotation applied promptly; a Secret without it is picked up at the
// User's next resync.
const UserPasswordSecretLabel = "keycloak.holos.run/user-password"

// DefaultPasswordSecretKey is the Secret key a User's passwordSecretRef reads
// when its key is omitted. It matches the password key of a
// kubernetes.io/basic-auth Secret, so such a Secret fits as it is.
const DefaultPasswordSecretKey = "password"

// PasswordSecretReference names the Secret key holding the password the
// controller sets on a local Keycloak user.
//
// A Secret in the User's own namespace needs no grant. A Secret in another
// namespace is read only when a security.holos.run ReferenceGrant in the
// Secret's namespace allows it: the grant's from entry must name group
// keycloak.holos.run, kind User and the User's namespace, and its to entry
// group "" (core) and kind Secret, with name set to this Secret's name. Without
// such a grant the User is Ready=False with reason PasswordSecretNotGranted and
// the Secret is never read.
type PasswordSecretReference struct {
	// Name of the Secret holding the password. Required.
	//
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

	// Namespace of the Secret. When omitted the Secret is read from the User's
	// own namespace. When set to a different namespace, a security.holos.run
	// ReferenceGrant in that namespace must allow this User's namespace to
	// reach the Secret by name.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Namespace string `json:"namespace,omitempty"`

	// Key within the Secret whose value is the password. Defaults to password,
	// the key a kubernetes.io/basic-auth Secret uses. The value is used byte for
	// byte, so a trailing newline is part of the password. A Secret without this
	// key, or with an empty value under it, leaves the User Ready=False with
	// reason PasswordSecretKeyNotFound; a value that is not valid UTF-8 leaves it
	// Ready=False with reason PasswordSecretInvalid.
	//
	// +optional
	// +kubebuilder:default=password
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[-._a-zA-Z0-9]+$`
	Key string `json:"key,omitempty"`
}

// UserSpec defines the desired state of a User: a user
// pre-provisioned by email (only when necessary) and the IdP link that lets first
// federated login auto-link the existing record. Group membership is
// managed separately by GroupMembership.
type UserSpec struct {
	// Email is the user's email address (e.g. bob@example.com). It is required
	// and is the key the first-login auto-link matches on, so it must be the
	// email the IdP asserts. It is immutable: email is the user's durable
	// identity, so changing it would retarget reconciliation and finalization to a
	// different Keycloak user, risking cross-user mutation or deletion.
	//
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="email is immutable"
	Email string `json:"email"`

	// Username optionally sets the Keycloak username. When omitted the controller
	// derives one (conventionally the email), so set it only to pin a specific
	// username. It is immutable: the username is applied only at user creation, so
	// editing it after the user exists would silently diverge the CR from Keycloak
	// (the reconciler does not rename an existing user). Recreate the resource to
	// change the pinned username.
	//
	// +optional
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="username is immutable"
	Username string `json:"username,omitempty"`

	// FirstName optionally sets the Keycloak user's first name. The realm's
	// user profile may require a first and a last name; a user without them is
	// stopped at Keycloak's profile form on first sign-in, so set both for a
	// sign-in that must not stop at a form. The name is set when the
	// controller creates or adopts the user, and set again whenever the
	// Keycloak value differs, so an edit here or a change made in Keycloak is
	// corrected to this value. Omitted or removed, the controller leaves the
	// Keycloak first name as it is and never clears it, so a name the user
	// entered on the profile form is kept. It may not start or end with
	// whitespace. A name Keycloak refuses, for example one its user profile
	// does not allow, sets Ready=False with reason NamesRejected after the
	// identity provider link and the password are applied, and is tried again
	// at the next resync. When Keycloak refuses the names in the create, the
	// controller creates the user without them, so the user can still sign
	// in.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=255
	// +kubebuilder:validation:XValidation:rule="self == self.trim()",message="firstName may not start or end with whitespace"
	FirstName string `json:"firstName,omitempty"`

	// LastName optionally sets the Keycloak user's last name. It behaves as
	// firstName does: set at create or adoption, corrected when the Keycloak
	// value differs, left as it is in Keycloak when omitted or removed, no
	// leading or trailing whitespace, and reason NamesRejected when Keycloak
	// refuses it.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=255
	// +kubebuilder:validation:XValidation:rule="self == self.trim()",message="lastName may not start or end with whitespace"
	LastName string `json:"lastName,omitempty"`

	// InstanceRef references the Instance this user is provisioned in. A
	// cross-namespace reference (Namespace set to a different namespace) is gated
	// by a security.holos.run ReferenceGrant in the instance's namespace. It is
	// immutable: retargeting a provisioned user to another instance would create a
	// second Keycloak user in the new realm and orphan the original (the finalizer
	// can no longer reach it), so the target realm is fixed for the user's life.
	//
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="instanceRef is immutable"
	InstanceRef InstanceReference `json:"instanceRef"`

	// IdentityProviderLink optionally configures the federated-identity link so
	// first federated login auto-links this pre-created record instead of creating
	// a duplicate. When omitted the user is provisioned without a managed IdP
	// link.
	//
	// +optional
	IdentityProviderLink *IdentityProviderLink `json:"identityProviderLink,omitempty"`

	// PasswordSecretRef optionally names a Secret key holding a password the
	// controller sets on this Keycloak user, so a local user can log in with a
	// password without a realm import. The password is set when it was never
	// set by this resource, when the value in the Secret changes, when
	// passwordTemporary changes, or when the Keycloak user is created anew. A
	// password the user changes in Keycloak is left alone until the Secret
	// changes, so users can still change their own. Label the Secret
	// keycloak.holos.run/user-password=true and the controller watches it, so a
	// rotation is applied within seconds, and the Secret's data is never
	// cached. Without the label the controller does not watch the Secret: a
	// rotation is picked up on the User's next resync, within an hour, or
	// sooner when the User itself changes. While the Secret,
	// its key or a needed ReferenceGrant is missing, the user is not created or
	// updated in Keycloak; the User stays Ready=False until they appear. A
	// password Keycloak refuses, for example under the realm's password policy,
	// sets Ready=False with reason PasswordRejected and is tried again at the
	// next resync. Removing the field leaves the password in Keycloak as it
	// is. When omitted
	// the controller manages no password; with an upstream identity provider,
	// identityProviderLink stays the way to log in.
	//
	// +optional
	PasswordSecretRef *PasswordSecretReference `json:"passwordSecretRef,omitempty"`

	// PasswordTemporary marks the password set from passwordSecretRef as
	// temporary, so Keycloak makes the user choose a new one at the next
	// login. Default false. It has no effect without passwordSecretRef.
	//
	// +optional
	PasswordTemporary bool `json:"passwordTemporary,omitempty"`

	// Adopt opts in to taking ownership of a pre-existing Keycloak user of the
	// same email (the claim model, as quay.holos.run's Organization uses it). Default
	// false: a user this CR did not create and does not already own is a Conflict
	// (Ready=False, reason Conflict) and is never silently seized — Keycloak realm
	// users are a single global namespace while this CR is Kubernetes-namespaced.
	// Set adopt: true to deliberately claim such a user. When this resource is
	// deleted, an adopted user is released unless deletionPolicy is Delete. An
	// adopted user's password is set from passwordSecretRef when one is given,
	// replacing the password it had.
	//
	// +optional
	Adopt bool `json:"adopt,omitempty"`

	// DeletionPolicy controls how the controller handles the Keycloak user when
	// this resource is deleted. Delete removes the user by the UUID recorded in
	// status. Orphan leaves the user and any controller-added federated-identity
	// link untouched. When omitted, a user this resource created is deleted, while
	// an adopted user is released after pruning the federated-identity link added
	// by this resource.
	//
	// +optional
	DeletionPolicy DeletionPolicy `json:"deletionPolicy,omitempty"`
}

// UserStatus defines the observed state of a User, following the
// Gateway-API status convention plus the durable ownership markers the claim
// model requires (as quay.holos.run's Organization does).
type UserStatus struct {
	// Conditions represent the latest available observations of the user's state.
	//
	// +optional
	// +listType=map
	// +listMapKey=type
	// +patchStrategy=merge
	// +patchMergeKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty" patchStrategy:"merge" patchMergeKey:"type"`

	// ObservedGeneration is the most recent generation observed for this
	// User by the controller.
	//
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Created records whether this CR created the Keycloak user (true) versus
	// adopted a pre-existing record of the same email (false). It is the
	// controller-managed owner record persisted on status; the finalizer deletes
	// the Keycloak user only when Created is true. A user this resource creates
	// also carries the attribute holos.run/owner-uid set to this resource's UID,
	// where the realm's user profile keeps unmanaged attributes, so the record of
	// the create survives a lost status write: a user with that attribute is
	// treated as created by this resource, including by the finalizer, and one
	// carrying another UID is not.
	// A realm whose user profile neither declares holos.run/owner-uid nor
	// enables unmanaged attributes (the Keycloak default) drops it; the record of
	// the create then rests on this status alone.
	//
	// +optional
	Created bool `json:"created,omitempty"`

	// Adopted records whether this CR adopted a pre-existing Keycloak user of the
	// same email rather than creating it. An adopted user is released, never
	// deleted, on CR removal — so adoption is non-destructive to a record the
	// platform did not create.
	//
	// +optional
	Adopted bool `json:"adopted,omitempty"`

	// UserID is the Keycloak UUID of the user this CR owns or adopted. It is the
	// durable handle the reconciler resolves the IdP link against, and the
	// finalizer deletes (when Created) — recorded so a re-run
	// targets exactly the user this CR provisioned even if the email lookup were
	// to drift.
	//
	// +optional
	UserID string `json:"userID,omitempty"`

	// ManagedIdentityProvider records the federated-identity link this CR created,
	// encoded as "<alias>|<upstreamUserId>" (the IdP alias and the upstream subject
	// from spec.identityProviderLink), so on switch or CR removal the prune deletes
	// exactly the link this CR added — and only when the current link still points
	// at that subject, never a link recreated out of band to a different subject.
	// Empty when no managed link exists (no spec.identityProviderLink, or an
	// email-only auto-link entry that is realm-flow-driven and not an Admin-API link
	// this CR owns). The controller manages this value; do not hand-edit it.
	//
	// +optional
	ManagedIdentityProvider string `json:"managedIdentityProvider,omitempty"`

	// AppliedPasswordHash records the password this resource last set on the
	// Keycloak user from spec.passwordSecretRef, together with
	// spec.passwordTemporary, so the controller can tell when the Secret has
	// changed. It is a salted, deliberately slow argon2id digest, never the
	// password itself; a fresh random salt is used on every set, so equal
	// passwords show different digests. A digest does not make a weak password
	// safe to expose: anyone who can read it can still test guesses, slowly.
	// The controller sets the password again only when the current Secret value
	// does not match this digest; a value it cannot parse counts as not
	// matching. Empty when no password has been set by this resource. The
	// controller manages this value; do not hand-edit it.
	//
	// +optional
	AppliedPasswordHash string `json:"appliedPasswordHash,omitempty"`

	// LastValidatedTime is the last time the controller successfully read
	// Keycloak and confirmed or restored the declared user state. It is not
	// advanced on failed remote reads or failed verification, so stale values
	// remain visible.
	//
	// +optional
	LastValidatedTime *metav1.Time `json:"lastValidatedTime,omitempty"`

	// LastMutatedTime is the last time the controller actually changed Keycloak
	// for this user, such as creating the user or adding/removing a federated
	// identity link.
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
// +kubebuilder:printcolumn:name="Email",type=string,JSONPath=`.spec.email`
// +kubebuilder:printcolumn:name="Instance",type=string,JSONPath=`.spec.instanceRef.name`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:printcolumn:name="Validated",type=date,priority=1,JSONPath=`.status.lastValidatedTime`

// User is the Schema for the users API. It pre-provisions a user
// by email and configures the IdP link for first-login auto-link.
type User struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   UserSpec   `json:"spec,omitempty"`
	Status UserStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// UserList contains a list of User.
type UserList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []User `json:"items"`
}

func init() {
	SchemeBuilder.Register(&User{}, &UserList{})
}
