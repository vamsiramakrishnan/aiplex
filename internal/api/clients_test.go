package api

import (
	"context"
	"encoding/json"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func clientTestHandler(tenant string, store resources.Store) *ClientHandler {
	return NewClientHandler(store, func(*http.Request) (string, error) { return tenant, nil }, clientplex.ResolverFunc(func(_ context.Context, t, id string) (clientplex.Destination, error) {
		if t != tenant {
			panic("wrong tenant")
		}
		return clientplex.Destination{ID: id, Endpoint: "https://gateway.internal/v1", Protocols: []string{clientplex.Responses}}, nil
	}))
}

const clientTestBody = `{"id":"dev","profile_id":"codex","mode":"gateway","protocol":"openai-responses","destination_ref":"models","principal_binding":"principal:user","model_id":"model-declaration","auth_mode":"gateway-key","credential_env":"AIPLEX_TOKEN","credential_ref":"credentials/user"}`

func clientTestRequest(method, body, revision string) *http.Request {
	r := httptest.NewRequest(method, "/api/v1/clients/registrations/dev", strings.NewReader(body))
	r.SetPathValue("id", "dev")
	if revision != "" {
		r.Header.Set("If-Match", revision)
	}
	return r
}
func TestClientRegistrationCASAndTenantIsolation(t *testing.T) {
	store := resources.NewMemoryStore()
	h := clientTestHandler("a", store)
	w := httptest.NewRecorder()
	h.Put(w, clientTestRequest("PUT", clientTestBody, ""))
	if w.Code != 201 || w.Header().Get("ETag") != `"1"` {
		t.Fatal(w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	h.Put(w, clientTestRequest("PUT", clientTestBody, ""))
	if w.Code != 409 {
		t.Fatal("stale overwrite", w.Code)
	}
	w = httptest.NewRecorder()
	h.Put(w, clientTestRequest("PUT", clientTestBody, `"1"`))
	if w.Code != 200 || w.Header().Get("ETag") != `"2"` {
		t.Fatal(w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	clientTestHandler("b", store).Get(w, clientTestRequest("GET", "", ""))
	if w.Code != 404 {
		t.Fatal("cross-tenant read", w.Code)
	}
	w = httptest.NewRecorder()
	h.Delete(w, clientTestRequest("DELETE", "", ""))
	if w.Code != 428 {
		t.Fatal("unversioned deletion", w.Code)
	}
	w = httptest.NewRecorder()
	h.Delete(w, clientTestRequest("DELETE", "", `"1"`))
	if w.Code != 409 {
		t.Fatal("stale deletion", w.Code)
	}
}
func TestClientPlanResolvesSavedDestinationAndRejectsRawEndpoint(t *testing.T) {
	store := resources.NewMemoryStore()
	h := clientTestHandler("a", store)
	w := httptest.NewRecorder()
	h.Put(w, clientTestRequest("PUT", strings.Replace(clientTestBody, `"profile_id":"codex"`, `"endpoint":"https://attacker.invalid","profile_id":"codex"`, 1), ""))
	if w.Code != 400 {
		t.Fatal("raw endpoint accepted", w.Code)
	}
	w = httptest.NewRecorder()
	h.Put(w, clientTestRequest("PUT", clientTestBody, ""))
	if w.Code != 201 {
		t.Fatal(w.Body.String())
	}
	w = httptest.NewRecorder()
	h.Plan(w, clientTestRequest("POST", "", ""))
	var p clientplex.Plan
	if e := json.Unmarshal(w.Body.Bytes(), &p); e != nil || w.Code != 200 || len(p.Artifacts) == 0 {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestClientNetworkReferenceCannotCrossTenant(t *testing.T) {
	store := resources.NewMemoryStore()
	_, e := store.Put(context.Background(), resources.Record{TenantID: "b", Kind: "network-profile", ID: "private-network", Spec: json.RawMessage(`{}`)}, 0)
	if e != nil {
		t.Fatal(e)
	}
	h := clientTestHandler("a", store)
	body := strings.Replace(clientTestBody, `"id":"dev"`, `"network_profile_ref":"private-network","id":"dev"`, 1)
	w := httptest.NewRecorder()
	h.Put(w, clientTestRequest("PUT", body, ""))
	if w.Code != 400 {
		t.Fatal("cross-tenant network ref accepted", w.Code)
	}
	_, e = store.Put(context.Background(), resources.Record{TenantID: "a", Kind: "network-profile", ID: "private-network", Spec: json.RawMessage(`{}`)}, 0)
	if e != nil {
		t.Fatal(e)
	}
	w = httptest.NewRecorder()
	h.Put(w, clientTestRequest("PUT", body, ""))
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	_ = store.Delete(context.Background(), "a", "network-profile", "private-network", 1)
	w = httptest.NewRecorder()
	h.Plan(w, clientTestRequest("POST", "", ""))
	if w.Code != 409 {
		t.Fatal("deleted network ref accepted", w.Code)
	}
}

func TestResolveDestinationAccessPointAndAmbiguity(t *testing.T) {
	f := newAPFixture(t)
	f.h.PublicURL = "https://gateway.internal.example/"

	antSurf := providerConnection(t, f.upstream.URL, modelapi.Provider{ID: modelapi.ProviderAnthropic, AnthropicVersion: "2023-06-01"}, "anthropic-messages", bearerRef, "anthropic.messages")
	antSurf.Surface.ID = "ant-surf"
	oaSurf := providerConnection(t, f.upstream.URL, modelapi.Provider{ID: modelapi.ProviderOpenAI}, "openai-responses", bearerRef, "openai.v1.responses")
	oaSurf.Surface.ID = "oa-surf"
	f.put("model-surface", "ant-surf", antSurf)
	f.put("model-surface", "oa-surf", oaSurf)
	f.put(AccessPointKind, "team-ap", AccessPoint{
		ID:          "team-ap",
		CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{
			{Name: "claude-sonnet-4-5", SurfaceRef: "ant-surf", NativeModel: "model-v1"},
			{Name: "gpt-4o", SurfaceRef: "oa-surf", NativeModel: "model-v1"},
		},
	})

	dest, err := f.h.ResolveDestination(context.Background(), "tenant", "team-ap")
	if err != nil {
		t.Fatalf("ResolveDestination(team-ap): %v", err)
	}
	if dest.Endpoint != "https://gateway.internal.example/ap/team-ap" || dest.Provider != "aiplex" || dest.Availability != "configured" {
		t.Fatalf("unexpected AP destination: %+v", dest)
	}
	if len(dest.ModelIDs) != 2 || dest.ModelIDs[0] != "claude-sonnet-4-5" || dest.ModelIDs[1] != "gpt-4o" {
		t.Fatalf("unexpected AP destination models: %+v", dest.ModelIDs)
	}

	plan, err := clientplex.BuildPlan(context.Background(), "tenant", clientplex.Registration{
		ID:               "claude-team",
		ProfileID:        "claude-code",
		Mode:             "gateway",
		Protocol:         clientplex.Messages,
		DestinationRef:   "team-ap",
		PrincipalBinding: "principal:dev",
		ModelID:          "claude-sonnet-4-5",
		AllowedModels:    []string{"claude-sonnet-4-5"},
		AuthMode:         "token-helper",
		TokenHelper:      &clientplex.TokenHelper{Command: "/usr/local/bin/aiplex", Args: []string{"auth", "print-token"}},
	}, f.h)
	if err != nil || len(plan.Artifacts) == 0 {
		t.Fatalf("BuildPlan against access-point destination failed: plan=%+v err=%v", plan, err)
	}

	// Collision across access-point and model-surface must fail closed as ambiguous.
	sharedSurf := providerConnection(t, f.upstream.URL, modelapi.Provider{ID: modelapi.ProviderAnthropic, AnthropicVersion: "2023-06-01"}, "anthropic-messages", bearerRef, "anthropic.messages")
	sharedSurf.Surface.ID = "shared-id"
	f.put("model-surface", "shared-id", sharedSurf)
	f.put(AccessPointKind, "shared-id", AccessPoint{
		ID:     "shared-id",
		Models: []AccessPointModel{{Name: "claude-sonnet-4-5", SurfaceRef: "ant-surf", NativeModel: "model-v1"}},
	})
	if _, err := f.h.ResolveDestination(context.Background(), "tenant", "shared-id"); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("expected ambiguity error across model-surface and access-point, got %v", err)
	}

	// Collision across access-point and client-destination must also fail closed as ambiguous.
	f.put("client-destination", "dest-ap-collision", clientplex.Destination{
		ID: "dest-ap-collision", Provider: "custom", Endpoint: "https://custom.example", Protocols: []string{clientplex.Messages}, Availability: "configured",
	})
	f.put(AccessPointKind, "dest-ap-collision", AccessPoint{
		ID:     "dest-ap-collision",
		Models: []AccessPointModel{{Name: "claude-sonnet-4-5", SurfaceRef: "ant-surf", NativeModel: "model-v1"}},
	})
	if _, err := f.h.ResolveDestination(context.Background(), "tenant", "dest-ap-collision"); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("expected ambiguity error across client-destination and access-point, got %v", err)
	}
}
