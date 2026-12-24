package apiserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/registry/sqlstore"
	"github.com/vamsiramakrishnan/aiplex/internal/testutil/wait"
	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
)

// Two replicas on one database report expired evidence once, to a webhook that
// was saved through the API without saying that it is enabled.
func TestServersSendAStandingAlertOnce(t *testing.T) {
	var mu sync.Mutex
	var got []alerts.Event
	receiver := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var ev alerts.Event
		_ = json.Unmarshal(raw, &ev)
		mu.Lock()
		defer mu.Unlock()
		got = append(got, ev)
	}))
	defer receiver.Close()
	received := func() []alerts.Event {
		mu.Lock()
		defer mu.Unlock()
		return append([]alerts.Event(nil), got...)
	}

	expired := func(binding string, at time.Time) providerLimitEvidence {
		e := sampleProviderLimit(at)
		e.ID, e.BindingID, e.IssuedAt, e.ExpiresAt = binding, binding, at.AddDate(0, -1, 0), at
		return e
	}
	first := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	spec := quotaStartupSpec(first)
	spec.ProviderLimits = []providerLimitEvidence{expired("first", first)}
	file, db := quotaStartupFile(t, spec), filepath.Join(t.TempDir(), "aiplex.db")
	start := func() *server {
		cfg, err := config.Load(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		cfg.DevelopmentMode, cfg.QuotaFile, cfg.TenantID = true, file, "tenant"
		cfg.EnabledModules = []string{"mcplex", "quotaplex"}
		store, err := sqlstore.Open(t.Context(), sqlstore.DialectSQLite, db)
		if err != nil {
			t.Fatal(err)
		}
		app, err := newServer(context.Background(), cfg, serverOptions{store: store, closers: []func(){func() { store.Close() }}})
		if err != nil {
			t.Fatal(err)
		}
		return app
	}
	runTwo := func(alertsBefore int) {
		a, b := start(), start()
		wait.Until(t, 10*time.Second, "the alert", func() bool { return len(received()) > alertsBefore })
		a.close()
		b.close()
	}

	app := start()
	body := `{"id":"ops","display_name":"Ops","format":"generic","url":"` + receiver.URL + `","events":["quota.provider_limit_expiry"]}`
	res := httptest.NewRecorder()
	app.handler.ServeHTTP(res, httptest.NewRequest(http.MethodPut, "http://127.0.0.1/api/v1/alerts/webhooks/ops", strings.NewReader(body)))
	app.close()
	if res.Code != http.StatusOK {
		t.Fatalf("status %d: %s", res.Code, res.Body)
	}

	runTwo(0)
	// Alerts of one severity are sent in the order of their expiry. After a restart
	// the first one would therefore come again before the second.
	spec.ProviderLimits = append(spec.ProviderLimits, expired("second", first.AddDate(0, 1, 0)))
	file = quotaStartupFile(t, spec)
	runTwo(1)
	evs := received()
	if len(evs) != 2 || evs[0].ResourceID != "first" || evs[1].ResourceID != "second" {
		t.Fatalf("got %+v, want one alert for each expired limit", evs)
	}
	if evs[0].Type != alerts.EventProviderLimitExpiry || evs[0].Severity != alerts.SeverityCritical {
		t.Fatalf("got %+v, want a critical expiry alert", evs[0])
	}
}
