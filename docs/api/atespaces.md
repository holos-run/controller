---
description: Atespace declares an atespace in Agent Substrate and its access policy, created, kept and deleted by the platform controller.
docsite: true
title: Atespace
---

Atespace declares an atespace in Agent Substrate and its access policy,
created, kept and deleted by the platform controller. The atespace's name
is this resource's name.

The controller serves this kind in one namespace only, the one it is
configured with, because an atespace is global in Substrate and making one
takes Substrate's global owner: the controller does not watch any other
namespace, so an Atespace there has no status and changes nothing. Whoever
may write an Atespace in that namespace may create, take over and delete
any atespace.

An atespace that already exists and that this resource did not create is
a Conflict unless spec.adopt is set, so a resource of the same name as an
atespace another tool made, such as one an instance of a
ResourceGraphDefinition writes, cannot take it over or delete it. Substrate
keeps no field an owner marker could go in, so the record of ownership is
status.uid and status.created alone, and the controller reads the resource
from the API server, not its cache, before it decides.

| | |
| --- | --- |
| Group | `substrate.holos.run` |
| Kind | `Atespace` |
| List kind | `AtespaceList` |
| Plural | `atespaces` |
| Singular | `atespace` |
| Categories | `holos`, `substrate` |
| Scope | Namespaced |
| Versions | `v1alpha1` (served, storage) |

## v1alpha1

### spec

Spec is the desired state of the atespace.

- **Field:** `spec.adopt`\
  **Type:** `boolean`\
  **Required:** no\
  **Description:** Adopt opts in to taking over an atespace of this resource's name that already exists in Substrate and that this resource has not recorded as its own, with its actors, templates and access policy. It defaults to false: without it, such an atespace is a Conflict, Ready is False, and the controller neither changes it nor, when this resource is deleted, deletes it. An atespace this resource created, or one it already recorded as adopted (status.uid), stays its own whatever this field says.

- **Field:** `spec.deletionPolicy`\
  **Type:** `string`\
  **Required:** no\
  **Description:** DeletionPolicy controls what happens to the atespace in Substrate when this resource is deleted. Delete deletes the atespace's actor templates, actors and tags, and then the atespace, whoever made them, but only the atespace this resource created or adopted (status.uid): one it never recorded is left. Orphan leaves the atespace and everything in it, and removes only the finalizer, so another resource of the same name can adopt it later. When omitted, the behavior follows how the controller came to own the atespace: one this resource created is deleted, and one it adopted is orphaned. One of: `Delete`, `Orphan`.

- **Field:** `spec.editors`\
  **Type:** `[]string`\
  **Required:** no\
  **Description:** Editors are the principals the controller binds to the editor role of the atespace's access policy, with the same rules as owners. When omitted, the controller binds no editor, and removes from the editor binding only an editor it bound before.

- **Field:** `spec.owners`\
  **Type:** `[]string`\
  **Required:** yes\
  **Description:** Owners are the principals the controller binds to the owner role of the atespace's access policy, named default. At least one is required. The controller adds each one that is missing and leaves every other member of the binding, so an owner added through Substrate's API stays. A principal removed from this list is removed from the binding only if the controller added it there; one that was already bound when this list first named it is left in place.

### status

Status is the observed state of the atespace.

- **Field:** `status.conditions`\
  **Type:** `[]object`\
  **Required:** no\
  **Description:** Conditions are the current Accepted, Programmed and Ready observations. They are omitted until the controller has reconciled the resource.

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
  **Description:** Created records whether this resource created the atespace. True means an omitted deletionPolicy deletes it; false means the atespace already existed and was adopted, so an omitted deletionPolicy orphans it. It is recorded once: an adopted atespace that is deleted in Substrate and made again by the controller stays adopted. It is omitted until the controller has recorded ownership.

- **Field:** `status.lastDriftTime`\
  **Type:** `string (date-time)`\
  **Required:** no\
  **Description:** LastDriftTime is the last time the controller put back a change made in Substrate. It is omitted until the first such repair.

- **Field:** `status.lastMutatedTime`\
  **Type:** `string (date-time)`\
  **Required:** no\
  **Description:** LastMutatedTime is the last time the controller changed Substrate for this atespace: created it, or created or updated its access policy. It is omitted until the first change.

- **Field:** `status.lastMutationReason`\
  **Type:** `string`\
  **Required:** no\
  **Description:** LastMutationReason says why the last change happened. It is written with lastMutatedTime and omitted until the first change.

- **Field:** `status.lastValidatedTime`\
  **Type:** `string (date-time)`\
  **Required:** no\
  **Description:** LastValidatedTime is the last time the controller read Substrate and confirmed or restored the atespace and its access policy. It is omitted until the first successful validation.

- **Field:** `status.managedBindings`\
  **Type:** `[]object`\
  **Required:** no\
  **Description:** ManagedBindings are the access policy members the controller itself added, by role, and still keeps, as of the last successful reconcile. A member listed here and no longer in the spec is removed from the policy. A member the spec names that was already in the policy before the controller bound it, such as one an owner added through the API, is not listed, and is never removed. Omitted until the policy has been reconciled, or while the controller has added no member.

- **Field:** `status.managedBindings[].members`\
  **Type:** `[]string`\
  **Required:** yes\
  **Description:** Members are the principals the controller bound to the role.

- **Field:** `status.managedBindings[].role`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Role is the access policy role, owner or editor.

- **Field:** `status.observedGeneration`\
  **Type:** `integer (int64)`\
  **Required:** no\
  **Description:** ObservedGeneration is the latest metadata.generation the controller has reconciled. It is omitted until the first status write.

- **Field:** `status.uid`\
  **Type:** `string`\
  **Required:** no\
  **Description:** UID is the atespace's uid in Substrate. It is omitted until the controller has created or adopted the atespace.
