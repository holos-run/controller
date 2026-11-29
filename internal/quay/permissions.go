package quay

import (
	"context"
	"net/http"
	"net/url"
)

// Quay repository permission role values, as PUT
// /api/v1/repository/{repository}/permissions/user/{username} accepts them.
// They are the same three roles a prototype grants.
const (
	// RepositoryRoleRead grants pull on the repository.
	RepositoryRoleRead = "read"
	// RepositoryRoleWrite grants pull and push on the repository.
	RepositoryRoleWrite = "write"
	// RepositoryRoleAdmin grants full control of the repository.
	RepositoryRoleAdmin = "admin"
)

// RepositoryUserPermission is one entry of a repository's user permissions:
// the role a user, or a robot (whose name is "<org>+<shortname>"), holds on
// the repository.
type RepositoryUserPermission struct {
	// Name is the user or robot name.
	Name string `json:"name"`
	// Role is the repository role: read, write or admin.
	Role string `json:"role"`
	// IsRobot reports whether the permission belongs to a robot account.
	IsRobot bool `json:"is_robot,omitempty"`
}

// listRepositoryUserPermissionsResponse is the
// GET /api/v1/repository/{repository}/permissions/user/ envelope: a map from
// user name to that user's permission.
type listRepositoryUserPermissionsResponse struct {
	Permissions map[string]RepositoryUserPermission `json:"permissions"`
}

// setRepositoryUserPermissionRequest is the
// PUT /api/v1/repository/{repository}/permissions/user/{username} body.
type setRepositoryUserPermissionRequest struct {
	Role string `json:"role"`
}

// repositoryUserPermissionsPath builds
// /api/v1/repository/{ns}/{repo}/permissions/user/ with each segment escaped.
func repositoryUserPermissionsPath(ns, repo string) string {
	return repositoryPath(ns, repo) + "/permissions/user/"
}

// ListRepositoryUserPermissions returns the user and robot permissions on the
// repository ns/repo keyed by user name, via
// GET /api/v1/repository/{ns}/{repo}/permissions/user/. A missing repository
// is returned as an *APIError reporting IsNotFound.
func (c *Client) ListRepositoryUserPermissions(ctx context.Context, ns, repo string) (map[string]RepositoryUserPermission, error) {
	out := &listRepositoryUserPermissionsResponse{}
	if err := c.doJSON(ctx, http.MethodGet, repositoryUserPermissionsPath(ns, repo), nil, out); err != nil {
		return nil, err
	}
	if out.Permissions == nil {
		out.Permissions = map[string]RepositoryUserPermission{}
	}
	for name, p := range out.Permissions {
		if p.Name == "" {
			p.Name = name
			out.Permissions[name] = p
		}
	}
	return out.Permissions, nil
}

// SetRepositoryUserPermission grants user (a user or a robot named
// "<org>+<shortname>") role on the repository ns/repo via
// PUT /api/v1/repository/{ns}/{repo}/permissions/user/{username}. The PUT
// creates the permission or changes its role, so it is idempotent.
func (c *Client) SetRepositoryUserPermission(ctx context.Context, ns, repo, user, role string) error {
	req := setRepositoryUserPermissionRequest{Role: role}
	path := repositoryUserPermissionsPath(ns, repo) + url.PathEscape(user)
	return c.doJSON(ctx, http.MethodPut, path, req, nil)
}
