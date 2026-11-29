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

// TestOrganizationRobotOther400StillErrors pins that only the missing-robot
// message reads as not found: any other 400, such as a malformed request or a
// missing organization, still errors.
func TestOrganizationRobotOther400StillErrors(t *testing.T) {
	for _, body := range []string{
		`{"message":"Organization does not exist: acme"}`,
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
