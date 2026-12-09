package otlpingest

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	collogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	colmetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func kvStr(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
}

func kvInt(k string, v int64) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: v}}}
}

func TestOTLPIngestRegressions(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	sender := Sender{TenantID: "t1", PrincipalID: "alice"}

	t.Run("forward_concurrent_with_close_never_panics", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		fwd, err := NewForwarderFromConfig(ForwarderConfig{
			Enabled:      true,
			BaseEndpoint: srv.URL,
			QueueSize:    64,
		})
		if err != nil {
			t.Fatal(err)
		}

		msg := &collogs.ExportLogsServiceRequest{}
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := 0; j < 200; j++ {
					_ = fwd.Forward(sender, SignalLogs, msg)
				}
			}()
		}
		fwd.Close()
		wg.Wait()
	})

	t.Run("request_id_propagates_to_ledger_record", func(t *testing.T) {
		req := &collogs.ExportLogsServiceRequest{
			ResourceLogs: []*logspb.ResourceLogs{{
				ScopeLogs: []*logspb.ScopeLogs{{
					LogRecords: []*logspb.LogRecord{{
						EventName:    "claude_code.api_request",
						TimeUnixNano: uint64(now.UnixNano()),
						Attributes: []*commonpb.KeyValue{
							kvStr("model", "claude-sonnet-4-6"),
							kvStr("request_id", "req_upstream_123"),
							kvInt("input_tokens", 10),
							kvInt("output_tokens", 5),
							kvInt("cache_read_tokens", 0),
							kvInt("cache_creation_tokens", 0),
						},
					}},
				}},
			}},
		}
		res := MapLogsWithOptions(req, sender, now, MapOptions{})
		if len(res.Records) != 1 || res.Records[0].RequestID != "req_upstream_123" {
			t.Fatalf("Records = %+v, want RequestID=req_upstream_123", res.Records)
		}
	})

	t.Run("gemini_cli_tool_token_count_and_429_rate_limited", func(t *testing.T) {
		req := &collogs.ExportLogsServiceRequest{
			ResourceLogs: []*logspb.ResourceLogs{{
				ScopeLogs: []*logspb.ScopeLogs{{
					LogRecords: []*logspb.LogRecord{{
						EventName:    "gemini_cli.api_response",
						TimeUnixNano: uint64(now.UnixNano()),
						Attributes: []*commonpb.KeyValue{
							kvStr("model", "gemini-2.5-pro"),
							kvInt("status_code", 429),
							kvInt("input_token_count", 100),
							kvInt("output_token_count", 20),
							kvInt("tool_token_count", 17),
						},
					}},
				}},
			}},
		}
		res := MapLogsWithOptions(req, sender, now, MapOptions{})
		if len(res.Records) != 1 {
			t.Fatalf("Records = %+v, errs=%v", res.Records, res.Errors)
		}
		r := res.Records[0]
		if r.Status != usageledger.StatusError || r.ErrorClass != "rate_limited" {
			t.Fatalf("status/errClass = (%q, %q), want (error, rate_limited)", r.Status, r.ErrorClass)
		}
		if r.Usage == nil || r.Usage.ToolUsePromptTokens == nil || *r.Usage.ToolUsePromptTokens != 17 {
			t.Fatalf("ToolUsePromptTokens = %v, want 17", r.Usage)
		}
	})

	t.Run("dotted_and_underscore_cache_and_reasoning_keys_accepted", func(t *testing.T) {
		req := &collogs.ExportLogsServiceRequest{
			ResourceLogs: []*logspb.ResourceLogs{{
				ScopeLogs: []*logspb.ScopeLogs{{
					LogRecords: []*logspb.LogRecord{
						{
							EventName:    "claude_code.api_request",
							TimeUnixNano: uint64(now.UnixNano()),
							Attributes: []*commonpb.KeyValue{
								kvStr("model", "claude-sonnet-4-6"),
								kvInt("input_tokens", 10),
								kvInt("output_tokens", 5),
								kvInt("gen_ai.usage.cache_read.input_tokens", 4),
								kvInt("cache_creation_input_tokens", 6),
							},
						},
						{
							EventName:    "aiplex.skill_invocation",
							TimeUnixNano: uint64(now.UnixNano()),
							Attributes: []*commonpb.KeyValue{
								kvStr("skill.name", "go-test"),
								kvInt("input_tokens", 30),
								kvInt("output_tokens", 10),
								kvInt("gen_ai.usage.cache_read_input_tokens", 12),
								kvInt("gen_ai.usage.cache_creation_input_tokens", 3),
								kvInt("gen_ai.usage.reasoning_tokens", 7),
							},
						},
					},
				}},
			}},
		}
		res := MapLogsWithOptions(req, sender, now, MapOptions{})
		if len(res.Records) != 2 {
			t.Fatalf("Records = %d, errs=%v", len(res.Records), res.Errors)
		}
		r0, r1 := res.Records[0], res.Records[1]
		if r0.Usage == nil || r0.Usage.CacheReadTokens == nil || *r0.Usage.CacheReadTokens != 4 || r0.Usage.CacheWriteTokens == nil || *r0.Usage.CacheWriteTokens != 6 {
			t.Fatalf("claude dotted/underscore cache usage = %+v", r0.Usage)
		}
		if r1.Usage == nil || r1.Usage.CacheReadTokens == nil || *r1.Usage.CacheReadTokens != 12 || r1.Usage.CacheWriteTokens == nil || *r1.Usage.CacheWriteTokens != 3 || r1.Usage.ReasoningTokens == nil || *r1.Usage.ReasoningTokens != 7 {
			t.Fatalf("skill invocation underscore cache/reasoning usage = %+v", r1.Usage)
		}
	})

	t.Run("map_metrics_allows_multiple_exemplars_with_same_trace_id", func(t *testing.T) {
		traceBytes := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
		otherTraceBytes := []byte{16, 15, 14, 13, 12, 11, 10, 9, 8, 7, 6, 5, 4, 3, 2, 1}
		spanA := []byte{1, 1, 1, 1, 1, 1, 1, 1}
		spanB := []byte{2, 2, 2, 2, 2, 2, 2, 2}

		req := &colmetrics.ExportMetricsServiceRequest{
			ResourceMetrics: []*metricspb.ResourceMetrics{{
				Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{kvStr("service.name", "codex")}},
				ScopeMetrics: []*metricspb.ScopeMetrics{{
					Metrics: []*metricspb.Metric{
						{
							Name: metricCodexSkillInjected,
							Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{
								AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA,
								IsMonotonic:            true,
								DataPoints: []*metricspb.NumberDataPoint{{
									StartTimeUnixNano: uint64(now.Add(-time.Second).UnixNano()),
									TimeUnixNano:      uint64(now.UnixNano()),
									Value:             &metricspb.NumberDataPoint_AsInt{AsInt: 1},
									Attributes:        []*commonpb.KeyValue{kvStr("skill", "lint"), kvStr("status", "ok")},
									Exemplars: []*metricspb.Exemplar{
										{TraceId: traceBytes, SpanId: spanA},
										{TraceId: traceBytes, SpanId: spanB},
									},
								}},
							}},
						},
						{
							Name: metricCodexSkillInjected,
							Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{
								AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA,
								IsMonotonic:            true,
								DataPoints: []*metricspb.NumberDataPoint{{
									StartTimeUnixNano: uint64(now.Add(-time.Second).UnixNano()),
									TimeUnixNano:      uint64(now.UnixNano()),
									Value:             &metricspb.NumberDataPoint_AsInt{AsInt: 1},
									Attributes:        []*commonpb.KeyValue{kvStr("skill", "lint-2"), kvStr("status", "ok")},
									Exemplars: []*metricspb.Exemplar{
										{TraceId: traceBytes, SpanId: spanA},
										{TraceId: otherTraceBytes, SpanId: spanB},
									},
								}},
							}},
						},
					},
				}},
			}},
		}
		res := MapMetrics(req, sender, now, 0)
		if len(res.Records) != 2 {
			t.Fatalf("metric records = %d, errs=%v", len(res.Records), res.Errors)
		}
		if res.Records[0].TraceID != "0102030405060708090a0b0c0d0e0f10" {
			t.Fatalf("shared traceID = %q, want 0102030405060708090a0b0c0d0e0f10", res.Records[0].TraceID)
		}
		if res.Records[1].TraceID != "" {
			t.Fatalf("conflicting traceIDs should stay empty, got %q", res.Records[1].TraceID)
		}
	})

	t.Run("custom_event_plane_selection_and_validation", func(t *testing.T) {
		req := &collogs.ExportLogsServiceRequest{
			ResourceLogs: []*logspb.ResourceLogs{{
				ScopeLogs: []*logspb.ScopeLogs{{
					LogRecords: []*logspb.LogRecord{
						{
							EventName:    "myagent.tool_call",
							TimeUnixNano: uint64(now.UnixNano()),
							Attributes: []*commonpb.KeyValue{
								kvStr("tool_name", "search_docs"),
								kvStr("request_id", "req-mcp-1"),
							},
						},
						{
							EventName:    "myagent.bad_plane",
							TimeUnixNano: uint64(now.UnixNano()),
						},
					},
				}},
			}},
		}
		res := MapLogsWithOptions(req, sender, now, MapOptions{
			ExtraEventMappings: map[string]EventSpec{
				"myagent.tool_call": {
					Plane: usageledger.PlaneMCP,
				},
				"myagent.bad_plane": {
					Plane: "bogusplane",
				},
			},
		})
		if len(res.Records) != 1 || res.Rejected != 1 {
			t.Fatalf("records=%d rejected=%d errs=%v", len(res.Records), res.Rejected, res.Errors)
		}
		if res.Records[0].Plane != usageledger.PlaneMCP || res.Records[0].ToolName != "search_docs" || res.Records[0].RequestID != "req-mcp-1" {
			t.Fatalf("custom MCP record = %+v", res.Records[0])
		}
	})
}
