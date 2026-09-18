package keycloak

import (
	"context"
	"encoding/json"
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

func TestEnsureScopePermissionUpgradeAndReadback(t *testing.T) {
	for _, resourceType := range []string{"Groups", "Users"} {
		t.Run(resourceType, func(t *testing.T) {
			desired := ScopePermission{Name: "custodian-permission", ResourceType: resourceType, Scopes: []string{ScopeView, ScopeManageGroupMembership}, Policies: []string{"policy-new"}}
			if resourceType == "Groups" {
				desired.Resources = []string{"group-uuid"}
				desired.Scopes = []string{ScopeView, ScopeViewMembers, ScopeManageMembership}
			}
			current := desired
			if resourceType == "Users" {
				current.Resources = []string{"out-of-band-narrowed-user"}
			}
			current.Type, current.Logic, current.DecisionStrategy = "scope", "NEGATIVE", "AFFIRMATIVE"
			current.ID = "permission-live"
			current.Scopes = []string{ScopeManageMembers}
			current.Policies = []string{"policy-old"}
			puts := 0
			c, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == tokenPath {
					writeToken(w)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case authzBase + "/permission":
					_ = json.NewEncoder(w).Encode([]authzNamed{{ID: current.ID, Name: current.Name}})
				case authzBase + "/permission/scope/permission-live":
					if r.Method == http.MethodPut {
						puts++
						if err := json.NewDecoder(r.Body).Decode(&current); err != nil {
							t.Error(err)
						}
						w.WriteHeader(http.StatusNoContent)
					} else {
						// Some Keycloak versions return populated associations; hydration must
						// replace rather than append them, or every reconcile writes again.
						_ = json.NewEncoder(w).Encode(current)
					}
				case authzBase + "/policy/permission-live/resources":
					out := []map[string]string{}
					if current.ResourceType == "Users" && len(current.Resources) == 0 {
						out = append(out, map[string]string{"_id": "all-users-authz-id", "name": "Users"})
					}
					for _, id := range current.Resources {
						out = append(out, map[string]string{"_id": "authz-resource-id", "name": id})
					}
					_ = json.NewEncoder(w).Encode(out)
				case authzBase + "/policy/permission-live/scopes":
					out := []authzNamed{}
					for _, name := range current.Scopes {
						out = append(out, authzNamed{ID: "scope-uuid-" + name, Name: name})
					}
					_ = json.NewEncoder(w).Encode(out)
				case authzBase + "/policy/permission-live/associatedPolicies":
					out := []authzNamed{}
					for _, id := range current.Policies {
						out = append(out, authzNamed{ID: id, Name: "custodian-policy"})
					}
					_ = json.NewEncoder(w).Encode(out)
				default:
					t.Errorf("unexpected endpoint %s", r.URL)
					w.WriteHeader(404)
				}
			}))
			for _, wantChanged := range []bool{true, false} {
				id, changed, err := c.EnsureScopePermission(context.Background(), "perm-uuid", desired)
				if err != nil || id != "permission-live" || changed != wantChanged {
					t.Fatalf("ensure: id=%s changed=%v err=%v", id, changed, err)
				}
			}
			if puts != 1 || !stringSetEqual(current.Scopes, desired.Scopes) || !stringSetEqual(current.Resources, desired.Resources) || !stringSetEqual(current.Policies, desired.Policies) || current.Logic != "POSITIVE" || current.DecisionStrategy != "UNANIMOUS" {
				t.Fatalf("permission not converged exactly once: puts=%d current=%+v", puts, current)
			}
		})
	}
}

func TestEnsureGroupPolicyRepairsRecreatedGroup(t *testing.T) {
	current := GroupPolicy{ID: "current-policy", Name: "custodian", Type: "group", Logic: "POSITIVE", DecisionStrategy: "UNANIMOUS", Groups: []GroupPolicyMember{{ID: "old-group", ExtendChildren: true}}}
	puts := 0
	c, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == tokenPath {
			writeToken(w)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case authzBase + "/policy":
			_ = json.NewEncoder(w).Encode([]authzNamed{{ID: current.ID, Name: current.Name}})
		case authzBase + "/policy/group/current-policy":
			if r.Method == http.MethodPut {
				puts++
				if err := json.NewDecoder(r.Body).Decode(&current); err != nil {
					t.Error(err)
				}
				w.WriteHeader(http.StatusNoContent)
			} else {
				_ = json.NewEncoder(w).Encode(current)
			}
		default:
			t.Errorf("unexpected endpoint %s", r.URL)
			w.WriteHeader(404)
		}
	}))
	desired := GroupPolicy{Name: "custodian", Groups: []GroupPolicyMember{{ID: "new-group"}}}
	for _, wantChanged := range []bool{true, false} {
		id, changed, err := c.EnsureGroupPolicy(context.Background(), "perm-uuid", desired)
		if err != nil || id != "current-policy" || changed != wantChanged {
			t.Fatalf("ensure: id=%s changed=%v err=%v", id, changed, err)
		}
	}
	if puts != 1 || current.Groups[0].ExtendChildren || current.Groups[0].ID != "new-group" {
		t.Fatalf("policy not repaired exactly once: %+v", current)
	}
}

func TestListScopePermissionsPaginatesAndFilters(t *testing.T) {
	pages := 0
	c, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == tokenPath {
			writeToken(w)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case authzBase + "/permission":
			pages++
			if r.URL.Query().Get("max") != "100" {
				t.Errorf("page size=%s", r.URL.Query().Get("max"))
			}
			if r.URL.Query().Get("first") == "0" {
				out := make([]ScopePermission, 100)
				for i := range out {
					out[i] = ScopePermission{ID: "unrelated", Name: "other-holos:membership:target", Type: "scope"}
				}
				_ = json.NewEncoder(w).Encode(out)
			} else {
				if r.URL.Query().Get("first") != "100" {
					t.Errorf("offset=%s", r.URL.Query().Get("first"))
				}
				_ = json.NewEncoder(w).Encode([]ScopePermission{{ID: "kept", Name: "holos:membership:target", Type: "scope"}, {ID: "wrong-type", Name: "holos:membership:policy", Type: "group"}})
			}
		case authzBase + "/permission/scope/kept":
			_ = json.NewEncoder(w).Encode(ScopePermission{ID: "kept", Name: "holos:membership:target", Type: "scope", ResourceType: "Groups"})
		case authzBase + "/policy/kept/resources":
			_, _ = w.Write([]byte(`[{"_id":"authz-id","name":"group-id"}]`))
		case authzBase + "/policy/kept/scopes":
			_, _ = w.Write([]byte(`[{"id":"scope-id","name":"manage-membership"}]`))
		case authzBase + "/policy/kept/associatedPolicies":
			_, _ = w.Write([]byte(`[{"id":"policy-id","name":"holos:custodians:target"}]`))
		default:
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(404)
		}
	}))
	permissions, err := c.ListScopePermissions(context.Background(), "perm-uuid", "holos:membership:")
	if err != nil || pages != 2 || len(permissions) != 1 || permissions[0].Resources[0] != "group-id" || permissions[0].Policies[0] != "policy-id" {
		t.Fatalf("incomplete aggregate scan: pages=%d result=%+v err=%v", pages, permissions, err)
	}
}
