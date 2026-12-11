---
description: Organization declares a Quay organization in the platform registry, created and kept in sync by the platform controller.
docsite: true
title: Organization
---

Organization declares a Quay organization in the platform registry, created
and kept in sync by the platform controller.

| | |
| --- | --- |
| Group | `quay.holos.run` |
| Kind | `Organization` |
| List kind | `OrganizationList` |
| Plural | `organizations` |
| Singular | `organization` |
| Categories | `holos`, `quay` |
| Scope | Namespaced |
| Versions | `v1alpha1` (served, storage) |

## v1alpha1

### spec

OrganizationSpec describes the Quay organization the platform controller
creates, adopts, and keeps in sync. Repositories are declared separately with
Repository resources. The only authentication input is credentialsSecretRef,
which points at a runtime Secret read by the controller.

- **Field:** `spec.adopt`\
  **Type:** `boolean`\
  **Required:** no\
  **Description:** Adopt opts in to claiming a pre-existing Quay organization with the same name. It defaults to false; without this opt-in, an unowned existing organization is reported as a conflict. An adopted organization is released, not deleted, when this resource is removed.

- **Field:** `spec.caBundle`\
  **Type:** `string (byte)`\
  **Required:** no\
  **Description:** CABundle carries PEM-encoded x509 CA certificates the controller trusts in addition to its system store when reaching the Quay API. The API server serializes this byte slice as one base64 string. When omitted or empty, the controller uses only its system trust store. The maximum length applies to the base64-encoded API representation.

- **Field:** `spec.credentialsSecretRef`\
  **Type:** `object`\
  **Required:** no\
  **Description:** CredentialsSecretRef selects the controller-namespace Secret containing the Quay API URL and OAuth token. When omitted, the controller uses holos-controller-quay-creds. The Secret material is created at runtime and is not stored in this resource. Default: `{"name":"holos-controller-quay-creds"}`.

- **Field:** `spec.credentialsSecretRef.key`\
  **Type:** `string`\
  **Required:** no\
  **Description:** Key overrides which Secret entry contains the Quay OAuth token. When omitted, the controller reads token. The url and optional username entries are always read from keys named url and username.

- **Field:** `spec.credentialsSecretRef.name`\
  **Type:** `string`\
  **Required:** no\
  **Description:** Name is the Secret name in the controller namespace. When omitted, it defaults to holos-controller-quay-creds, the platform credential Secret created at runtime. Default: `holos-controller-quay-creds`.

- **Field:** `spec.deletionPolicy`\
  **Type:** `string`\
  **Required:** no\
  **Description:** DeletionPolicy controls what happens to the Quay organization when this resource is deleted. Delete removes the organization from Quay after verifying this resource still owns it. Orphan leaves the organization in place and removes only this controller's ownership marker, so a replacement resource can adopt the organization later. When omitted, the behavior follows how ownership was established: an organization this resource created is deleted, and an adopted organization is released without being deleted. One of: `Delete`, `Orphan`.

- **Field:** `spec.email`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Email is the organization contact email Quay stores for the namespace. It is required, must look like an address with a non-empty local part and a DNS-style domain with at least two labels, has no default, and is reconciled if it drifts.

- **Field:** `spec.name`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Name is the Quay organization name to create or adopt. It is required, immutable, must be between 2 and 255 characters, and has no default; callers usually set it to metadata.name.

- **Field:** `spec.robot`\
  **Type:** `object`\
  **Required:** no\
  **Description:** Robot declares a Quay robot account the controller creates in this organization, grants spec.robot.role on every repository, and delivers to the Secret spec.robot.secretRef names. When omitted, the controller manages no such robot and removes one it created earlier, along with its Secret.

- **Field:** `spec.robot.name`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Name is the robot's short name. Quay names the robot "&lt;organization&gt;+&lt;name&gt;", which is the username in the delivered Secret. It is required and must be between 2 and 64 characters of lowercase letters, digits and underscores starting with a letter, which Quay requires of robot names; holos-owner, the ownership-marker robot, cannot match. Renaming the robot creates the new one and deletes the old one.

- **Field:** `spec.robot.role`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Role is the repository role the robot holds on every repository in the organization, both those that exist now and, through an organization default permission delegating to the robot, those created later. It is required with no default; write grants pull and push. One of: `read`, `write`, `admin`.

- **Field:** `spec.robot.secretRef`\
  **Type:** `object`\
  **Required:** yes\
  **Description:** SecretRef names the Secret the controller writes the robot's credential to. It is required. The controller writes the Secret only when a security.holos.run ReferenceGrant in secretRef.namespace has a from entry {group: quay.holos.run, kind: Organization, namespace: &lt;this Organization's namespace&gt;} and a to entry {group: "", kind: Secret, name: &lt;secretRef.name&gt;}. Here the grant authorizes a write, not a read: it lets this Organization put a credential into the namespace. A to entry without a name does not authorize the write. This applies even when the Secret is in the Organization's own namespace. Without the grant the RobotReady condition is False with reason RobotSecretNotGranted, a Secret the controller wrote earlier is deleted, and the robot's token is regenerated in Quay so a copy of the withdrawn token stops working. The Secret has type kubernetes.io/dockerconfigjson and these keys: - .dockerconfigjson: a Docker config whose auths entry for the registry host carries the robot's username, token and auth. - registry: the registry host, taken from the Quay API URL in the controller's credential (host and port, no scheme). - username: the robot's username, "&lt;organization&gt;+&lt;name&gt;". - token: the robot's token. The controller marks the Secret with the annotation quay.holos.run/robot-owner, whose value is "&lt;namespace&gt;/&lt;name&gt;/&lt;uid&gt;" of this Organization, and never overwrites or deletes a Secret without that exact value: an existing Secret it did not write sets RobotReady False with reason RobotSecretConflict. When the robot is created again or its token is regenerated in Quay, the Secret is updated. When this Organization, spec.robot, or the grant goes away, or secretRef changes, the Secret the controller wrote is deleted, before any call to Quay; when the robot itself stays, its token is then regenerated (see status.robot.tokenRevocationPending).

- **Field:** `spec.robot.secretRef.name`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Name is the name of the Secret. It is required and has no default.

- **Field:** `spec.robot.secretRef.namespace`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Namespace is the namespace of the Secret. It is required and has no default, even when it is the Organization's own namespace.

- **Field:** `spec.robots`\
  **Type:** `[]object`\
  **Required:** no\
  **Description:** Robots declares several Quay robot accounts the controller creates in this organization, each with its own role on every repository and its credential delivered to the Secrets it lists, in the forms they list. It is keyed by name. When omitted or empty, the controller manages no such robots and removes the ones it created earlier, along with their Secrets. spec.robot and spec.robots may be set together; their names must differ.

- **Field:** `spec.robots[].name`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Name is the robot's short name, unique within spec.robots and different from spec.robot.name. Quay names the robot "&lt;organization&gt;+&lt;name&gt;". It is required, with the same rules as spec.robot.name. Renaming a robot creates the new one and deletes the old one. A robot moved between spec.robot and spec.robots under the same name is kept, and its token is regenerated only when a Secret it was delivered to is withdrawn.

- **Field:** `spec.robots[].role`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Role is the repository role the robot holds on every repository in the organization, those that exist now and, through an organization default permission delegating to the robot, those created later. It is required with no default: read grants pull only, write grants pull and push. One of: `read`, `write`, `admin`.

- **Field:** `spec.robots[].secrets`\
  **Type:** `[]object`\
  **Required:** yes\
  **Description:** Secrets lists the Secrets the robot's credential is delivered to, each in its own form. It is required with at least one entry; a Secret is named by namespace and name, at most once across spec.robot and spec.robots. Each Secret is written only when a security.holos.run ReferenceGrant in its namespace has a from entry {group: quay.holos.run, kind: Organization, namespace: &lt;this Organization's namespace&gt;} and a to entry {group: "", kind: Secret, name: &lt;the Secret's name&gt;}, as for spec.robot.secretRef. A Secret without the grant sets RobotsReady False with reason RobotSecretNotGranted while the robot's other Secrets are still delivered. When a Secret the controller wrote is withdrawn, because its entry, its robot or its grant went away, the Secret is deleted before any call to Quay and, when the robot stays, the robot's token is regenerated and its other Secrets rewritten with the new one.

- **Field:** `spec.robots[].secrets[].format`\
  **Type:** `string`\
  **Required:** no\
  **Description:** Format is the form of the Secret. It defaults to DockerConfigJSON. In every form the controller marks the Secret with the annotations quay.holos.run/robot-owner, as for spec.robot, quay.holos.run/robot, the robot's username, and quay.holos.run/token-fingerprint, which is "sha256:" and the hex SHA-256 of the token and changes whenever the token is regenerated; status.robots[].tokenFingerprint carries the same value. - DockerConfigJSON: type kubernetes.io/dockerconfigjson with the keys .dockerconfigjson, registry, username and token, the same Secret spec.robot delivers. - ArgoCD: type Opaque, labeled argocd.argoproj.io/secret-type: repo-creds, with the keys type ("oci"), url ("oci://&lt;registry&gt;/&lt;organization&gt;/"), username and password. Argo CD uses a repo-creds Secret as the credential of every source whose URL starts with its url, so the one Secret covers every repository in the organization, those created later included; the trailing slash keeps it from covering another organization whose name starts with this one. The Secret has to be in Argo CD's namespace. Across spec.robots, an Organization delivers at most one ArgoCD Secret per namespace: Argo CD uses the first of two templates with the same url, which could hand a pull-only reader the push robot's token. A second one sets RobotsReady False with reason RobotSecretConflict, and no spec.robots robot is created or Secret written until it is gone. - Kargo: type Opaque, labeled kargo.akuity.io/cred-type: image, with the keys repoURL ("^&lt;registry&gt;/&lt;organization&gt;/" with the registry's dots escaped), repoURLIsRegex ("true"), username and password, which match every image in the organization. The Secret has to be in the Kargo Project's namespace. Across spec.robots, an Organization delivers at most one Kargo Secret per namespace, since Kargo too uses the first credential that matches; a second one is refused in the same way. One of: `DockerConfigJSON`, `ArgoCD`, `Kargo`. Default: `DockerConfigJSON`.

- **Field:** `spec.robots[].secrets[].name`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Name is the name of the Secret. It is required and has no default.

- **Field:** `spec.robots[].secrets[].namespace`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Namespace is the namespace of the Secret. It is required and has no default, even when it is the Organization's own namespace.

- **Field:** `spec.syncedTeams`\
  **Type:** `[]object`\
  **Required:** no\
  **Description:** SyncedTeams is the set of Quay teams the controller manages for this organization. Each entry binds team membership to an OIDC group and may add an organization default repository permission. When omitted or empty, no teams are managed.

- **Field:** `spec.syncedTeams[].adopt`\
  **Type:** `boolean`\
  **Required:** no\
  **Description:** Adopt opts in to claiming a pre-existing Quay team with the same name. It defaults to false; without this opt-in, an unmanaged existing team is reported as a conflict. An adopted team is managed the same way as a team this resource created: its membership syncs from OIDC, its role and default repository permission are reconciled, and it is removed when this resource deletes the Quay organization. If this resource releases an adopted organization without deleting it, managed teams in that organization are left in place.

- **Field:** `spec.syncedTeams[].name`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Name is the Quay team name to manage inside the organization. It is required, must be unique within syncedTeams, must be between 2 and 255 characters, and has no default.

- **Field:** `spec.syncedTeams[].oidcGroup`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** OIDCGroup is the groups-claim value whose members populate this Quay team. It is required, has no default, and is a plain string so the API can work with any OIDC provider Quay is configured to trust.

- **Field:** `spec.syncedTeams[].repositoryPermission`\
  **Type:** `string`\
  **Required:** no\
  **Description:** RepositoryPermission grants an organization default repository permission to this team. When omitted, the controller manages no default repository permission for the team. One of: `read`, `write`, `admin`.

- **Field:** `spec.syncedTeams[].role`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Role is the team's organization-level Quay role. It is required with no default so administrative intent is explicit. One of: `admin`, `creator`, `member`.

### status

OrganizationStatus reports what the controller most recently observed and
changed in Quay for an Organization.

- **Field:** `status.conditions`\
  **Type:** `[]object`\
  **Required:** no\
  **Description:** Conditions are the current Accepted, Programmed, and Ready observations for the organization, plus RobotReady while spec.robot is set and RobotsReady while spec.robots is set. They are omitted until the controller has reconciled the resource.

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
  **Description:** Created records whether this resource created the Quay organization. True means finalization may delete the organization. False means the resource adopted an existing organization and finalization only releases it. When omitted, the controller has not recorded ownership yet.

- **Field:** `status.lastDriftTime`\
  **Type:** `string (date-time)`\
  **Required:** no\
  **Description:** LastDriftTime is the last time the controller remediated out-of-band drift. It is omitted until drift remediation occurs and is preserved across later spec-driven mutations.

- **Field:** `status.lastMutatedTime`\
  **Type:** `string (date-time)`\
  **Required:** no\
  **Description:** LastMutatedTime is the last time the controller actually changed Quay for this organization, such as creating the org, updating its email, or reconciling synced teams. It is omitted until the first remote mutation.

- **Field:** `status.lastMutationReason`\
  **Type:** `string`\
  **Required:** no\
  **Description:** LastMutationReason classifies why the last remote mutation happened. It is written with lastMutatedTime and omitted when no mutation has been recorded. One of: `SpecChange`, `DriftRemediation`.

- **Field:** `status.lastValidatedTime`\
  **Type:** `string (date-time)`\
  **Required:** no\
  **Description:** LastValidatedTime is the last time the controller successfully read Quay and confirmed or restored the declared organization state. It is omitted until the first successful validation.

- **Field:** `status.managedTeams`\
  **Type:** `[]string`\
  **Required:** no\
  **Description:** ManagedTeams records the Quay team names this resource created or adopted and owns. The controller uses it to delete only teams it owns and to report a conflict when spec.syncedTeams names an existing foreign team. It is omitted when no managed teams have been recorded.

- **Field:** `status.observedGeneration`\
  **Type:** `integer (int64)`\
  **Required:** no\
  **Description:** ObservedGeneration is the latest metadata.generation the controller has reconciled. It is omitted until the first status write.

- **Field:** `status.robot`\
  **Type:** `object`\
  **Required:** no\
  **Description:** Robot records the robot and Secret the controller created for spec.robot. It is omitted when no robot has been delivered.

- **Field:** `status.robot.delivered`\
  **Type:** `boolean`\
  **Required:** no\
  **Description:** Delivered reports that the robot's current token was written to secretRef. It is omitted until the first delivery.

- **Field:** `status.robot.name`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Name is the robot's full username, "&lt;organization&gt;+&lt;name&gt;".

- **Field:** `status.robot.secretRef`\
  **Type:** `object`\
  **Required:** yes\
  **Description:** SecretRef is the Secret the robot's credential is, or is to be, delivered to. It is recorded before the robot is created or the Secret written, so a later change to spec.robot still finds what to clean up.

- **Field:** `status.robot.secretRef.name`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Name is the name of the Secret. It is required and has no default.

- **Field:** `status.robot.secretRef.namespace`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Namespace is the namespace of the Secret. It is required and has no default, even when it is the Organization's own namespace.

- **Field:** `status.robot.tokenRevocationPending`\
  **Type:** `boolean`\
  **Required:** no\
  **Description:** TokenRevocationPending reports that a delivered Secret was withdrawn, because the ReferenceGrant went away or secretRef changed, and the robot's token has not yet been regenerated in Quay. Deleting the Secret does not invalidate a copy of the token; regenerating it does. The controller deletes the Secret without calling Quay, so the Secret goes even while Quay is unreachable, and regenerates the token on its next reconcile that reaches Quay. It is omitted when nothing is pending.

- **Field:** `status.robots`\
  **Type:** `[]object`\
  **Required:** no\
  **Description:** Robots records the robots and Secrets the controller manages for spec.robots, keyed by the robot's full username. It is omitted when no such robot has been recorded.

- **Field:** `status.robots[].name`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Name is the robot's full username, "&lt;organization&gt;+&lt;name&gt;".

- **Field:** `status.robots[].secrets`\
  **Type:** `[]object`\
  **Required:** no\
  **Description:** Secrets are the Secrets the robot's credential is, or is to be, delivered to. They are recorded before the robot is created or a Secret written.

- **Field:** `status.robots[].secrets[].delivered`\
  **Type:** `boolean`\
  **Required:** no\
  **Description:** Delivered reports that the robot's current token was written to the Secret. It is omitted until the first delivery.

- **Field:** `status.robots[].secrets[].format`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Format is the form the Secret was written in. One of: `DockerConfigJSON`, `ArgoCD`, `Kargo`.

- **Field:** `status.robots[].secrets[].name`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Name is the name of the Secret.

- **Field:** `status.robots[].secrets[].namespace`\
  **Type:** `string`\
  **Required:** yes\
  **Description:** Namespace is the namespace of the Secret.

- **Field:** `status.robots[].tokenFingerprint`\
  **Type:** `string`\
  **Required:** no\
  **Description:** TokenFingerprint is "sha256:" and the hex SHA-256 of the robot's token as last delivered, the value of the quay.holos.run/token-fingerprint annotation on each Secret. It changes whenever the token is regenerated, so a copy of the credential elsewhere can be checked against it without reading the token. It is omitted until the first delivery.

- **Field:** `status.robots[].tokenRevocationPending`\
  **Type:** `boolean`\
  **Required:** no\
  **Description:** TokenRevocationPending reports that a delivered Secret was withdrawn and the robot's token has not yet been regenerated in Quay, as for status.robot.tokenRevocationPending. It is omitted when nothing is pending.
