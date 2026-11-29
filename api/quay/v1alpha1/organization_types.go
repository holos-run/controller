package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// OrganizationTeamRole is the org-level role a Quay team holds within its
// organization. It maps directly to the Quay team "role" (the role field of
// PUT /api/v1/organization/{org}/team/{team}). It is distinct from
// RepositoryRole, which is a per-repository permission rather than an org role.
//
//   - admin   — full administrative control of the organization.
//   - creator — may create repositories in the organization.
//   - member  — plain membership with no creation or admin rights.
//
// +kubebuilder:validation:Enum=admin;creator;member
type OrganizationTeamRole string

const (
	// OrganizationTeamRoleAdmin grants full administrative control of the org.
	OrganizationTeamRoleAdmin OrganizationTeamRole = "admin"
	// OrganizationTeamRoleCreator allows repository creation in the org.
	OrganizationTeamRoleCreator OrganizationTeamRole = "creator"
	// OrganizationTeamRoleMember is plain membership with no creation or admin
	// rights.
	OrganizationTeamRoleMember OrganizationTeamRole = "member"
)

// RepositoryRole is a Quay repository permission level — the role granted on a
// repository (e.g. via an organization default permission / prototype). It is
// the repo-permission enum and is deliberately distinct from
// RepositoryVisibility in repository_types.go, which controls public/private
// visibility rather than an access role.
//
//   - read  — pull access.
//   - write — pull and push access.
//   - admin — full control of the repository.
//
// +kubebuilder:validation:Enum=read;write;admin
type RepositoryRole string

const (
	// RepositoryRoleRead grants pull access to a repository.
	RepositoryRoleRead RepositoryRole = "read"
	// RepositoryRoleWrite grants pull and push access to a repository.
	RepositoryRoleWrite RepositoryRole = "write"
	// RepositoryRoleAdmin grants full control of a repository.
	RepositoryRoleAdmin RepositoryRole = "admin"
)

// SyncedTeam declares a Quay team whose membership is synchronized from an OIDC
// group. The controller manages the team role, optional default repository
// permission, and sync binding. A pre-existing team not managed by this resource
// is reported as a conflict unless Adopt is true.
type SyncedTeam struct {
	// Name is the Quay team name to manage inside the organization. It is
	// required, must be unique within syncedTeams, must be between 2 and 255
	// characters, and has no default.
	//
	// +kubebuilder:validation:MinLength=2
	// +kubebuilder:validation:MaxLength=255
	// +kubebuilder:validation:Pattern=`^[a-z0-9]+([._-][a-z0-9]+)*$`
	Name string `json:"name"`

	// OIDCGroup is the groups-claim value whose members populate this Quay team.
	// It is required, has no default, and is a plain string so the API can work
	// with any OIDC provider Quay is configured to trust.
	//
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=512
	OIDCGroup string `json:"oidcGroup"`

	// Role is the team's organization-level Quay role. It is required with no
	// default so administrative intent is explicit.
	Role OrganizationTeamRole `json:"role"`

	// Adopt opts in to claiming a pre-existing Quay team with the same name. It
	// defaults to false; without this opt-in, an unmanaged existing team is
	// reported as a conflict. An adopted team is managed the same way as a team
	// this resource created: its membership syncs from OIDC, its role and default
	// repository permission are reconciled, and it is removed when this resource
	// deletes the Quay organization. If this resource releases an adopted
	// organization without deleting it, managed teams in that organization are left
	// in place.
	//
	// +optional
	Adopt bool `json:"adopt,omitempty"`

	// RepositoryPermission grants an organization default repository permission
	// to this team. When omitted, the controller manages no default repository
	// permission for the team.
	//
	// +optional
	RepositoryPermission *RepositoryRole `json:"repositoryPermission,omitempty"`
}

// RobotSecretReference names the Secret a Robot's credential is written to.
// The namespace is always explicit: the Secret may live outside the
// Organization's namespace, and the write is authorized by a
// security.holos.run ReferenceGrant in that namespace.
type RobotSecretReference struct {
	// Namespace is the namespace of the Secret. It is required and has no
	// default, even when it is the Organization's own namespace.
	//
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Namespace string `json:"namespace"`

	// Name is the name of the Secret. It is required and has no default.
	//
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	Name string `json:"name"`
}

// Robot declares one Quay robot account the controller creates in the
// organization, grants a role on every repository in it, and delivers to a
// Secret. It is separate from the ownership-marker robot the controller keeps
// in every organization it owns (holos-owner), so creating or deleting one
// never touches the other.
type Robot struct {
	// Name is the robot's short name. Quay names the robot
	// "<organization>+<name>", which is the username in the delivered Secret.
	// It is required and must be between 2 and 64 characters of lowercase
	// letters, digits and underscores starting with a letter, which Quay
	// requires of robot names; holos-owner, the ownership-marker robot, cannot
	// match. Renaming the robot creates the new one and deletes the old one.
	//
	// +kubebuilder:validation:MinLength=2
	// +kubebuilder:validation:MaxLength=64
	// +kubebuilder:validation:Pattern=`^[a-z][a-z0-9_]+$`
	Name string `json:"name"`

	// Role is the repository role the robot holds on every repository in the
	// organization, both those that exist now and, through an organization
	// default permission delegating to the robot, those created later. It is
	// required with no default; write grants pull and push.
	Role RepositoryRole `json:"role"`

	// SecretRef names the Secret the controller writes the robot's credential
	// to. It is required. The controller writes the Secret only when a
	// security.holos.run ReferenceGrant in secretRef.namespace has a from entry
	// {group: quay.holos.run, kind: Organization, namespace: <this
	// Organization's namespace>} and a to entry {group: "", kind: Secret, name:
	// <secretRef.name>}. Here the grant authorizes a write, not a read: it lets
	// this Organization put a credential into the namespace. A to entry without
	// a name does not authorize the write. This applies even when the Secret is
	// in the Organization's own namespace. Without the grant the RobotReady
	// condition is False with reason RobotSecretNotGranted, a Secret the
	// controller wrote earlier is deleted, and the robot's token is
	// regenerated in Quay so a copy of the withdrawn token stops working.
	//
	// The Secret has type kubernetes.io/dockerconfigjson and these keys:
	//
	//   - .dockerconfigjson: a Docker config whose auths entry for the registry
	//     host carries the robot's username, token and auth.
	//   - registry: the registry host, taken from the Quay API URL in the
	//     controller's credential (host and port, no scheme).
	//   - username: the robot's username, "<organization>+<name>".
	//   - token: the robot's token.
	//
	// The controller marks the Secret with the annotation
	// quay.holos.run/robot-owner, whose value is
	// "<namespace>/<name>/<uid>" of this Organization, and never overwrites or
	// deletes a Secret without that exact value: an existing Secret it did not
	// write sets RobotReady False with reason RobotSecretConflict. When the
	// robot is created again or its token is regenerated in Quay, the Secret is
	// updated. When this Organization, spec.robot, or the grant goes away, or
	// secretRef changes, the Secret the controller wrote is deleted, before any
	// call to Quay; when the robot itself stays, its token is then
	// regenerated (see status.robot.tokenRevocationPending).
	SecretRef RobotSecretReference `json:"secretRef"`
}

// RobotStatus records the robot and Secret the controller manages for
// spec.robot, so a later change to spec.robot, or its removal, cleans up the
// previous ones.
type RobotStatus struct {
	// Name is the robot's full username, "<organization>+<name>".
	Name string `json:"name"`

	// SecretRef is the Secret the robot's credential is, or is to be,
	// delivered to. It is recorded before the robot is created or the Secret
	// written, so a later change to spec.robot still finds what to clean up.
	SecretRef RobotSecretReference `json:"secretRef"`

	// Delivered reports that the robot's current token was written to
	// secretRef. It is omitted until the first delivery.
	//
	// +optional
	Delivered bool `json:"delivered,omitempty"`

	// TokenRevocationPending reports that a delivered Secret was withdrawn,
	// because the ReferenceGrant went away or secretRef changed, and the
	// robot's token has not yet been regenerated in Quay. Deleting the Secret
	// does not invalidate a copy of the token; regenerating it does. The
	// controller deletes the Secret without calling Quay, so the Secret goes
	// even while Quay is unreachable, and regenerates the token on its next
	// reconcile that reaches Quay. It is omitted when nothing is pending.
	//
	// +optional
	TokenRevocationPending bool `json:"tokenRevocationPending,omitempty"`
}

// OrganizationSpec describes the Quay organization the platform controller
// creates, adopts, and keeps in sync. Repositories are declared separately with
// Repository resources. The only authentication input is credentialsSecretRef,
// which points at a runtime Secret read by the controller.
type OrganizationSpec struct {
	// Name is the Quay organization name to create or adopt. It is required,
	// immutable, must be between 2 and 255 characters, and has no default;
	// callers usually set it to metadata.name.
	//
	// +kubebuilder:validation:MinLength=2
	// +kubebuilder:validation:MaxLength=255
	// +kubebuilder:validation:Pattern=`^[a-z0-9]+([._-][a-z0-9]+)*$`
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="name is immutable"
	Name string `json:"name"`

	// Email is the organization contact email Quay stores for the namespace. It
	// is required, must look like an address with a non-empty local part and a
	// DNS-style domain with at least two labels, has no default, and is
	// reconciled if it drifts.
	//
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=254
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9.!#$%&'*+/=?^_{|}~-]+@[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)+$`
	Email string `json:"email"`

	// CredentialsSecretRef selects the controller-namespace Secret containing the
	// Quay API URL and OAuth token. When omitted, the controller uses
	// holos-controller-quay-creds. The Secret material is created at runtime and
	// is not stored in this resource.
	//
	// +optional
	// +kubebuilder:default={name: "holos-controller-quay-creds"}
	CredentialsSecretRef *SecretReference `json:"credentialsSecretRef,omitempty"`

	// Adopt opts in to claiming a pre-existing Quay organization with the same
	// name. It defaults to false; without this opt-in, an unowned existing
	// organization is reported as a conflict. An adopted organization is released,
	// not deleted, when this resource is removed.
	//
	// +optional
	Adopt bool `json:"adopt,omitempty"`

	// DeletionPolicy controls what happens to the Quay organization when this
	// resource is deleted. Delete removes the organization from Quay after
	// verifying this resource still owns it. Orphan leaves the organization in
	// place and removes only this controller's ownership marker, so a replacement
	// resource can adopt the organization later. When omitted, the behavior follows
	// how ownership was established: an organization this resource created is
	// deleted, and an adopted organization is released without being deleted.
	//
	// +optional
	DeletionPolicy DeletionPolicy `json:"deletionPolicy,omitempty"`

	// CABundle carries PEM-encoded x509 CA certificates the controller trusts
	// in addition to its system store when reaching the Quay API. The API server
	// serializes this byte slice as one base64 string. When omitted or empty, the
	// controller uses only its system trust store. The maximum length applies to
	// the base64-encoded API representation.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=1048576
	CABundle []byte `json:"caBundle,omitempty"`

	// SyncedTeams is the set of Quay teams the controller manages for this
	// organization. Each entry binds team membership to an OIDC group and may add
	// an organization default repository permission. When omitted or empty, no
	// teams are managed.
	//
	// +optional
	// +listType=map
	// +listMapKey=name
	SyncedTeams []SyncedTeam `json:"syncedTeams,omitempty"`

	// Robot declares a Quay robot account the controller creates in this
	// organization, grants spec.robot.role on every repository, and delivers to
	// the Secret spec.robot.secretRef names. When omitted, the controller
	// manages no such robot and removes one it created earlier, along with its
	// Secret.
	//
	// +optional
	Robot *Robot `json:"robot,omitempty"`
}

// OrganizationStatus reports what the controller most recently observed and
// changed in Quay for an Organization.
type OrganizationStatus struct {
	// Conditions are the current Accepted, Programmed, and Ready observations for
	// the organization, plus RobotReady while spec.robot is set. They are
	// omitted until the controller has reconciled the resource.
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

	// Created records whether this resource created the Quay organization. True
	// means finalization may delete the organization. False means the resource
	// adopted an existing organization and finalization only releases it. When
	// omitted, the controller has not recorded ownership yet.
	//
	// +optional
	Created *bool `json:"created,omitempty"`

	// ManagedTeams records the Quay team names this resource created or adopted
	// and owns. The controller uses it to delete only teams it owns and to report
	// a conflict when spec.syncedTeams names an existing foreign team. It is
	// omitted when no managed teams have been recorded.
	//
	// +optional
	// +listType=set
	ManagedTeams []string `json:"managedTeams,omitempty"`

	// Robot records the robot and Secret the controller created for
	// spec.robot. It is omitted when no robot has been delivered.
	//
	// +optional
	Robot *RobotStatus `json:"robot,omitempty"`

	// LastValidatedTime is the last time the controller successfully read Quay and
	// confirmed or restored the declared organization state. It is omitted until
	// the first successful validation.
	//
	// +optional
	LastValidatedTime *metav1.Time `json:"lastValidatedTime,omitempty"`

	// LastMutatedTime is the last time the controller actually changed Quay for
	// this organization, such as creating the org, updating its email, or
	// reconciling synced teams. It is omitted until the first remote mutation.
	//
	// +optional
	LastMutatedTime *metav1.Time `json:"lastMutatedTime,omitempty"`

	// LastMutationReason classifies why the last remote mutation happened. It is
	// written with lastMutatedTime and omitted when no mutation has been recorded.
	//
	// +optional
	LastMutationReason MutationReason `json:"lastMutationReason,omitempty"`

	// LastDriftTime is the last time the controller remediated out-of-band drift.
	// It is omitted until drift remediation occurs and is preserved across later
	// spec-driven mutations.
	//
	// +optional
	LastDriftTime *metav1.Time `json:"lastDriftTime,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced,categories={holos,quay}
// +kubebuilder:printcolumn:name="Org",type=string,JSONPath=`.spec.name`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:printcolumn:name="Validated",type=date,priority=1,JSONPath=`.status.lastValidatedTime`

// Organization declares a Quay organization in the platform registry, created
// and kept in sync by the platform controller.
type Organization struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   OrganizationSpec   `json:"spec,omitempty"`
	Status OrganizationStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// OrganizationList contains a list of Organization.
type OrganizationList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Organization `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Organization{}, &OrganizationList{})
}
