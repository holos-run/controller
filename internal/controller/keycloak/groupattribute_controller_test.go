package keycloak

import (
	"context"
	"errors"
	"slices"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	keycloakv1alpha1 "go.holos.run/controller/api/keycloak/v1alpha1"
	securityv1alpha1 "go.holos.run/controller/api/security/v1alpha1"
	"go.holos.run/controller/internal/keycloak"
)

const testAttrKey = "temporal.io/namespaces"

func getGroupAttribute(t *testing.T, ctx context.Context, key client.ObjectKey) *keycloakv1alpha1.GroupAttribute {
	t.Helper()
	got := &keycloakv1alpha1.GroupAttribute{}
	if err := shared.k8sClient.Get(ctx, key, got); err != nil {
		t.Fatalf("get GroupAttribute: %v", err)
	}
	return got
}

func newGroupAttribute(t *testing.T, ctx context.Context, ns, name, groupRef, value string) client.ObjectKey {
	t.Helper()
	a := &keycloakv1alpha1.GroupAttribute{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: keycloakv1alpha1.GroupAttributeSpec{
			InstanceRef: keycloakv1alpha1.InstanceReference{Name: "kc"},
			GroupRef:    keycloakv1alpha1.GroupReference{Name: groupRef},
			Key:         testAttrKey,
			Value:       value,
		},
	}
	if err := shared.k8sClient.Create(ctx, a); err != nil {
		t.Fatalf("create GroupAttribute: %v", err)
	}
	return client.ObjectKeyFromObject(a)
}

func reconcileGroupAttributeToSteady(t *testing.T, ctx context.Context, r *GroupAttributeReconciler, key client.ObjectKey) {
	t.Helper()
	for _, pass := range []string{"finalizer", "attribute"} {
		if _, err := r.Reconcile(ctx, reconcileRequest(key)); err != nil {
			t.Fatalf("reconcile (%s): %v", pass, err)
		}
	}
}

func deleteGroupAttribute(t *testing.T, ctx context.Context, r *GroupAttributeReconciler, key client.ObjectKey) {
	t.Helper()
	if err := shared.k8sClient.Delete(ctx, getGroupAttribute(t, ctx, key)); err != nil {
		t.Fatalf("delete GroupAttribute: %v", err)
	}
	if _, err := r.Reconcile(ctx, reconcileRequest(key)); err != nil {
		t.Fatalf("reconcile delete: %v", err)
	}
	err := shared.k8sClient.Get(ctx, key, &keycloakv1alpha1.GroupAttribute{})
	if !apierrors.IsNotFound(err) {
		t.Fatalf("GroupAttribute %s still exists after its finalizer ran (err %v)", key, err)
	}
}

func assertAttrValues(t *testing.T, fake *fakeClient, groupID string, want ...string) {
	t.Helper()
	got, ok := fake.groupAttributeValues(groupID, testAttrKey)
	if len(want) == 0 {
		if ok {
			t.Errorf("%s = %v, want the key removed", testAttrKey, got)
		}
		return
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("%s = %v, want %v", testAttrKey, got, want)
	}
}

// provisionGroup creates a Group and reconciles it with the Group reconciler,
// so the fake group carries the owner marker as it would in Keycloak.
func provisionGroup(t *testing.T, ctx context.Context, fake *fakeClient, ns, name, path string) (*GroupReconciler, client.ObjectKey, string) {
	t.Helper()
	group := &keycloakv1alpha1.Group{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: keycloakv1alpha1.GroupSpec{
			Path:        path,
			InstanceRef: keycloakv1alpha1.InstanceReference{Name: "kc"},
		},
	}
	if err := shared.k8sClient.Create(ctx, group); err != nil {
		t.Fatalf("create group: %v", err)
	}
	gr, _ := newGroupReconciler(fake, ns)
	key := client.ObjectKeyFromObject(group)
	reconcileGroupToSteady(t, ctx, gr, key)
	got := getGroup(t, ctx, key)
	if !groupReady(got) {
		t.Fatalf("group not Ready: %+v", got.Status.Conditions)
	}
	groupID := fake.groups[normPath(path)]
	if fake.groupAttribute(groupID, keycloak.OwnerUIDAttr) != string(got.UID) {
		t.Fatalf("group has no owner marker")
	}
	return gr, key, groupID
}

// TestGroupAttributeSharedKeyLifecycle covers two GroupAttributes with one key
// on one group, a value dropped by another writer, the deletion of one, and the
// deletion of the Group before the other.
func TestGroupAttributeSharedKeyLifecycle(t *testing.T) {
	if shared == nil {
		t.Skip("envtest not provisioned")
	}
	ctx := context.Background()
	const ns = "kc-groupattr-shared"
	makeNamespace(t, ctx, ns)
	createIgnoreExists(t, ctx, newCredentialSecret(ns, keycloakv1alpha1.DefaultCredentialsSecretName))
	readyInstance(t, ctx, ns, "kc")

	fake := newFakeClient()
	gr, groupKey, groupID := provisionGroup(t, ctx, fake, ns, "owner", "projects/ga/roles/owner")
	ownerUID := fake.groupAttribute(groupID, keycloak.OwnerUIDAttr)

	r, recorder := newGroupAttributeReconciler(fake, ns)
	aKey := newGroupAttribute(t, ctx, ns, "temporal-a", "owner", "ns-a")
	bKey := newGroupAttribute(t, ctx, ns, "temporal-b", "owner", "ns-b")
	reconcileGroupAttributeToSteady(t, ctx, r, aKey)
	reconcileGroupAttributeToSteady(t, ctx, r, bKey)

	// Both values are on the key, and the owner marker is kept.
	assertAttrValues(t, fake, groupID, "ns-a", "ns-b")
	if fake.groupAttribute(groupID, keycloak.OwnerUIDAttr) != ownerUID {
		t.Errorf("owner marker lost")
	}
	a := getGroupAttribute(t, ctx, aKey)
	status, reason, ok := conditionStatus(a.Status.Conditions, ConditionReady)
	if !ok || status != metav1.ConditionTrue || reason != ReasonReconciled {
		t.Errorf("Ready = (%v, %v, %v), want (True, %s)", status, reason, ok, ReasonReconciled)
	}
	if a.Status.GroupID != groupID || a.Status.ManagedKey != testAttrKey || a.Status.ManagedValue != "ns-a" {
		t.Errorf("status = %+v", a.Status)
	}
	if a.Status.LastValidatedTime == nil || a.Status.LastMutatedTime == nil || a.Status.LastMutationReason != keycloakv1alpha1.MutationReasonSpecChange || a.Status.LastDriftTime != nil {
		t.Errorf("timestamps = %+v", a.Status)
	}
	assertEvent(t, recorder, ReasonReconciled)

	// A steady reconcile writes nothing and requeues on the resync.
	fake.resetCalls()
	result, err := r.Reconcile(ctx, reconcileRequest(aKey))
	if err != nil {
		t.Fatalf("steady reconcile: %v", err)
	}
	if result.RequeueAfter != groupAttributeResync {
		t.Errorf("RequeueAfter = %v, want %v", result.RequeueAfter, groupAttributeResync)
	}
	if !fake.callsContain("AddGroupAttributeValue:" + groupID + "/" + testAttrKey + "=ns-a") {
		t.Errorf("steady reconcile did not check the value; calls = %v", fake.calls)
	}

	// The Group reconciler's writes keep the values.
	fake.setGroupAttributeDirect(groupID, keycloak.OwnerUIDAttr, "")
	reconcileGroupToSteady(t, ctx, gr, groupKey)
	if fake.groupAttribute(groupID, keycloak.OwnerUIDAttr) != ownerUID {
		t.Fatalf("group reconciler did not restore its marker")
	}
	assertAttrValues(t, fake, groupID, "ns-a", "ns-b")

	// A value another writer dropped comes back on the next reconcile, which
	// is stamped as drift remediation.
	fake.setGroupAttributeValuesDirect(groupID, testAttrKey, []string{"ns-b"})
	if _, err := r.Reconcile(ctx, reconcileRequest(aKey)); err != nil {
		t.Fatalf("resync reconcile: %v", err)
	}
	assertAttrValues(t, fake, groupID, "ns-a", "ns-b")
	a = getGroupAttribute(t, ctx, aKey)
	if a.Status.LastMutationReason != keycloakv1alpha1.MutationReasonDriftRemediation || a.Status.LastDriftTime == nil {
		t.Errorf("drift not stamped: %+v", a.Status)
	}

	// Deleting one removes only its value and keeps the owner marker.
	deleteGroupAttribute(t, ctx, r, aKey)
	assertAttrValues(t, fake, groupID, "ns-b")
	if fake.groupAttribute(groupID, keycloak.OwnerUIDAttr) != ownerUID {
		t.Errorf("owner marker lost on GroupAttribute deletion")
	}

	// Deleting the Group first, which deletes the Keycloak group, does not
	// block the deletion of the other GroupAttribute.
	if err := shared.k8sClient.Delete(ctx, getGroup(t, ctx, groupKey)); err != nil {
		t.Fatalf("delete group: %v", err)
	}
	if _, err := reconcileGroup(ctx, gr, groupKey); err != nil {
		t.Fatalf("reconcile group delete: %v", err)
	}
	if fake.groupIDExists(groupID) {
		t.Fatalf("group reconciler did not delete the Keycloak group")
	}
	deleteGroupAttribute(t, ctx, r, bKey)
}

// TestGroupAttributeLastValueRemovesKey: deleting the only GroupAttribute on a
// key removes the key, and a Group CR already gone does not block deletion
// while its Keycloak group remains.
func TestGroupAttributeLastValueRemovesKey(t *testing.T) {
	if shared == nil {
		t.Skip("envtest not provisioned")
	}
	ctx := context.Background()
	const ns = "kc-groupattr-last"
	makeNamespace(t, ctx, ns)
	createIgnoreExists(t, ctx, newCredentialSecret(ns, keycloakv1alpha1.DefaultCredentialsSecretName))
	readyInstance(t, ctx, ns, "kc")
	readyGroup(t, ctx, ns, "owner", "projects/last/roles/owner", keycloakv1alpha1.InstanceReference{Name: "kc"})

	fake := newFakeClient("projects/last/roles/owner")
	groupID := fake.groups[normPath("projects/last/roles/owner")]
	setGroupStatusID(t, ctx, ns, "owner", groupID)
	fake.setGroupAttributeDirect(groupID, keycloak.OwnerUIDAttr, "uid-1")
	r, _ := newGroupAttributeReconciler(fake, ns)
	key := newGroupAttribute(t, ctx, ns, "only", "owner", "ns-a")
	reconcileGroupAttributeToSteady(t, ctx, r, key)
	assertAttrValues(t, fake, groupID, "ns-a")

	// The Group CR goes away (its finalizer is not under test here), the
	// Keycloak group stays.
	if err := shared.k8sClient.Delete(ctx, getGroup(t, ctx, client.ObjectKey{Namespace: ns, Name: "owner"})); err != nil {
		t.Fatalf("delete group: %v", err)
	}
	deleteGroupAttribute(t, ctx, r, key)
	assertAttrValues(t, fake, groupID)
	if fake.groupAttribute(groupID, keycloak.OwnerUIDAttr) != "uid-1" {
		t.Errorf("owner marker lost")
	}
}

// TestGroupAttributeValueChangeAndPeers: changing spec.value moves the value,
// a value a peer also declares survives the other's deletion, and Orphan
// leaves the value.
func TestGroupAttributeValueChangeAndPeers(t *testing.T) {
	if shared == nil {
		t.Skip("envtest not provisioned")
	}
	ctx := context.Background()
	const ns = "kc-groupattr-peers"
	makeNamespace(t, ctx, ns)
	createIgnoreExists(t, ctx, newCredentialSecret(ns, keycloakv1alpha1.DefaultCredentialsSecretName))
	readyInstance(t, ctx, ns, "kc")
	readyGroup(t, ctx, ns, "owner", "projects/peers/roles/owner", keycloakv1alpha1.InstanceReference{Name: "kc"})

	fake := newFakeClient("projects/peers/roles/owner")
	groupID := fake.groups[normPath("projects/peers/roles/owner")]
	setGroupStatusID(t, ctx, ns, "owner", groupID)
	r, _ := newGroupAttributeReconciler(fake, ns)

	aKey := newGroupAttribute(t, ctx, ns, "a", "owner", "ns-a")
	reconcileGroupAttributeToSteady(t, ctx, r, aKey)

	// Changing the value removes the old one and adds the new one.
	a := getGroupAttribute(t, ctx, aKey)
	a.Spec.Value = "ns-c"
	if err := shared.k8sClient.Update(ctx, a); err != nil {
		t.Fatalf("update value: %v", err)
	}
	if _, err := r.Reconcile(ctx, reconcileRequest(aKey)); err != nil {
		t.Fatalf("reconcile value change: %v", err)
	}
	assertAttrValues(t, fake, groupID, "ns-c")
	if a = getGroupAttribute(t, ctx, aKey); a.Status.ManagedValue != "ns-c" || a.Status.LastMutationReason != keycloakv1alpha1.MutationReasonSpecChange {
		t.Errorf("status after value change = %+v", a.Status)
	}

	// A peer declaring the same value keeps it when a is deleted.
	peerKey := newGroupAttribute(t, ctx, ns, "peer", "owner", "ns-c")
	reconcileGroupAttributeToSteady(t, ctx, r, peerKey)
	deleteGroupAttribute(t, ctx, r, aKey)
	assertAttrValues(t, fake, groupID, "ns-c")

	// Orphan leaves the value in Keycloak.
	peer := getGroupAttribute(t, ctx, peerKey)
	peer.Spec.DeletionPolicy = keycloakv1alpha1.DeletionPolicyOrphan
	if err := shared.k8sClient.Update(ctx, peer); err != nil {
		t.Fatalf("set Orphan: %v", err)
	}
	deleteGroupAttribute(t, ctx, r, peerKey)
	assertAttrValues(t, fake, groupID, "ns-c")
}

// TestGroupAttributeKeycloakErrorAndGrant: a failed write is Ready=False with
// KeycloakError, and a cross-namespace groupRef needs a ReferenceGrant that
// allows the GroupAttribute kind.
func TestGroupAttributeKeycloakErrorAndGrant(t *testing.T) {
	if shared == nil {
		t.Skip("envtest not provisioned")
	}
	ctx := context.Background()
	const ns = "kc-groupattr-from"
	const groupNS = "kc-groupattr-to"
	makeNamespace(t, ctx, ns)
	makeNamespace(t, ctx, groupNS)
	createIgnoreExists(t, ctx, newCredentialSecret(ns, keycloakv1alpha1.DefaultCredentialsSecretName))
	readyInstance(t, ctx, ns, "kc")
	readyGroup(t, ctx, ns, "local", "projects/err/roles/owner", keycloakv1alpha1.InstanceReference{Name: "kc"})
	readyGroup(t, ctx, groupNS, "remote", "projects/xns/roles/owner", keycloakv1alpha1.InstanceReference{Name: "kc", Namespace: ns})

	fake := newFakeClient("projects/err/roles/owner", "projects/xns/roles/owner")
	setGroupStatusID(t, ctx, ns, "local", fake.groups[normPath("projects/err/roles/owner")])
	setGroupStatusID(t, ctx, groupNS, "remote", fake.groups[normPath("projects/xns/roles/owner")])
	r, _ := newGroupAttributeReconciler(fake, ns)

	fake.addGroupAttributeValueErr = errors.New("boom")
	errKey := newGroupAttribute(t, ctx, ns, "err", "local", "ns-a")
	_, _ = r.Reconcile(ctx, reconcileRequest(errKey))
	if _, err := r.Reconcile(ctx, reconcileRequest(errKey)); err == nil {
		t.Fatalf("reconcile with a failing write returned no error")
	}
	status, reason, _ := conditionStatus(getGroupAttribute(t, ctx, errKey).Status.Conditions, ConditionReady)
	if status != metav1.ConditionFalse || reason != ReasonKeycloakError {
		t.Errorf("Ready = (%v, %v), want (False, %s)", status, reason, ReasonKeycloakError)
	}
	fake.addGroupAttributeValueErr = nil

	x := &keycloakv1alpha1.GroupAttribute{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "xns"},
		Spec: keycloakv1alpha1.GroupAttributeSpec{
			InstanceRef: keycloakv1alpha1.InstanceReference{Name: "kc"},
			GroupRef:    keycloakv1alpha1.GroupReference{Name: "remote", Namespace: groupNS},
			Key:         testAttrKey,
			Value:       "ns-x",
		},
	}
	if err := shared.k8sClient.Create(ctx, x); err != nil {
		t.Fatalf("create: %v", err)
	}
	xKey := client.ObjectKeyFromObject(x)
	reconcileGroupAttributeToSteady(t, ctx, r, xKey)
	status, reason, _ = conditionStatus(getGroupAttribute(t, ctx, xKey).Status.Conditions, ConditionReady)
	if status != metav1.ConditionFalse || reason != ReasonReferenceNotGranted {
		t.Errorf("Ready = (%v, %v), want (False, %s)", status, reason, ReasonReferenceNotGranted)
	}
	remoteID := fake.groups[normPath("projects/xns/roles/owner")]
	assertAttrValues(t, fake, remoteID)

	createIgnoreExists(t, ctx, &securityv1alpha1.ReferenceGrant{
		ObjectMeta: metav1.ObjectMeta{Namespace: groupNS, Name: "allow-groupattribute"},
		Spec: securityv1alpha1.ReferenceGrantSpec{
			From: []securityv1alpha1.ReferenceGrantFrom{{
				Group:     keycloakv1alpha1.GroupVersion.Group,
				Kind:      "GroupAttribute",
				Namespace: ns,
			}},
			To: []securityv1alpha1.ReferenceGrantTo{{
				Group: keycloakv1alpha1.GroupVersion.Group,
				Kind:  "Group",
			}},
		},
	})
	if _, err := r.Reconcile(ctx, reconcileRequest(xKey)); err != nil {
		t.Fatalf("reconcile with grant: %v", err)
	}
	assertAttrValues(t, fake, remoteID, "ns-x")
}

func reconcileRequest(key client.ObjectKey) ctrl.Request {
	return ctrl.Request{NamespacedName: key}
}

// setGroupStatusID records the fake's group UUID on a Group made by readyGroup,
// as the Group reconciler would.
func setGroupStatusID(t *testing.T, ctx context.Context, ns, name, id string) {
	t.Helper()
	got := getGroup(t, ctx, client.ObjectKey{Namespace: ns, Name: name})
	got.Status.GroupID = id
	if err := shared.k8sClient.Status().Update(ctx, got); err != nil {
		t.Fatalf("setting group status ID: %v", err)
	}
}

// TestGroupAttributeKeyChangeMovesValue: changing spec.key removes the value
// from the old key and adds it to the new one, keeping other values.
func TestGroupAttributeKeyChangeMovesValue(t *testing.T) {
	if shared == nil {
		t.Skip("envtest not provisioned")
	}
	ctx := context.Background()
	const ns = "kc-groupattr-keychange"
	makeNamespace(t, ctx, ns)
	createIgnoreExists(t, ctx, newCredentialSecret(ns, keycloakv1alpha1.DefaultCredentialsSecretName))
	readyInstance(t, ctx, ns, "kc")
	readyGroup(t, ctx, ns, "owner", "projects/keychange/roles/owner", keycloakv1alpha1.InstanceReference{Name: "kc"})

	fake := newFakeClient("projects/keychange/roles/owner")
	groupID := fake.groups[normPath("projects/keychange/roles/owner")]
	setGroupStatusID(t, ctx, ns, "owner", groupID)
	fake.setGroupAttributeDirect(groupID, keycloak.OwnerUIDAttr, "uid-1")
	r, _ := newGroupAttributeReconciler(fake, ns)

	key := newGroupAttribute(t, ctx, ns, "a", "owner", "ns-a")
	reconcileGroupAttributeToSteady(t, ctx, r, key)
	// Another writer's value on the old key stays when a moves away.
	fake.setGroupAttributeValuesDirect(groupID, testAttrKey, []string{"ns-a", "other"})

	const newKey = "temporal.io/other"
	a := getGroupAttribute(t, ctx, key)
	a.Spec.Key = newKey
	if err := shared.k8sClient.Update(ctx, a); err != nil {
		t.Fatalf("update key: %v", err)
	}
	if _, err := r.Reconcile(ctx, reconcileRequest(key)); err != nil {
		t.Fatalf("reconcile key change: %v", err)
	}
	assertAttrValues(t, fake, groupID, "other")
	if got, _ := fake.groupAttributeValues(groupID, newKey); !slices.Equal(got, []string{"ns-a"}) {
		t.Errorf("%s = %v, want [ns-a]", newKey, got)
	}
	if fake.groupAttribute(groupID, keycloak.OwnerUIDAttr) != "uid-1" {
		t.Errorf("owner marker lost")
	}
	a = getGroupAttribute(t, ctx, key)
	if a.Status.ManagedKey != newKey || a.Status.ManagedValue != "ns-a" {
		t.Errorf("status = %+v", a.Status)
	}

	deleteGroupAttribute(t, ctx, r, key)
	if _, ok := fake.groupAttributeValues(groupID, newKey); ok {
		t.Errorf("%s kept after deletion", newKey)
	}
	assertAttrValues(t, fake, groupID, "other")
}

// TestGroupAttributeWaitsOnGroupIDMismatch: a Keycloak group at the path whose
// UUID is not the one the Group recorded is not written to.
func TestGroupAttributeWaitsOnGroupIDMismatch(t *testing.T) {
	if shared == nil {
		t.Skip("envtest not provisioned")
	}
	ctx := context.Background()
	const ns = "kc-groupattr-mismatch"
	makeNamespace(t, ctx, ns)
	createIgnoreExists(t, ctx, newCredentialSecret(ns, keycloakv1alpha1.DefaultCredentialsSecretName))
	readyInstance(t, ctx, ns, "kc")
	readyGroup(t, ctx, ns, "owner", "projects/mismatch/roles/owner", keycloakv1alpha1.InstanceReference{Name: "kc"})

	fake := newFakeClient("projects/mismatch/roles/owner")
	foreignID := fake.groups[normPath("projects/mismatch/roles/owner")]
	setGroupStatusID(t, ctx, ns, "owner", "grp-owned-elsewhere")
	r, _ := newGroupAttributeReconciler(fake, ns)

	key := newGroupAttribute(t, ctx, ns, "a", "owner", "ns-a")
	if _, err := r.Reconcile(ctx, reconcileRequest(key)); err != nil {
		t.Fatalf("reconcile (finalizer): %v", err)
	}
	result, err := r.Reconcile(ctx, reconcileRequest(key))
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if result.RequeueAfter != requeueDependency {
		t.Errorf("RequeueAfter = %v, want %v", result.RequeueAfter, requeueDependency)
	}
	got := getGroupAttribute(t, ctx, key)
	status, reason, _ := conditionStatus(got.Status.Conditions, ConditionReady)
	if status != metav1.ConditionFalse || reason != ReasonGroupNotReady {
		t.Errorf("Ready = (%v, %v), want (False, %s)", status, reason, ReasonGroupNotReady)
	}
	assertAttrValues(t, fake, foreignID)
	if got.Status.GroupID != "" {
		t.Errorf("status.groupID = %q, want empty", got.Status.GroupID)
	}

	// Once the Group records the group's ID, the value is written.
	setGroupStatusID(t, ctx, ns, "owner", foreignID)
	if _, err := r.Reconcile(ctx, reconcileRequest(key)); err != nil {
		t.Fatalf("reconcile after match: %v", err)
	}
	assertAttrValues(t, fake, foreignID, "ns-a")
}
