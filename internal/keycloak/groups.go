package keycloak

import (
	"context"
	"net/http"
	"net/url"
	"strings"
)

// Group is the subset of a Keycloak group representation the reconcilers read
// back. Keycloak returns more fields; only the ones the controller uses are
// decoded.
type Group struct {
	// ID is the group's UUID.
	ID string `json:"id,omitempty"`
	// Name is the group's leaf name (not the full path).
	Name string `json:"name,omitempty"`
	// Path is the group's full path, e.g. /projects/my-project/roles/owner.
	Path string `json:"path,omitempty"`
	// SubGroups are the group's immediate children, populated by GetGroup (the
	// single-group endpoint embeds children) but not by group-by-path.
	SubGroups []Group `json:"subGroups,omitempty"`
	// Attributes are the group's attributes, each key holding a list of values.
	// GetGroup returns them; the controller reads OwnerUIDAttr from them.
	Attributes map[string][]string `json:"attributes,omitempty"`
}

// createGroupRequest is the body for POST .../groups and
// POST .../groups/{parentId}/children. Keycloak's GroupRepresentation accepts
// more; the controller sends the leaf name and, for the leaf a claim-model
// reconciler creates, its attributes.
type createGroupRequest struct {
	Name       string              `json:"name"`
	Attributes map[string][]string `json:"attributes,omitempty"`
}

// normalizePath ensures a group path has exactly one leading slash and no
// trailing slash, so "projects/p/roles/owner", "/projects/p/roles/owner", and
// "/projects/p/roles/owner/" all canonicalize identically. The empty/root path
// canonicalizes to "".
func normalizePath(path string) string {
	trimmed := strings.Trim(path, "/")
	if trimmed == "" {
		return ""
	}
	return "/" + trimmed
}

// groupByPathPath builds the group-by-path lookup path. The Admin API expects
// the path WITHOUT a leading slash after group-by-path/, with each segment
// escaped, e.g. /admin/realms/{realm}/group-by-path/projects/my-project.
func (c *Client) groupByPathPath(path string) string {
	segments := strings.Split(strings.Trim(path, "/"), "/")
	for i, seg := range segments {
		segments[i] = url.PathEscape(seg)
	}
	return c.adminPath("/group-by-path/" + strings.Join(segments, "/"))
}

// GetGroupByPath fetches the group at the given full path (e.g.
// projects/my-project/roles/owner) via
// GET /admin/realms/{realm}/group-by-path/{path}. A leading slash is optional.
// A missing group is returned as an *APIError reporting IsNotFound.
func (c *Client) GetGroupByPath(ctx context.Context, path string) (*Group, error) {
	g := &Group{}
	if err := c.doJSON(ctx, http.MethodGet, c.groupByPathPath(path), nil, g); err != nil {
		return nil, err
	}
	return g, nil
}

// GetGroup fetches a single group by its UUID via
// GET /admin/realms/{realm}/groups/{id}; the response embeds the group's
// immediate subGroups. A missing group is returned as an *APIError reporting
// IsNotFound.
func (c *Client) GetGroup(ctx context.Context, id string) (*Group, error) {
	g := &Group{}
	path := c.adminPath("/groups/" + url.PathEscape(id))
	if err := c.doJSON(ctx, http.MethodGet, path, nil, g); err != nil {
		return nil, err
	}
	return g, nil
}

// CreateTopLevelGroup creates a top-level (realm-root) group named name via
// POST /admin/realms/{realm}/groups and returns its UUID (parsed from the
// Location header). When the group already exists Keycloak responds 409;
// CreateTopLevelGroup surfaces that as an *APIError reporting IsConflict so
// callers can treat a re-run as idempotent (use EnsureGroupByPath for the
// idempotent convenience).
func (c *Client) CreateTopLevelGroup(ctx context.Context, name string) (string, error) {
	return c.createTopLevelGroup(ctx, name, nil)
}

func (c *Client) createTopLevelGroup(ctx context.Context, name string, attrs map[string][]string) (string, error) {
	return c.doCreate(ctx, c.adminPath("/groups"), createGroupRequest{Name: name, Attributes: attrs})
}

// CreateChildGroup creates a child group named name under the parent group
// identified by parentID via
// POST /admin/realms/{realm}/groups/{parentId}/children, returning the child's
// UUID. An already-existing child is surfaced as an *APIError reporting
// IsConflict.
func (c *Client) CreateChildGroup(ctx context.Context, parentID, name string) (string, error) {
	return c.createChildGroup(ctx, parentID, name, nil)
}

func (c *Client) createChildGroup(ctx context.Context, parentID, name string, attrs map[string][]string) (string, error) {
	path := c.adminPath("/groups/" + url.PathEscape(parentID) + "/children")
	return c.doCreate(ctx, path, createGroupRequest{Name: name, Attributes: attrs})
}

// DeleteGroup deletes the group identified by id via
// DELETE /admin/realms/{realm}/groups/{id}. A missing group is returned as an
// *APIError reporting IsNotFound; use DeleteGroupByPathIfExists to treat that as
// success.
func (c *Client) DeleteGroup(ctx context.Context, id string) error {
	path := c.adminPath("/groups/" + url.PathEscape(id))
	return c.doJSON(ctx, http.MethodDelete, path, nil, nil)
}

// DeleteGroupByPathIfExists deletes the group at the given full path, resolving
// it to a UUID first, and returns nil when the group is already absent — so the
// call is idempotent for cleanup and finalizer logic.
func (c *Client) DeleteGroupByPathIfExists(ctx context.Context, path string) error {
	g, err := c.GetGroupByPath(ctx, path)
	if err != nil {
		if IsNotFound(err) {
			return nil
		}
		return err
	}
	err = c.DeleteGroup(ctx, g.ID)
	if IsNotFound(err) {
		return nil
	}
	return err
}

// EnsureGroupByPath idempotently ensures every node along the full path exists,
// creating any missing ancestor as a top-level or child group as appropriate,
// and returns the leaf group's UUID. It is the primary entry point for
// provisioning the nested tree projects/<p>/roles/* and projects/<p>/custodians/*:
// repeated calls converge without error, and a node another reconcile
// already created is reused rather than recreated.
//
// It resolves the deepest existing ancestor via group-by-path lookups, then
// creates each remaining segment in order. A 409 from a create (a concurrent
// reconcile won the race) is treated as benign: the now-existing node is
// re-resolved and the walk continues.
func (c *Client) EnsureGroupByPath(ctx context.Context, path string) (string, error) {
	id, _, err := c.EnsureGroupByPathCreated(ctx, path)
	return id, err
}

// EnsureGroupByPathCreated is EnsureGroupByPath that also reports whether the LEAF
// group was freshly created by this call (created=true) versus already present
// (created=false). It lets a caller distinguish "I created this group" from "this
// group already existed" — the signal a claim-model reconciler needs to avoid
// silently seizing a group another actor created in the race window between a
// not-found check and the create. Ancestors are still ensured idempotently; only
// the leaf's freshness is reported.
//
// created is true only when the leaf's own create returned a clean 201 (no prior
// existence, no 409 conflict). A leaf that already existed at entry, or whose
// create lost a 409 race, reports created=false.
func (c *Client) EnsureGroupByPathCreated(ctx context.Context, path string) (string, bool, error) {
	return c.EnsureGroupByPathCreatedWithAttributes(ctx, path, nil)
}

// EnsureGroupByPathCreatedWithAttributes is EnsureGroupByPathCreated that
// creates the leaf, when it creates it, with leafAttributes in the same request,
// so the attributes (notably OwnerUIDAttr) are on the group from the moment it
// exists. Ancestors are created without attributes, and a leaf that already
// existed is left as it is.
func (c *Client) EnsureGroupByPathCreatedWithAttributes(ctx context.Context, path string, leafAttributes map[string][]string) (string, bool, error) {
	normalized := normalizePath(path)
	if normalized == "" {
		return "", false, &APIError{StatusCode: http.StatusBadRequest, Method: http.MethodPost, Path: "groups", Message: "empty group path"}
	}

	// Fast path: the whole path already exists — the leaf was not created here.
	if g, err := c.GetGroupByPath(ctx, normalized); err == nil {
		return g.ID, false, nil
	} else if !IsNotFound(err) {
		return "", false, err
	}

	segments := strings.Split(strings.TrimPrefix(normalized, "/"), "/")
	var parentID string
	var prefix string
	leafCreated := false
	for i, seg := range segments {
		prefix += "/" + seg
		isLeaf := i == len(segments)-1
		// Is this node already present? Resolve it and descend.
		if g, err := c.GetGroupByPath(ctx, prefix); err == nil {
			parentID = g.ID
			continue
		} else if !IsNotFound(err) {
			return "", false, err
		}

		// Create the missing node, tolerating a concurrent creator's 409 by
		// re-resolving it. Also re-resolve when the create succeeds but returns
		// no id (a 2xx without a Location header), so a follow-up child create
		// never runs with an empty parentID.
		var attrs map[string][]string
		if isLeaf {
			attrs = leafAttributes
		}
		id, err := c.createGroupNode(ctx, i, parentID, seg, attrs)
		switch {
		case err == nil:
			if isLeaf {
				leafCreated = true
			}
		case IsConflict(err):
			// A concurrent actor created this node in the race window. It is not ours.
			id = ""
		default:
			return "", false, err
		}
		if id == "" {
			g, gerr := c.GetGroupByPath(ctx, prefix)
			if gerr != nil {
				return "", false, gerr
			}
			id = g.ID
		}
		parentID = id
	}
	return parentID, leafCreated, nil
}

// createGroupNode creates one segment of a path walk: a top-level group when it
// is the first segment (index 0, no parent), otherwise a child under parentID.
func (c *Client) createGroupNode(ctx context.Context, index int, parentID, name string, attrs map[string][]string) (string, error) {
	if index == 0 {
		return c.createTopLevelGroup(ctx, name, attrs)
	}
	return c.createChildGroup(ctx, parentID, name, attrs)
}
