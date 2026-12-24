package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func withTenantIdentity(r *http.Request, principal, tenant string, role models.IAMRole) *http.Request {
	id := &models.WIFIdentity{
		PrincipalID: principal,
		Email:       principal + "@example.com",
		IsWorkforce: true,
	}
	scopes := []string{}
	if tenant != "" {
		scopes = append(scopes, "aiplex:tenant:"+tenant)
	}
	access := &models.ResolvedAccess{
		Identity: *id,
		Roles:    []models.IAMRole{role},
		Scopes:   scopes,
	}
	ctx := context.WithValue(r.Context(), keyWIFIdentity, id)
	ctx = context.WithValue(ctx, keyWIFAccess, access)
	return r.WithContext(ctx)
}

func fixedTenantResolver(defaultTenant string) TenantResolver {
	return func(r *http.Request) (string, error) {
		access := GetWIFAccess(r.Context())
		if access != nil {
			for _, s := range access.Scopes {
				if strings.HasPrefix(s, "aiplex:tenant:") {
					return strings.TrimPrefix(s, "aiplex:tenant:"), nil
				}
			}
		}
		return defaultTenant, nil
	}
}

func TestTenantsLifecycleAndSingleToMultiTenancyMode(t *testing.T) {
	rs := resources.NewMemoryStore()
	ledger := usageledger.NewMemoryStore()
	as := audit.NewMemoryStore(100)

	h := &TenantsHandler{
		Store:       rs,
		Ledger:      ledger,
		Audit:       as,
		Tenant:      fixedTenantResolver("default"),
		HomeTenant:  "default",
		Development: true,
	}
	r := chi.NewRouter()
	h.Mount(r)

	// Starts in single-tenant mode.
	req := withTenantIdentity(httptest.NewRequest(http.MethodGet, "/tenant", nil), "admin-1", "default", models.RoleAdmin)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /tenant = %d: %s", rec.Code, rec.Body.String())
	}
	var current struct {
		TenancyMode string `json:"tenancy_mode"`
		HomeTenant  string `json:"home_tenant"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &current); err != nil {
		t.Fatalf("decode /tenant: %v", err)
	}
	if current.TenancyMode != "single" || current.HomeTenant != "default" {
		t.Fatalf("unexpected initial tenant posture: %+v", current)
	}

	// Register a second tenant -> switches to multi-tenant mode.
	body := `{"display_name":"Payments Team","status":"active","isolation_tier":"dedicated-db","allowed_domains":["payments.example.com"]}`
	putReq := withTenantIdentity(httptest.NewRequest(http.MethodPut, "/tenants/payments", strings.NewReader(body)), "admin-1", "default", models.RoleAdmin)
	putRec := httptest.NewRecorder()
	r.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT /tenants/payments = %d: %s", putRec.Code, putRec.Body.String())
	}
	etag := putRec.Header().Get("ETag")
	if etag != `"1"` {
		t.Fatalf("expected ETag \"1\", got %q", etag)
	}

	// List tenants shows both default and payments and tenancy_mode=multi.
	listReq := withTenantIdentity(httptest.NewRequest(http.MethodGet, "/tenants", nil), "admin-1", "default", models.RoleAdmin)
	listRec := httptest.NewRecorder()
	r.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /tenants = %d: %s", listRec.Code, listRec.Body.String())
	}
	var listed struct {
		TenancyMode string       `json:"tenancy_mode"`
		Tenants     []TenantView `json:"tenants"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode /tenants: %v", err)
	}
	if listed.TenancyMode != "multi" || len(listed.Tenants) != 2 {
		t.Fatalf("expected multi tenancy with 2 tenants, got %+v", listed)
	}

	// Summary works for registered tenant.
	sumReq := withTenantIdentity(httptest.NewRequest(http.MethodGet, "/tenants/payments/summary", nil), "admin-1", "default", models.RoleAdmin)
	sumRec := httptest.NewRecorder()
	r.ServeHTTP(sumRec, sumReq)
	if sumRec.Code != http.StatusOK {
		t.Fatalf("GET /tenants/payments/summary = %d: %s", sumRec.Code, sumRec.Body.String())
	}

	// Delete requires If-Match.
	delNoMatch := withTenantIdentity(httptest.NewRequest(http.MethodDelete, "/tenants/payments", nil), "admin-1", "default", models.RoleAdmin)
	delNoRec := httptest.NewRecorder()
	r.ServeHTTP(delNoRec, delNoMatch)
	if delNoRec.Code != http.StatusPreconditionRequired {
		t.Fatalf("DELETE without If-Match = %d, want 428", delNoRec.Code)
	}

	delReq := withTenantIdentity(httptest.NewRequest(http.MethodDelete, "/tenants/payments", nil), "admin-1", "default", models.RoleAdmin)
	delReq.Header.Set("If-Match", `"1"`)
	delRec := httptest.NewRecorder()
	r.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusNoContent {
		t.Fatalf("DELETE /tenants/payments = %d: %s", delRec.Code, delRec.Body.String())
	}
}

func TestPersistentAuditMiddlewareAndSIEMExport(t *testing.T) {
	as := audit.NewMemoryStore(100)
	tr := fixedTenantResolver("acme")
	auditH := &AuditHandler{Store: as, Tenant: tr}

	r := chi.NewRouter()
	r.Use(AuditLogWithStore(auditWriterFixture(t, as), tr, changeRoute))
	r.Put("/api/v1/budgets/{id}", func(w http.ResponseWriter, r *http.Request) {
		JSON(w, http.StatusCreated, map[string]string{"ok": "true"})
	})
	r.Route("/api/v1", func(r chi.Router) {
		auditH.Mount(r)
	})

	// Mutation is persisted with classified resource_kind=budget.
	mut := withTenantIdentity(httptest.NewRequest(http.MethodPut, "/api/v1/budgets/eng-usd", strings.NewReader(`{}`)), "alice", "acme", models.RoleAdmin)
	mutRec := httptest.NewRecorder()
	r.ServeHTTP(mutRec, mut)
	if mutRec.Code != http.StatusCreated {
		t.Fatalf("PUT budget = %d", mutRec.Code)
	}

	// Query returns the persisted event scoped to tenant acme.
	qReq := withTenantIdentity(httptest.NewRequest(http.MethodGet, "/api/v1/audit?resource_kind=budget", nil), "alice", "acme", models.RoleAdmin)
	qRec := httptest.NewRecorder()
	r.ServeHTTP(qRec, qReq)
	if qRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/audit = %d: %s", qRec.Code, qRec.Body.String())
	}
	var page audit.Page
	if err := json.Unmarshal(qRec.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode audit page: %v", err)
	}
	if len(page.Events) != 1 || page.Events[0].ResourceKind != "budget" || page.Events[0].ResourceID != "eng-usd" {
		t.Fatalf("unexpected audit events: %+v", page.Events)
	}

	// Tenant isolation: tenant beta sees 0 events.
	betaReq := withTenantIdentity(httptest.NewRequest(http.MethodGet, "/api/v1/audit", nil), "bob", "beta", models.RoleAdmin)
	betaRec := httptest.NewRecorder()
	r.ServeHTTP(betaRec, betaReq)
	var betaPage audit.Page
	_ = json.Unmarshal(betaRec.Body.Bytes(), &betaPage)
	if len(betaPage.Events) != 0 {
		t.Fatalf("expected 0 events for beta tenant, got %d", len(betaPage.Events))
	}

	// SIEM NDJSON export returns application/x-ndjson with a complete trailer.
	expReq := withTenantIdentity(httptest.NewRequest(http.MethodGet, "/api/v1/audit/export", nil), "alice", "acme", models.RoleAdmin)
	expRec := httptest.NewRecorder()
	r.ServeHTTP(expRec, expReq)
	if expRec.Code != http.StatusOK || !strings.Contains(expRec.Header().Get("Content-Type"), "application/x-ndjson") {
		t.Fatalf("GET /api/v1/audit/export = %d ct=%q", expRec.Code, expRec.Header().Get("Content-Type"))
	}
	if !strings.Contains(expRec.Body.String(), `"resource_id":"eng-usd"`) || !strings.Contains(expRec.Body.String(), `"export_status":"complete"`) {
		t.Fatalf("NDJSON missing event or complete trailer: %s", expRec.Body.String())
	}
}

type failingAuditStore struct {
	listFn func(ctx context.Context, tenant string, f audit.Filter) (audit.Page, error)
}

func (s failingAuditStore) Append(context.Context, audit.Event) error { return nil }
func (s failingAuditStore) List(ctx context.Context, tenant string, f audit.Filter) (audit.Page, error) {
	return s.listFn(ctx, tenant, f)
}

func TestAuditExportFailClosedAndStreamTrailer(t *testing.T) {
	tr := fixedTenantResolver("acme")

	// Nil store -> 503 for both List and Export.
	nilH := &AuditHandler{Store: nil, Tenant: tr}
	nilR := chi.NewRouter()
	nilH.Mount(nilR)
	for _, path := range []string{"/audit", "/audit/export"} {
		req := withTenantIdentity(httptest.NewRequest(http.MethodGet, path, nil), "alice", "acme", models.RoleAdmin)
		rec := httptest.NewRecorder()
		nilR.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("GET %s with nil store = %d, want 503 (%s)", path, rec.Code, rec.Body.String())
		}
	}

	// Page-1 error -> 503 without partial NDJSON headers.
	p1FailH := &AuditHandler{
		Tenant: tr,
		Store: failingAuditStore{listFn: func(context.Context, string, audit.Filter) (audit.Page, error) {
			return audit.Page{}, errors.New("db down")
		}},
	}
	p1R := chi.NewRouter()
	p1FailH.Mount(p1R)
	p1Rec := httptest.NewRecorder()
	p1R.ServeHTTP(p1Rec, withTenantIdentity(httptest.NewRequest(http.MethodGet, "/audit/export", nil), "alice", "acme", models.RoleAdmin))
	if p1Rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("page-1 fail = %d, want 503 (%s)", p1Rec.Code, p1Rec.Body.String())
	}

	// Page-2 error -> 200 with page-1 event and error trailer line.
	p2FailH := &AuditHandler{
		Tenant: tr,
		Store: failingAuditStore{listFn: func(_ context.Context, _ string, f audit.Filter) (audit.Page, error) {
			if f.Cursor == "" {
				return audit.Page{
					Events:     []audit.Event{{ID: "aud_1", TenantID: "acme", Timestamp: time.Unix(100, 0).UTC(), Method: http.MethodPut, Path: "/api/v1/budgets/b1", Action: "upsert", ResourceKind: "budget", PrincipalID: "alice", StatusCode: 200}},
					NextCursor: "cur-2",
				}, nil
			}
			return audit.Page{}, errors.New("page 2 boom")
		}},
	}
	p2R := chi.NewRouter()
	p2FailH.Mount(p2R)
	p2Rec := httptest.NewRecorder()
	p2R.ServeHTTP(p2Rec, withTenantIdentity(httptest.NewRequest(http.MethodGet, "/audit/export", nil), "alice", "acme", models.RoleAdmin))
	if p2Rec.Code != http.StatusOK {
		t.Fatalf("page-2 fail = %d, want 200 (%s)", p2Rec.Code, p2Rec.Body.String())
	}
	lines := strings.Split(strings.TrimSpace(p2Rec.Body.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 NDJSON lines (1 event + error trailer), got %d: %s", len(lines), p2Rec.Body.String())
	}
	var trailer audit.ExportTrailer
	if err := json.Unmarshal([]byte(lines[1]), &trailer); err != nil || trailer.ExportStatus != audit.ExportStatusError || trailer.Events != 1 || trailer.NextCursor != "cur-2" {
		t.Fatalf("unexpected error trailer: err=%v trailer=%+v", err, trailer)
	}
}

func TestAlertsWebhookCRUDAndTestDelivery(t *testing.T) {
	var receivedHeader string
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedHeader = r.Header.Get("X-Aiplex-Event")
		w.WriteHeader(http.StatusOK)
	}))
	defer sink.Close()

	rs := resources.NewMemoryStore()
	tr := fixedTenantResolver("acme")
	h := &AlertsHandler{
		Store:       rs,
		Tenant:      tr,
		Development: true,
	}
	disp := alerts.NewDispatcher(h.ListTenantWebhooks, nil, true)
	defer disp.Close()
	h.Dispatcher = disp

	r := chi.NewRouter()
	h.Mount(r)

	// Create webhook targeting loopback test server (allowed in dev mode).
	payload := `{"display_name":"FinOps Slack","enabled":true,"format":"slack","url":"` + sink.URL + `","events":["budget.threshold.80","budget.exhausted"]}`
	putReq := withTenantIdentity(httptest.NewRequest(http.MethodPut, "/alerts/webhooks/finops", strings.NewReader(payload)), "admin", "acme", models.RoleAdmin)
	putRec := httptest.NewRecorder()
	r.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT webhook = %d: %s", putRec.Code, putRec.Body.String())
	}

	// Send synchronous test ping.
	testReq := withTenantIdentity(httptest.NewRequest(http.MethodPost, "/alerts/webhooks/finops/test", nil), "admin", "acme", models.RoleAdmin)
	testRec := httptest.NewRecorder()
	r.ServeHTTP(testRec, testReq)
	if testRec.Code != http.StatusOK {
		t.Fatalf("POST webhook test = %d: %s", testRec.Code, testRec.Body.String())
	}
	if receivedHeader != alerts.EventTest {
		t.Fatalf("expected X-Aiplex-Event=%q, got %q", alerts.EventTest, receivedHeader)
	}
}

func TestIntegrationsMDMEnvoyLiteOIDCAndPosture(t *testing.T) {
	store := registry.NewMemoryStore()
	wif := auth.NewWIFValidator(store, auth.WIFConfig{})
	h := &IntegrationsHandler{
		PublicURL:   "https://ai.example.com",
		Development: false,
		WIF:         wif,
		Tenant:      fixedTenantResolver("default"),
		Posture: func(context.Context) models.PlatformPosture {
			return models.PlatformPosture{StorageBackend: "sqlite", IAPEnabled: true}
		},
		TenancyMode:     func(context.Context) string { return "multi" },
		EnabledModules:  []string{"a2aplex", "llmplex", "mcplex"},
		IAPAudienceHint: "/projects/123/global/backendServices/456",
		Probes: func(context.Context) []SubsystemProbe {
			return []SubsystemProbe{{Name: "storage", Healthy: true, Detail: "sqlite"}}
		},
	}
	r := chi.NewRouter()
	h.MountAPI(r)
	r.Post("/internal/envoy/authorize", h.EnvoyAuthorize)

	// MDM render (Jamf macOS).
	mdmBody := `{"mdm_target":"jamf","os":"macos","access_point_id":"eng","clients":["claude-code","codex"],"organization":"Acme Corp","guardrails":{"include_token_proxy_daemon":true}}`
	mdmReq := httptest.NewRequest(http.MethodPost, "/integrations/mdm/render", strings.NewReader(mdmBody))
	mdmRec := httptest.NewRecorder()
	r.ServeHTTP(mdmRec, mdmReq)
	if mdmRec.Code != http.StatusOK || !strings.Contains(mdmRec.Body.String(), ".mobileconfig") {
		t.Fatalf("POST mdm/render = %d: %s", mdmRec.Code, mdmRec.Body.String())
	}

	// EnvoyLite render with IAP enabled.
	envoyBody := `{"name":"edge","mode":"standalone","listen_port":8080,"aiplex_upstream":"http://aiplex-api:8081","enable_iap":true,"iap_audience":"/projects/123/global/backendServices/456"}`
	envoyReq := httptest.NewRequest(http.MethodPost, "/integrations/envoylite/render", strings.NewReader(envoyBody))
	envoyRec := httptest.NewRecorder()
	r.ServeHTTP(envoyRec, envoyReq)
	if envoyRec.Code != http.StatusOK || !strings.Contains(envoyRec.Body.String(), "envoy.yaml") {
		t.Fatalf("POST envoylite/render = %d: %s", envoyRec.Code, envoyRec.Body.String())
	}

	// Google IAP fast-path OIDC discovery + IaC snippet.
	discReq := httptest.NewRequest(http.MethodPost, "/identity/discover", strings.NewReader(`{"issuer":"https://cloud.google.com/iap","audience":"/projects/123/global/backendServices/456"}`))
	discRec := httptest.NewRecorder()
	r.ServeHTTP(discRec, discReq)
	if discRec.Code != http.StatusOK || !strings.Contains(discRec.Body.String(), "google-iap") {
		t.Fatalf("POST identity/discover = %d: %s", discRec.Code, discRec.Body.String())
	}

	// Platform posture returns probes, storage backend, and Apache-2.0 license.
	posReq := httptest.NewRequest(http.MethodGet, "/platform/posture", nil)
	posRec := httptest.NewRecorder()
	r.ServeHTTP(posRec, posReq)
	if posRec.Code != http.StatusOK || !strings.Contains(posRec.Body.String(), `"Apache-2.0"`) {
		t.Fatalf("GET platform/posture = %d: %s", posRec.Code, posRec.Body.String())
	}

	// EnvoyAuthorize fails closed when unauthenticated.
	authzReq := httptest.NewRequest(http.MethodPost, "/internal/envoy/authorize", nil)
	authzRec := httptest.NewRecorder()
	r.ServeHTTP(authzRec, authzReq)
	if authzRec.Code != http.StatusUnauthorized {
		t.Fatalf("POST /internal/envoy/authorize without token = %d, want 401", authzRec.Code)
	}
}

func TestPriceCatalogSearchAndImport(t *testing.T) {
	rs := resources.NewMemoryStore()
	h := &PriceCatalogHandler{
		Store:  rs,
		Tenant: fixedTenantResolver("acme"),
	}
	r := chi.NewRouter()
	h.Mount(r)

	// Search bundled LiteLLM catalog.
	sReq := httptest.NewRequest(http.MethodGet, "/price-catalog?q=claude&limit=5", nil)
	sRec := httptest.NewRecorder()
	r.ServeHTTP(sRec, sReq)
	if sRec.Code != http.StatusOK {
		t.Fatalf("GET /price-catalog = %d: %s", sRec.Code, sRec.Body.String())
	}
	var searchResp struct {
		Total   int `json:"total"`
		Entries []struct {
			Provider string `json:"provider"`
			Model    string `json:"model"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(sRec.Body.Bytes(), &searchResp); err != nil || len(searchResp.Entries) == 0 {
		t.Fatalf("unexpected search response: err=%v body=%s", err, sRec.Body.String())
	}

	// Import first matched entry with accept_partial=true.
	cid := searchResp.Entries[0].Provider + "/" + searchResp.Entries[0].Model
	importPayload, _ := json.Marshal(map[string]any{
		"ids":            []string{cid},
		"accept_partial": true,
	})
	iReq := withTenantIdentity(httptest.NewRequest(http.MethodPost, "/price-catalog/import", bytes.NewReader(importPayload)), "admin", "acme", models.RoleAdmin)
	iRec := httptest.NewRecorder()
	r.ServeHTTP(iRec, iReq)
	if iRec.Code != http.StatusOK {
		t.Fatalf("POST /price-catalog/import = %d: %s", iRec.Code, iRec.Body.String())
	}
	var importResp struct {
		Imported int `json:"imported"`
	}
	if err := json.Unmarshal(iRec.Body.Bytes(), &importResp); err != nil || importResp.Imported < 1 {
		t.Fatalf("expected >=1 imported price, got: %s", iRec.Body.String())
	}
}
