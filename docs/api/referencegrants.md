---
description: ReferenceGrant identifies kinds of resources in other namespaces that are trusted to reference the specified kinds of resources in the same namespace as the policy.
docsite: true
title: ReferenceGrant
---

ReferenceGrant identifies kinds of resources in other namespaces that are
trusted to reference the specified kinds of resources in the same namespace as
the policy. It mirrors gateway.networking.k8s.io ReferenceGrant and,
like its upstream counterpart, is statusless declarative policy: it has no
dedicated reconciler and no status subresource — consuming controllers read it
via the internal/referencegrant authorization helper.

| | |
| --- | --- |
| Group | `security.holos.run` |
| Kind | `ReferenceGrant` |
| List kind | `ReferenceGrantList` |
| Plural | `referencegrants` |
| Singular | `referencegrant` |
| Categories | `holos` |
| Scope | Namespaced |
| Versions | `v1alpha1` (served, storage) |

## v1alpha1

### spec

Spec defines the desired state of the ReferenceGrant. It is required: a
grant with no spec authorizes nothing, and omitting it would let an empty
grant bypass the from/to MinItems validation, so the API server rejects a
ReferenceGrant without a spec.

- **Field:** `spec.from`\
  **Type:** `[]object`\
  **Required:** yes\
  **Description:** From describes the trusted namespaces and kinds that may reference objects matching To. At least one entry is required.

- **Field:** `spec.from[].group`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Group is the API group of the referrer. The empty string ("") matches the Kubernetes core API group. The group is matched exactly.

- **Field:** `spec.from[].kind`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Kind is the kind of the referrer (e.g. Instance). It is matched exactly and is required.

- **Field:** `spec.from[].namespace`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Namespace is the namespace the referrer must live in. Unlike upstream Gateway API, the namespace is always required: a grant trusts a specific source namespace, never "any namespace".

- **Field:** `spec.to`\
  **Type:** `[]object`\
  **Required:** yes\
  **Description:** To describes the kinds, in this ReferenceGrant's own namespace, that the trusted referrers in From may reference. At least one entry is required.

- **Field:** `spec.to[].group`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Group is the API group of the target. The empty string ("") matches the Kubernetes core API group. The group is matched exactly.

- **Field:** `spec.to[].kind`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Kind is the kind of the target (e.g. Secret). It is matched exactly and is required.

- **Field:** `spec.to[].name`\
  **Type:** `string`\
  **Required:** no\
  **Description:** Name, when set, constrains the grant to a single named target object of the given group/kind. When omitted (nil), the grant applies to all objects of that group/kind in the namespace.
