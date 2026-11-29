package quay

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	k8sptr "k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	quayv1alpha1 "go.holos.run/controller/api/quay/v1alpha1"
	securityv1alpha1 "go.holos.run/controller/api/security/v1alpha1"
)

const (
	testRobotName   = "pusher"
	testRobotSecret = "quay-push"
	testRegistry    = "quay.example.test" // host of newCredentialSecret's url
)

// robotFixture is one Organization with spec.robot whose Secret lives in a
// second namespace, plus the fake Quay and reconciler driving it.
type robotFixture struct {
	orgNS    string
	targetNS string
	key      client.ObjectKey
	fake     *fakeOrgClient
	r        *OrganizationReconciler
}

func newRobotFixture(ctx context.Context, t *testing.T, orgName string) *robotFixture {
	t.Helper()
	orgNS := makeNamespace(ctx, t)
	targetNS := makeNamespace(ctx, t)
	if err := shared.k8sClient.Create(ctx, newCredentialSecret(orgNS, "holos-controller-quay-creds")); err != nil {
		t.Fatalf("creating credential secret: %v", err)
	}
	org := &quayv1alpha1.Organization{
		ObjectMeta: metav1.ObjectMeta{Namespace: orgNS, Name: orgName},
		Spec: quayv1alpha1.OrganizationSpec{
			Name:  orgName,
			Email: orgName + "@example.test",
			Robot: &quayv1alpha1.Robot{
				Name:      testRobotName,
				Role:      quayv1alpha1.RepositoryRoleWrite,
				SecretRef: quayv1alpha1.RobotSecretReference{Namespace: targetNS, Name: testRobotSecret},
			},
		},
	}
	if err := shared.k8sClient.Create(ctx, org); err != nil {
		t.Fatalf("creating Organization: %v", err)
	}
	fake := newFakeOrgClient()
	r, _ := newReconciler(fake, orgNS)
	return &robotFixture{orgNS: orgNS, targetNS: targetNS, key: client.ObjectKeyFromObject(org), fake: fake, r: r}
}

// grant creates a ReferenceGrant in the target namespace from the
// Organization's namespace to Secrets; secretName nil leaves the to entry
// without a name.
func (f *robotFixture) grant(ctx context.Context, t *testing.T, secretName *string) *securityv1alpha1.ReferenceGrant {
	t.Helper()
	g := &securityv1alpha1.ReferenceGrant{
		ObjectMeta: metav1.ObjectMeta{Namespace: f.targetNS, GenerateName: "robot-"},
		Spec: securityv1alpha1.ReferenceGrantSpec{
			From: []securityv1alpha1.ReferenceGrantFrom{{Group: quayv1alpha1.GroupVersion.Group, Kind: "Organization", Namespace: f.orgNS}},
			To:   []securityv1alpha1.ReferenceGrantTo{{Group: "", Kind: "Secret", Name: secretName}},
		},
	}
	if err := shared.k8sClient.Create(ctx, g); err != nil {
		t.Fatalf("creating ReferenceGrant: %v", err)
	}
	return g
}

func (f *robotFixture) username() string { return f.key.Name + "+" + testRobotName }

func (f *robotFixture) secretKey() types.NamespacedName {
	return types.NamespacedName{Namespace: f.targetNS, Name: testRobotSecret}
}

// secret returns the robot Secret, or nil when it does not exist.
func (f *robotFixture) secret(ctx context.Context, t *testing.T) *corev1.Secret {
	t.Helper()
	s := &corev1.Secret{}
	err := shared.k8sClient.Get(ctx, f.secretKey(), s)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("getting robot Secret: %v", err)
	}
	return s
}

func (f *robotFixture) reconcileStable(ctx context.Context, t *testing.T) (ctrl.Result, error) {
	t.Helper()
	var res ctrl.Result
	var err error
	for i := 0; i < 5; i++ {
		res, err = reconcile(ctx, f.r, f.key)
		if err != nil || res.RequeueAfter != requeueImmediately {
			return res, err
		}
	}
	return res, err
}

func (f *robotFixture) mustReconcile(ctx context.Context, t *testing.T) ctrl.Result {
	t.Helper()
	res, err := f.reconcileStable(ctx, t)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	return res
}

func assertRobotCondition(t *testing.T, org *quayv1alpha1.Organization, status metav1.ConditionStatus, reason string) {
	t.Helper()
	if got := conditionStatus(org, quayv1alpha1.ConditionRobotReady); got != status {
		t.Errorf("RobotReady = %q, want %q (message %q)", got, status, conditionMessage(org, quayv1alpha1.ConditionRobotReady))
	}
	if got := conditionReason(org, quayv1alpha1.ConditionRobotReady); got != reason {
		t.Errorf("RobotReady reason = %q, want %q", got, reason)
	}
}

// assertSecretToken checks the Secret's type, keys, Docker config and token.
func assertSecretToken(t *testing.T, s *corev1.Secret, username, token string) {
	t.Helper()
	if s == nil {
		t.Fatal("robot Secret does not exist")
	}
	if s.Type != corev1.SecretTypeDockerConfigJson {
		t.Errorf("Secret type = %q, want %q", s.Type, corev1.SecretTypeDockerConfigJson)
	}
	if got := string(s.Data["username"]); got != username {
		t.Errorf("username = %q, want %q", got, username)
	}
	if got := string(s.Data["token"]); got != token {
		t.Errorf("token = %q, want %q", got, token)
	}
	if got := string(s.Data["registry"]); got != testRegistry {
		t.Errorf("registry = %q, want %q", got, testRegistry)
	}
	var cfg dockerConfigJSON
	if err := json.Unmarshal(s.Data[corev1.DockerConfigJsonKey], &cfg); err != nil {
		t.Fatalf("decoding .dockerconfigjson: %v", err)
	}
	entry, ok := cfg.Auths[testRegistry]
	if !ok || len(cfg.Auths) != 1 {
		t.Fatalf(".dockerconfigjson auths = %v, want one entry for %s", cfg.Auths, testRegistry)
	}
	wantAuth := base64.StdEncoding.EncodeToString([]byte(username + ":" + token))
	if entry.Username != username || entry.Password != token || entry.Auth != wantAuth {
		t.Errorf(".dockerconfigjson entry = {%q, <password>, %q}, want username %q and matching auth", entry.Username, entry.Auth, username)
	}
}

func TestRobotDeliveredWithNamedGrant(t *testing.T) {
	ctx := t.Context()
	f := newRobotFixture(ctx, t, "robotacme")
	f.fake.seedRepo("robotacme", "app1")
	f.fake.seedRepo("robotacme", "app2")
	f.grant(ctx, t, k8sptr.To(testRobotSecret))

	f.mustReconcile(ctx, t)

	robot, ok := f.fake.robot("robotacme", testRobotName)
	if !ok {
		t.Fatalf("robot was not created; calls %v", f.fake.calls)
	}
	org := getOrg(ctx, t, f.key)
	if robot.Description != robotMarker(org) {
		t.Errorf("robot description = %q, want marker %q", robot.Description, robotMarker(org))
	}
	if _, ok := f.fake.markers["robotacme"]; !ok {
		t.Error("ownership-marker robot missing: the spec.robot robot must be separate from it")
	}
	for _, repo := range []string{"app1", "app2"} {
		if got := f.fake.repoPermission("robotacme", repo, f.username()); got != "write" {
			t.Errorf("robot role on %s = %q, want write", repo, got)
		}
	}
	protos := f.fake.userPrototypes("robotacme", f.username())
	if len(protos) != 1 || protos[0].Role != "write" {
		t.Errorf("robot default permissions = %+v, want one write", protos)
	}

	s := f.secret(ctx, t)
	assertSecretToken(t, s, f.username(), robot.Token)
	if got := s.Annotations[robotOwnerAnnotation]; got != org.Namespace+"/"+org.Name+"/"+string(org.UID) {
		t.Errorf("owner annotation = %q", got)
	}
	if len(s.OwnerReferences) != 0 {
		t.Errorf("cross-namespace Secret has owner references %v", s.OwnerReferences)
	}

	assertRobotCondition(t, org, metav1.ConditionTrue, quayv1alpha1.ReasonRobotReady)
	if got := conditionStatus(org, quayv1alpha1.ConditionReady); got != metav1.ConditionTrue {
		t.Errorf("Ready = %q, want True", got)
	}
	if org.Status.Robot == nil || org.Status.Robot.Name != f.username() || org.Status.Robot.SecretRef.Namespace != f.targetNS {
		t.Errorf("status.robot = %+v", org.Status.Robot)
	}
	if strings.Contains(conditionMessage(org, quayv1alpha1.ConditionRobotReady), robot.Token) {
		t.Error("condition message contains the robot token")
	}

	// A steady reconcile changes nothing in Quay.
	before := len(f.fake.calls)
	f.mustReconcile(ctx, t)
	for _, c := range f.fake.calls[before:] {
		if strings.HasPrefix(c, "SetRepoPerm:") || strings.HasPrefix(c, "CreateUserPrototype:") || strings.HasPrefix(c, "CreatePushRobot:") {
			t.Errorf("steady reconcile mutated Quay: %s", c)
		}
	}

	// A repository created later is granted too.
	f.fake.seedRepo("robotacme", "app3")
	f.mustReconcile(ctx, t)
	if got := f.fake.repoPermission("robotacme", "app3", f.username()); got != "write" {
		t.Errorf("robot role on app3 = %q, want write", got)
	}
}

func TestRobotMissingGrantSetsConditionFalse(t *testing.T) {
	ctx := t.Context()
	f := newRobotFixture(ctx, t, "nogrant")

	res := f.mustReconcile(ctx, t)
	if res.RequeueAfter != requeueDependency {
		t.Errorf("RequeueAfter = %v, want %v", res.RequeueAfter, requeueDependency)
	}
	org := getOrg(ctx, t, f.key)
	assertRobotCondition(t, org, metav1.ConditionFalse, quayv1alpha1.ReasonRobotSecretNotGranted)
	if got := conditionStatus(org, quayv1alpha1.ConditionReady); got != metav1.ConditionFalse {
		t.Errorf("Ready = %q, want False", got)
	}
	msg := conditionMessage(org, quayv1alpha1.ConditionRobotReady)
	for _, want := range []string{"ReferenceGrant", "namespace " + f.targetNS, "kind: Organization", "namespace: " + f.orgNS, "kind: Secret, name: " + testRobotSecret} {
		if !strings.Contains(msg, want) {
			t.Errorf("condition message %q does not name %q", msg, want)
		}
	}
	if f.secret(ctx, t) != nil {
		t.Error("Secret written without a grant")
	}
	if _, ok := f.fake.robot("nogrant", testRobotName); ok {
		t.Error("robot created although its credential cannot be delivered")
	}
}

func TestRobotNamelessGrantDoesNotAuthorizeWrite(t *testing.T) {
	ctx := t.Context()
	f := newRobotFixture(ctx, t, "nameless")
	f.grant(ctx, t, nil) // to {group: "", kind: Secret} without a name

	f.mustReconcile(ctx, t)
	org := getOrg(ctx, t, f.key)
	assertRobotCondition(t, org, metav1.ConditionFalse, quayv1alpha1.ReasonRobotSecretNotGranted)
	if f.secret(ctx, t) != nil {
		t.Error("a grant without a Secret name authorized the write")
	}
}

func TestRobotGrantForOtherSecretDoesNotAuthorizeWrite(t *testing.T) {
	ctx := t.Context()
	f := newRobotFixture(ctx, t, "othername")
	f.grant(ctx, t, k8sptr.To("some-other-secret"))

	f.mustReconcile(ctx, t)
	org := getOrg(ctx, t, f.key)
	assertRobotCondition(t, org, metav1.ConditionFalse, quayv1alpha1.ReasonRobotSecretNotGranted)
	if f.secret(ctx, t) != nil {
		t.Error("a grant naming another Secret authorized the write")
	}
}

func TestRobotWithdrawnGrantDeletesSecret(t *testing.T) {
	ctx := t.Context()
	f := newRobotFixture(ctx, t, "withdrawn")
	g := f.grant(ctx, t, k8sptr.To(testRobotSecret))
	f.mustReconcile(ctx, t)
	if f.secret(ctx, t) == nil {
		t.Fatal("Secret not delivered while granted")
	}

	// The grant watch maps the grant to this Organization.
	reqs := f.r.organizationsForReferenceGrant(ctx, g)
	if len(reqs) != 1 || reqs[0].NamespacedName != f.key {
		t.Errorf("ReferenceGrant maps to %v, want [%v]", reqs, f.key)
	}

	if err := shared.k8sClient.Delete(ctx, g); err != nil {
		t.Fatalf("deleting ReferenceGrant: %v", err)
	}
	res := f.mustReconcile(ctx, t)
	if res.RequeueAfter != requeueDependency {
		t.Errorf("RequeueAfter = %v, want %v", res.RequeueAfter, requeueDependency)
	}
	if f.secret(ctx, t) != nil {
		t.Error("Secret still present after the grant was withdrawn")
	}
	org := getOrg(ctx, t, f.key)
	assertRobotCondition(t, org, metav1.ConditionFalse, quayv1alpha1.ReasonRobotSecretNotGranted)
}

func TestRobotRefusesForeignSecret(t *testing.T) {
	cases := map[string]map[string]string{
		"no annotation":   nil,
		"other UID":       {robotOwnerAnnotation: ""}, // filled in below
		"other namespace": {robotOwnerAnnotation: "elsewhere/foreignorg/00000000-0000-0000-0000-000000000000"},
	}
	for name, annotations := range cases {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			f := newRobotFixture(ctx, t, "foreign")
			g := f.grant(ctx, t, k8sptr.To(testRobotSecret))
			if name == "other UID" {
				annotations = map[string]string{robotOwnerAnnotation: f.orgNS + "/" + f.key.Name + "/00000000-0000-0000-0000-000000000000"}
			}
			foreign := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Namespace: f.targetNS, Name: testRobotSecret, Annotations: annotations},
				Data:       map[string][]byte{"keep": []byte("placeholder")},
			}
			if err := shared.k8sClient.Create(ctx, foreign); err != nil {
				t.Fatalf("creating foreign Secret: %v", err)
			}

			f.mustReconcile(ctx, t)
			org := getOrg(ctx, t, f.key)
			assertRobotCondition(t, org, metav1.ConditionFalse, quayv1alpha1.ReasonRobotSecretConflict)
			s := f.secret(ctx, t)
			if s == nil || string(s.Data["keep"]) != "placeholder" || s.Type != corev1.SecretTypeOpaque {
				t.Errorf("foreign Secret was changed: %+v", s)
			}

			// Withdrawing the grant must not delete a Secret this Organization
			// does not own either.
			if err := shared.k8sClient.Delete(ctx, g); err != nil {
				t.Fatalf("deleting ReferenceGrant: %v", err)
			}
			f.mustReconcile(ctx, t)
			if f.secret(ctx, t) == nil {
				t.Error("foreign Secret deleted on grant withdrawal")
			}
		})
	}
}

func TestRobotTamperedSecretIsNotOverwritten(t *testing.T) {
	ctx := t.Context()
	f := newRobotFixture(ctx, t, "tampered")
	f.grant(ctx, t, k8sptr.To(testRobotSecret))
	f.mustReconcile(ctx, t)

	// Rewrite the ownership annotation to another Organization's UID.
	s := f.secret(ctx, t)
	s.Annotations[robotOwnerAnnotation] = f.orgNS + "/" + f.key.Name + "/11111111-1111-1111-1111-111111111111"
	s.Data["token"] = []byte("placeholder-tampered")
	if err := shared.k8sClient.Update(ctx, s); err != nil {
		t.Fatalf("tampering with Secret: %v", err)
	}
	// The Secret watch maps it back to this Organization by spec.robot.
	if reqs := f.r.organizationsForRobotSecret(ctx, s); len(reqs) != 1 || reqs[0].NamespacedName != f.key {
		t.Errorf("Secret maps to %v, want [%v]", reqs, f.key)
	}

	f.fake.regenerateRobotToken("tampered", testRobotName)
	f.mustReconcile(ctx, t)
	got := f.secret(ctx, t)
	if string(got.Data["token"]) != "placeholder-tampered" {
		t.Error("controller overwrote a Secret whose ownership annotation no longer names it")
	}
	assertRobotCondition(t, getOrg(ctx, t, f.key), metav1.ConditionFalse, quayv1alpha1.ReasonRobotSecretConflict)
}

func TestRobotTokenRotationUpdatesSecret(t *testing.T) {
	ctx := t.Context()
	f := newRobotFixture(ctx, t, "rotate")
	f.grant(ctx, t, k8sptr.To(testRobotSecret))
	f.mustReconcile(ctx, t)
	first, _ := f.fake.robot("rotate", testRobotName)
	assertSecretToken(t, f.secret(ctx, t), f.username(), first.Token)

	// Regenerated token in Quay.
	regenerated := f.fake.regenerateRobotToken("rotate", testRobotName)
	f.mustReconcile(ctx, t)
	assertSecretToken(t, f.secret(ctx, t), f.username(), regenerated)

	// Robot deleted out of band: it is made again and the Secret follows.
	f.fake.deleteRobotOutOfBand("rotate", testRobotName)
	f.mustReconcile(ctx, t)
	remade, ok := f.fake.robot("rotate", testRobotName)
	if !ok || remade.Token == regenerated {
		t.Fatalf("robot not made again with a new token: %+v", remade)
	}
	assertSecretToken(t, f.secret(ctx, t), f.username(), remade.Token)

	// A deleted Secret is written again.
	if err := shared.k8sClient.Delete(ctx, f.secret(ctx, t)); err != nil {
		t.Fatalf("deleting Secret: %v", err)
	}
	f.mustReconcile(ctx, t)
	assertSecretToken(t, f.secret(ctx, t), f.username(), remade.Token)
}

func TestRobotForeignQuayRobotIsConflict(t *testing.T) {
	ctx := t.Context()
	f := newRobotFixture(ctx, t, "robotclash")
	f.grant(ctx, t, k8sptr.To(testRobotSecret))
	f.fake.existing["robotclash"] = true
	f.fake.seedRobot("robotclash", testRobotName, "made by hand", "placeholder-foreign")
	// Make the org ours so the reconcile reaches the robot.
	org := getOrg(ctx, t, f.key)
	f.fake.markers["robotclash"] = organizationOwnerToken(org, true)

	f.mustReconcile(ctx, t)
	org = getOrg(ctx, t, f.key)
	assertRobotCondition(t, org, metav1.ConditionFalse, quayv1alpha1.ReasonRobotConflict)
	if f.secret(ctx, t) != nil {
		t.Error("a hand-made robot's token was delivered")
	}
	if r, _ := f.fake.robot("robotclash", testRobotName); r.Description != "made by hand" {
		t.Error("hand-made robot was changed")
	}
}

func TestRobotFinalizerDeletesSecretAndRobot(t *testing.T) {
	ctx := t.Context()
	f := newRobotFixture(ctx, t, "robotgone")
	f.grant(ctx, t, k8sptr.To(testRobotSecret))
	org := getOrg(ctx, t, f.key)
	// Orphan keeps the org in Quay, which shows the robot is deleted on its own.
	org.Spec.DeletionPolicy = quayv1alpha1.DeletionPolicyOrphan
	if err := shared.k8sClient.Update(ctx, org); err != nil {
		t.Fatalf("setting deletionPolicy: %v", err)
	}
	f.mustReconcile(ctx, t)
	if f.secret(ctx, t) == nil {
		t.Fatal("Secret not delivered")
	}

	if err := shared.k8sClient.Delete(ctx, getOrg(ctx, t, f.key)); err != nil {
		t.Fatalf("deleting Organization: %v", err)
	}
	f.mustReconcile(ctx, t)

	if f.secret(ctx, t) != nil {
		t.Error("robot Secret survived the Organization")
	}
	if _, ok := f.fake.robot("robotgone", testRobotName); ok {
		t.Error("robot survived the Organization")
	}
	if protos := f.fake.userPrototypes("robotgone", f.username()); len(protos) != 0 {
		t.Errorf("robot default permissions survived: %+v", protos)
	}
	if !f.fake.orgExists("robotgone") {
		t.Error("Orphan policy deleted the org")
	}
	if err := shared.k8sClient.Get(ctx, f.key, &quayv1alpha1.Organization{}); !apierrors.IsNotFound(err) {
		t.Errorf("Organization not finalized: %v", err)
	}
}

func TestRobotFinalizerLeavesForeignSecret(t *testing.T) {
	ctx := t.Context()
	f := newRobotFixture(ctx, t, "robotkeep")
	foreign := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: f.targetNS, Name: testRobotSecret},
		Data:       map[string][]byte{"keep": []byte("placeholder")},
	}
	if err := shared.k8sClient.Create(ctx, foreign); err != nil {
		t.Fatalf("creating foreign Secret: %v", err)
	}
	f.mustReconcile(ctx, t)
	if err := shared.k8sClient.Delete(ctx, getOrg(ctx, t, f.key)); err != nil {
		t.Fatalf("deleting Organization: %v", err)
	}
	f.mustReconcile(ctx, t)
	if f.secret(ctx, t) == nil {
		t.Error("finalizer deleted a Secret the Organization did not write")
	}
}

func TestRobotSpecChangesCleanUp(t *testing.T) {
	ctx := t.Context()
	f := newRobotFixture(ctx, t, "robotmove")
	f.grant(ctx, t, k8sptr.To(testRobotSecret))
	f.grant(ctx, t, k8sptr.To("quay-push-2"))
	f.mustReconcile(ctx, t)

	// Moving the Secret deletes the old one and writes the new one.
	org := getOrg(ctx, t, f.key)
	org.Spec.Robot.SecretRef.Name = "quay-push-2"
	if err := shared.k8sClient.Update(ctx, org); err != nil {
		t.Fatalf("updating secretRef: %v", err)
	}
	f.mustReconcile(ctx, t)
	if f.secret(ctx, t) != nil {
		t.Error("old Secret survived a secretRef change")
	}
	moved := &corev1.Secret{}
	if err := shared.k8sClient.Get(ctx, types.NamespacedName{Namespace: f.targetNS, Name: "quay-push-2"}, moved); err != nil {
		t.Fatalf("new Secret not written: %v", err)
	}

	// Changing the role updates the repository grants and the default permission.
	f.fake.seedRepo("robotmove", "app")
	org = getOrg(ctx, t, f.key)
	org.Spec.Robot.Role = quayv1alpha1.RepositoryRoleRead
	if err := shared.k8sClient.Update(ctx, org); err != nil {
		t.Fatalf("updating role: %v", err)
	}
	f.mustReconcile(ctx, t)
	if got := f.fake.repoPermission("robotmove", "app", f.username()); got != "read" {
		t.Errorf("robot role on app = %q, want read", got)
	}
	if protos := f.fake.userPrototypes("robotmove", f.username()); len(protos) != 1 || protos[0].Role != "read" {
		t.Errorf("robot default permissions = %+v, want one read", protos)
	}

	// Removing spec.robot deletes the robot and its Secret and the condition.
	org = getOrg(ctx, t, f.key)
	org.Spec.Robot = nil
	if err := shared.k8sClient.Update(ctx, org); err != nil {
		t.Fatalf("removing spec.robot: %v", err)
	}
	f.mustReconcile(ctx, t)
	if err := shared.k8sClient.Get(ctx, types.NamespacedName{Namespace: f.targetNS, Name: "quay-push-2"}, &corev1.Secret{}); !apierrors.IsNotFound(err) {
		t.Errorf("Secret survived removal of spec.robot: %v", err)
	}
	if _, ok := f.fake.robot("robotmove", testRobotName); ok {
		t.Error("robot survived removal of spec.robot")
	}
	org = getOrg(ctx, t, f.key)
	if org.Status.Robot != nil {
		t.Errorf("status.robot = %+v after removal", org.Status.Robot)
	}
	if conditionStatus(org, quayv1alpha1.ConditionRobotReady) != "" {
		t.Error("RobotReady condition kept after spec.robot was removed")
	}
	if got := conditionStatus(org, quayv1alpha1.ConditionReady); got != metav1.ConditionTrue {
		t.Errorf("Ready = %q, want True", got)
	}
}

func TestOrganizationCRDRejectsInvalidRobot(t *testing.T) {
	ctx := t.Context()
	ns := makeNamespace(ctx, t)
	for name, robotName := range map[string]string{
		"marker name":   "holos-owner",
		"uppercase":     "Pusher",
		"leading digit": "1pusher",
	} {
		t.Run(name, func(t *testing.T) {
			org := &quayv1alpha1.Organization{
				ObjectMeta: metav1.ObjectMeta{Namespace: ns, GenerateName: "bad-"},
				Spec: quayv1alpha1.OrganizationSpec{
					Name: "badrobot", Email: "badrobot@example.test",
					Robot: &quayv1alpha1.Robot{
						Name: robotName, Role: quayv1alpha1.RepositoryRoleWrite,
						SecretRef: quayv1alpha1.RobotSecretReference{Namespace: ns, Name: "s"},
					},
				},
			}
			if err := shared.k8sClient.Create(ctx, org); !apierrors.IsInvalid(err) {
				t.Errorf("robot name %q: create error = %v, want Invalid", robotName, err)
			}
		})
	}
}
