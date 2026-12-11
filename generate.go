// Package controller holds the go generate directives of the repository. The
// manager is cmd/holos-controller.
package controller

// Write a reference page for each CRD into docs/api. Run it after make
// manifests, which writes the CRDs; make manifests runs it.
//go:generate go tool docsite crd -index -out docs/api config/crd/holos-controller/bases
