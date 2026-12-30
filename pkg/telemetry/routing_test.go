package telemetry

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestObserveBreakersAggregatesAllHandlers(t *testing.T) {
	tel := setup(t, nil)
	in := Metrics()
	if in == nil {
		t.Fatal("Metrics() returned nil")
	}

	var mu sync.Mutex
	countsA := map[string]int64{"closed": 2, "open": 1, "half_open": 0}
	countsB := map[string]int64{"closed": 3, "open": 2, "half_open": 1, "unknown-ignored": 9}

	in.ObserveBreakers(func() map[string]int64 {
		mu.Lock()
		defer mu.Unlock()
		return countsA
	})
	in.ObserveBreakers(func() map[string]int64 {
		mu.Lock()
		defer mu.Unlock()
		return countsB
	})
	in.ObserveBreakers(nil)

	rec := httptest.NewRecorder()
	tel.MetricsHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body, _ := io.ReadAll(rec.Body)
	text := string(body)
	for _, want := range []string{
		`aiplex_routing_breakers{aiplex_routing_breaker_state="closed"} 5`,
		`aiplex_routing_breakers{aiplex_routing_breaker_state="open"} 3`,
		`aiplex_routing_breakers{aiplex_routing_breaker_state="half_open"} 1`,
		`aiplex_routing_breakers{aiplex_routing_breaker_state="other"} 9`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing aggregated breaker gauge %s:\n%s", want, text)
		}
	}

	// Subsequent observations reflect live changes from all registered handlers.
	mu.Lock()
	countsA["open"] = 4
	countsB["closed"] = 1
	mu.Unlock()

	rec2 := httptest.NewRecorder()
	tel.MetricsHandler().ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body2, _ := io.ReadAll(rec2.Body)
	text2 := string(body2)
	for _, want := range []string{
		`aiplex_routing_breakers{aiplex_routing_breaker_state="closed"} 3`,
		`aiplex_routing_breakers{aiplex_routing_breaker_state="open"} 6`,
	} {
		if !strings.Contains(text2, want) {
			t.Fatalf("missing updated breaker gauge %s:\n%s", want, text2)
		}
	}
}

func TestRoutingCountersAndTransitions(t *testing.T) {
	tel := setup(t, nil)
	ctx := context.Background()
	Metrics().RecordRoutingAttempt(ctx, "ok")
	Metrics().RecordRoutingRetry(ctx, "rate_limited")
	Metrics().RecordRoutingFallback(ctx, "server_error")
	Metrics().RecordBreakerTransition(ctx, "open")
	Metrics().RecordBreakerSharedFallback(ctx, RateLimitTimeout)
	Metrics().RecordCacheLookup(ctx, "hit")
	var nilMetrics *Instruments
	nilMetrics.RecordBreakerSharedFallback(ctx, RateLimitStoreError)

	rec := httptest.NewRecorder()
	tel.MetricsHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body, _ := io.ReadAll(rec.Body)
	text := string(body)
	for _, want := range []string{
		"aiplex_routing_attempts_total",
		"aiplex_routing_retries_total",
		"aiplex_routing_fallbacks_total",
		"aiplex_routing_breaker_transitions_total",
		"aiplex_routing_breaker_shared_fallbacks_total",
		"aiplex_cache_lookups_total",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing metric %s:\n%s", want, text)
		}
	}
}
