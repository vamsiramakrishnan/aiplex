package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/tenants"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type tenantReadStore struct {
	resources.Store
	get  func(context.Context, string, string, string) (resources.Record, error)
	list func(context.Context, string, string) ([]resources.Record, error)
}

func (s *tenantReadStore) Get(ctx context.Context, namespace, kind, id string) (resources.Record, error) {
	if s.get != nil {
		return s.get(ctx, namespace, kind, id)
	}
	return s.Store.Get(ctx, namespace, kind, id)
}
func (s *tenantReadStore) List(ctx context.Context, namespace, kind string) ([]resources.Record, error) {
	if s.list != nil {
		return s.list(ctx, namespace, kind)
	}
	return s.Store.List(ctx, namespace, kind)
}

func tenantReadRouter(store resources.Store) (*TenantsHandler, http.Handler) {
	h := &TenantsHandler{Store: store, HomeTenant: "home", Tenant: func(*http.Request) (string, error) { return "home", nil }}
	r := chi.NewRouter()
	h.Mount(r)
	return h, r
}

func tenantReadRequest(router http.Handler, method, path, body, etag string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if etag != "" {
		r.Header.Set("If-Match", etag)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	return w
}

func expectTenantReadUnavailable(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), tenants.CodeUnavailable) {
		t.Fatalf("expected truthful503 tenant error, got %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "private-store-diagnostic") || strings.Contains(w.Body.String(), `"status":"active"`) {
		t.Fatalf("unavailable read exposed diagnostics or asserted active status: %s", w.Body.String())
	}
}

func TestTenantReadDirectoryOutageNeverBecomesActive(t *testing.T) {
	store := resources.NewMemoryStore()
	putExecutionTenant(t, store, "home", tenants.StatusSuspended)
	failing := &tenantReadStore{Store: store,
		get: func(context.Context, string, string, string) (resources.Record, error) {
			return resources.Record{}, errors.New("private-store-diagnostic")
		},
		list: func(ctx context.Context, namespace, kind string) ([]resources.Record, error) {
			if namespace == tenants.PlatformNamespace {
				return nil, errors.New("private-store-diagnostic")
			}
			return store.List(ctx, namespace, kind)
		},
	}
	h, router := tenantReadRouter(failing)
	for _, path := range []string{"/tenant", "/tenants", "/tenants/home", "/tenants/home/summary"} {
		t.Run(path, func(t *testing.T) {
			expectTenantReadUnavailable(t, tenantReadRequest(router, http.MethodGet, path, "", ""))
		})
	}
	if mode := h.TenancyMode(context.Background()); mode != "" {
		t.Fatalf("directory outage asserted a known tenancy mode: %q", mode)
	}
}

func TestTenantReadMalformedDirectoryNeverDefaultsToActive(t *testing.T) {
	for _, body := range []string{
		`{"id":"home"}`,
		`{"id":"home","status":"suspended","status":"active"}`,
		`{"id":"home","Status":"active"}`,
		`{"id":"other","status":"active"}`,
		`{"id":"home","status":"active","isolation_tier":"invalid"}`,
	} {
		store := resources.NewMemoryStore()
		if _, err := store.Put(context.Background(), resources.Record{TenantID: tenants.PlatformNamespace, Kind: tenants.Kind, ID: "home", Spec: json.RawMessage(body)}, 0); err != nil {
			t.Fatal(err)
		}
		_, router := tenantReadRouter(store)
		for _, path := range []string{"/tenant", "/tenants", "/tenants/home", "/tenants/home/summary"} {
			expectTenantReadUnavailable(t, tenantReadRequest(router, http.MethodGet, path, "", ""))
		}
	}
}

func TestTenantReadUsesOneDirectorySnapshotForETagAndStatus(t *testing.T) {
	store := resources.NewMemoryStore()
	putExecutionTenant(t, store, "home", tenants.StatusSuspended)
	reads := 0
	reader := &tenantReadStore{Store: store, get: func(ctx context.Context, namespace, kind, id string) (resources.Record, error) {
		reads++
		if reads > 1 {
			return resources.Record{}, errors.New("private-store-diagnostic")
		}
		return store.Get(ctx, namespace, kind, id)
	}}
	_, router := tenantReadRouter(reader)
	w := tenantReadRequest(router, http.MethodGet, "/tenants/home", "", "")
	var view TenantView
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &view) != nil || !view.Registered || view.Spec.Status != tenants.StatusSuspended || view.Revision != 1 || w.Header().Get("ETag") != `"1"` || reads != 1 {
		t.Fatalf("read mixed directory generations or defaulted state: reads=%d status=%d etag=%q body=%s", reads, w.Code, w.Header().Get("ETag"), w.Body.String())
	}
}

func TestTenantReadCountFailuresNeverAppearAsZero(t *testing.T) {
	for _, kind := range []string{AccessPointKind, budgets.Kind, "model-surface", "tool-connection", "agent-connection", HookPolicyKind, AccessPolicyKind, "alert-webhook"} {
		t.Run(kind, func(t *testing.T) {
			store := resources.NewMemoryStore()
			putExecutionTenant(t, store, "home", tenants.StatusActive)
			failing := &tenantReadStore{Store: store, list: func(ctx context.Context, namespace, requestedKind string) ([]resources.Record, error) {
				if namespace == "home" && requestedKind == kind {
					return nil, errors.New("private-store-diagnostic")
				}
				return store.List(ctx, namespace, requestedKind)
			}}
			_, router := tenantReadRouter(failing)
			for _, path := range []string{"/tenant", "/tenants", "/tenants/home", "/tenants/home/summary"} {
				expectTenantReadUnavailable(t, tenantReadRequest(router, http.MethodGet, path, "", ""))
			}
		})
	}
}

func TestTenantReadInventoryNotFoundDoesNotEraseKnownTenant(t *testing.T) {
	store := resources.NewMemoryStore()
	putExecutionTenant(t, store, "home", tenants.StatusActive)
	failing := &tenantReadStore{Store: store, list: func(context.Context, string, string) ([]resources.Record, error) {
		return nil, resources.ErrNotFound
	}}
	_, router := tenantReadRouter(failing)
	expectTenantReadUnavailable(t, tenantReadRequest(router, http.MethodGet, "/tenants/home", "", ""))
}

type tenantReadUsageStore struct {
	usageledger.Store
	truncated bool
}

func (s *tenantReadUsageStore) List(context.Context, string, usageledger.Query) (usageledger.Page, error) {
	if s.truncated {
		return usageledger.Page{Records: []usageledger.Record{}, Scanned: usageledger.MaxSummaryScanned, NextCursor: "remaining-records"}, nil
	}
	return usageledger.Page{}, errors.New("private-store-diagnostic")
}

type tenantReadAuditStore struct{ audit.Store }

func (*tenantReadAuditStore) List(context.Context, string, audit.Filter) (audit.Page, error) {
	return audit.Page{}, errors.New("private-store-diagnostic")
}

func TestTenantReadConfiguredUsageAndAuditFailuresAreVisible(t *testing.T) {
	for _, mode := range []string{"usage outage", "usage incomplete", "audit outage"} {
		t.Run(mode, func(t *testing.T) {
			store := resources.NewMemoryStore()
			putExecutionTenant(t, store, "home", tenants.StatusActive)
			h, router := tenantReadRouter(store)
			if mode == "audit outage" {
				h.Audit = &tenantReadAuditStore{Store: audit.NewMemoryStore(10)}
			} else {
				h.Ledger = &tenantReadUsageStore{Store: usageledger.NewMemoryStore(), truncated: mode == "usage incomplete"}
			}
			expectTenantReadUnavailable(t, tenantReadRequest(router, http.MethodGet, "/tenants/home/summary", "", ""))
		})
	}
}

func TestTenantReadLegacyHomeAndSuspendedAdministrationRemainVisible(t *testing.T) {
	store := resources.NewMemoryStore()
	_, router := tenantReadRouter(store)
	w := tenantReadRequest(router, http.MethodGet, "/tenants/home", "", "")
	var home TenantView
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &home) != nil || home.Registered || !home.IsHome || home.Spec.Status != tenants.StatusActive {
		t.Fatalf("legacy home compatibility lost: %d %s", w.Code, w.Body.String())
	}
	for _, path := range []string{"/tenants/foreign", "/tenants/foreign/summary"} {
		if w := tenantReadRequest(router, http.MethodGet, path, "", ""); w.Code != http.StatusNotFound {
			t.Fatalf("unregistered foreign tenant appeared active: %d %s", w.Code, w.Body.String())
		}
	}
	putExecutionTenant(t, store, "home", tenants.StatusSuspended)
	w = tenantReadRequest(router, http.MethodGet, "/tenants/home", "", "")
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &home) != nil || !home.Registered || home.Spec.Status != tenants.StatusSuspended {
		t.Fatalf("suspension prevented administrative inspection: %d %s", w.Code, w.Body.String())
	}
}

func TestTenantPutProjectionFailurePreservesCommittedRecoveryAndCAS(t *testing.T) {
	store := resources.NewMemoryStore()
	putExecutionTenant(t, store, "home", tenants.StatusSuspended)
	failing := &tenantReadStore{Store: store, list: func(context.Context, string, string) ([]resources.Record, error) {
		return nil, errors.New("private-store-diagnostic")
	}}
	_, router := tenantReadRouter(failing)
	body := `{"id":"home","status":"active","display_name":"Home"}`
	w := tenantReadRequest(router, http.MethodPut, "/tenants/home", body, `"1"`)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "TENANT_VIEW_UNAVAILABLE") || !strings.Contains(w.Body.String(), "tenant saved") || w.Header().Get("ETag") != `"2"` || strings.Contains(w.Body.String(), "private-store-diagnostic") {
		t.Fatalf("projection failure misreported the committed mutation: %d etag=%q %s", w.Code, w.Header().Get("ETag"), w.Body.String())
	}
	saved, err := store.Get(context.Background(), tenants.PlatformNamespace, tenants.Kind, "home")
	var spec tenants.Spec
	if err != nil || saved.Revision != 2 || json.Unmarshal(saved.Spec, &spec) != nil || spec.Status != tenants.StatusActive {
		t.Fatalf("projection failure undid tenant recovery: %+v %v", saved, err)
	}
	w = tenantReadRequest(router, http.MethodPut, "/tenants/home", body, `"1"`)
	if w.Code != http.StatusPreconditionFailed {
		t.Fatalf("stale retry overwrote committed recovery: %d %s", w.Code, w.Body.String())
	}
}
