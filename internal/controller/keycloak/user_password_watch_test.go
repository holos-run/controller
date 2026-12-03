package keycloak

import (
	"context"
	"sort"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	keycloakv1alpha1 "go.holos.run/controller/api/keycloak/v1alpha1"
)

func secretMeta(namespace, name string, labeled bool) *metav1.PartialObjectMetadata {
	m := &metav1.PartialObjectMetadata{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name}}
	if labeled {
		m.Labels = map[string]string{keycloakv1alpha1.UserPasswordSecretLabel: "true"}
	}
	return m
}

func TestUsersForPasswordSecret(t *testing.T) {
	user := func(namespace, name string, ref *keycloakv1alpha1.PasswordSecretReference) *keycloakv1alpha1.User {
		return &keycloakv1alpha1.User{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
			Spec:       keycloakv1alpha1.UserSpec{Email: name + "@example.test", PasswordSecretRef: ref},
		}
	}
	s := scheme.Scheme
	if err := keycloakv1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(
		user("team-a", "same", &keycloakv1alpha1.PasswordSecretReference{Name: "pw"}),
		user("team-a", "same-explicit", &keycloakv1alpha1.PasswordSecretReference{Name: "pw", Namespace: "team-a"}),
		user("team-b", "cross", &keycloakv1alpha1.PasswordSecretReference{Name: "pw", Namespace: "team-a"}),
		user("team-b", "other-ns-same-name", &keycloakv1alpha1.PasswordSecretReference{Name: "pw"}),
		user("team-a", "other-name", &keycloakv1alpha1.PasswordSecretReference{Name: "other"}),
		user("team-a", "no-password", nil),
	).Build()
	r := &UserReconciler{Client: c}

	keys := func(reqs []ctrl.Request) []string {
		var out []string
		for _, q := range reqs {
			out = append(out, q.Namespace+"/"+q.Name)
		}
		sort.Strings(out)
		return out
	}
	equal := func(a, b []string) bool {
		if len(a) != len(b) {
			return false
		}
		for i := range a {
			if a[i] != b[i] {
				return false
			}
		}
		return true
	}

	ctx := context.Background()
	got := keys(r.usersForPasswordSecret(ctx, secretMeta("team-a", "pw", true)))
	want := []string{"team-a/same", "team-a/same-explicit", "team-b/cross"}
	if !equal(got, want) {
		t.Errorf("labeled Secret team-a/pw maps to %v, want %v", got, want)
	}
	if got := keys(r.usersForPasswordSecret(ctx, secretMeta("team-b", "pw", true))); !equal(got, []string{"team-b/other-ns-same-name"}) {
		t.Errorf("labeled Secret team-b/pw maps to %v, want only the User that names no namespace in team-b", got)
	}
	if got := r.usersForPasswordSecret(ctx, secretMeta("team-a", "pw", false)); len(got) != 0 {
		t.Errorf("unlabeled Secret maps to %v, want nothing", got)
	}
	if got := r.usersForPasswordSecret(ctx, secretMeta("team-a", "unreferenced", true)); len(got) != 0 {
		t.Errorf("unreferenced Secret maps to %v, want nothing", got)
	}
}

// TestUserPasswordSecretWatch runs the controller under a manager and shows a
// rotated labeled Secret is applied without a User change or a resync, while
// an unlabeled Secret is not watched and an unchanged password stays a no-op.
func TestUserPasswordSecretWatch(t *testing.T) {
	if shared == nil {
		t.Skip("envtest not provisioned")
	}
	ctx, cancel := context.WithCancel(context.Background())
	const ns = "kc-user-pw-watch"
	makeNamespace(t, ctx, ns)
	createIgnoreExists(t, ctx, newCredentialSecret(ns, keycloakv1alpha1.DefaultCredentialsSecretName))
	readyInstance(t, ctx, ns, "kc")

	labeled := newPasswordSecret(ns, "labeled-password", "", placeholderPassword)
	labeled.Labels = map[string]string{keycloakv1alpha1.UserPasswordSecretLabel: "true"}
	createIgnoreExists(t, ctx, labeled)
	createIgnoreExists(t, ctx, newPasswordSecret(ns, "plain-password", "", placeholderPassword))
	labeledKey := createPasswordUser(t, ctx, ns, "watched", &keycloakv1alpha1.PasswordSecretReference{Name: "labeled-password"}, false)
	plainKey := createPasswordUser(t, ctx, ns, "unwatched", &keycloakv1alpha1.PasswordSecretReference{Name: "plain-password"}, false)

	mgr, err := ctrl.NewManager(shared.cfg, ctrl.Options{
		Scheme:  scheme.Scheme,
		Metrics: metricsserver.Options{BindAddress: "0"},
		Cache:   cache.Options{DefaultNamespaces: map[string]cache.Config{ns: {}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	fakeKC := newFakeClient()
	r, _ := newUserReconciler(fakeKC, ns)
	r.Client = mgr.GetClient()
	if err := r.SetupWithManager(mgr); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- mgr.Start(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("manager: %v", err)
		}
	})

	passwordOf := func(key client.ObjectKey) string {
		id := getUser(t, ctx, key).Status.UserID
		if id == "" {
			return ""
		}
		pw, _ := fakeKC.password(id)
		return pw.value
	}
	eventually := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for !cond() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	setSecret := func(name string, mutate func(*corev1.Secret)) {
		t.Helper()
		s := &corev1.Secret{}
		if err := shared.k8sClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, s); err != nil {
			t.Fatal(err)
		}
		mutate(s)
		if err := shared.k8sClient.Update(ctx, s); err != nil {
			t.Fatal(err)
		}
	}

	eventually("initial passwords", func() bool {
		return passwordOf(labeledKey) == placeholderPassword && passwordOf(plainKey) == placeholderPassword
	})
	calls := fakeKC.setPasswordCalls()

	// A change that leaves the password alone re-reconciles the User but sets
	// nothing: the digest still matches.
	setSecret("labeled-password", func(s *corev1.Secret) { s.Annotations = map[string]string{"example.test/touched": "1"} })
	time.Sleep(2 * time.Second)
	if n := fakeKC.setPasswordCalls(); n != calls {
		t.Errorf("SetUserPassword calls = %d after a metadata-only change, want %d", n, calls)
	}

	// An unlabeled Secret's rotation is not seen before a resync.
	setSecret("plain-password", func(s *corev1.Secret) { s.Data[corev1.BasicAuthPasswordKey] = []byte(placeholderPasswordRotated) })
	time.Sleep(2 * time.Second)
	if got := passwordOf(plainKey); got != placeholderPassword {
		t.Errorf("unlabeled Secret rotation applied without a resync: password = %q", got)
	}

	// A labeled Secret's rotation is applied promptly.
	setSecret("labeled-password", func(s *corev1.Secret) { s.Data[corev1.BasicAuthPasswordKey] = []byte(placeholderPasswordRotated) })
	eventually("the rotated password", func() bool { return passwordOf(labeledKey) == placeholderPasswordRotated })
	if n := fakeKC.setPasswordCalls(); n != calls+1 {
		t.Errorf("SetUserPassword calls = %d, want %d: only the labeled rotation applies", n, calls+1)
	}
	assertNoPasswordInStatus(t, getUser(t, ctx, labeledKey), placeholderPassword, placeholderPasswordRotated)
}
