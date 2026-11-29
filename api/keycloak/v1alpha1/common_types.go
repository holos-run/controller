package v1alpha1

// CABundle convention (shared across all keycloak.holos.run Kinds).
//
// Kinds in this API group that reach a Keycloak target (Instance, and
// Client for its own client TLS) carry a CABundle []byte spec field with
// JSON tag `caBundle,omitempty`. Its semantics and serialization are
// standardized here, once, and each spec's field godoc refers back to this block
// rather than re-describing the format — so the field is generally re-used
// across Kinds. It is the controller-wide cross-Kind convention, shared
// verbatim in spirit with api/quay/v1alpha1.
//
// CABundle is a PEM-encoded set of x509 CA certificates the controller trusts
// in addition to its system store when establishing TLS to the Keycloak admin
// API. It follows the upstream Kubernetes caBundle convention: one or more PEM
// blocks concatenated, serialized as a single base64 string in JSON (the Go
// `[]byte` type marshals to a base64 string, and the generated CRD property is
// `type: string, format: byte`). An empty CABundle means use the controller
// pod's system trust store unchanged — the historical behavior — so the field
// is purely additive.
//
// It is the trust anchor for an in-cluster Keycloak instance whose serving
// certificate is signed by the platform's local CA rather than a public root:
// without it the reconcilers hit `x509: certificate signed by unknown
// authority`. The bundle is configuration carried on the spec, not a credential
// — the Keycloak admin credential lives in the credential Secret
// (CredentialsSecretRef), the CA bundle does not.

// DefaultCredentialsSecretName is the suggested and default name of the Secret
// holding the Keycloak admin credential the controller authenticates to the
// Keycloak admin API with. When an Instance's credentialsSecretRef is
// omitted, the controller resolves a Secret of this name in its own
// holos-controller namespace.
const DefaultCredentialsSecretName = "holos-controller-keycloak-creds"

// SecretReference names the Secret holding the Keycloak admin credential the
// controller authenticates to the Keycloak admin API with. The controller
// resolves it in its own holos-controller namespace. Suggested/default name:
// holos-controller-keycloak-creds.
//
// This is the resource's only authentication dependency: the custom resources
// reach Keycloak solely through the credential
// this Secret holds (the recommended auth is a confidential service-account
// client with realm-management roles, or a realm user with realm-management),
// never by importing a Keycloak client type into the API group. Its material is
// created at runtime and never committed (secret-handling guardrail).
type SecretReference struct {
	// Name of the Secret holding the Keycloak admin credential. When omitted it
	// defaults to holos-controller-keycloak-creds, resolved in the controller's
	// holos-controller namespace. An explicit empty string is rejected (MinLength)
	// so it cannot bypass the default and leave the controller resolving an
	// invalid Secret name.
	//
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:default=holos-controller-keycloak-creds
	Name string `json:"name,omitempty"`

	// Key within the Secret to read the credential from. When omitted the
	// controller reads the conventional credential keys. Set it to narrow
	// resolution to a specific entry.
	//
	// +optional
	Key string `json:"key,omitempty"`
}

// InstanceReference references the Instance a keycloak.holos.run
// resource targets. Every Kind in this group references an Instance: it
// is the single, centrally-managed holder of how to reach one Keycloak target
// and realm. The reconciler resolves the referenced instance and uses
// its url, realm, credential, and caBundle to perform the resource's Keycloak
// admin-API operations.
//
// Cross-namespace reference gating: when Namespace is set and differs from the
// referring resource's namespace, the reference is authorized by a
// security.holos.run ReferenceGrant in the Instance's namespace (the
// Gateway-API ReferenceGrant convention). An unset Namespace means the
// Instance is resolved in the referring resource's own namespace and no
// grant is required. The grant itself is defined by the security.holos.run API
// group and read at reconcile time by the authorization helper in
// internal/referencegrant — this API group neither imports nor redefines it.
type InstanceReference struct {
	// Name of the Instance resource to target.
	//
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	// Namespace of the Instance. When omitted the instance is resolved
	// in the referring resource's own namespace. When set to a different
	// namespace, the cross-namespace reference must be authorized by a
	// security.holos.run ReferenceGrant in the target namespace.
	//
	// +optional
	Namespace string `json:"namespace,omitempty"`
}

// Condition types surfaced on every keycloak.holos.run Kind's status. The
// vocabulary follows the Gateway API convention (mirroring quay.holos.run);
// condition semantics are built out by the reconcilers in later phases.
const (
	// ConditionAccepted reports whether the spec was accepted as valid and
	// claimed by this resource (Gateway-API Accepted).
	ConditionAccepted = "Accepted"
	// ConditionProgrammed reports whether the desired state has been programmed
	// into Keycloak (Gateway-API Programmed).
	ConditionProgrammed = "Programmed"
	// ConditionReady reports whether the resource has been fully provisioned in
	// Keycloak.
	ConditionReady = "Ready"
)

// Condition reasons surfaced on keycloak.holos.run Kind status conditions. They
// are the shared reason vocabulary the reconcilers set on
// the conditions above; declared here so the reasons stay consistent across
// Kinds and are catchable as constants rather than literal strings.
const (
	// ReasonCreated indicates the controller created the Keycloak object this CR
	// owns (the claim-model "created" outcome).
	ReasonCreated = "Created"
	// ReasonAdopted indicates the controller adopted a pre-existing Keycloak
	// object of the same identity (the claim-model "adopted" outcome).
	ReasonAdopted = "Adopted"
	// ReasonConflict indicates the targeted Keycloak object exists but was not
	// created by, and is not claimed by, this CR — it is never silently seized
	// (the claim-model "conflict" outcome).
	ReasonConflict = "Conflict"
	// ReasonCredentialsNotFound indicates the credential Secret the resource
	// references could not be resolved.
	ReasonCredentialsNotFound = "CredentialsNotFound"
	// ReasonReferenceNotGranted indicates a cross-namespace keycloak.holos.run
	// reference is not authorized by a security.holos.run ReferenceGrant.
	ReasonReferenceNotGranted = "ReferenceNotGranted"
	// ReasonPasswordSecretNotGranted indicates a User's passwordSecretRef names a
	// Secret in another namespace and no security.holos.run ReferenceGrant there
	// allows the User to read that Secret by name.
	ReasonPasswordSecretNotGranted = "PasswordSecretNotGranted"
	// ReasonPasswordSecretNotFound indicates the Secret a User's
	// passwordSecretRef names does not exist.
	ReasonPasswordSecretNotFound = "PasswordSecretNotFound"
	// ReasonPasswordSecretKeyNotFound indicates the Secret a User's
	// passwordSecretRef names exists but has no value, or an empty value, under
	// the referenced key.
	ReasonPasswordSecretKeyNotFound = "PasswordSecretKeyNotFound"
	// ReasonPasswordSecretInvalid indicates the value under a User's
	// passwordSecretRef key is not valid UTF-8, so it cannot be a Keycloak
	// password.
	ReasonPasswordSecretInvalid = "PasswordSecretInvalid"
	// ReasonPasswordRejected indicates Keycloak refused the password from a
	// User's passwordSecretRef, typically under the realm's password policy.
	// The controller does not retry with backoff; it tries again when the
	// Secret or the User changes, checked at the next resync.
	ReasonPasswordRejected = "PasswordRejected"
	// ReasonNamesRejected indicates Keycloak refused a User's firstName or
	// lastName, typically because the realm's user profile does not allow it.
	// The controller does not retry with backoff; it tries again at the next
	// resync, or sooner when the User changes.
	ReasonNamesRejected = "NamesRejected"
	// ReasonInstanceMismatch indicates a GroupMembership's instanceRef
	// does not match the referenced Group's instanceRef after namespace
	// defaulting, so the reconciler refuses to mutate Keycloak.
	ReasonInstanceMismatch = "InstanceMismatch"
	// ReasonMemberNotFound indicates a GroupMembership member email did
	// not resolve to an existing Keycloak user.
	ReasonMemberNotFound = "MemberNotFound"
	// ReasonKeycloakError indicates a Keycloak admin-API call failed.
	ReasonKeycloakError = "KeycloakError"
	// ReasonReconciled indicates the resource's desired state was successfully
	// reconciled into Keycloak.
	ReasonReconciled = "Reconciled"
)

// MutationReason classifies the cause of the last remote mutation an
// external-resource reconciler performed. These string values are canonical
// across holos.run API groups, but each group declares local constants
// to avoid API-package imports.
type MutationReason string

const (
	// MutationReasonSpecChange means the controller changed Keycloak to match a
	// new desired spec generation.
	MutationReasonSpecChange MutationReason = "SpecChange"
	// MutationReasonDriftRemediation means the controller corrected out-of-band
	// drift while the CR's desired spec generation was unchanged.
	MutationReasonDriftRemediation MutationReason = "DriftRemediation"
)

// DeletionPolicy controls what the controller does to remote Keycloak state
// when a custom resource is deleted.
//
// +kubebuilder:validation:Enum=Delete;Orphan
type DeletionPolicy string

const (
	// DeletionPolicyDelete deletes the remote Keycloak state this resource owns,
	// after verifying it still matches the identity recorded in status.
	DeletionPolicyDelete DeletionPolicy = "Delete"
	// DeletionPolicyOrphan leaves remote Keycloak state untouched and removes only
	// the Kubernetes finalizer.
	DeletionPolicyOrphan DeletionPolicy = "Orphan"
)
