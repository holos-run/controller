---
description: GroupMembership is the Schema for the groupmemberships API.
docsite: true
title: GroupMembership
---

GroupMembership is the Schema for the groupmemberships API.
It manages the members this CR declares for one Group.

| | |
| --- | --- |
| Group | `keycloak.holos.run` |
| Kind | `GroupMembership` |
| List kind | `GroupMembershipList` |
| Plural | `groupmemberships` |
| Singular | `groupmembership` |
| Categories | `holos`, `keycloak` |
| Scope | Namespaced |
| Versions | `v1alpha1` (served, storage) |

## v1alpha1

### spec

GroupMembershipSpec defines the desired state of one membership
binding: a single target Group plus the users this CR should ensure are
members of that group.

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `spec.deletionPolicy` | string |  | DeletionPolicy controls how the controller handles the group memberships this resource manages when the resource is deleted. Delete removes the managed memberships unless another membership resource still declares the same user for the same group. Orphan leaves all Keycloak memberships untouched. When omitted, the controller removes managed memberships, matching Delete. One of: `Delete`, `Orphan`. |
| `spec.groupRef` | object | yes | GroupRef names the Group whose membership this CR manages. It is immutable. An omitted namespace defaults to this CR's namespace; a cross-namespace reference requires a security.holos.run ReferenceGrant in the group's namespace. |
| `spec.groupRef.name` | string | yes | Name is the metadata.name of the Group resource. |
| `spec.groupRef.namespace` | string |  | Namespace of the Group. When omitted the group is resolved in the membership CR's namespace. When set to a different namespace, the reference must be authorized by a security.holos.run ReferenceGrant in the group's namespace. |
| `spec.instanceRef` | object | yes | InstanceRef references the Instance this membership is reconciled against. It is immutable. The reconciler also requires the referenced Group's instanceRef, after namespace defaulting, to match this value exactly; a mismatch is Ready=False with reason InstanceMismatch and no Keycloak mutation. |
| `spec.instanceRef.name` | string | yes | Name of the Instance resource to target. |
| `spec.instanceRef.namespace` | string |  | Namespace of the Instance. When omitted the instance is resolved in the referring resource's own namespace. When set to a different namespace, the cross-namespace reference must be authorized by a security.holos.run ReferenceGrant in the target namespace. |
| `spec.members` | []object |  | Members is the desired set of Keycloak users, by email, this CR should add to the referenced group. A member email with no corresponding Keycloak user reports Ready=False with reason MemberNotFound; users are not created here. |
| `spec.members[].email` | string | yes | Email is the Keycloak user's email address. |
| `spec.serviceAccountMembers` | []object |  | ServiceAccountMembers is the desired set of Client service account users this CR should add to the referenced group, each named by a reference to its Client. The controller reads the user with Keycloak's service-account-user endpoint of the client. A member whose Client is missing, not Ready, or does not set serviceAccounts reports Ready=False, with reason ClientNotReady or ServiceAccountsDisabled, until it is; the other members are still reconciled. A Client in another namespace needs a security.holos.run ReferenceGrant in that namespace. An entry that names the same Client as an earlier one is ignored. Members are removed and finalized as members are. |
| `spec.serviceAccountMembers[].clientRef` | object | yes | ClientRef names the Client whose service account user joins the group. The Client must be Ready, must set serviceAccounts, and must reference the same Instance as the membership. |
| `spec.serviceAccountMembers[].clientRef.name` | string | yes | Name is the metadata.name of the Client resource. |
| `spec.serviceAccountMembers[].clientRef.namespace` | string |  | Namespace of the Client. When omitted the client is resolved in the referrer's namespace. When set to a different namespace, the reference must be authorized by a security.holos.run ReferenceGrant in the client's namespace. |

### status

GroupMembershipStatus defines the observed state of a
GroupMembership. It follows the Gateway-API status convention and the
drift-observability timestamp contract for external-resource CRs.

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `status.conditions` | []object |  | Conditions represent the latest available observations of the membership binding's state. |
| `status.conditions[].lastTransitionTime` | string (date-time) | yes | lastTransitionTime is the last time the condition transitioned from one status to another. This should be when the underlying condition changed. If that is not known, then using the time when the API field changed is acceptable. |
| `status.conditions[].message` | string | yes | message is a human readable message indicating details about the transition. This may be an empty string. |
| `status.conditions[].observedGeneration` | integer (int64) |  | observedGeneration represents the .metadata.generation that the condition was set based upon. For instance, if .metadata.generation is currently 12, but the .status.conditions[x].observedGeneration is 9, the condition is out of date with respect to the current state of the instance. |
| `status.conditions[].reason` | string | yes | reason contains a programmatic identifier indicating the reason for the condition's last transition. Producers of specific condition types may define expected values and meanings for this field, and whether the values are considered a guaranteed API. The value should be a CamelCase string. This field may not be empty. |
| `status.conditions[].status` | string | yes | status of the condition, one of True, False, Unknown. One of: `True`, `False`, `Unknown`. |
| `status.conditions[].type` | string | yes | type of condition in CamelCase or in foo.example.com/CamelCase. |
| `status.groupID` | string |  | GroupID is the immutable Keycloak UUID of the referenced group at the time this membership was reconciled. It lets pruning and finalization verify they are still touching the same remote group, not a replacement at the same path. |
| `status.lastDriftTime` | string (date-time) |  | LastDriftTime is the last time the controller remediated out-of-band drift. It is set with LastMutationReason=DriftRemediation and preserved across later spec-driven mutations. |
| `status.lastMutatedTime` | string (date-time) |  | LastMutatedTime is the last time the controller actually changed Keycloak for this membership binding, such as adding or removing a member. |
| `status.lastMutationReason` | string |  | LastMutationReason classifies the cause of the last remote mutation. It is written together with lastMutatedTime. One of: `SpecChange`, `DriftRemediation`. |
| `status.lastValidatedTime` | string (date-time) |  | LastValidatedTime is the last time the controller successfully read Keycloak and confirmed or restored the declared membership state. It is not advanced on failed remote reads or failed verification, so stale values remain visible. |
| `status.managedMembers` | []object |  | ManagedMembers records the remote memberships this CR has added and may later prune. The list is controller-owned; users should not edit it. Entries are structured so the reconciler can match desired email identity to the exact remote Keycloak user UUID without delimiter parsing. |
| `status.managedMembers[].email` | string | yes | Email is the member email from spec.members. |
| `status.managedMembers[].userID` | string | yes | UserID is the immutable Keycloak UUID of the resolved user. |
| `status.managedServiceAccountMembers` | []object |  | ManagedServiceAccountMembers records the service account memberships this CR has added and may later prune, keyed by the namespace/name of the Client. The list is controller-owned; users should not edit it. |
| `status.managedServiceAccountMembers[].client` | string | yes | Client is the referenced Client as namespace/name, with the namespace defaulted to the membership's namespace. |
| `status.managedServiceAccountMembers[].userID` | string | yes | UserID is the immutable Keycloak UUID of the client's service account user. |
| `status.observedGeneration` | integer (int64) |  | ObservedGeneration is the most recent generation observed for this GroupMembership by the controller. |
