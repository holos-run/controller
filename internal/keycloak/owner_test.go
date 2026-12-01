package keycloak

import (
	"context"
	"io"
	"net/http"
	"slices"
	"testing"
)

func TestEnsureGroupByPathCreatedWithAttributesMarksLeafOnly(t *testing.T) {
	bodies := map[string]map[string]any{}
	routes := map[string]func(http.ResponseWriter, *http.Request){}
	for _, p := range []string{"/projects/p", "/projects"} {
		routes["GET "+adminPathPrefix+"/realms/holos/group-by-path"+p] = func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		}
	}
	routes["POST "+groupsBase] = func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies["projects"] = decodeJSONObject(t, body)
		w.Header().Set("Location", "https://kc/admin/realms/holos/groups/id-projects")
		w.WriteHeader(http.StatusCreated)
	}
	routes["POST "+groupsBase+"/id-projects/children"] = func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies["p"] = decodeJSONObject(t, body)
		w.Header().Set("Location", "https://kc/admin/realms/holos/groups/id-p")
		w.WriteHeader(http.StatusCreated)
	}
	c, _ := newTestClient(t, &muxHandler{t: t, routes: routes})

	id, created, err := c.EnsureGroupByPathCreatedWithAttributes(context.Background(), "projects/p",
		map[string][]string{OwnerUIDAttr: {"uid-1"}})
	if err != nil {
		t.Fatalf("EnsureGroupByPathCreatedWithAttributes: %v", err)
	}
	if id != "id-p" || !created {
		t.Errorf("got (%q, %v), want (id-p, true)", id, created)
	}
	if _, ok := bodies["projects"]["attributes"]; ok {
		t.Errorf("ancestor created with attributes: %v", bodies["projects"])
	}
	attrs, _ := bodies["p"]["attributes"].(map[string]any)
	if v, _ := attrs[OwnerUIDAttr].([]any); len(v) != 1 || v[0] != "uid-1" {
		t.Errorf("leaf attributes = %v, want %s=[uid-1]", bodies["p"]["attributes"], OwnerUIDAttr)
	}
}

func TestSetGroupAttributeKeepsOtherAttributes(t *testing.T) {
	var put map[string]any
	m := &muxHandler{t: t, routes: map[string]func(http.ResponseWriter, *http.Request){
		"GET " + groupsBase + "/g1": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"id":"g1","name":"owner","path":"/p/owner","attributes":{"team":["ops"]}}`)
		},
		"PUT " + groupsBase + "/g1": func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			put = decodeJSONObject(t, body)
			w.WriteHeader(http.StatusNoContent)
		},
	}}
	c, _ := newTestClient(t, m)
	if err := c.SetGroupAttribute(context.Background(), "g1", OwnerUIDAttr, "uid-1"); err != nil {
		t.Fatalf("SetGroupAttribute: %v", err)
	}
	if put["name"] != "owner" {
		t.Errorf("name not passed through: %v", put)
	}
	attrs, _ := put["attributes"].(map[string]any)
	if attrs["team"] == nil {
		t.Errorf("other attribute dropped: %v", attrs)
	}
	if v, _ := attrs[OwnerUIDAttr].([]any); len(v) != 1 || v[0] != "uid-1" {
		t.Errorf("%s = %v, want [uid-1]", OwnerUIDAttr, attrs[OwnerUIDAttr])
	}
}

func TestSetUserAttributeReportsWhetherStored(t *testing.T) {
	for _, tc := range []struct {
		name     string
		readBack string
		want     bool
	}{
		{"stored", `{"id":"u1","attributes":{"holos.run/owner-uid":["uid-1"]}}`, true},
		{"dropped by the user profile", `{"id":"u1"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gets := 0
			var put map[string]any
			m := &muxHandler{t: t, routes: map[string]func(http.ResponseWriter, *http.Request){
				"GET " + usersBase + "/u1": func(w http.ResponseWriter, _ *http.Request) {
					gets++
					w.WriteHeader(http.StatusOK)
					if gets == 1 {
						_, _ = io.WriteString(w, `{"id":"u1","email":"alice@example.com"}`)
						return
					}
					_, _ = io.WriteString(w, tc.readBack)
				},
				"PUT " + usersBase + "/u1": func(w http.ResponseWriter, r *http.Request) {
					body, _ := io.ReadAll(r.Body)
					put = decodeJSONObject(t, body)
					w.WriteHeader(http.StatusNoContent)
				},
			}}
			c, _ := newTestClient(t, m)
			stored, err := c.SetUserAttribute(context.Background(), "u1", OwnerUIDAttr, "uid-1")
			if err != nil {
				t.Fatalf("SetUserAttribute: %v", err)
			}
			if stored != tc.want {
				t.Errorf("stored = %v, want %v", stored, tc.want)
			}
			if put["email"] != "alice@example.com" {
				t.Errorf("email not passed through: %v", put)
			}
			attrs, _ := put["attributes"].(map[string]any)
			if v, _ := attrs[OwnerUIDAttr].([]any); len(v) != 1 || v[0] != "uid-1" {
				t.Errorf("PUT %s = %v, want [uid-1]", OwnerUIDAttr, attrs[OwnerUIDAttr])
			}
		})
	}
}

// groupAttributeServer serves GET and PUT of group g1, starting from the given
// attributes JSON, and records each PUT body.
func groupAttributeServer(t *testing.T, attrs string) (*muxHandler, *[]map[string]any) {
	t.Helper()
	var puts []map[string]any
	m := &muxHandler{t: t, routes: map[string]func(http.ResponseWriter, *http.Request){
		"GET " + groupsBase + "/g1": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"id":"g1","name":"owner","path":"/p/owner","attributes":`+attrs+`}`)
		},
		"PUT " + groupsBase + "/g1": func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			puts = append(puts, decodeJSONObject(t, body))
			w.WriteHeader(http.StatusNoContent)
		},
	}}
	return m, &puts
}

func attrList(t *testing.T, put map[string]any, key string) []string {
	t.Helper()
	attrs, _ := put["attributes"].(map[string]any)
	raw, ok := attrs[key]
	if !ok {
		return nil
	}
	list, _ := raw.([]any)
	out := make([]string, 0, len(list))
	for _, v := range list {
		s, _ := v.(string)
		out = append(out, s)
	}
	return out
}

func TestAddGroupAttributeValueAppendsAndKeepsOthers(t *testing.T) {
	m, puts := groupAttributeServer(t, `{"holos.run/owner-uid":["uid-1"],"temporal":["ns-a"],"team":["ops"]}`)
	c, _ := newTestClient(t, m)
	added, err := c.AddGroupAttributeValue(context.Background(), "g1", "temporal", "ns-b")
	if err != nil {
		t.Fatalf("AddGroupAttributeValue: %v", err)
	}
	if !added || len(*puts) != 1 {
		t.Fatalf("added = %v, puts = %d; want true, 1", added, len(*puts))
	}
	put := (*puts)[0]
	if put["name"] != "owner" {
		t.Errorf("name not passed through: %v", put)
	}
	if got := attrList(t, put, "temporal"); !slices.Equal(got, []string{"ns-a", "ns-b"}) {
		t.Errorf("temporal = %v, want [ns-a ns-b]", got)
	}
	if got := attrList(t, put, OwnerUIDAttr); !slices.Equal(got, []string{"uid-1"}) {
		t.Errorf("%s = %v, want [uid-1]", OwnerUIDAttr, got)
	}
	if got := attrList(t, put, "team"); !slices.Equal(got, []string{"ops"}) {
		t.Errorf("team = %v, want [ops]", got)
	}
}

func TestAddGroupAttributeValueCreatesKey(t *testing.T) {
	m, puts := groupAttributeServer(t, `null`)
	c, _ := newTestClient(t, m)
	added, err := c.AddGroupAttributeValue(context.Background(), "g1", "temporal", "ns-a")
	if err != nil || !added {
		t.Fatalf("AddGroupAttributeValue = %v, %v; want true, nil", added, err)
	}
	if got := attrList(t, (*puts)[0], "temporal"); !slices.Equal(got, []string{"ns-a"}) {
		t.Errorf("temporal = %v, want [ns-a]", got)
	}
}

func TestAddGroupAttributeValuePresentDoesNotWrite(t *testing.T) {
	m, puts := groupAttributeServer(t, `{"temporal":["ns-a","ns-b"]}`)
	c, _ := newTestClient(t, m)
	added, err := c.AddGroupAttributeValue(context.Background(), "g1", "temporal", "ns-b")
	if err != nil || added {
		t.Fatalf("AddGroupAttributeValue = %v, %v; want false, nil", added, err)
	}
	if len(*puts) != 0 {
		t.Errorf("wrote the group %d times, want 0", len(*puts))
	}
}

func TestRemoveGroupAttributeValueKeepsOtherValues(t *testing.T) {
	m, puts := groupAttributeServer(t, `{"holos.run/owner-uid":["uid-1"],"temporal":["ns-a","ns-b"]}`)
	c, _ := newTestClient(t, m)
	removed, err := c.RemoveGroupAttributeValue(context.Background(), "g1", "temporal", "ns-a")
	if err != nil || !removed {
		t.Fatalf("RemoveGroupAttributeValue = %v, %v; want true, nil", removed, err)
	}
	put := (*puts)[0]
	if got := attrList(t, put, "temporal"); !slices.Equal(got, []string{"ns-b"}) {
		t.Errorf("temporal = %v, want [ns-b]", got)
	}
	if got := attrList(t, put, OwnerUIDAttr); !slices.Equal(got, []string{"uid-1"}) {
		t.Errorf("%s = %v, want [uid-1]", OwnerUIDAttr, got)
	}
}

func TestRemoveGroupAttributeValueRemovesEmptyKey(t *testing.T) {
	m, puts := groupAttributeServer(t, `{"holos.run/owner-uid":["uid-1"],"temporal":["ns-a"]}`)
	c, _ := newTestClient(t, m)
	removed, err := c.RemoveGroupAttributeValue(context.Background(), "g1", "temporal", "ns-a")
	if err != nil || !removed {
		t.Fatalf("RemoveGroupAttributeValue = %v, %v; want true, nil", removed, err)
	}
	attrs, _ := (*puts)[0]["attributes"].(map[string]any)
	if _, ok := attrs["temporal"]; ok {
		t.Errorf("temporal key kept with an empty list: %v", attrs)
	}
	if got := attrList(t, (*puts)[0], OwnerUIDAttr); !slices.Equal(got, []string{"uid-1"}) {
		t.Errorf("%s = %v, want [uid-1]", OwnerUIDAttr, got)
	}
}

func TestRemoveGroupAttributeValueAbsentDoesNotWrite(t *testing.T) {
	m, puts := groupAttributeServer(t, `{"temporal":["ns-b"]}`)
	c, _ := newTestClient(t, m)
	removed, err := c.RemoveGroupAttributeValue(context.Background(), "g1", "temporal", "ns-a")
	if err != nil || removed {
		t.Fatalf("RemoveGroupAttributeValue = %v, %v; want false, nil", removed, err)
	}
	if len(*puts) != 0 {
		t.Errorf("wrote the group %d times, want 0", len(*puts))
	}
}

func TestGroupAttributeValueMissingGroupIsNotFound(t *testing.T) {
	m := &muxHandler{t: t, routes: map[string]func(http.ResponseWriter, *http.Request){
		"GET " + groupsBase + "/g1": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		},
	}}
	c, _ := newTestClient(t, m)
	if _, err := c.AddGroupAttributeValue(context.Background(), "g1", "k", "v"); !IsNotFound(err) {
		t.Errorf("AddGroupAttributeValue error = %v, want NotFound", err)
	}
	if _, err := c.RemoveGroupAttributeValue(context.Background(), "g1", "k", "v"); !IsNotFound(err) {
		t.Errorf("RemoveGroupAttributeValue error = %v, want NotFound", err)
	}
}

func TestAttributeValueListHelpers(t *testing.T) {
	in := []string{"a", "b"}
	if got, ok := AddAttributeValue(in, "c"); !ok || !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Errorf("AddAttributeValue(c) = %v, %v", got, ok)
	}
	if got, ok := AddAttributeValue(in, "a"); ok || !slices.Equal(got, in) {
		t.Errorf("AddAttributeValue(a) = %v, %v", got, ok)
	}
	if got, ok := AddAttributeValue(nil, "a"); !ok || !slices.Equal(got, []string{"a"}) {
		t.Errorf("AddAttributeValue(nil, a) = %v, %v", got, ok)
	}
	if got, ok := RemoveAttributeValue([]string{"a", "b", "a"}, "a"); !ok || !slices.Equal(got, []string{"b"}) {
		t.Errorf("RemoveAttributeValue(a) = %v, %v", got, ok)
	}
	if got, ok := RemoveAttributeValue(in, "z"); ok || !slices.Equal(got, in) {
		t.Errorf("RemoveAttributeValue(z) = %v, %v", got, ok)
	}
	if got, ok := RemoveAttributeValue([]string{"a"}, "a"); !ok || len(got) != 0 {
		t.Errorf("RemoveAttributeValue(last) = %v, %v", got, ok)
	}
	if !slices.Equal(in, []string{"a", "b"}) {
		t.Errorf("input modified: %v", in)
	}
}
