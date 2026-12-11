---
description: Group is the Schema for the groups API.
docsite: true
title: Group
---

Group is the Schema for the groups API. It manages a (possibly
nested) Keycloak group, the client roles its members hold, and the custodian
group(s) that may manage its membership.

| | |
| --- | --- |
| Group | `keycloak.holos.run` |
| Kind | `Group` |
| List kind | `GroupList` |
| Plural | `groups` |
| Singular | `group` |
| Categories | `holos`, `keycloak` |
| Scope | Namespaced |
| Versions | `v1alpha1` (served, storage) |

## v1alpha1

### spec

GroupSpec defines the desired state of a Group: a (possibly
nested) Keycloak group, the client roles its members hold, and the custodian
group(s) that may manage its membership. Keycloak realm groups are a
single global namespace while this CR is Kubernetes-namespaced, so ownership
is tracked via a durable claim marker on status (the claim model quay.holos.run's
Organization uses).

- **Field:** `spec.adopt`\
  **Type:** `boolean`\
  **Required:** no\
  **Description:** Adopt opts in to taking ownership of a pre-existing, externally-created Keycloak group at the same path (the claim model, as quay.holos.run's Organization uses it). Default false: a group this CR did not create and does not already own is a Conflict (Ready=False, reason Conflict) and is never silently seized — Keycloak realm groups are a single global namespace while this CR is Kubernetes-namespaced, so without this guard a namespaced tenant CR could take over a platform or another tenant's group by path. Set adopt: true to deliberately claim such a group. When this resource is deleted, an adopted group is released unless deletionPolicy is Delete.

- **Field:** `spec.clientRoles`\
  **Type:** `[]object`\
  **Required:** no\
  **Description:** ClientRoles optionally lists the client roles every member of this group holds. Each entry names its target client by EXACTLY ONE of clientRef (a same-namespace Client CR) or clientId (a Keycloak clientId directly — the Quay use case, for the platform-reserved Quay client where no tenant CR exists), plus the role name. A member of the group thereby holds the named client roles, which reach the target client's token via that client's per-client client-role mapper. The direct clientId path may name any client and any role; the controller reserves nothing, though Keycloak may refuse the mapping (with FGAP v2 enabled it refuses to map any realm-management role unless the controller's credential is a realm admin). Cross-service relying parties key on the group name in the shared groups claim, not on these roles.

- **Field:** `spec.clientRoles[].clientId`\
  **Type:** `string`\
  **Required:** no\
  **Description:** ClientID names the target Keycloak clientId directly (e.g. https://quay.example.com), bypassing same-namespace Client CR resolution. It is the mechanism for conferring a role on a client that has no same-namespace Client CR (such as a platform client). It may name any client and confer any role name — the controller reserves nothing. Mutually exclusive with ClientRef.

- **Field:** `spec.clientRoles[].clientRef`\
  **Type:** `string`\
  **Required:** no\
  **Description:** ClientRef is the metadata.name of the Client resource the role is scoped to — a Kubernetes object name, not the client's URL-shaped clientId. The reconciler resolves the named Client CR in the referring resource's namespace and derives the Keycloak clientId from its spec.clientId, mirroring how a Repository resolves its OrganizationRef to an Organization's spec.name (api/quay/v1alpha1). This keeps the reference a valid object name even though the underlying Keycloak clientId is a URL. Mutually exclusive with ClientID.

- **Field:** `spec.clientRoles[].role`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Role is the client role name (e.g. owner, editor, viewer — the primitive triad).

- **Field:** `spec.custodians`\
  **Type:** `[]object`\
  **Required:** no\
  **Description:** Custodians optionally lists the custodian group(s) whose members may manage this group's membership (the custodian model). An empty or omitted list means no delegated custodian management is configured for this group. Custodians require Keycloak fine-grained admin permissions v2 (FGAP v2) on the realm (adminPermissionsEnabled: true), because delegation is written as policies and permissions on the realm's admin-permissions client, which exists only when FGAP v2 is enabled. Without it the group reports Ready=False and nothing is granted. Writing those policies needs the realm-management manage-realm role on the controller's credential. A group without custodians needs neither. A custodian reaches a delegated group by ID (GET /groups/{id}) or by path (GET /group-by-path/...), not by search: listing and searching groups (GET /groups, /groups/count, a parent's /children) answer 403. Searching would take the realm-management query-groups role as well, and with FGAP v2 enabled only a realm admin may map realm-management roles; the controller is deliberately not given realm-admin.

- **Field:** `spec.custodians[].path`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Path is the Keycloak group path of the custodian group whose members may manage the declaring group's membership (e.g. projects/my-project/custodians/owner).

- **Field:** `spec.deletionPolicy`\
  **Type:** `string`\
  **Required:** no\
  **Description:** DeletionPolicy controls how the controller handles the Keycloak group when this resource is deleted. Delete removes the group after verifying the live group still has the UUID recorded in status. Orphan leaves the group and all controller-added Keycloak side effects untouched. When omitted, a group this resource created is deleted, while an adopted group is released after pruning the roles and custodian delegation added by this resource. One of: `Delete`, `Orphan`.

- **Field:** `spec.instanceRef`\
  **Type:** `object`\
  **Required:** yes\
  **Description:** InstanceRef references the Instance this group is provisioned in. A cross-namespace reference (Namespace set to a different namespace) is gated by a security.holos.run ReferenceGrant in the instance's namespace.

- **Field:** `spec.instanceRef.name`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Name of the Instance resource to target.

- **Field:** `spec.instanceRef.namespace`\
  **Type:** `string`\
  **Required:** no\
  **Description:** Namespace of the Instance. When omitted the instance is resolved in the referring resource's own namespace. When set to a different namespace, the cross-namespace reference must be authorized by a security.holos.run ReferenceGrant in the target namespace.

- **Field:** `spec.path`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Path is the group's full Keycloak group path (e.g. projects/my-project/roles/owner). It is the group's durable identity and is immutable: renaming it would target a different Keycloak group, breaking the ownership claim. Use a nested path for the idiomatic projects/&lt;project&gt;/roles/{owner,editor,viewer} layout.

### status

GroupStatus defines the observed state of a Group, following
the Gateway-API status convention plus the durable ownership marker the claim
model requires (as quay.holos.run's Organization does).

- **Field:** `status.adopted`\
  **Type:** `boolean`\
  **Required:** no\
  **Description:** Adopted records whether this CR adopted a pre-existing Keycloak group at the same path (spec.adopt: true) rather than creating it. An adopted group is released, never deleted, on CR removal — so adoption is non-destructive to a group the platform did not create. Created and Adopted are mutually exclusive outcomes of the claim model.

- **Field:** `status.conditions`\
  **Type:** `[]object`\
  **Required:** no\
  **Description:** Conditions represent the latest available observations of the group's state.

- **Field:** `status.conditions[].lastTransitionTime`\
  **Type:** `string (date-time)`\
  **Required:** yes\
  **Description:** lastTransitionTime is the last time the condition transitioned from one status to another. This should be when the underlying condition changed. If that is not known, then using the time when the API field changed is acceptable.

- **Field:** `status.conditions[].message`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** message is a human readable message indicating details about the transition. This may be an empty string.

- **Field:** `status.conditions[].observedGeneration`\
  **Type:** `integer (int64)`\
  **Required:** no\
  **Description:** observedGeneration represents the .metadata.generation that the condition was set based upon. For instance, if .metadata.generation is currently 12, but the .status.conditions[x].observedGeneration is 9, the condition is out of date with respect to the current state of the instance.

- **Field:** `status.conditions[].reason`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** reason contains a programmatic identifier indicating the reason for the condition's last transition. Producers of specific condition types may define expected values and meanings for this field, and whether the values are considered a guaranteed API. The value should be a CamelCase string. This field may not be empty.

- **Field:** `status.conditions[].status`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** status of the condition, one of True, False, Unknown. One of: `True`, `False`, `Unknown`.

- **Field:** `status.conditions[].type`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** type of condition in CamelCase or in foo.example.com/CamelCase.

- **Field:** `status.created`\
  **Type:** `boolean`\
  **Required:** no\
  **Description:** Created is the durable ownership marker of the claim model (as quay.holos.run's Organization keeps it): it records whether this CR created the Keycloak group (true) versus adopted or has not yet provisioned one (false). It is the controller-managed owner record persisted on the resource's own status so it survives controller restarts; the finalizer deletes the Keycloak group only when Created is true, never an adopted group. A group this resource creates also carries the attribute holos.run/owner-uid set to this resource's UID, so the record of the create survives a lost status write: a group with that attribute is treated as created by this resource, including by the finalizer, and one carrying another UID is not.

- **Field:** `status.groupID`\
  **Type:** `string`\
  **Required:** no\
  **Description:** GroupID is the immutable Keycloak UUID of the group this CR provisioned or adopted. It is the durable ownership identity the claim model verifies: a Keycloak group path is reusable (a group can be deleted and a different one recreated at the same path out of band), but its UUID is not, so before reconciling an owned group or deleting it on finalization the controller confirms the group currently at the path still carries this UUID. A mismatch means the original group was replaced by a foreign group, which is treated as a Conflict (and never deleted) rather than silently seized.

- **Field:** `status.lastDriftTime`\
  **Type:** `string (date-time)`\
  **Required:** no\
  **Description:** LastDriftTime is the last time the controller remediated out-of-band drift. It is set with LastMutationReason=DriftRemediation and preserved across later spec-driven mutations.

- **Field:** `status.lastMutatedTime`\
  **Type:** `string (date-time)`\
  **Required:** no\
  **Description:** LastMutatedTime is the last time the controller actually changed Keycloak for this group, such as creating the group, assigning or removing a client role, or changing custodian delegation.

- **Field:** `status.lastMutationReason`\
  **Type:** `string`\
  **Required:** no\
  **Description:** LastMutationReason classifies the cause of the last remote mutation. It is written together with lastMutatedTime. One of: `SpecChange`, `DriftRemediation`.

- **Field:** `status.lastValidatedTime`\
  **Type:** `string (date-time)`\
  **Required:** no\
  **Description:** LastValidatedTime is the last time the controller successfully read Keycloak and confirmed or restored the declared group state. It is not advanced on failed remote reads or failed verification, so stale values remain visible.

- **Field:** `status.managedClientRoles`\
  **Type:** `[]string`\
  **Required:** no\
  **Description:** ManagedClientRoles records the client roles this CR has conferred on the group, each an opaque controller-owned key encoding a (clientId, role) pair, so a role dropped from spec.clientRoles is unassigned from the Keycloak group on the next reconcile rather than left active (the conferral is reconciled to the desired set, not add-only). The encoding is an internal detail and not a stable API; do not parse these entries.

- **Field:** `status.managedCustodians`\
  **Type:** `[]string`\
  **Required:** no\
  **Description:** ManagedCustodians records the custodian group paths this CR has wired FGAP v2 delegation for, so a custodian dropped from spec.custodians has its delegation removed from the aggregate policies and permissions on the next reconcile rather than left able to manage membership. Delegation is reconciled to the desired set, not add-only.

- **Field:** `status.observedGeneration`\
  **Type:** `integer (int64)`\
  **Required:** no\
  **Description:** ObservedGeneration is the most recent generation observed for this Group by the controller.
