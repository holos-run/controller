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

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `spec.from` | []object | yes | From describes the trusted namespaces and kinds that may reference objects matching To. At least one entry is required. |
| `spec.from[].group` | string | yes | Group is the API group of the referrer. The empty string ("") matches the Kubernetes core API group. The group is matched exactly. |
| `spec.from[].kind` | string | yes | Kind is the kind of the referrer (e.g. Instance). It is matched exactly and is required. |
| `spec.from[].namespace` | string | yes | Namespace is the namespace the referrer must live in. Unlike upstream Gateway API, the namespace is always required: a grant trusts a specific source namespace, never "any namespace". |
| `spec.to` | []object | yes | To describes the kinds, in this ReferenceGrant's own namespace, that the trusted referrers in From may reference. At least one entry is required. |
| `spec.to[].group` | string | yes | Group is the API group of the target. The empty string ("") matches the Kubernetes core API group. The group is matched exactly. |
| `spec.to[].kind` | string | yes | Kind is the kind of the target (e.g. Secret). It is matched exactly and is required. |
| `spec.to[].name` | string |  | Name, when set, constrains the grant to a single named target object of the given group/kind. When omitted (nil), the grant applies to all objects of that group/kind in the namespace. |
