// Package v1alpha1 contains the API types for the substrate.holos.run API
// group, version v1alpha1.
//
// The group models objects of Agent Substrate's API that the platform declares
// in git, as Kubernetes custom resources the holos-controller reconciles
// against Substrate's gRPC Control service. Its one kind, Atespace, is an
// atespace and the access policy that says who owns and edits it.
//
// Substrate's API is reached at runtime by the reconciler, never through an
// API-type import: this package depends only on k8s.io/apimachinery and
// sigs.k8s.io/controller-runtime.
//
// +kubebuilder:object:generate=true
// +groupName=substrate.holos.run
package v1alpha1

import (
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/scheme"
)

var (
	// GroupVersion is group version used to register these objects.
	GroupVersion = schema.GroupVersion{Group: "substrate.holos.run", Version: "v1alpha1"}

	// SchemeBuilder is used to add go types to the GroupVersionKind scheme.
	SchemeBuilder = &scheme.Builder{GroupVersion: GroupVersion}

	// AddToScheme adds the types in this group-version to the given scheme.
	AddToScheme = SchemeBuilder.AddToScheme
)
