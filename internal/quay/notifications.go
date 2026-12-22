package quay

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

// Quay notification event and method values used by this controller. The
// reconcilers wire exactly one shape: a repo_push event delivered by webhook.
const (
	// EventRepoPush is the Quay notification event fired on a repository push.
	EventRepoPush = "repo_push"
	// MethodWebhook delivers a notification by POSTing to a webhook URL.
	MethodWebhook = "webhook"
	// maxNotificationFailures is the count of failed deliveries at which Quay
	// stops a notification. Quay counts each try, retries included, sets the
	// count back to zero on a delivery that succeeds, and queues nothing for a
	// notification at the limit, so a stopped one never recovers by itself
	// (Quay 3.17, data/model/notification.py, get_enabled_notification).
	maxNotificationFailures = 3
)

// Notification is a Quay repository notification (webhook). Only the fields the
// reconciler reads are decoded.
type Notification struct {
	// UUID is Quay's identifier for the notification, needed to delete it.
	UUID string `json:"uuid"`
	// Event is the triggering event, e.g. repo_push.
	Event string `json:"event"`
	// Method is the delivery method, e.g. webhook.
	Method string `json:"method"`
	// Title is the human-readable notification title.
	Title string `json:"title,omitempty"`
	// Config holds method-specific configuration; for a webhook it carries the
	// target url.
	Config NotificationConfig `json:"config"`
	// NumberOfFailures counts the deliveries that failed since the last one
	// that succeeded.
	NumberOfFailures int `json:"number_of_failures"`
}

// Stopped reports whether Quay has stopped delivering the notification after
// repeated failures. ResetNotificationFailures starts it again.
func (n Notification) Stopped() bool {
	return n.NumberOfFailures >= maxNotificationFailures
}

// NotificationConfig is the webhook delivery configuration: the target URL the
// repo_push event is POSTed to.
type NotificationConfig struct {
	// URL is the webhook target the notification is delivered to.
	URL string `json:"url"`
}

// createNotificationRequest is the POST .../notification/ body. eventConfig is
// required by Quay (empty for repo_push) and title labels the notification.
type createNotificationRequest struct {
	Event       string             `json:"event"`
	Method      string             `json:"method"`
	Config      NotificationConfig `json:"config"`
	EventConfig map[string]any     `json:"eventConfig"`
	Title       string             `json:"title,omitempty"`
}

func newNotificationRequest(url, title string) createNotificationRequest {
	return createNotificationRequest{
		Event:       EventRepoPush,
		Method:      MethodWebhook,
		Config:      NotificationConfig{URL: url},
		EventConfig: map[string]any{},
		Title:       title,
	}
}

// listNotificationsResponse is the GET .../notification/ envelope.
type listNotificationsResponse struct {
	Notifications []Notification `json:"notifications"`
}

// CreateNotification creates a repo_push webhook notification on repository
// ns/repo delivering to url, labeled title, via
// POST /api/v1/repository/{ns}/{repo}/notification/. It returns the created
// Notification (including the UUID Quay assigns).
func (c *Client) CreateNotification(ctx context.Context, ns, repo, url, title string) (*Notification, error) {
	req := newNotificationRequest(url, title)
	out := &Notification{}
	if err := c.doJSON(ctx, http.MethodPost, notificationsPath(ns, repo), req, out); err != nil {
		return nil, err
	}
	return out, nil
}

// UpdateNotification updates the repo_push webhook notification identified by
// uuid on repository ns/repo to deliver to url and carry title.
func (c *Client) UpdateNotification(ctx context.Context, ns, repo, uuid, webhookURL, title string) error {
	path := notificationsPath(ns, repo) + url.PathEscape(uuid)
	return c.doJSON(ctx, http.MethodPut, path, newNotificationRequest(webhookURL, title), nil)
}

// ResetNotificationFailures sets the count of failed deliveries of the
// notification identified by uuid on repository ns/repo back to zero, so Quay
// delivers a stopped notification again, via
// POST /api/v1/repository/{ns}/{repo}/notification/{uuid}.
func (c *Client) ResetNotificationFailures(ctx context.Context, ns, repo, uuid string) error {
	path := notificationsPath(ns, repo) + url.PathEscape(uuid)
	return c.doJSON(ctx, http.MethodPost, path, nil, nil)
}

// ListNotifications returns all notifications configured on repository ns/repo
// via GET /api/v1/repository/{ns}/{repo}/notification/. Reconcilers use it to
// find an existing repo_push webhook (matching on URL) before creating one, so
// re-runs do not pile up duplicates.
func (c *Client) ListNotifications(ctx context.Context, ns, repo string) ([]Notification, error) {
	out := &listNotificationsResponse{}
	if err := c.doJSON(ctx, http.MethodGet, notificationsPath(ns, repo), nil, out); err != nil {
		return nil, err
	}
	return out.Notifications, nil
}

// DeleteNotification deletes the notification identified by uuid on repository
// ns/repo via DELETE /api/v1/repository/{ns}/{repo}/notification/{uuid}. A
// missing notification is returned as an *APIError reporting IsNotFound; use
// DeleteNotificationIfExists to treat that as success.
func (c *Client) DeleteNotification(ctx context.Context, ns, repo, uuid string) error {
	path := notificationsPath(ns, repo) + url.PathEscape(uuid)
	return c.doJSON(ctx, http.MethodDelete, path, nil, nil)
}

// DeleteNotificationIfExists deletes the notification and returns nil when it is
// already absent, so the call is idempotent for cleanup and finalizer logic.
//
// Quay's delete-notification handler does not consistently use 404 for an
// unknown UUID: when the notification was already removed out of band it can
// respond 400 InvalidRequest. Because that 400 is generic, the wrapper confirms
// the UUID is absent with ListNotifications before treating it as success.
func (c *Client) DeleteNotificationIfExists(ctx context.Context, ns, repo, uuid string) error {
	err := c.DeleteNotification(ctx, ns, repo, uuid)
	if IsNotFound(err) {
		return nil
	}
	if isAmbiguousNotificationDelete(err) {
		notifications, listErr := c.ListNotifications(ctx, ns, repo)
		if listErr != nil {
			return fmt.Errorf("confirming notification %q absence after ambiguous delete: %w (delete error: %v)", uuid, listErr, err)
		}
		for _, notification := range notifications {
			if notification.UUID == uuid {
				return err
			}
		}
		return nil
	}
	return err
}

// notificationsPath builds the trailing-slash /api/v1/repository/{ns}/{repo}/notification/
// collection path; callers append a UUID for item operations.
func notificationsPath(ns, repo string) string {
	return repositoryPath(ns, repo) + "/notification/"
}
