---
description: Repository declares a Quay repository in a managed Organization, created and kept in sync by the platform controller.
docsite: true
title: Repository
---

Repository declares a Quay repository in a managed Organization, created and
kept in sync by the platform controller.

| | |
| --- | --- |
| Group | `quay.holos.run` |
| Kind | `Repository` |
| List kind | `RepositoryList` |
| Plural | `repositories` |
| Singular | `repository` |
| Categories | `holos`, `quay` |
| Scope | Namespaced |
| Versions | `v1alpha1` (served, storage) |

## v1alpha1

### spec

RepositorySpec describes a Quay repository inside an Organization managed by
this API group. The controller resolves the owning Quay organization through
organizationRef and keeps repository visibility, description, and optional
webhook configuration in sync.

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `spec.adopt` | boolean |  | Adopt opts in to claiming a pre-existing Quay repository with the same name. It defaults to false; without this opt-in, an unowned existing repository is reported as a conflict and is never silently managed. An adopted repository is released, not deleted, when this resource is removed. |
| `spec.caBundle` | string (byte) |  | CABundle carries PEM-encoded x509 CA certificates the controller trusts in addition to its system store when reaching the Quay API. The API server serializes this byte slice as one base64 string. When omitted or empty, the controller uses only its system trust store. The maximum length applies to the base64-encoded API representation. |
| `spec.credentialsSecretRef` | object |  | CredentialsSecretRef selects the controller-namespace Secret containing the Quay API URL and OAuth token. When omitted, the controller uses holos-controller-quay-creds. This is separate from webhook.urlSecretRef, which points at a Secret in the Repository namespace. Default: `{"name":"holos-controller-quay-creds"}`. |
| `spec.credentialsSecretRef.key` | string |  | Key overrides which Secret entry contains the Quay OAuth token. When omitted, the controller reads token. The url and optional username entries are always read from keys named url and username. |
| `spec.credentialsSecretRef.name` | string |  | Name is the Secret name in the controller namespace. When omitted, it defaults to holos-controller-quay-creds, the platform credential Secret created at runtime. Default: `holos-controller-quay-creds`. |
| `spec.deletionPolicy` | string |  | DeletionPolicy controls what happens to the Quay repository when this resource is deleted. Delete removes the repository from Quay after verifying this resource still owns it. Orphan leaves the repository in place and removes only this controller's ownership marker from the repository description, keeping any recorded push webhook in place so a replacement resource can adopt the repository later. When omitted, the behavior follows how ownership was established: a repository this resource created is deleted, and an adopted repository is released without being deleted. One of: `Delete`, `Orphan`. |
| `spec.description` | string |  | Description is a human-readable repository description shown by Quay. It is optional, has no default, and does not affect access. |
| `spec.name` | string | yes | Name is the repository name within the resolved Quay organization. It is required, immutable, and has no default. |
| `spec.organizationRef` | string | yes | OrganizationRef is the name of the owning Organization resource in this namespace. It is required, immutable, and has no default. The controller uses that Organization's spec.name as the Quay namespace instead of letting this resource name any Quay organization directly. |
| `spec.visibility` | string |  | Visibility controls whether anonymous users may pull from the repository. It is optional and defaults to private. One of: `public`, `private`. Default: `private`. |
| `spec.webhook` | object |  | Webhook configures an optional repo_push notification on the repository. When omitted, the controller removes any webhook notification it owns. |
| `spec.webhook.url` | string |  | URL is the inline webhook target URL. It is optional, has no default, and must be set only when urlSecretRef is omitted. |
| `spec.webhook.urlSecretRef` | object |  | URLSecretRef selects a Secret key in the Repository namespace that contains the webhook target URL. It is optional, has no default, and must be set only when url is omitted. |
| `spec.webhook.urlSecretRef.key` | string | yes | Key is the Secret data key containing the URL. It is required and has no default. |
| `spec.webhook.urlSecretRef.name` | string | yes | Name is the Secret name in the Repository namespace. It is required and has no default. |

### status

RepositoryStatus reports what the controller most recently observed and
changed in Quay for a Repository.

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `status.conditions` | []object |  | Conditions are the current Accepted, Programmed, Ready, and WebhookConfigured observations for the repository. They are omitted until the controller has reconciled the resource. |
| `status.conditions[].lastTransitionTime` | string (date-time) | yes | lastTransitionTime is the last time the condition transitioned from one status to another. This should be when the underlying condition changed. If that is not known, then using the time when the API field changed is acceptable. |
| `status.conditions[].message` | string | yes | message is a human readable message indicating details about the transition. This may be an empty string. |
| `status.conditions[].observedGeneration` | integer (int64) |  | observedGeneration represents the .metadata.generation that the condition was set based upon. For instance, if .metadata.generation is currently 12, but the .status.conditions[x].observedGeneration is 9, the condition is out of date with respect to the current state of the instance. |
| `status.conditions[].reason` | string | yes | reason contains a programmatic identifier indicating the reason for the condition's last transition. Producers of specific condition types may define expected values and meanings for this field, and whether the values are considered a guaranteed API. The value should be a CamelCase string. This field may not be empty. |
| `status.conditions[].status` | string | yes | status of the condition, one of True, False, Unknown. One of: `True`, `False`, `Unknown`. |
| `status.conditions[].type` | string | yes | type of condition in CamelCase or in foo.example.com/CamelCase. |
| `status.created` | boolean |  | Created records whether this resource created the Quay repository. True means finalization may delete the repository. False means the resource adopted an existing repository and finalization only releases it. When omitted, the controller has not recorded ownership yet. |
| `status.lastDriftTime` | string (date-time) |  | LastDriftTime is the last time the controller remediated out-of-band drift. It is omitted until drift remediation occurs and is preserved across later spec-driven mutations. |
| `status.lastMutatedTime` | string (date-time) |  | LastMutatedTime is the last time the controller actually changed Quay for this repository, such as creating the repo, updating its visibility or description, or reconciling its webhook. It is omitted until the first remote mutation. |
| `status.lastMutationReason` | string |  | LastMutationReason classifies why the last remote mutation happened. It is written with lastMutatedTime and omitted when no mutation has been recorded. One of: `SpecChange`, `DriftRemediation`. |
| `status.lastValidatedTime` | string (date-time) |  | LastValidatedTime is the last time the controller successfully read Quay and confirmed or restored the declared repository state. It is omitted until the first successful validation. |
| `status.observedGeneration` | integer (int64) |  | ObservedGeneration is the latest metadata.generation the controller has reconciled. It is omitted until the first status write. |
| `status.quayRepository` | string |  | QuayRepository is the resolved Quay repository path in the form organization/name. The controller records it after provisioning so finalization can delete the same remote repository even if the owning Organization resource is later unavailable. It is omitted until a repository has been provisioned. |
| `status.webhookNotificationUUID` | string |  | WebhookNotificationUUID is the Quay UUID of the repo_push webhook notification this resource created. It is omitted when this resource has not created a webhook. The controller records it as the primary deletion gate and can recover it from the webhook's resource-specific title if a status write is lost. |
