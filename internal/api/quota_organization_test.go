package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry/sqlstore"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

func TestOrganizationHTTPAllocationEnforcesManagedRequestsAcrossSQLiteRestart(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	db := filepath.Join(t.TempDir(), "quota.db")
	cfg := quotaHostTestConfig(now)
	cfg.Organization = &quotaplex.OrganizationPolicy{ID: "company", Unit: "requests", Limit: 1, Period: quotaplex.Period{Kind: "calendar", Anchor: now, CalendarUnit: "month", TimeZone: "UTC"}}
	ledger := func() (*QuotaHost, *sqlstore.Store) {
		s, err := sqlstore.Open(ctx, sqlstore.DialectSQLite, db)
		if err != nil {
			t.Fatal(err)
		}
		host, err := NewQuotaHost(ctx, cfg, s.QuotaStore(), func() time.Time { return now }, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return host, s
	}
	first, conn := ledger()
	handler := NewConnectedHandler(nil, nil, func(*http.Request) (string, error) { return "home", nil }, nil, true)
	handler.Quota = first
	scopes := []string{"aiplex:quota:read"}
	handler.ResolveAccess = func(_ context.Context, id *models.WIFIdentity) (*models.ResolvedAccess, error) {
		return &models.ResolvedAccess{Identity: *id, Scopes: scopes}, nil
	}
	router := chi.NewRouter()
	handler.MountQuotaAdministration(router)
	call := func(method, body, rev string) *httptest.ResponseRecorder {
		r := adminRequest(method, "/quota/organization/allocations/tenant?window_start=2026-12-01T00:00:00Z", body, "home-admin", "", nil)
		if rev != "" {
			r.Header.Set("If-Match", rev)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	if w := call("PUT", `{"amount":1}`, `"0"`); w.Code != 403 {
		t.Fatal("ordinary quota scope could fund another tenant", w.Code, w.Body.String())
	}
	scopes = []string{"aiplex:quota:organization:allocate", "aiplex:quota:organization:read"}
	if w := call("PUT", `{"amount":1}`, ""); w.Code != 428 {
		t.Fatal("missing revision", w.Code)
	}
	if w := call("PUT", `{"amount":1,"tenant_id":"other"}`, `"0"`); w.Code != 400 {
		t.Fatal("ambiguous target", w.Code, w.Body.String())
	}
	if w := call("PUT", `{"amount":1}`, `"0"`); w.Code != 200 || w.Header().Get("ETag") != `"1"` {
		t.Fatal("allocation", w.Code, w.Body.String())
	}
	identity := quotaHostTestIdentity(t, now, nil)
	r, in := quotaHostTestInvocation(identity, "first", `{}`)
	lease, err := first.Prepare(ctx, r, in)
	if err != nil {
		t.Fatal(err)
	}
	if err = lease.BeforeDispatch(ctx); err != nil {
		t.Fatal(err)
	}
	if err = lease.Finish(ctx, execution.Result{StatusCode: 502, Err: context.DeadlineExceeded}); err == nil {
		t.Fatal("missing terminal evidence was acknowledged")
	}
	retained, err := first.Engines()["tenant"].GetAttempt(ctx, "tenant", quotaHostTestAttempt(t, lease))
	if err != nil || retained.Decision.State != "unknown" {
		t.Fatal("lost unknown work", retained.Decision, err)
	}
	if err = conn.Close(); err != nil {
		t.Fatal(err)
	}
	second, _ := ledger()
	handler.Quota = second
	r, in = quotaHostTestInvocation(identity, "second", `{}`)
	_, err = second.Prepare(ctx, r, in)
	if failure := quotaHostTestStatus(t, err, 429); failure.Code != "QUOTA_BUDGET_EXHAUSTED" {
		t.Fatal("organization draw did not refuse the next request", failure)
	}
	if w := call("PUT", `{"amount":0}`, `"1"`); w.Code != 409 || w.Header().Get("ETag") != `"2"` {
		t.Fatal("unknown dispatch refunded", w.Code, w.Body.String())
	}
	w := call("GET", "", "")
	var result quotaplex.OrganizationAllocation
	if err = json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != 200 || result.Unallocated != 0 || result.Grant.Amount != 1 || result.Grant.Principal != "home-admin" {
		t.Fatal("persisted status", w.Code, w.Body.String(), err)
	}
}
