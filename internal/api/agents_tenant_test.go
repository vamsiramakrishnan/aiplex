package api

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentfederation"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func testTenantHeaderResolver(r *http.Request) (string, error) {
	t := r.Header.Get("X-Test-Tenant")
	if t == "" {
		return "", errors.New("missing tenant")
	}
	return t, nil
}

func mountTestAgentRouter(h *AgentHandler) chi.Router {
	r := chi.NewRouter()
	r.Get("/api/v1/agents", h.List)
	r.Post("/api/v1/agents", h.Register)
	r.Get("/api/v1/agents/{clientId}", h.Get)
	r.Delete("/api/v1/agents/{clientId}", h.Delete)
	r.Get("/api/v1/agents/{clientId}/permissions", h.GetPermissions)
	return r
}

func TestAgentHandlerTenantRegistrationAndIsolation(t *testing.T) {
	var hydraCreates, hydraDeletes atomic.Int32
	hydra := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			hydraDeletes.Add(1)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var body struct {
			ClientID string `json:"client_id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		hydraCreates.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"client_id":     body.ClientID,
			"client_secret": "issued-secret",
		})
	}))
	defer hydra.Close()

	store := registry.NewMemoryStore()
	h := NewAgentHandler(store, auth.NewHydraClient(hydra.URL))
	h.Tenant = testTenantHeaderResolver
	h.HomeTenant = "acme"
	r := mountTestAgentRouter(h)

	doReq := func(method, path, tenant, ifMatch, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if tenant != "" {
			req.Header.Set("X-Test-Tenant", tenant)
		}
		if ifMatch != "" {
			req.Header.Set("If-Match", ifMatch)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// Missing tenant binding fails closed with 403 TENANT_REQUIRED across all endpoints.
	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodGet, "/api/v1/agents", ""},
		{http.MethodPost, "/api/v1/agents", `{"client_id":"a","display_name":"A","auth_method":"client_credentials"}`},
		{http.MethodGet, "/api/v1/agents/a", ""},
		{http.MethodDelete, "/api/v1/agents/a", ""},
		{http.MethodGet, "/api/v1/agents/a/permissions", ""},
	} {
		rec := doReq(tc.method, tc.path, "", "", tc.body)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "TENANT_REQUIRED") {
			t.Fatalf("%s %s without tenant = %d %s, want 403 TENANT_REQUIRED", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// Mismatched tenant_id in body rejected with 400 INVALID_TENANT before Hydra side effects.
	rec := doReq(http.MethodPost, "/api/v1/agents", "tenant-a", "", `{"client_id":"spoof","display_name":"Spoof","auth_method":"client_credentials","tenant_id":"tenant-b"}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "INVALID_TENANT") || hydraCreates.Load() != 0 {
		t.Fatalf("mismatched tenant_id = %d %s (hydraCreates=%d)", rec.Code, rec.Body.String(), hydraCreates.Load())
	}

	// Tenant A registers agent -> TenantID stamped from verified tenant.
	rec = doReq(http.MethodPost, "/api/v1/agents", "tenant-a", "", `{"client_id":"agent-a","display_name":"Agent A","auth_method":"client_credentials","allowed_scopes":["mcp:tools:search"]}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("tenant-a register = %d %s", rec.Code, rec.Body.String())
	}
	var created models.Agent
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.TenantID != "tenant-a" {
		t.Fatalf("created.TenantID = %q, want tenant-a", created.TenantID)
	}
	stored, err := store.GetAgent(context.Background(), "agent-a")
	if err != nil || stored.TenantID != "tenant-a" {
		t.Fatalf("stored agent = %+v, err=%v", stored, err)
	}

	// Matching tenant_id in body is accepted.
	rec = doReq(http.MethodPost, "/api/v1/agents", "tenant-a", "", `{"client_id":"agent-a-match","display_name":"Match","auth_method":"client_credentials","tenant_id":"tenant-a"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("matching tenant_id register = %d %s", rec.Code, rec.Body.String())
	}

	// Tenant B List omits Tenant A's agents.
	rec = doReq(http.MethodGet, "/api/v1/agents", "tenant-b", "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("tenant-b list = %d %s", rec.Code, rec.Body.String())
	}
	var listB []models.Agent
	if err := json.Unmarshal(rec.Body.Bytes(), &listB); err != nil || len(listB) != 0 {
		t.Fatalf("tenant-b list = %+v, err=%v", listB, err)
	}

	// Tenant A List returns Tenant A's agents.
	rec = doReq(http.MethodGet, "/api/v1/agents", "tenant-a", "", "")
	var listA []models.Agent
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &listA) != nil || len(listA) != 2 {
		t.Fatalf("tenant-a list = %d %+v", rec.Code, listA)
	}

	// Tenant B Get, GetPermissions, Delete return 404 NOT_FOUND and never leak ETag or invoke Hydra.
	for _, tc := range []struct {
		method, path, ifMatch string
	}{
		{http.MethodGet, "/api/v1/agents/agent-a", ""},
		{http.MethodGet, "/api/v1/agents/agent-a/permissions", ""},
		{http.MethodDelete, "/api/v1/agents/agent-a", ""},
		{http.MethodDelete, "/api/v1/agents/agent-a", strconv.FormatInt(stored.Revision, 10)},
	} {
		rec = doReq(tc.method, tc.path, "tenant-b", tc.ifMatch, "")
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "NOT_FOUND") {
			t.Fatalf("tenant-b %s %s = %d %s, want 404 NOT_FOUND", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("ETag") != "" {
			t.Fatalf("tenant-b %s %s leaked ETag %q", tc.method, tc.path, rec.Header().Get("ETag"))
		}
	}
	if hydraDeletes.Load() != 0 {
		t.Fatalf("tenant-b Delete called Hydra DeleteClient (%d times)", hydraDeletes.Load())
	}
	if still, err := store.GetAgent(context.Background(), "agent-a"); err != nil || still.Status != "active" {
		t.Fatalf("tenant-b Delete modified agent-a: %+v, %v", still, err)
	}

	// Cross-tenant duplicate client_id returns 409 CONFLICT without leaking owning tenant ID.
	rec = doReq(http.MethodPost, "/api/v1/agents", "tenant-b", "", `{"client_id":"agent-a","display_name":"Hijack","auth_method":"client_credentials"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "CONFLICT") {
		t.Fatalf("duplicate client_id = %d %s, want 409 CONFLICT", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "tenant-a") {
		t.Fatalf("duplicate client_id leaked owning tenant ID: %s", rec.Body.String())
	}

	// Legacy pre-H16 agent (TenantID == "") is visible to HomeTenant ("acme") and hidden from tenant-b.
	if err := store.PutAgent(context.Background(), &models.Agent{
		ClientID:      "legacy-agent",
		DisplayName:   "Legacy",
		Status:        "active",
		AllowedScopes: []string{"mcp:tools:legacy"},
	}); err != nil {
		t.Fatal(err)
	}
	rec = doReq(http.MethodGet, "/api/v1/agents", "tenant-b", "", "")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "legacy-agent") {
		t.Fatalf("tenant-b saw legacy agent: %d %s", rec.Code, rec.Body.String())
	}
	for _, path := range []string{"/api/v1/agents/legacy-agent", "/api/v1/agents/legacy-agent/permissions"} {
		if rec = doReq(http.MethodGet, path, "tenant-b", "", ""); rec.Code != http.StatusNotFound {
			t.Fatalf("tenant-b GET %s = %d, want 404", path, rec.Code)
		}
	}
	if rec = doReq(http.MethodDelete, "/api/v1/agents/legacy-agent", "tenant-b", "1", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("tenant-b DELETE legacy-agent = %d, want 404", rec.Code)
	}

	// HomeTenant ("acme") sees legacy-agent and NOT tenant-a's agents.
	rec = doReq(http.MethodGet, "/api/v1/agents", "acme", "", "")
	var listAcme []models.Agent
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &listAcme) != nil || len(listAcme) != 1 || listAcme[0].ClientID != "legacy-agent" {
		t.Fatalf("acme list = %d %+v", rec.Code, listAcme)
	}
	if rec = doReq(http.MethodGet, "/api/v1/agents/legacy-agent", "acme", "", ""); rec.Code != http.StatusOK {
		t.Fatalf("acme GET legacy-agent = %d %s", rec.Code, rec.Body.String())
	}
	if rec = doReq(http.MethodGet, "/api/v1/agents/legacy-agent/permissions", "acme", "", ""); rec.Code != http.StatusOK {
		t.Fatalf("acme GET legacy-agent permissions = %d %s", rec.Code, rec.Body.String())
	}
	if rec = doReq(http.MethodDelete, "/api/v1/agents/legacy-agent", "acme", "1", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("acme DELETE legacy-agent = %d %s", rec.Code, rec.Body.String())
	}
}

func TestAgentHandlerUnscopedPreservesLegacyBehavior(t *testing.T) {
	store := registry.NewMemoryStore()
	if err := store.PutAgent(context.Background(), &models.Agent{ClientID: "tenant-a-agent", TenantID: "tenant-a", DisplayName: "A", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutAgent(context.Background(), &models.Agent{ClientID: "legacy", DisplayName: "L", Status: "active"}); err != nil {
		t.Fatal(err)
	}

	h := NewAgentHandler(store)
	r := mountTestAgentRouter(h)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/agents", nil))
	var listed []models.Agent
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &listed) != nil || len(listed) != 2 {
		t.Fatalf("unscoped list = %d %+v", rec.Code, listed)
	}
	// Forging tenant_id without verified Tenant resolver is still rejected.
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/agents", strings.NewReader(`{"client_id":"forged","display_name":"F","auth_method":"client_credentials","tenant_id":"tenant-a"}`)))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "INVALID_TENANT") {
		t.Fatalf("unscoped forged tenant_id = %d %s, want 400 INVALID_TENANT", rec.Code, rec.Body.String())
	}
}

func TestAgentFederationCrossTenantAgentIsolation(t *testing.T) {
	f := newFederationAPI(t)
	ctx := context.Background()
	if err := f.agents.PutAgent(ctx, &models.Agent{
		ClientID:    "agent-a",
		DisplayName: "Agent A",
		TenantID:    "tenant-a",
		SpiffeID:    "spiffe://aiplex.test/sa/secret-a",
		Status:      "active",
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.agents.PutAgent(ctx, &models.Agent{
		ClientID:    "legacy-home",
		DisplayName: "Legacy Home",
		TenantID:    "",
		SpiffeID:    "spiffe://aiplex.test/sa/legacy-home",
		Status:      "active",
	}); err != nil {
		t.Fatal(err)
	}

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	jwksServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": "k1", "use": "sig",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}}})
	}))
	t.Cleanup(jwksServer.Close)
	roots := jwksServer.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs

	// Build a handler with HomeTenant = "acme" using jwksServer and f.agents.
	h := &AgentFederationHandler{
		Bindings:        agentfederation.NewStore(resources.NewMemoryStore()),
		Agents:          f.agents,
		HomeTenant:      "acme",
		Tenant:          func(r *http.Request) (string, error) { return r.Header.Get("X-Test-Tenant"), nil },
		DefaultAudience: "https://aiplex.test",
		PublicURL:       "https://aiplex.test",
		Engine: &agentfederation.Engine{
			Keys:   auth.NewJWKSKeyResolver(endpointpolicy.Config{AllowLoopback: true, TLSConfig: &tls.Config{RootCAs: roots}}),
			Agents: AgentLookupForTenant(f.agents, "acme"),
		},
	}
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			identity := models.WIFIdentity{PrincipalID: "principal-operator", Subject: "operator"}
			ctx := context.WithValue(req.Context(), keyWIFIdentity, &identity)
			ctx = context.WithValue(ctx, keyWIFAccess, &models.ResolvedAccess{Identity: identity, Roles: []models.IAMRole{models.RoleAdmin}})
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	r.Route("/api/v1", func(r chi.Router) { h.Mount(r) })
	isolated := &federationAPI{router: r, key: key, jwks: jwksServer.URL + "/jwks", agents: f.agents}

	// Tenant B cannot bind Tenant A's agent or HomeTenant's legacy agent.
	if w := isolated.do(t, http.MethodPut, "/api/v1/agents/agent-a/identities/w1", "admin", "tenant-b", "", isolated.binding("wl-b")); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "AGENT_NOT_FOUND") {
		t.Fatalf("tenant-b Put cross-tenant agent = %d %s, want 404 AGENT_NOT_FOUND", w.Code, w.Body.String())
	}
	if w := isolated.do(t, http.MethodPut, "/api/v1/agents/legacy-home/identities/w1", "admin", "tenant-b", "", isolated.binding("wl-leg")); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "AGENT_NOT_FOUND") {
		t.Fatalf("tenant-b Put legacy-home = %d %s, want 404 AGENT_NOT_FOUND", w.Code, w.Body.String())
	}

	// Tenant A binds agent-a successfully.
	w := isolated.do(t, http.MethodPut, "/api/v1/agents/agent-a/identities/w1", "admin", "tenant-a", "", isolated.binding("wl-a"))
	if w.Code != http.StatusCreated {
		t.Fatalf("tenant-a Put = %d %s", w.Code, w.Body.String())
	}
	var viewA BindingView
	if err := json.Unmarshal(w.Body.Bytes(), &viewA); err != nil || viewA.ActorID == "" {
		t.Fatalf("tenant-a BindingView = %+v, err=%v", viewA, err)
	}

	// Tenant B Get / List / Plan / Delete on agent-a cannot access Tenant A's binding or metadata.
	if w := isolated.do(t, http.MethodGet, "/api/v1/agents/agent-a/identities/w1", "admin", "tenant-b", "", nil); w.Code != http.StatusNotFound {
		t.Fatalf("tenant-b Get = %d %s", w.Code, w.Body.String())
	}
	if w := isolated.do(t, http.MethodGet, "/api/v1/agents/agent-a/identities", "admin", "tenant-b", "", nil); w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatalf("tenant-b List = %d %s", w.Code, w.Body.String())
	}
	if w := isolated.do(t, http.MethodPost, "/api/v1/agents/agent-a/identities/w1/plan", "admin", "tenant-b", "", nil); w.Code != http.StatusNotFound {
		t.Fatalf("tenant-b Plan = %d %s", w.Code, w.Body.String())
	}
	if w := isolated.do(t, http.MethodDelete, "/api/v1/agents/agent-a/identities/w1", "admin", "tenant-b", `"1"`, nil); w.Code != http.StatusNotFound {
		t.Fatalf("tenant-b Delete = %d %s", w.Code, w.Body.String())
	}

	// Seed a cross-tenant binding directly in tenant-b's binding store pointing to agent-a:
	// Get, List, Plan must NOT leak ActorID; Verify must fail CheckBinding and never leak ActorID.
	directB, err := agentfederation.NewBinding("agent-a", "seeded", agentfederation.BindingRequest{
		Preset: agentfederation.PresetOIDC,
		Inputs: map[string]string{"issuer": "https://issuer.test", "jwks_url": isolated.jwks, "subject": "wl-b-seeded"},
	}, "https://aiplex.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Bindings.Put(ctx, "tenant-b", directB, 0); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/v1/agents/agent-a/identities/seeded", "/api/v1/agents/agent-a/identities"} {
		w := isolated.do(t, http.MethodGet, path, "admin", "tenant-b", "", nil)
		if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "actor_id") {
			t.Fatalf("GET %s leaked ActorID: %d %s", path, w.Code, w.Body.String())
		}
	}
	w = isolated.do(t, http.MethodPost, "/api/v1/agents/agent-a/identities/seeded/plan", "admin", "tenant-b", "", nil)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "spiffe://") || strings.Contains(w.Body.String(), viewA.ActorID) {
		t.Fatalf("Plan leaked cross-tenant agent metadata: %d %s", w.Code, w.Body.String())
	}

	now := time.Now()
	tokB := isolated.token(t, map[string]any{"iss": "https://issuer.test", "sub": "wl-b-seeded", "aud": "https://aiplex.test", "exp": now.Add(time.Minute).Unix(), "iat": now.Unix()})
	w = isolated.do(t, http.MethodPost, "/api/v1/agents/identities/verify", "admin", "tenant-b", "", map[string]any{"token": tokB, "client_id": "agent-a", "binding_id": "seeded"})
	var verifyOut VerifyResponse
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &verifyOut) != nil {
		t.Fatalf("tenant-b verify = %d %s", w.Code, w.Body.String())
	}
	if verifyOut.Valid || verifyOut.ActorID != "" || verifyOut.ActorSubject != "" {
		t.Fatalf("tenant-b verify succeeded or leaked actor for cross-tenant agent: %+v", verifyOut)
	}

	tokA := isolated.token(t, map[string]any{"iss": "https://issuer.test", "sub": "wl-a", "aud": "https://aiplex.test", "exp": now.Add(time.Minute).Unix(), "iat": now.Unix(), "team": "research"})
	w = isolated.do(t, http.MethodPost, "/api/v1/agents/identities/verify", "admin", "tenant-a", "", map[string]any{"token": tokA})
	var verifyA VerifyResponse
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &verifyA) != nil || !verifyA.Valid || verifyA.ActorID != viewA.ActorID {
		t.Fatalf("tenant-a verify = %d %+v (body=%s)", w.Code, verifyA, w.Body.String())
	}
}

func TestOverviewFiltersAgentsByTenantAndHomeTenant(t *testing.T) {
	f := newOverviewFixture(t)
	ctx := context.Background()

	if err := f.reg.PutAgent(ctx, &models.Agent{
		ClientID:      "agent-a",
		DisplayName:   "Agent A",
		TenantID:      "tenant-a",
		SpiffeID:      "spiffe://x/agent-a",
		Status:        "active",
		AllowedScopes: []string{"mcp:tools:a"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.reg.PutAgent(ctx, &models.Agent{
		ClientID:      "agent-b",
		DisplayName:   "Secret Agent B",
		TenantID:      "tenant-b",
		SpiffeID:      "spiffe://x/agent-b",
		Status:        "active",
		AllowedScopes: []string{"llm:model:secret-b"},
	}); err != nil {
		t.Fatal(err)
	}

	// Seed a ledger record in tenant-a referencing spiffe://x/agent-b so Overview exercises agentID() resolution.
	rec := ovRecord("r-cross", "tenant-a", f.now.Add(-time.Hour))
	rec.Plane, rec.AccessPointID, rec.CallerKind, rec.ActorID = usageledger.PlaneMCP, "ide", CallerAgent, "spiffe://x/agent-b"
	if err := f.ledger.Append(ctx, rec); err != nil {
		t.Fatal(err)
	}

	h := NewOverviewHandler(f.h, f.ledger, f.reg, nil)
	h.HomeTenant = "acme"
	h.Now = func() time.Time { return f.now }

	dirA, err := h.loadDirectory(ctx, "tenant-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(dirA.registry) != 1 || dirA.registry[0].ClientID != "agent-a" {
		t.Fatalf("tenant-a dir.registry = %+v, want only [agent-a]", dirA.registry)
	}
	// Cross-tenant SPIFFE ID must NOT resolve to agent-b's ClientID or DisplayName.
	if resolved := dirA.agentID("spiffe://x/agent-b"); resolved != "spiffe://x/agent-b" {
		t.Fatalf("tenant-a resolved cross-tenant agent SPIFFE to %q", resolved)
	}

	// Legacy agent ("tutor" with TenantID=="") IS visible to HomeTenant ("acme"), and NOT to "tenant-a".
	dirAcme, err := h.loadDirectory(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if len(dirAcme.registry) != 1 || dirAcme.registry[0].ClientID != "tutor" {
		t.Fatalf("acme dir.registry = %+v, want only [tutor]", dirAcme.registry)
	}

	// Exercise HTTP /overview/subjects?kind=agent for tenant-a: must not leak "Secret Agent B".
	f.apFixture.tenant = "tenant-a"
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := apUser("operator")
			ctx := context.WithValue(r.Context(), keyWIFIdentity, id)
			ctx = context.WithValue(ctx, keyWIFAccess, &models.ResolvedAccess{Identity: *id, Roles: []models.IAMRole{models.RoleAdmin}})
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	})
	router.Route("/api/v1", func(r chi.Router) { h.Mount(r) })
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/overview/subjects?kind=agent", nil))
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "Secret Agent B") {
		t.Fatalf("tenant-a overview subjects leaked cross-tenant agent: %d %s", w.Code, w.Body.String())
	}
}

func TestAuthHandlerConsentTenantScopingAndTokenHook(t *testing.T) {
	ctx := context.Background()
	store := registry.NewMemoryStore()
	if err := store.PutAgent(ctx, &models.Agent{
		ClientID:      "agent-a",
		DisplayName:   "Agent A",
		TenantID:      "tenant-a",
		Status:        "active",
		AllowedScopes: []string{"llm:model:a"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutAgent(ctx, &models.Agent{
		ClientID:      "legacy-agent",
		DisplayName:   "Legacy",
		TenantID:      "",
		Status:        "active",
		AllowedScopes: []string{"llm:model:legacy"},
	}); err != nil {
		t.Fatal(err)
	}

	alice := auth.CanonicalPrincipalID("https://idp.test", "people", "alice")
	if err := store.SetUserScopes(ctx, alice, []string{"llm:model:a", "llm:model:legacy"}); err != nil {
		t.Fatal(err)
	}

	var hydraAccepts, hydraRejects atomic.Int32
	var challengeClient atomic.Value
	challengeClient.Store("agent-a")
	hydra := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet:
			_, _ = fmt.Fprintf(w, `{"subject":%q,"client":{"client_id":%q},"requested_scope":["llm:model:a","llm:model:legacy"]}`, alice, challengeClient.Load().(string))
		case strings.Contains(r.URL.Path, "reject"):
			hydraRejects.Add(1)
			_, _ = w.Write([]byte(`{"redirect_to":"https://callback/reject"}`))
		default:
			hydraAccepts.Add(1)
			_, _ = w.Write([]byte(`{"redirect_to":"https://callback/accept"}`))
		}
	}))
	defer hydra.Close()

	h := NewAuthHandler(auth.NewHydraClient(hydra.URL), store)
	h.Tenant = testTenantHeaderResolver
	h.HomeTenant = "acme"

	withCaller := func(r *http.Request, tenant string) *http.Request {
		if tenant != "" {
			r.Header.Set("X-Test-Tenant", tenant)
		}
		id := models.WIFIdentity{
			Provider:    "https://idp.test",
			PoolID:      "people",
			Subject:     "alice",
			PrincipalID: alice,
		}
		ctx := context.WithValue(r.Context(), keyWIFIdentity, &id)
		ctx = context.WithValue(ctx, keyWIFAccess, &models.ResolvedAccess{Identity: id, Scopes: []string{"llm:model:a", "llm:model:legacy"}})
		return r.WithContext(ctx)
	}

	// Missing tenant -> 403 TENANT_REQUIRED.
	rec := httptest.NewRecorder()
	h.ConsentGet(rec, withCaller(httptest.NewRequest(http.MethodGet, "/auth/consent?consent_challenge=c1", nil), ""))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "TENANT_REQUIRED") {
		t.Fatalf("ConsentGet without tenant = %d %s", rec.Code, rec.Body.String())
	}

	// Tenant B refused for agent-a (ConsentGet, ConsentAccept accept, ConsentAccept deny).
	rec = httptest.NewRecorder()
	h.ConsentGet(rec, withCaller(httptest.NewRequest(http.MethodGet, "/auth/consent?consent_challenge=c1", nil), "tenant-b"))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "OAUTH_AGENT_DENIED") {
		t.Fatalf("tenant-b ConsentGet = %d %s, want 403 OAUTH_AGENT_DENIED", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	h.ConsentAccept(rec, withCaller(httptest.NewRequest(http.MethodPost, "/auth/consent", strings.NewReader(`{"challenge":"c1","granted_scopes":["llm:model:a"]}`)), "tenant-b"))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "OAUTH_AGENT_DENIED") || hydraAccepts.Load() != 0 {
		t.Fatalf("tenant-b ConsentAccept = %d %s (accepts=%d)", rec.Code, rec.Body.String(), hydraAccepts.Load())
	}

	rec = httptest.NewRecorder()
	h.ConsentAccept(rec, withCaller(httptest.NewRequest(http.MethodPost, "/auth/consent", strings.NewReader(`{"challenge":"c1","deny":true}`)), "tenant-b"))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "OAUTH_AGENT_DENIED") || hydraRejects.Load() != 0 {
		t.Fatalf("tenant-b ConsentAccept deny = %d %s (rejects=%d)", rec.Code, rec.Body.String(), hydraRejects.Load())
	}

	// Tenant A succeeds for agent-a.
	rec = httptest.NewRecorder()
	h.ConsentGet(rec, withCaller(httptest.NewRequest(http.MethodGet, "/auth/consent?consent_challenge=c1", nil), "tenant-a"))
	if rec.Code != http.StatusOK {
		t.Fatalf("tenant-a ConsentGet = %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ConsentAccept(rec, withCaller(httptest.NewRequest(http.MethodPost, "/auth/consent", strings.NewReader(`{"challenge":"c1","granted_scopes":["llm:model:a"]}`)), "tenant-a"))
	if rec.Code != http.StatusOK || hydraAccepts.Load() != 1 {
		t.Fatalf("tenant-a ConsentAccept = %d %s (accepts=%d)", rec.Code, rec.Body.String(), hydraAccepts.Load())
	}

	// Legacy agent allowed for HomeTenant ("acme"), refused for tenant-b.
	challengeClient.Store("legacy-agent")
	rec = httptest.NewRecorder()
	h.ConsentGet(rec, withCaller(httptest.NewRequest(http.MethodGet, "/auth/consent?consent_challenge=c2", nil), "tenant-b"))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "OAUTH_AGENT_DENIED") {
		t.Fatalf("tenant-b legacy ConsentGet = %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ConsentGet(rec, withCaller(httptest.NewRequest(http.MethodGet, "/auth/consent?consent_challenge=c2", nil), "acme"))
	if rec.Code != http.StatusOK {
		t.Fatalf("acme legacy ConsentGet = %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ConsentAccept(rec, withCaller(httptest.NewRequest(http.MethodPost, "/auth/consent", strings.NewReader(`{"challenge":"c2","granted_scopes":["llm:model:legacy"]}`)), "acme"))
	if rec.Code != http.StatusOK || hydraAccepts.Load() != 2 {
		t.Fatalf("acme legacy ConsentAccept = %d %s (accepts=%d)", rec.Code, rec.Body.String(), hydraAccepts.Load())
	}

	// TokenHook (internal Hydra callback without user tenant) continues to work even when Tenant != nil.
	hookReq := httptest.NewRequest(http.MethodPost, "/auth/token-hook", strings.NewReader(`{"request":{"client_id":"agent-a","granted_scopes":["llm:model:a"]},"session":{"access_token":{}}}`))
	rec = httptest.NewRecorder()
	h.TokenHook(rec, hookReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("TokenHook with Tenant configured = %d %s", rec.Code, rec.Body.String())
	}
}

func TestLiveAgentFederationRejectsCrossTenantAgent(t *testing.T) {
	ctx := context.Background()
	store := registry.NewMemoryStore()
	if err := store.PutAgent(ctx, &models.Agent{
		ClientID:      "bot-1",
		DisplayName:   "Secret Bot",
		TenantID:      "tenant-a",
		SpiffeID:      "spiffe://tenant-a/sa/secret",
		Status:        "active",
		AllowedScopes: []string{"mcp:tools:secret"},
	}); err != nil {
		t.Fatal(err)
	}

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	jwksServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": "k1", "use": "sig",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}}})
	}))
	t.Cleanup(jwksServer.Close)
	roots := jwksServer.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs

	bindings := agentfederation.NewStore(resources.NewMemoryStore())
	// Seed a stale binding in tenant-b referencing bot-1 (owned by tenant-a).
	staleB, err := agentfederation.NewBinding("bot-1", "stale", agentfederation.BindingRequest{
		Preset:      agentfederation.PresetOIDC,
		DisplayName: "Stale Binding",
		Inputs: map[string]string{
			"issuer":   "https://issuer.test",
			"jwks_url": jwksServer.URL + "/jwks",
			"subject":  "wl-b",
		},
	}, "https://aiplex.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bindings.Put(ctx, "tenant-b", staleB, 0); err != nil {
		t.Fatal(err)
	}

	engine := &agentfederation.Engine{
		Keys:   auth.NewJWKSKeyResolver(endpointpolicy.Config{AllowLoopback: true, TLSConfig: &tls.Config{RootCAs: roots}}),
		Agents: AgentLookupForTenant(store, "acme"),
	}
	fed := &auth.AgentFederation{
		Tenants:  func(context.Context) ([]string, error) { return []string{"tenant-a", "tenant-b"}, nil },
		Bindings: bindings,
		Engine:   engine,
	}
	now := time.Now()
	hdr, _ := json.Marshal(map[string]any{"alg": "RS256", "kid": "k1", "typ": "JWT"})
	claims, _ := json.Marshal(map[string]any{
		"iss": "https://issuer.test",
		"sub": "wl-b",
		"aud": "https://aiplex.test",
		"exp": now.Add(time.Minute).Unix(),
		"iat": now.Unix(),
	})
	signingInput := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	tok := signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/iam/whoami", nil)
	_, _, verifyErr := fed.VerifyFederated(req, tok)
	if verifyErr == nil {
		t.Fatalf("live AgentFederation.VerifyFederated succeeded on cross-tenant agent; must reject at binding check")
	}
}

func TestAgentHandlerMultiTenantEmptyHomeFailClosedOnLegacy(t *testing.T) {
	ctx := context.Background()
	store := registry.NewMemoryStore()
	if err := store.PutAgent(ctx, &models.Agent{
		ClientID:      "legacy-unowned",
		DisplayName:   "Legacy Unowned",
		TenantID:      "",
		Status:        "active",
		AllowedScopes: []string{"llm:model:legacy"},
	}); err != nil {
		t.Fatal(err)
	}
	var hydraDeleted atomic.Int32
	hydra := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			hydraDeleted.Add(1)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_, _ = fmt.Fprintf(w, `{"subject":"p1","client":{"client_id":"legacy-unowned"},"requested_scope":["llm:model:legacy"]}`)
	}))
	defer hydra.Close()

	h := NewAgentHandler(store, auth.NewHydraClient(hydra.URL))
	h.Tenant = testTenantHeaderResolver
	h.HomeTenant = "" // multi-tenant production without AIPLEX_TENANT_ID

	r := chi.NewRouter()
	r.Route("/api/v1", func(r chi.Router) {
		r.Get("/agents", h.List)
		r.Get("/agents/{clientId}", h.Get)
		r.Delete("/agents/{clientId}", h.Delete)
		r.Get("/agents/{clientId}/permissions", h.GetPermissions)
	})
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/api/v1/agents/legacy-unowned", http.StatusNotFound},
		{http.MethodGet, "/api/v1/agents/legacy-unowned/permissions", http.StatusNotFound},
		{http.MethodDelete, "/api/v1/agents/legacy-unowned", http.StatusNotFound},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("X-Test-Tenant", "tenant-a")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Fatalf("%s %s with HomeTenant=\"\" = %d %s, want %d", tc.method, tc.path, rec.Code, rec.Body.String(), tc.want)
		}
	}
	if hydraDeleted.Load() != 0 {
		t.Fatalf("cross-tenant Delete invoked Hydra delete on legacy agent when HomeTenant=\"\"")
	}
	listReq := httptest.NewRequest(http.MethodGet, "/api/v1/agents", nil)
	listReq.Header.Set("X-Test-Tenant", "tenant-a")
	listRec := httptest.NewRecorder()
	r.ServeHTTP(listRec, listReq)
	var got []models.Agent
	if listRec.Code != http.StatusOK || json.Unmarshal(listRec.Body.Bytes(), &got) != nil || len(got) != 0 {
		t.Fatalf("List with HomeTenant=\"\" leaked legacy agents: code=%d got=%+v", listRec.Code, got)
	}
}
