# API contracts

These rules apply to `holos.run` CRD types under `api/`.

## Cross-namespace references

- **Rule:** A cross-namespace reference between `holos.run` CRs needs a
  `security.holos.run` `ReferenceGrant` in the referent namespace. Its `from`
  authorizes the referrer group, kind, and namespace; its `to` authorizes the
  local group, kind, and optional name. A missing grant is rejected with
  `Ready=False`, never silently honored.
- **Check:** Exercise the matching and rejection paths in the referring
  reconciler's focused tests.

## Status and drift observability

- **Rule:** Every `holos.run` CR has
  `status.conditions` as a mergeable `metav1.Condition` map keyed by `type`,
  `status.observedGeneration`, and a `Ready` printer column. Use shared
  `Accepted`, `Programmed`, and `Ready` condition types and named reasons.
- **Check:** `go test ./api/...` includes the scheme and Gateway-API-status
  shape checks.

- **Rule:** A CR that fronts an external system reports `lastValidatedTime`.
  Mutating CRs also report `lastMutatedTime`, `lastMutationReason`
  (`SpecChange` or `DriftRemediation`), and `lastDriftTime`; read-only
  validators omit mutation fields.
- **Check:** Add API and controller tests for every status field introduced.

## External-resource lifecycle

- **Rule:** A mutating CR for a nameable external resource declares
  `spec.adopt` unless exempt, derives identity from immutable spec fields rather
  than `metadata.name`, and uses omitted/`Delete`/`Orphan` deletion-policy
  semantics. Read-only validators omit both fields; set-membership managers may
  omit `adopt` but retain deletion policy. Rename or transfer by orphaning the
  old CR, then adopting from the new one.
- **Check:** Cover created, adopted, deleted, and orphaned paths in reconciler
  tests.

## API shape and documentation

- **Rule:** API comments are the `kubectl explain` surface: write standalone,
  user-facing prose that says optionality and defaults. Regenerate the matching
  service CRD base after changing comments or markers.
- **Check:** Run `make generate manifests`, then review the CRD
  descriptions; CI fails while they are out of date.
- **Reference:** `api/quay/v1alpha1/organization_types.go` and `config/crd/holos-controller/bases/`.

- **Rule:** Preserve forward compatibility: use pointers only where omission
  differs from zero, centralize owning-type enums and condition constants, add
  validation bounds to tenant input, choose explicit list semantics, and never
  rename JSON fields emitted by CUE.
- **Check:** Run `go test ./api/...` and regenerate affected CRDs.
- **Reference:** `api/quay/v1alpha1/common_types.go`.

- **Rule:** A resource-owning `keycloak.holos.run` Kind maps CamelCase to its
  upstream Keycloak `ResourceType` in SCREAMING_SNAKE form. A non-resource Kind
  needs a justified exception in the scheme-driven mapping test.
- **Check:** `go test ./api/keycloak/v1alpha1 -run TestKind`.
- **Reference:** `api/keycloak/v1alpha1/kind_mapping_test.go`.
