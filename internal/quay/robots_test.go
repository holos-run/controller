package quay

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestGetOrganizationRobotDecodesToken(t *testing.T) {
	h := &recordingHandler{
		t: t, wantMethod: http.MethodGet, wantPath: "/api/v1/organization/acme/robots/pusher",
		respBody: `{"name":"acme+pusher","description":"d","token":"placeholder-token"}`,
	}
	c, _ := newTestClient(t, h)
	r, err := c.GetOrganizationRobot(t.Context(), "acme", "pusher")
	if err != nil {
		t.Fatalf("GetOrganizationRobot: %v", err)
	}
	assertCommonRequest(t, h, false)
	if r.Name != "acme+pusher" || r.Token != "placeholder-token" {
		t.Errorf("robot = %+v", *r)
	}
	for _, s := range []string{fmt.Sprintf("%v", *r), fmt.Sprintf("%+v", *r)} {
		if strings.Contains(s, "placeholder-token") {
			t.Errorf("formatted robot leaks its token: %s", s)
		}
	}
}

func TestRegenerateOrganizationRobotToken(t *testing.T) {
	h := &recordingHandler{
		t: t, wantMethod: http.MethodPost, wantPath: "/api/v1/organization/acme/robots/pusher/regenerate",
		respBody: `{"name":"acme+pusher","token":"placeholder-new"}`,
	}
	c, _ := newTestClient(t, h)
	r, err := c.RegenerateOrganizationRobotToken(t.Context(), "acme", "pusher")
	if err != nil {
		t.Fatalf("RegenerateOrganizationRobotToken: %v", err)
	}
	assertCommonRequest(t, h, false)
	if r.Token != "placeholder-new" {
		t.Errorf("token not decoded")
	}
}

// quayMissingRobotBody is the body marina's Quay 3.17 answered, with HTTP 400,
// for GET, DELETE and POST .../regenerate on a robot that does not exist.
const quayMissingRobotBody = `{"message":"Could not find robot with specified username"}`

// quayExistingRobotBody is the body marina's Quay 3.17 answered, with HTTP 400,
// for PUT on a robot that already exists.
const quayExistingRobotBody = `{"detail": "Existing robot with name: acme+pusher", "error_message": "Existing robot with name: acme+pusher", "error_type": "invalid_request", "title": "invalid_request", "type": "https://quay.example.test/api/v1/error/invalid_request", "status": 400}`

func TestGetOrganizationRobotMissingRobot400IsNotFound(t *testing.T) {
	h := &recordingHandler{
		t: t, wantMethod: http.MethodGet, wantPath: "/api/v1/organization/acme/robots/pusher",
		status: http.StatusBadRequest, respBody: quayMissingRobotBody,
	}
	c, _ := newTestClient(t, h)
	_, err := c.GetOrganizationRobot(t.Context(), "acme", "pusher")
	assertCommonRequest(t, h, false)
	if !IsNotFound(err) {
		t.Fatalf("IsNotFound(%v) = false, want true", err)
	}
	if !strings.Contains(err.Error(), "400") {
		t.Errorf("error %q does not keep the wire status", err)
	}
}

func TestDeleteOrganizationRobotMissingRobot400IsNotFound(t *testing.T) {
	h := &recordingHandler{
		t: t, wantMethod: http.MethodDelete, wantPath: "/api/v1/organization/acme/robots/pusher",
		status: http.StatusBadRequest, respBody: quayMissingRobotBody,
	}
	c, _ := newTestClient(t, h)
	if err := c.DeleteOrganizationRobot(t.Context(), "acme", "pusher"); !IsNotFound(err) {
		t.Fatalf("DeleteOrganizationRobot: IsNotFound(%v) = false, want true", err)
	}
	assertCommonRequest(t, h, false)
	if err := c.DeleteOrganizationRobotIfExists(t.Context(), "acme", "pusher"); err != nil {
		t.Fatalf("DeleteOrganizationRobotIfExists: %v, want nil", err)
	}
}

func TestRegenerateOrganizationRobotTokenMissingRobot400IsNotFound(t *testing.T) {
	h := &recordingHandler{
		t: t, wantMethod: http.MethodPost, wantPath: "/api/v1/organization/acme/robots/pusher/regenerate",
		status: http.StatusBadRequest, respBody: quayMissingRobotBody,
	}
	c, _ := newTestClient(t, h)
	if _, err := c.RegenerateOrganizationRobotToken(t.Context(), "acme", "pusher"); !IsNotFound(err) {
		t.Fatalf("IsNotFound(%v) = false, want true", err)
	}
}

// quayMissingOrganizationBody is the body Quay 3.17 answers a robot request
// under an organization that does not exist with, as marina's Quay gave it.
const quayMissingOrganizationBody = `{"message":"Organization does not exist: acme"}`

// TestOrganizationRobotMissingOrganization400 pins how a robot request under a
// missing organization classifies: it is IsOrganizationNotFound, never
// IsNotFound or IsConflict, so a create path still fails on it, while
// DeleteOrganizationRobotIfExists treats it as an absent robot.
func TestOrganizationRobotMissingOrganization400(t *testing.T) {
	h := &recordingHandler{
		t: t, wantMethod: http.MethodGet, wantPath: "/api/v1/organization/acme/robots/pusher",
		status: http.StatusBadRequest, respBody: quayMissingOrganizationBody,
	}
	c, _ := newTestClient(t, h)

	_, err := c.GetOrganizationRobot(t.Context(), "acme", "pusher")
	if err == nil || IsNotFound(err) {
		t.Fatalf("GetOrganizationRobot err = %v, want an error that is not IsNotFound", err)
	}
	if !IsOrganizationNotFound(err) {
		t.Fatalf("IsOrganizationNotFound(%v) = false, want true", err)
	}
	if !strings.Contains(err.Error(), "400") {
		t.Errorf("error %q does not keep the wire status", err)
	}

	h.wantMethod = http.MethodPut
	err = c.CreateOrganizationRobot(t.Context(), "acme", "pusher", "marker")
	if err == nil || IsConflict(err) || IsNotFound(err) {
		t.Fatalf("CreateOrganizationRobot err = %v, want an error that is neither IsConflict nor IsNotFound", err)
	}
	if !IsOrganizationNotFound(err) {
		t.Fatalf("CreateOrganizationRobot: IsOrganizationNotFound(%v) = false, want true", err)
	}

	h.wantMethod = http.MethodDelete
	err = c.DeleteOrganizationRobot(t.Context(), "acme", "pusher")
	if err == nil || IsNotFound(err) || !IsOrganizationNotFound(err) {
		t.Fatalf("DeleteOrganizationRobot err = %v, want IsOrganizationNotFound and not IsNotFound", err)
	}
	if err := c.DeleteOrganizationRobotIfExists(t.Context(), "acme", "pusher"); err != nil {
		t.Fatalf("DeleteOrganizationRobotIfExists: %v, want nil", err)
	}
}

// TestIsOrganizationNotFoundOnlyMatches400 pins that the classifier needs both
// the 400 status and the message: the same message at another status, or
// another 400, is not a missing organization.
func TestIsOrganizationNotFoundOnlyMatches400(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{"marina 400", http.StatusBadRequest, quayMissingOrganizationBody, true},
		{"500 same message", http.StatusInternalServerError, quayMissingOrganizationBody, false},
		{"missing robot 400", http.StatusBadRequest, quayMissingRobotBody, false},
		{"plain 404", http.StatusNotFound, `{"message":"Not Found"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &recordingHandler{
				t: t, wantMethod: http.MethodGet, wantPath: "/api/v1/organization/acme/robots/pusher",
				status: tc.status, respBody: tc.body,
			}
			c, _ := newTestClient(t, h)
			_, err := c.GetOrganizationRobot(t.Context(), "acme", "pusher")
			if got := IsOrganizationNotFound(err); got != tc.want {
				t.Fatalf("IsOrganizationNotFound(%v) = %v, want %v", err, got, tc.want)
			}
		})
	}
	if IsOrganizationNotFound(nil) {
		t.Error("IsOrganizationNotFound(nil) = true")
	}
}

// TestOrganizationRobotOther400StillErrors pins that only the missing-robot
// message reads as not found: any other 400, such as a malformed request,
// still errors.
func TestOrganizationRobotOther400StillErrors(t *testing.T) {
	for _, body := range []string{
		`{"error_message":"Invalid request","error_type":"invalid_request","status":400}`,
		``,
	} {
		t.Run(body, func(t *testing.T) {
			h := &recordingHandler{
				t: t, wantMethod: http.MethodGet, wantPath: "/api/v1/organization/acme/robots/pusher",
				status: http.StatusBadRequest, respBody: body,
			}
			c, _ := newTestClient(t, h)
			_, err := c.GetOrganizationRobot(t.Context(), "acme", "pusher")
			if err == nil || IsNotFound(err) {
				t.Fatalf("GetOrganizationRobot err = %v, want an error that is not IsNotFound", err)
			}
			h.wantMethod = http.MethodDelete
			if err := c.DeleteOrganizationRobotIfExists(t.Context(), "acme", "pusher"); err == nil {
				t.Fatalf("DeleteOrganizationRobotIfExists err = nil, want an error")
			}
		})
	}
}

func TestCreateOrganizationRobotExisting400IsConflict(t *testing.T) {
	h := &recordingHandler{
		t: t, wantMethod: http.MethodPut, wantPath: "/api/v1/organization/acme/robots/pusher",
		status: http.StatusBadRequest, respBody: quayExistingRobotBody,
	}
	c, _ := newTestClient(t, h)
	err := c.CreateOrganizationRobot(t.Context(), "acme", "pusher", "marker")
	assertCommonRequest(t, h, true)
	if !IsConflict(err) {
		t.Fatalf("IsConflict(%v) = false, want true", err)
	}
	if IsNotFound(err) {
		t.Fatalf("IsNotFound(%v) = true, want false", err)
	}
}
