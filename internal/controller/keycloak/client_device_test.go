package keycloak

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	keycloakv1alpha1 "go.holos.run/controller/api/keycloak/v1alpha1"
	"go.holos.run/controller/internal/keycloak"
)

// TestClientReconcileDeviceFlowClient provisions a public device-flow client:
// the device grant on, the standard flow and full scope off, a one-hour access
// token and the own-audience mapper. Then it edits the spec back to the
// defaults and checks every one of them is cleared again.
func TestClientReconcileDeviceFlowClient(t *testing.T) {
	if shared == nil {
		t.Skip("envtest not provisioned")
	}
	ctx := context.Background()
	const ns = "kc-client-device"
	makeNamespace(t, ctx, ns)
	createIgnoreExists(t, ctx, newCredentialSecret(ns, keycloakv1alpha1.DefaultCredentialsSecretName))
	readyInstance(t, ctx, ns, "kc")

	off := false
	kclient := &keycloakv1alpha1.Client{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "login"},
		Spec: keycloakv1alpha1.ClientSpec{
			ClientID:                 "login-example",
			Type:                     keycloakv1alpha1.ClientTypePublic,
			InstanceRef:              keycloakv1alpha1.InstanceReference{Name: "kc"},
			StandardFlow:             &off,
			DeviceAuthorizationGrant: true,
			AccessTokenLifespan:      &metav1.Duration{Duration: time.Hour},
			FullScopeAllowed:         &off,
			OwnAudience:              true,
		},
	}
	if err := shared.k8sClient.Create(ctx, kclient); err != nil {
		t.Fatalf("create client: %v", err)
	}

	fake := newFakeClient()
	r, _ := newClientReconciler(fake, ns)
	key := client.ObjectKeyFromObject(kclient)
	reconcileClientToSteady(t, ctx, r, key)

	got := getKClient(t, ctx, key)
	if status, reason, ok := conditionStatus(got.Status.Conditions, ConditionReady); !ok || status != metav1.ConditionTrue {
		t.Fatalf("Ready = (%v, %v, %v), want True", status, reason, ok)
	}
	uuid := fake.clients["login-example"]
	c := fake.clientObject("login-example")
	if c.StandardFlowEnabled == nil || *c.StandardFlowEnabled {
		t.Errorf("standardFlowEnabled = %v, want false", c.StandardFlowEnabled)
	}
	if c.FullScopeAllowed == nil || *c.FullScopeAllowed {
		t.Errorf("fullScopeAllowed = %v, want false", c.FullScopeAllowed)
	}
	want := map[string]string{
		keycloak.DeviceAuthorizationGrantAttr: "true",
		keycloak.AccessTokenLifespanAttr:      "3600",
		keycloak.PKCECodeChallengeMethodAttr:  keycloak.PKCEMethodS256,
	}
	for k, v := range want {
		if c.Attributes[k] != v {
			t.Errorf("attribute %s = %q, want %q", k, c.Attributes[k], v)
		}
	}
	m, ok := fake.protocolMapper(uuid, audienceMapperName)
	if !ok || m.ProtocolMapper != keycloak.ProtocolMapperAudience || m.Config["included.client.audience"] != "login-example" ||
		m.Config["access.token.claim"] != "true" || m.Config["id.token.claim"] != "false" {
		t.Errorf("audience mapper = %+v (present %v), want an oidc-audience-mapper for login-example in the access token only", m, ok)
	}

	// A steady pass changes nothing: the created client already matches.
	fake.resetCalls()
	if _, err := reconcileClient(ctx, r, key); err != nil {
		t.Fatalf("steady reconcile: %v", err)
	}
	if fake.callsContain("UpdateClient:" + uuid) {
		t.Errorf("steady reconcile updated the client; calls = %v", fake.calls)
	}

	// Back to the defaults: every managed setting converges back.
	got = getKClient(t, ctx, key)
	got.Spec.StandardFlow = nil
	got.Spec.DeviceAuthorizationGrant = false
	got.Spec.AccessTokenLifespan = nil
	got.Spec.FullScopeAllowed = nil
	got.Spec.OwnAudience = false
	if err := shared.k8sClient.Update(ctx, got); err != nil {
		t.Fatalf("update client: %v", err)
	}
	if _, err := reconcileClient(ctx, r, key); err != nil {
		t.Fatalf("reconcile after edit: %v", err)
	}
	c = fake.clientObject("login-example")
	if c.StandardFlowEnabled == nil || !*c.StandardFlowEnabled || c.FullScopeAllowed == nil || !*c.FullScopeAllowed {
		t.Errorf("standardFlowEnabled = %v, fullScopeAllowed = %v, want both true", c.StandardFlowEnabled, c.FullScopeAllowed)
	}
	for _, k := range []string{keycloak.DeviceAuthorizationGrantAttr, keycloak.AccessTokenLifespanAttr} {
		if _, ok := c.Attributes[k]; ok {
			t.Errorf("attribute %s still set", k)
		}
	}
	if _, ok := fake.protocolMapper(uuid, audienceMapperName); ok {
		t.Errorf("audience mapper still present after ownAudience was turned off")
	}
}

// TestClientAccessTokenLifespanBounds checks the CEL bound on
// accessTokenLifespan at admission.
func TestClientAccessTokenLifespanBounds(t *testing.T) {
	if shared == nil {
		t.Skip("envtest not provisioned")
	}
	ctx := context.Background()
	const ns = "kc-client-lifespan"
	makeNamespace(t, ctx, ns)
	for name, d := range map[string]time.Duration{"too-short": 30 * time.Second, "too-long": 25 * time.Hour} {
		c := &keycloakv1alpha1.Client{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
			Spec: keycloakv1alpha1.ClientSpec{
				ClientID:            name,
				Type:                keycloakv1alpha1.ClientTypePublic,
				InstanceRef:         keycloakv1alpha1.InstanceReference{Name: "kc"},
				AccessTokenLifespan: &metav1.Duration{Duration: d},
			},
		}
		if err := shared.k8sClient.Create(ctx, c); err == nil {
			t.Errorf("%s: accessTokenLifespan %v admitted, want refused", name, d)
		}
	}
}
