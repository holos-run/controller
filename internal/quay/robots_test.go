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
