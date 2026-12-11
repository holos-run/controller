---
description: Instance is the Schema for the instances API.
docsite: true
title: Instance
---

Instance is the Schema for the instances API. It is the
centrally-managed reference to one Keycloak target and realm the rest of the
keycloak.holos.run resources reconcile against.

| | |
| --- | --- |
| Group | `keycloak.holos.run` |
| Kind | `Instance` |
| List kind | `InstanceList` |
| Plural | `instances` |
| Singular | `instance` |
| Categories | `holos`, `keycloak` |
| Scope | Namespaced |
| Versions | `v1alpha1` (served, storage) |

## v1alpha1

### spec

InstanceSpec defines the desired state of an Instance: how to
reach one Keycloak target and realm. It is the single, centrally-managed
holder of the connection configuration the rest of the keycloak.holos.run
Kinds reference via an InstanceReference. The design supports
multiple instances per cluster (e.g. pre-prod and prod) and a target that is
in-cluster, out-of-cluster, or in a remote cluster — each is a distinct
Instance.

Its only external coupling is the admin credential in CredentialsSecretRef
plus the optional CABundle trust anchor — never a Keycloak client-library
type import.

- **Field:** `spec.caBundle`\
  **Type:** `string (byte)`\
  **Required:** no\
  **Description:** CABundle carries PEM-encoded x509 CA certificates the controller trusts in addition to its system store when reaching the Keycloak admin API. Its semantics and serialization are the shared "CABundle convention" documented once in common_types.go: it follows the upstream Kubernetes caBundle convention (PEM certs serialized as a single base64 string) and an empty value uses the controller pod's system trust store unchanged. It is the trust anchor for an in-cluster Keycloak signed by the platform's local CA.

- **Field:** `spec.credentialsSecretRef`\
  **Type:** `object`\
  **Required:** no\
  **Description:** CredentialsSecretRef names the Secret holding the Keycloak admin credential the controller authenticates to the admin API with. A Secret named holos-controller-keycloak-creds in the holos-controller namespace is the suggested convention, and the field defaults to that name when omitted. The recommended auth is a confidential service-account client with realm-management roles, or a realm user with realm-management. This is the resource's only authentication dependency; its material is created at runtime and never committed (secret-handling guardrail). Default: `{"name":"holos-controller-keycloak-creds"}`.

- **Field:** `spec.credentialsSecretRef.key`\
  **Type:** `string`\
  **Required:** no\
  **Description:** Key within the Secret to read the credential from. When omitted the controller reads the conventional credential keys. Set it to narrow resolution to a specific entry.

- **Field:** `spec.credentialsSecretRef.name`\
  **Type:** `string`\
  **Required:** no\
  **Description:** Name of the Secret holding the Keycloak admin credential. When omitted it defaults to holos-controller-keycloak-creds, resolved in the controller's holos-controller namespace. An explicit empty string is rejected (MinLength) so it cannot bypass the default and leave the controller resolving an invalid Secret name. Default: `holos-controller-keycloak-creds`.

- **Field:** `spec.realm`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Realm is the Keycloak realm this instance targets (e.g. holos). It is required. An Instance binds one realm; targeting a second realm on the same Keycloak server is a second Instance.

- **Field:** `spec.url`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** URL is the Keycloak base/API URL the controller reaches the admin API at (e.g. https://keycloak-service:8443 for the in-cluster instance, or an external https URL for an out-of-cluster or remote-cluster target). It is required and must be an absolute https URL: the controller authenticates to this endpoint with the admin credential, so plaintext http is rejected at admission rather than silently sending the credential in the clear.

### status

InstanceStatus defines the observed state of an Instance. It
follows the Gateway-API status convention: a slice of standard
metav1.Conditions plus the observedGeneration the controller last reconciled.

- **Field:** `status.conditions`\
  **Type:** `[]object`\
  **Required:** no\
  **Description:** Conditions represent the latest available observations of the instance's reachability and readiness.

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

- **Field:** `status.lastValidatedTime`\
  **Type:** `string (date-time)`\
  **Required:** no\
  **Description:** LastValidatedTime is the last time the controller successfully read Keycloak and confirmed the target realm was reachable. It is not advanced on failed remote reads or failed verification, so stale values remain visible.

- **Field:** `status.observedGeneration`\
  **Type:** `integer (int64)`\
  **Required:** no\
  **Description:** ObservedGeneration is the most recent generation observed for this Instance by the controller.
