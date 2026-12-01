package keycloak

import (
	"context"
	"io"
	"net/http"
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
