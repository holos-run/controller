package keycloak

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// FGAP v2 delegates membership through two independent permissions: view and
// manage-membership on the target group, and view and manage-group-membership
// on Users. The latter permits choosing existing users, never editing them.
// Keycloak creates authorization resources when resourceType is supplied; the
// system-managed admin-permissions client does not accept resource POSTs.
const (
	ScopeView                  = "view"
	ScopeViewMembers           = "view-members"
	ScopeManageMembership      = "manage-membership"
	ScopeManageGroupMembership = "manage-group-membership"
	// ScopeManageMembers manages user profiles; it is deliberately not delegated.
	ScopeManageMembers = "manage-members"
)

// GroupPolicy is the subset of an Authorization Services group policy the
// reconciler creates to name the custodian group(s) a permission applies to.
type GroupPolicy struct {
	// ID is the policy's UUID (read-only).
	ID string `json:"id,omitempty"`
	// Name is the policy name.
	Name string `json:"name"`
	// Type is the policy type, always "group" here.
	Type             string `json:"type,omitempty"`
	Logic            string `json:"logic,omitempty"`
	DecisionStrategy string `json:"decisionStrategy,omitempty"`
	// Groups are the group definitions the policy grants to.
	Groups []GroupPolicyMember `json:"groups,omitempty"`
}

// GroupPolicyMember references a group within a group policy by its UUID.
type GroupPolicyMember struct {
	// ID is the custodian group's UUID.
	ID string `json:"id"`
	// ExtendChildren, when true, also applies to the group's children.
	ExtendChildren bool `json:"extendChildren"`
}

// ScopePermission is the subset of an Authorization Services scope-permission
// the reconciler creates to bind the declared scopes
// over a role group to a custodian group policy.
type ScopePermission struct {
	// ID is the permission's UUID (read-only).
	ID string `json:"id,omitempty"`
	// Name is the permission name.
	Name string `json:"name"`
	// Type is the permission type, always "scope" here.
	Type             string `json:"type,omitempty"`
	Logic            string `json:"logic,omitempty"`
	DecisionStrategy string `json:"decisionStrategy,omitempty"`
	// ResourceType is the FGAP v2 admin resource type the permission is scoped
	// to, "Groups" for a group permission. Setting it is what makes Keycloak
	// resolve each entry in Resources as an object of that type and create the
	// per-object authorization resource on demand, instead of requiring a
	// resource this client is not allowed to POST.
	ResourceType string `json:"resourceType,omitempty"`
	// Resources are the objects the permission applies to. With ResourceType
	// set they are the target objects' own UUIDs — for "Groups", the role
	// group's Keycloak group UUID.
	Resources []string `json:"resources"`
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
// membership scope over a role group (ADR-20), and the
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

// GetGroupPolicy reads the complete typed policy, including current group IDs.
func (c *Client) GetGroupPolicy(ctx context.Context, clientID, id string) (*GroupPolicy, error) {
	var policy GroupPolicy
	err := c.doJSON(ctx, http.MethodGet, c.authzPath(clientID, "/policy/group/"+url.PathEscape(id)), nil, &policy)
	return &policy, err
}

// GetScopePermission hydrates the associations omitted by Keycloak's typed GET.
// Resource names are the underlying group UUIDs; resource _ids are Authz IDs
// and must not be sent back as group IDs in an update.
func (c *Client) GetScopePermission(ctx context.Context, clientID, id string) (*ScopePermission, error) {
	var permission ScopePermission
	if err := c.doJSON(ctx, http.MethodGet, c.authzPath(clientID, "/permission/scope/"+url.PathEscape(id)), nil, &permission); err != nil {
		return nil, err
	}
	for _, association := range []struct {
		suffix string
		target *[]string
		useID  bool
	}{
		{"resources", &permission.Resources, false}, {"scopes", &permission.Scopes, false}, {"associatedPolicies", &permission.Policies, true},
	} {
		var values []authzNamed
		if err := c.doJSON(ctx, http.MethodGet, c.authzPath(clientID, "/policy/"+url.PathEscape(id)+"/"+association.suffix), nil, &values); err != nil {
			return nil, err
		}
		*association.target = nil
		for _, value := range values {
			if association.useID {
				*association.target = append(*association.target, value.ID)
			} else {
				*association.target = append(*association.target, value.Name)
			}
		}
	}
	// Keycloak represents a permission over all objects with the type-level
	// resource (for example name "Users"). The write representation omits
	// Resources for that same grant; normalize the server's read representation.
	if len(permission.Resources) == 1 && permission.Resources[0] == permission.ResourceType {
		permission.Resources = nil
	}
	return &permission, nil
}

// EnsureGroupPolicy upgrades existing policies and repairs changed group IDs.
// Looking up by name each time avoids trusting IDs from stale controller status.
func (c *Client) EnsureGroupPolicy(ctx context.Context, clientID string, desired GroupPolicy) (string, bool, error) {
	desired.Type, desired.Logic, desired.DecisionStrategy = "group", "POSITIVE", "UNANIMOUS"
	id, err := c.FindPolicyByName(ctx, clientID, desired.Name)
	if err != nil {
		return "", false, err
	}
	if id == "" {
		id, err = c.CreateGroupPolicy(ctx, clientID, desired)
		if !IsConflict(err) {
			return id, err == nil, err
		}
		id, err = c.FindPolicyByName(ctx, clientID, desired.Name)
		if err != nil {
			return "", false, err
		}
	}
	if id == "" {
		return "", false, fmt.Errorf("policy %q not found after create conflict", desired.Name)
	}
	current, err := c.GetGroupPolicy(ctx, clientID, id)
	if err != nil {
		return id, false, err
	}
	equal := current.Type == desired.Type && current.Logic == desired.Logic && current.DecisionStrategy == desired.DecisionStrategy && len(current.Groups) == len(desired.Groups)
	for _, g := range desired.Groups {
		equal = equal && slices.Contains(current.Groups, g)
	}
	if equal {
		return id, false, nil
	}
	desired.ID = id
	err = c.doJSON(ctx, http.MethodPut, c.authzPath(clientID, "/policy/group/"+url.PathEscape(id)), desired, nil)
	return id, err == nil, err
}

// EnsureScopePermission converges all managed associations, including removing
// obsolete manage-members grants, without stamping a mutation on unchanged reads.
func (c *Client) EnsureScopePermission(ctx context.Context, clientID string, desired ScopePermission) (string, bool, error) {
	desired.Type, desired.Logic, desired.DecisionStrategy = "scope", "POSITIVE", "UNANIMOUS"
	if desired.Resources == nil {
		desired.Resources = []string{}
	}
	id, err := c.FindPermissionByName(ctx, clientID, desired.Name)
	if err != nil {
		return "", false, err
	}
	if id == "" {
		id, err = c.CreateScopePermission(ctx, clientID, desired)
		if !IsConflict(err) {
			return id, err == nil, err
		}
		id, err = c.FindPermissionByName(ctx, clientID, desired.Name)
		if err != nil {
			return "", false, err
		}
	}
	if id == "" {
		return "", false, fmt.Errorf("permission %q not found after create conflict", desired.Name)
	}
	current, err := c.GetScopePermission(ctx, clientID, id)
	if err != nil {
		return id, false, err
	}
	if current.Type == desired.Type && current.Logic == desired.Logic && current.DecisionStrategy == desired.DecisionStrategy && current.ResourceType == desired.ResourceType && stringSetEqual(current.Resources, desired.Resources) && stringSetEqual(current.Scopes, desired.Scopes) && stringSetEqual(current.Policies, desired.Policies) {
		return id, false, nil
	}
	desired.ID = id
	err = c.doJSON(ctx, http.MethodPut, c.authzPath(clientID, "/permission/scope/"+url.PathEscape(id)), desired, nil)
	return id, err == nil, err
}

func stringSetEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for _, value := range a {
		if !slices.Contains(b, value) {
			return false
		}
	}
	return true
}

// ListScopePermissions returns the complete matching scope permissions. Keycloak
// searches names by substring and paginates, so exact prefix/type filtering and
// every page are required before this list can define shared authorization.
func (c *Client) ListScopePermissions(ctx context.Context, clientID, prefix string) ([]ScopePermission, error) {
	const pageSize = 100
	var out []ScopePermission
	for first := 0; ; first += pageSize {
		query := url.Values{"name": {prefix}, "first": {strconv.Itoa(first)}, "max": {strconv.Itoa(pageSize)}}
		var page []ScopePermission
		if err := c.doJSON(ctx, http.MethodGet, c.authzPath(clientID, "/permission?"+query.Encode()), nil, &page); err != nil {
			return nil, err
		}
		for _, permission := range page {
			if permission.Type != "scope" || !strings.HasPrefix(permission.Name, prefix) {
				continue
			}
			current, err := c.GetScopePermission(ctx, clientID, permission.ID)
			if IsNotFound(err) {
				continue
			}
			if err != nil {
				return nil, err
			}
			out = append(out, *current)
		}
		if len(page) < pageSize {
			return out, nil
		}
	}
}
