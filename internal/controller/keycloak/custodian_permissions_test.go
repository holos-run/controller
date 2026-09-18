package keycloak

import (
	"context"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"reflect"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"slices"
	"strings"
	"testing"
	"time"

	keycloakv1alpha1 "github.com/holos-run/aavis-ops/api/keycloak/v1alpha1"
	kcapi "github.com/holos-run/aavis-ops/internal/keycloak"
)

func TestCustodianAggregateScopesAndLifecycle(t *testing.T) {
	ctx := context.Background()
	r := &GroupReconciler{}
	f := newFakeClient("custodians/a", "custodians/b", "targets/a", "targets/b")
	f.seedClient(adminPermissionsClientID, "permissions-client")
	a := &keycloakv1alpha1.Group{Spec: keycloakv1alpha1.GroupSpec{Path: "targets/a", Custodians: []keycloakv1alpha1.CustodianReference{{Path: "custodians/a"}, {Path: "custodians/b"}}}}
	b := &keycloakv1alpha1.Group{Spec: keycloakv1alpha1.GroupSpec{Path: "targets/b", Custodians: []keycloakv1alpha1.CustodianReference{{Path: "custodians/b"}}}}
	for _, g := range []*keycloakv1alpha1.Group{a, b} {
		if changed, err := r.configureCustodians(ctx, f, g, f.groups["/"+g.Spec.Path]); err != nil || !changed {
			t.Fatalf("configure: %v %v", changed, err)
		}
	}
	target := f.fgapPermissionObjects[custodianTargetPermissionPrefix+a.Spec.Path]
	if !reflect.DeepEqual(target.Scopes, []string{kcapi.ScopeManageMembership}) || len(target.Policies) != 1 {
		t.Fatalf("target writes=%+v", target)
	}
	policy := f.fgapPolicyObjects[custodianTargetPolicyPrefix+a.Spec.Path]
	if len(policy.Groups) != 2 {
		t.Fatalf("multiple custodians must OR within one group policy: %+v", policy)
	}
	shared := f.fgapPermissionObjects[custodianGroupsPermission]
	if !reflect.DeepEqual(shared.Scopes, []string{kcapi.ScopeView}) || len(shared.Resources) != 2 || len(shared.Policies) != 1 {
		t.Fatalf("shared metadata read=%+v", shared)
	}
	users := f.fgapPermissionObjects[custodianUsersPermission]
	if users.ResourceType != "Users" || len(users.Resources) != 0 || !reflect.DeepEqual(users.Scopes, []string{kcapi.ScopeView, kcapi.ScopeManageGroupMembership}) || len(users.Policies) != 1 {
		t.Fatalf("directory=%+v", users)
	}
	if changed, err := r.configureCustodians(ctx, f, a, "grp-3"); err != nil || changed {
		t.Fatalf("unchanged: %v %v", changed, err)
	}
	// Recreated custodian IDs are repaired in the target and shared union policies.
	f.groups["/custodians/a"] = "replacement-id"
	if changed, err := r.configureCustodians(ctx, f, a, "grp-3"); err != nil || !changed {
		t.Fatalf("recreate: %v %v", changed, err)
	}
	if !slices.Contains(f.fgapPolicyObjects[custodianDirectoryPolicy].Groups, kcapi.GroupPolicyMember{ID: "replacement-id"}) {
		t.Fatal("shared directory retained stale custodian UUID")
	}
	a.Spec.Custodians = nil
	if _, err := r.configureCustodians(ctx, f, a, "grp-3"); err != nil {
		t.Fatal(err)
	}
	if len(f.fgapPermissionObjects[custodianGroupsPermission].Resources) != 1 || len(f.fgapPolicyObjects[custodianDirectoryPolicy].Groups) != 1 {
		t.Fatal("removing one target damaged another target's shared grants")
	}
	if _, err := r.pruneManagedCustodians(ctx, f, b); err != nil {
		t.Fatal(err)
	}
	if len(f.fgapPermissionObjects) != 0 || len(f.fgapPolicyObjects) != 0 || len(b.Status.ManagedCustodians) != 0 {
		t.Fatalf("last release left shared grants: %v %v", f.fgapPermissionObjects, f.fgapPolicyObjects)
	}
}

func TestCustodianLegacyUpgrade(t *testing.T) {
	ctx := context.Background()
	r := &GroupReconciler{}
	f := newFakeClient("custodians", "target")
	f.seedClient(adminPermissionsClientID, "permissions-client")
	oldPolicy := "holos:custodian:target:custodians"
	oldPermission := "holos:custodian-perm:target:custodians"
	_, _, err := f.EnsureGroupPolicy(ctx, "permissions-client", kcapi.GroupPolicy{Name: oldPolicy, Groups: []kcapi.GroupPolicyMember{{ID: "grp-1"}}})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = f.EnsureScopePermission(ctx, "permissions-client", kcapi.ScopePermission{Name: oldPermission, ResourceType: "Groups", Resources: []string{"grp-2"}, Scopes: []string{kcapi.ScopeManageMembers, kcapi.ScopeManageMembership}, Policies: []string{"pol-" + oldPolicy}})
	if err != nil {
		t.Fatal(err)
	}
	g := &keycloakv1alpha1.Group{Spec: keycloakv1alpha1.GroupSpec{Path: "target", Custodians: []keycloakv1alpha1.CustodianReference{{Path: "custodians"}}}, Status: keycloakv1alpha1.GroupStatus{ManagedCustodians: []string{"custodians|perm-" + oldPermission + "|pol-" + oldPolicy}}}
	if changed, err := r.configureCustodians(ctx, f, g, "grp-2"); err != nil || !changed {
		t.Fatalf("upgrade: %v %v", changed, err)
	}
	if _, ok := f.fgapPolicyObjects[oldPolicy]; ok {
		t.Fatal("legacy policy retained")
	}
	if _, ok := f.fgapPermissionObjects[oldPermission]; ok {
		t.Fatal("legacy overprivileged permission retained")
	}
	if len(g.Status.ManagedCustodians) != 1 || !strings.Contains(g.Status.ManagedCustodians[0], custodianTargetPermissionPrefix) {
		t.Fatalf("legacy status not upgraded: %v", g.Status.ManagedCustodians)
	}
}

func TestCustodianPartialFailureRemainsPrunable(t *testing.T) {
	for _, failure := range []string{custodianTargetPermissionPrefix + "target", custodianUsersPermission} {
		t.Run(failure, func(t *testing.T) {
			ctx := context.Background()
			r := &GroupReconciler{}
			f := newFakeClient("custodians", "target")
			f.seedClient(adminPermissionsClientID, "permissions-client")
			g := &keycloakv1alpha1.Group{Spec: keycloakv1alpha1.GroupSpec{Path: "target", Custodians: []keycloakv1alpha1.CustodianReference{{Path: "custodians"}}}}
			f.fgapPermissionErrorFor = failure
			changed, err := r.configureCustodians(ctx, f, g, "grp-2")
			if !changed || err == nil || len(g.Status.ManagedCustodians) != 1 {
				t.Fatalf("partial creation untracked: %v %v %v", changed, err, g.Status.ManagedCustodians)
			}
			g.Spec.Custodians = nil
			if _, err := r.configureCustodians(ctx, f, g, "grp-2"); err != nil {
				t.Fatal(err)
			}
			if len(f.fgapPolicyObjects) != 0 || len(f.fgapPermissionObjects) != 0 {
				t.Fatal("partial grant not pruned")
			}
		})
	}
}

func TestCustodianFailurePersistsMutationStatus(t *testing.T) {
	if shared == nil {
		t.Skip("envtest required")
	}
	ctx := context.Background()
	const ns = "custodian-partial-status"
	makeNamespace(t, ctx, ns)
	createIgnoreExists(t, ctx, newCredentialSecret(ns, keycloakv1alpha1.DefaultCredentialsSecretName))
	readyInstance(t, ctx, ns, "kc")
	g := &keycloakv1alpha1.Group{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "owner"}, Spec: keycloakv1alpha1.GroupSpec{Path: "target", InstanceRef: keycloakv1alpha1.InstanceReference{Name: "kc"}, Custodians: []keycloakv1alpha1.CustodianReference{{Path: "custodians"}}}}
	createIgnoreExists(t, ctx, g)
	f := newFakeClient("custodians")
	f.seedClient(adminPermissionsClientID, "permissions-client")
	r, _ := newGroupReconciler(f, ns)
	key := client.ObjectKeyFromObject(g)
	for range 2 {
		if _, err := reconcileGroup(ctx, r, key); err != nil {
			t.Fatal(err)
		}
	}
	original := getGroup(t, ctx, key)
	targetName := custodianTargetPermissionPrefix + "target"
	usersName := custodianUsersPermission
	// Upgrade succeeds before a user permission creation fails. Repeat exactly
	// the same failure with a second repair while Ready is already False.
	for attempt := 0; attempt < 2; attempt++ {
		target := f.fgapPermissionObjects[targetName]
		target.Scopes = []string{kcapi.ScopeManageMembers}
		f.fgapPermissionObjects[targetName] = target
		delete(f.fgapPermissionObjects, usersName)
		f.fgapPermissions = slicesDelete(f.fgapPermissions, usersName)
		f.fgapPermissionErrorFor = usersName
		stale := getGroup(t, ctx, key)
		oldTime := metav1.NewTime(time.Now().Add(-time.Hour))
		stale.Status.LastMutatedTime = &oldTime
		if err := shared.k8sClient.Status().Update(ctx, stale); err != nil {
			t.Fatal(err)
		}
		if _, err := reconcileGroup(ctx, r, key); err == nil {
			t.Fatal("expected user permission failure")
		}
		got := getGroup(t, ctx, key)
		if got.Status.LastMutatedTime == nil || !got.Status.LastMutatedTime.After(oldTime.Time) || got.Status.LastDriftTime == nil || len(got.Status.ManagedCustodians) == 0 {
			t.Fatalf("attempt %d lost mutation: %+v", attempt, got.Status)
		}
		if !original.Status.LastValidatedTime.Equal(got.Status.LastValidatedTime) {
			t.Fatal("failed reconcile advanced validation")
		}
	}
	// Restore, then fail finalization after deleting Users permission but before
	// target permission deletion. The finalizer remains and mutation is persisted.
	f.fgapPermissionErrorFor = ""
	if _, err := reconcileGroup(ctx, r, key); err != nil {
		t.Fatal(err)
	}
	got := getGroup(t, ctx, key)
	oldTime := metav1.NewTime(time.Now().Add(-time.Hour))
	got.Status.LastMutatedTime = &oldTime
	if err := shared.k8sClient.Status().Update(ctx, got); err != nil {
		t.Fatal(err)
	}
	if err := shared.k8sClient.Delete(ctx, got); err != nil {
		t.Fatal(err)
	}
	f.fgapDeleteErrorFor = "perm-" + custodianGroupsPermission
	if _, err := reconcileGroup(ctx, r, key); err == nil {
		t.Fatal("expected target permission delete failure")
	}
	got = getGroup(t, ctx, key)
	if got.Status.LastMutatedTime == nil || !got.Status.LastMutatedTime.After(oldTime.Time) || len(got.Finalizers) == 0 {
		t.Fatalf("finalizer lost partial mutation: %+v", got.Status)
	}
	if _, exists := f.fgapPermissionObjects[usersName]; exists {
		t.Fatal("user permission was not deleted before failure")
	}
	f.fgapDeleteErrorFor = ""
	if _, err := reconcileGroup(ctx, r, key); err != nil {
		t.Fatal(err)
	}
}
