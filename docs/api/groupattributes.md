---
description: GroupAttribute is the Schema for the groupattributes API.
docsite: true
title: GroupAttribute
---

GroupAttribute is the Schema for the groupattributes API. It ensures one
value is in the list of one attribute key on the Keycloak group of a Group,
without patching the Group itself, and removes only that value when it is
deleted. A value already in the list when the resource is created is treated
as its own and removed on deletion, unless deletionPolicy is Orphan or
another GroupAttribute declares it.

It writes any key and value on any group it can reach. The editor role is
therefore not aggregated to tenants: the platform renders GroupAttributes.
A consumer that maps group attributes to permissions must not let a tenant
write them.

| | |
| --- | --- |
| Group | `keycloak.holos.run` |
| Kind | `GroupAttribute` |
| List kind | `GroupAttributeList` |
| Plural | `groupattributes` |
| Singular | `groupattribute` |
| Categories | `holos`, `keycloak` |
| Scope | Namespaced |
| Versions | `v1alpha1` (served, storage) |

## v1alpha1

### spec

GroupAttributeSpec defines the desired state of one attribute value on a
Keycloak group: a single target Group, an attribute key, and one value this
CR ensures the key's list holds. Several GroupAttributes may name the same
group and key; each adds and removes only its own value.

- **Field:** `spec.deletionPolicy`\
  **Type:** `string`\
  **Required:** no\
  **Description:** DeletionPolicy controls what the controller does to the attribute value this resource manages when the resource is deleted. Delete removes the value from the key's list, unless another GroupAttribute still declares the same value for the same group and key, and removes the key when its list becomes empty. Orphan leaves the value in Keycloak. When omitted, the controller removes the value, matching Delete. A value that was already in the key's list when this resource was created is treated as managed by it and is removed too, unless deletionPolicy is Orphan or another GroupAttribute declares it. A Keycloak group that no longer exists counts as removed, so deleting the Group first does not block the deletion. One of: `Delete`, `Orphan`.

- **Field:** `spec.groupRef`\
  **Type:** `object`\
  **Required:** yes\
  **Description:** GroupRef names the Group whose Keycloak group carries the attribute. It is immutable. An omitted namespace defaults to this CR's namespace; a cross-namespace reference requires a security.holos.run ReferenceGrant in the group's namespace that allows the GroupAttribute kind.

- **Field:** `spec.groupRef.name`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Name is the metadata.name of the Group resource.

- **Field:** `spec.groupRef.namespace`\
  **Type:** `string`\
  **Required:** no\
  **Description:** Namespace of the Group. When omitted the group is resolved in the membership CR's namespace. When set to a different namespace, the reference must be authorized by a security.holos.run ReferenceGrant in the group's namespace.

- **Field:** `spec.instanceRef`\
  **Type:** `object`\
  **Required:** yes\
  **Description:** InstanceRef references the Instance this attribute value is reconciled against. It is immutable. The reconciler also requires the referenced Group's instanceRef, after namespace defaulting, to match this value exactly; a mismatch is Ready=False with reason InstanceMismatch and no Keycloak mutation.

- **Field:** `spec.instanceRef.name`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Name of the Instance resource to target.

- **Field:** `spec.instanceRef.namespace`\
  **Type:** `string`\
  **Required:** no\
  **Description:** Namespace of the Instance. When omitted the instance is resolved in the referring resource's own namespace. When set to a different namespace, the cross-namespace reference must be authorized by a security.holos.run ReferenceGrant in the target namespace.

- **Field:** `spec.key`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Key is the name of the Keycloak group attribute, e.g. temporal.io/namespaces. The controller's own owner marker, holos.run/owner-uid, is reserved and refused. Changing the key moves this CR's value: the reconciler removes the value from the old key, unless another GroupAttribute declares it, and adds it to the new one.

- **Field:** `spec.value`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Value is the one value this CR ensures the key's list holds. Other values of the key, written by other GroupAttributes or out of band, are left alone. Changing the value removes the old one, unless another GroupAttribute declares it, and adds the new one.

### status

GroupAttributeStatus defines the observed state of a GroupAttribute. It
follows the Gateway-API status convention and the drift-observability
timestamp contract for external-resource CRs.

- **Field:** `status.conditions`\
  **Type:** `[]object`\
  **Required:** no\
  **Description:** Conditions represent the latest available observations of the attribute value's state.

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

- **Field:** `status.groupID`\
  **Type:** `string`\
  **Required:** no\
  **Description:** GroupID is the immutable Keycloak UUID of the group this CR last wrote its value to. Finalization removes the value from this group, so a replacement group at the same path is never touched.

- **Field:** `status.lastDriftTime`\
  **Type:** `string (date-time)`\
  **Required:** no\
  **Description:** LastDriftTime is the last time the controller put back a value another writer had dropped. It is set with LastMutationReason=DriftRemediation and preserved across later spec-driven mutations.

- **Field:** `status.lastMutatedTime`\
  **Type:** `string (date-time)`\
  **Required:** no\
  **Description:** LastMutatedTime is the last time the controller actually changed Keycloak for this attribute value, by adding or removing it.

- **Field:** `status.lastMutationReason`\
  **Type:** `string`\
  **Required:** no\
  **Description:** LastMutationReason classifies the cause of the last remote mutation. It is written together with lastMutatedTime. One of: `SpecChange`, `DriftRemediation`.

- **Field:** `status.lastValidatedTime`\
  **Type:** `string (date-time)`\
  **Required:** no\
  **Description:** LastValidatedTime is the last time the controller successfully read Keycloak and confirmed or restored the declared attribute value. It is not advanced on failed remote reads or writes, so stale values remain visible.

- **Field:** `status.managedKey`\
  **Type:** `string`\
  **Required:** no\
  **Description:** ManagedKey is the attribute key this CR last ensured its value under. Together with managedValue it records what finalization, or a later change of spec.key or spec.value, removes. Controller-owned.

- **Field:** `status.managedValue`\
  **Type:** `string`\
  **Required:** no\
  **Description:** ManagedValue is the attribute value this CR last ensured under managedKey. Controller-owned.

- **Field:** `status.observedGeneration`\
  **Type:** `integer (int64)`\
  **Required:** no\
  **Description:** ObservedGeneration is the most recent generation observed for this GroupAttribute by the controller.
