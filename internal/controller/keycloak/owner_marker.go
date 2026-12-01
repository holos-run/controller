package keycloak

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	keycloakv1alpha1 "go.holos.run/controller/api/keycloak/v1alpha1"
	"go.holos.run/controller/internal/keycloak"
	"go.holos.run/controller/internal/referencegrant"
)

// markerCleanup is what a finalizer needs to consult the OwnerUIDAttr marker of
// a resource whose status records neither a create nor an adoption: the
// referenced Instance and the resolved admin credential.
type markerCleanup struct {
	instance *keycloakv1alpha1.Instance
	cred     *keycloakCredential
}

// resolveMarkerCleanup resolves the Instance and credential for a finalizer
// that consults the owner marker. It returns nil, without an error and without
// touching the resource's status, when either does not resolve (a missing,
// unready or ungranted Instance, a missing credential, an invalid CA bundle):
// a resource with no record of a create is then released as before, because
// waiting on a dependency that may never resolve would leave it undeletable.
// Only an error reading the API server is returned.
func resolveMarkerCleanup(ctx context.Context, c client.Client, apiReader client.Reader, controllerNS, kind string, obj client.Object, ref keycloakv1alpha1.InstanceReference) (*markerCleanup, error) {
	namespace := ref.Namespace
	if namespace == "" {
		namespace = obj.GetNamespace()
	}
	if namespace != obj.GetNamespace() {
		allowed, err := referencegrant.Allowed(ctx, c,
			referencegrant.FromRef{Group: keycloakv1alpha1.GroupVersion.Group, Kind: kind, Namespace: obj.GetNamespace()},
			referencegrant.ToRef{Group: keycloakv1alpha1.GroupVersion.Group, Kind: "Instance", Namespace: namespace, Name: ref.Name},
		)
		if err != nil {
			return nil, fmt.Errorf("checking ReferenceGrant for Instance %s/%s: %w", namespace, ref.Name, err)
		}
		if !allowed {
			return nil, nil
		}
	}
	instance := &keycloakv1alpha1.Instance{}
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: ref.Name}, instance); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("resolving Instance %s/%s: %w", namespace, ref.Name, err)
	}
	if !instanceReady(instance) || keycloak.ValidateCABundle(instance.Spec.CABundle) != nil {
		return nil, nil
	}
	cred, err := resolveCredential(ctx, apiReader, controllerNS, instance.Spec.CredentialsSecretRef)
	if err != nil {
		if isMissingCredential(err) {
			return nil, nil
		}
		return nil, err
	}
	return &markerCleanup{instance: instance, cred: cred}, nil
}

// realmKey names the realm an Instance points at, for per-realm memory.
func realmKey(instance *keycloakv1alpha1.Instance) string {
	return instance.Spec.URL + "/realms/" + instance.Spec.Realm
}
