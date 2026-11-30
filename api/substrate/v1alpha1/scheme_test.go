package v1alpha1

import (
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// TestAddToSchemeRegistersKinds verifies that AddToScheme registers Atespace
// and AtespaceList under substrate.holos.run/v1alpha1.
func TestAddToSchemeRegistersKinds(t *testing.T) {
	s := runtime.NewScheme()
	if err := AddToScheme(s); err != nil {
		t.Fatalf("AddToScheme: %v", err)
	}
	for _, kind := range []string{"Atespace", "AtespaceList"} {
		gvk := schema.GroupVersionKind{Group: "substrate.holos.run", Version: "v1alpha1", Kind: kind}
		if !s.Recognizes(gvk) {
			t.Errorf("scheme does not recognize %s", gvk)
		}
	}
}

// TestGroupVersion pins the group and version so an accidental rename is caught.
func TestGroupVersion(t *testing.T) {
	if GroupVersion.Group != "substrate.holos.run" {
		t.Errorf("group = %q, want substrate.holos.run", GroupVersion.Group)
	}
	if GroupVersion.Version != "v1alpha1" {
		t.Errorf("version = %q, want v1alpha1", GroupVersion.Version)
	}
}

// TestDeepCopyRoundTrip checks the generated DeepCopy clones the spec's lists
// and the status's pointers and bindings.
func TestDeepCopyRoundTrip(t *testing.T) {
	created := true
	a := &Atespace{
		Spec: AtespaceSpec{
			Owners:  []Principal{"user:system:serviceaccount:example:ate-client"},
			Editors: []Principal{"user:system:serviceaccount:machines:app"},
		},
		Status: AtespaceStatus{
			Created:         &created,
			ManagedBindings: []AtespaceBinding{{Role: "owner", Members: []Principal{"user:a"}}},
		},
	}
	clone := a.DeepCopy()
	if &clone.Spec.Owners[0] == &a.Spec.Owners[0] {
		t.Error("DeepCopy did not clone spec.owners")
	}
	if clone.Status.Created == a.Status.Created {
		t.Error("DeepCopy did not clone status.created")
	}
	if &clone.Status.ManagedBindings[0].Members[0] == &a.Status.ManagedBindings[0].Members[0] {
		t.Error("DeepCopy did not clone status.managedBindings members")
	}
}
