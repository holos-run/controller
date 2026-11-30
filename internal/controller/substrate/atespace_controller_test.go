package substrate

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	substratev1alpha1 "go.holos.run/controller/api/substrate/v1alpha1"
	ateapi "go.holos.run/controller/internal/substrate/ateapi/v1"
)

func newAtespace(t *testing.T, name string, policy substratev1alpha1.DeletionPolicy, editors ...substratev1alpha1.Principal) *substratev1alpha1.Atespace {
	t.Helper()
	obj := &substratev1alpha1.Atespace{
		ObjectMeta: metav1.ObjectMeta{Namespace: servedNamespace, Name: name},
		Spec: substratev1alpha1.AtespaceSpec{
			Owners:         []substratev1alpha1.Principal{owner},
			Editors:        editors,
			DeletionPolicy: policy,
		},
	}
	if err := k8sClient.Create(context.Background(), obj); err != nil {
		t.Fatalf("creating Atespace: %v", err)
	}
	return obj
}

func get(t *testing.T, obj *substratev1alpha1.Atespace) *substratev1alpha1.Atespace {
	t.Helper()
	out := &substratev1alpha1.Atespace{}
	if err := k8sClient.Get(context.Background(), client.ObjectKeyFromObject(obj), out); err != nil {
		t.Fatalf("reading Atespace: %v", err)
	}
	return out
}

// settle reconciles until the reconcile asks for no immediate requeue.
func settle(t *testing.T, r *AtespaceReconciler, obj *substratev1alpha1.Atespace) error {
	t.Helper()
	for range 5 {
		res, err := reconcileOnce(t, r, obj)
		if err != nil || res.RequeueAfter != requeueImmediately {
			return err
		}
	}
	t.Fatal("reconcile kept requeueing")
	return nil
}

func ready(obj *substratev1alpha1.Atespace) *metav1.Condition {
	return meta.FindStatusCondition(obj.Status.Conditions, substratev1alpha1.ConditionReady)
}

func members(p *ateapi.AccessPolicy, role string) []string {
	var out []string
	for _, b := range p.GetBindings() {
		if b.GetRole() == role {
			out = append(out, b.GetMembers()...)
		}
	}
	return out
}

// deleteAndSettle deletes obj and reconciles until it is gone or the
// reconcile stops asking to come back soon.
func deleteAndSettle(t *testing.T, r *AtespaceReconciler, obj *substratev1alpha1.Atespace) {
	t.Helper()
	if err := k8sClient.Delete(context.Background(), obj); err != nil {
		t.Fatalf("deleting Atespace: %v", err)
	}
	if _, err := reconcileOnce(t, r, obj); err != nil {
		t.Fatalf("reconcile on delete: %v", err)
	}
}

func gone(t *testing.T, obj *substratev1alpha1.Atespace) bool {
	t.Helper()
	err := k8sClient.Get(context.Background(), client.ObjectKeyFromObject(obj), &substratev1alpha1.Atespace{})
	return apierrors.IsNotFound(err)
}

func TestAtespaceCreated(t *testing.T) {
	fake := newFakeSubstrate()
	r, recorder := newReconciler(t, fake, &fakeTokens{})
	obj := newAtespace(t, "created", "", machine)

	if err := settle(t, r, obj); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	got := get(t, obj)
	if c := ready(got); c == nil || c.Status != metav1.ConditionTrue || c.Reason != substratev1alpha1.ReasonCreated {
		t.Fatalf("Ready = %+v, want True Created", c)
	}
	if got.Status.UID == "" || got.Status.Created == nil || !*got.Status.Created {
		t.Errorf("status uid %q created %v, want a uid and created true", got.Status.UID, got.Status.Created)
	}
	if got.Status.LastValidatedTime == nil || got.Status.LastMutatedTime == nil || got.Status.LastMutationReason != substratev1alpha1.MutationReasonSpecChange {
		t.Errorf("status times = %+v, want validated and mutated by SpecChange", got.Status)
	}
	if got.Status.LastDriftTime != nil {
		t.Errorf("lastDriftTime = %v, want none on creation", got.Status.LastDriftTime)
	}
	if !slices.Contains(got.Finalizers, atespaceFinalizer) {
		t.Errorf("finalizers = %v, want %s", got.Finalizers, atespaceFinalizer)
	}
	p := fake.policy("created")
	if !slices.Equal(members(p, "owner"), []string{owner}) || !slices.Equal(members(p, "editor"), []string{machine}) {
		t.Errorf("policy = %v, want the owner and the editor", p)
	}
	if len(recorder.Events) != 1 {
		t.Errorf("events = %d, want one for the transition", len(recorder.Events))
	}

	// A second pass changes nothing and emits no Event.
	updates := fake.callCount("UpdateAtespaceAccessPolicy")
	if _, err := reconcileOnce(t, r, obj); err != nil {
		t.Fatalf("second reconcile: %v", err)
	}
	if fake.callCount("UpdateAtespaceAccessPolicy") != updates {
		t.Error("a steady reconcile updated the policy")
	}
	if c := ready(get(t, obj)); c.Reason != substratev1alpha1.ReasonCreated {
		t.Errorf("steady reason = %s, want Created kept", c.Reason)
	}
	if len(recorder.Events) != 1 {
		t.Errorf("events = %d, want no new event without a transition", len(recorder.Events))
	}
}

func TestAtespaceAdoptedHealsOnlyItsBindings(t *testing.T) {
	fake := newFakeSubstrate()
	fake.atespaces["adopted"] = "00000000-0000-4000-8000-999999999999"
	fake.policies["adopted"] = &ateapi.AccessPolicy{
		Metadata: &ateapi.ResourceMetadata{Name: "default", Uid: "00000000-0000-4000-8000-999999999998", Version: 3},
		Bindings: []*ateapi.Binding{{Role: "owner", Members: []string{added}}, {Role: "viewer", Members: []string{added}}},
	}
	r, _ := newReconciler(t, fake, &fakeTokens{})
	obj := newAtespace(t, "adopted", "", machine)

	if err := settle(t, r, obj); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	got := get(t, obj)
	if c := ready(got); c == nil || c.Status != metav1.ConditionTrue || c.Reason != substratev1alpha1.ReasonAdopted {
		t.Fatalf("Ready = %+v, want True Adopted", c)
	}
	if got.Status.Created == nil || *got.Status.Created {
		t.Errorf("created = %v, want false", got.Status.Created)
	}
	if got.Status.UID != "00000000-0000-4000-8000-999999999999" {
		t.Errorf("uid = %q, want the existing atespace's", got.Status.UID)
	}
	p := fake.policy("adopted")
	if !slices.Equal(members(p, "owner"), []string{added, owner}) {
		t.Errorf("owners = %v, want the added owner kept and the spec's added", members(p, "owner"))
	}
	if !slices.Equal(members(p, "viewer"), []string{added}) || !slices.Equal(members(p, "editor"), []string{machine}) {
		t.Errorf("policy = %v, want the viewer kept and the editor added", p)
	}
	if p.GetMetadata().GetVersion() != 4 {
		t.Errorf("version = %d, want one update", p.GetMetadata().GetVersion())
	}

	// The spec drops the editor: the controller removes the one it bound.
	got.Spec.Editors = nil
	if err := k8sClient.Update(context.Background(), got); err != nil {
		t.Fatalf("updating spec: %v", err)
	}
	if err := settle(t, r, obj); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	p = fake.policy("adopted")
	if len(members(p, "editor")) != 0 || !slices.Equal(members(p, "owner"), []string{added, owner}) {
		t.Errorf("policy = %v, want the editor removed and both owners kept", p)
	}

	// An omitted deletionPolicy orphans an adopted atespace.
	deleteAndSettle(t, r, obj)
	if !gone(t, obj) {
		t.Error("Atespace still present after the orphaning delete")
	}
	if _, ok := fake.atespaces["adopted"]; !ok || fake.callCount("DeleteAtespace") != 0 {
		t.Error("an adopted atespace was deleted under an omitted deletionPolicy")
	}
}

func TestAtespaceDriftIsPutBack(t *testing.T) {
	fake := newFakeSubstrate()
	r, _ := newReconciler(t, fake, &fakeTokens{})
	obj := newAtespace(t, "drift", substratev1alpha1.DeletionPolicyOrphan)
	if err := settle(t, r, obj); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	// Someone removes the owner through the API.
	fake.mu.Lock()
	fake.policies["drift"].Bindings = []*ateapi.Binding{{Role: "owner", Members: []string{added}}}
	fake.mu.Unlock()

	if _, err := reconcileOnce(t, r, obj); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	got := get(t, obj)
	if got.Status.LastMutationReason != substratev1alpha1.MutationReasonDriftRemediation || got.Status.LastDriftTime == nil {
		t.Errorf("status = %+v, want a drift remediation stamp", got.Status)
	}
	if !slices.Contains(members(fake.policy("drift"), "owner"), owner) {
		t.Error("the owner was not put back")
	}
	deleteAndSettle(t, r, obj)
}

func TestAtespaceDeleteEmptiesThenDeletes(t *testing.T) {
	fake := newFakeSubstrate()
	r, _ := newReconciler(t, fake, &fakeTokens{})
	obj := newAtespace(t, "deleted", substratev1alpha1.DeletionPolicyDelete)
	if err := settle(t, r, obj); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	fake.mu.Lock()
	fake.templates["deleted"] = []string{"t1"}
	fake.actors["deleted"] = []string{"a1", "a2"}
	fake.tags["deleted"] = []string{"g1"}
	fake.deleteBlocked = 1
	fake.mu.Unlock()

	if err := k8sClient.Delete(context.Background(), obj); err != nil {
		t.Fatalf("deleting: %v", err)
	}
	res, err := reconcileOnce(t, r, obj)
	if err != nil {
		t.Fatalf("reconcile on delete: %v", err)
	}
	if res.RequeueAfter != requeueDeleting || gone(t, obj) {
		t.Fatalf("result %+v, want a wait while Substrate still deletes", res)
	}
	if c := ready(get(t, obj)); c.Reason != substratev1alpha1.ReasonDeleting {
		t.Errorf("Ready reason = %s, want Deleting", c.Reason)
	}
	fake.mu.Lock()
	left := len(fake.templates["deleted"]) + len(fake.actors["deleted"]) + len(fake.tags["deleted"])
	fake.mu.Unlock()
	if left != 0 {
		t.Errorf("%d templates, actors and tags left, want none (both actor pages)", left)
	}

	if _, err := reconcileOnce(t, r, obj); err != nil {
		t.Fatalf("second reconcile on delete: %v", err)
	}
	if !gone(t, obj) {
		t.Error("Atespace still present after the atespace was deleted")
	}
	if _, ok := fake.atespaces["deleted"]; ok {
		t.Error("the atespace is still in Substrate")
	}
}

func TestAtespaceDeleteLeavesAReplacedAtespace(t *testing.T) {
	fake := newFakeSubstrate()
	r, _ := newReconciler(t, fake, &fakeTokens{})
	obj := newAtespace(t, "replaced", substratev1alpha1.DeletionPolicyDelete)
	if err := settle(t, r, obj); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	fake.mu.Lock()
	fake.atespaces["replaced"] = "00000000-0000-4000-8000-777777777777"
	fake.mu.Unlock()

	deleteAndSettle(t, r, obj)
	if !gone(t, obj) {
		t.Error("Atespace still present")
	}
	if _, ok := fake.atespaces["replaced"]; !ok {
		t.Error("an atespace with another uid was deleted")
	}
}

func TestAtespaceOmittedPolicyDeletesWhatItCreated(t *testing.T) {
	fake := newFakeSubstrate()
	r, _ := newReconciler(t, fake, &fakeTokens{})
	obj := newAtespace(t, "omitted", "")
	if err := settle(t, r, obj); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	deleteAndSettle(t, r, obj)
	if !gone(t, obj) {
		t.Error("Atespace still present")
	}
	if _, ok := fake.atespaces["omitted"]; ok {
		t.Error("an atespace this resource created survived an omitted deletionPolicy")
	}
}

func TestAtespaceOrphan(t *testing.T) {
	fake := newFakeSubstrate()
	r, _ := newReconciler(t, fake, &fakeTokens{})
	obj := newAtespace(t, "orphan", substratev1alpha1.DeletionPolicyOrphan)
	if err := settle(t, r, obj); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	deleteAndSettle(t, r, obj)
	if !gone(t, obj) {
		t.Error("Atespace still present")
	}
	if _, ok := fake.atespaces["orphan"]; !ok || fake.callCount("ListActors") != 0 {
		t.Error("Orphan touched the atespace")
	}
}

func TestAtespaceCredentialsNotFound(t *testing.T) {
	fake := newFakeSubstrate()
	r, recorder := newReconciler(t, fake, &fakeTokens{err: &credentialError{err: errors.New("serviceaccounts \"ate-client\" not found")}})
	obj := newAtespace(t, "nocreds", substratev1alpha1.DeletionPolicyOrphan)
	if err := settle(t, r, obj); err == nil {
		t.Fatal("reconcile succeeded without a credential")
	}
	if c := ready(get(t, obj)); c == nil || c.Status != metav1.ConditionFalse || c.Reason != substratev1alpha1.ReasonCredentialsNotFound {
		t.Errorf("Ready = %+v, want False CredentialsNotFound", c)
	}
	if fake.callCount("CreateAtespace") != 0 {
		t.Error("Substrate was called without a credential")
	}
	if len(recorder.Events) != 1 {
		t.Errorf("events = %d, want one", len(recorder.Events))
	}
	// A repeat failure emits no second Event.
	_, _ = reconcileOnce(t, r, obj)
	if len(recorder.Events) != 1 {
		t.Errorf("events = %d, want no new event for the same condition", len(recorder.Events))
	}
	r.Tokens = &fakeTokens{}
	deleteAndSettle(t, r, obj)
}

func TestAtespacePartialFailureKeepsTheMutation(t *testing.T) {
	fake := newFakeSubstrate()
	fake.policies["partial"] = &ateapi.AccessPolicy{
		Metadata: &ateapi.ResourceMetadata{Name: "default", Uid: "u", Version: 1},
		Bindings: []*ateapi.Binding{{Role: "owner", Members: []string{added}}},
	}
	fake.failPolicyUpdate = status.Error(codes.Unavailable, "down")
	r, _ := newReconciler(t, fake, &fakeTokens{})
	obj := newAtespace(t, "partial", substratev1alpha1.DeletionPolicyOrphan)
	if err := settle(t, r, obj); err == nil {
		t.Fatal("reconcile succeeded with a failing policy update")
	}
	got := get(t, obj)
	if c := ready(got); c == nil || c.Reason != substratev1alpha1.ReasonSubstrateError {
		t.Errorf("Ready = %+v, want SubstrateError", c)
	}
	if got.Status.LastMutatedTime == nil {
		t.Error("the atespace's creation was not stamped before the failure")
	}
	deleteAndSettle(t, r, obj)
}

func TestAtespaceOutsideTheServedNamespaceIsIgnored(t *testing.T) {
	fake := newFakeSubstrate()
	r, _ := newReconciler(t, fake, &fakeTokens{})
	obj := &substratev1alpha1.Atespace{
		ObjectMeta: metav1.ObjectMeta{Namespace: "elsewhere", Name: "tenant"},
		Spec:       substratev1alpha1.AtespaceSpec{Owners: []substratev1alpha1.Principal{owner}},
	}
	if err := k8sClient.Create(context.Background(), obj); err != nil {
		t.Fatalf("creating: %v", err)
	}
	if _, err := reconcileOnce(t, r, obj); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if fake.callCount("CreateAtespace") != 0 || len(get(t, obj).Finalizers) != 0 {
		t.Error("an Atespace outside the served namespace was reconciled")
	}
}

func TestAtespaceValidation(t *testing.T) {
	ctx := context.Background()
	cases := map[string]*substratev1alpha1.Atespace{
		"a name that is no DNS label": {
			ObjectMeta: metav1.ObjectMeta{Namespace: servedNamespace, Name: "has.dot"},
			Spec:       substratev1alpha1.AtespaceSpec{Owners: []substratev1alpha1.Principal{owner}},
		},
		"no owner": {
			ObjectMeta: metav1.ObjectMeta{Namespace: servedNamespace, Name: "no-owner"},
		},
		"a principal without its prefix": {
			ObjectMeta: metav1.ObjectMeta{Namespace: servedNamespace, Name: "no-prefix"},
			Spec:       substratev1alpha1.AtespaceSpec{Owners: []substratev1alpha1.Principal{"system:serviceaccount:a:b"}},
		},
		"an unknown deletionPolicy": {
			ObjectMeta: metav1.ObjectMeta{Namespace: servedNamespace, Name: "bad-policy"},
			Spec:       substratev1alpha1.AtespaceSpec{Owners: []substratev1alpha1.Principal{owner}, DeletionPolicy: "Keep"},
		},
	}
	for name, obj := range cases {
		t.Run(name, func(t *testing.T) {
			if err := k8sClient.Create(ctx, obj); err == nil || !apierrors.IsInvalid(err) {
				t.Errorf("create = %v, want Invalid", err)
			}
		})
	}
}

func TestServiceAccountTokenSource(t *testing.T) {
	ctx := context.Background()
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: servedNamespace, Name: "ate-client"}}
	if err := k8sClient.Create(ctx, sa); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatalf("creating ServiceAccount: %v", err)
	}
	now := time.Now()
	src := &ServiceAccountTokenSource{
		Client:    k8sClient,
		Namespace: servedNamespace,
		Name:      "ate-client",
		Audience:  "api.ate-system.svc",
		now:       func() time.Time { return now },
	}
	first, err := src.Token(ctx)
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	if strings.Count(first, ".") != 2 {
		t.Fatalf("token %q is not a JWT", first)
	}
	again, err := src.Token(ctx)
	if err != nil || again != first {
		t.Errorf("second Token = %q, %v, want the cached token", again, err)
	}
	// Past four fifths of the lifetime a new token is requested.
	now = now.Add(9 * time.Minute)
	if _, err := src.Token(ctx); err != nil {
		t.Fatalf("Token after refresh: %v", err)
	}
	if !src.refreshAt.After(now) {
		t.Error("the token was not refreshed")
	}

	missing := &ServiceAccountTokenSource{Client: k8sClient, Namespace: servedNamespace, Name: "absent", Audience: "api.ate-system.svc"}
	_, err = missing.Token(ctx)
	var cerr *credentialError
	if !errors.As(err, &cerr) {
		t.Errorf("Token for a missing ServiceAccount = %v, want a credentialError", err)
	}
}

func TestAtespaceLeavesAnOwnerItDidNotAdd(t *testing.T) {
	fake := newFakeSubstrate()
	r, _ := newReconciler(t, fake, &fakeTokens{})
	obj := newAtespace(t, "owners-own", substratev1alpha1.DeletionPolicyOrphan)
	if err := settle(t, r, obj); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	// An owner adds a member through the API, and later the spec names it
	// too, and then drops it again.
	fake.mu.Lock()
	fake.policies["owners-own"].Bindings[0].Members = append(fake.policies["owners-own"].Bindings[0].Members, added)
	fake.mu.Unlock()
	got := get(t, obj)
	got.Spec.Owners = []substratev1alpha1.Principal{owner, added}
	if err := k8sClient.Update(context.Background(), got); err != nil {
		t.Fatalf("naming the member: %v", err)
	}
	if err := settle(t, r, obj); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if managed := get(t, obj).Status.ManagedBindings; len(managed) != 1 || !slices.Equal(managed[0].Members, []substratev1alpha1.Principal{owner}) {
		t.Errorf("managedBindings = %v, want only the owner the controller added", managed)
	}
	got = get(t, obj)
	got.Spec.Owners = []substratev1alpha1.Principal{owner}
	if err := k8sClient.Update(context.Background(), got); err != nil {
		t.Fatalf("dropping the member: %v", err)
	}
	if err := settle(t, r, obj); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if !slices.Equal(members(fake.policy("owners-own"), "owner"), []string{owner, added}) {
		t.Errorf("owners = %v, want the member the owner added kept", members(fake.policy("owners-own"), "owner"))
	}
	deleteAndSettle(t, r, obj)
}

func TestAtespaceAdoptedAndRecreatedStaysAdopted(t *testing.T) {
	fake := newFakeSubstrate()
	fake.atespaces["recreated"] = "00000000-0000-4000-8000-555555555555"
	r, _ := newReconciler(t, fake, &fakeTokens{})
	obj := newAtespace(t, "recreated", "")
	if err := settle(t, r, obj); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if c := get(t, obj).Status.Created; c == nil || *c {
		t.Fatalf("created = %v, want false", c)
	}

	// The atespace is deleted in Substrate; the controller makes it again.
	fake.mu.Lock()
	delete(fake.atespaces, "recreated")
	delete(fake.policies, "recreated")
	fake.mu.Unlock()
	if _, err := reconcileOnce(t, r, obj); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	got := get(t, obj)
	if got.Status.Created == nil || *got.Status.Created {
		t.Errorf("created = %v, want false kept", got.Status.Created)
	}
	if got.Status.UID == "00000000-0000-4000-8000-555555555555" || got.Status.LastDriftTime == nil {
		t.Errorf("status = %+v, want the new uid and a drift stamp", got.Status)
	}

	// So an omitted deletionPolicy still orphans it.
	deleteAndSettle(t, r, obj)
	if !gone(t, obj) {
		t.Error("Atespace still present")
	}
	if _, ok := fake.atespaces["recreated"]; !ok || fake.callCount("DeleteAtespace") != 0 {
		t.Error("an adopted atespace was deleted under an omitted deletionPolicy")
	}
}

func TestAtespaceAHungAPIFailsTheReconcile(t *testing.T) {
	fake := newFakeSubstrate()
	fake.hang = true
	fake.callTimeout = 200 * time.Millisecond
	r, _ := newReconciler(t, fake, &fakeTokens{})
	obj := newAtespace(t, "hung", substratev1alpha1.DeletionPolicyOrphan)

	start := time.Now()
	err := settle(t, r, obj)
	if status.Code(errors.Unwrap(err)) != codes.DeadlineExceeded {
		t.Fatalf("reconcile = %v, want DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("reconcile took %v, want the call bounded", elapsed)
	}
	if c := ready(get(t, obj)); c == nil || c.Reason != substratev1alpha1.ReasonSubstrateError {
		t.Errorf("Ready = %+v, want SubstrateError", c)
	}
	fake.mu.Lock()
	fake.hang = false
	fake.mu.Unlock()
	deleteAndSettle(t, r, obj)
}
