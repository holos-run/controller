package quay

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	k8sptr "k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	ctrlreconcile "sigs.k8s.io/controller-runtime/pkg/reconcile"

	quayv1alpha1 "go.holos.run/controller/api/quay/v1alpha1"
	ctrlshared "go.holos.run/controller/internal/controller/shared"
	"go.holos.run/controller/internal/quay"
)

// repositoryFinalizer guards Quay-side cleanup of the repository (and its
// repo_push notification): while it is present, deleting the Repository CR runs
// the finalizer before the CR is removed from the API server.
const repositoryFinalizer = "repository.quay.holos.run/finalizer"

// webhookTitlePrefix starts the repo_push notification title this controller
// manages. The actual title also includes the Repository UID so the title is a
// durable server-side ownership marker when status.webhookNotificationUUID is
// lost after a successful Quay create.
const webhookTitlePrefix = "holos-controller repo_push"

// webhookSecretResyncInterval is how often a Repository whose webhook URL comes
// from a urlSecretRef is re-reconciled, so a change to the referenced Secret's
// value is eventually picked up. The controller cannot watch Secrets (it holds
// get, not list/watch, and uses a non-caching reader), so this periodic requeue
// stands in for a Secret watch. The interval mirrors the Quay team-resync cadence
// used elsewhere in the platform.
const webhookSecretResyncInterval = 30 * time.Minute

const (
	repositoryOwnerMarkerPrefix  = "holos-owner: "
	repositoryOwnerMarkerCreated = "created"
	repositoryOwnerMarkerAdopted = "adopted"
)

// RepoClient is the seam the Repository reconciler drives Quay through: the
// subset of internal/quay.Client's organization-existence, repository, and
// notification operations the reconciler needs. Naming it an interface lets
// tests inject a fake without HTTP; the concrete *quay.Client satisfies it.
type RepoClient interface {
	// GetRepository fetches ns/repo; a missing repository returns an error for
	// which quay.IsNotFound reports true.
	GetRepository(ctx context.Context, ns, repo string) (*quay.Repository, error)
	// CreateRepository creates an image repository with the given visibility and
	// description.
	CreateRepository(ctx context.Context, ns, repo, visibility, description string) error
	// CreateRepositoryIfNotExists creates an image repository and treats an
	// already-present repository as success after a GET-confirmed race check.
	CreateRepositoryIfNotExists(ctx context.Context, ns, repo, visibility, description string) error
	// UpdateRepositoryVisibility sets the repository visibility.
	UpdateRepositoryVisibility(ctx context.Context, ns, repo, visibility string) error
	// UpdateRepositoryDescription sets the repository description.
	UpdateRepositoryDescription(ctx context.Context, ns, repo, description string) error
	// DeleteRepositoryIfExists deletes the repository, treating an already-absent
	// response as success (idempotent).
	DeleteRepositoryIfExists(ctx context.Context, ns, repo string) error

	// ListNotifications returns the repository's notifications so the reconciler
	// can find an existing repo_push webhook before creating one.
	ListNotifications(ctx context.Context, ns, repo string) ([]quay.Notification, error)
	// CreateNotification creates a repo_push webhook notification delivering to
	// url, labeled title.
	CreateNotification(ctx context.Context, ns, repo, url, title string) (*quay.Notification, error)
	// UpdateNotification updates an existing repo_push webhook notification by
	// uuid to deliver to url, labeled title.
	UpdateNotification(ctx context.Context, ns, repo, uuid, url, title string) error
	// ResetNotificationFailures starts a notification by uuid that Quay stopped
	// after repeated delivery failures.
	ResetNotificationFailures(ctx context.Context, ns, repo, uuid string) error
	// DeleteNotificationIfExists deletes the notification by uuid, treating an
	// already-absent response as success (idempotent).
	DeleteNotificationIfExists(ctx context.Context, ns, repo, uuid string) error
}

// RepoClientFactory builds a RepoClient from a resolved Quay credential and the
// CA bundle the Repository spec carries. The default factory (NewQuayRepoClient)
// returns a real *quay.Client trusting that bundle; tests substitute a factory
// that returns a fake. The caBundle comes from the spec (not the credential
// Secret), so it is a separate argument and is never folded into quayCredential.
type RepoClientFactory func(cred *quayCredential, caBundle []byte) RepoClient

// NewQuayRepoClient is the production RepoClientFactory: it builds a real
// internal/quay client from the credential's url and token, trusting the
// PEM-encoded caBundle (the in-cluster Quay registry's local-CA chain) in
// addition to the system store. An empty caBundle yields system trust only —
// unchanged behavior. A caBundle that contains no parseable certificate falls
// back to a system-trust client so a misconfigured bundle surfaces as the
// original x509 trust error on the Quay call rather than a silent nil client;
// the parse failure is logged.
func NewQuayRepoClient(cred *quayCredential, caBundle []byte) RepoClient {
	c, err := quay.NewClientWithCABundle(cred.url, cred.token, caBundle)
	if err != nil {
		log.Log.Error(err, "building Quay client with caBundle; falling back to system trust")
		return quay.NewClient(cred.url, cred.token, nil)
	}
	return c
}

// Compile-time assertion that the real Quay client satisfies the Repository
// reconciler's seam, so a signature drift in internal/quay is caught at build
// time.
var _ RepoClient = (*quay.Client)(nil)

// RepositoryReconciler reconciles a quay.holos.run Repository against the
// in-cluster Quay registry: it creates or updates the named repository inside an
// existing Organization, configures a repo_push webhook from spec.webhook (an
// inline url or a urlSecretRef), and on delete runs a finalizer that applies
// spec.deletionPolicy with ownership verification before deleting or releasing
// the external repository. Repository
// creation/configuration happens solely here; the Organization reconciler never
// touches repositories. Status follows the same Gateway-API convention as
// Organization (see conditions.go) and meaningful transitions emit Events.
type RepositoryReconciler struct {
	// Client is the manager's cached client for the Repository CR and status.
	client.Client
	// APIReader is the manager's non-caching reader, used to Get the credential
	// Secret (in the controller namespace) and the webhook URL Secret (in the
	// Repository's namespace) without a cluster-wide Secret cache.
	APIReader client.Reader
	// Recorder emits Kubernetes Events for created/updated/failed/deleted
	// transitions.
	Recorder record.EventRecorder
	// Namespace is the controller's own namespace, where credential Secrets are
	// resolved. Defaults to DefaultControllerNamespace via controllerNamespace().
	Namespace string
	// NewClient builds the Quay client from a resolved credential. Defaults to
	// NewQuayRepoClient; tests override it with a fake factory.
	NewClient RepoClientFactory
}

// +kubebuilder:rbac:groups=quay.holos.run,resources=repositories,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=quay.holos.run,resources=repositories/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=quay.holos.run,resources=repositories/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch

// Reconcile drives a Repository toward its desired state. Loop shape:
// fetch CR → ensure finalizer → on delete run Quay delete then remove finalizer →
// else resolve credential → confirm the owning Quay org exists (never create it,
// by design) → GetRepository (404 ⇒ create, else reconcile visibility/description) →
// resolve and reconcile the repo_push webhook → mark Ready/WebhookConfigured with
// observedGeneration → Status().Patch. Credential, org-not-ready, webhook, and
// Quay errors map to a False condition with an actionable reason; recoverable
// ones (missing credential/webhook Secret, org not yet ready) requeue.
func (r *RepositoryReconciler) Reconcile(ctx context.Context, req ctrl.Request) (result ctrl.Result, retErr error) {
	logger := log.FromContext(ctx)

	// Record the reconcile outcome (success/error) per kind for the custom
	// holos_controller_reconcile_total metric, alongside controller-runtime's
	// built-in reconcile metrics. retErr is the named return, so the deferred record
	// observes whatever error the reconcile ultimately returns regardless of which
	// path produced it.
	defer func() { recordReconcile(kindRepository, retErr) }()

	// Read the resource from the API server, not the cache: a cached copy can
	// lag the status the previous reconcile wrote, and a status computed from it
	// would overwrite that write.
	repo := &quayv1alpha1.Repository{}
	if err := r.APIReader.Get(ctx, req.NamespacedName, repo); err != nil {
		// Not found: the CR was deleted and its finalizer already ran.
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	// Deletion path: run the finalizer (delete the Quay repo) then drop it.
	if !repo.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, repo)
	}

	// Ensure the finalizer is present before any Quay work so a racing delete
	// still triggers cleanup.
	if controllerutil.AddFinalizer(repo, repositoryFinalizer) {
		if err := r.Update(ctx, repo); err != nil {
			return ctrl.Result{}, fmt.Errorf("adding finalizer: %w", err)
		}
		// RequeueAfter a negligible delay (not the deprecated Result.Requeue)
		// re-enqueues the fresh object promptly without staticcheck SA1019.
		return ctrl.Result{RequeueAfter: requeueImmediately}, nil
	}

	return r.reconcileNormal(ctx, logger, repo)
}

// reconcileNormal resolves the credential, resolves the owning Quay org through
// the Organization CR, creates or updates the Quay repository, reconciles the
// webhook, and updates status.
func (r *RepositoryReconciler) reconcileNormal(ctx context.Context, logger logr.Logger, repo *quayv1alpha1.Repository) (ctrl.Result, error) {
	cred, err := resolveCredential(ctx, r.APIReader, r.Namespace, repo.Spec.CredentialsSecretRef)
	if err != nil {
		return r.handleCredentialError(ctx, repo, err)
	}

	// Reject an invalid spec.caBundle up front so a malformed bundle surfaces as
	// a failed reconcile (Ready=False) rather than silently falling back to
	// system trust and possibly reporting Ready=True for an unhonored spec.
	if err := quay.ValidateCABundle(repo.Spec.CABundle); err != nil {
		res, failErr := r.fail(ctx, repo, err, false)
		if failErr != nil {
			return res, ctrlreconcile.TerminalError(failErr)
		}
		return res, nil
	}

	qc := r.NewClient(cred, repo.Spec.CABundle)

	// Resolve the Quay org name through the Organization CR named by
	// spec.organizationRef in this Repository's namespace — never trust the ref as
	// a Quay org name directly. This binds the Repository to a Quay org a
	// same-namespace Organization resource has claimed, so the controller's
	// superuser credential cannot be used to write into an arbitrary org by string.
	// The Repository reconciler never creates the org; it requeues until the
	// Organization CR exists and is Ready.
	quayOrg, result, handled, err := r.resolveQuayOrg(ctx, repo)
	if handled {
		return result, err
	}

	// Create the repository or reconcile its visibility/description drift.
	repoMutation, err := r.ensureRepository(ctx, qc, repo, quayOrg)
	if err != nil {
		if isRepositoryConflict(err) {
			return r.repositoryConflict(ctx, logger, repo, err.Error(), repoMutation.Mutated)
		}
		if repoMutation.Mutated {
			r.stampMutation(repo, repoMutation.HealedDrift)
		}
		return r.fail(ctx, repo, err, repoMutation.Mutated)
	}

	// Reconcile the repo_push webhook (if any). A recoverable webhook-URL Secret
	// miss sets WebhookConfigured=False and requeues without failing the whole
	// reconcile; an invalid spec.webhook is a terminal (no-requeue) condition.
	// Either of those is "handled": the webhook step already wrote the
	// terminal/recoverable status, so the success path must not run and overwrite
	// it with Ready=True. On the success path, succeed() writes the staged
	// WebhookConfigured condition together with lastValidatedTime.
	handled, webhookMutation, result, err := r.reconcileWebhook(ctx, logger, qc, repo, quayOrg, repoMutation)
	if handled {
		return result, err
	}

	mutation := repoMutation.or(webhookMutation)
	if mutation.Mutated {
		r.stampMutation(repo, mutation.HealedDrift)
	}
	now := metav1.Now()
	repo.Status.LastValidatedTime = &now

	res, err := r.succeed(ctx, logger, repo)
	if err != nil {
		return res, err
	}

	// The controller resolves only the specific webhook-URL Secret a CR names, via
	// a non-caching get (no cluster-wide Secret informer — the RBAC grants Secrets
	// get only, not list/watch), so it cannot watch Secrets to be woken on a value
	// change. For a urlSecretRef-backed webhook, periodically requeue so a later
	// change to the Secret's value is picked up and re-pushed to Quay. An inline or
	// absent webhook needs no resync — its desired URL lives entirely in the spec,
	// which already triggers reconciliation on change.
	if usesWebhookSecretRef(repo) {
		res.RequeueAfter = webhookSecretResyncInterval
	}
	return res, nil
}

// usesWebhookSecretRef reports whether the Repository's webhook draws its URL
// from a urlSecretRef (rather than an inline url or no webhook at all).
func usesWebhookSecretRef(repo *quayv1alpha1.Repository) bool {
	return repo.Spec.Webhook != nil && repo.Spec.Webhook.URLSecretRef != nil
}

// resolveQuayOrg resolves the Quay organization name the Repository writes into
// by fetching the Organization CR named by spec.organizationRef in the
// Repository's own namespace and reading its spec.name. It returns the Quay org
// name when the Organization CR exists and is Ready; otherwise it records an
// OrganizationNotReady condition, requeues, and reports handled=true so the
// caller returns immediately.
//
// Going through the CR (rather than treating organizationRef as a Quay org name)
// is the security boundary: a Repository may only target a Quay org that a
// same-namespace Organization resource has claimed, so the controller's
// superuser credential cannot create/update repos or webhooks in an arbitrary
// org named by an unprivileged string.
func (r *RepositoryReconciler) resolveQuayOrg(ctx context.Context, repo *quayv1alpha1.Repository) (quayOrg string, result ctrl.Result, handled bool, err error) {
	org := &quayv1alpha1.Organization{}
	key := client.ObjectKey{Namespace: repo.Namespace, Name: repo.Spec.OrganizationRef}
	if getErr := r.Get(ctx, key, org); getErr != nil {
		if apierrors.IsNotFound(getErr) {
			res, e := r.handleOrgNotReady(ctx, repo,
				fmt.Sprintf("Organization %q (spec.organizationRef) not found in namespace %q", repo.Spec.OrganizationRef, repo.Namespace))
			return "", res, true, e
		}
		// Transient API error reading the CR: requeue with backoff without
		// stamping a misleading reason.
		return "", ctrl.Result{}, true, fmt.Errorf("reading Organization %q: %w", repo.Spec.OrganizationRef, getErr)
	}

	if !meta.IsStatusConditionTrue(org.Status.Conditions, quayv1alpha1.ConditionReady) || org.Status.ObservedGeneration != org.Generation {
		res, e := r.handleOrgNotReady(ctx, repo,
			fmt.Sprintf("Organization %q is not Ready yet", repo.Spec.OrganizationRef))
		return "", res, true, e
	}

	return org.Spec.Name, ctrl.Result{}, false, nil
}

// ensureRepository creates the Quay repository when absent, otherwise corrects
// visibility and description drift. quayOrg is the resolved Quay organization
// name (Organization.spec.name). On first create it records the provisioned Quay
// path in status so the finalizer can delete exactly it. Visibility is compared
// against Quay's GET boolean is_public; description is compared against the spec.
func (r *RepositoryReconciler) ensureRepository(ctx context.Context, qc RepoClient, repo *quayv1alpha1.Repository, quayOrg string) (quayMutation, error) {
	mutation := quayMutation{}
	ns := quayOrg
	name := repo.Spec.Name
	visibility := string(repo.Spec.Visibility)
	createdDescription := repositoryMarkedDescription(repo, true)

	current, err := qc.GetRepository(ctx, ns, name)
	// A NotFound is an expected branch (the create path), not a Quay-API failure.
	recordQuayAPI(opGetRepository, ignoreNotFound(err))
	if quay.IsNotFound(err) {
		createErr := qc.CreateRepositoryIfNotExists(ctx, ns, name, visibility, createdDescription)
		recordQuayAPI(opCreateRepository, createErr)
		if createErr != nil {
			return mutation, fmt.Errorf("creating Quay repository %s/%s: %w", ns, name, createErr)
		}
		current, err = qc.GetRepository(ctx, ns, name)
		recordQuayAPI(opGetRepository, err)
		if err != nil {
			return quayMutation{Mutated: true}, fmt.Errorf("getting Quay repository %s/%s after create: %w", ns, name, err)
		}
		if ownership, ok := repositoryDescriptionOwnership(current.Description); ok && ownership.Token == repositoryOwnerToken(repo) && ownership.Created {
			repo.Status.QuayRepository = ns + "/" + name
			setRepositoryStatusCreated(repo, true)
			return quayMutation{Mutated: true}, nil
		}
		// CreateRepositoryIfNotExists may have confirmed a concurrent winner. Run
		// the same claim decision as any other pre-existing repository.
		mutation = quayMutation{}
	}
	if err != nil {
		return mutation, fmt.Errorf("getting Quay repository %s/%s: %w", ns, name, err)
	}
	repo.Status.QuayRepository = ns + "/" + name
	ownership, hasOwnership := repositoryDescriptionOwnership(current.Description)
	switch {
	case hasOwnership && ownership.Token == repositoryOwnerToken(repo):
		if repo.Status.Created == nil || *repo.Status.Created != ownership.Created {
			setRepositoryStatusCreated(repo, ownership.Created)
		}
	case hasOwnership:
		return mutation, newRepositoryConflictError(ns, name, "ownership marker mismatch")
	case repositoryStatusCreated(repo):
		err := qc.UpdateRepositoryDescription(ctx, ns, name, createdDescription)
		recordQuayAPI(opUpdateRepository, err)
		if err != nil {
			return mutation, fmt.Errorf("stamping ownership marker on Quay repository %s/%s: %w", ns, name, err)
		}
		current.Description = createdDescription
		mutation = mutation.or(quayMutation{Mutated: true})
	case repo.Status.Created != nil && !*repo.Status.Created:
		adoptedDescription := repositoryMarkedDescription(repo, false)
		err := qc.UpdateRepositoryDescription(ctx, ns, name, adoptedDescription)
		recordQuayAPI(opUpdateRepository, err)
		if err != nil {
			return mutation, fmt.Errorf("restoring adopted ownership marker on Quay repository %s/%s: %w", ns, name, err)
		}
		current.Description = adoptedDescription
		mutation = mutation.or(quayMutation{Mutated: true})
	case repo.Spec.Adopt:
		setRepositoryStatusCreated(repo, false)
		adoptedDescription := repositoryMarkedDescription(repo, false)
		err := qc.UpdateRepositoryDescription(ctx, ns, name, adoptedDescription)
		recordQuayAPI(opUpdateRepository, err)
		if err != nil {
			return mutation, fmt.Errorf("claiming existing Quay repository %s/%s: %w", ns, name, err)
		}
		current.Description = adoptedDescription
		mutation = mutation.or(quayMutation{Mutated: true})
	default:
		return mutation, newRepositoryConflictError(ns, name, "already exists and was not created by this resource; set spec.adopt to claim it")
	}
	desiredDescription := repositoryMarkedDescription(repo, repositoryStatusCreated(repo))

	// Repository exists: correct drift. Quay returns visibility as the boolean
	// is_public on GET, so map the desired public/private to that to compare.
	wantPublic := repo.Spec.Visibility == quayv1alpha1.RepositoryVisibilityPublic
	if current.IsPublic != wantPublic {
		err := qc.UpdateRepositoryVisibility(ctx, ns, name, visibility)
		recordQuayAPI(opUpdateRepository, err)
		if err != nil {
			return mutation, fmt.Errorf("updating Quay repository %s/%s visibility: %w", ns, name, err)
		}
		mutation = mutation.or(quayMutation{Mutated: true, HealedDrift: repositoryReady(repo)})
	}
	if current.Description != desiredDescription {
		err := qc.UpdateRepositoryDescription(ctx, ns, name, desiredDescription)
		recordQuayAPI(opUpdateRepository, err)
		if err != nil {
			return mutation, fmt.Errorf("updating Quay repository %s/%s description: %w", ns, name, err)
		}
		mutation = mutation.or(quayMutation{Mutated: true, HealedDrift: repositoryReady(repo)})
	}
	return mutation, nil
}

// reconcileWebhook ensures the repository has exactly one repo_push notification
// matching the resolved webhook URL. When spec.webhook is unset the repository is
// intentionally webhookless: WebhookConfigured is set False (reason
// WebhookNotConfigured) and existing controller-managed repo_push notifications
// are removed.
//
// It returns handled=true when the webhook step itself owns the reconcile
// outcome — an invalid spec.webhook (terminal condition, no requeue) or a
// recoverable webhook-URL miss (requeue), or a Quay/API error — so the caller
// returns immediately without running the success path that would overwrite the
// status it just wrote. On a clean configuration (webhook programmed, or no
// webhook desired) it returns handled=false, leaving the WebhookConfigured
// condition staged for the caller's single Status().Patch via succeed().
func (r *RepositoryReconciler) reconcileWebhook(ctx context.Context, logger logr.Logger, qc RepoClient, repo *quayv1alpha1.Repository, quayOrg string, priorMutation quayMutation) (handled bool, webhookMutation quayMutation, result ctrl.Result, err error) {
	ns := quayOrg
	name := repo.Spec.Name

	if repo.Spec.Webhook == nil {
		// No webhook desired: drop the recorded repo_push notification (e.g.
		// spec.webhook was removed) and record the intentional absence. This is a
		// clean state — fall through to succeed() so Ready is set.
		mutation, err := r.removeRecordedWebhook(ctx, qc, repo, ns, name)
		if err != nil {
			combined := priorMutation.or(mutation)
			if combined.Mutated {
				r.stampMutation(repo, combined.HealedDrift)
			}
			return true, mutation, ctrl.Result{}, r.failErr(ctx, repo, err, combined.Mutated)
		}
		setWebhookCondition(&repo.Status.Conditions, metav1.ConditionFalse,
			quayv1alpha1.ReasonWebhookNotConfigured, "no webhook configured", repo.Generation)
		return false, mutation, ctrl.Result{}, nil
	}

	url, resolveErr := resolveWebhookURL(ctx, r.APIReader, repo.Namespace, repo.Spec.Webhook)
	if resolveErr != nil {
		if priorMutation.Mutated {
			r.stampMutation(repo, priorMutation.HealedDrift)
		}
		switch {
		case isInvalidWebhook(resolveErr):
			// Terminal: a spec change re-triggers reconciliation. Set a False
			// condition and do not requeue.
			res, e := r.handleWebhookCondition(ctx, repo, quayv1alpha1.ReasonInvalidWebhook, resolveErr.Error(), false, priorMutation.Mutated)
			return true, quayMutation{}, res, e
		case isWebhookURLNotFound(resolveErr):
			// Recoverable: requeue (error) so a later-created Secret takes effect.
			res, e := r.handleWebhookCondition(ctx, repo, quayv1alpha1.ReasonWebhookURLNotFound, resolveErr.Error(), true, priorMutation.Mutated)
			return true, quayMutation{}, res, e
		default:
			// Transient API error reading the Secret: requeue with backoff.
			res, e := r.handleWebhookCondition(ctx, repo, quayv1alpha1.ReasonWebhookURLReadError, resolveErr.Error(), true, priorMutation.Mutated)
			return true, quayMutation{}, res, e
		}
	}

	mutation, err := r.ensureWebhook(ctx, qc, repo, ns, name, url, repositoryReady(repo))
	if err != nil {
		// Quay's error body for a webhook call can echo the submitted config,
		// including the target URL. For a secret-backed URL that value is sensitive
		// (the hard-to-guess Kargo receiver URL is held in a Secret precisely so it
		// is not exposed), so redact it before the error reaches the status
		// condition that failErr writes. The returned (unredacted) error still
		// drives requeue/backoff and is logged internally.
		combined := priorMutation.or(mutation)
		if combined.Mutated {
			r.stampMutation(repo, combined.HealedDrift)
		}
		return true, mutation, ctrl.Result{}, r.failErr(ctx, repo, redactWebhookURL(err, repo, url), combined.Mutated)
	}

	// Do not put the resolved URL in the status message when it came from a
	// urlSecretRef: that URL is deliberately secret (e.g. Kargo's hard-to-guess
	// receiver URL is held in a Secret precisely so it is not exposed), and status
	// is readable by anyone with get on the Repository. An inline url is already
	// in the spec, so echoing it is no additional disclosure.
	message := "repo_push webhook configured"
	if !usesWebhookSecretRef(repo) {
		message = fmt.Sprintf("repo_push webhook configured to %s", url)
	}
	setWebhookCondition(&repo.Status.Conditions, metav1.ConditionTrue,
		quayv1alpha1.ReasonWebhookConfigured, message, repo.Generation)
	logger.V(1).Info("reconciled webhook", "repository", ns+"/"+name)
	return false, mutation, ctrl.Result{}, nil
}

// redactWebhookURL scrubs a secret-backed webhook URL out of an error before it
// is written into a status condition. When the Repository's webhook URL came from
// a urlSecretRef, any occurrence of url in err's message is replaced with
// "[redacted]" so a Quay error body that echoes the submitted config cannot leak
// the hard-to-guess receiver URL into status (which is broadly readable). It also
// redacts long URL prefixes because APIError bounds response bodies before this
// controller-level redaction runs, so a truncated Quay echo can contain only the
// front of the secret URL. For an inline URL — already present in the spec — the
// error is returned unchanged.
func redactWebhookURL(err error, repo *quayv1alpha1.Repository, url string) error {
	if err == nil || url == "" || !usesWebhookSecretRef(repo) {
		return err
	}
	msg := err.Error()
	redacted := strings.ReplaceAll(msg, url, "[redacted]")
	for prefixLen := len(url) - 1; prefixLen >= 16; prefixLen-- {
		prefix := url[:prefixLen]
		redacted = strings.ReplaceAll(redacted, prefix, "[redacted]")
	}
	if redacted == msg {
		return err
	}
	return fmt.Errorf("%s", redacted)
}

// repositoryWebhookTitle is the durable server-side marker for the webhook this
// Repository owns.
func repositoryWebhookTitle(repo *quayv1alpha1.Repository) string {
	return webhookTitlePrefix + " " + repositoryOwnerToken(repo)
}

// isManagedWebhook reports whether a notification has the shape and UID-bearing
// title this Repository creates.
func isManagedWebhook(repo *quayv1alpha1.Repository, n quay.Notification) bool {
	return n.Event == quay.EventRepoPush && n.Method == quay.MethodWebhook && n.Title == repositoryWebhookTitle(repo)
}

func isControllerWebhook(n quay.Notification) bool {
	return n.Event == quay.EventRepoPush && n.Method == quay.MethodWebhook && strings.HasPrefix(n.Title, webhookTitlePrefix+" ")
}

// ensureWebhook makes the controller-managed repo_push webhook notifications
// converge on exactly one recorded notification delivering to url. Deletion is
// gated by the Repository's UID-bearing title and recorded UUID. During explicit
// adoption, an exact URL match with the controller title prefix can be re-titled
// to this Repository's UID-bearing title so an orphan-then-adopt transfer does
// not create a duplicate webhook. A kept notification that Quay stopped after
// repeated delivery failures is started again.
func (r *RepositoryReconciler) ensureWebhook(ctx context.Context, qc RepoClient, repo *quayv1alpha1.Repository, ns, name, url string, repositoryPreviouslyReady bool) (quayMutation, error) {
	mutation := quayMutation{}
	notifications, err := qc.ListNotifications(ctx, ns, name)
	recordQuayAPI(opListNotifications, err)
	if err != nil {
		return mutation, fmt.Errorf("listing Quay notifications for %s/%s: %w", ns, name, err)
	}

	recordedUUID := repo.Status.WebhookNotificationUUID
	keepUUID := ""
	keepStopped := false
	for _, n := range notifications {
		if n.Config.URL == url && isManagedWebhook(repo, n) {
			keepUUID = n.UUID
			keepStopped = n.Stopped()
			repo.Status.WebhookNotificationUUID = n.UUID
			break
		}
	}
	for _, n := range notifications {
		if n.UUID == keepUUID {
			continue
		}
		if !isManagedWebhook(repo, n) && n.UUID != recordedUUID {
			if keepUUID == "" && recordedUUID == "" && repo.Spec.Adopt && n.Config.URL == url && isControllerWebhook(n) {
				updateErr := qc.UpdateNotification(ctx, ns, name, n.UUID, url, repositoryWebhookTitle(repo))
				recordQuayAPI(opUpdateNotification, updateErr)
				if updateErr != nil {
					return mutation, fmt.Errorf("claiming transferred Quay notification %s on %s/%s: %w", n.UUID, ns, name, updateErr)
				}
				keepUUID = n.UUID
				keepStopped = n.Stopped()
				repo.Status.WebhookNotificationUUID = n.UUID
				mutation = mutation.or(quayMutation{Mutated: true, HealedDrift: repositoryPreviouslyReady})
			}
			// Not recorded as ours and does not carry this resource's UID-bearing
			// title. Treat it as foreign.
			continue
		}
		// The recorded notification is stale, lacks this resource's UID-bearing title,
		// or is a duplicate owner-marked notification. Delete it before creating or
		// keeping the desired webhook.
		delErr := qc.DeleteNotificationIfExists(ctx, ns, name, n.UUID)
		recordQuayAPI(opDeleteNotification, delErr)
		if delErr != nil {
			return mutation, fmt.Errorf("deleting stale Quay notification %s on %s/%s: %w", n.UUID, ns, name, delErr)
		}
		if repo.Status.WebhookNotificationUUID == n.UUID {
			repo.Status.WebhookNotificationUUID = ""
		}
		mutation = mutation.or(quayMutation{Mutated: true, HealedDrift: repositoryPreviouslyReady})
	}
	if keepUUID != "" {
		if keepStopped {
			resetErr := qc.ResetNotificationFailures(ctx, ns, name, keepUUID)
			recordQuayAPI(opResetNotification, resetErr)
			if resetErr != nil {
				return mutation, fmt.Errorf("starting stopped Quay notification %s on %s/%s: %w", keepUUID, ns, name, resetErr)
			}
			mutation = mutation.or(quayMutation{Mutated: true, HealedDrift: repositoryPreviouslyReady})
		}
		return mutation, nil
	}

	created, err := qc.CreateNotification(ctx, ns, name, url, repositoryWebhookTitle(repo))
	recordQuayAPI(opCreateNotification, err)
	if err != nil {
		return mutation, fmt.Errorf("creating Quay repo_push webhook on %s/%s: %w", ns, name, err)
	}
	repo.Status.WebhookNotificationUUID = created.UUID
	return mutation.or(quayMutation{Mutated: true, HealedDrift: repositoryPreviouslyReady}), nil
}

// removeRecordedWebhook deletes the repo_push webhook notification recorded in
// status, and also deletes notifications carrying this Repository's UID-bearing
// title in case the UUID status write was lost. It leaves foreign notifications
// intact.
func (r *RepositoryReconciler) removeRecordedWebhook(ctx context.Context, qc RepoClient, repo *quayv1alpha1.Repository, ns, name string) (quayMutation, error) {
	mutation := quayMutation{}
	recordedUUID := repo.Status.WebhookNotificationUUID
	notifications, err := qc.ListNotifications(ctx, ns, name)
	// A repository that no longer exists has no notifications to clean up; its
	// NotFound is an expected branch, not a Quay-API failure.
	recordQuayAPI(opListNotifications, ignoreNotFound(err))
	if err != nil {
		if quay.IsNotFound(err) {
			return mutation, nil
		}
		return mutation, fmt.Errorf("listing Quay notifications for %s/%s: %w", ns, name, err)
	}
	for _, n := range notifications {
		if n.UUID != recordedUUID && !isManagedWebhook(repo, n) {
			continue
		}
		delErr := qc.DeleteNotificationIfExists(ctx, ns, name, n.UUID)
		recordQuayAPI(opDeleteNotification, delErr)
		if delErr != nil {
			return mutation, fmt.Errorf("deleting Quay notification %s on %s/%s: %w", n.UUID, ns, name, delErr)
		}
		mutation = mutation.or(quayMutation{Mutated: true})
	}
	repo.Status.WebhookNotificationUUID = ""
	return mutation, nil
}

// succeed stages Accepted/Programmed/Ready True and writes status on every
// successful validation so lastValidatedTime is persisted. Normal events and Info
// logs are emitted only when a condition's status, reason, or observedGeneration
// transitions.
func (r *RepositoryReconciler) succeed(ctx context.Context, logger logr.Logger, repo *quayv1alpha1.Repository) (ctrl.Result, error) {
	target := repo.Status.QuayRepository
	if target == "" {
		target = repo.Spec.OrganizationRef + "/" + repo.Spec.Name
	}
	message := fmt.Sprintf("reconciled Quay repository %s", target)
	beforeConditions := append([]metav1.Condition(nil), repo.Status.Conditions...)
	markReady(&repo.Status.Conditions, quayv1alpha1.ReasonReconciled, message, repo.Generation)
	conditionTransitioned := conditionsTransitioned(beforeConditions, repo.Status.Conditions, quayv1alpha1.ConditionAccepted, quayv1alpha1.ConditionProgrammed, quayv1alpha1.ConditionReady)
	if conditionTransitioned {
		r.Recorder.Event(repo, corev1.EventTypeNormal, quayv1alpha1.ReasonReconciled, message)
		logger.Info("reconciled Repository", "repository", target)
	}
	if err := r.updateStatus(ctx, repo); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: quayExternalResourceResync}, nil
}

func (r *RepositoryReconciler) stampMutation(repo *quayv1alpha1.Repository, healedDrift bool) {
	now, reason, drift := ctrlshared.MutationStamp(repo.Status.ObservedGeneration, repo.Generation, repositoryReady(repo), healedDrift)
	repo.Status.LastMutatedTime = &now
	repo.Status.LastMutationReason = quayv1alpha1.MutationReason(reason)
	if drift {
		repo.Status.LastDriftTime = &now
	}
}

func repositoryReady(repo *quayv1alpha1.Repository) bool {
	return ctrlshared.GenerationReady(repo.Status.Conditions, quayv1alpha1.ConditionReady, repo.Generation)
}

func repositoryStatusCreated(repo *quayv1alpha1.Repository) bool {
	return repo.Status.Created != nil && *repo.Status.Created
}

func setRepositoryStatusCreated(repo *quayv1alpha1.Repository, created bool) {
	repo.Status.Created = k8sptr.To(created)
}

func repositoryOwnerToken(repo *quayv1alpha1.Repository) string {
	return string(repo.UID)
}

func repositoryMarkedDescription(repo *quayv1alpha1.Repository, created bool) string {
	marker := repositoryOwnerMarker(repo, created)
	if repo.Spec.Description == "" {
		return marker
	}
	return repo.Spec.Description + "\n\n" + marker
}

func repositoryOwnerMarker(repo *quayv1alpha1.Repository, created bool) string {
	kind := repositoryOwnerMarkerAdopted
	if created {
		kind = repositoryOwnerMarkerCreated
	}
	return repositoryOwnerMarkerPrefix + kind + ":" + repositoryOwnerToken(repo)
}

type repositoryOwnership struct {
	Token   string
	Created bool
}

func repositoryDescriptionOwnership(description string) (repositoryOwnership, bool) {
	marker, ok := repositoryDescriptionMarker(description)
	if !ok {
		return repositoryOwnership{}, false
	}
	return parseRepositoryOwnerMarker(marker)
}

func repositoryDescriptionOwner(description string) string {
	ownership, ok := repositoryDescriptionOwnership(description)
	if !ok {
		return ""
	}
	return ownership.Token
}

func repositoryDescriptionWithoutOwner(description string) string {
	if _, ok := repositoryDescriptionOwnership(description); ok && strings.HasPrefix(description, repositoryOwnerMarkerPrefix) && !strings.Contains(description, "\n") {
		return ""
	}
	idx := strings.LastIndex(description, "\n\n"+repositoryOwnerMarkerPrefix)
	if idx < 0 {
		return description
	}
	if _, ok := parseRepositoryOwnerMarker(description[idx+2:]); !ok {
		return description
	}
	return description[:idx]
}

func repositoryDescriptionMarker(description string) (string, bool) {
	if strings.HasPrefix(description, repositoryOwnerMarkerPrefix) && !strings.Contains(description, "\n") {
		return description, true
	}
	idx := strings.LastIndex(description, "\n\n"+repositoryOwnerMarkerPrefix)
	if idx < 0 {
		return "", false
	}
	marker := description[idx+2:]
	if strings.Contains(marker, "\n") {
		return "", false
	}
	return marker, true
}

func parseRepositoryOwnerMarker(marker string) (repositoryOwnership, bool) {
	if !strings.HasPrefix(marker, repositoryOwnerMarkerPrefix) {
		return repositoryOwnership{}, false
	}
	payload := strings.TrimPrefix(marker, repositoryOwnerMarkerPrefix)
	kind, token, ok := strings.Cut(payload, ":")
	if !ok || token == "" || strings.Contains(token, "\n") {
		return repositoryOwnership{}, false
	}
	switch kind {
	case repositoryOwnerMarkerCreated:
		return repositoryOwnership{Token: token, Created: true}, true
	case repositoryOwnerMarkerAdopted:
		return repositoryOwnership{Token: token, Created: false}, true
	default:
		return repositoryOwnership{}, false
	}
}

type repositoryConflictError struct {
	ns, name, detail string
}

func (e repositoryConflictError) Error() string {
	return fmt.Sprintf("Quay repository %s/%s %s", e.ns, e.name, e.detail)
}

func newRepositoryConflictError(ns, name, detail string) error {
	return repositoryConflictError{ns: ns, name: name, detail: detail}
}

func isRepositoryConflict(err error) bool {
	var conflict repositoryConflictError
	return errors.As(err, &conflict)
}

// reconcileDelete runs the finalizer: it deletes created Quay repositories
// (which removes their notifications), releases adopted repositories after
// removing controller-owned notifications, then drops the finalizer so the CR is
// removed.
//
// The repository identity is taken from status.QuayRepository — the resolved
// <org>/<repo> path recorded when the repo was provisioned. When status is empty
// (a crash, or a status-write failure, may have raced between the Quay create and
// the status persist, so an empty status does NOT prove the repo is absent) it
// falls back to re-resolving the identity from the immutable spec.name plus the
// Organization CR's spec.name. Because both inputs are immutable/stable, the
// fallback reconstructs exactly the same path, so the finalizer never leaks a
// repository a crash left behind. Only when neither status nor the Organization
// CR yields an identity (the org CR is gone, so the Quay path is unaddressable)
// does it drop the finalizer — there is nothing it can act on.
//
// A Quay error during delete fails the reconcile and requeues, so the finalizer
// is not removed until cleanup succeeds. A missing credential during delete also
// requeues rather than stranding the CR with the repository still in Quay.
func (r *RepositoryReconciler) reconcileDelete(ctx context.Context, repo *quayv1alpha1.Repository) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(repo, repositoryFinalizer) {
		return ctrl.Result{}, nil
	}

	ns, name, ok := splitQuayRepository(repo.Status.QuayRepository)
	if !ok {
		// Status did not record a provisioned path. Re-resolve from the immutable
		// spec + Organization CR so a crash between create and the status write
		// cannot orphan a real Quay repository.
		resolvedNs, resolvedName, resolveOK, err := r.resolveDeleteIdentity(ctx, repo)
		if err != nil {
			// A transient API error reading the Organization must NOT be mistaken
			// for an unresolvable identity — dropping the finalizer here would leak
			// the Quay repo. Requeue with backoff and retry.
			return ctrl.Result{}, err
		}
		if !resolveOK {
			// The Organization CR is genuinely gone: the Quay path is
			// unaddressable, so there is nothing to delete. Release the CR.
			return r.removeFinalizer(ctx, repo)
		}
		ns, name = resolvedNs, resolvedName
	}

	cred, err := resolveCredential(ctx, r.APIReader, r.Namespace, repo.Spec.CredentialsSecretRef)
	if err != nil {
		return r.handleCredentialError(ctx, repo, err)
	}

	// A malformed spec.caBundle must not be silently ignored on the delete path
	// either: fail (requeue) rather than build a system-trust client that does
	// not honor the spec, keeping the finalizer until the bundle is corrected.
	if err := quay.ValidateCABundle(repo.Spec.CABundle); err != nil {
		r.Recorder.Event(repo, corev1.EventTypeWarning, quayv1alpha1.ReasonQuayError, err.Error())
		return ctrl.Result{}, err
	}

	qc := r.NewClient(cred, repo.Spec.CABundle)
	ownership, exists, err := r.repositoryRemoteOwnership(ctx, qc, repo, ns, name)
	if err != nil {
		r.Recorder.Event(repo, corev1.EventTypeWarning, quayv1alpha1.ReasonQuayError,
			fmt.Sprintf("verifying ownership marker for Quay repository %s/%s: %v", ns, name, err))
		return ctrl.Result{}, fmt.Errorf("verifying ownership marker for Quay repository %s/%s: %w", ns, name, err)
	}
	if !exists {
		r.Recorder.Event(repo, corev1.EventTypeNormal, quayv1alpha1.ReasonReleased,
			fmt.Sprintf("released Quay repository %s/%s without deleting (repository already absent)", ns, name))
		return r.removeFinalizer(ctx, repo)
	}
	owns := ownership.Token == repositoryOwnerToken(repo)
	deleteAllowed := false
	if repo.Status.Created != nil {
		deleteAllowed = *repo.Status.Created && owns && ownership.Created
	} else {
		deleteAllowed = owns && ownership.Created
	}
	if repo.Spec.DeletionPolicy == quayv1alpha1.DeletionPolicyDelete && owns {
		deleteAllowed = true
	}
	if repo.Spec.DeletionPolicy == quayv1alpha1.DeletionPolicyOrphan {
		return r.orphanRepositoryWithClient(ctx, repo, qc, ns, name)
	}
	if !deleteAllowed {
		if owns {
			return r.releaseRepositoryWithClient(ctx, repo, qc, ns, name)
		}
		mutation, err := r.removeRecordedWebhook(ctx, qc, repo, ns, name)
		if err != nil {
			if mutation.Mutated {
				r.stampMutation(repo, false)
				if statusErr := r.updateStatus(ctx, repo); statusErr != nil {
					return ctrl.Result{}, statusErr
				}
			}
			r.Recorder.Event(repo, corev1.EventTypeWarning, quayv1alpha1.ReasonQuayError,
				fmt.Sprintf("removing managed webhooks for Quay repository %s/%s release: %v", ns, name, err))
			return ctrl.Result{}, fmt.Errorf("removing managed webhooks for Quay repository %s/%s release: %w", ns, name, err)
		}
		if mutation.Mutated {
			r.stampMutation(repo, false)
			if err := r.updateStatus(ctx, repo); err != nil {
				return ctrl.Result{}, err
			}
		}
		r.Recorder.Event(repo, corev1.EventTypeNormal, quayv1alpha1.ReasonReleased,
			fmt.Sprintf("released Quay repository %s/%s without deleting (ownership marker absent or foreign)", ns, name))
		return r.removeFinalizer(ctx, repo)
	}

	delErr := qc.DeleteRepositoryIfExists(ctx, ns, name)
	recordQuayAPI(opDeleteRepository, delErr)
	if delErr != nil {
		r.Recorder.Event(repo, corev1.EventTypeWarning, quayv1alpha1.ReasonQuayError,
			fmt.Sprintf("deleting Quay repository %s/%s: %v", ns, name, delErr))
		return ctrl.Result{}, fmt.Errorf("deleting Quay repository %s/%s: %w", ns, name, delErr)
	}

	r.Recorder.Event(repo, corev1.EventTypeNormal, "Deleted",
		fmt.Sprintf("deleted Quay repository %s/%s", ns, name))

	return r.removeFinalizer(ctx, repo)
}

func (r *RepositoryReconciler) orphanRepositoryWithClient(ctx context.Context, repo *quayv1alpha1.Repository, qc RepoClient, ns, name string) (ctrl.Result, error) {
	current, err := qc.GetRepository(ctx, ns, name)
	recordQuayAPI(opGetRepository, ignoreNotFound(err))
	if quay.IsNotFound(err) {
		r.Recorder.Event(repo, corev1.EventTypeNormal, quayv1alpha1.ReasonReleased,
			fmt.Sprintf("released Quay repository %s/%s without deleting (repository already absent)", ns, name))
		return r.removeFinalizer(ctx, repo)
	}
	if err != nil {
		r.Recorder.Event(repo, corev1.EventTypeWarning, quayv1alpha1.ReasonQuayError,
			fmt.Sprintf("reading Quay repository %s/%s for orphan release: %v", ns, name, err))
		return ctrl.Result{}, fmt.Errorf("reading Quay repository %s/%s for orphan release: %w", ns, name, err)
	}

	mutation := quayMutation{}
	ownership, ok := repositoryDescriptionOwnership(current.Description)
	if ok && ownership.Token == repositoryOwnerToken(repo) {
		releasedDescription := repositoryDescriptionWithoutOwner(current.Description)
		err := qc.UpdateRepositoryDescription(ctx, ns, name, releasedDescription)
		recordQuayAPI(opUpdateRepository, err)
		if err != nil {
			r.Recorder.Event(repo, corev1.EventTypeWarning, quayv1alpha1.ReasonQuayError,
				fmt.Sprintf("orphaning ownership marker for Quay repository %s/%s: %v", ns, name, err))
			return ctrl.Result{}, fmt.Errorf("orphaning ownership marker for Quay repository %s/%s: %w", ns, name, err)
		}
		mutation = mutation.or(quayMutation{Mutated: true})
	}
	if mutation.Mutated {
		r.stampMutation(repo, false)
		if err := r.updateStatus(ctx, repo); err != nil {
			return ctrl.Result{}, err
		}
	}
	r.Recorder.Event(repo, corev1.EventTypeNormal, quayv1alpha1.ReasonReleased,
		fmt.Sprintf("released Quay repository %s/%s without deleting (orphaned by deletionPolicy)", ns, name))
	return r.removeFinalizer(ctx, repo)
}

func (r *RepositoryReconciler) releaseRepositoryWithClient(ctx context.Context, repo *quayv1alpha1.Repository, qc RepoClient, ns, name string) (ctrl.Result, error) {
	current, err := qc.GetRepository(ctx, ns, name)
	recordQuayAPI(opGetRepository, ignoreNotFound(err))
	if quay.IsNotFound(err) {
		r.Recorder.Event(repo, corev1.EventTypeNormal, quayv1alpha1.ReasonReleased,
			fmt.Sprintf("released Quay repository %s/%s without deleting (repository already absent)", ns, name))
		return r.removeFinalizer(ctx, repo)
	}
	if err != nil {
		r.Recorder.Event(repo, corev1.EventTypeWarning, quayv1alpha1.ReasonQuayError,
			fmt.Sprintf("reading Quay repository %s/%s for release: %v", ns, name, err))
		return ctrl.Result{}, fmt.Errorf("reading Quay repository %s/%s for release: %w", ns, name, err)
	}
	mutation, err := r.removeRecordedWebhook(ctx, qc, repo, ns, name)
	if err != nil {
		if mutation.Mutated {
			r.stampMutation(repo, false)
			if statusErr := r.updateStatus(ctx, repo); statusErr != nil {
				return ctrl.Result{}, statusErr
			}
		}
		r.Recorder.Event(repo, corev1.EventTypeWarning, quayv1alpha1.ReasonQuayError,
			fmt.Sprintf("removing managed webhooks for Quay repository %s/%s release: %v", ns, name, err))
		return ctrl.Result{}, fmt.Errorf("removing managed webhooks for Quay repository %s/%s release: %w", ns, name, err)
	}
	if repositoryDescriptionOwner(current.Description) == repositoryOwnerToken(repo) {
		releasedDescription := repositoryDescriptionWithoutOwner(current.Description)
		err := qc.UpdateRepositoryDescription(ctx, ns, name, releasedDescription)
		recordQuayAPI(opUpdateRepository, err)
		if err != nil {
			if mutation.Mutated {
				r.stampMutation(repo, false)
				if statusErr := r.updateStatus(ctx, repo); statusErr != nil {
					return ctrl.Result{}, statusErr
				}
			}
			r.Recorder.Event(repo, corev1.EventTypeWarning, quayv1alpha1.ReasonQuayError,
				fmt.Sprintf("releasing ownership marker for Quay repository %s/%s: %v", ns, name, err))
			return ctrl.Result{}, fmt.Errorf("releasing ownership marker for Quay repository %s/%s: %w", ns, name, err)
		}
		mutation = mutation.or(quayMutation{Mutated: true})
	}
	if mutation.Mutated {
		r.stampMutation(repo, false)
		if err := r.updateStatus(ctx, repo); err != nil {
			return ctrl.Result{}, err
		}
	}
	r.Recorder.Event(repo, corev1.EventTypeNormal, quayv1alpha1.ReasonReleased,
		fmt.Sprintf("released Quay repository %s/%s without deleting (adopted, not created by this resource)", ns, name))
	return r.removeFinalizer(ctx, repo)
}

func (r *RepositoryReconciler) repositoryRemoteOwnership(ctx context.Context, qc RepoClient, repo *quayv1alpha1.Repository, ns, name string) (repositoryOwnership, bool, error) {
	current, err := qc.GetRepository(ctx, ns, name)
	recordQuayAPI(opGetRepository, ignoreNotFound(err))
	if quay.IsNotFound(err) {
		return repositoryOwnership{}, false, nil
	}
	if err != nil {
		return repositoryOwnership{}, false, err
	}
	ownership, _ := repositoryDescriptionOwnership(current.Description)
	return ownership, true, nil
}

// resolveDeleteIdentity reconstructs the Quay <org>/<repo> path for a Repository
// whose status.QuayRepository is empty, by resolving the Organization CR named by
// the (immutable) spec.organizationRef and combining its spec.name with the
// (immutable) spec.name.
//
// It distinguishes two non-resolution cases so the caller never leaks external
// state on a transient failure:
//   - ok=false, err=nil: the Organization CR is genuinely gone (NotFound) or
//     carries no spec.name, so the Quay path is permanently unaddressable and the
//     finalizer may be dropped.
//   - err!=nil: a transient API error reading the CR; the caller must requeue and
//     retry rather than assume there is nothing to delete.
func (r *RepositoryReconciler) resolveDeleteIdentity(ctx context.Context, repo *quayv1alpha1.Repository) (ns, name string, ok bool, err error) {
	org := &quayv1alpha1.Organization{}
	key := client.ObjectKey{Namespace: repo.Namespace, Name: repo.Spec.OrganizationRef}
	if getErr := r.Get(ctx, key, org); getErr != nil {
		if apierrors.IsNotFound(getErr) {
			return "", "", false, nil
		}
		return "", "", false, fmt.Errorf("reading Organization %q during finalize: %w", repo.Spec.OrganizationRef, getErr)
	}
	if org.Spec.Name == "" || repo.Spec.Name == "" {
		return "", "", false, nil
	}
	return org.Spec.Name, repo.Spec.Name, true, nil
}

// removeFinalizer drops the repository finalizer and persists the change so the
// API server can delete the CR.
func (r *RepositoryReconciler) removeFinalizer(ctx context.Context, repo *quayv1alpha1.Repository) (ctrl.Result, error) {
	controllerutil.RemoveFinalizer(repo, repositoryFinalizer)
	if err := r.Update(ctx, repo); err != nil {
		return ctrl.Result{}, fmt.Errorf("removing finalizer: %w", err)
	}
	return ctrl.Result{}, nil
}

// splitQuayRepository splits a recorded "org/repo" status.QuayRepository into its
// namespace and name. ok is false when the value is empty or malformed (no single
// slash), signaling there is no provisioned repository to act on.
func splitQuayRepository(qr string) (ns, name string, ok bool) {
	i := strings.IndexByte(qr, '/')
	if i <= 0 || i == len(qr)-1 || strings.IndexByte(qr[i+1:], '/') != -1 {
		return "", "", false
	}
	return qr[:i], qr[i+1:], true
}

// handleCredentialError maps a credential-resolution error to a reconcile
// result. A missing Secret/key sets a CredentialsNotFound condition (writing
// status + emitting a Warning only when changed) and requeues with the error.
// A transient API error reading the Secret requeues with backoff without
// stamping a misleading reason.
func (r *RepositoryReconciler) handleCredentialError(ctx context.Context, repo *quayv1alpha1.Repository, err error) (ctrl.Result, error) {
	if !isMissingCredential(err) {
		return ctrl.Result{}, err
	}
	if changed := markNotReady(&repo.Status.Conditions, quayv1alpha1.ReasonCredentialsNotFound, err.Error(), repo.Generation); changed {
		r.Recorder.Event(repo, corev1.EventTypeWarning, quayv1alpha1.ReasonCredentialsNotFound, err.Error())
		if statusErr := r.updateStatus(ctx, repo); statusErr != nil {
			return ctrl.Result{}, statusErr
		}
	}
	return ctrl.Result{}, err
}

// handleOrgNotReady records that the owning Organization (named by
// spec.organizationRef) is not resolvable/Ready and requeues. The Repository
// reconciler never creates the org; it waits for the Organization reconciler. The
// status write and event fire only when the condition changed, and RequeueAfter
// backstops the Organization watch.
func (r *RepositoryReconciler) handleOrgNotReady(ctx context.Context, repo *quayv1alpha1.Repository, message string) (ctrl.Result, error) {
	if changed := markNotReady(&repo.Status.Conditions, quayv1alpha1.ReasonOrganizationNotReady, message, repo.Generation); changed {
		r.Recorder.Event(repo, corev1.EventTypeWarning, quayv1alpha1.ReasonOrganizationNotReady, message)
		if statusErr := r.updateStatus(ctx, repo); statusErr != nil {
			return ctrl.Result{}, statusErr
		}
	}
	return ctrl.Result{RequeueAfter: requeueDependency}, nil
}

// handleWebhookCondition sets the WebhookConfigured condition False with the
// given reason and message and writes status when it changed. requeue selects
// whether the reconcile retries: a recoverable WebhookURLNotFound returns a
// nil-error dependency requeue so a later-created Secret takes effect; a terminal
// InvalidWebhook does not requeue.
func (r *RepositoryReconciler) handleWebhookCondition(ctx context.Context, repo *quayv1alpha1.Repository, reason, message string, requeue, extraChanged bool) (ctrl.Result, error) {
	webhookChanged := setWebhookCondition(&repo.Status.Conditions, metav1.ConditionFalse, reason, message, repo.Generation)
	// Also reflect the not-ready state on Ready so the headline condition is
	// not stuck True from a prior pass while the webhook is unconfigurable.
	readyChanged := markNotReady(&repo.Status.Conditions, reason, message, repo.Generation)
	changed := webhookChanged || readyChanged || extraChanged
	if changed {
		if webhookChanged || readyChanged {
			r.Recorder.Event(repo, corev1.EventTypeWarning, reason, message)
		}
		if statusErr := r.updateStatus(ctx, repo); statusErr != nil {
			return ctrl.Result{}, statusErr
		}
	}
	if requeue {
		if reason != quayv1alpha1.ReasonWebhookURLNotFound {
			return ctrl.Result{}, fmt.Errorf("%s", message)
		}
		return ctrl.Result{RequeueAfter: requeueDependency}, nil
	}
	return ctrl.Result{}, nil
}

// fail records a Quay error as a False condition + Warning event and returns the
// error so the request requeues with backoff. The status write and event are
// emitted only when the condition changed.
func (r *RepositoryReconciler) fail(ctx context.Context, repo *quayv1alpha1.Repository, err error, extraChanged bool) (ctrl.Result, error) {
	return ctrl.Result{}, r.failErr(ctx, repo, err, extraChanged)
}

// repositoryConflict records a terminal Conflict condition for a pre-existing
// repository this resource cannot claim. The conflict is not returned as an
// error, so the object waits for an operator-visible spec change instead of
// requeueing forever.
func (r *RepositoryReconciler) repositoryConflict(ctx context.Context, logger logr.Logger, repo *quayv1alpha1.Repository, message string, extraChanged bool) (ctrl.Result, error) {
	changed := setConflict(&repo.Status.Conditions, message, repo.Generation)
	changed = changed || extraChanged || repo.Status.ObservedGeneration != repo.Generation
	if !changed {
		return ctrl.Result{}, nil
	}
	r.Recorder.Event(repo, corev1.EventTypeWarning, quayv1alpha1.ReasonConflict, message)
	logger.Info("Repository conflict", "repository", repo.Status.QuayRepository)
	if err := r.updateStatus(ctx, repo); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

// failErr is the error-returning core of fail: it stamps a QuayError condition
// (when changed) and returns err for the caller to propagate as a requeue.
func (r *RepositoryReconciler) failErr(ctx context.Context, repo *quayv1alpha1.Repository, err error, extraChanged bool) error {
	conditionChanged := markNotReady(&repo.Status.Conditions, quayv1alpha1.ReasonQuayError, err.Error(), repo.Generation)
	if conditionChanged || extraChanged {
		if conditionChanged {
			r.Recorder.Event(repo, corev1.EventTypeWarning, quayv1alpha1.ReasonQuayError, err.Error())
		}
		if statusErr := r.updateStatus(ctx, repo); statusErr != nil {
			log.FromContext(ctx).Error(statusErr, "updating status after Quay error")
		}
	}
	return err
}

// updateStatus stamps observedGeneration and patches the status subresource from
// a live merge base. A NotFound (the CR was deleted concurrently) is ignored.
func (r *RepositoryReconciler) updateStatus(ctx context.Context, repo *quayv1alpha1.Repository) error {
	base := repo.DeepCopy()
	repo.Status.ObservedGeneration = repo.Generation
	return ctrlshared.PatchStatusFrom(ctx, r.APIReader, r.Client, base, repo, "Repository")
}

// SetupWithManager wires the reconciler into the manager: it watches Repository
// resources, defaults the namespace and client factory if unset, and obtains an
// event recorder.
//
// It deliberately does not watch Secrets: the controller resolves only the
// specific credential/webhook-URL Secrets a CR names, via a non-caching get (the
// RBAC grants Secrets get, not list/watch), so a Secret informer is neither
// available nor desired. A urlSecretRef-backed Repository instead requeues on
// webhookSecretResyncInterval (set on the reconcile result) so a later change to
// the referenced Secret's value is eventually re-pushed to Quay.
func (r *RepositoryReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if r.APIReader == nil {
		r.APIReader = mgr.GetAPIReader()
	}
	if r.Recorder == nil {
		r.Recorder = mgr.GetEventRecorderFor("repository-controller")
	}
	if r.Namespace == "" {
		r.Namespace = controllerNamespace()
	}
	if r.NewClient == nil {
		r.NewClient = NewQuayRepoClient
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&quayv1alpha1.Repository{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		// Re-enqueue repositories when their referenced Organization changes
		// (e.g. it transitions to Ready), so an OrganizationNotReady wait recovers
		// promptly rather than only on the dependency backoff.
		Watches(
			&quayv1alpha1.Organization{},
			handler.EnqueueRequestsFromMapFunc(r.repositoriesForOrganization),
		).
		Complete(r)
}

// repositoriesForOrganization maps a changed Organization to reconcile requests
// for every Repository in the same namespace that references it.
func (r *RepositoryReconciler) repositoriesForOrganization(ctx context.Context, obj client.Object) []ctrlreconcile.Request {
	org, ok := obj.(*quayv1alpha1.Organization)
	if !ok {
		return nil
	}
	var repos quayv1alpha1.RepositoryList
	if err := r.List(ctx, &repos, client.InNamespace(org.Namespace)); err != nil {
		log.FromContext(ctx).Error(err, "listing Repositories to map an Organization change")
		return nil
	}
	var requests []ctrlreconcile.Request
	for i := range repos.Items {
		repo := &repos.Items[i]
		if repo.Spec.OrganizationRef == org.Name {
			requests = append(requests, ctrlreconcile.Request{NamespacedName: types.NamespacedName{Namespace: repo.Namespace, Name: repo.Name}})
		}
	}
	return requests
}
