package otlpingest_test

import (
	"math"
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
