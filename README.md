# holos-controller

A Kubernetes controller that manages Quay organizations and repositories and
Keycloak instances, groups, memberships, users and clients from custom
resources, with cross-namespace references authorized by ReferenceGrants.

| What | Name |
| --- | --- |
| Repository | [`holos-run/controller`](https://github.com/holos-run/controller) |
| Go module | `go.holos.run/controller` |
| Image | `ghcr.io/holos-run/holos-controller` |
| Binary | `holos-controller` (from `cmd/holos-controller`) |
| Releases | tags `vX.Y.Z`, images `ghcr.io/holos-run/holos-controller:vX.Y.Z` |

Releases up to v0.22.0 were tagged `holos-controller-vX.Y.Z`. From v0.23.0
the tag is plain `vX.Y.Z`; the image keeps its name. Every release image is
multi-arch (linux/amd64, linux/arm64) and carries a build-provenance
attestation, which you can check with:

```sh
gh attestation verify oci://ghcr.io/holos-run/holos-controller:vX.Y.Z --repo holos-run/controller
```

## API groups

| Group | Kinds |
| --- | --- |
| `quay.holos.run/v1alpha1` | `Organization`, `Repository` |
| `keycloak.holos.run/v1alpha1` | `Instance`, `Group`, `GroupMembership`, `User`, `Client` |
| `security.holos.run/v1alpha1` | `ReferenceGrant` |

`kubectl explain` describes every field; the API types are under `api/`. A
reference from a custom resource to one in another namespace is honored only
when a `ReferenceGrant` in the referent namespace allows it; without one the
referrer reports `Ready=False`.

The controller reads its Quay and Keycloak admin credentials from Secrets in
its own namespace, `holos-controller-quay-creds` and
`holos-controller-keycloak-creds` by default, which a resource may override with
`credentialsSecretRef`. It never creates them: whatever installs the controller
provides them.

## Install

The CRDs and the manager are kustomize bases:

- `config/crd` holds the CRDs, generated from the Go types.
- `config/deploy` holds the manager Deployment, its ServiceAccount and RBAC,
  and the metrics Service, in the `holos-controller` namespace, which must
  exist first.

Pin the image by digest. With a cluster in your current context:

```sh
make install
make deploy IMG=ghcr.io/holos-run/holos-controller:vX.Y.Z@sha256:<digest>
```

`make deploy-manifests IMG=...` prints what `make deploy` applies.

## Develop

Go, docker with buildx, and make. `make help` lists the targets.

```sh
make build            # bin/holos-controller
make test             # every test, with kube-apiserver and etcd from setup-envtest
make generate manifests   # after changing an API type, a doc comment or a marker
make docker-build     # the image for this machine's platform, loaded locally
```

`go test ./...` without `make` runs everything except the envtest reconciler
tests, which skip when `KUBEBUILDER_ASSETS` is unset. CI runs them, and fails
when the generated CRDs or RBAC are not current.

## Release

A release is the dispatch-only **Release** workflow, given a version
`vX.Y.Z`. Its logic is `cmd/release`: it refuses a version that is not
`vX.Y.Z` or whose tag exists, builds and pushes the multi-arch image, pushes
the tag on the dispatched commit, and the workflow then attests the image's
digest. See `.github/workflows/release.yaml`.

## Contributing

Pull requests are welcome. Every commit must carry a Developer Certificate of
Origin sign-off, which `git commit -s` adds:

```
Signed-off-by: Your Name <you@example.com>
```

By signing off you certify the [DCO](https://developercertificate.org/) for
that commit. Run `make test` and `make check-generated` before opening a pull
request.

## License

Apache License 2.0; see [LICENSE](LICENSE) and [NOTICE](NOTICE).
