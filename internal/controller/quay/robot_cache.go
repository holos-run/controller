package quay

import (
	"sigs.k8s.io/controller-runtime/pkg/cache"

	ctrlshared "go.holos.run/controller/internal/controller/shared"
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
	return ctrlshared.SecretByObject(robotSecretLabel, robotOwnerAnnotation)
}

// stripRobotSecretMetadata trims a cached Secret, or its metadata, to what the
// watch's map function reads, keeping the ownership annotation.
var stripRobotSecretMetadata = ctrlshared.StripSecretMetadata(robotOwnerAnnotation)
