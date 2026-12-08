package quay

import (
	"net/http"

	"context"
	"go.holos.run/controller/internal/quay"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	k8sptr "k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	quayv1alpha1 "go.holos.run/controller/api/quay/v1alpha1"
)

const (
	testPushRobot = "pusher"
	testPullRobot = "puller"
)

// newRobotsFixture is a robotFixture whose Organization declares spec.robots
// in place of spec.robot: a push robot delivered as a Docker config and a
// Kargo credential, and a pull robot delivered as a Docker config and an
// Argo CD credential, all in the target namespace.
func newRobotsFixture(ctx context.Context, t *testing.T, orgName string) *robotsFixture {
	t.Helper()
	f := newRobotFixture(ctx, t, orgName)
	org := getOrg(ctx, t, f.key)
	org.Spec.Robot = nil
	org.Spec.Robots = []quayv1alpha1.OrganizationRobot{
		{
			Name: testPushRobot, Role: quayv1alpha1.RepositoryRoleWrite,
			Secrets: []quayv1alpha1.RobotSecret{
				{Namespace: f.targetNS, Name: "push-docker"},
				{Namespace: f.targetNS, Name: "push-kargo", Format: quayv1alpha1.RobotSecretFormatKargo},
			},
		},
		{
			Name: testPullRobot, Role: quayv1alpha1.RepositoryRoleRead,
			Secrets: []quayv1alpha1.RobotSecret{
				{Namespace: f.targetNS, Name: "pull-docker", Format: quayv1alpha1.RobotSecretFormatDockerConfigJSON},
				{Namespace: f.targetNS, Name: "pull-argocd", Format: quayv1alpha1.RobotSecretFormatArgoCD},
			},
		},
	}
	if err := shared.k8sClient.Update(ctx, org); err != nil {
		t.Fatalf("setting spec.robots: %v", err)
	}
	return &robotsFixture{robotFixture: f}
}

type robotsFixture struct{ *robotFixture }

func (f *robotsFixture) grantAll(ctx context.Context, t *testing.T) {
	t.Helper()
	for _, name := range []string{"push-docker", "push-kargo", "pull-docker", "pull-argocd"} {
		f.grant(ctx, t, k8sptr.To(name))
	}
}

func (f *robotsFixture) user(short string) string { return f.key.Name + "+" + short }

func (f *robotsFixture) get(ctx context.Context, t *testing.T, name string) *corev1.Secret {
	t.Helper()
	s := &corev1.Secret{}
	err := shared.k8sClient.Get(ctx, types.NamespacedName{Namespace: f.targetNS, Name: name}, s)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("getting Secret %s: %v", name, err)
	}
	return s
}

func (f *robotsFixture) token(t *testing.T, short string) string {
	t.Helper()
	r, ok := f.fake.robot(f.key.Name, short)
	if !ok {
		t.Fatalf("robot %s does not exist", short)
	}
	return r.Token
}

func assertRobotsCondition(t *testing.T, org *quayv1alpha1.Organization, status metav1.ConditionStatus, reason string) {
	t.Helper()
	if got := conditionStatus(org, quayv1alpha1.ConditionRobotsReady); got != status {
		t.Errorf("RobotsReady = %q, want %q (message %q)", got, status, conditionMessage(org, quayv1alpha1.ConditionRobotsReady))
	}
	if got := conditionReason(org, quayv1alpha1.ConditionRobotsReady); got != reason {
		t.Errorf("RobotsReady reason = %q, want %q", got, reason)
	}
}

func robotsStatus(org *quayv1alpha1.Organization, username string) *quayv1alpha1.OrganizationRobotStatus {
	return robotsStatusFor(org, username)
}

// assertFingerprint checks the Secret's fingerprint annotation and the
// robot's status record against token.
func assertFingerprint(t *testing.T, org *quayv1alpha1.Organization, s *corev1.Secret, username, token string) {
	t.Helper()
	want := tokenFingerprint(token)
	if s == nil {
		t.Fatal("Secret does not exist")
	}
	if got := s.Annotations[tokenFingerprintAnnotation]; got != want {
		t.Errorf("Secret %s fingerprint = %q, want %q", s.Name, got, want)
	}
	if got := s.Annotations[robotNameAnnotation]; got != username {
		t.Errorf("Secret %s robot annotation = %q, want %q", s.Name, got, username)
	}
	st := robotsStatus(org, username)
	if st == nil || st.TokenFingerprint != want {
		t.Errorf("status.robots[%s] = %+v, want fingerprint %q", username, st, want)
	}
}

func TestRobotsDeliverEveryForm(t *testing.T) {
	ctx := t.Context()
	f := newRobotsFixture(ctx, t, "robotsall")
	f.fake.seedRepo("robotsall", "app1")
	f.fake.seedRepo("robotsall", "app2")
	f.grantAll(ctx, t)

	f.mustReconcile(ctx, t)

	org := getOrg(ctx, t, f.key)
	assertRobotsCondition(t, org, metav1.ConditionTrue, quayv1alpha1.ReasonRobotsReady)
	if got := conditionStatus(org, quayv1alpha1.ConditionReady); got != metav1.ConditionTrue {
		t.Errorf("Ready = %q, want True", got)
	}
	if conditionStatus(org, quayv1alpha1.ConditionRobotReady) != "" {
		t.Error("RobotReady set without spec.robot")
	}
	push, pull := f.user(testPushRobot), f.user(testPullRobot)
	for _, repo := range []string{"app1", "app2"} {
		if got := f.fake.repoPermission("robotsall", repo, push); got != "write" {
			t.Errorf("push robot role on %s = %q, want write", repo, got)
		}
		if got := f.fake.repoPermission("robotsall", repo, pull); got != "read" {
			t.Errorf("pull robot role on %s = %q, want read", repo, got)
		}
	}
	if protos := f.fake.userPrototypes("robotsall", push); len(protos) != 1 || protos[0].Role != "write" {
		t.Errorf("push robot default permissions = %+v, want one write", protos)
	}
	if protos := f.fake.userPrototypes("robotsall", pull); len(protos) != 1 || protos[0].Role != "read" {
		t.Errorf("pull robot default permissions = %+v, want one read", protos)
	}
	for _, short := range []string{testPushRobot, testPullRobot} {
		if r, _ := f.fake.robot("robotsall", short); r.Description != robotMarker(org) {
			t.Errorf("robot %s description = %q, want marker", short, r.Description)
		}
	}

	pushToken, pullToken := f.token(t, testPushRobot), f.token(t, testPullRobot)
	if pushToken == pullToken {
		t.Fatal("the push and pull robots share a token")
	}

	pd := f.get(ctx, t, "push-docker")
	assertSecretToken(t, pd, push, pushToken)
	assertFingerprint(t, org, pd, push, pushToken)
	assertSecretToken(t, f.get(ctx, t, "pull-docker"), pull, pullToken)

	kargo := f.get(ctx, t, "push-kargo")
	assertFingerprint(t, org, kargo, push, pushToken)
	if kargo.Type != corev1.SecretTypeOpaque || kargo.Labels[kargoCredTypeLabel] != "image" {
		t.Errorf("Kargo Secret type %q labels %v", kargo.Type, kargo.Labels)
	}
	wantKargo := map[string]string{
		"repoURL":        `^quay\.example\.test/robotsall/`,
		"repoURLIsRegex": "true",
		"username":       push,
		"password":       pushToken,
	}
	assertData(t, kargo, wantKargo)

	argo := f.get(ctx, t, "pull-argocd")
	assertFingerprint(t, org, argo, pull, pullToken)
	if argo.Type != corev1.SecretTypeOpaque || argo.Labels[argoCDSecretTypeLabel] != "repo-creds" {
		t.Errorf("Argo CD Secret type %q labels %v", argo.Type, argo.Labels)
	}
	assertData(t, argo, map[string]string{
		"type":     "oci",
		"url":      "oci://quay.example.test/robotsall/",
		"username": pull,
		"password": pullToken,
	})
	for _, s := range []*corev1.Secret{pd, kargo, argo} {
		if s.Annotations[robotOwnerAnnotation] != robotOwnerValue(org) {
			t.Errorf("Secret %s owner annotation = %q", s.Name, s.Annotations[robotOwnerAnnotation])
		}
	}
	for _, st := range org.Status.Robots {
		for _, sec := range st.Secrets {
			if !sec.Delivered {
				t.Errorf("status.robots[%s] Secret %s not delivered", st.Name, sec.Name)
			}
		}
	}

	// A steady reconcile rewrites nothing and makes no Quay mutation.
	before := pd.ResourceVersion
	mutated := org.Status.LastMutatedTime
	f.mustReconcile(ctx, t)
	if got := f.get(ctx, t, "push-docker").ResourceVersion; got != before {
		t.Error("a steady reconcile rewrote a Secret")
	}
	if org = getOrg(ctx, t, f.key); !org.Status.LastMutatedTime.Equal(mutated) {
		t.Error("a steady reconcile stamped a mutation")
	}
}

func assertData(t *testing.T, s *corev1.Secret, want map[string]string) {
	t.Helper()
	if len(s.Data) != len(want) {
		t.Errorf("Secret %s keys = %d, want %d", s.Name, len(s.Data), len(want))
	}
	for k, v := range want {
		if got := string(s.Data[k]); got != v {
			if k == "password" {
				t.Errorf("Secret %s password does not hold the robot's token", s.Name)
				continue
			}
			t.Errorf("Secret %s %s = %q, want %q", s.Name, k, got, v)
		}
	}
}

func TestRobotsMissingGrantDeliversTheOthers(t *testing.T) {
	ctx := t.Context()
	f := newRobotsFixture(ctx, t, "robotspart")
	for _, name := range []string{"push-docker", "push-kargo", "pull-docker"} {
		f.grant(ctx, t, k8sptr.To(name))
	}

	res, err := f.reconcileStable(ctx, t)
	if err != nil {
		t.Fatalf("a missing grant is not an error: %v", err)
	}
	if res.RequeueAfter != requeueDependency {
		t.Errorf("RequeueAfter = %v, want the dependency backoff", res.RequeueAfter)
	}
	org := getOrg(ctx, t, f.key)
	assertRobotsCondition(t, org, metav1.ConditionFalse, quayv1alpha1.ReasonRobotSecretNotGranted)
	if got := conditionStatus(org, quayv1alpha1.ConditionReady); got != metav1.ConditionFalse {
		t.Errorf("Ready = %q, want False", got)
	}
	if f.get(ctx, t, "pull-argocd") != nil {
		t.Error("an ungranted Secret was written")
	}
	assertSecretToken(t, f.get(ctx, t, "pull-docker"), f.user(testPullRobot), f.token(t, testPullRobot))
	assertSecretToken(t, f.get(ctx, t, "push-docker"), f.user(testPushRobot), f.token(t, testPushRobot))

	f.grant(ctx, t, k8sptr.To("pull-argocd"))
	f.mustReconcile(ctx, t)
	assertRobotsCondition(t, getOrg(ctx, t, f.key), metav1.ConditionTrue, quayv1alpha1.ReasonRobotsReady)
	if f.get(ctx, t, "pull-argocd") == nil {
		t.Error("granted Secret not written")
	}
}

func TestRobotsWithdrawnGrantRegeneratesToken(t *testing.T) {
	ctx := t.Context()
	f := newRobotsFixture(ctx, t, "robotsrevoke")
	f.grant(ctx, t, k8sptr.To("push-docker"))
	f.grant(ctx, t, k8sptr.To("pull-docker"))
	f.grant(ctx, t, k8sptr.To("pull-argocd"))
	kargoGrant := f.grant(ctx, t, k8sptr.To("push-kargo"))
	f.mustReconcile(ctx, t)
	first := f.token(t, testPushRobot)
	pullFirst := f.token(t, testPullRobot)

	if err := shared.k8sClient.Delete(ctx, kargoGrant); err != nil {
		t.Fatalf("deleting grant: %v", err)
	}
	if _, err := f.reconcileStable(ctx, t); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if f.get(ctx, t, "push-kargo") != nil {
		t.Error("Secret survived its grant")
	}
	second := f.token(t, testPushRobot)
	if second == first {
		t.Fatal("token not regenerated after its Secret was withdrawn")
	}
	org := getOrg(ctx, t, f.key)
	pd := f.get(ctx, t, "push-docker")
	assertSecretToken(t, pd, f.user(testPushRobot), second)
	assertFingerprint(t, org, pd, f.user(testPushRobot), second)
	if f.token(t, testPullRobot) != pullFirst {
		t.Error("the pull robot's token changed with the push robot's")
	}
	assertRobotsCondition(t, org, metav1.ConditionFalse, quayv1alpha1.ReasonRobotSecretNotGranted)
}

func TestRobotsRegeneratedTokenChangesFingerprint(t *testing.T) {
	ctx := t.Context()
	f := newRobotsFixture(ctx, t, "robotsfp")
	f.grantAll(ctx, t)
	f.mustReconcile(ctx, t)
	before := robotsStatus(getOrg(ctx, t, f.key), f.user(testPullRobot)).TokenFingerprint

	regenerated := f.fake.regenerateRobotToken("robotsfp", testPullRobot)
	f.mustReconcile(ctx, t)
	org := getOrg(ctx, t, f.key)
	after := robotsStatus(org, f.user(testPullRobot)).TokenFingerprint
	if after == before {
		t.Fatal("fingerprint did not change with the token")
	}
	for _, name := range []string{"pull-docker", "pull-argocd"} {
		assertFingerprint(t, org, f.get(ctx, t, name), f.user(testPullRobot), regenerated)
	}
}

func TestRobotsSpecChangesCleanUp(t *testing.T) {
	ctx := t.Context()
	f := newRobotsFixture(ctx, t, "robotsmove")
	f.grantAll(ctx, t)
	f.mustReconcile(ctx, t)
	pullToken := f.token(t, testPullRobot)

	// Dropping one Secret of a robot deletes it and regenerates the token.
	org := getOrg(ctx, t, f.key)
	org.Spec.Robots[1].Secrets = org.Spec.Robots[1].Secrets[:1]
	if err := shared.k8sClient.Update(ctx, org); err != nil {
		t.Fatalf("dropping a Secret: %v", err)
	}
	f.mustReconcile(ctx, t)
	if f.get(ctx, t, "pull-argocd") != nil {
		t.Error("dropped Secret survived")
	}
	if f.token(t, testPullRobot) == pullToken {
		t.Error("token not regenerated after a Secret was dropped")
	}
	assertSecretToken(t, f.get(ctx, t, "pull-docker"), f.user(testPullRobot), f.token(t, testPullRobot))
	org = getOrg(ctx, t, f.key)
	if st := robotsStatus(org, f.user(testPullRobot)); st == nil || len(st.Secrets) != 1 {
		t.Errorf("status.robots[puller] = %+v, want one Secret", st)
	}

	// Dropping a robot deletes it, its default permission and its Secrets.
	org.Spec.Robots = org.Spec.Robots[:1]
	if err := shared.k8sClient.Update(ctx, org); err != nil {
		t.Fatalf("dropping a robot: %v", err)
	}
	f.mustReconcile(ctx, t)
	if _, ok := f.fake.robot("robotsmove", testPullRobot); ok {
		t.Error("dropped robot survived")
	}
	if protos := f.fake.userPrototypes("robotsmove", f.user(testPullRobot)); len(protos) != 0 {
		t.Errorf("dropped robot's default permissions survived: %+v", protos)
	}
	if f.get(ctx, t, "pull-docker") != nil {
		t.Error("dropped robot's Secret survived")
	}
	org = getOrg(ctx, t, f.key)
	if len(org.Status.Robots) != 1 || org.Status.Robots[0].Name != f.user(testPushRobot) {
		t.Errorf("status.robots = %+v, want the push robot alone", org.Status.Robots)
	}
	assertRobotsCondition(t, org, metav1.ConditionTrue, quayv1alpha1.ReasonRobotsReady)

	// Removing spec.robots removes the rest and the condition.
	org.Spec.Robots = nil
	if err := shared.k8sClient.Update(ctx, org); err != nil {
		t.Fatalf("removing spec.robots: %v", err)
	}
	f.mustReconcile(ctx, t)
	if _, ok := f.fake.robot("robotsmove", testPushRobot); ok {
		t.Error("robot survived removal of spec.robots")
	}
	for _, name := range []string{"push-docker", "push-kargo"} {
		if f.get(ctx, t, name) != nil {
			t.Errorf("Secret %s survived removal of spec.robots", name)
		}
	}
	org = getOrg(ctx, t, f.key)
	if org.Status.Robots != nil || conditionStatus(org, quayv1alpha1.ConditionRobotsReady) != "" {
		t.Errorf("status.robots %+v or RobotsReady kept after removal", org.Status.Robots)
	}
	if got := conditionStatus(org, quayv1alpha1.ConditionReady); got != metav1.ConditionTrue {
		t.Errorf("Ready = %q, want True", got)
	}
}

func TestRobotsFormatChangeReplacesSecret(t *testing.T) {
	ctx := t.Context()
	f := newRobotsFixture(ctx, t, "robotsform")
	f.grantAll(ctx, t)
	f.mustReconcile(ctx, t)

	org := getOrg(ctx, t, f.key)
	org.Spec.Robots[0].Secrets[0].Format = quayv1alpha1.RobotSecretFormatArgoCD
	// One ArgoCD Secret per namespace: the pull robot gives its up.
	org.Spec.Robots[1].Secrets = org.Spec.Robots[1].Secrets[:1]
	if err := shared.k8sClient.Update(ctx, org); err != nil {
		t.Fatalf("changing format: %v", err)
	}
	// The first pass deletes the Secret of the old type and retries.
	_, _ = f.reconcileStable(ctx, t)
	f.mustReconcile(ctx, t)
	s := f.get(ctx, t, "push-docker")
	if s == nil || s.Type != corev1.SecretTypeOpaque || s.Labels[argoCDSecretTypeLabel] != "repo-creds" {
		t.Fatalf("Secret not replaced in the new form: %+v", s)
	}
	assertRobotsCondition(t, getOrg(ctx, t, f.key), metav1.ConditionTrue, quayv1alpha1.ReasonRobotsReady)
}

func TestRobotsRefuseForeignSecret(t *testing.T) {
	ctx := t.Context()
	f := newRobotsFixture(ctx, t, "robotsforeign")
	f.grantAll(ctx, t)
	foreign := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: f.targetNS, Name: "pull-argocd"},
		Data:       map[string][]byte{"keep": []byte("placeholder")},
	}
	if err := shared.k8sClient.Create(ctx, foreign); err != nil {
		t.Fatalf("creating foreign Secret: %v", err)
	}
	if _, err := f.reconcileStable(ctx, t); err != nil {
		t.Fatalf("a conflict is not an error: %v", err)
	}
	assertRobotsCondition(t, getOrg(ctx, t, f.key), metav1.ConditionFalse, quayv1alpha1.ReasonRobotSecretConflict)
	if got := string(f.get(ctx, t, "pull-argocd").Data["keep"]); got != "placeholder" {
		t.Error("foreign Secret was overwritten")
	}
	if f.get(ctx, t, "pull-docker") == nil || f.get(ctx, t, "push-docker") == nil {
		t.Error("a conflict on one Secret stopped the others")
	}
}

func TestRobotsDuplicateSecretIsConflict(t *testing.T) {
	ctx := t.Context()
	f := newRobotsFixture(ctx, t, "robotsdup")
	f.grantAll(ctx, t)
	org := getOrg(ctx, t, f.key)
	org.Spec.Robots[1].Secrets[0].Name = "push-docker"
	if err := shared.k8sClient.Update(ctx, org); err != nil {
		t.Fatalf("naming a Secret twice: %v", err)
	}
	if _, err := f.reconcileStable(ctx, t); err != nil {
		t.Fatalf("a conflict is not an error: %v", err)
	}
	assertRobotsCondition(t, getOrg(ctx, t, f.key), metav1.ConditionFalse, quayv1alpha1.ReasonRobotSecretConflict)
	if _, ok := f.fake.robot("robotsdup", testPushRobot); ok {
		t.Error("robots were made although two of them name one Secret")
	}
}

func TestRobotsBesideRobotLeaveItUnchanged(t *testing.T) {
	ctx := t.Context()
	f := newRobotFixture(ctx, t, "robotsboth")
	f.grant(ctx, t, k8sptr.To(testRobotSecret))
	f.mustReconcile(ctx, t)
	legacy := f.secret(ctx, t)
	token, _ := f.fake.robot("robotsboth", testRobotName)

	org := getOrg(ctx, t, f.key)
	org.Spec.Robots = []quayv1alpha1.OrganizationRobot{{
		Name: testPullRobot, Role: quayv1alpha1.RepositoryRoleRead,
		Secrets: []quayv1alpha1.RobotSecret{{Namespace: f.targetNS, Name: "pull-docker"}},
	}}
	if err := shared.k8sClient.Update(ctx, org); err != nil {
		t.Fatalf("adding spec.robots: %v", err)
	}
	f.grant(ctx, t, k8sptr.To("pull-docker"))
	f.mustReconcile(ctx, t)

	org = getOrg(ctx, t, f.key)
	assertRobotCondition(t, org, metav1.ConditionTrue, quayv1alpha1.ReasonRobotReady)
	assertRobotsCondition(t, org, metav1.ConditionTrue, quayv1alpha1.ReasonRobotsReady)
	after := f.secret(ctx, t)
	if after.ResourceVersion != legacy.ResourceVersion {
		t.Error("the spec.robot Secret was rewritten")
	}
	if _, ok := after.Annotations[tokenFingerprintAnnotation]; ok {
		t.Error("the spec.robot Secret gained a fingerprint")
	}
	if now, _ := f.fake.robot("robotsboth", testRobotName); now.Token != token.Token {
		t.Error("the spec.robot token changed")
	}
	if org.Status.Robot == nil || org.Status.Robot.Name != f.username() || !org.Status.Robot.Delivered {
		t.Errorf("status.robot = %+v", org.Status.Robot)
	}
}

func TestRobotsHandOverFromRobotKeepsTheRobot(t *testing.T) {
	ctx := t.Context()
	f := newRobotFixture(ctx, t, "robotshand")
	f.grant(ctx, t, k8sptr.To(testRobotSecret))
	f.grant(ctx, t, k8sptr.To("moved"))
	f.mustReconcile(ctx, t)
	f.fake.calls = nil

	org := getOrg(ctx, t, f.key)
	org.Spec.Robots = []quayv1alpha1.OrganizationRobot{{
		Name: testRobotName, Role: quayv1alpha1.RepositoryRoleWrite,
		Secrets: []quayv1alpha1.RobotSecret{{Namespace: f.targetNS, Name: "moved"}},
	}}
	org.Spec.Robot = nil
	if err := shared.k8sClient.Update(ctx, org); err != nil {
		t.Fatalf("moving the robot to spec.robots: %v", err)
	}
	f.mustReconcile(ctx, t)

	for _, c := range f.fake.calls {
		if c == "DeletePushRobot:robotshand+"+testRobotName {
			t.Error("the robot was deleted although spec.robots keeps it")
		}
	}
	if f.secret(ctx, t) != nil {
		t.Error("the spec.robot Secret survived the hand-over")
	}
	moved := &corev1.Secret{}
	if err := shared.k8sClient.Get(ctx, types.NamespacedName{Namespace: f.targetNS, Name: "moved"}, moved); err != nil {
		t.Fatalf("spec.robots Secret not written: %v", err)
	}
	now, _ := f.fake.robot("robotshand", testRobotName)
	assertSecretToken(t, moved, f.username(), now.Token)
	org = getOrg(ctx, t, f.key)
	if org.Status.Robot != nil || conditionStatus(org, quayv1alpha1.ConditionRobotReady) != "" {
		t.Errorf("status.robot %+v or RobotReady kept", org.Status.Robot)
	}
	assertRobotsCondition(t, org, metav1.ConditionTrue, quayv1alpha1.ReasonRobotsReady)

	// And back again.
	f.fake.calls = nil
	org.Spec.Robot = &quayv1alpha1.Robot{Name: testRobotName, Role: quayv1alpha1.RepositoryRoleWrite,
		SecretRef: quayv1alpha1.RobotSecretReference{Namespace: f.targetNS, Name: testRobotSecret}}
	org.Spec.Robots = nil
	if err := shared.k8sClient.Update(ctx, org); err != nil {
		t.Fatalf("moving the robot back to spec.robot: %v", err)
	}
	f.mustReconcile(ctx, t)
	for _, c := range f.fake.calls {
		if c == "DeletePushRobot:robotshand+"+testRobotName {
			t.Error("the robot was deleted although spec.robot keeps it")
		}
	}
	back, _ := f.fake.robot("robotshand", testRobotName)
	assertSecretToken(t, f.secret(ctx, t), f.username(), back.Token)
	if back.Token == now.Token {
		t.Error("token not regenerated although its spec.robots Secret was withdrawn")
	}
}

func TestRobotsFinalizerDeletesSecretsAndRobots(t *testing.T) {
	ctx := t.Context()
	f := newRobotsFixture(ctx, t, "robotsgone")
	f.grantAll(ctx, t)
	org := getOrg(ctx, t, f.key)
	org.Spec.DeletionPolicy = quayv1alpha1.DeletionPolicyOrphan
	if err := shared.k8sClient.Update(ctx, org); err != nil {
		t.Fatalf("setting deletionPolicy: %v", err)
	}
	f.mustReconcile(ctx, t)
	if err := shared.k8sClient.Delete(ctx, getOrg(ctx, t, f.key)); err != nil {
		t.Fatalf("deleting Organization: %v", err)
	}
	f.mustReconcile(ctx, t)
	for _, name := range []string{"push-docker", "push-kargo", "pull-docker", "pull-argocd"} {
		if f.get(ctx, t, name) != nil {
			t.Errorf("Secret %s survived the Organization", name)
		}
	}
	for _, short := range []string{testPushRobot, testPullRobot} {
		if _, ok := f.fake.robot("robotsgone", short); ok {
			t.Errorf("robot %s survived the Organization", short)
		}
	}
	if err := shared.k8sClient.Get(ctx, f.key, &quayv1alpha1.Organization{}); !apierrors.IsNotFound(err) {
		t.Errorf("Organization not finalized: %v", err)
	}
}

func TestRobotsSecretMapsToOrganization(t *testing.T) {
	ctx := t.Context()
	f := newRobotsFixture(ctx, t, "robotsmap")
	reqs := f.r.organizationsForRobotTarget(ctx, f.targetNS, "pull-argocd", "")
	if len(reqs) != 1 || reqs[0].NamespacedName != f.key {
		t.Errorf("a spec.robots Secret event enqueued %v, want [%v]", reqs, f.key)
	}
}

func TestOrganizationCRDRejectsRobotsNamedLikeRobot(t *testing.T) {
	ctx := t.Context()
	ns := makeNamespace(ctx, t)
	org := &quayv1alpha1.Organization{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, GenerateName: "bad-"},
		Spec: quayv1alpha1.OrganizationSpec{
			Name: "badrobots", Email: "badrobots@example.test",
			Robot: &quayv1alpha1.Robot{
				Name: "same", Role: quayv1alpha1.RepositoryRoleWrite,
				SecretRef: quayv1alpha1.RobotSecretReference{Namespace: ns, Name: "a"},
			},
			Robots: []quayv1alpha1.OrganizationRobot{{
				Name: "same", Role: quayv1alpha1.RepositoryRoleRead,
				Secrets: []quayv1alpha1.RobotSecret{{Namespace: ns, Name: "b"}},
			}},
		},
	}
	if err := shared.k8sClient.Create(ctx, org); !apierrors.IsInvalid(err) {
		t.Errorf("create error = %v, want Invalid", err)
	}
	org.Spec.Robot = nil
	org.Spec.Robots[0].Secrets = nil
	if err := shared.k8sClient.Create(ctx, org); !apierrors.IsInvalid(err) {
		t.Errorf("robot without Secrets: create error = %v, want Invalid", err)
	}
	org.Spec.Robots[0].Secrets = []quayv1alpha1.RobotSecret{{Namespace: ns, Name: "b", Format: "Helm"}}
	if err := shared.k8sClient.Create(ctx, org); !apierrors.IsInvalid(err) {
		t.Errorf("unknown format: create error = %v, want Invalid", err)
	}
	org.Spec.Robots[0].Secrets[0].Format = ""
	if err := shared.k8sClient.Create(ctx, org); err != nil {
		t.Fatalf("valid spec.robots refused: %v", err)
	}
	if got := getOrg(ctx, t, client.ObjectKeyFromObject(org)).Spec.Robots[0].Secrets[0].Format; got != quayv1alpha1.RobotSecretFormatDockerConfigJSON {
		t.Errorf("format default = %q, want DockerConfigJSON", got)
	}
}

func TestRobotsSecretWithdrawnWhileReconcileFails(t *testing.T) {
	for name, fail := range robotReconcileFailures {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			f := newRobotsFixture(ctx, t, "robotsfailwd")
			f.grant(ctx, t, k8sptr.To("push-docker"))
			f.grant(ctx, t, k8sptr.To("push-kargo"))
			f.grant(ctx, t, k8sptr.To("pull-docker"))
			g := f.grant(ctx, t, k8sptr.To("pull-argocd"))
			f.mustReconcile(ctx, t)
			delivered := f.token(t, testPullRobot)
			if f.get(ctx, t, "pull-argocd") == nil {
				t.Fatal("Secret not delivered")
			}

			restore := fail(ctx, t, f.robotFixture)
			if err := shared.k8sClient.Delete(ctx, g); err != nil {
				t.Fatalf("deleting ReferenceGrant: %v", err)
			}
			f.fake.calls = nil
			_, _ = f.reconcileStable(ctx, t) // fails or conflicts after the withdrawal
			if f.get(ctx, t, "pull-argocd") != nil {
				t.Fatal("Secret survived a withdrawn grant while the reconcile failed")
			}
			org := getOrg(ctx, t, f.key)
			st := robotsStatus(org, f.user(testPullRobot))
			if st == nil || !st.TokenRevocationPending {
				t.Errorf("status.robots[puller] = %+v, want tokenRevocationPending recorded", st)
			}
			if f.fake.callsContain("RegeneratePushRobot:robotsfailwd+" + testPullRobot) {
				t.Error("token regenerated although the reconcile never reached the robot")
			}

			restore()
			f.mustReconcile(ctx, t)
			if f.token(t, testPullRobot) == delivered {
				t.Error("withdrawn token still valid")
			}
			org = getOrg(ctx, t, f.key)
			st = robotsStatus(org, f.user(testPullRobot))
			if st == nil || st.TokenRevocationPending {
				t.Errorf("status.robots[puller] = %+v, want the revocation cleared", st)
			}
			assertSecretToken(t, f.get(ctx, t, "pull-docker"), f.user(testPullRobot), f.token(t, testPullRobot))
		})
	}
}

func TestRobotsFormatSwitchDropsTheOldReaderLabel(t *testing.T) {
	ctx := t.Context()
	f := newRobotsFixture(ctx, t, "robotslabel")
	f.grantAll(ctx, t)
	f.mustReconcile(ctx, t)

	setFormat := func(format quayv1alpha1.RobotSecretFormat) {
		t.Helper()
		org := getOrg(ctx, t, f.key)
		// One Kargo Secret per namespace: the push robot gives its up.
		org.Spec.Robots[0].Secrets = org.Spec.Robots[0].Secrets[:1]
		org.Spec.Robots[1].Secrets[1].Format = format
		if err := shared.k8sClient.Update(ctx, org); err != nil {
			t.Fatalf("switching to %s: %v", format, err)
		}
		f.mustReconcile(ctx, t)
	}

	setFormat(quayv1alpha1.RobotSecretFormatKargo)
	s := f.get(ctx, t, "pull-argocd")
	if _, ok := s.Labels[argoCDSecretTypeLabel]; ok {
		t.Errorf("ArgoCD to Kargo kept %s: %v", argoCDSecretTypeLabel, s.Labels)
	}
	if s.Labels[kargoCredTypeLabel] != kargoCredTypeImage || s.Labels[robotSecretLabel] != "true" {
		t.Errorf("Kargo labels = %v", s.Labels)
	}
	if _, ok := s.Data["url"]; ok || string(s.Data["repoURLIsRegex"]) != "true" {
		t.Errorf("Kargo keys = %v", s.Data)
	}

	setFormat(quayv1alpha1.RobotSecretFormatArgoCD)
	s = f.get(ctx, t, "pull-argocd")
	if _, ok := s.Labels[kargoCredTypeLabel]; ok {
		t.Errorf("Kargo to ArgoCD kept %s: %v", kargoCredTypeLabel, s.Labels)
	}
	if s.Labels[argoCDSecretTypeLabel] != argoCDRepoCreds {
		t.Errorf("ArgoCD labels = %v", s.Labels)
	}
	assertRobotsCondition(t, getOrg(ctx, t, f.key), metav1.ConditionTrue, quayv1alpha1.ReasonRobotsReady)
}

func TestRobotsRoleDowngradeAndHealedGrant(t *testing.T) {
	ctx := t.Context()
	f := newRobotsFixture(ctx, t, "robotsrole")
	f.fake.seedRepo("robotsrole", "app1")
	f.fake.seedRepo("robotsrole", "app2")
	f.grantAll(ctx, t)
	f.mustReconcile(ctx, t)
	push := f.user(testPushRobot)

	// Downgrade the push robot from write to read.
	org := getOrg(ctx, t, f.key)
	org.Spec.Robots[0].Role = quayv1alpha1.RepositoryRoleRead
	if err := shared.k8sClient.Update(ctx, org); err != nil {
		t.Fatalf("downgrading role: %v", err)
	}
	f.mustReconcile(ctx, t)
	for _, repo := range []string{"app1", "app2"} {
		if got := f.fake.repoPermission("robotsrole", repo, push); got != "read" {
			t.Errorf("downgraded role on %s = %q, want read", repo, got)
		}
	}
	if protos := f.fake.userPrototypes("robotsrole", push); len(protos) != 1 || protos[0].Role != "read" {
		t.Errorf("default permissions after downgrade = %+v, want one read", protos)
	}

	// An out-of-band write grant to the pull robot is healed back to read.
	pull := f.user(testPullRobot)
	f.fake.mu.Lock()
	f.fake.repoPerms["robotsrole/app1"][pull] = "write"
	f.fake.mu.Unlock()
	f.mustReconcile(ctx, t)
	if got := f.fake.repoPermission("robotsrole", "app1", pull); got != "read" {
		t.Errorf("out-of-band write not healed: role on app1 = %q, want read", got)
	}
	org = getOrg(ctx, t, f.key)
	if org.Status.LastDriftTime == nil || org.Status.LastMutationReason != quayv1alpha1.MutationReasonDriftRemediation {
		t.Errorf("healed grant not stamped as drift: reason %q, lastDriftTime %v", org.Status.LastMutationReason, org.Status.LastDriftTime)
	}
}

func TestRobotsSecretMovedBetweenRobotsRegeneratesFirst(t *testing.T) {
	ctx := t.Context()
	f := newRobotsFixture(ctx, t, "robotsswap")
	f.grantAll(ctx, t)
	f.mustReconcile(ctx, t)
	pushBefore := f.token(t, testPushRobot)

	// Move push-docker from the push robot to the pull robot in one edit.
	org := getOrg(ctx, t, f.key)
	moved := org.Spec.Robots[0].Secrets[0]
	org.Spec.Robots[0].Secrets = org.Spec.Robots[0].Secrets[1:]
	org.Spec.Robots[1].Secrets = append(org.Spec.Robots[1].Secrets, moved)
	if err := shared.k8sClient.Update(ctx, org); err != nil {
		t.Fatalf("moving a Secret: %v", err)
	}
	f.fake.calls = nil
	f.mustReconcile(ctx, t)

	regen, readPull := -1, -1
	for i, c := range f.fake.calls {
		if regen < 0 && c == "RegeneratePushRobot:robotsswap+"+testPushRobot {
			regen = i
		}
		if readPull < 0 && c == "GetPushRobot:robotsswap+"+testPullRobot {
			readPull = i
		}
	}
	if regen < 0 || readPull < 0 || regen > readPull {
		t.Fatalf("push token regenerated at call %d, pull token read at %d; want the regeneration first: %v", regen, readPull, f.fake.calls)
	}
	if f.token(t, testPushRobot) == pushBefore {
		t.Error("push token not regenerated after its Secret moved")
	}
	s := f.get(ctx, t, "push-docker")
	assertSecretToken(t, s, f.user(testPullRobot), f.token(t, testPullRobot))
	org = getOrg(ctx, t, f.key)
	assertFingerprint(t, org, s, f.user(testPullRobot), f.token(t, testPullRobot))
	assertFingerprint(t, org, f.get(ctx, t, "push-kargo"), f.user(testPushRobot), f.token(t, testPushRobot))
	assertRobotsCondition(t, org, metav1.ConditionTrue, quayv1alpha1.ReasonRobotsReady)
}

func TestRobotsTwoReaderSecretsInOneNamespaceAreRefused(t *testing.T) {
	for _, format := range []quayv1alpha1.RobotSecretFormat{quayv1alpha1.RobotSecretFormatArgoCD, quayv1alpha1.RobotSecretFormatKargo} {
		t.Run(string(format), func(t *testing.T) {
			ctx := t.Context()
			f := newRobotsFixture(ctx, t, "robotsreaders")
			f.grantAll(ctx, t)
			org := getOrg(ctx, t, f.key)
			org.Spec.Robots[0].Secrets[1] = quayv1alpha1.RobotSecret{Namespace: f.targetNS, Name: "push-kargo", Format: format}
			org.Spec.Robots[1].Secrets[1] = quayv1alpha1.RobotSecret{Namespace: f.targetNS, Name: "pull-argocd", Format: format}
			if err := shared.k8sClient.Update(ctx, org); err != nil {
				t.Fatalf("setting two %s Secrets: %v", format, err)
			}
			if _, err := f.reconcileStable(ctx, t); err != nil {
				t.Fatalf("a conflict is not an error: %v", err)
			}
			org = getOrg(ctx, t, f.key)
			assertRobotsCondition(t, org, metav1.ConditionFalse, quayv1alpha1.ReasonRobotSecretConflict)
			for _, short := range []string{testPushRobot, testPullRobot} {
				if _, ok := f.fake.robot("robotsreaders", short); ok {
					t.Errorf("robot %s created despite the conflict", short)
				}
			}
			for _, name := range []string{"push-docker", "push-kargo", "pull-docker", "pull-argocd"} {
				if f.get(ctx, t, name) != nil {
					t.Errorf("Secret %s written despite the conflict", name)
				}
			}

			// Moving one of them to another namespace clears it.
			other := makeNamespace(ctx, t)
			org.Spec.Robots[1].Secrets[1].Namespace = other
			if err := shared.k8sClient.Update(ctx, org); err != nil {
				t.Fatalf("moving a Secret: %v", err)
			}
			f.targetNS = other
			f.grant(ctx, t, k8sptr.To("pull-argocd"))
			f.mustReconcile(ctx, t)
			assertRobotsCondition(t, getOrg(ctx, t, f.key), metav1.ConditionTrue, quayv1alpha1.ReasonRobotsReady)
		})
	}
}

func TestRobotsReaderConflictBeforeAnythingIsWritten(t *testing.T) {
	org := &quayv1alpha1.Organization{Spec: quayv1alpha1.OrganizationSpec{Name: "x", Robots: []quayv1alpha1.OrganizationRobot{
		{Name: testPushRobot, Secrets: []quayv1alpha1.RobotSecret{{Namespace: "argocd", Name: "a", Format: quayv1alpha1.RobotSecretFormatArgoCD}}},
		{Name: testPullRobot, Secrets: []quayv1alpha1.RobotSecret{{Namespace: "argocd", Name: "b", Format: quayv1alpha1.RobotSecretFormatArgoCD}}},
	}}}
	if readerConflict(org) == "" {
		t.Fatal("two ArgoCD Secrets in one namespace not refused")
	}
	fake := newFakeOrgClient()
	r := &OrganizationReconciler{}
	if _, err := r.ensureRobots(t.Context(), fake, org); err == nil {
		t.Fatal("ensureRobots accepted a reader conflict")
	} else if nr, ok := err.(*robotNotReady); !ok || nr.reason != quayv1alpha1.ReasonRobotSecretConflict {
		t.Errorf("error = %v, want RobotSecretConflict", err)
	}
	if len(fake.calls) != 0 {
		t.Errorf("Quay was called before the conflict was refused: %v", fake.calls)
	}
	org.Spec.Robots[1].Secrets[0].Namespace = "other"
	if msg := readerConflict(org); msg != "" {
		t.Errorf("Secrets in two namespaces refused: %s", msg)
	}
}

func TestRobotReadyUnknownWhenRobotsCleanupFails(t *testing.T) {
	ctx := t.Context()
	f := newRobotFixture(ctx, t, "cleanupfail")
	f.grant(ctx, t, k8sptr.To(testRobotSecret))
	f.grant(ctx, t, k8sptr.To("pull-docker"))
	org := getOrg(ctx, t, f.key)
	org.Spec.Robots = []quayv1alpha1.OrganizationRobot{{
		Name: testPullRobot, Role: quayv1alpha1.RepositoryRoleRead,
		Secrets: []quayv1alpha1.RobotSecret{{Namespace: f.targetNS, Name: "pull-docker"}},
	}}
	if err := shared.k8sClient.Update(ctx, org); err != nil {
		t.Fatalf("adding spec.robots: %v", err)
	}
	f.mustReconcile(ctx, t)
	assertRobotCondition(t, getOrg(ctx, t, f.key), metav1.ConditionTrue, quayv1alpha1.ReasonRobotReady)

	// Dropping the robot makes the cleanup delete it, which fails.
	org = getOrg(ctx, t, f.key)
	org.Spec.Robots = nil
	if err := shared.k8sClient.Update(ctx, org); err != nil {
		t.Fatalf("removing spec.robots: %v", err)
	}
	f.fake.pushRobotGetErr = &quay.APIError{StatusCode: http.StatusBadGateway, Method: http.MethodGet, Path: "/api/v1/organization/cleanupfail/robots/x", Message: "bad gateway"}
	if _, err := f.reconcileStable(ctx, t); err == nil {
		t.Fatal("reconcile succeeded although the cleanup fails")
	}
	assertRobotCondition(t, getOrg(ctx, t, f.key), metav1.ConditionUnknown, quayv1alpha1.ReasonOrganizationNotReady)
}
