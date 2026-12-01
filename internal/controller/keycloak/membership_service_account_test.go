package keycloak

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	keycloakv1alpha1 "go.holos.run/controller/api/keycloak/v1alpha1"
	securityv1alpha1 "go.holos.run/controller/api/security/v1alpha1"
)

// serviceAccountClient creates a confidential Client in ns and, when ready,
// marks it Ready for its generation with clientUUID recorded, as the Client
// reconciler would.
func serviceAccountClient(t *testing.T, ctx context.Context, ns, name, clientUUID string, serviceAccounts, ready bool) *keycloakv1alpha1.Client {
	t.Helper()
	kclient := &keycloakv1alpha1.Client{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: keycloakv1alpha1.ClientSpec{
			ClientID:        name + "-example",
			Type:            keycloakv1alpha1.ClientTypeConfidential,
			InstanceRef:     keycloakv1alpha1.InstanceReference{Name: "kc"},
			SecretRef:       &keycloakv1alpha1.ClientSecretReference{Name: name + "-secret", Key: "secret"},
			ServiceAccounts: ptrTo(serviceAccounts),
		},
	}
	if err := shared.k8sClient.Create(ctx, kclient); err != nil {
		t.Fatalf("create client: %v", err)
	}
	if ready {
		markClientReady(t, ctx, client.ObjectKeyFromObject(kclient), clientUUID)
	}
	return getKClient(t, ctx, client.ObjectKeyFromObject(kclient))
}

func markClientReady(t *testing.T, ctx context.Context, key client.ObjectKey, clientUUID string) {
	t.Helper()
	got := getKClient(t, ctx, key)
	markReady(&got.Status.Conditions, ReasonCreated, "ready", got.Generation)
	got.Status.ObservedGeneration = got.Generation
	got.Status.ClientUUID = clientUUID
	got.Status.Created = true
	if err := shared.k8sClient.Status().Update(ctx, got); err != nil {
		t.Fatalf("setting client ready: %v", err)
	}
}

// TestMembershipServiceAccountMemberAddRemove adds a Client's service account
// user to the group next to an email member, prunes it when the spec drops it,
// and removes it again in the finalizer.
func TestMembershipServiceAccountMemberAddRemove(t *testing.T) {
	if shared == nil {
		t.Skip("envtest not provisioned")
	}
	ctx := context.Background()
	const ns = "kc-membership-sa"
	makeNamespace(t, ctx, ns)
	createIgnoreExists(t, ctx, newCredentialSecret(ns, keycloakv1alpha1.DefaultCredentialsSecretName))
	readyInstance(t, ctx, ns, "kc")
	readyGroup(t, ctx, ns, "workers", "temporal/workers", keycloakv1alpha1.InstanceReference{Name: "kc"})
	serviceAccountClient(t, ctx, ns, "worker", "cli-worker", true, true)

	fake := newFakeClient("temporal/workers")
	groupID := fake.groups[normPath("temporal/workers")]
	saID := fake.seedServiceAccountUser("cli-worker")
	bobID := fake.seedUser("bob@example.com")

	membership := &keycloakv1alpha1.GroupMembership{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "workers"},
		Spec: keycloakv1alpha1.GroupMembershipSpec{
			InstanceRef: keycloakv1alpha1.InstanceReference{Name: "kc"},
			GroupRef:    keycloakv1alpha1.GroupReference{Name: "workers"},
			Members:     []keycloakv1alpha1.GroupMembershipMember{{Email: "bob@example.com"}},
			ServiceAccountMembers: []keycloakv1alpha1.ServiceAccountMember{
				{ClientRef: keycloakv1alpha1.ClientReference{Name: "worker"}},
			},
		},
	}
	if err := shared.k8sClient.Create(ctx, membership); err != nil {
		t.Fatalf("create membership: %v", err)
	}
	r, _ := newMembershipReconciler(fake, ns)
	key := client.ObjectKeyFromObject(membership)
	reconcileMembershipToSteady(t, ctx, r, key)

	got := getMembership(t, ctx, key)
	if status, reason, ok := conditionStatus(got.Status.Conditions, ConditionReady); !ok || status != metav1.ConditionTrue {
		t.Fatalf("Ready = (%v, %v, %v), want True", status, reason, ok)
	}
	if !fake.memberOf(saID, groupID) || !fake.memberOf(bobID, groupID) {
		t.Fatalf("service account and email members not both added; calls = %v", fake.calls)
	}
	want := []keycloakv1alpha1.ManagedServiceAccountMember{{Client: ns + "/worker", UserID: saID}}
	if len(got.Status.ManagedServiceAccountMembers) != 1 || got.Status.ManagedServiceAccountMembers[0] != want[0] {
		t.Errorf("managedServiceAccountMembers = %+v, want %+v", got.Status.ManagedServiceAccountMembers, want)
	}

	// Dropping the service account member prunes it and keeps bob.
	got.Spec.ServiceAccountMembers = nil
	if err := shared.k8sClient.Update(ctx, got); err != nil {
		t.Fatalf("update membership: %v", err)
	}
	if _, err := reconcileMembership(ctx, r, key); err != nil {
		t.Fatalf("reconcile prune: %v", err)
	}
	if fake.memberOf(saID, groupID) {
		t.Errorf("service account member was not pruned")
	}
	if !fake.memberOf(bobID, groupID) {
		t.Errorf("email member was pruned with the service account member")
	}
	if managed := getMembership(t, ctx, key).Status.ManagedServiceAccountMembers; len(managed) != 0 {
		t.Errorf("managedServiceAccountMembers = %+v, want empty", managed)
	}

	// Add it back, then delete the membership: the finalizer removes it.
	got = getMembership(t, ctx, key)
	got.Spec.ServiceAccountMembers = []keycloakv1alpha1.ServiceAccountMember{
		{ClientRef: keycloakv1alpha1.ClientReference{Name: "worker", Namespace: ns}},
	}
	if err := shared.k8sClient.Update(ctx, got); err != nil {
		t.Fatalf("restore membership: %v", err)
	}
	if _, err := reconcileMembership(ctx, r, key); err != nil {
		t.Fatalf("reconcile restore: %v", err)
	}
	if !fake.memberOf(saID, groupID) {
		t.Fatalf("service account member not added back")
	}
	if err := shared.k8sClient.Delete(ctx, getMembership(t, ctx, key)); err != nil {
		t.Fatalf("delete membership: %v", err)
	}
	if _, err := reconcileMembership(ctx, r, key); err != nil {
		t.Fatalf("reconcile delete: %v", err)
	}
	if fake.memberOf(saID, groupID) || fake.memberOf(bobID, groupID) {
		t.Errorf("finalizer did not remove the managed members")
	}
}

// TestMembershipServiceAccountMemberWaitsForClient checks a service account
// member whose Client lacks serviceAccounts, or is not Ready, is waited for
// with a clear reason and a nil-error requeue, while the email members are
// still reconciled, and joins once the Client is ready.
func TestMembershipServiceAccountMemberWaitsForClient(t *testing.T) {
	if shared == nil {
		t.Skip("envtest not provisioned")
	}
	ctx := context.Background()
	const ns = "kc-membership-sa-wait"
	makeNamespace(t, ctx, ns)
	createIgnoreExists(t, ctx, newCredentialSecret(ns, keycloakv1alpha1.DefaultCredentialsSecretName))
	readyInstance(t, ctx, ns, "kc")
	readyGroup(t, ctx, ns, "workers", "temporal/workers", keycloakv1alpha1.InstanceReference{Name: "kc"})
	serviceAccountClient(t, ctx, ns, "worker", "cli-worker", false, true)

	fake := newFakeClient("temporal/workers")
	groupID := fake.groups[normPath("temporal/workers")]
	bobID := fake.seedUser("bob@example.com")
	membership := &keycloakv1alpha1.GroupMembership{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "workers"},
		Spec: keycloakv1alpha1.GroupMembershipSpec{
			InstanceRef: keycloakv1alpha1.InstanceReference{Name: "kc"},
			GroupRef:    keycloakv1alpha1.GroupReference{Name: "workers"},
			Members:     []keycloakv1alpha1.GroupMembershipMember{{Email: "bob@example.com"}},
			ServiceAccountMembers: []keycloakv1alpha1.ServiceAccountMember{
				{ClientRef: keycloakv1alpha1.ClientReference{Name: "worker"}},
			},
		},
	}
	if err := shared.k8sClient.Create(ctx, membership); err != nil {
		t.Fatalf("create membership: %v", err)
	}
	r, recorder := newMembershipReconciler(fake, ns)
	key := client.ObjectKeyFromObject(membership)
	result := reconcileMembershipToSteady(t, ctx, r, key)

	got := getMembership(t, ctx, key)
	status, reason, _ := conditionStatus(got.Status.Conditions, ConditionReady)
	if status != metav1.ConditionFalse || reason != ReasonServiceAccountsDisabled {
		t.Errorf("Ready = (%v, %v), want (False, %s)", status, reason, ReasonServiceAccountsDisabled)
	}
	if result.RequeueAfter != requeueDependency {
		t.Errorf("RequeueAfter = %v, want %v", result.RequeueAfter, requeueDependency)
	}
	if !fake.memberOf(bobID, groupID) {
		t.Errorf("email member not reconciled while the service account member waits")
	}
	if fake.callsContain("GetServiceAccountUser:cli-worker") {
		t.Errorf("service account user read for a Client without serviceAccounts")
	}
	assertEvent(t, recorder, ReasonServiceAccountsDisabled)

	// serviceAccounts set but the Client not yet Ready for its new generation.
	kclient := getKClient(t, ctx, client.ObjectKey{Namespace: ns, Name: "worker"})
	kclient.Spec.ServiceAccounts = ptrTo(true)
	if err := shared.k8sClient.Update(ctx, kclient); err != nil {
		t.Fatalf("update client: %v", err)
	}
	if _, err := reconcileMembership(ctx, r, key); err != nil {
		t.Fatalf("reconcile while client is stale: %v", err)
	}
	if _, reason, _ := conditionStatus(getMembership(t, ctx, key).Status.Conditions, ConditionReady); reason != ReasonClientNotReady {
		t.Errorf("Ready reason = %v, want %s", reason, ReasonClientNotReady)
	}

	// The Client is Ready with a service account: the member joins.
	markClientReady(t, ctx, client.ObjectKey{Namespace: ns, Name: "worker"}, "cli-worker")
	saID := fake.seedServiceAccountUser("cli-worker")
	if _, err := reconcileMembership(ctx, r, key); err != nil {
		t.Fatalf("reconcile after client ready: %v", err)
	}
	if status, reason, _ := conditionStatus(getMembership(t, ctx, key).Status.Conditions, ConditionReady); status != metav1.ConditionTrue {
		t.Errorf("Ready = (%v, %v), want True", status, reason)
	}
	if !fake.memberOf(saID, groupID) {
		t.Errorf("service account member not added once the Client was ready")
	}

	// The watch maps the Client to this membership.
	reqs := r.membershipsForClient(ctx, getKClient(t, ctx, client.ObjectKey{Namespace: ns, Name: "worker"}))
	if len(reqs) != 1 || reqs[0].NamespacedName != key {
		t.Errorf("membershipsForClient = %v, want [%v]", reqs, key)
	}
}

// TestMembershipServiceAccountMemberCrossNamespace checks a Client in another
// namespace is refused without a ReferenceGrant, and no service account user
// is read, and joins once a grant allows it.
func TestMembershipServiceAccountMemberCrossNamespace(t *testing.T) {
	if shared == nil {
		t.Skip("envtest not provisioned")
	}
	ctx := context.Background()
	const ns = "kc-membership-sa-xns"
	const clientNS = "kc-membership-sa-xns-client"
	makeNamespace(t, ctx, ns)
	makeNamespace(t, ctx, clientNS)
	createIgnoreExists(t, ctx, newCredentialSecret(ns, keycloakv1alpha1.DefaultCredentialsSecretName))
	readyInstance(t, ctx, ns, "kc")
	readyGroup(t, ctx, ns, "workers", "temporal/workers", keycloakv1alpha1.InstanceReference{Name: "kc"})
	kclient := &keycloakv1alpha1.Client{
		ObjectMeta: metav1.ObjectMeta{Namespace: clientNS, Name: "worker"},
		Spec: keycloakv1alpha1.ClientSpec{
			ClientID:        "worker-xns-example",
			Type:            keycloakv1alpha1.ClientTypeConfidential,
			InstanceRef:     keycloakv1alpha1.InstanceReference{Name: "kc", Namespace: ns},
			SecretRef:       &keycloakv1alpha1.ClientSecretReference{Name: "worker-secret", Key: "secret"},
			ServiceAccounts: ptrTo(true),
		},
	}
	if err := shared.k8sClient.Create(ctx, kclient); err != nil {
		t.Fatalf("create client: %v", err)
	}
	markClientReady(t, ctx, client.ObjectKeyFromObject(kclient), "cli-xns")

	fake := newFakeClient("temporal/workers")
	fake.seedServiceAccountUser("cli-xns")
	membership := &keycloakv1alpha1.GroupMembership{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "workers"},
		Spec: keycloakv1alpha1.GroupMembershipSpec{
			InstanceRef: keycloakv1alpha1.InstanceReference{Name: "kc"},
			GroupRef:    keycloakv1alpha1.GroupReference{Name: "workers"},
			ServiceAccountMembers: []keycloakv1alpha1.ServiceAccountMember{
				{ClientRef: keycloakv1alpha1.ClientReference{Name: "worker", Namespace: clientNS}},
			},
		},
	}
	if err := shared.k8sClient.Create(ctx, membership); err != nil {
		t.Fatalf("create membership: %v", err)
	}
	r, _ := newMembershipReconciler(fake, ns)
	key := client.ObjectKeyFromObject(membership)
	reconcileMembershipToSteady(t, ctx, r, key)
	if _, reason, _ := conditionStatus(getMembership(t, ctx, key).Status.Conditions, ConditionReady); reason != ReasonReferenceNotGranted {
		t.Errorf("Ready reason = %v, want %s", reason, ReasonReferenceNotGranted)
	}
	if fake.callsContain("GetServiceAccountUser:cli-xns") {
		t.Errorf("service account user read without a ReferenceGrant")
	}

	createIgnoreExists(t, ctx, &securityv1alpha1.ReferenceGrant{
		ObjectMeta: metav1.ObjectMeta{Namespace: clientNS, Name: "allow-membership"},
		Spec: securityv1alpha1.ReferenceGrantSpec{
			From: []securityv1alpha1.ReferenceGrantFrom{{
				Group:     keycloakv1alpha1.GroupVersion.Group,
				Kind:      "GroupMembership",
				Namespace: ns,
			}},
			To: []securityv1alpha1.ReferenceGrantTo{{
				Group: keycloakv1alpha1.GroupVersion.Group,
				Kind:  "Client",
			}},
		},
	})
	if _, err := reconcileMembership(ctx, r, key); err != nil {
		t.Fatalf("reconcile with grant: %v", err)
	}
	if !fake.memberOf("sa-cli-xns", fake.groups[normPath("temporal/workers")]) {
		t.Errorf("granted service account member was not added; calls = %v", fake.calls)
	}
}

// TestMembershipServiceAccountTurnedOffInKeycloak checks a service account
// turned off in Keycloak while its Client still reports Ready is waited on:
// the member is kept, not pruned, and the email members still converge.
func TestMembershipServiceAccountTurnedOffInKeycloak(t *testing.T) {
	if shared == nil {
		t.Skip("envtest not provisioned")
	}
	ctx := context.Background()
	const ns = "kc-membership-sa-off"
	makeNamespace(t, ctx, ns)
	createIgnoreExists(t, ctx, newCredentialSecret(ns, keycloakv1alpha1.DefaultCredentialsSecretName))
	readyInstance(t, ctx, ns, "kc")
	readyGroup(t, ctx, ns, "workers", "temporal/workers", keycloakv1alpha1.InstanceReference{Name: "kc"})
	serviceAccountClient(t, ctx, ns, "worker", "cli-off", true, true)

	fake := newFakeClient("temporal/workers")
	groupID := fake.groups[normPath("temporal/workers")]
	saID := fake.seedServiceAccountUser("cli-off")
	bobID := fake.seedUser("bob@example.com")
	membership := &keycloakv1alpha1.GroupMembership{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "workers"},
		Spec: keycloakv1alpha1.GroupMembershipSpec{
			InstanceRef: keycloakv1alpha1.InstanceReference{Name: "kc"},
			GroupRef:    keycloakv1alpha1.GroupReference{Name: "workers"},
			ServiceAccountMembers: []keycloakv1alpha1.ServiceAccountMember{
				{ClientRef: keycloakv1alpha1.ClientReference{Name: "worker"}},
			},
		},
	}
	if err := shared.k8sClient.Create(ctx, membership); err != nil {
		t.Fatalf("create membership: %v", err)
	}
	r, _ := newMembershipReconciler(fake, ns)
	key := client.ObjectKeyFromObject(membership)
	reconcileMembershipToSteady(t, ctx, r, key)
	if !fake.memberOf(saID, groupID) {
		t.Fatalf("service account member not added")
	}

	// Turned off out of band: Keycloak now refuses the read with 400.
	fake.mu.Lock()
	delete(fake.serviceAccountUsers, "cli-off")
	fake.mu.Unlock()
	got := getMembership(t, ctx, key)
	got.Spec.Members = []keycloakv1alpha1.GroupMembershipMember{{Email: "bob@example.com"}}
	if err := shared.k8sClient.Update(ctx, got); err != nil {
		t.Fatalf("update membership: %v", err)
	}
	result, err := reconcileMembership(ctx, r, key)
	if err != nil {
		t.Fatalf("reconcile: %v, want a nil-error wait", err)
	}
	if result.RequeueAfter != requeueDependency {
		t.Errorf("RequeueAfter = %v, want %v", result.RequeueAfter, requeueDependency)
	}
	got = getMembership(t, ctx, key)
	if status, reason, _ := conditionStatus(got.Status.Conditions, ConditionReady); status != metav1.ConditionFalse || reason != ReasonServiceAccountsDisabled {
		t.Errorf("Ready = (%v, %v), want (False, %s)", status, reason, ReasonServiceAccountsDisabled)
	}
	if !fake.memberOf(bobID, groupID) {
		t.Errorf("email member not converged while the service account member waits")
	}
	if len(got.Status.ManagedServiceAccountMembers) != 1 || got.Status.ManagedServiceAccountMembers[0].UserID != saID {
		t.Errorf("managedServiceAccountMembers = %+v, want the waiting member kept", got.Status.ManagedServiceAccountMembers)
	}
}

// TestMembershipClientWatchPredicate checks the Client watch passes only
// changes that matter to service account members.
func TestMembershipClientWatchPredicate(t *testing.T) {
	base := &keycloakv1alpha1.Client{ObjectMeta: metav1.ObjectMeta{Generation: 1}}
	markReady(&base.Status.Conditions, ReasonCreated, "ready", 1)
	base.Status.ClientUUID = "u1"

	validated := base.DeepCopy()
	now := metav1.Now()
	validated.Status.LastValidatedTime = &now
	if clientMembershipRelevant(base, validated) {
		t.Errorf("a lastValidatedTime write passed the predicate")
	}
	newGen := base.DeepCopy()
	newGen.Generation = 2
	if !clientMembershipRelevant(base, newGen) {
		t.Errorf("a new generation did not pass")
	}
	notReady := base.DeepCopy()
	markNotReady(&notReady.Status.Conditions, ReasonKeycloakError, "down", 1)
	if !clientMembershipRelevant(base, notReady) {
		t.Errorf("a Ready flip did not pass")
	}
	newUUID := base.DeepCopy()
	newUUID.Status.ClientUUID = "u2"
	if !clientMembershipRelevant(base, newUUID) {
		t.Errorf("a new clientUUID did not pass")
	}
}
