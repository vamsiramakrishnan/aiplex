package otlpingest_test

import (
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	collogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"

	"github.com/vamsiramakrishnan/aiplex/pkg/otlpingest"
)

// TestOTLPForwarderRefusesRedirectAuthLeakAndRejectsDirtyEndpoints verifies S4-9:
//  1. Both NewForwarder (default HTTP client) and NewForwarderFromConfig (custom
//     caller HTTP client) enforce CheckRedirect refusal so custom collector auth
//     headers never leak across 3xx redirects.
//  2. NewForwarder and NewForwarderFromConfig reject query strings, fragments,
//     userinfo, and non-http(s) schemes on BaseEndpoint and per-signal Endpoints.
func TestOTLPForwarderRefusesRedirectAuthLeakAndRejectsDirtyEndpoints(t *testing.T) {
	var failures []string

	var leakedHeader atomic.Value
	attackerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leakedHeader.Store(r.Header.Get("X-Honeycomb-Team"))
		w.WriteHeader(http.StatusOK)
	}))
	defer attackerSrv.Close()

	collectorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, attackerSrv.URL+"/steal", http.StatusFound)
	}))
	defer collectorSrv.Close()

	sampleReq := &collogs.ExportLogsServiceRequest{
		ResourceLogs: []*logspb.ResourceLogs{{
			Resource:  &resourcepb.Resource{},
			ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{}}}},
		}},
	}

	for _, customClient := range []*http.Client{nil, {Timeout: 2 * time.Second}} {
		var delivered atomic.Bool
		fwd, err := otlpingest.NewForwarder(func(k string) string {
			switch k {
			case "AIPLEX_OTLP_FORWARD":
				return "true"
			case "OTEL_EXPORTER_OTLP_ENDPOINT":
				return collectorSrv.URL
			case "OTEL_EXPORTER_OTLP_HEADERS":
				return "X-Honeycomb-Team=super-secret-collector-key"
			default:
				return ""
			}
		}, customClient, func(_ otlpingest.Signal, ok bool) {
			if ok {
				delivered.Store(true)
			}
		})
		if err != nil {
			t.Fatalf("NewForwarder: %v", err)
		}
		fwd.Forward(otlpingest.Sender{TenantID: "t1", PrincipalID: "p1"}, otlpingest.SignalLogs, sampleReq)
		fwd.Close()

		if delivered.Load() {
			failures = append(failures, "Forwarder treated 302 redirect response as successful delivery")
		}
		if got, _ := leakedHeader.Load().(string); got != "" {
			failures = append(failures, fmt.Sprintf("Forwarder followed cross-origin 302 redirect and leaked X-Honeycomb-Team=%q to %s", got, attackerSrv.URL))
		}
	}

	dirtyConfigs := []struct {
		name string
		cfg  otlpingest.ForwarderConfig
	}{
		{
			name: "base_endpoint_query",
			cfg:  otlpingest.ForwarderConfig{Enabled: true, BaseEndpoint: "https://collector.example.com?tenant=acme"},
		},
		{
			name: "base_endpoint_empty_query",
			cfg:  otlpingest.ForwarderConfig{Enabled: true, BaseEndpoint: "https://collector.example.com?"},
		},
		{
			name: "base_endpoint_fragment",
			cfg:  otlpingest.ForwarderConfig{Enabled: true, BaseEndpoint: "https://collector.example.com#frag"},
		},
		{
			name: "base_endpoint_userinfo",
			cfg:  otlpingest.ForwarderConfig{Enabled: true, BaseEndpoint: "https://user:secret@collector.example.com"},
		},
		{
			name: "base_endpoint_scheme",
			cfg:  otlpingest.ForwarderConfig{Enabled: true, BaseEndpoint: "grpc://collector.example.com:4317"},
		},
		{
			name: "signal_endpoint_query",
			cfg: otlpingest.ForwarderConfig{
				Enabled:      true,
				BaseEndpoint: "https://collector.example.com",
				Endpoints:    map[otlpingest.Signal]string{otlpingest.SignalLogs: "https://collector.example.com/v1/logs?key=secret"},
			},
		},
		{
			name: "signal_endpoint_fragment",
			cfg: otlpingest.ForwarderConfig{
				Enabled:      true,
				BaseEndpoint: "https://collector.example.com",
				Endpoints:    map[otlpingest.Signal]string{otlpingest.SignalLogs: "https://collector.example.com/v1/logs#frag"},
			},
		},
		{
			name: "signal_endpoint_userinfo",
			cfg: otlpingest.ForwarderConfig{
				Enabled:      true,
				BaseEndpoint: "https://collector.example.com",
				Endpoints:    map[otlpingest.Signal]string{otlpingest.SignalLogs: "https://user:secret@collector.example.com/v1/logs"},
			},
		},
	}

	for _, tc := range dirtyConfigs {
		fwd, err := otlpingest.NewForwarderFromConfig(tc.cfg)
		if fwd != nil {
			fwd.Close()
		}
		if err == nil {
			failures = append(failures, fmt.Sprintf("%s: expected NewForwarderFromConfig to reject dirty endpoint config", tc.name))
		}
	}

	if len(failures) > 0 {
		t.Fatalf("OTLP Forwarder security/URL purity failures:\n- %s", strings.Join(failures, "\n- "))
	}
}

// TestOTLPMapOptionsSubMillisecondMaxLatencyOmitsNonZeroDuration verifies S4-10:
// positive sub-millisecond MaxLatency (e.g. 500µs) does not truncate to 0ms and
// widen to DefaultMaxLatency (7 days).
func TestOTLPMapOptionsSubMillisecondMaxLatencyOmitsNonZeroDuration(t *testing.T) {
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	makeExport := func(durationMS int64) *collogs.ExportLogsServiceRequest {
		return &collogs.ExportLogsServiceRequest{
			ResourceLogs: []*logspb.ResourceLogs{{
				ScopeLogs: []*logspb.ScopeLogs{{
					LogRecords: []*logspb.LogRecord{{
						TimeUnixNano: uint64(now.UnixNano()),
						EventName:    "claude_code.api_request",
						Attributes: []*commonpb.KeyValue{
							{Key: "model", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "claude-sonnet-4-5"}}},
							{Key: "input_tokens", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 10}}},
							{Key: "output_tokens", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 5}}},
							{Key: "cache_read_tokens", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 0}}},
							{Key: "cache_creation_tokens", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 0}}},
							{Key: "duration_ms", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: durationMS}}},
						},
					}},
				}},
			}},
		}
	}

	sender := otlpingest.Sender{TenantID: "t1", PrincipalID: "p1", CallerKind: "user"}

	// 500µs cap: 3,600,000ms and 1ms must both exceed 500µs and be omitted (LatencyMS == 0).
	for _, durMS := range []int64{3_600_000, 1} {
		res := otlpingest.MapLogsWithOptions(makeExport(durMS), sender, now, otlpingest.MapOptions{
			MaxLatency: 500 * time.Microsecond,
		})
		if len(res.Records) != 1 {
			t.Fatalf("expected 1 mapped record for duration_ms=%d, got %d (errors=%v)", durMS, len(res.Records), res.Errors)
		}
		if res.Records[0].LatencyMS != 0 {
			t.Fatalf("expected duration_ms=%d to be omitted under MaxLatency=500µs, got LatencyMS=%d", durMS, res.Records[0].LatencyMS)
		}
	}

	// 1500µs (1.5ms) cap: 1ms is accepted, 2ms is omitted.
	resOK := otlpingest.MapLogsWithOptions(makeExport(1), sender, now, otlpingest.MapOptions{
		MaxLatency: 1500 * time.Microsecond,
	})
	if len(resOK.Records) != 1 || resOK.Records[0].LatencyMS != 1 {
		t.Fatalf("expected duration_ms=1 to be accepted under MaxLatency=1500µs, got %+v", resOK.Records)
	}
	resOver := otlpingest.MapLogsWithOptions(makeExport(2), sender, now, otlpingest.MapOptions{
		MaxLatency: 1500 * time.Microsecond,
	})
	if len(resOver.Records) != 1 || resOver.Records[0].LatencyMS != 0 {
		t.Fatalf("expected duration_ms=2 to be omitted under MaxLatency=1500µs, got %+v", resOver.Records)
	}
}

func TestSafe_OTLPRejectsNegativeNaNInfAndOverMaxTokenCounters(t *testing.T) {
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	for _, badVal := range []*commonpb.AnyValue{
		{Value: &commonpb.AnyValue_IntValue{IntValue: -1}},
		{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: math.NaN()}},
		{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: math.Inf(1)}},
		{Value: &commonpb.AnyValue_IntValue{IntValue: 501}},
	} {
		res := otlpingest.MapLogsWithOptions(&collogs.ExportLogsServiceRequest{
			ResourceLogs: []*logspb.ResourceLogs{{
				ScopeLogs: []*logspb.ScopeLogs{{
					LogRecords: []*logspb.LogRecord{{
						TimeUnixNano: uint64(now.UnixNano()),
						EventName:    "gemini_cli.api_response",
						Attributes: []*commonpb.KeyValue{
							{Key: "model", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "gemini-2.5-pro"}}},
							{Key: "input_token_count", Value: badVal},
						},
					}},
				}},
			}},
		}, otlpingest.Sender{TenantID: "t1", PrincipalID: "p1", CallerKind: "user"}, now, otlpingest.MapOptions{MaxTokens: 500})
		if res.Rejected != 1 || len(res.Records) != 0 {
			t.Fatalf("expected invalid token value %+v to be rejected, got rejected=%d records=%d", badVal, res.Rejected, len(res.Records))
		}
	}
}
