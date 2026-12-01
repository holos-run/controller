package keycloak

import (
	"context"
	"reflect"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"

	keycloakv1alpha1 "go.holos.run/controller/api/keycloak/v1alpha1"
	"go.holos.run/controller/internal/keycloak"
)

// staleCache is a client whose reads of the frozen keys return a copy taken
// earlier, the way the manager's informer cache can still hold an object from
// before the reconciler's own last status write. Writes go to the API server.
type staleCache struct {
	client.Client
	frozen map[client.ObjectKey]client.Object
}

func (s staleCache) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if old, ok := s.frozen[key]; ok {
		reflect.ValueOf(obj).Elem().Set(reflect.ValueOf(old.DeepCopyObject()).Elem())
		return nil
	}
	return s.Client.Get(ctx, key, obj)
}

// assertNoEvent fails the test when a recorded event mentions reason.
func assertNoEvent(t *testing.T, recorder *record.FakeRecorder, reason string) {
	t.Helper()
	for {
		select {
		case e := <-recorder.Events:
			if containsToken(e, reason) {
				t.Errorf("unexpected event %q", e)
			}
		default:
			return
		}
	}
}

// drainEvents discards the events recorded so far.
func drainEvents(recorder *record.FakeRecorder) {
	for {
		select {
		case <-recorder.Events:
		default:
			return
		}
	}
}

// loseStatus clears the resource's status on the API server, the state a
// reconcile sees when the status write that recorded a create was lost.
func loseStatus(t *testing.T, ctx context.Context, obj client.Object, clear func()) {
	t.Helper()
	if err := shared.k8sClient.Get(ctx, client.ObjectKeyFromObject(obj), obj); err != nil {
		t.Fatalf("get %s: %v", obj.GetName(), err)
	}
	clear()
	if err := shared.k8sClient.Status().Update(ctx, obj); err != nil {
		t.Fatalf("clearing status of %s: %v", obj.GetName(), err)
	}
}

func newMarkClient(ns, name, clientID string, adopt bool) *keycloakv1alpha1.Client {
	return &keycloakv1alpha1.Client{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: keycloakv1alpha1.ClientSpec{
			ClientID:    clientID,
			Type:        keycloakv1alpha1.ClientTypePublic,
			InstanceRef: keycloakv1alpha1.InstanceReference{Name: "kc"},
			Adopt:       adopt,
		},
	}
}

func setupMarkNamespace(t *testing.T, ctx context.Context, ns string) {
	t.Helper()
	makeNamespace(t, ctx, ns)
	createIgnoreExists(t, ctx, newCredentialSecret(ns, keycloakv1alpha1.DefaultCredentialsSecretName))
	readyInstance(t, ctx, ns, "kc")
}

// TestClientCreateRacingApplyIsNotConflict reproduces marina on 2026-12-01:
// the controller creates the Keycloak client and records status.created, Argo
// CD applies the Client again a second later, and the reconcile the apply
// triggers reads the Client from a cache that has the apply but not yet the
// status write. It must not record a Conflict, and must not overwrite the
// recorded create. Without the owner marker, only the reconciler's read of
// the Client from the API server keeps the record.
func TestClientCreateRacingApplyIsNotConflict(t *testing.T) {
	if shared == nil {
		t.Skip("envtest not provisioned")
	}
	for _, tc := range []struct {
		name, ns   string
		hideMarker bool
	}{
		{"with marker", "kc-mark-client-race", false},
		{"without marker", "kc-mark-client-race-nomark", true},
	} {
		t.Run(tc.name, func(t *testing.T) { testClientCreateRacingApply(t, tc.ns, tc.hideMarker) })
	}
}

func testClientCreateRacingApply(t *testing.T, ns string, hideMarker bool) {
	ctx := context.Background()
	setupMarkNamespace(t, ctx, ns)

	kclient := newMarkClient(ns, "machines-api", "machines-api", false)
	if err := shared.k8sClient.Create(ctx, kclient); err != nil {
		t.Fatalf("create client: %v", err)
	}
	key := client.ObjectKeyFromObject(kclient)
	fake := newFakeClient()
	fake.hideOwnerMarker = hideMarker
	r, recorder := newClientReconciler(fake, ns)
	if _, err := reconcileClient(ctx, r, key); err != nil {
		t.Fatalf("reconcile (finalizer): %v", err)
	}
	// The copy the cache holds before the create's status write.
	beforeCreate := getKClient(t, ctx, key)

	if _, err := reconcileClient(ctx, r, key); err != nil {
		t.Fatalf("reconcile (create): %v", err)
	}
	if !getKClient(t, ctx, key).Status.Created {
		t.Fatalf("status.created not recorded by the create")
	}
	if got := fake.clientObject("machines-api").Attributes[keycloak.OwnerUIDAttr]; got != string(kclient.UID) {
		t.Errorf("create sent %s=%q, want the resource UID %q", keycloak.OwnerUIDAttr, got, kclient.UID)
	}
	drainEvents(recorder)

	// Argo CD applies the Client: a spec change the cache sees, on top of a
	// status from before the create.
	applied := getKClient(t, ctx, key)
	applied.Spec.RedirectURIs = []string{"https://machines.example.test/callback"}
	if err := shared.k8sClient.Update(ctx, applied); err != nil {
		t.Fatalf("apply spec: %v", err)
	}
	stale := applied.DeepCopy()
	stale.Status = beforeCreate.Status
	r.Client = staleCache{Client: shared.k8sClient, frozen: map[client.ObjectKey]client.Object{key: stale}}

	if _, err := reconcileClient(ctx, r, key); err != nil {
		t.Fatalf("reconcile after apply: %v", err)
	}
	got := getKClient(t, ctx, key)
	status, reason, _ := conditionStatus(got.Status.Conditions, ConditionReady)
	if status != metav1.ConditionTrue || reason != ReasonCreated {
		t.Errorf("Ready = (%v, %v), want (True, %s)", status, reason, ReasonCreated)
	}
	if !got.Status.Created || got.Status.Adopted {
		t.Errorf("Created=%v Adopted=%v, want the create kept", got.Status.Created, got.Status.Adopted)
	}
	assertNoEvent(t, recorder, ReasonConflict)
}

// TestClientLostStatusRecoveredFromMarker: when the status write that recorded
// a create is lost, the next reconcile finds the client carrying this
// resource's UID and claims it as created rather than reporting a Conflict.
func TestClientLostStatusRecoveredFromMarker(t *testing.T) {
	if shared == nil {
		t.Skip("envtest not provisioned")
	}
	ctx := context.Background()
	const ns = "kc-mark-client-lost"
	setupMarkNamespace(t, ctx, ns)

	kclient := newMarkClient(ns, "lost", "lost-client", false)
	if err := shared.k8sClient.Create(ctx, kclient); err != nil {
		t.Fatalf("create client: %v", err)
	}
	key := client.ObjectKeyFromObject(kclient)
	fake := newFakeClient()
	r, recorder := newClientReconciler(fake, ns)
	reconcileClientToSteady(t, ctx, r, key)
	uuid := fake.clients["lost-client"]
	drainEvents(recorder)

	lost := getKClient(t, ctx, key)
	lost.Spec.RedirectURIs = []string{"https://lost.example.test/callback"}
	if err := shared.k8sClient.Update(ctx, lost); err != nil {
		t.Fatalf("update spec: %v", err)
	}
	loseStatus(t, ctx, lost, func() { lost.Status = keycloakv1alpha1.ClientStatus{} })

	if _, err := reconcileClient(ctx, r, key); err != nil {
		t.Fatalf("reconcile after lost status: %v", err)
	}
	got := getKClient(t, ctx, key)
	status, reason, _ := conditionStatus(got.Status.Conditions, ConditionReady)
	if status != metav1.ConditionTrue || reason != ReasonCreated {
		t.Errorf("Ready = (%v, %v), want (True, %s)", status, reason, ReasonCreated)
	}
	if !got.Status.Created || got.Status.Adopted || got.Status.ClientUUID != uuid {
		t.Errorf("status = Created %v Adopted %v UUID %q, want created with UUID %q", got.Status.Created, got.Status.Adopted, got.Status.ClientUUID, uuid)
	}
	assertNoEvent(t, recorder, ReasonConflict)
}

// TestClientForeignMarkerStaysForeign: a client carrying another resource's
// UID, such as one an earlier Client of the same name created and orphaned, is
// a Conflict without spec.adopt, and adopting it neither counts it as created
// nor rewrites its marker.
func TestClientForeignMarkerStaysForeign(t *testing.T) {
	if shared == nil {
		t.Skip("envtest not provisioned")
	}
	ctx := context.Background()
	const ns = "kc-mark-client-foreign"
	setupMarkNamespace(t, ctx, ns)

	fake := newFakeClient()
	fake.seedClient("foreign-client", "foreign-uuid")
	fake.setClientAttributeDirect("foreign-client", keycloak.OwnerUIDAttr, "uid-of-an-earlier-resource")

	kclient := newMarkClient(ns, "foreign", "foreign-client", false)
	if err := shared.k8sClient.Create(ctx, kclient); err != nil {
		t.Fatalf("create client: %v", err)
	}
	key := client.ObjectKeyFromObject(kclient)
	r, _ := newClientReconciler(fake, ns)
	reconcileClientToSteady(t, ctx, r, key)

	got := getKClient(t, ctx, key)
	status, reason, _ := conditionStatus(got.Status.Conditions, ConditionReady)
	if status != metav1.ConditionFalse || reason != ReasonConflict {
		t.Errorf("Ready = (%v, %v), want (False, %s)", status, reason, ReasonConflict)
	}
	if got.Status.Created || got.Status.Adopted {
		t.Errorf("Created=%v Adopted=%v, want neither", got.Status.Created, got.Status.Adopted)
	}

	got.Spec.Adopt = true
	if err := shared.k8sClient.Update(ctx, got); err != nil {
		t.Fatalf("set adopt: %v", err)
	}
	if _, err := reconcileClient(ctx, r, key); err != nil {
		t.Fatalf("reconcile (adopt): %v", err)
	}
	got = getKClient(t, ctx, key)
	if got.Status.Created || !got.Status.Adopted {
		t.Errorf("Created=%v Adopted=%v, want adopted", got.Status.Created, got.Status.Adopted)
	}
	if marker := fake.clientObject("foreign-client").Attributes[keycloak.OwnerUIDAttr]; marker != "uid-of-an-earlier-resource" {
		t.Errorf("adopted client marker = %q, want it left as it was", marker)
	}
}

// TestClientOrphanedThenRecreatedIsForeign: a Client deleted with
// deletionPolicy Orphan leaves its Keycloak client marked with the old UID; a
// new Client of the same name has a new UID and sees the client as foreign.
func TestClientOrphanedThenRecreatedIsForeign(t *testing.T) {
	if shared == nil {
		t.Skip("envtest not provisioned")
	}
	ctx := context.Background()
	const ns = "kc-mark-client-orphan"
	setupMarkNamespace(t, ctx, ns)

	first := newMarkClient(ns, "orphan", "orphan-client", false)
	first.Spec.DeletionPolicy = keycloakv1alpha1.DeletionPolicyOrphan
	if err := shared.k8sClient.Create(ctx, first); err != nil {
		t.Fatalf("create client: %v", err)
	}
	key := client.ObjectKeyFromObject(first)
	fake := newFakeClient()
	r, _ := newClientReconciler(fake, ns)
	reconcileClientToSteady(t, ctx, r, key)
	if err := shared.k8sClient.Delete(ctx, getKClient(t, ctx, key)); err != nil {
		t.Fatalf("delete client: %v", err)
	}
	if _, err := reconcileClient(ctx, r, key); err != nil {
		t.Fatalf("reconcile (orphan): %v", err)
	}
	if !fake.clientExists("orphan-client") {
		t.Fatalf("orphaned client was deleted from Keycloak")
	}

	second := newMarkClient(ns, "orphan", "orphan-client", false)
	if err := shared.k8sClient.Create(ctx, second); err != nil {
		t.Fatalf("re-create client: %v", err)
	}
	reconcileClientToSteady(t, ctx, r, key)
	got := getKClient(t, ctx, key)
	status, reason, _ := conditionStatus(got.Status.Conditions, ConditionReady)
	if status != metav1.ConditionFalse || reason != ReasonConflict {
		t.Errorf("Ready = (%v, %v), want (False, %s)", status, reason, ReasonConflict)
	}
}

// TestClientMarkerBackfilled: a client this resource created before the
// marker existed gets it on the next reconcile, without a mutation stamp; an
// adopted client never gets it.
func TestClientMarkerBackfilled(t *testing.T) {
	if shared == nil {
		t.Skip("envtest not provisioned")
	}
	ctx := context.Background()
	const ns = "kc-mark-client-backfill"
	setupMarkNamespace(t, ctx, ns)

	fake := newFakeClient()
	fake.seedClient("adopted-client", "adopted-uuid")
	created := newMarkClient(ns, "created", "created-client", false)
	adopted := newMarkClient(ns, "adopted", "adopted-client", true)
	for _, c := range []*keycloakv1alpha1.Client{created, adopted} {
		if err := shared.k8sClient.Create(ctx, c); err != nil {
			t.Fatalf("create client: %v", err)
		}
	}
	r, _ := newClientReconciler(fake, ns)
	createdKey, adoptedKey := client.ObjectKeyFromObject(created), client.ObjectKeyFromObject(adopted)
	reconcileClientToSteady(t, ctx, r, createdKey)
	reconcileClientToSteady(t, ctx, r, adoptedKey)

	// The state of a client created by a release without the marker.
	fake.setClientAttributeDirect("created-client", keycloak.OwnerUIDAttr, "")
	before := getKClient(t, ctx, createdKey).Status.LastMutatedTime.DeepCopy()

	for _, key := range []client.ObjectKey{createdKey, adoptedKey} {
		if _, err := reconcileClient(ctx, r, key); err != nil {
			t.Fatalf("reconcile %s: %v", key.Name, err)
		}
	}
	if got := fake.clientObject("created-client").Attributes[keycloak.OwnerUIDAttr]; got != string(created.UID) {
		t.Errorf("created client marker = %q, want %q", got, created.UID)
	}
	if after := getKClient(t, ctx, createdKey).Status.LastMutatedTime; !after.Equal(before) {
		t.Errorf("lastMutatedTime changed by the marker backfill: before=%v after=%v", before, after)
	}
	if got, ok := fake.clientObject("adopted-client").Attributes[keycloak.OwnerUIDAttr]; ok {
		t.Errorf("adopted client was marked %q, want no marker", got)
	}
}

func newMarkGroup(ns, name, path string, adopt bool) *keycloakv1alpha1.Group {
	return &keycloakv1alpha1.Group{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: keycloakv1alpha1.GroupSpec{
			Path:        path,
			InstanceRef: keycloakv1alpha1.InstanceReference{Name: "kc"},
			Adopt:       adopt,
		},
	}
}

func reconcileGroupToSteady(t *testing.T, ctx context.Context, r *GroupReconciler, key client.ObjectKey) {
	t.Helper()
	for _, pass := range []string{"finalizer", "provision"} {
		if _, err := reconcileGroup(ctx, r, key); err != nil {
			t.Fatalf("reconcile (%s): %v", pass, err)
		}
	}
}

// TestGroupLostStatusRecoveredFromMarker: the group is created with this
// resource's UID, so a reconcile after a lost status write claims it as
// created; a group marked by another resource stays a Conflict.
func TestGroupLostStatusRecoveredFromMarker(t *testing.T) {
	if shared == nil {
		t.Skip("envtest not provisioned")
	}
	ctx := context.Background()
	const ns = "kc-mark-group-lost"
	setupMarkNamespace(t, ctx, ns)

	fake := newFakeClient()
	foreignID := fake.addGroup("projects/p/roles/foreign")
	fake.setGroupAttributeDirect(foreignID, keycloak.OwnerUIDAttr, "uid-of-an-earlier-resource")

	group := newMarkGroup(ns, "owner", "projects/p/roles/owner", false)
	foreign := newMarkGroup(ns, "foreign", "projects/p/roles/foreign", false)
	for _, g := range []*keycloakv1alpha1.Group{group, foreign} {
		if err := shared.k8sClient.Create(ctx, g); err != nil {
			t.Fatalf("create group: %v", err)
		}
	}
	r, recorder := newGroupReconciler(fake, ns)
	key, foreignKey := client.ObjectKeyFromObject(group), client.ObjectKeyFromObject(foreign)
	reconcileGroupToSteady(t, ctx, r, key)
	groupID := getGroup(t, ctx, key).Status.GroupID
	if got := fake.groupAttribute(groupID, keycloak.OwnerUIDAttr); got != string(group.UID) {
		t.Fatalf("create sent %s=%q, want %q", keycloak.OwnerUIDAttr, got, group.UID)
	}
	drainEvents(recorder)

	lost := getGroup(t, ctx, key)
	loseStatus(t, ctx, lost, func() { lost.Status = keycloakv1alpha1.GroupStatus{} })
	if _, err := reconcileGroup(ctx, r, key); err != nil {
		t.Fatalf("reconcile after lost status: %v", err)
	}
	got := getGroup(t, ctx, key)
	status, reason, _ := conditionStatus(got.Status.Conditions, ConditionReady)
	if status != metav1.ConditionTrue || reason != ReasonCreated {
		t.Errorf("Ready = (%v, %v), want (True, %s)", status, reason, ReasonCreated)
	}
	if !got.Status.Created || got.Status.GroupID != groupID {
		t.Errorf("Created=%v GroupID=%q, want created with %q", got.Status.Created, got.Status.GroupID, groupID)
	}
	assertNoEvent(t, recorder, ReasonConflict)

	reconcileGroupToSteady(t, ctx, r, foreignKey)
	got = getGroup(t, ctx, foreignKey)
	status, reason, _ = conditionStatus(got.Status.Conditions, ConditionReady)
	if status != metav1.ConditionFalse || reason != ReasonConflict {
		t.Errorf("foreign Ready = (%v, %v), want (False, %s)", status, reason, ReasonConflict)
	}
}

// TestGroupMarkerBackfilled: a created group without the marker gets it, an
// adopted group does not.
func TestGroupMarkerBackfilled(t *testing.T) {
	if shared == nil {
		t.Skip("envtest not provisioned")
	}
	ctx := context.Background()
	const ns = "kc-mark-group-backfill"
	setupMarkNamespace(t, ctx, ns)

	fake := newFakeClient()
	adoptedID := fake.addGroup("projects/q/roles/adopted")
	created := newMarkGroup(ns, "created", "projects/q/roles/created", false)
	adopted := newMarkGroup(ns, "adopted", "projects/q/roles/adopted", true)
	for _, g := range []*keycloakv1alpha1.Group{created, adopted} {
		if err := shared.k8sClient.Create(ctx, g); err != nil {
			t.Fatalf("create group: %v", err)
		}
	}
	r, _ := newGroupReconciler(fake, ns)
	createdKey, adoptedKey := client.ObjectKeyFromObject(created), client.ObjectKeyFromObject(adopted)
	reconcileGroupToSteady(t, ctx, r, createdKey)
	reconcileGroupToSteady(t, ctx, r, adoptedKey)
	createdID := getGroup(t, ctx, createdKey).Status.GroupID
	fake.setGroupAttributeDirect(createdID, keycloak.OwnerUIDAttr, "")
	before := getGroup(t, ctx, createdKey).Status.LastMutatedTime.DeepCopy()

	for _, key := range []client.ObjectKey{createdKey, adoptedKey} {
		if _, err := reconcileGroup(ctx, r, key); err != nil {
			t.Fatalf("reconcile %s: %v", key.Name, err)
		}
	}
	if got := fake.groupAttribute(createdID, keycloak.OwnerUIDAttr); got != string(created.UID) {
		t.Errorf("created group marker = %q, want %q", got, created.UID)
	}
	if after := getGroup(t, ctx, createdKey).Status.LastMutatedTime; !after.Equal(before) {
		t.Errorf("lastMutatedTime changed by the marker backfill: before=%v after=%v", before, after)
	}
	if got := fake.groupAttribute(adoptedID, keycloak.OwnerUIDAttr); got != "" {
		t.Errorf("adopted group was marked %q, want no marker", got)
	}
}

func newMarkUser(ns, name, email string, adopt bool) *keycloakv1alpha1.User {
	return &keycloakv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: keycloakv1alpha1.UserSpec{
			Email:       email,
			InstanceRef: keycloakv1alpha1.InstanceReference{Name: "kc"},
			Adopt:       adopt,
		},
	}
}

// TestUserLostStatusRecoveredFromMarker: the user is created with this
// resource's UID, so a reconcile after a lost status write claims it as
// created; a user marked by another resource stays a Conflict.
func TestUserLostStatusRecoveredFromMarker(t *testing.T) {
	if shared == nil {
		t.Skip("envtest not provisioned")
	}
	ctx := context.Background()
	const ns = "kc-mark-user-lost"
	setupMarkNamespace(t, ctx, ns)

	fake := newFakeClient()
	fake.seedUser("foreign@example.com")
	fake.setUserAttributeDirect("foreign@example.com", keycloak.OwnerUIDAttr, "uid-of-an-earlier-resource")

	user := newMarkUser(ns, "alice", "alice@example.com", false)
	foreign := newMarkUser(ns, "foreign", "foreign@example.com", false)
	for _, u := range []*keycloakv1alpha1.User{user, foreign} {
		if err := shared.k8sClient.Create(ctx, u); err != nil {
			t.Fatalf("create user: %v", err)
		}
	}
	r, recorder := newUserReconciler(fake, ns)
	key, foreignKey := client.ObjectKeyFromObject(user), client.ObjectKeyFromObject(foreign)
	reconcileUserToSteady(t, ctx, r, key)
	if got := fake.userAttribute("alice@example.com", keycloak.OwnerUIDAttr); got != string(user.UID) {
		t.Fatalf("create sent %s=%q, want %q", keycloak.OwnerUIDAttr, got, user.UID)
	}
	userID := getUser(t, ctx, key).Status.UserID
	drainEvents(recorder)

	lost := getUser(t, ctx, key)
	loseStatus(t, ctx, lost, func() { lost.Status = keycloakv1alpha1.UserStatus{} })
	if _, err := reconcileUser(ctx, r, key); err != nil {
		t.Fatalf("reconcile after lost status: %v", err)
	}
	got := getUser(t, ctx, key)
	status, reason, _ := conditionStatus(got.Status.Conditions, ConditionReady)
	if status != metav1.ConditionTrue || reason != ReasonCreated {
		t.Errorf("Ready = (%v, %v), want (True, %s)", status, reason, ReasonCreated)
	}
	if !got.Status.Created || got.Status.UserID != userID {
		t.Errorf("Created=%v UserID=%q, want created with %q", got.Status.Created, got.Status.UserID, userID)
	}
	assertNoEvent(t, recorder, ReasonConflict)

	reconcileUserToSteady(t, ctx, r, foreignKey)
	got = getUser(t, ctx, foreignKey)
	status, reason, _ = conditionStatus(got.Status.Conditions, ConditionReady)
	if status != metav1.ConditionFalse || reason != ReasonConflict {
		t.Errorf("foreign Ready = (%v, %v), want (False, %s)", status, reason, ReasonConflict)
	}
}

// TestUserMarkerBackfilled: a created user without the marker gets it on the
// next reconcile, an adopted user does not, and in a realm that drops
// unmanaged user attributes the marker is written once, not on every
// reconcile.
func TestUserMarkerBackfilled(t *testing.T) {
	if shared == nil {
		t.Skip("envtest not provisioned")
	}
	ctx := context.Background()
	const ns = "kc-mark-user-backfill"
	setupMarkNamespace(t, ctx, ns)

	fake := newFakeClient()
	fake.seedUser("adopted@example.com")
	created := newMarkUser(ns, "created", "created@example.com", false)
	adopted := newMarkUser(ns, "adopted", "adopted@example.com", true)
	for _, u := range []*keycloakv1alpha1.User{created, adopted} {
		if err := shared.k8sClient.Create(ctx, u); err != nil {
			t.Fatalf("create user: %v", err)
		}
	}
	r, _ := newUserReconciler(fake, ns)
	createdKey, adoptedKey := client.ObjectKeyFromObject(created), client.ObjectKeyFromObject(adopted)
	reconcileUserToSteady(t, ctx, r, createdKey)
	reconcileUserToSteady(t, ctx, r, adoptedKey)
	fake.setUserAttributeDirect("created@example.com", keycloak.OwnerUIDAttr, "")
	before := getUser(t, ctx, createdKey).Status.LastMutatedTime.DeepCopy()

	for _, key := range []client.ObjectKey{createdKey, adoptedKey} {
		if _, err := reconcileUser(ctx, r, key); err != nil {
			t.Fatalf("reconcile %s: %v", key.Name, err)
		}
	}
	if got := fake.userAttribute("created@example.com", keycloak.OwnerUIDAttr); got != string(created.UID) {
		t.Errorf("created user marker = %q, want %q", got, created.UID)
	}
	if after := getUser(t, ctx, createdKey).Status.LastMutatedTime; !after.Equal(before) {
		t.Errorf("lastMutatedTime changed by the marker backfill: before=%v after=%v", before, after)
	}
	if got := fake.userAttribute("adopted@example.com", keycloak.OwnerUIDAttr); got != "" {
		t.Errorf("adopted user was marked %q, want no marker", got)
	}

	// A realm that drops the marker: written once, then left alone.
	fake.setUserAttributeDirect("created@example.com", keycloak.OwnerUIDAttr, "")
	fake.dropUserAttributes = true
	calls := fake.setUserAttributeCount
	for range 2 {
		if _, err := reconcileUser(ctx, r, createdKey); err != nil {
			t.Fatalf("reconcile in a dropping realm: %v", err)
		}
	}
	if n := fake.setUserAttributeCount - calls; n != 1 {
		t.Errorf("SetUserAttribute called %d times in a realm that drops it, want 1", n)
	}
	got := getUser(t, ctx, createdKey)
	if status, _, _ := conditionStatus(got.Status.Conditions, ConditionReady); status != metav1.ConditionTrue || !got.Status.Created {
		t.Errorf("Ready=%v Created=%v, want the user still Ready and created", status, got.Status.Created)
	}
}

// TestGroupCreateRacingApplyIsNotConflict is the marina race for a Group,
// without the owner marker: only the reconciler's read of the Group from the
// API server keeps the record of the create.
func TestGroupCreateRacingApplyIsNotConflict(t *testing.T) {
	if shared == nil {
		t.Skip("envtest not provisioned")
	}
	ctx := context.Background()
	const ns = "kc-mark-group-race"
	setupMarkNamespace(t, ctx, ns)

	group := newMarkGroup(ns, "owner", "projects/race/roles/owner", false)
	if err := shared.k8sClient.Create(ctx, group); err != nil {
		t.Fatalf("create group: %v", err)
	}
	key := client.ObjectKeyFromObject(group)
	fake := newFakeClient()
	fake.hideOwnerMarker = true
	r, recorder := newGroupReconciler(fake, ns)
	if _, err := reconcileGroup(ctx, r, key); err != nil {
		t.Fatalf("reconcile (finalizer): %v", err)
	}
	beforeCreate := getGroup(t, ctx, key)
	if _, err := reconcileGroup(ctx, r, key); err != nil {
		t.Fatalf("reconcile (create): %v", err)
	}
	if !getGroup(t, ctx, key).Status.Created {
		t.Fatalf("status.created not recorded by the create")
	}
	drainEvents(recorder)

	stale := getGroup(t, ctx, key)
	stale.Status = beforeCreate.Status
	r.Client = staleCache{Client: shared.k8sClient, frozen: map[client.ObjectKey]client.Object{key: stale}}
	if _, err := reconcileGroup(ctx, r, key); err != nil {
		t.Fatalf("reconcile after apply: %v", err)
	}
	got := getGroup(t, ctx, key)
	status, reason, _ := conditionStatus(got.Status.Conditions, ConditionReady)
	if status != metav1.ConditionTrue || reason != ReasonCreated {
		t.Errorf("Ready = (%v, %v), want (True, %s)", status, reason, ReasonCreated)
	}
	if !got.Status.Created {
		t.Errorf("Created=false, want the create kept")
	}
	assertNoEvent(t, recorder, ReasonConflict)
}

// TestUserCreateRacingApplyIsNotConflict is the marina race for a User in a
// realm whose user profile drops the owner marker, the known limit of the
// marker for users: only the reconciler's read of the User from the API
// server keeps the record of the create.
func TestUserCreateRacingApplyIsNotConflict(t *testing.T) {
	if shared == nil {
		t.Skip("envtest not provisioned")
	}
	ctx := context.Background()
	const ns = "kc-mark-user-race"
	setupMarkNamespace(t, ctx, ns)

	user := newMarkUser(ns, "racer", "racer@example.com", false)
	if err := shared.k8sClient.Create(ctx, user); err != nil {
		t.Fatalf("create user: %v", err)
	}
	key := client.ObjectKeyFromObject(user)
	fake := newFakeClient()
	fake.dropUserAttributes = true
	r, recorder := newUserReconciler(fake, ns)
	if _, err := reconcileUser(ctx, r, key); err != nil {
		t.Fatalf("reconcile (finalizer): %v", err)
	}
	beforeCreate := getUser(t, ctx, key)
	if _, err := reconcileUser(ctx, r, key); err != nil {
		t.Fatalf("reconcile (create): %v", err)
	}
	if !getUser(t, ctx, key).Status.Created {
		t.Fatalf("status.created not recorded by the create")
	}
	if got := fake.userAttribute("racer@example.com", keycloak.OwnerUIDAttr); got != "" {
		t.Fatalf("the realm kept the marker %q; the test needs a realm that drops it", got)
	}
	drainEvents(recorder)

	applied := getUser(t, ctx, key)
	applied.Spec.FirstName = "Racer"
	if err := shared.k8sClient.Update(ctx, applied); err != nil {
		t.Fatalf("apply spec: %v", err)
	}
	stale := applied.DeepCopy()
	stale.Status = beforeCreate.Status
	r.Client = staleCache{Client: shared.k8sClient, frozen: map[client.ObjectKey]client.Object{key: stale}}
	if _, err := reconcileUser(ctx, r, key); err != nil {
		t.Fatalf("reconcile after apply: %v", err)
	}
	got := getUser(t, ctx, key)
	status, reason, _ := conditionStatus(got.Status.Conditions, ConditionReady)
	if status != metav1.ConditionTrue || reason != ReasonCreated {
		t.Errorf("Ready = (%v, %v), want (True, %s)", status, reason, ReasonCreated)
	}
	if !got.Status.Created {
		t.Errorf("Created=false, want the create kept")
	}
	assertNoEvent(t, recorder, ReasonConflict)
}

// TestMarkerBackfillFailureKeepsReady: a failure to write the owner marker on
// an object status already records as created is logged and counted, and the
// resource stays Ready.
func TestMarkerBackfillFailureKeepsReady(t *testing.T) {
	if shared == nil {
		t.Skip("envtest not provisioned")
	}
	ctx := context.Background()
	const ns = "kc-mark-backfill-fail"
	setupMarkNamespace(t, ctx, ns)
	fake := newFakeClient()
	boom := &keycloak.APIError{StatusCode: 500, Method: "PUT", Path: "/x", Message: "boom"}

	kclient := newMarkClient(ns, "c", "backfill-fail-client", false)
	group := newMarkGroup(ns, "g", "projects/bf/roles/owner", false)
	user := newMarkUser(ns, "u", "bf@example.com", false)
	for _, obj := range []client.Object{kclient, group, user} {
		if err := shared.k8sClient.Create(ctx, obj); err != nil {
			t.Fatalf("create %s: %v", obj.GetName(), err)
		}
	}
	rc, _ := newClientReconciler(fake, ns)
	rg, _ := newGroupReconciler(fake, ns)
	ru, _ := newUserReconciler(fake, ns)
	ck, gk, uk := client.ObjectKeyFromObject(kclient), client.ObjectKeyFromObject(group), client.ObjectKeyFromObject(user)
	reconcileClientToSteady(t, ctx, rc, ck)
	reconcileGroupToSteady(t, ctx, rg, gk)
	reconcileUserToSteady(t, ctx, ru, uk)

	fake.setClientAttributeDirect("backfill-fail-client", keycloak.OwnerUIDAttr, "")
	fake.setGroupAttributeDirect(getGroup(t, ctx, gk).Status.GroupID, keycloak.OwnerUIDAttr, "")
	fake.setUserAttributeDirect("bf@example.com", keycloak.OwnerUIDAttr, "")
	fake.updateClientErr = boom
	fake.setGroupAttributeErr = boom
	fake.setUserAttributeErr = boom

	if _, err := reconcileClient(ctx, rc, ck); err != nil {
		t.Errorf("client reconcile: %v", err)
	}
	if _, err := reconcileGroup(ctx, rg, gk); err != nil {
		t.Errorf("group reconcile: %v", err)
	}
	if _, err := reconcileUser(ctx, ru, uk); err != nil {
		t.Errorf("user reconcile: %v", err)
	}
	for name, conds := range map[string][]metav1.Condition{
		"Client": getKClient(t, ctx, ck).Status.Conditions,
		"Group":  getGroup(t, ctx, gk).Status.Conditions,
		"User":   getUser(t, ctx, uk).Status.Conditions,
	} {
		if status, reason, _ := conditionStatus(conds, ConditionReady); status != metav1.ConditionTrue {
			t.Errorf("%s Ready = (%v, %v), want True after a failed marker write", name, status, reason)
		}
	}
}

// TestUserMarkerDroppedSkipsRealm: once one user of a realm is seen to drop
// the marker, no other user of that realm gets the marker's
// read-modify-write.
func TestUserMarkerDroppedSkipsRealm(t *testing.T) {
	if shared == nil {
		t.Skip("envtest not provisioned")
	}
	ctx := context.Background()
	const ns = "kc-mark-user-realm"
	setupMarkNamespace(t, ctx, ns)
	fake := newFakeClient()
	fake.dropUserAttributes = true
	r, _ := newUserReconciler(fake, ns)
	var keys []client.ObjectKey
	for _, name := range []string{"one", "two", "three"} {
		u := newMarkUser(ns, name, name+"@example.com", false)
		if err := shared.k8sClient.Create(ctx, u); err != nil {
			t.Fatalf("create user: %v", err)
		}
		keys = append(keys, client.ObjectKeyFromObject(u))
	}
	for _, key := range keys {
		reconcileUserToSteady(t, ctx, r, key)
		if _, err := reconcileUser(ctx, r, key); err != nil {
			t.Fatalf("reconcile %s: %v", key.Name, err)
		}
	}
	if fake.setUserAttributeCount != 1 {
		t.Errorf("SetUserAttribute called %d times in a realm that drops the marker, want 1", fake.setUserAttributeCount)
	}
}

// TestFinalizerConsultsMarker: deleting a resource whose status write was lost
// deletes the Keycloak object when it carries this resource's UID, as a
// created object; leaves a foreign one alone; and with deletionPolicy Orphan
// leaves it in place.
func TestFinalizerConsultsMarker(t *testing.T) {
	if shared == nil {
		t.Skip("envtest not provisioned")
	}
	ctx := context.Background()
	const ns = "kc-mark-finalizer"
	setupMarkNamespace(t, ctx, ns)
	fake := newFakeClient()
	rc, _ := newClientReconciler(fake, ns)
	rg, _ := newGroupReconciler(fake, ns)
	ru, _ := newUserReconciler(fake, ns)

	// Created, then the status write lost: the finalizer deletes.
	kclient := newMarkClient(ns, "lost-c", "lost-del-client", false)
	group := newMarkGroup(ns, "lost-g", "projects/del/roles/owner", false)
	user := newMarkUser(ns, "lost-u", "lostdel@example.com", false)
	// Orphan: kept although marked.
	orphan := newMarkClient(ns, "orphan-c", "orphan-del-client", false)
	orphan.Spec.DeletionPolicy = keycloakv1alpha1.DeletionPolicyOrphan
	for _, obj := range []client.Object{kclient, group, user, orphan} {
		if err := shared.k8sClient.Create(ctx, obj); err != nil {
			t.Fatalf("create %s: %v", obj.GetName(), err)
		}
	}
	reconcileClientToSteady(t, ctx, rc, client.ObjectKeyFromObject(kclient))
	reconcileClientToSteady(t, ctx, rc, client.ObjectKeyFromObject(orphan))
	reconcileGroupToSteady(t, ctx, rg, client.ObjectKeyFromObject(group))
	reconcileUserToSteady(t, ctx, ru, client.ObjectKeyFromObject(user))
	loseStatus(t, ctx, kclient, func() { kclient.Status = keycloakv1alpha1.ClientStatus{} })
	loseStatus(t, ctx, orphan, func() { orphan.Status = keycloakv1alpha1.ClientStatus{} })
	loseStatus(t, ctx, group, func() { group.Status = keycloakv1alpha1.GroupStatus{} })
	loseStatus(t, ctx, user, func() { user.Status = keycloakv1alpha1.UserStatus{} })

	// Foreign: a Conflict resource whose object carries another UID.
	fake.seedClient("foreign-del-client", "foreign-del-uuid")
	fake.setClientAttributeDirect("foreign-del-client", keycloak.OwnerUIDAttr, "uid-of-an-earlier-resource")
	foreign := newMarkClient(ns, "foreign-c", "foreign-del-client", false)
	if err := shared.k8sClient.Create(ctx, foreign); err != nil {
		t.Fatalf("create foreign: %v", err)
	}
	reconcileClientToSteady(t, ctx, rc, client.ObjectKeyFromObject(foreign))

	for _, obj := range []client.Object{kclient, orphan, foreign, group, user} {
		if err := shared.k8sClient.Delete(ctx, obj); err != nil {
			t.Fatalf("delete %s: %v", obj.GetName(), err)
		}
	}
	for _, c := range []*keycloakv1alpha1.Client{kclient, orphan, foreign} {
		if _, err := reconcileClient(ctx, rc, client.ObjectKeyFromObject(c)); err != nil {
			t.Fatalf("finalize %s: %v", c.Name, err)
		}
	}
	if _, err := reconcileGroup(ctx, rg, client.ObjectKeyFromObject(group)); err != nil {
		t.Fatalf("finalize group: %v", err)
	}
	if _, err := reconcileUser(ctx, ru, client.ObjectKeyFromObject(user)); err != nil {
		t.Fatalf("finalize user: %v", err)
	}

	if fake.clientExists("lost-del-client") {
		t.Errorf("marked client with lost status was not deleted")
	}
	if fake.groupExists("projects/del/roles/owner") {
		t.Errorf("marked group with lost status was not deleted")
	}
	if fake.userExists("lostdel@example.com") {
		t.Errorf("marked user with lost status was not deleted")
	}
	if !fake.clientExists("orphan-del-client") {
		t.Errorf("deletionPolicy Orphan client was deleted")
	}
	if !fake.clientExists("foreign-del-client") {
		t.Errorf("foreign client was deleted")
	}
	for _, obj := range []client.Object{kclient, orphan, foreign, group, user} {
		if err := shared.k8sClient.Get(ctx, client.ObjectKeyFromObject(obj), obj); err == nil {
			t.Errorf("%s still present; finalizer not removed", obj.GetName())
		}
	}
}

// TestFinalizerWithoutInstanceReleases: when the Instance no longer resolves,
// the marker cannot be read, and a resource with no record of a create is
// released without touching Keycloak, as before the marker existed.
func TestFinalizerWithoutInstanceReleases(t *testing.T) {
	if shared == nil {
		t.Skip("envtest not provisioned")
	}
	ctx := context.Background()
	const ns = "kc-mark-finalizer-noinst"
	setupMarkNamespace(t, ctx, ns)
	fake := newFakeClient()
	rc, _ := newClientReconciler(fake, ns)
	kclient := newMarkClient(ns, "c", "noinst-client", false)
	if err := shared.k8sClient.Create(ctx, kclient); err != nil {
		t.Fatalf("create client: %v", err)
	}
	key := client.ObjectKeyFromObject(kclient)
	reconcileClientToSteady(t, ctx, rc, key)
	loseStatus(t, ctx, kclient, func() { kclient.Status = keycloakv1alpha1.ClientStatus{} })
	inst := &keycloakv1alpha1.Instance{}
	if err := shared.k8sClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: "kc"}, inst); err != nil {
		t.Fatalf("get instance: %v", err)
	}
	if err := shared.k8sClient.Delete(ctx, inst); err != nil {
		t.Fatalf("delete instance: %v", err)
	}
	if err := shared.k8sClient.Delete(ctx, getKClient(t, ctx, key)); err != nil {
		t.Fatalf("delete client: %v", err)
	}
	fake.resetCalls()
	if _, err := reconcileClient(ctx, rc, key); err != nil {
		t.Fatalf("finalize: %v", err)
	}
	if !fake.clientExists("noinst-client") {
		t.Errorf("client deleted although the instance does not resolve")
	}
	if n := fake.callCount(); n != 0 {
		t.Errorf("Keycloak calls = %v, want none", fake.calls)
	}
	if err := shared.k8sClient.Get(ctx, key, &keycloakv1alpha1.Client{}); err == nil {
		t.Errorf("client still present; finalizer not removed")
	}
}
