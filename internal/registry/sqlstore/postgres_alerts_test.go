package sqlstore

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/testutil/wait"
	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
)

func TestPostgresReplicasSendAStandingAlertOnce(t *testing.T) {
	dsn := postgresTestDSN(t)
	var mu sync.Mutex
	got := map[string]int{}
	receiver := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		defer mu.Unlock()
		got[r.Header.Get("X-Aiplex-Delivery")]++
	}))
	defer receiver.Close()
	hook := alerts.WebhookSpec{ID: "ops", Enabled: true, Format: alerts.FormatGeneric, URL: receiver.URL, Events: alerts.AllEventTypes()}
	// Alerts of one severity are sent in this order. A replica that had forgotten
	// what was accepted would send the old ones before the new one.
	var standing []alerts.Condition
	for i := range 5 {
		standing = append(standing, alerts.Condition{State: "expired", Event: alerts.Event{Type: alerts.EventProviderLimitExpiry, TenantID: "acme",
			Severity: alerts.SeverityCritical, Title: "expired", Summary: "expired", ResourceKind: "provider-limit", ResourceID: fmt.Sprint("binding-", i)}})
	}
	for start, stand := range []int{4, 5} {
		var stop []func()
		for range 3 {
			store, err := Open(t.Context(), DialectPostgres, dsn)
			if err != nil {
				t.Fatal(err)
			}
			d := alerts.NewDispatcher(func(context.Context, string) ([]alerts.WebhookSpec, error) { return []alerts.WebhookSpec{hook}, nil }, nil, true)
			c := alerts.StartConditions(alerts.ConditionConfig{Dispatcher: d, Store: store.ModuleResources(), Tenants: []string{"acme"},
				Types: []string{alerts.EventProviderLimitExpiry}, Read: func(context.Context, string) ([]alerts.Condition, error) { return standing[:stand:stand], nil }})
			stop = append(stop, func() { c.Close(); d.Close(); store.Close() })
		}
		wait.Until(t, 20*time.Second, "the alerts", func() bool {
			mu.Lock()
			defer mu.Unlock()
			return len(got) == stand
		})
		for _, f := range stop {
			f()
		}
		mu.Lock()
		for id, n := range got {
			if n != 1 {
				t.Errorf("after start %d: %s was sent %d times", start+1, id, n)
			}
		}
		mu.Unlock()
	}
}
