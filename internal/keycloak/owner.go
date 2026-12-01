package keycloak

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
)

// OwnerUIDAttr is the attribute holos-controller writes on a Keycloak client,
// group or user it creates. Its value is the UID of the holos.run resource that
// created the object. A reconcile that finds the object without a record of the
// create in the resource's status reads it to tell an object its own resource
// created from a foreign one: only an object whose value equals the resource's
// UID counts as created by it. An adopted object never gets the attribute.
const OwnerUIDAttr = "holos.run/owner-uid"

// SetGroupAttribute sets one attribute of the group to the single value,
// losslessly: it fetches the full GroupRepresentation via
// GET /admin/realms/{realm}/groups/{id}, sets the key in its attributes map and
// PUTs the representation back. Keycloak's group update replaces the whole
// attribute map with the one it is sent, so the fetched map is sent with the key
// merged in, keeping every other attribute. A missing group is returned as an
// *APIError reporting IsNotFound.
func (c *Client) SetGroupAttribute(ctx context.Context, groupID, key, value string) error {
	path := c.adminPath("/groups/" + url.PathEscape(groupID))
	return c.setAttribute(ctx, path, key, value)
}

// SetUserAttribute sets one attribute of the user to the single value the same
// lossless way SetGroupAttribute does, through
// GET and PUT /admin/realms/{realm}/users/{id}, then reads the user again and
// reports whether Keycloak stored the value. A realm whose user profile does not
// declare the attribute, and does not enable unmanaged attributes, drops it
// without an error; stored is false then.
func (c *Client) SetUserAttribute(ctx context.Context, userID, key, value string) (bool, error) {
	path := c.adminPath("/users/" + url.PathEscape(userID))
	if err := c.setAttribute(ctx, path, key, value); err != nil {
		return false, err
	}
	var got struct {
		Attributes map[string][]string `json:"attributes"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &got); err != nil {
		return false, err
	}
	return AttributeValue(got.Attributes, key) == value, nil
}

// setAttribute fetches the representation at path, merges key=[value] into its
// attributes map, and PUTs the representation back with every other field
// passed through as raw JSON.
func (c *Client) setAttribute(ctx context.Context, path, key, value string) error {
	raw := map[string]json.RawMessage{}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return err
	}
	attrs := map[string]json.RawMessage{}
	if b, ok := raw["attributes"]; ok && len(b) > 0 && string(b) != "null" {
		if err := json.Unmarshal(b, &attrs); err != nil {
			return err
		}
	}
	// Marshaling a string slice cannot fail.
	v, _ := json.Marshal([]string{value})
	attrs[key] = v
	b, err := json.Marshal(attrs)
	if err != nil {
		return err
	}
	raw["attributes"] = b
	return c.doJSON(ctx, http.MethodPut, path, raw, nil)
}

// AttributeValue returns the first value of key in a group or user attribute
// map, or "" when the key is absent or has no value.
func AttributeValue(attrs map[string][]string, key string) string {
	if v := attrs[key]; len(v) > 0 {
		return v[0]
	}
	return ""
}
