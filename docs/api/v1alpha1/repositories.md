---
description: Repository declares a Quay repository in a managed Organization, created and kept in sync by the platform controller.
docsite: true
title: Repository
---

Repository declares a Quay repository in a managed Organization, created and
kept in sync by the platform controller.

| | |
| --- | --- |
| API version | `quay.holos.run/v1alpha1` |
| Kind | `Repository` |
| List kind | `RepositoryList` |
| Plural | `repositories` |
| Singular | `repository` |
| Categories | `holos`, `quay` |
| Scope | Namespaced |
| Versions | `v1alpha1` (served, storage) |

## `spec`

**Type:** `object`\
**Required:** no\
**Description:** RepositorySpec describes a Quay repository inside an Organization managed by this API group. The controller resolves the owning Quay organization through organizationRef and keeps repository visibility, description, and optional webhook configuration in sync.

## `spec.adopt`

**Type:** `boolean`\
**Required:** no\
**Description:** Adopt opts in to claiming a pre-existing Quay repository with the same name. It defaults to false; without this opt-in, an unowned existing repository is reported as a conflict and is never silently managed. An adopted repository is released, not deleted, when this resource is removed.

## `spec.caBundle`

**Type:** `string (byte)`\
**Required:** no\
**Description:** CABundle carries PEM-encoded x509 CA certificates the controller trusts in addition to its system store when reaching the Quay API. The API server serializes this byte slice as one base64 string. When omitted or empty, the controller uses only its system trust store. The maximum length applies to the base64-encoded API representation.

## `spec.credentialsSecretRef`

**Type:** `object`\
**Required:** no\
**Description:** CredentialsSecretRef selects the controller-namespace Secret containing the Quay API URL and OAuth token. When omitted, the controller uses holos-controller-quay-creds. This is separate from webhook.urlSecretRef, which points at a Secret in the Repository namespace. Default: `{"name":"holos-controller-quay-creds"}`.

## `spec.credentialsSecretRef.key`

**Type:** `string`\
**Required:** no\
**Description:** Key overrides which Secret entry contains the Quay OAuth token. When omitted, the controller reads token. The url and optional username entries are always read from keys named url and username.

## `spec.credentialsSecretRef.name`

**Type:** `string`\
**Required:** no\
**Description:** Name is the Secret name in the controller namespace. When omitted, it defaults to holos-controller-quay-creds, the platform credential Secret created at runtime. Default: `holos-controller-quay-creds`.

## `spec.deletionPolicy`

**Type:** `string`\
**Required:** no\
**Description:** DeletionPolicy controls what happens to the Quay repository when this resource is deleted. Delete removes the repository from Quay after verifying this resource still owns it. Orphan leaves the repository in place and removes only this controller's ownership marker from the repository description, keeping any recorded push webhook in place so a replacement resource can adopt the repository later. When omitted, the behavior follows how ownership was established: a repository this resource created is deleted, and an adopted repository is released without being deleted. One of: `Delete`, `Orphan`.

## `spec.description`

**Type:** `string`\
**Required:** no\
**Description:** Description is a human-readable repository description shown by Quay. It is optional, has no default, and does not affect access.

## `spec.name`

**Type:** `string`\
**Required:** yes\
**Description:** Name is the repository name within the resolved Quay organization. It is required, immutable, and has no default.

## `spec.organizationRef`

**Type:** `string`\
**Required:** yes\
**Description:** OrganizationRef is the name of the owning Organization resource in this namespace. It is required, immutable, and has no default. The controller uses that Organization's spec.name as the Quay namespace instead of letting this resource name any Quay organization directly.

## `spec.visibility`

**Type:** `string`\
**Required:** no\
**Description:** Visibility controls whether anonymous users may pull from the repository. It is optional and defaults to private. One of: `public`, `private`. Default: `private`.

## `spec.webhook`

**Type:** `object`\
**Required:** no\
**Description:** Webhook configures an optional repo_push notification on the repository. When omitted, the controller removes any webhook notification it owns. Quay stops a notification after three failed deliveries in a row, retries included; the controller starts it again the next time it reconciles the Repository, at most 30 minutes later with webhook.urlSecretRef.

## `spec.webhook.url`

**Type:** `string`\
**Required:** no\
**Description:** URL is the inline webhook target URL. It is optional, has no default, and must be set only when urlSecretRef is omitted.

## `spec.webhook.urlSecretRef`

**Type:** `object`\
**Required:** no\
**Description:** URLSecretRef selects a Secret key in the Repository namespace that contains the webhook target URL. It is optional, has no default, and must be set only when url is omitted.

## `spec.webhook.urlSecretRef.key`

**Type:** `string`\
**Required:** yes\
**Description:** Key is the Secret data key containing the URL. It is required and has no default.

## `spec.webhook.urlSecretRef.name`

**Type:** `string`\
**Required:** yes\
**Description:** Name is the Secret name in the Repository namespace. It is required and has no default.

## `status`

**Type:** `object`\
**Required:** no\
**Description:** RepositoryStatus reports what the controller most recently observed and changed in Quay for a Repository.

## `status.conditions`

**Type:** `[]object`\
**Required:** no\
**Description:** Conditions are the current Accepted, Programmed, Ready, and WebhookConfigured observations for the repository. They are omitted until the controller has reconciled the resource.

## `status.conditions[].lastTransitionTime`

**Type:** `string (date-time)`\
**Required:** yes\
**Description:** lastTransitionTime is the last time the condition transitioned from one status to another. This should be when the underlying condition changed. If that is not known, then using the time when the API field changed is acceptable.

## `status.conditions[].message`

**Type:** `string`\
**Required:** yes\
**Description:** message is a human readable message indicating details about the transition. This may be an empty string.

## `status.conditions[].observedGeneration`

**Type:** `integer (int64)`\
**Required:** no\
**Description:** observedGeneration represents the .metadata.generation that the condition was set based upon. For instance, if .metadata.generation is currently 12, but the .status.conditions[x].observedGeneration is 9, the condition is out of date with respect to the current state of the instance.

## `status.conditions[].reason`

**Type:** `string`\
**Required:** yes\
**Description:** reason contains a programmatic identifier indicating the reason for the condition's last transition. Producers of specific condition types may define expected values and meanings for this field, and whether the values are considered a guaranteed API. The value should be a CamelCase string. This field may not be empty.

## `status.conditions[].status`

**Type:** `string`\
**Required:** yes\
**Description:** status of the condition, one of True, False, Unknown. One of: `True`, `False`, `Unknown`.

## `status.conditions[].type`

**Type:** `string`\
**Required:** yes\
**Description:** type of condition in CamelCase or in foo.example.com/CamelCase.

## `status.created`

**Type:** `boolean`\
**Required:** no\
**Description:** Created records whether this resource created the Quay repository. True means finalization may delete the repository. False means the resource adopted an existing repository and finalization only releases it. When omitted, the controller has not recorded ownership yet.

## `status.lastDriftTime`

**Type:** `string (date-time)`\
**Required:** no\
**Description:** LastDriftTime is the last time the controller remediated out-of-band drift. It is omitted until drift remediation occurs and is preserved across later spec-driven mutations.

## `status.lastMutatedTime`

**Type:** `string (date-time)`\
**Required:** no\
**Description:** LastMutatedTime is the last time the controller actually changed Quay for this repository, such as creating the repo, updating its visibility or description, or reconciling its webhook. It is omitted until the first remote mutation.

## `status.lastMutationReason`

**Type:** `string`\
**Required:** no\
**Description:** LastMutationReason classifies why the last remote mutation happened. It is written with lastMutatedTime and omitted when no mutation has been recorded. One of: `SpecChange`, `DriftRemediation`.

## `status.lastValidatedTime`

**Type:** `string (date-time)`\
**Required:** no\
**Description:** LastValidatedTime is the last time the controller successfully read Quay and confirmed or restored the declared repository state. It is omitted until the first successful validation.

## `status.observedGeneration`

**Type:** `integer (int64)`\
**Required:** no\
**Description:** ObservedGeneration is the latest metadata.generation the controller has reconciled. It is omitted until the first status write.

## `status.quayRepository`

**Type:** `string`\
**Required:** no\
**Description:** QuayRepository is the resolved Quay repository path in the form organization/name. The controller records it after provisioning so finalization can delete the same remote repository even if the owning Organization resource is later unavailable. It is omitted until a repository has been provisioned.

## `status.webhookNotificationUUID`

**Type:** `string`\
**Required:** no\
**Description:** WebhookNotificationUUID is the Quay UUID of the repo_push webhook notification this resource created. It is omitted when this resource has not created a webhook. The controller records it as the primary deletion gate and can recover it from the webhook's resource-specific title if a status write is lost.
