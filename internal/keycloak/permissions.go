package keycloak

import (
	"context"
	"net/http"
	"net/url"
)

// Fine-Grained Admin Permissions v2 (FGAP v2, Keycloak >= 26.2) realizes
// custodian delegation natively: a permission scoped to a role group grants a
// custodian group the manage-members / manage-membership scopes over it, so a
// custodian adds/removes the role group's members without realm-admin rights
// (ADR-20, "Custodian delegation — FGAP v2 group scope").
//
// FGAP v2 is built on Keycloak's Authorization Services hosted by a realm
// management client (the "admin-permissions" client). The delegation is exactly
// two authorization objects on that client: a group policy naming the custodian
// group, and a scope permission that binds the manage-members/manage-membership
// scopes over the role group — named by its Keycloak UUID in Resources, under
// ResourceType "Groups" — to that policy. This file is the thin REST seam over
// those endpoints; the controller (ADR-20 Phase 4) sequences them. It exists
// because the design uses native delegation (custodianDelegation: fgap-v2 is the
// default); the controller-layer alternative needs none of it.
//
// Maintainer's note: the per-group authorization *resource* is created by
// Keycloak itself when the scope permission names the group under a
// ResourceType, and MUST NOT be POSTed by this client. The
// admin-permissions client is system-managed and its resource set is fixed at
// the four type-level resources (Clients, Groups, Roles, Users); a POST to
// .../authz/resource-server/resource against it is rejected with 400
// {"error":"unknown_error"} for any body, including a minimal one. Do not add a
// resource-creation call back here.

// Group permission scopes FGAP v2 defines for delegating membership management
// over a group.
const (
	// ScopeManageMembers permits adding/removing the group's direct members.
	ScopeManageMembers = "manage-members"
	// ScopeManageMembership permits managing the group's membership relations
	// (e.g. nested membership). The design grants both to a custodian.
	ScopeManageMembership = "manage-membership"
)

// GroupPolicy is the subset of an Authorization Services group policy the
// reconciler creates to name the custodian group(s) a permission applies to.
type GroupPolicy struct {
	// ID is the policy's UUID (read-only).
	ID string `json:"id,omitempty"`
	// Name is the policy name.
	Name string `json:"name"`
	// Type is the policy type, always "group" here.
	Type string `json:"type,omitempty"`
	// Groups are the group definitions the policy grants to.
	Groups []GroupPolicyMember `json:"groups,omitempty"`
}

// GroupPolicyMember references a group within a group policy by its UUID.
type GroupPolicyMember struct {
	// ID is the custodian group's UUID.
	ID string `json:"id"`
	// ExtendChildren, when true, also applies to the group's children.
	ExtendChildren bool `json:"extendChildren,omitempty"`
}

// ScopePermission is the subset of an Authorization Services scope-permission
// the reconciler creates to bind the manage-members/manage-membership scopes
// over a role group to a custodian group policy.
type ScopePermission struct {
	// ID is the permission's UUID (read-only).
	ID string `json:"id,omitempty"`
	// Name is the permission name.
	Name string `json:"name"`
	// Type is the permission type, always "scope" here.
	Type string `json:"type,omitempty"`
	// ResourceType is the FGAP v2 admin resource type the permission is scoped
	// to, "Groups" for a group permission. Setting it is what makes Keycloak
	// resolve each entry in Resources as an object of that type and create the
	// per-object authorization resource on demand, instead of requiring a
	// resource this client is not allowed to POST.
	ResourceType string `json:"resourceType,omitempty"`
	// Resources are the objects the permission applies to. With ResourceType
	// set they are the target objects' own UUIDs — for "Groups", the role
	// group's Keycloak group UUID.
	Resources []string `json:"resources,omitempty"`
	// Scopes are the scope IDs (or names) granted.
	Scopes []string `json:"scopes,omitempty"`
	// Policies are the policy IDs evaluated to grant the permission.
	Policies []string `json:"policies,omitempty"`
}

// authzPath builds a path under the admin-permissions client's authorization
// resource server, /admin/realms/{realm}/clients/{permClientUUID}/authz/resource-server.
// The caller passes the permission (admin-permissions) client's UUID, resolved
// once via FindClientByClientID("admin-permissions").
func (c *Client) authzPath(permClientUUID, suffix string) string {
	return c.adminPath("/clients/" + url.PathEscape(permClientUUID) + "/authz/resource-server" + suffix)
}

// CreateGroupPolicy creates an FGAP v2 group policy naming the custodian
// group(s) via POST .../authz/resource-server/policy/group, and returns its
// UUID. An already-existing policy is surfaced as an *APIError reporting
// IsConflict.
func (c *Client) CreateGroupPolicy(ctx context.Context, permClientUUID string, policy GroupPolicy) (string, error) {
	if policy.Type == "" {
		policy.Type = "group"
	}
	return c.doCreateReturningBody(ctx, c.authzPath(permClientUUID, "/policy/group"), policy)
}

// authzNamed is the minimal shape of an Authorization Services policy or
// permission returned by the search endpoints — just the id and name, enough to
// resolve a UUID by name when a create returned 409 (already exists) without an id.
type authzNamed struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// FindPolicyByName returns the UUID of the group policy whose name exactly matches
// via GET .../authz/resource-server/policy?name=, or "" when none exists. Keycloak's
// name filter is a substring match, so the exact name is selected from the results.
// It lets the reconciler recover a policy's id after a 409 create so the delegation
// can be pruned later by id.
func (c *Client) FindPolicyByName(ctx context.Context, permClientUUID, name string) (string, error) {
	return c.findAuthzByName(ctx, permClientUUID, "/policy", name)
}

// FindPermissionByName returns the UUID of the scope permission whose name exactly
// matches via GET .../authz/resource-server/permission?name=, or "" when none
// exists. It is the permission analog of FindPolicyByName.
func (c *Client) FindPermissionByName(ctx context.Context, permClientUUID, name string) (string, error) {
	return c.findAuthzByName(ctx, permClientUUID, "/permission", name)
}

// findAuthzByName queries an Authorization Services search endpoint (policy or
// permission) by name and returns the id of the exact-name match, or "" when none
// matches. Keycloak's name filter is a substring match, so it selects the entry
// whose name equals name exactly.
func (c *Client) findAuthzByName(ctx context.Context, permClientUUID, kindSuffix, name string) (string, error) {
	q := url.Values{"name": {name}}
	path := c.authzPath(permClientUUID, kindSuffix+"?"+q.Encode())
	var results []authzNamed
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &results); err != nil {
		return "", err
	}
	for _, r := range results {
		if r.Name == name {
			return r.ID, nil
		}
	}
	return "", nil
}

// CreateScopePermission creates an FGAP v2 scope permission binding the given
// scopes over the groups named in Resources to the custodian group policy via
// POST .../authz/resource-server/permission/scope, and returns its UUID. This
// is the object that actually grants a custodian group the
// manage-members/manage-membership scope over a role group (ADR-20), and the
// only object this client creates against the group being delegated: Keycloak
// creates the backing authorization resource for each entry in Resources
// itself. Scopes may be named rather than given by id; Keycloak resolves them.
// An already-existing permission is surfaced as an *APIError reporting
// IsConflict.
func (c *Client) CreateScopePermission(ctx context.Context, permClientUUID string, permission ScopePermission) (string, error) {
	if permission.Type == "" {
		permission.Type = "scope"
	}
	return c.doCreateReturningBody(ctx, c.authzPath(permClientUUID, "/permission/scope"), permission)
}

// DeleteScopePermission deletes an FGAP v2 scope permission by its UUID via
// DELETE .../authz/resource-server/policy/{id}. In Keycloak's Authorization
// Services a scope permission is a policy, and the generic policy endpoint
// deletes any policy or permission by id (the type-specific
// /permission/scope/{id} delete is not exposed); creation, by contrast, uses
// the type-specific /permission/scope endpoint. A missing permission is
// returned as an *APIError reporting IsNotFound; use
// DeleteScopePermissionIfExists to treat that as success.
func (c *Client) DeleteScopePermission(ctx context.Context, permClientUUID, permissionID string) error {
	path := c.authzPath(permClientUUID, "/policy/"+url.PathEscape(permissionID))
	return c.doJSON(ctx, http.MethodDelete, path, nil, nil)
}

// DeleteScopePermissionIfExists deletes the scope permission and returns nil
// when it is already absent, so the call is idempotent for cleanup.
func (c *Client) DeleteScopePermissionIfExists(ctx context.Context, permClientUUID, permissionID string) error {
	err := c.DeleteScopePermission(ctx, permClientUUID, permissionID)
	if IsNotFound(err) {
		return nil
	}
	return err
}
