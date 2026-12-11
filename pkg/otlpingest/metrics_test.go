package otlpingest_test

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	colmetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"

	"github.com/vamsiramakrishnan/aiplex/pkg/otlpingest"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestMapMetricsAllowlistsOnlyDeltaCodexSkillInjected(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	sender := otlpingest.Sender{TenantID: "tenant-a", PrincipalID: "p-alice", CallerKind: "user"}
	startNano := uint64(now.Add(-5 * time.Second).UnixNano())
	endNano := uint64(now.UnixNano())
	traceBytes := []byte{0x0a, 0xf7, 0x65, 0x19, 0x16, 0xcd, 0x43, 0xdd, 0x84, 0x48, 0xeb, 0x21, 0x1c, 0x80, 0x31, 0x9c}
	spanBytes := []byte{0xb7, 0xad, 0x6b, 0x71, 0x69, 0x20, 0x33, 0x31}

	req := &colmetrics.ExportMetricsServiceRequest{
		ResourceMetrics: []*metricspb.ResourceMetrics{{
			Resource: &resourcepb.Resource{
				Attributes: []*commonpb.KeyValue{kvStr("service.name", "codex"), kvStr("service.version", "0.151.0")},
			},
			ScopeMetrics: []*metricspb.ScopeMetrics{{
				Metrics: []*metricspb.Metric{
					{
						Name: "codex.turn.token_usage", // LLM token metric MUST stay unrecorded!
						Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{
							AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA,
							IsMonotonic:            true,
							DataPoints: []*metricspb.NumberDataPoint{{
								TimeUnixNano: endNano,
								Value:        &metricspb.NumberDataPoint_AsInt{AsInt: 2000},
							}},
						}},
					},
					{
						Name: "codex.skill.injected", // Cumulative MUST stay unrecorded (prevent double count)
						Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{
							AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE,
							IsMonotonic:            true,
							DataPoints: []*metricspb.NumberDataPoint{{
								TimeUnixNano: endNano,
								Value:        &metricspb.NumberDataPoint_AsInt{AsInt: 5},
								Attributes:   []*commonpb.KeyValue{kvStr("skill", "pstack"), kvStr("invoke_type", "explicit")},
							}},
						}},
					},
					{
						Name: "codex.skill.injected", // Delta MUST be mapped with fail-closed validation on bad points
						Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{
							AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA,
							IsMonotonic:            true,
							DataPoints: []*metricspb.NumberDataPoint{
								{
									StartTimeUnixNano: startNano,
									TimeUnixNano:      endNano,
									Value:             &metricspb.NumberDataPoint_AsInt{AsInt: 2},
									Attributes:        []*commonpb.KeyValue{kvStr("skill", "pstack"), kvStr("invoke_type", "implicit"), kvStr("status", "ok")},
									Exemplars:         []*metricspb.Exemplar{{TraceId: traceBytes, SpanId: spanBytes}},
								},
								{
									StartTimeUnixNano: startNano,
									TimeUnixNano:      endNano,
									Value:             &metricspb.NumberDataPoint_AsDouble{AsDouble: 0},
									Attributes:        []*commonpb.KeyValue{kvStr("skill", "unused-zero"), kvStr("invoke_type", "explicit")},
								},
								{
									TimeUnixNano: endNano,
									Value:        &metricspb.NumberDataPoint_AsDouble{AsDouble: math.NaN()},
									Attributes:   []*commonpb.KeyValue{kvStr("skill", "bad-nan")},
								},
								{
									TimeUnixNano: endNano,
									Value:        &metricspb.NumberDataPoint_AsInt{AsInt: -1},
									Attributes:   []*commonpb.KeyValue{kvStr("skill", "bad-neg")},
								},
								{
									TimeUnixNano: endNano,
									Value:        &metricspb.NumberDataPoint_AsInt{AsInt: 1},
									Attributes:   []*commonpb.KeyValue{kvStr("skill", "dup"), kvStr("skill", "dup")},
								},
							},
						}},
					},
				},
			}},
		}},
	}

	if got := otlpingest.CountMetricDataPoints(req); got != 7 {
		t.Fatalf("CountMetricDataPoints = %d, want 7", got)
	}

	res := otlpingest.MapMetrics(req, sender, now, usageledger.DefaultRetention)
	if len(res.Records) != 1 || res.Rejected != 3 || res.Unmapped != 3 {
		t.Fatalf("records=%d rejected=%d unmapped=%d errors=%v", len(res.Records), res.Rejected, res.Unmapped, res.Errors)
	}
	r := res.Records[0]
	if r.Plane != usageledger.PlaneSkills || r.Source != usageledger.SourceReported || r.Operation != "codex.skill.injected" ||
		r.SkillName != "pstack" || r.Requests != 2 || r.Harness != otlpingest.HarnessCodex || r.HarnessVersion != "0.151.0" ||
		r.TraceID != "0af7651916cd43dd8448eb211c80319c" || r.SpanID != "b7ad6b7169203331" {
		t.Fatalf("mapped metric record mismatch: %+v", r)
	}
	if r.ReportedAttributes["skill_event"] != "injected" || r.ReportedAttributes["trigger"] != "proactive" || r.ReportedAttributes["invoke_type"] != "implicit" {
		t.Fatalf("reported attrs mismatch: %+v", r.ReportedAttributes)
	}
	if res.Forward == nil || len(res.Forward.ResourceMetrics[0].ScopeMetrics[0].Metrics) != 3 {
		t.Fatalf("expected unmapped/cumulative/zero metrics to stay forwardable: %+v", res.Forward)
	}
}

func TestMapMetricsProductivityMetricsAndMetadataOnly(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	sender := otlpingest.Sender{TenantID: "tenant-a", PrincipalID: "p-alice", CallerKind: "user"}
	startNano := uint64(now.Add(-5 * time.Second).UnixNano())
	endNano := uint64(now.UnixNano())
	deltaSum := func(name string, dps ...*metricspb.NumberDataPoint) *metricspb.Metric {
		return &metricspb.Metric{
			Name: name,
			Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{
				AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA,
				IsMonotonic:            true,
				DataPoints:             dps,
			}},
		}
	}

	req := &colmetrics.ExportMetricsServiceRequest{
		ResourceMetrics: []*metricspb.ResourceMetrics{{
			Resource: &resourcepb.Resource{
				Attributes: []*commonpb.KeyValue{kvStr("service.name", "aiplex"), kvStr("service.version", "0.6.0")},
			},
			ScopeMetrics: []*metricspb.ScopeMetrics{{
				Metrics: []*metricspb.Metric{
					deltaSum("aiplex.tool.accepted", &metricspb.NumberDataPoint{
						StartTimeUnixNano: startNano,
						TimeUnixNano:      endNano,
						Value:             &metricspb.NumberDataPoint_AsInt{AsInt: 3},
						Attributes: []*commonpb.KeyValue{
							kvStr("model_id", "gemini-2.5-pro"),
							kvStr("workflow_loop", "inner_loop"),
							kvStr("pr_correlation_id", "org/repo#101"),
							kvStr("pr_state", "open"),
							kvStr("prompt", "SECRET_PROMPT_TEXT"),
							kvStr("code", "SECRET_CODE_BODY"),
							kvStr("diff", "SECRET_DIFF_PATCH"),
						},
					}),
					deltaSum("aiplex.tool.modified", &metricspb.NumberDataPoint{
						StartTimeUnixNano: startNano,
						TimeUnixNano:      endNano,
						Value:             &metricspb.NumberDataPoint_AsInt{AsInt: 1},
						Attributes: []*commonpb.KeyValue{
							kvStr("model_id", "gemini-2.5-pro"),
							kvStr("workflow_loop", "unallowlisted_loop"),
						},
					}),
					deltaSum("aiplex.tool.rejected", &metricspb.NumberDataPoint{
						StartTimeUnixNano: startNano,
						TimeUnixNano:      endNano,
						Value:             &metricspb.NumberDataPoint_AsInt{AsInt: 1},
						Attributes: []*commonpb.KeyValue{
							kvStr("workflow_loop", "outer_loop"),
						},
					}),
					deltaSum("aiplex.pr.correlated",
						&metricspb.NumberDataPoint{
							StartTimeUnixNano: startNano,
							TimeUnixNano:      endNano,
							Value:             &metricspb.NumberDataPoint_AsInt{AsInt: 1},
							Attributes: []*commonpb.KeyValue{
								kvStr("pr_correlation_id", "org/repo#101"),
								kvStr("pr_state", "merged"),
								kvStr("workflow_loop", "outer_loop"),
							},
						},
						&metricspb.NumberDataPoint{
							StartTimeUnixNano: startNano,
							TimeUnixNano:      endNano,
							Value:             &metricspb.NumberDataPoint_AsInt{AsInt: 1},
							Attributes:        []*commonpb.KeyValue{kvStr("pr_state", "open")}, // missing pr_correlation_id -> rejected
						},
					),
					{
						Name: "aiplex.tool.accepted", // Cumulative must NOT be recorded
						Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{
							AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE,
							IsMonotonic:            true,
							DataPoints: []*metricspb.NumberDataPoint{{
								TimeUnixNano: endNano,
								Value:        &metricspb.NumberDataPoint_AsInt{AsInt: 99},
							}},
						}},
					},
				},
			}},
		}},
	}

	res := otlpingest.MapMetrics(req, sender, now, usageledger.DefaultRetention)
	if len(res.Records) != 4 || res.Rejected != 1 || res.Unmapped != 1 {
		t.Fatalf("records=%d rejected=%d unmapped=%d errors=%v", len(res.Records), res.Rejected, res.Unmapped, res.Errors)
	}

	// Verify metadata-only guarantees and allowlisted workflow_loop/pr_state.
	for _, r := range res.Records {
		raw, _ := json.Marshal(r)
		if strings.Contains(string(raw), "SECRET_") || strings.Contains(string(raw), "unallowlisted_loop") {
			t.Fatalf("sensitive or unallowlisted attribute leaked into record: %s", raw)
		}
		if r.Cost.Basis != usageledger.BasisUnknown || r.GrossCostUSD != "" || r.NetCostUSD != "" {
			t.Fatalf("expected unknown cost on OTLP metric record: %+v", r)
		}
	}

	acc := res.Records[0]
	if acc.WorkflowLoop != usageledger.WorkflowLoopInner || acc.ModelID != "gemini-2.5-pro" ||
		acc.Productivity == nil || acc.Productivity.ToolCallsAccepted == nil || *acc.Productivity.ToolCallsAccepted != 3 ||
		acc.Productivity.PRCorrelationID != "org/repo#101" || acc.Productivity.PRState != usageledger.PRStateOpen {
		t.Fatalf("accepted record mismatch: %+v", acc)
	}
	if res.Records[1].WorkflowLoop != "" {
		t.Fatalf("unallowlisted workflow_loop should be omitted, got %q", res.Records[1].WorkflowLoop)
	}

	// Deterministic ID deduplication: re-mapping yields identical IDs and store rejects duplicates.
	res2 := otlpingest.MapMetrics(req, sender, now, usageledger.DefaultRetention)
	if len(res2.Records) != 4 || res2.Records[0].ID != acc.ID {
		t.Fatalf("expected deterministic ID across retries: %q vs %q", res2.Records[0].ID, acc.ID)
	}

	store := usageledger.NewMemoryStore(usageledger.WithClock(func() time.Time { return now }))
	ctx := context.Background()
	for _, r := range res.Records {
		if err := store.Append(ctx, r); err != nil {
			t.Fatalf("append %s: %v", r.Operation, err)
		}
	}
	if err := store.Append(ctx, res2.Records[0]); err != usageledger.ErrConflict {
		t.Fatalf("duplicate OTLP metric record must conflict, got %v", err)
	}

	sum, err := usageledger.Summarize(ctx, store, sender.TenantID, usageledger.SummaryQuery{
		Filter: usageledger.Filter{Source: usageledger.SourceReported},
	})
	if err != nil || len(sum.Groups) != 1 || sum.Groups[0].Productivity == nil {
		t.Fatalf("summary mismatch: %+v err=%v", sum, err)
	}
	prod := sum.Groups[0].Productivity
	if prod.ToolCallsAccepted != 3 || prod.ToolCallsModified != 1 || prod.ToolCallsRejected != 1 || prod.PRCorrelatedEvents != 2 {
		t.Fatalf("productivity totals mismatch: %+v", prod)
	}
	if prod.ToolAcceptanceRate == nil || math.Abs(*prod.ToolAcceptanceRate-0.6) > 1e-9 {
		t.Fatalf("expected acceptance rate 0.6 (3/5), got %v", prod.ToolAcceptanceRate)
	}
}
