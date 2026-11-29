package keycloak

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

const usersBase = adminPathPrefix + "/realms/holos/users"

func TestFindUserByEmailFound(t *testing.T) {
	h := &recordingHandler{
		t: t, wantMethod: http.MethodGet, wantPath: usersBase,
		status:   http.StatusOK,
		respBody: `[{"id":"u1","username":"alice","email":"alice@example.com"}]`,
	}
	c, _ := newTestClient(t, h)

	u, err := c.FindUserByEmail(context.Background(), "alice@example.com")
	if err != nil {
		t.Fatalf("FindUserByEmail: %v", err)
	}
	if u == nil || u.ID != "u1" || u.Username != "alice" {
		t.Errorf("decoded user = %+v", u)
	}
	if !strings.Contains(h.gotQuery, "exact=true") || !strings.Contains(h.gotQuery, "email=alice") {
		t.Errorf("query = %q, want exact email match", h.gotQuery)
	}
}

func TestFindUserByEmailNotFoundIsNilNotError(t *testing.T) {
	h := &recordingHandler{t: t, wantMethod: http.MethodGet, wantPath: usersBase, status: http.StatusOK, respBody: `[]`}
	c, _ := newTestClient(t, h)

	u, err := c.FindUserByEmail(context.Background(), "nobody@example.com")
	if err != nil {
		t.Fatalf("an empty result must not be an error, got %v", err)
	}
	if u != nil {
		t.Errorf("expected nil user for an empty result, got %+v", u)
	}
}

func TestFindUserByUsername(t *testing.T) {
	h := &recordingHandler{
		t: t, wantMethod: http.MethodGet, wantPath: usersBase,
		status:   http.StatusOK,
		respBody: `[{"id":"u2","username":"bob"}]`,
	}
	c, _ := newTestClient(t, h)

	u, err := c.FindUserByUsername(context.Background(), "bob")
	if err != nil {
		t.Fatalf("FindUserByUsername: %v", err)
	}
	if u == nil || u.ID != "u2" {
		t.Errorf("decoded user = %+v", u)
	}
	if !strings.Contains(h.gotQuery, "username=bob") {
		t.Errorf("query = %q, want username=bob", h.gotQuery)
	}
}

func TestCreateUser(t *testing.T) {
	h := &recordingHandler{
		t: t, wantMethod: http.MethodPost, wantPath: usersBase,
		status:   http.StatusCreated,
		location: "https://kc/admin/realms/holos/users/u-new",
	}
	c, _ := newTestClient(t, h)

	id, err := c.CreateUser(context.Background(), User{Email: "carol@example.com", Username: "carol", Enabled: true, EmailVerified: true})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if id != "u-new" {
		t.Errorf("id = %q, want u-new (from Location)", id)
	}
	if h.gotBody["email"] != "carol@example.com" || h.gotBody["username"] != "carol" {
		t.Errorf("body = %+v", h.gotBody)
	}
	if h.gotBody["emailVerified"] != true {
		t.Errorf("emailVerified = %v, want true", h.gotBody["emailVerified"])
	}
}

func TestCreateUserConflict(t *testing.T) {
	h := &recordingHandler{
		t: t, wantMethod: http.MethodPost, wantPath: usersBase,
		status:   http.StatusConflict,
		respBody: `{"errorMessage":"User exists with same email"}`,
	}
	c, _ := newTestClient(t, h)

	_, err := c.CreateUser(context.Background(), User{Email: "dup@example.com"})
	if !IsConflict(err) {
		t.Fatalf("expected IsConflict for duplicate user, got %v", err)
	}
}

func TestAddUserToGroup(t *testing.T) {
	h := &recordingHandler{t: t, wantMethod: http.MethodPut, wantPath: usersBase + "/u1/groups/g1", status: http.StatusNoContent}
	c, _ := newTestClient(t, h)

	if err := c.AddUserToGroup(context.Background(), "u1", "g1"); err != nil {
		t.Fatalf("AddUserToGroup: %v", err)
	}
	assertCommonRequest(t, h, false)
}

func TestListUserGroups(t *testing.T) {
	h := &recordingHandler{
		t: t, wantMethod: http.MethodGet, wantPath: usersBase + "/u1/groups",
		status:   http.StatusOK,
		respBody: `[{"id":"g1","path":"/projects/p/roles/owner"},{"id":"g2","path":"/projects/p/roles/editor"}]`,
	}
	c, _ := newTestClient(t, h)

	groups, err := c.ListUserGroups(context.Background(), "u1")
	if err != nil {
		t.Fatalf("ListUserGroups: %v", err)
	}
	assertCommonRequest(t, h, false)
	if len(groups) != 2 || groups[0].ID != "g1" || groups[1].Path != "/projects/p/roles/editor" {
		t.Errorf("groups = %+v", groups)
	}
}

func TestRemoveUserFromGroup(t *testing.T) {
	h := &recordingHandler{t: t, wantMethod: http.MethodDelete, wantPath: usersBase + "/u1/groups/g1", status: http.StatusNoContent}
	c, _ := newTestClient(t, h)

	if err := c.RemoveUserFromGroup(context.Background(), "u1", "g1"); err != nil {
		t.Fatalf("RemoveUserFromGroup: %v", err)
	}
	assertCommonRequest(t, h, false)
}

func TestRemoveUserFromGroupIfMemberSwallowsNotFound(t *testing.T) {
	h := &recordingHandler{t: t, wantMethod: http.MethodDelete, wantPath: usersBase + "/u1/groups/gone", status: http.StatusNotFound}
	c, _ := newTestClient(t, h)

	if err := c.RemoveUserFromGroupIfMember(context.Background(), "u1", "gone"); err != nil {
		t.Fatalf("RemoveUserFromGroupIfMember should swallow 404, got %v", err)
	}
}

func TestCreateFederatedIdentity(t *testing.T) {
	h := &recordingHandler{
		t: t, wantMethod: http.MethodPost, wantPath: usersBase + "/u1/federated-identity/oidc",
		status: http.StatusCreated,
	}
	c, _ := newTestClient(t, h)

	link := FederatedIdentity{IdentityProvider: "oidc", UserID: "sub-123", UserName: "alice"}
	if err := c.CreateFederatedIdentity(context.Background(), "u1", "oidc", link); err != nil {
		t.Fatalf("CreateFederatedIdentity: %v", err)
	}
	if h.gotBody["identityProvider"] != "oidc" || h.gotBody["userId"] != "sub-123" || h.gotBody["userName"] != "alice" {
		t.Errorf("body = %+v", h.gotBody)
	}
}

func TestCreateFederatedIdentityIfNotExistsSwallowsMatchingConflict(t *testing.T) {
	// The 409 is swallowed only after a GET confirms the existing link points at
	// the SAME upstream userId — the desired state already holds.
	m := &muxHandler{t: t, routes: map[string]func(http.ResponseWriter, *http.Request){
		"POST " + usersBase + "/u1/federated-identity/oidc": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"errorMessage":"User is already linked"}`)
		},
		"GET " + usersBase + "/u1/federated-identity": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `[{"identityProvider":"oidc","userId":"sub-123","userName":"alice"}]`)
		},
	}}
	c, _ := newTestClient(t, m)

	link := FederatedIdentity{IdentityProvider: "oidc", UserID: "sub-123", UserName: "alice"}
	if err := c.CreateFederatedIdentityIfNotExists(context.Background(), "u1", "oidc", link); err != nil {
		t.Fatalf("CreateFederatedIdentityIfNotExists should swallow a matching 409, got %v", err)
	}
}

func TestCreateFederatedIdentityIfNotExistsSurfacesMismatchConflict(t *testing.T) {
	// The provider is already bound to a DIFFERENT upstream userId: the conflict
	// must surface, not be swallowed, so a mis-link is never reported as success.
	m := &muxHandler{t: t, routes: map[string]func(http.ResponseWriter, *http.Request){
		"POST " + usersBase + "/u1/federated-identity/oidc": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"errorMessage":"User is already linked"}`)
		},
		"GET " + usersBase + "/u1/federated-identity": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `[{"identityProvider":"oidc","userId":"DIFFERENT-sub","userName":"alice"}]`)
		},
	}}
	c, _ := newTestClient(t, m)

	link := FederatedIdentity{IdentityProvider: "oidc", UserID: "sub-123", UserName: "alice"}
	err := c.CreateFederatedIdentityIfNotExists(context.Background(), "u1", "oidc", link)
	if !IsConflict(err) {
		t.Fatalf("expected the mismatch conflict to surface, got %v", err)
	}
}

func TestDeleteUser(t *testing.T) {
	h := &recordingHandler{t: t, wantMethod: http.MethodDelete, wantPath: usersBase + "/u1", status: http.StatusNoContent}
	c, _ := newTestClient(t, h)

	if err := c.DeleteUser(context.Background(), "u1"); err != nil {
		t.Fatalf("DeleteUser: %v", err)
	}
}

func TestDeleteUserIfExistsAbsentIsNil(t *testing.T) {
	h := &recordingHandler{t: t, wantMethod: http.MethodDelete, wantPath: usersBase + "/gone", status: http.StatusNotFound}
	c, _ := newTestClient(t, h)

	if err := c.DeleteUserIfExists(context.Background(), "gone"); err != nil {
		t.Fatalf("absent user must be a no-op success, got %v", err)
	}
}

func TestDeleteFederatedIdentityIfExistsAbsentIsNil(t *testing.T) {
	h := &recordingHandler{
		t: t, wantMethod: http.MethodDelete,
		wantPath: usersBase + "/u1/federated-identity/oidc",
		status:   http.StatusNotFound,
	}
	c, _ := newTestClient(t, h)

	if err := c.DeleteFederatedIdentityIfExists(context.Background(), "u1", "oidc"); err != nil {
		t.Fatalf("absent link must be a no-op success, got %v", err)
	}
}

func TestSetUserPassword(t *testing.T) {
	for _, temporary := range []bool{false, true} {
		h := &recordingHandler{
			t: t, wantMethod: http.MethodPut, wantPath: usersBase + "/u1/reset-password",
			status: http.StatusNoContent,
		}
		c, _ := newTestClient(t, h)

		if err := c.SetUserPassword(context.Background(), "u1", "placeholder-password", temporary); err != nil {
			t.Fatalf("SetUserPassword(temporary=%v): %v", temporary, err)
		}
		if h.gotContent != "application/json" {
			t.Errorf("Content-Type = %q, want application/json", h.gotContent)
		}
		if h.gotBody["type"] != "password" {
			t.Errorf("type = %v, want password", h.gotBody["type"])
		}
		if h.gotBody["value"] != "placeholder-password" {
			t.Errorf("value = %v, want the password", h.gotBody["value"])
		}
		if h.gotBody["temporary"] != temporary {
			t.Errorf("temporary = %v, want %v", h.gotBody["temporary"], temporary)
		}
	}
}

func TestSetUserPasswordErrorOmitsPassword(t *testing.T) {
	h := &recordingHandler{
		t: t, wantMethod: http.MethodPut, wantPath: usersBase + "/u1/reset-password",
		status:   http.StatusBadRequest,
		respBody: `{"error":"invalidPasswordMinLengthMessage"}`,
	}
	c, _ := newTestClient(t, h)

	err := c.SetUserPassword(context.Background(), "u1", "placeholder-password", false)
	if err == nil {
		t.Fatalf("SetUserPassword: want an error for a 400")
	}
	if strings.Contains(err.Error(), "placeholder-password") {
		t.Errorf("error %q carries the password", err)
	}
}

func TestCreateUserSendsNamesOnlyWhenSet(t *testing.T) {
	h := &recordingHandler{
		t: t, wantMethod: http.MethodPost, wantPath: usersBase,
		status:   http.StatusCreated,
		location: "https://kc/admin/realms/holos/users/u-new",
	}
	c, _ := newTestClient(t, h)
	if _, err := c.CreateUser(context.Background(), User{Email: "dana@example.com", FirstName: "Dana", LastName: "Example"}); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if h.gotBody["firstName"] != "Dana" || h.gotBody["lastName"] != "Example" {
		t.Errorf("body = %v, want firstName Dana and lastName Example", h.gotBody)
	}

	h = &recordingHandler{
		t: t, wantMethod: http.MethodPost, wantPath: usersBase,
		status:   http.StatusCreated,
		location: "https://kc/admin/realms/holos/users/u-new",
	}
	c, _ = newTestClient(t, h)
	if _, err := c.CreateUser(context.Background(), User{Email: "erin@example.com"}); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if _, ok := h.gotBody["firstName"]; ok {
		t.Errorf("firstName sent for a user without one: %v", h.gotBody)
	}
	if _, ok := h.gotBody["lastName"]; ok {
		t.Errorf("lastName sent for a user without one: %v", h.gotBody)
	}
}

func TestSetUserNamesPreservesUnmanagedFields(t *testing.T) {
	// The update fetches the full representation, overwrites only the names,
	// and PUTs it all back, so fields the controller does not manage survive.
	var putBody map[string]any
	var putRaw string
	m := &muxHandler{t: t, routes: map[string]func(http.ResponseWriter, *http.Request){
		"GET " + usersBase + "/u1": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"id":"u1","username":"alice","email":"alice@example.com","firstName":"Old","lastName":"Name","enabled":true,"emailVerified":true,"createdTimestamp":1764288000123,"requiredActions":["CONFIGURE_TOTP"],"attributes":{"department":["ops"]}}`)
		},
		"PUT " + usersBase + "/u1": func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			putRaw = string(body)
			putBody = decodeJSONObject(t, body)
			w.WriteHeader(http.StatusNoContent)
		},
	}}
	c, _ := newTestClient(t, m)

	if err := c.SetUserNames(context.Background(), "u1", UserNames{FirstName: "Alice", LastName: "Example"}); err != nil {
		t.Fatalf("SetUserNames: %v", err)
	}
	if putBody["firstName"] != "Alice" || putBody["lastName"] != "Example" {
		t.Errorf("names = %v %v, want Alice Example", putBody["firstName"], putBody["lastName"])
	}
	if putBody["username"] != "alice" || putBody["email"] != "alice@example.com" || putBody["enabled"] != true || putBody["emailVerified"] != true {
		t.Errorf("unmanaged scalar fields not preserved: %v", putBody)
	}
	if ra, ok := putBody["requiredActions"].([]any); !ok || len(ra) != 1 || ra[0] != "CONFIGURE_TOTP" {
		t.Errorf("requiredActions = %v, want preserved", putBody["requiredActions"])
	}
	attrs, ok := putBody["attributes"].(map[string]any)
	if !ok || attrs["department"] == nil {
		t.Errorf("attributes = %v, want preserved", putBody["attributes"])
	}
	// Fields pass through as raw JSON, so a large number keeps every digit.
	if !strings.Contains(putRaw, `"createdTimestamp":1764288000123`) {
		t.Errorf("createdTimestamp not passed through verbatim: %s", putRaw)
	}
}

func TestSetUserNamesLeavesEmptyFieldAlone(t *testing.T) {
	var putBody map[string]any
	m := &muxHandler{t: t, routes: map[string]func(http.ResponseWriter, *http.Request){
		"GET " + usersBase + "/u1": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"id":"u1","firstName":"Old","lastName":"Kept"}`)
		},
		"PUT " + usersBase + "/u1": func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			putBody = decodeJSONObject(t, body)
			w.WriteHeader(http.StatusNoContent)
		},
	}}
	c, _ := newTestClient(t, m)

	if err := c.SetUserNames(context.Background(), "u1", UserNames{FirstName: "New"}); err != nil {
		t.Fatalf("SetUserNames: %v", err)
	}
	if putBody["firstName"] != "New" {
		t.Errorf("firstName = %v, want New", putBody["firstName"])
	}
	if putBody["lastName"] != "Kept" {
		t.Errorf("lastName = %v, want the fetched Kept left alone", putBody["lastName"])
	}
}

func TestSetUserNamesNotFound(t *testing.T) {
	h := &recordingHandler{
		t: t, wantMethod: http.MethodGet, wantPath: usersBase + "/missing",
		status:   http.StatusNotFound,
		respBody: `{"error":"User not found"}`,
	}
	c, _ := newTestClient(t, h)
	if err := c.SetUserNames(context.Background(), "missing", UserNames{FirstName: "X"}); !IsNotFound(err) {
		t.Errorf("err = %v, want IsNotFound", err)
	}
}
