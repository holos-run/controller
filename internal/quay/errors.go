package quay

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// APIError is returned for any non-2xx response from the Quay REST API. It
// carries the HTTP status code and the raw error body Quay returned so callers
// can both branch on the status (create-vs-update, idempotent re-create) and
// surface Quay's own diagnostic message.
//
// Reconcilers branch on IsNotFound (404) to decide create-vs-update and on
// IsConflict (409) to treat an already-exists response as success, which keeps
// create operations idempotent across re-runs.
type APIError struct {
	// StatusCode is the HTTP status code of the response.
	StatusCode int
	// Host is the Quay API host the request targeted.
	Host string
	// Method is the HTTP method of the request that failed.
	Method string
	// Path is the request path that failed.
	Path string
	// Message is the human-readable error message parsed from Quay's error
	// body, when one is present.
	Message string
	// Body is the bounded response body Quay returned. Long bodies are
	// truncated before they can flow into status condition messages.
	Body string
	// duplicate records Quay's non-409 already-exists signal while preserving
	// StatusCode as the wire status for operator diagnostics.
	duplicate bool
	// absent records Quay's non-404 not-found signal, such as the 400 its
	// robot endpoints answer for a missing robot, while preserving StatusCode
	// as the wire status for operator diagnostics.
	absent bool
}

// Error implements the error interface.
func (e *APIError) Error() string {
	msg := e.Message
	if msg == "" {
		msg = e.Body
	}
	prefix := "quay:"
	if e.Host != "" {
		prefix = "quay " + e.Host + ":"
	}
	return fmt.Sprintf("%s %s %s: unexpected status %d: %s", prefix, e.Method, e.Path, e.StatusCode, msg)
}

// IsNotFound reports whether the API responded 404 Not Found, or with another
// status an endpoint uses to say the resource does not exist (see
// mapAbsentRobotToNotFound). Reconcilers use this to branch between create and
// update.
func (e *APIError) IsNotFound() bool {
	return e.StatusCode == http.StatusNotFound || e.absent
}

// IsConflict reports whether the API responded with an already-exists status.
// Quay returns 409 Conflict (and, for some endpoints, 400 with a duplicate
// message) when the resource already exists; both map to a conflict so create
// operations can be treated as idempotent.
func (e *APIError) IsConflict() bool {
	return e.StatusCode == http.StatusConflict || e.duplicate
}

// IsNotFound reports whether err is an *APIError describing a 404 response.
// It unwraps the error chain, so it works on wrapped errors.
func IsNotFound(err error) bool {
	var ae *APIError
	if errors.As(err, &ae) {
		return ae.IsNotFound()
	}
	return false
}

func ignoreNotFound(err error) error {
	if IsNotFound(err) {
		return nil
	}
	return err
}

// IsOrganizationNotFound reports whether the API responded that the
// organization named in the request path does not exist. Quay 3.17 answers a
// robot request under a missing organization with HTTP 400
// {"message":"Organization does not exist: <org>"}.
//
// It is deliberately separate from IsNotFound: on a create path a missing
// organization means the organization still has to be made, so the request
// must fail rather than read as an absent child resource. A delete path may
// treat it as success, since nothing under a missing organization survives.
func (e *APIError) IsOrganizationNotFound() bool {
	return e.StatusCode == http.StatusBadRequest && isAbsentOrganizationMessage(e.Message, e.Body)
}

// IsOrganizationNotFound reports whether err is an *APIError saying the
// organization in the request path does not exist (see
// APIError.IsOrganizationNotFound). It unwraps the error chain.
func IsOrganizationNotFound(err error) bool {
	var ae *APIError
	if errors.As(err, &ae) {
		return ae.IsOrganizationNotFound()
	}
	return false
}

// IsConflict reports whether err is an *APIError describing an already-exists
// response (409 Conflict). It unwraps the error chain.
func IsConflict(err error) bool {
	var ae *APIError
	if errors.As(err, &ae) {
		return ae.IsConflict()
	}
	return false
}

// mapDuplicateToConflict normalizes Quay's already-exists signaling. Some
// endpoints (notably organization creation) report a duplicate not as 409 but
// as 400 with a message naming the conflict; this marks such an *APIError as a
// conflict while preserving the wire status for operator diagnostics. Any other
// error (including a genuine 409) is returned unchanged.
func mapDuplicateToConflict(err error) error {
	var ae *APIError
	if !errors.As(err, &ae) {
		return err
	}
	if ae.StatusCode == http.StatusBadRequest && isDuplicateMessage(ae.Message, ae.Body) {
		ae.duplicate = true
	}
	return err
}

// mapAbsentRobotToNotFound normalizes Quay's missing-robot signaling. Quay's
// robot endpoints raise NotFound for a missing robot, but Quay 3.17 answers it
// as HTTP 400 {"message":"Could not find robot with specified username"} rather
// than 404. This marks such an *APIError as not found while preserving the wire
// status; any other 400, such as a malformed request, still errors.
func mapAbsentRobotToNotFound(err error) error {
	var ae *APIError
	if !errors.As(err, &ae) {
		return err
	}
	if ae.StatusCode == http.StatusBadRequest && isAbsentRobotMessage(ae.Message, ae.Body) {
		ae.absent = true
	}
	return err
}

// isAbsentRobotMessage reports whether a Quay error message or body names a
// robot that does not exist.
func isAbsentRobotMessage(message, body string) bool {
	hay := strings.ToLower(message + " " + body)
	return strings.Contains(hay, "could not find robot")
}

// isAbsentOrganizationMessage reports whether a Quay error message or body says
// the organization does not exist.
func isAbsentOrganizationMessage(message, body string) bool {
	hay := strings.ToLower(message + " " + body)
	return strings.Contains(hay, "organization does not exist")
}

// isAmbiguousNotificationDelete reports whether err is an *APIError describing
// Quay's generic delete-notification 400. Callers must prove absence with
// ListNotifications before treating it as success.
func isAmbiguousNotificationDelete(err error) bool {
	var ae *APIError
	if !errors.As(err, &ae) {
		return false
	}
	if ae.StatusCode != http.StatusBadRequest {
		return false
	}
	hay := strings.ToLower(ae.Message + " " + ae.Body)
	return strings.Contains(hay, "invalidrequest") ||
		strings.Contains(hay, "invalid request") ||
		strings.Contains(hay, "no notification") ||
		strings.Contains(hay, "notification not found") ||
		strings.Contains(hay, "could not find notification")
}

// isAbsentTeam reports whether err is an *APIError describing a Quay
// delete-team response for a team that is already gone. Quay's remove_team
// raises InvalidTeamException for a missing team, a DataModelException that
// Quay 3.17.3 does not uniformly surface as 404 — it commonly arrives as a 400.
// This recognizes that absent-team 400 (by its message) so DeleteTeamIfExists
// stays idempotent; a genuine 404 is handled separately by IsNotFound.
func isAbsentTeam(err error) bool {
	var ae *APIError
	if !errors.As(err, &ae) {
		return false
	}
	if ae.StatusCode != http.StatusBadRequest {
		return false
	}
	hay := strings.ToLower(ae.Message + " " + ae.Body)
	return strings.Contains(hay, "not a team") ||
		strings.Contains(hay, "invalid team") ||
		strings.Contains(hay, "team not found") ||
		strings.Contains(hay, "could not find team") ||
		strings.Contains(hay, "unknown team")
}

// isDuplicateMessage reports whether a Quay error message or body unambiguously
// indicates an already-exists conflict. Quay phrases these inconsistently across
// endpoints: organization and repository creation both say "already
// exists"/"already taken"/"already in use", and robot creation says "Existing
// robot with name: <org>+<shortname>".
//
// It deliberately does NOT match Quay's repository-create "Could not create
// repository" 400, which is a *generic* create failure (the repo may well be
// missing), not a reliable duplicate signal. CreateRepositoryIfNotExists proves
// existence for that ambiguous case with a GET fallback instead of swallowing it
// here — otherwise a real failure would be silently reported as success and
// reconciliation would stop retrying while the repo is still absent.
func isDuplicateMessage(message, body string) bool {
	hay := strings.ToLower(message + " " + body)
	return strings.Contains(hay, "already exists") ||
		strings.Contains(hay, "already taken") ||
		strings.Contains(hay, "already in use") ||
		strings.Contains(hay, "already a member") ||
		strings.Contains(hay, "existing robot with name")
}

func truncateString(s string, limit int) string {
	if limit <= 0 || len(s) <= limit {
		return s
	}
	marker := truncationMarker
	if limit <= len(marker) {
		return s[:limit]
	}
	return s[:limit-len(marker)] + marker
}
