package keycloak

import (
	"context"
	"net/http"
	"testing"
)

const authzBase = adminPathPrefix + "/realms/holos/clients/perm-uuid/authz/resource-server"

func TestCreateScopePermissionSendsGroupResourceType(t *testing.T) {
	// The role group is delegated by naming its own group UUID under resourceType
	// Groups; Keycloak then creates the per-group authorization resource itself.
	// Posting that resource is not an option — the system-managed
	// admin-permissions client rejects .../authz/resource-server/resource with a
	// 400 for any body — so this shape is the contract, and the request must carry
	// resourceType and the defaulted type "scope".
	h := &recordingHandler{
		t: t, wantMethod: http.MethodPost, wantPath: authzBase + "/permission/scope",
		status:   http.StatusCreated,
		respBody: `{"id":"perm-1","name":"custodian-owner-manages-roles-owner","resourceType":"Groups"}`,
	}
	c, _ := newTestClient(t, h)

	perm := ScopePermission{
		Name:         "custodian-owner-manages-roles-owner",
		ResourceType: "Groups",
		Resources:    []string{"grp-owner-uuid"},
		Scopes:       []string{ScopeManageMembers, ScopeManageMembership},
		Policies:     []string{"pol-1"},
	}
	id, err := c.CreateScopePermission(context.Background(), "perm-uuid", perm)
	if err != nil {
		t.Fatalf("CreateScopePermission: %v", err)
	}
	if id != "perm-1" {
		t.Errorf("id = %q, want perm-1", id)
	}
	if h.gotBody["resourceType"] != "Groups" {
		t.Errorf("resourceType = %v, want Groups", h.gotBody["resourceType"])
	}
	if h.gotBody["type"] != "scope" {
		t.Errorf("type = %v, want defaulted scope", h.gotBody["type"])
	}
	resources, _ := h.gotBody["resources"].([]any)
	if len(resources) != 1 || resources[0] != "grp-owner-uuid" {
		t.Errorf("resources = %v, want [grp-owner-uuid] (the group's own UUID)", h.gotBody["resources"])
	}
	scopes, _ := h.gotBody["scopes"].([]any)
	if len(scopes) != 2 || scopes[0] != ScopeManageMembers || scopes[1] != ScopeManageMembership {
		t.Errorf("scopes = %v, want the two membership scopes by name", h.gotBody["scopes"])
	}
}

func TestCreateGroupPolicyDefaultsType(t *testing.T) {
	h := &recordingHandler{
		t: t, wantMethod: http.MethodPost, wantPath: authzBase + "/policy/group",
		status:   http.StatusCreated,
		respBody: `{"id":"pol-1","name":"custodians-owner","type":"group"}`,
	}
	c, _ := newTestClient(t, h)

	pol := GroupPolicy{Name: "custodians-owner", Groups: []GroupPolicyMember{{ID: "g-cust-owner"}}}
	id, err := c.CreateGroupPolicy(context.Background(), "perm-uuid", pol)
	if err != nil {
		t.Fatalf("CreateGroupPolicy: %v", err)
	}
	if id != "pol-1" {
		t.Errorf("id = %q, want pol-1", id)
	}
	if h.gotBody["type"] != "group" {
		t.Errorf("type = %v, want defaulted group", h.gotBody["type"])
	}
}

func TestCreateScopePermission(t *testing.T) {
	h := &recordingHandler{
		t: t, wantMethod: http.MethodPost, wantPath: authzBase + "/permission/scope",
		status:   http.StatusCreated,
		respBody: `{"id":"perm-1","name":"custodian-owner-manages-roles-owner"}`,
	}
	c, _ := newTestClient(t, h)

	// The shape the reconciler actually sends: the role group named by its own
	// UUID under resourceType Groups, which is what makes Keycloak derive the
	// per-group resource. A permission built without those two fields is rejected
	// by the real admin-permissions client, so no test should model one.
	perm := ScopePermission{
		Name:         "custodian-owner-manages-roles-owner",
		ResourceType: "Groups",
		Resources:    []string{"4afc3cf3-ab26-49a4-bf3c-ae790c602051"},
		Scopes:       []string{ScopeManageMembers, ScopeManageMembership},
		Policies:     []string{"pol-1"},
	}
	id, err := c.CreateScopePermission(context.Background(), "perm-uuid", perm)
	if err != nil {
		t.Fatalf("CreateScopePermission: %v", err)
	}
	if id != "perm-1" {
		t.Errorf("id = %q, want perm-1", id)
	}
	if h.gotBody["name"] != "custodian-owner-manages-roles-owner" {
		t.Errorf("name = %v", h.gotBody["name"])
	}
	if h.gotBody["resourceType"] != "Groups" {
		t.Errorf("resourceType = %v, want Groups", h.gotBody["resourceType"])
	}
	if h.gotBody["type"] != "scope" {
		t.Errorf("type = %v, want defaulted scope", h.gotBody["type"])
	}
}

func TestCreateScopePermissionConflict(t *testing.T) {
	h := &recordingHandler{
		t: t, wantMethod: http.MethodPost, wantPath: authzBase + "/permission/scope",
		status:   http.StatusConflict,
		respBody: `{"error":"Conflicting policy"}`,
	}
	c, _ := newTestClient(t, h)

	_, err := c.CreateScopePermission(context.Background(), "perm-uuid", ScopePermission{Name: "dup"})
	if !IsConflict(err) {
		t.Fatalf("expected IsConflict, got %v", err)
	}
}

func TestDeleteScopePermission(t *testing.T) {
	// A scope permission is a policy in Keycloak's Authorization Services, so it
	// is deleted via the generic /policy/{id} endpoint.
	h := &recordingHandler{t: t, wantMethod: http.MethodDelete, wantPath: authzBase + "/policy/perm-1", status: http.StatusNoContent}
	c, _ := newTestClient(t, h)

	if err := c.DeleteScopePermission(context.Background(), "perm-uuid", "perm-1"); err != nil {
		t.Fatalf("DeleteScopePermission: %v", err)
	}
	assertCommonRequest(t, h, false)
}

func TestDeleteScopePermissionIfExistsSwallowsNotFound(t *testing.T) {
	h := &recordingHandler{t: t, wantMethod: http.MethodDelete, wantPath: authzBase + "/policy/gone", status: http.StatusNotFound}
	c, _ := newTestClient(t, h)

	if err := c.DeleteScopePermissionIfExists(context.Background(), "perm-uuid", "gone"); err != nil {
		t.Fatalf("DeleteScopePermissionIfExists should swallow 404, got %v", err)
	}
}

func TestFindPolicyByName(t *testing.T) {
	h := &recordingHandler{
		t: t, wantMethod: http.MethodGet, wantPath: authzBase + "/policy",
		status:   http.StatusOK,
		respBody: `[{"id":"pol-1","name":"holos:custodian:a"},{"id":"pol-2","name":"holos:custodian:ab"}]`,
	}
	c, _ := newTestClient(t, h)

	id, err := c.FindPolicyByName(context.Background(), "perm-uuid", "holos:custodian:a")
	if err != nil {
		t.Fatalf("FindPolicyByName: %v", err)
	}
	if id != "pol-1" {
		t.Errorf("id = %q, want pol-1 (exact-name match, not the substring sibling)", id)
	}
	if h.gotQuery != "name=holos%3Acustodian%3Aa" {
		t.Errorf("query = %q, want the name filter", h.gotQuery)
	}
}

func TestFindPermissionByNameNotFound(t *testing.T) {
	h := &recordingHandler{
		t: t, wantMethod: http.MethodGet, wantPath: authzBase + "/permission",
		status: http.StatusOK, respBody: `[]`,
	}
	c, _ := newTestClient(t, h)

	id, err := c.FindPermissionByName(context.Background(), "perm-uuid", "holos:custodian-perm:x")
	if err != nil {
		t.Fatalf("FindPermissionByName: %v", err)
	}
	if id != "" {
		t.Errorf("id = %q, want empty for no match", id)
	}
}
