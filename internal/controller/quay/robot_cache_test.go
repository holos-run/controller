package quay

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

func TestRobotSecretCacheSelectsOnlyRobotSecrets(t *testing.T) {
	sel := RobotSecretCacheByObject().Label
	if !sel.Matches(labels.Set{robotSecretLabel: "true"}) {
		t.Error("selector does not match a robot Secret")
	}
	if sel.Matches(labels.Set{}) || sel.Matches(labels.Set{robotSecretLabel: "false"}) {
		t.Error("selector matches a Secret that is not a robot Secret")
	}
}

func TestStripRobotSecretMetadata(t *testing.T) {
	meta := metav1.ObjectMeta{
		Namespace: "ns", Name: "s", UID: "u", ResourceVersion: "7",
		Labels: map[string]string{robotSecretLabel: "true"},
		Annotations: map[string]string{
			robotOwnerAnnotation: "a/b/c",
			"kubectl.kubernetes.io/last-applied-configuration": `{"data":{"token":"placeholder"}}`,
		},
		ManagedFields:   []metav1.ManagedFieldsEntry{{Manager: "kubectl"}},
		OwnerReferences: []metav1.OwnerReference{{Name: "x"}},
		Finalizers:      []string{"f"},
	}
	check := func(t *testing.T, m metav1.Object) {
		t.Helper()
		if a := m.GetAnnotations(); len(a) != 1 || a[robotOwnerAnnotation] != "a/b/c" {
			t.Errorf("annotations = %v, want only the owner annotation", a)
		}
		if len(m.GetManagedFields()) != 0 || len(m.GetOwnerReferences()) != 0 || len(m.GetFinalizers()) != 0 {
			t.Error("managed fields, owner references or finalizers kept")
		}
		if m.GetName() != "s" || m.GetNamespace() != "ns" || m.GetUID() != "u" || m.GetResourceVersion() != "7" || m.GetLabels()[robotSecretLabel] != "true" {
			t.Errorf("identity not kept: %+v", m)
		}
	}

	t.Run("metadata", func(t *testing.T) {
		in := &metav1.PartialObjectMetadata{ObjectMeta: *meta.DeepCopy()}
		out, err := stripRobotSecretMetadata(in)
		if err != nil {
			t.Fatal(err)
		}
		check(t, out.(*metav1.PartialObjectMetadata))
	})
	t.Run("secret", func(t *testing.T) {
		in := &corev1.Secret{ObjectMeta: *meta.DeepCopy(), Data: map[string][]byte{"token": []byte("placeholder")}, StringData: map[string]string{"k": "v"}}
		out, err := stripRobotSecretMetadata(in)
		if err != nil {
			t.Fatal(err)
		}
		s := out.(*corev1.Secret)
		check(t, s)
		if s.Data != nil || s.StringData != nil {
			t.Error("Secret data kept in the cache")
		}
	})
	t.Run("tombstone", func(t *testing.T) {
		if out, err := stripRobotSecretMetadata("not an object"); err != nil || out != "not an object" {
			t.Errorf("non-object = %v, %v", out, err)
		}
	})
}
