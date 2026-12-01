package keycloak

import (
	"context"
	"io"
	"net/http"
	"testing"
)

func TestUpdateClientFieldsSetsFlowAndScopeFlags(t *testing.T) {
	var putBody map[string]any
	m := &muxHandler{t: t, routes: map[string]func(http.ResponseWriter, *http.Request){
		"GET " + clientsBase + "/uuid-1": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"id":"uuid-1","clientId":"login","standardFlowEnabled":true,"fullScopeAllowed":true,"attributes":{"keep":"me"}}`)
		},
		"PUT " + clientsBase + "/uuid-1": func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			putBody = decodeJSONObject(t, body)
			w.WriteHeader(http.StatusNoContent)
		},
	}}
	c, _ := newTestClient(t, m)

	off := false
	err := c.UpdateClientFields(context.Background(), "uuid-1", ClientFields{
		StandardFlowEnabled: &off,
		FullScopeAllowed:    &off,
		Attributes:          map[string]string{DeviceAuthorizationGrantAttr: "true", AccessTokenLifespanAttr: "3600"},
	})
	if err != nil {
		t.Fatalf("UpdateClientFields: %v", err)
	}
	if putBody["standardFlowEnabled"] != false || putBody["fullScopeAllowed"] != false {
		t.Errorf("standardFlowEnabled = %v, fullScopeAllowed = %v, want both false", putBody["standardFlowEnabled"], putBody["fullScopeAllowed"])
	}
	attrs, _ := putBody["attributes"].(map[string]any)
	if attrs[DeviceAuthorizationGrantAttr] != "true" || attrs[AccessTokenLifespanAttr] != "3600" || attrs["keep"] != "me" {
		t.Errorf("attributes = %v, want the device grant, the lifespan and the unmanaged key", attrs)
	}
}

func TestEnsureProtocolMapperCreatesAudienceMapper(t *testing.T) {
	var posted map[string]any
	m := &muxHandler{t: t, routes: map[string]func(http.ResponseWriter, *http.Request){
		"GET " + clientsBase + "/uuid-1/protocol-mappers/models": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `[]`)
		},
		"POST " + clientsBase + "/uuid-1/protocol-mappers/models": func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			posted = decodeJSONObject(t, body)
			w.WriteHeader(http.StatusCreated)
		},
	}}
	c, _ := newTestClient(t, m)

	changed, err := c.EnsureProtocolMapper(context.Background(), "uuid-1", ProtocolMapper{
		Name: "own-audience", ProtocolMapper: ProtocolMapperAudience, Config: AudienceMapperConfig("login"),
	})
	if err != nil || !changed {
		t.Fatalf("EnsureProtocolMapper = (%v, %v), want (true, nil)", changed, err)
	}
	if posted["protocolMapper"] != ProtocolMapperAudience || posted["protocol"] != "openid-connect" {
		t.Errorf("posted = %v, want an openid-connect %s", posted, ProtocolMapperAudience)
	}
	cfg, _ := posted["config"].(map[string]any)
	if cfg["included.client.audience"] != "login" || cfg["access.token.claim"] != "true" || cfg["id.token.claim"] != "false" {
		t.Errorf("config = %v", cfg)
	}
}

func TestEnsureProtocolMapperNoOpsWhenConverged(t *testing.T) {
	m := &muxHandler{t: t, routes: map[string]func(http.ResponseWriter, *http.Request){
		"GET " + clientsBase + "/uuid-1/protocol-mappers/models": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `[{"id":"m1","name":"own-audience","protocol":"openid-connect","protocolMapper":"oidc-audience-mapper","config":{"included.client.audience":"login","id.token.claim":"false","access.token.claim":"true","introspection.token.claim":"true","lightweight.claim":"false"}}]`)
		},
	}}
	c, _ := newTestClient(t, m)

	changed, err := c.EnsureProtocolMapper(context.Background(), "uuid-1", ProtocolMapper{
		Name: "own-audience", ProtocolMapper: ProtocolMapperAudience, Config: AudienceMapperConfig("login"),
	})
	if err != nil || changed {
		t.Fatalf("EnsureProtocolMapper = (%v, %v), want (false, nil)", changed, err)
	}
}

func TestEnsureProtocolMapperCorrectsDrift(t *testing.T) {
	var putBody map[string]any
	m := &muxHandler{t: t, routes: map[string]func(http.ResponseWriter, *http.Request){
		"GET " + clientsBase + "/uuid-1/protocol-mappers/models": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `[{"id":"m1","name":"own-audience","protocolMapper":"oidc-audience-mapper","config":{"included.client.audience":"account"}}]`)
		},
		"PUT " + clientsBase + "/uuid-1/protocol-mappers/models/m1": func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			putBody = decodeJSONObject(t, body)
			w.WriteHeader(http.StatusNoContent)
		},
	}}
	c, _ := newTestClient(t, m)

	changed, err := c.EnsureProtocolMapper(context.Background(), "uuid-1", ProtocolMapper{
		Name: "own-audience", ProtocolMapper: ProtocolMapperAudience, Config: AudienceMapperConfig("login"),
	})
	if err != nil || !changed {
		t.Fatalf("EnsureProtocolMapper = (%v, %v), want (true, nil)", changed, err)
	}
	if putBody["id"] != "m1" {
		t.Errorf("PUT id = %v, want m1", putBody["id"])
	}
	cfg, _ := putBody["config"].(map[string]any)
	if cfg["included.client.audience"] != "login" {
		t.Errorf("PUT config = %v, want the audience corrected to login", cfg)
	}
}

// TestEnsureProtocolMapperCorrectsACustomAudience checks a custom audience
// added by hand to the own-audience mapper is drift: the token would carry a
// second audience, which a service that checks aud exactly refuses.
func TestEnsureProtocolMapperCorrectsACustomAudience(t *testing.T) {
	var putBody map[string]any
	m := &muxHandler{t: t, routes: map[string]func(http.ResponseWriter, *http.Request){
		"GET " + clientsBase + "/uuid-1/protocol-mappers/models": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `[{"id":"m1","name":"own-audience","protocol":"openid-connect","protocolMapper":"oidc-audience-mapper","config":{"included.client.audience":"login","included.custom.audience":"extra","id.token.claim":"false","access.token.claim":"true","introspection.token.claim":"true"}}]`)
		},
		"PUT " + clientsBase + "/uuid-1/protocol-mappers/models/m1": func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			putBody = decodeJSONObject(t, body)
			w.WriteHeader(http.StatusNoContent)
		},
	}}
	c, _ := newTestClient(t, m)

	changed, err := c.EnsureProtocolMapper(context.Background(), "uuid-1", ProtocolMapper{
		Name: "own-audience", ProtocolMapper: ProtocolMapperAudience, Config: AudienceMapperConfig("login"),
	})
	if err != nil || !changed {
		t.Fatalf("EnsureProtocolMapper = (%v, %v), want (true, nil)", changed, err)
	}
	cfg, _ := putBody["config"].(map[string]any)
	if v, ok := cfg["included.custom.audience"]; !ok || v != "" {
		t.Errorf("PUT config = %v, want the custom audience cleared", cfg)
	}
}

func TestDeleteProtocolMapperByName(t *testing.T) {
	deleted := false
	m := &muxHandler{t: t, routes: map[string]func(http.ResponseWriter, *http.Request){
		"GET " + clientsBase + "/uuid-1/protocol-mappers/models": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			if deleted {
				_, _ = io.WriteString(w, `[]`)
				return
			}
			_, _ = io.WriteString(w, `[{"id":"m1","name":"own-audience","protocolMapper":"oidc-audience-mapper"}]`)
		},
		"DELETE " + clientsBase + "/uuid-1/protocol-mappers/models/m1": func(w http.ResponseWriter, _ *http.Request) {
			deleted = true
			w.WriteHeader(http.StatusNoContent)
		},
	}}
	c, _ := newTestClient(t, m)

	got, err := c.DeleteProtocolMapperByName(context.Background(), "uuid-1", "own-audience")
	if err != nil || !got || !deleted {
		t.Fatalf("DeleteProtocolMapperByName = (%v, %v), deleted %v; want (true, nil), deleted", got, err, deleted)
	}
	got, err = c.DeleteProtocolMapperByName(context.Background(), "uuid-1", "own-audience")
	if err != nil || got {
		t.Fatalf("second DeleteProtocolMapperByName = (%v, %v), want (false, nil)", got, err)
	}
}
