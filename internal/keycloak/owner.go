package keycloak

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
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

// AddGroupAttributeValue adds value to the list of the group's attribute key
// when the list does not already hold it, losslessly, the way
// SetGroupAttribute writes: it fetches the full GroupRepresentation, appends the
// value to the key's list and PUTs the representation back with every other
// attribute and field passed through. Other values of the key are kept. It
// reports whether it wrote the group; a group whose list already holds the value
// is not written. A missing group is returned as an *APIError reporting
// IsNotFound.
func (c *Client) AddGroupAttributeValue(ctx context.Context, groupID, key, value string) (bool, error) {
	path := c.adminPath("/groups/" + url.PathEscape(groupID))
	return c.updateAttributes(ctx, path, func(attrs map[string]json.RawMessage) (bool, error) {
		values, err := attributeValues(attrs, key)
		if err != nil {
			return false, err
		}
		next, added := AddAttributeValue(values, value)
		if !added {
			return false, nil
		}
		v, _ := json.Marshal(next)
		attrs[key] = v
		return true, nil
	})
}

// RemoveGroupAttributeValue removes value from the list of the group's
// attribute key, losslessly, the way AddGroupAttributeValue writes. Other values
// of the key are kept; the key itself is removed only when its list becomes
// empty. It reports whether it wrote the group; a group whose list does not hold
// the value is not written. A missing group is returned as an *APIError
// reporting IsNotFound.
func (c *Client) RemoveGroupAttributeValue(ctx context.Context, groupID, key, value string) (bool, error) {
	path := c.adminPath("/groups/" + url.PathEscape(groupID))
	return c.updateAttributes(ctx, path, func(attrs map[string]json.RawMessage) (bool, error) {
		values, err := attributeValues(attrs, key)
		if err != nil {
			return false, err
		}
		next, removed := RemoveAttributeValue(values, value)
		if !removed {
			return false, nil
		}
		if len(next) == 0 {
			delete(attrs, key)
			return true, nil
		}
		v, _ := json.Marshal(next)
		attrs[key] = v
		return true, nil
	})
}

// AddAttributeValue returns values with value appended, and true, when values
// does not hold it; otherwise it returns values unchanged and false. The input
// slice is never modified.
func AddAttributeValue(values []string, value string) ([]string, bool) {
	if slices.Contains(values, value) {
		return values, false
	}
	return append(slices.Clone(values), value), true
}

// RemoveAttributeValue returns values without any copy of value, and true, when
// values holds it; otherwise it returns values unchanged and false. The input
// slice is never modified. An empty result means the key should be removed.
func RemoveAttributeValue(values []string, value string) ([]string, bool) {
	if !slices.Contains(values, value) {
		return values, false
	}
	out := make([]string, 0, len(values)-1)
	for _, v := range values {
		if v != value {
			out = append(out, v)
		}
	}
	return out, true
}

// attributeValues decodes the value list of key from a raw attribute map. An
// absent key, or a null value, is an empty list.
func attributeValues(attrs map[string]json.RawMessage, key string) ([]string, error) {
	b, ok := attrs[key]
	if !ok || len(b) == 0 || string(b) == "null" {
		return nil, nil
	}
	var values []string
	if err := json.Unmarshal(b, &values); err != nil {
		return nil, err
	}
	return values, nil
}

// setAttribute fetches the representation at path, merges key=[value] into its
// attributes map, and PUTs the representation back with every other field
// passed through as raw JSON.
func (c *Client) setAttribute(ctx context.Context, path, key, value string) error {
	_, err := c.updateAttributes(ctx, path, func(attrs map[string]json.RawMessage) (bool, error) {
		// Marshaling a string slice cannot fail.
		v, _ := json.Marshal([]string{value})
		attrs[key] = v
		return true, nil
	})
	return err
}

// updateAttributes fetches the representation at path, lets mutate change its
// attributes map, and, when mutate reports a change, PUTs the representation
// back with every other attribute and field passed through as raw JSON, because
// Keycloak's update replaces the whole attribute map with the one it is sent. It
// reports whether it wrote.
func (c *Client) updateAttributes(ctx context.Context, path string, mutate func(map[string]json.RawMessage) (bool, error)) (bool, error) {
	raw := map[string]json.RawMessage{}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return false, err
	}
	attrs := map[string]json.RawMessage{}
	if b, ok := raw["attributes"]; ok && len(b) > 0 && string(b) != "null" {
		if err := json.Unmarshal(b, &attrs); err != nil {
			return false, err
		}
	}
	changed, err := mutate(attrs)
	if err != nil || !changed {
		return false, err
	}
	b, err := json.Marshal(attrs)
	if err != nil {
		return false, err
	}
	raw["attributes"] = b
	if err := c.doJSON(ctx, http.MethodPut, path, raw, nil); err != nil {
		return false, err
	}
	return true, nil
}

// AttributeValue returns the first value of key in a group or user attribute
// map, or "" when the key is absent or has no value.
func AttributeValue(attrs map[string][]string, key string) string {
	if v := attrs[key]; len(v) > 0 {
		return v[0]
	}
	return ""
}
