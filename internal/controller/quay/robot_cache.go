package quay

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/controller-runtime/pkg/cache"
)

// RobotSecretCacheByObject is the manager cache configuration for Secrets.
// The Organization controller's metadata-only Secret watch would otherwise
// list and watch every Secret in the cluster and keep each one's metadata,
// whose kubectl.kubernetes.io/last-applied-configuration annotation can hold
// the Secret's data. This restricts the informer to Secrets labeled
// quay.holos.run/robot-secret=true, which the controller puts on every robot
// Secret it writes, and strips what it keeps of each to the name, namespace,
// UID, resourceVersion, labels and the quay.holos.run/robot-owner annotation.
//
// No reconciler reads Secrets from the cache: they read the Secrets they need
// through the manager's non-caching APIReader, so this selector restricts
// only the watch. A robot Secret whose label was removed, or a foreign Secret
// at a robot's secretRef, is still re-checked on the Organization's own
// events, the ReferenceGrant watch and the hourly resync.
func RobotSecretCacheByObject() cache.ByObject {
	return cache.ByObject{
		Label:     labels.SelectorFromSet(labels.Set{robotSecretLabel: "true"}),
		Transform: stripRobotSecretMetadata,
	}
}

// stripRobotSecretMetadata trims a cached Secret, or its metadata, to what the
// watch's map function reads. It drops managed fields, every annotation but
// the ownership one, owner references, finalizers and, on a full Secret, the
// data.
func stripRobotSecretMetadata(in any) (any, error) {
	if s, ok := in.(*corev1.Secret); ok {
		s.Data = nil
		s.StringData = nil
	}
	obj, err := meta.Accessor(in)
	if err != nil {
		// A tombstone or another non-object passes through unchanged.
		return in, nil
	}
	obj.SetManagedFields(nil)
	obj.SetOwnerReferences(nil)
	obj.SetFinalizers(nil)
	var kept map[string]string
	if v, ok := obj.GetAnnotations()[robotOwnerAnnotation]; ok {
		kept = map[string]string{robotOwnerAnnotation: v}
	}
	obj.SetAnnotations(kept)
	return in, nil
}
