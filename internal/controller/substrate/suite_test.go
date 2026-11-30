package substrate

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	substratev1alpha1 "go.holos.run/controller/api/substrate/v1alpha1"
)

// servedNamespace is the one namespace the reconciler under test serves.
const servedNamespace = "ate-system"

// k8sClient is the envtest client, nil when KUBEBUILDER_ASSETS is unset.
var k8sClient client.Client

// TestMain stands up one envtest control plane for the package, with the
// generated CRDs installed, and the served namespace. Without
// KUBEBUILDER_ASSETS the package is skipped: run it with make test.
func TestMain(m *testing.M) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		os.Exit(0)
	}
	env := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "..", "config", "crd", "holos-controller", "bases")},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := env.Start()
	if err != nil {
		panic("starting envtest: " + err.Error())
	}
	if err := substratev1alpha1.AddToScheme(scheme.Scheme); err != nil {
		panic("adding substrate scheme: " + err.Error())
	}
	k8sClient, err = client.New(cfg, client.Options{Scheme: scheme.Scheme})
	if err != nil {
		panic("building client: " + err.Error())
	}
	for _, ns := range []string{servedNamespace, "elsewhere"} {
		if err := k8sClient.Create(context.Background(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}); err != nil {
			panic("creating namespace: " + err.Error())
		}
	}
	code := m.Run()
	if err := env.Stop(); err != nil {
		panic("stopping envtest: " + err.Error())
	}
	os.Exit(code)
}

// newReconciler returns a reconciler against fake, with a recorder.
func newReconciler(t *testing.T, fake *fakeSubstrate, tokens *fakeTokens) (*AtespaceReconciler, *record.FakeRecorder) {
	t.Helper()
	recorder := record.NewFakeRecorder(64)
	return &AtespaceReconciler{
		Client:    k8sClient,
		Recorder:  recorder,
		Namespace: servedNamespace,
		Tokens:    tokens,
		Connect:   fake.serve(t),
	}, recorder
}

func reconcileOnce(t *testing.T, r *AtespaceReconciler, obj *substratev1alpha1.Atespace) (ctrl.Result, error) {
	t.Helper()
	return r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(obj)})
}
