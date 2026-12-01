package keycloak

import (
	"context"
	"maps"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	keycloakv1alpha1 "go.holos.run/controller/api/keycloak/v1alpha1"
	"go.holos.run/controller/internal/keycloak"
)

// TestClientServiceAccounts sets serviceAccountsEnabled on a confidential
// client from spec.serviceAccounts, leaves a converged client alone, and
// clears the flag when the spec turns it off.
func TestClientServiceAccounts(t *testing.T) {
	if shared == nil {
		t.Skip("envtest not provisioned")
	}
	ctx := context.Background()
	const ns = "kc-client-sa"
	makeNamespace(t, ctx, ns)
	createIgnoreExists(t, ctx, newCredentialSecret(ns, keycloakv1alpha1.DefaultCredentialsSecretName))
	readyInstance(t, ctx, ns, "kc")

	kclient := &keycloakv1alpha1.Client{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "worker"},
		Spec: keycloakv1alpha1.ClientSpec{
			ClientID:        "worker-example",
			Type:            keycloakv1alpha1.ClientTypeConfidential,
			InstanceRef:     keycloakv1alpha1.InstanceReference{Name: "kc"},
			SecretRef:       &keycloakv1alpha1.ClientSecretReference{Name: "worker-secret", Key: "secret"},
			ServiceAccounts: ptrTo(true),
		},
	}
	if err := shared.k8sClient.Create(ctx, kclient); err != nil {
		t.Fatalf("create client: %v", err)
	}
	fake := newFakeClient()
	r, _ := newClientReconciler(fake, ns)
	key := client.ObjectKeyFromObject(kclient)
	reconcileClientToSteady(t, ctx, r, key)

	c := fake.clientObject("worker-example")
	if c.ServiceAccountsEnabled == nil || !*c.ServiceAccountsEnabled {
		t.Fatalf("serviceAccountsEnabled = %v, want true", c.ServiceAccountsEnabled)
	}
	uuid := fake.clients["worker-example"]
	fake.resetCalls()
	if _, err := reconcileClient(ctx, r, key); err != nil {
		t.Fatalf("steady reconcile: %v", err)
	}
	if fake.callsContain("UpdateClient:" + uuid) {
		t.Errorf("steady reconcile updated the client; calls = %v", fake.calls)
	}

	// Omitted: the flag Keycloak holds is left alone, so a service account
	// user and its grants are never deleted by an omission.
	got := getKClient(t, ctx, key)
	got.Spec.ServiceAccounts = nil
	if err := shared.k8sClient.Update(ctx, got); err != nil {
		t.Fatalf("update client: %v", err)
	}
	fake.resetCalls()
	if _, err := reconcileClient(ctx, r, key); err != nil {
		t.Fatalf("reconcile after omitting: %v", err)
	}
	c = fake.clientObject("worker-example")
	if c.ServiceAccountsEnabled == nil || !*c.ServiceAccountsEnabled {
		t.Errorf("serviceAccountsEnabled = %v after omitting, want left true", c.ServiceAccountsEnabled)
	}
	if fake.callsContain("UpdateClient:" + uuid) {
		t.Errorf("omitting serviceAccounts updated the client")
	}

	// Explicit false clears it.
	got = getKClient(t, ctx, key)
	got.Spec.ServiceAccounts = ptrTo(false)
	if err := shared.k8sClient.Update(ctx, got); err != nil {
		t.Fatalf("update client: %v", err)
	}
	if _, err := reconcileClient(ctx, r, key); err != nil {
		t.Fatalf("reconcile after edit: %v", err)
	}
	c = fake.clientObject("worker-example")
	if c.ServiceAccountsEnabled == nil || *c.ServiceAccountsEnabled {
		t.Errorf("serviceAccountsEnabled = %v, want false", c.ServiceAccountsEnabled)
	}
	fake.resetCalls()
	if _, err := reconcileClient(ctx, r, key); err != nil {
		t.Fatalf("steady reconcile after edit: %v", err)
	}
	if fake.callsContain("UpdateClient:" + uuid) {
		t.Errorf("reconcile after the flag was cleared updated the client again")
	}
}

// TestClientServiceAccountsRefusedOnPublic checks the CEL rule that keeps
// serviceAccounts off a public client.
func TestClientServiceAccountsRefusedOnPublic(t *testing.T) {
	if shared == nil {
		t.Skip("envtest not provisioned")
	}
	ctx := context.Background()
	const ns = "kc-client-sa-public"
	makeNamespace(t, ctx, ns)
	c := &keycloakv1alpha1.Client{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "cli"},
		Spec: keycloakv1alpha1.ClientSpec{
			ClientID:        "cli-example",
			Type:            keycloakv1alpha1.ClientTypePublic,
			InstanceRef:     keycloakv1alpha1.InstanceReference{Name: "kc"},
			ServiceAccounts: ptrTo(true),
		},
	}
	if err := shared.k8sClient.Create(ctx, c); err == nil {
		t.Errorf("public client with serviceAccounts admitted, want refused")
	}
}

// TestClientOwnedMappers covers spec.audiences and spec.userAttributeClaims:
// the mappers are created, a drifted one is corrected, one the spec drops is
// deleted, and a mapper the reconciler does not own is never touched.
func TestClientOwnedMappers(t *testing.T) {
	if shared == nil {
		t.Skip("envtest not provisioned")
	}
	ctx := context.Background()
	const ns = "kc-client-mappers"
	makeNamespace(t, ctx, ns)
	createIgnoreExists(t, ctx, newCredentialSecret(ns, keycloakv1alpha1.DefaultCredentialsSecretName))
	readyInstance(t, ctx, ns, "kc")

	kclient := &keycloakv1alpha1.Client{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "worker"},
		Spec: keycloakv1alpha1.ClientSpec{
			ClientID:        "worker-example",
			Type:            keycloakv1alpha1.ClientTypeConfidential,
			InstanceRef:     keycloakv1alpha1.InstanceReference{Name: "kc"},
			SecretRef:       &keycloakv1alpha1.ClientSecretReference{Name: "worker-secret", Key: "secret"},
			ServiceAccounts: ptrTo(true),
			Audiences:       []string{"temporal"},
			UserAttributeClaims: []keycloakv1alpha1.UserAttributeClaim{
				{Attribute: "temporal-permissions", Claim: "permissions", Aggregate: true, Multivalued: true},
			},
		},
	}
	if err := shared.k8sClient.Create(ctx, kclient); err != nil {
		t.Fatalf("create client: %v", err)
	}
	fake := newFakeClient()
	r, _ := newClientReconciler(fake, ns)
	key := client.ObjectKeyFromObject(kclient)
	reconcileClientToSteady(t, ctx, r, key)

	// A mapper someone else put on the client, of a name the reconciler does
	// not own.
	uuid := fake.clients["worker-example"]
	foreign := keycloak.ProtocolMapper{
		Name: "temporal-extra", Protocol: "openid-connect", ProtocolMapper: keycloak.ProtocolMapperAudience,
		Config: map[string]string{"included.custom.audience": "other", "access.token.claim": "true"},
	}
	fake.setProtocolMapperDirect(uuid, foreign)
	assertForeign := func(step string) {
		t.Helper()
		m, ok := fake.protocolMapper(uuid, "temporal-extra")
		if !ok || !maps.Equal(m.Config, foreign.Config) || m.ProtocolMapper != foreign.ProtocolMapper {
			t.Errorf("%s: foreign mapper = %+v (present %v), want untouched", step, m, ok)
		}
	}

	const audName = ownedAudienceMapperPrefix + "temporal"
	const claimName = ownedClaimMapperPrefix + "permissions"
	aud, ok := fake.protocolMapper(uuid, audName)
	if !ok || aud.ProtocolMapper != keycloak.ProtocolMapperAudience || aud.Config["included.custom.audience"] != "temporal" ||
		aud.Config["included.client.audience"] != "" || aud.Config["access.token.claim"] != "true" || aud.Config["id.token.claim"] != "false" {
		t.Errorf("audience mapper = %+v (present %v), want a custom audience temporal in the access token only", aud, ok)
	}
	claim, ok := fake.protocolMapper(uuid, claimName)
	wantClaim := map[string]string{
		"user.attribute":     "temporal-permissions",
		"claim.name":         "permissions",
		"aggregate.attrs":    "true",
		"multivalued":        "true",
		"jsonType.label":     "String",
		"access.token.claim": "true",
		"id.token.claim":     "false",
	}
	if !ok || claim.ProtocolMapper != keycloak.ProtocolMapperUserAttribute {
		t.Fatalf("claim mapper = %+v (present %v), want an %s", claim, ok, keycloak.ProtocolMapperUserAttribute)
	}
	for k, v := range wantClaim {
		if claim.Config[k] != v {
			t.Errorf("claim mapper config %s = %q, want %q", k, claim.Config[k], v)
		}
	}
	assertForeign("create")

	// Steady: nothing changes.
	fake.resetCalls()
	if _, err := reconcileClient(ctx, r, key); err != nil {
		t.Fatalf("steady reconcile: %v", err)
	}
	for _, call := range fake.calls {
		if strings.HasPrefix(call, "DeleteProtocolMapper:") {
			t.Errorf("steady reconcile deleted a mapper: %s", call)
		}
	}

	// Drift: both owned mappers edited out of band are corrected.
	drifted := aud
	drifted.Config = maps.Clone(aud.Config)
	drifted.Config["id.token.claim"] = "true"
	fake.setProtocolMapperDirect(uuid, drifted)
	driftedClaim := claim
	driftedClaim.Config = maps.Clone(claim.Config)
	driftedClaim.Config["aggregate.attrs"] = "false"
	driftedClaim.Config["userinfo.token.claim"] = ""
	driftedClaim.Config["added.by.hand"] = "true"
	fake.setProtocolMapperDirect(uuid, driftedClaim)
	if _, err := reconcileClient(ctx, r, key); err != nil {
		t.Fatalf("drift reconcile: %v", err)
	}
	if m, _ := fake.protocolMapper(uuid, audName); m.Config["id.token.claim"] != "false" {
		t.Errorf("audience mapper drift not corrected: %+v", m)
	}
	if m, _ := fake.protocolMapper(uuid, claimName); m.Config["aggregate.attrs"] != "true" || m.Config["added.by.hand"] != "" {
		t.Errorf("claim mapper drift not corrected: %+v", m)
	}
	got := getKClient(t, ctx, key)
	if got.Status.LastMutationReason != keycloakv1alpha1.MutationReasonDriftRemediation || got.Status.LastDriftTime == nil {
		t.Errorf("mutation status = (%q, %v), want DriftRemediation with a drift time", got.Status.LastMutationReason, got.Status.LastDriftTime)
	}
	assertForeign("drift")

	// Removal: dropping both lists deletes the owned mappers only.
	got.Spec.Audiences = nil
	got.Spec.UserAttributeClaims = nil
	if err := shared.k8sClient.Update(ctx, got); err != nil {
		t.Fatalf("update client: %v", err)
	}
	if _, err := reconcileClient(ctx, r, key); err != nil {
		t.Fatalf("reconcile after removal: %v", err)
	}
	if _, ok := fake.protocolMapper(uuid, audName); ok {
		t.Errorf("audience mapper still present after audiences was emptied")
	}
	if _, ok := fake.protocolMapper(uuid, claimName); ok {
		t.Errorf("claim mapper still present after userAttributeClaims was emptied")
	}
	assertForeign("removal")
	if got := getKClient(t, ctx, key); got.Status.LastMutationReason != keycloakv1alpha1.MutationReasonSpecChange {
		t.Errorf("LastMutationReason = %q, want SpecChange after removal", got.Status.LastMutationReason)
	}
}

// TestClientServiceAccountsOmittedLeavesHandEnabled checks a client whose
// service account was turned on by hand keeps it when the spec omits
// serviceAccounts.
func TestClientServiceAccountsOmittedLeavesHandEnabled(t *testing.T) {
	if shared == nil {
		t.Skip("envtest not provisioned")
	}
	ctx := context.Background()
	const ns = "kc-client-sa-hand"
	makeNamespace(t, ctx, ns)
	createIgnoreExists(t, ctx, newCredentialSecret(ns, keycloakv1alpha1.DefaultCredentialsSecretName))
	readyInstance(t, ctx, ns, "kc")

	fake := newFakeClient()
	fake.seedClient("hand-example", "uuid-hand")
	fake.mu.Lock()
	c := fake.clientObjects["hand-example"]
	on := true
	c.ServiceAccountsEnabled = &on
	fake.clientObjects["hand-example"] = c
	fake.mu.Unlock()

	kclient := &keycloakv1alpha1.Client{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "hand"},
		Spec: keycloakv1alpha1.ClientSpec{
			ClientID:    "hand-example",
			Type:        keycloakv1alpha1.ClientTypeConfidential,
			InstanceRef: keycloakv1alpha1.InstanceReference{Name: "kc"},
			SecretRef:   &keycloakv1alpha1.ClientSecretReference{Name: "hand-secret", Key: "secret"},
			Adopt:       true,
		},
	}
	if err := shared.k8sClient.Create(ctx, kclient); err != nil {
		t.Fatalf("create client: %v", err)
	}
	r, _ := newClientReconciler(fake, ns)
	reconcileClientToSteady(t, ctx, r, client.ObjectKeyFromObject(kclient))
	if got := fake.clientObject("hand-example").ServiceAccountsEnabled; got == nil || !*got {
		t.Errorf("serviceAccountsEnabled = %v, want the hand-enabled true left alone", got)
	}
	if f := fake.lastUpdateFields["uuid-hand"]; f.ServiceAccountsEnabled != nil {
		t.Errorf("update sent serviceAccountsEnabled = %v, want it left out", *f.ServiceAccountsEnabled)
	}
}

func ptrTo[T any](v T) *T { return &v }
