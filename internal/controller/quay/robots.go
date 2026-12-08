package quay

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	quayv1alpha1 "go.holos.run/controller/api/quay/v1alpha1"
)

// This file is the spec.robots half of the robot reconcile: several robots,
// each with its own role and its credential delivered to several Secrets in
// several forms. It shares the Quay and Secret helpers of robot.go with the
// single spec.robot, which it leaves as it was, and reports on its own
// RobotsReady condition.

// robotNameAnnotation names the robot whose credential a spec.robots Secret
// carries, "<organization>+<name>".
const robotNameAnnotation = "quay.holos.run/robot"

// tokenFingerprintAnnotation carries "sha256:<hex>" of the token a spec.robots
// Secret holds. It changes whenever the token is regenerated, so a copy of
// the credential elsewhere can be compared with it without reading the token.
const tokenFingerprintAnnotation = "quay.holos.run/token-fingerprint"

// Labels the readers of the ArgoCD and Kargo forms select their Secrets by.
const (
	argoCDSecretTypeLabel = "argocd.argoproj.io/secret-type"
	argoCDRepoCreds       = "repo-creds"
	kargoCredTypeLabel    = "kargo.akuity.io/cred-type"
	kargoCredTypeImage    = "image"
)

// tokenFingerprint is "sha256:" and the hex SHA-256 of token.
func tokenFingerprint(token string) string {
	sum := sha256.Sum256([]byte(token))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func robotSecretFormat(f quayv1alpha1.RobotSecretFormat) quayv1alpha1.RobotSecretFormat {
	if f == "" {
		return quayv1alpha1.RobotSecretFormatDockerConfigJSON
	}
	return f
}

func robotsSecretRef(s quayv1alpha1.RobotSecret) quayv1alpha1.RobotSecretReference {
	return quayv1alpha1.RobotSecretReference{Namespace: s.Namespace, Name: s.Name}
}

func robotsStatusSecretRef(s quayv1alpha1.RobotSecretStatus) quayv1alpha1.RobotSecretReference {
	return quayv1alpha1.RobotSecretReference{Namespace: s.Namespace, Name: s.Name}
}

// specRobots maps the username of each spec.robots robot to its spec.
func specRobots(org *quayv1alpha1.Organization) map[string]*quayv1alpha1.OrganizationRobot {
	out := make(map[string]*quayv1alpha1.OrganizationRobot, len(org.Spec.Robots))
	for i := range org.Spec.Robots {
		out[robotUsername(org.Spec.Name, org.Spec.Robots[i].Name)] = &org.Spec.Robots[i]
	}
	return out
}

// specRobotsHas reports whether spec.robots declares the robot username, for
// a robot handed over from spec.robot.
func specRobotsHas(org *quayv1alpha1.Organization, username string) bool {
	_, ok := specRobots(org)[username]
	return ok
}

// legacyRobotUsername is the username spec.robot declares, or "".
func legacyRobotUsername(org *quayv1alpha1.Organization) string {
	if org.Spec.Robot == nil {
		return ""
	}
	return robotUsername(org.Spec.Name, org.Spec.Robot.Name)
}

// robotDeliversTo returns the spec entry of the Secret at ref, or nil.
func robotDeliversTo(want *quayv1alpha1.OrganizationRobot, ref quayv1alpha1.RobotSecretReference) *quayv1alpha1.RobotSecret {
	if want == nil {
		return nil
	}
	for i := range want.Secrets {
		if robotsSecretRef(want.Secrets[i]) == ref {
			return &want.Secrets[i]
		}
	}
	return nil
}

func robotsStatusFor(org *quayv1alpha1.Organization, username string) *quayv1alpha1.OrganizationRobotStatus {
	for i := range org.Status.Robots {
		if org.Status.Robots[i].Name == username {
			return &org.Status.Robots[i]
		}
	}
	return nil
}

func secretStatusFor(st *quayv1alpha1.OrganizationRobotStatus, ref quayv1alpha1.RobotSecretReference) *quayv1alpha1.RobotSecretStatus {
	if st == nil {
		return nil
	}
	for i := range st.Secrets {
		if robotsStatusSecretRef(st.Secrets[i]) == ref {
			return &st.Secrets[i]
		}
	}
	return nil
}

// markRobotsRevoke records that a delivered Secret of st was withdrawn, so
// the robot's token is regenerated. It reports whether st changed.
func markRobotsRevoke(st *quayv1alpha1.OrganizationRobotStatus, sec *quayv1alpha1.RobotSecretStatus) bool {
	changed := !st.TokenRevocationPending
	st.TokenRevocationPending = true
	if sec != nil && sec.Delivered {
		sec.Delivered = false
		changed = true
	}
	return changed
}

// robotsNotGrantedError is the robotNotReady outcome of spec.robots Secrets
// no ReferenceGrant allows.
func robotsNotGrantedError(org *quayv1alpha1.Organization, refs []quayv1alpha1.RobotSecretReference) *robotNotReady {
	names := make([]string, 0, len(refs))
	for _, ref := range refs {
		names = append(names, ref.Namespace+"/"+ref.Name)
	}
	return &robotNotReady{
		reason:     quayv1alpha1.ReasonRobotSecretNotGranted,
		dependency: true,
		message: fmt.Sprintf("writing robot Secrets %s is not authorized: each needs a security.holos.run ReferenceGrant in its namespace with from {group: %s, kind: Organization, namespace: %s} and to {group: \"\", kind: Secret, name: <the Secret's name>}",
			strings.Join(names, ", "), quayv1alpha1.GroupVersion.Group, org.Namespace),
	}
}

// readerConflict returns a message when spec.robots delivers more than one
// ArgoCD or more than one Kargo Secret into one namespace, or "". Argo CD and
// Kargo each use the first credential that matches a URL, so a second one in
// the namespace could hand a pull-only reader the push robot's token. A CEL
// rule cannot say this within the API server's cost budget, since it compares
// every Secret of every robot with every other, so the reconcile refuses it
// before any robot is created or Secret written.
func readerConflict(org *quayv1alpha1.Organization) string {
	type key struct {
		format    quayv1alpha1.RobotSecretFormat
		namespace string
	}
	seen := map[key]string{}
	for _, want := range org.Spec.Robots {
		for _, s := range want.Secrets {
			f := robotSecretFormat(s.Format)
			if f == quayv1alpha1.RobotSecretFormatDockerConfigJSON {
				continue
			}
			k := key{f, s.Namespace}
			if prev, ok := seen[k]; ok {
				return fmt.Sprintf("spec.robots delivers more than one %s Secret into namespace %s (%s and %s); %s uses the first credential that matches, so at most one is allowed per namespace",
					f, s.Namespace, prev, s.Name, f)
			}
			seen[k] = s.Name
		}
	}
	return ""
}

// duplicateRobotSecret returns a Secret named more than once across
// spec.robot and spec.robots, or "" when none is.
func duplicateRobotSecret(org *quayv1alpha1.Organization) string {
	seen := map[quayv1alpha1.RobotSecretReference]bool{}
	if org.Spec.Robot != nil {
		seen[org.Spec.Robot.SecretRef] = true
	}
	for _, want := range org.Spec.Robots {
		for _, s := range want.Secrets {
			ref := robotsSecretRef(s)
			if seen[ref] {
				return ref.Namespace + "/" + ref.Name
			}
			seen[ref] = true
		}
	}
	return ""
}

// withdrawRobotsSecrets is the Kubernetes-only half of the spec.robots
// reconcile, run with withdrawRobotSecrets before the Quay credential is
// resolved. It deletes the Secrets this Organization owns that status.robots
// records and spec.robots no longer names, and the spec.robots Secrets no
// ReferenceGrant allows. A withdrawn Secret that carried a token marks its
// robot's tokenRevocationPending. It reports whether status changed.
func (r *OrganizationReconciler) withdrawRobotsSecrets(ctx context.Context, org *quayv1alpha1.Organization) (bool, error) {
	changed := false
	desired := specRobots(org)
	for i := range org.Status.Robots {
		st := &org.Status.Robots[i]
		want := desired[st.Name]
		for j := range st.Secrets {
			sec := &st.Secrets[j]
			ref := robotsStatusSecretRef(*sec)
			if robotDeliversTo(want, ref) != nil {
				continue
			}
			deleted, err := r.deleteRobotSecret(ctx, org, ref)
			if err != nil {
				return changed, err
			}
			if deleted || sec.Delivered {
				changed = markRobotsRevoke(st, sec) || changed
			}
		}
	}

	var notGranted []quayv1alpha1.RobotSecretReference
	for _, want := range org.Spec.Robots {
		username := robotUsername(org.Spec.Name, want.Name)
		for _, s := range want.Secrets {
			ref := robotsSecretRef(s)
			allowed, err := r.robotSecretGranted(ctx, org, ref)
			if err != nil {
				return changed, err
			}
			if allowed {
				continue
			}
			notGranted = append(notGranted, ref)
			deleted, err := r.deleteRobotSecret(ctx, org, ref)
			if err != nil {
				return changed, err
			}
			st := robotsStatusFor(org, username)
			sec := secretStatusFor(st, ref)
			if !deleted && (sec == nil || !sec.Delivered) {
				continue
			}
			if st == nil {
				// The record was lost; the Secret was ours, so its robot is the
				// one spec.robots names.
				org.Status.Robots = append(org.Status.Robots, quayv1alpha1.OrganizationRobotStatus{Name: username})
				st = &org.Status.Robots[len(org.Status.Robots)-1]
			}
			changed = markRobotsRevoke(st, sec) || changed
		}
	}
	if len(notGranted) > 0 {
		nr := robotsNotGrantedError(org, notGranted)
		if setCondition(&org.Status.Conditions, quayv1alpha1.ConditionRobotsReady, string(metav1.ConditionFalse), nr.reason, nr.message, org.Generation) {
			changed = true
		}
	}
	return changed, nil
}

// cleanupRobots is the first Quay step of the spec.robots reconcile, run
// before the spec.robot reconcile so a robot handed from spec.robots to
// spec.robot has its withdrawn token regenerated before spec.robot delivers
// it. It deletes Secrets status.robots records and spec.robots no longer
// names, deletes the robots spec.robots no longer declares, keeping one
// spec.robot now declares, regenerates the token of a robot whose Secret was
// withdrawn, and drops the records of robots it no longer manages.
func (r *OrganizationReconciler) cleanupRobots(ctx context.Context, qc OrgClient, org *quayv1alpha1.Organization) (quayMutation, error) {
	mutation := quayMutation{}
	desired := specRobots(org)
	legacy := legacyRobotUsername(org)
	drop := make([]bool, len(org.Status.Robots))
	for i := range org.Status.Robots {
		st := &org.Status.Robots[i]
		want := desired[st.Name]
		var kept []quayv1alpha1.RobotSecretStatus
		for _, sec := range st.Secrets {
			ref := robotsStatusSecretRef(sec)
			if robotDeliversTo(want, ref) != nil {
				kept = append(kept, sec)
				continue
			}
			deleted, err := r.deleteRobotSecret(ctx, org, ref)
			if err != nil {
				return mutation, &robotError{err: err}
			}
			if deleted || sec.Delivered {
				st.TokenRevocationPending = true
			}
		}
		st.Secrets = kept

		if want == nil && st.Name != legacy {
			// Deleting the robot revokes its token too.
			m, err := r.deleteRobot(ctx, qc, org, st.Name)
			mutation = mutation.or(m)
			if err != nil {
				return mutation, &robotError{err: err}
			}
			drop[i] = true
			continue
		}
		if st.TokenRevocationPending {
			m, err := r.revokeRobotToken(ctx, qc, org, st.Name)
			mutation = mutation.or(m)
			if err != nil {
				return mutation, &robotError{err: err}
			}
			st.TokenRevocationPending = false
			st.TokenFingerprint = ""
			for j := range st.Secrets {
				st.Secrets[j].Delivered = false
			}
		}
		if want == nil {
			// Handed over to spec.robot, which manages it from here.
			drop[i] = true
		}
	}
	var next []quayv1alpha1.OrganizationRobotStatus
	for i, st := range org.Status.Robots {
		if !drop[i] {
			next = append(next, st)
		}
	}
	org.Status.Robots = next
	return mutation, nil
}

// ensureRobots is the last step of the spec.robots reconcile, run once the
// org, its teams and spec.robot are in hand. It records status.robots,
// persisting it before any robot or Secret is created, then for each robot
// checks the grant and ownership of each Secret, ensures the robot, grants
// its role on every repository and in a default permission, and writes its
// credential to each Secret it may write, in that Secret's form. A missing
// grant or a conflict on one Secret does not stop the others; it is returned
// once every robot was tried.
func (r *OrganizationReconciler) ensureRobots(ctx context.Context, qc OrgClient, org *quayv1alpha1.Organization) (quayMutation, error) {
	mutation := quayMutation{}
	if len(org.Spec.Robots) == 0 {
		org.Status.Robots = nil
		meta.RemoveStatusCondition(&org.Status.Conditions, quayv1alpha1.ConditionRobotsReady)
		return mutation, nil
	}
	if dup := duplicateRobotSecret(org); dup != "" {
		return mutation, &robotNotReady{
			reason:  quayv1alpha1.ReasonRobotSecretConflict,
			message: fmt.Sprintf("Secret %s is named more than once across spec.robot and spec.robots; each Secret carries one robot's credential", dup),
		}
	}

	if msg := readerConflict(org); msg != "" {
		return mutation, &robotNotReady{reason: quayv1alpha1.ReasonRobotSecretConflict, message: msg}
	}

	recorded := make([]quayv1alpha1.OrganizationRobotStatus, len(org.Status.Robots))
	for i := range org.Status.Robots {
		org.Status.Robots[i].DeepCopyInto(&recorded[i])
	}
	next := make([]quayv1alpha1.OrganizationRobotStatus, 0, len(org.Spec.Robots))
	for _, want := range org.Spec.Robots {
		username := robotUsername(org.Spec.Name, want.Name)
		prev := robotsStatusFor(org, username)
		st := quayv1alpha1.OrganizationRobotStatus{Name: username}
		if prev != nil {
			st.TokenFingerprint = prev.TokenFingerprint
			st.TokenRevocationPending = prev.TokenRevocationPending
		}
		for _, s := range want.Secrets {
			ref := robotsSecretRef(s)
			sec := quayv1alpha1.RobotSecretStatus{Namespace: ref.Namespace, Name: ref.Name, Format: robotSecretFormat(s.Format)}
			if p := secretStatusFor(prev, ref); p != nil && p.Format == sec.Format {
				sec.Delivered = p.Delivered
			}
			st.Secrets = append(st.Secrets, sec)
		}
		next = append(next, st)
	}
	org.Status.Robots = next
	// Persist the record before creating anything it names, so a later
	// change to spec.robots finds the robots and Secrets to clean up even
	// when this reconcile's final status write is lost.
	if (len(recorded) > 0 || len(next) > 0) && !equality.Semantic.DeepEqual(recorded, next) {
		if err := r.persistStatus(ctx, org); err != nil {
			return mutation, &robotError{err: fmt.Errorf("recording status.robots: %w", err)}
		}
	}

	var notReady *robotNotReady
	var notGranted []quayv1alpha1.RobotSecretReference
	keepNotReady := func(err error) {
		var nr *robotNotReady
		if errors.As(err, &nr) && notReady == nil {
			notReady = nr
		}
	}
	for i, want := range org.Spec.Robots {
		st := &org.Status.Robots[i]
		m, granted, err := r.ensureOneRobot(ctx, qc, org, want, st)
		mutation = mutation.or(m)
		notGranted = append(notGranted, granted...)
		if err != nil {
			var nr *robotNotReady
			if !errors.As(err, &nr) {
				return mutation, err
			}
			keepNotReady(err)
		}
	}
	if notReady != nil {
		return mutation, notReady
	}
	if len(notGranted) > 0 {
		return mutation, robotsNotGrantedError(org, notGranted)
	}
	return mutation, nil
}

// robotsTarget is a spec.robots Secret the controller may write.
type robotsTarget struct {
	index    int
	ref      quayv1alpha1.RobotSecretReference
	format   quayv1alpha1.RobotSecretFormat
	existing *corev1.Secret
}

// ensureOneRobot reconciles one spec.robots robot and its Secrets. It returns
// the Secrets no grant allows; a conflict is a *robotNotReady error.
func (r *OrganizationReconciler) ensureOneRobot(ctx context.Context, qc OrgClient, org *quayv1alpha1.Organization, want quayv1alpha1.OrganizationRobot, st *quayv1alpha1.OrganizationRobotStatus) (quayMutation, []quayv1alpha1.RobotSecretReference, error) {
	mutation := quayMutation{}
	username := st.Name
	var notGranted []quayv1alpha1.RobotSecretReference
	var conflict error
	var targets []robotsTarget
	for j := range st.Secrets {
		sec := &st.Secrets[j]
		ref := robotsStatusSecretRef(*sec)
		allowed, err := r.robotSecretGranted(ctx, org, ref)
		if err != nil {
			return mutation, notGranted, &robotError{err: err}
		}
		if !allowed {
			notGranted = append(notGranted, ref)
			deleted, err := r.deleteRobotSecret(ctx, org, ref)
			if err != nil {
				return mutation, notGranted, &robotError{err: err}
			}
			if deleted || sec.Delivered {
				// The grant went away since the withdraw step: regenerate the
				// token now, so the Secrets still delivered get the new one.
				sec.Delivered = false
				m, err := r.revokeRobotToken(ctx, qc, org, username)
				mutation = mutation.or(m)
				if err != nil {
					st.TokenRevocationPending = true
					return mutation, notGranted, &robotError{err: err}
				}
				st.TokenFingerprint = ""
				for k := range st.Secrets {
					st.Secrets[k].Delivered = false
				}
			}
			continue
		}
		existing, err := r.getRobotSecret(ctx, ref)
		if err != nil {
			return mutation, notGranted, &robotError{err: err}
		}
		if existing != nil && !robotSecretOwned(existing, org) {
			if conflict == nil {
				conflict = &robotNotReady{
					reason:  quayv1alpha1.ReasonRobotSecretConflict,
					message: fmt.Sprintf("Secret %s/%s exists and was not written for this Organization (annotation %s does not name it); refusing to overwrite it", ref.Namespace, ref.Name, robotOwnerAnnotation),
				}
			}
			continue
		}
		targets = append(targets, robotsTarget{index: j, ref: ref, format: sec.Format, existing: existing})
	}
	if len(targets) == 0 {
		// Make no credential that could not be delivered.
		return mutation, notGranted, conflict
	}

	robot, m, err := r.ensureRobot(ctx, qc, org, want.Name)
	mutation = mutation.or(m)
	if err != nil {
		return mutation, notGranted, err
	}
	m, err = r.ensureRobotRepositoryGrants(ctx, qc, org, username, string(want.Role))
	mutation = mutation.or(m)
	if err != nil {
		return mutation, notGranted, &robotError{err: err}
	}
	m, err = r.ensureRobotPrototype(ctx, qc, org, username, string(want.Role))
	mutation = mutation.or(m)
	if err != nil {
		return mutation, notGranted, &robotError{err: err}
	}

	registry := registryHostFrom(ctx)
	if registry == "" {
		return mutation, notGranted, robotErrorf("no registry host for the Secrets of robot %q", username)
	}
	fingerprint := tokenFingerprint(robot.Token)
	if st.TokenFingerprint != "" && st.TokenFingerprint != fingerprint {
		// The token changed out of band: every copy is stale until rewritten.
		for k := range st.Secrets {
			st.Secrets[k].Delivered = false
		}
	}
	for _, t := range targets {
		content, err := robotsSecretContent(org, t.format, registry, username, robot.Token)
		if err != nil {
			return mutation, notGranted, &robotError{err: err}
		}
		if err := r.writeOwnedSecret(ctx, org, t.ref, t.existing, content, username); err != nil {
			var nr *robotNotReady
			if errors.As(err, &nr) {
				if conflict == nil {
					conflict = err
				}
				continue
			}
			return mutation, notGranted, &robotError{err: err}
		}
		st.Secrets[t.index].Delivered = true
		st.TokenFingerprint = fingerprint
	}
	return mutation, notGranted, conflict
}

// robotsSecretContent builds a spec.robots Secret in format.
func robotsSecretContent(org *quayv1alpha1.Organization, format quayv1alpha1.RobotSecretFormat, registry, username, token string) (ownedSecret, error) {
	out := ownedSecret{
		Type:        corev1.SecretTypeOpaque,
		Labels:      map[string]string{robotSecretLabel: "true"},
		OwnedLabels: []string{argoCDSecretTypeLabel, kargoCredTypeLabel},
		Annotations: map[string]string{
			robotOwnerAnnotation:       robotOwnerValue(org),
			robotNameAnnotation:        username,
			tokenFingerprintAnnotation: tokenFingerprint(token),
		},
	}
	switch robotSecretFormat(format) {
	case quayv1alpha1.RobotSecretFormatDockerConfigJSON:
		data, err := robotSecretData(registry, username, token)
		if err != nil {
			return out, err
		}
		out.Type = corev1.SecretTypeDockerConfigJson
		out.Data = data
	case quayv1alpha1.RobotSecretFormatArgoCD:
		out.Labels[argoCDSecretTypeLabel] = argoCDRepoCreds
		out.Data = map[string][]byte{
			"type":     []byte("oci"),
			"url":      []byte("oci://" + registry + "/" + org.Spec.Name + "/"),
			"username": []byte(username),
			"password": []byte(token),
		}
	case quayv1alpha1.RobotSecretFormatKargo:
		out.Labels[kargoCredTypeLabel] = kargoCredTypeImage
		out.Data = map[string][]byte{
			"repoURL":        []byte("^" + regexp.QuoteMeta(registry+"/"+org.Spec.Name+"/")),
			"repoURLIsRegex": []byte("true"),
			"username":       []byte(username),
			"password":       []byte(token),
		}
	default:
		return out, fmt.Errorf("unknown robot Secret format %q", format)
	}
	return out, nil
}

// robotsReadyMessage is the RobotsReady True message.
func robotsReadyMessage(org *quayv1alpha1.Organization) string {
	parts := make([]string, 0, len(org.Spec.Robots))
	for _, want := range org.Spec.Robots {
		parts = append(parts, fmt.Sprintf("%s (%s, %d Secrets)", robotUsername(org.Spec.Name, want.Name), want.Role, len(want.Secrets)))
	}
	return "robots hold their roles on every repository and their credentials are delivered: " + strings.Join(parts, ", ")
}

// robotsSecretRefs lists every Secret spec.robots names or status.robots
// records.
func robotsSecretRefs(org *quayv1alpha1.Organization) []quayv1alpha1.RobotSecretReference {
	var refs []quayv1alpha1.RobotSecretReference
	for _, st := range org.Status.Robots {
		for _, sec := range st.Secrets {
			refs = append(refs, robotsStatusSecretRef(sec))
		}
	}
	for _, want := range org.Spec.Robots {
		for _, s := range want.Secrets {
			refs = append(refs, robotsSecretRef(s))
		}
	}
	return refs
}

// robotsUsernames lists every robot spec.robots declares or status.robots
// records.
func robotsUsernames(org *quayv1alpha1.Organization) []string {
	var names []string
	for _, st := range org.Status.Robots {
		names = append(names, st.Name)
	}
	for _, want := range org.Spec.Robots {
		names = append(names, robotUsername(org.Spec.Name, want.Name))
	}
	return names
}
