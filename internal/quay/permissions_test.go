package quay

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestListRepositoryUserPermissions(t *testing.T) {
	h := &recordingHandler{
		t: t, wantMethod: http.MethodGet, wantPath: "/api/v1/repository/acme/app/permissions/user/",
		respBody: `{"permissions":{"acme+pusher":{"role":"write","is_robot":true},"alice":{"name":"alice","role":"admin"}}}`,
	}
	c, _ := newTestClient(t, h)
	perms, err := c.ListRepositoryUserPermissions(t.Context(), "acme", "app")
	if err != nil {
		t.Fatalf("ListRepositoryUserPermissions: %v", err)
	}
	assertCommonRequest(t, h, false)
	if p := perms["acme+pusher"]; p.Name != "acme+pusher" || p.Role != "write" || !p.IsRobot {
		t.Errorf("robot permission = %+v", p)
	}
	if p := perms["alice"]; p.Role != "admin" {
		t.Errorf("alice permission = %+v", p)
	}
}

func TestSetRepositoryUserPermissionEscapesRobotName(t *testing.T) {
	h := &recordingHandler{t: t, wantMethod: http.MethodPut, wantPath: "/api/v1/repository/acme/app/permissions/user/acme+pusher"}
	c, _ := newTestClient(t, h)
	if err := c.SetRepositoryUserPermission(t.Context(), "acme", "app", "acme+pusher", RepositoryRoleWrite); err != nil {
		t.Fatalf("SetRepositoryUserPermission: %v", err)
	}
	assertCommonRequest(t, h, true)
	if h.gotBody["role"] != "write" {
		t.Errorf("body = %v, want role write", h.gotBody)
	}
}

// pagedRepos serves GET /api/v1/repository in pages keyed by next_page.
type pagedRepos struct {
	t     *testing.T
	pages map[string]listRepositoriesResponse
	seen  []string
}

func (p *pagedRepos) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/api/v1/repository" || r.URL.Query().Get("namespace") != "acme" {
		p.t.Errorf("unexpected request %s", r.URL)
	}
	token := r.URL.Query().Get("next_page")
	p.seen = append(p.seen, token)
	page, ok := p.pages[token]
	if !ok {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	_ = json.NewEncoder(w).Encode(page)
}

func TestListRepositoriesFollowsNextPage(t *testing.T) {
	h := &pagedRepos{t: t, pages: map[string]listRepositoriesResponse{
		"":   {Repositories: []Repository{{Namespace: "acme", Name: "a"}, {Name: "b"}}, NextPage: "p2"},
		"p2": {Repositories: []Repository{{Namespace: "acme", Name: "c"}}, NextPage: "p3"},
		"p3": {Repositories: []Repository{{Namespace: "acme", Name: "d"}}},
	}}
	c, _ := newTestClient(t, h)
	repos, err := c.ListRepositories(t.Context(), "acme")
	if err != nil {
		t.Fatalf("ListRepositories: %v", err)
	}
	var names []string
	for _, r := range repos {
		if r.Namespace != "acme" {
			t.Errorf("repo %q namespace = %q", r.Name, r.Namespace)
		}
		names = append(names, r.Name)
	}
	if len(names) != 4 || names[0] != "a" || names[3] != "d" {
		t.Errorf("repos = %v, want a b c d", names)
	}
	if len(h.seen) != 3 || h.seen[0] != "" || h.seen[1] != "p2" || h.seen[2] != "p3" {
		t.Errorf("pages requested = %q", h.seen)
	}
}

func TestListRepositoriesStopsOnRepeatedNextPage(t *testing.T) {
	h := &pagedRepos{t: t, pages: map[string]listRepositoriesResponse{
		"":   {Repositories: []Repository{{Name: "a"}}, NextPage: "p2"},
		"p2": {Repositories: []Repository{{Name: "b"}}, NextPage: "p2"},
	}}
	c, _ := newTestClient(t, h)
	repos, err := c.ListRepositories(t.Context(), "acme")
	if err != nil || len(repos) != 2 {
		t.Fatalf("ListRepositories = %v, %v; want two repositories", repos, err)
	}
}
