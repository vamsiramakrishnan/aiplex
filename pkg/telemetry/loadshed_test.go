package telemetry

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The Prometheus names are what operators autoscale and alert on; keep them
// stable (docs/high-availability.md, docs/observability.md).
func TestLoadShedMetricsPrometheusNames(t *testing.T) {
	tel := setup(t, nil)
	ctx := context.Background()
	m := Metrics()
	m.AddHTTPInFlight(ctx, 3)
	m.AddHTTPInFlight(ctx, -1)
	m.AddHTTPQueued(ctx, 1)
	m.RecordHTTPShed(ctx, ShedQueueFull)
	m.RecordHTTPShed(ctx, ShedQueueTimeout)
	m.RecordHTTPShed(ctx, "tenant-a")
	m.RecordHTTPQueueWait(ctx, QueueAdmitted, 0.2)
	m.RecordHTTPQueueWait(ctx, "anything", 0.2)
	m.RecordRateLimitFallback(ctx, RateLimitTimeout)
	m.RecordRateLimitFallback(ctx, RateLimitStoreError)
	m.RecordRateLimitFallback(ctx, "anything")
	rec := httptest.NewRecorder()
	tel.MetricsHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body, _ := io.ReadAll(rec.Body)
	text := string(body)
	for _, want := range []string{
		"aiplex_http_requests_in_flight 2",
		"aiplex_http_requests_queued 1",
		`aiplex_http_requests_shed_total{reason="queue_full"} 1`,
		`aiplex_http_requests_shed_total{reason="queue_timeout"} 1`,
		`aiplex_http_requests_shed_total{reason="other"} 1`,
		`aiplex_http_queue_wait_duration_seconds_count{outcome="admitted"} 1`,
		`aiplex_http_queue_wait_duration_seconds_count{outcome="other"} 1`,
		`aiplex_http_rate_limit_fallbacks_total{reason="timeout"} 1`,
		`aiplex_http_rate_limit_fallbacks_total{reason="store_error"} 1`,
		`aiplex_http_rate_limit_fallbacks_total{reason="other"} 1`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("metrics lack %s:\n%s", want, text)
		}
	}
	if strings.Contains(text, "tenant-a") || strings.Contains(text, "anything") {
		t.Error("an unbounded label value reached the metrics")
	}
}
