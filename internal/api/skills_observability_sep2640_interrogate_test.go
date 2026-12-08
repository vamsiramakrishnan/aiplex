package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	colmetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	"google.golang.org/protobuf/proto"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/marketplace"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/skillsplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
	"github.com/vamsiramakrishnan/aiplex/pkg/trust"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func buildInterrogateOTLPLogPayload(traceID, spanID string, events []map[string]any) []byte {
	logRecords := make([]map[string]any, 0, len(events))
	for _, ev := range events {
		attrs := make([]map[string]any, 0, len(ev))
		for k, v := range ev {
			var val map[string]any
			switch tv := v.(type) {
			case string:
				val = map[string]any{"stringValue": tv}
			case int:
				val = map[string]any{"intValue": fmt.Sprintf("%d", tv)}
			case int64:
				val = map[string]any{"intValue": fmt.Sprintf("%d", tv)}
			case float64:
				val = map[string]any{"doubleValue": tv}
			case bool:
				val = map[string]any{"boolValue": tv}
			default:
				val = map[string]any{"stringValue": fmt.Sprint(tv)}
			}
			attrs = append(attrs, map[string]any{"key": k, "value": val})
		}
		logRecords = append(logRecords, map[string]any{
			"timeUnixNano": fmt.Sprintf("%d", time.Date(2026, 11, 10, 12, 0, 45, 0, time.UTC).UnixNano()),
			"traceId":      traceID,
			"spanId":       spanID,
			"body":         map[string]any{"stringValue": fmt.Sprint(ev["event.name"])},
			"attributes":   attrs,
		})
	}
	payload, _ := json.Marshal(map[string]any{
		"resourceLogs": []map[string]any{{
			"resource": map[string]any{
				"attributes": []map[string]any{
					{"key": "service.name", "value": map[string]any{"stringValue": "claude-code"}},
					{"key": "service.version", "value": map[string]any{"stringValue": "2.1.322"}},
				},
			},
			"scopeLogs": []map[string]any{{
				"scope":      map[string]any{"name": "com.anthropic.claude_code.events"},
				"logRecords": logRecords,
			}},
		}},
	})
	return payload
}

func TestInterrogate_CrossPlaneTraceCollisionAndCorroboration(t *testing.T) {
	ctx := context.Background()
	o := newOTLPHarness(t)
	baseTime := time.Date(2026, 11, 10, 12, 0, 30, 0, time.UTC)
	traceHex := strings.Repeat("a1", 16)
	callerSpan := strings.Repeat("c3", 8)
	eventSpan := strings.Repeat("e5", 8)

	// Authoritative managed PlaneLLM exchange sharing traceparent with harness events.
	if err := o.store.Append(ctx, usageledger.Record{
		ID:           "mgr_llm_cross_plane",
		TenantID:     "tenant",
		StartedAt:    baseTime,
		FinishedAt:   baseTime.Add(20 * time.Millisecond),
		LatencyMS:    20,
		LatencyKnown: true,
		Plane:        usageledger.PlaneLLM,
		Source:       usageledger.SourceManaged,
		PrincipalID:  "alice",
		ModelID:      "claude-sonnet-4-5",
		TraceID:      traceHex,
		SpanID:       strings.Repeat("b2", 8),
		CallerSpanID: callerSpan,
		Status:       usageledger.StatusOK,
		Requests:     1,
		Usage: &usageledger.Usage{
			InputTokens:     usageledger.Int64(1000),
			OutputTokens:    usageledger.Int64(250),
			CacheReadTokens: usageledger.Int64(600),
			TotalTokens:     usageledger.Int64(1250),
		},
		Cost: usageledger.Cost{Basis: usageledger.BasisSettled, Currency: "USD", Amount: "5000", Scale: 6},
	}); err != nil {
		t.Fatal(err)
	}

	// Harness sends BOTH claude_code.skill_activated and claude_code.api_request on the SAME traceHex.
	body := buildInterrogateOTLPLogPayload(traceHex, eventSpan, []map[string]any{
		{
			"event.name":     "claude_code.skill_activated",
			"skill_name":     "pstack",
			"trigger":        "explicit",
			"session.id":     "sess-cross",
			"event.sequence": 1,
		},
		{
			"event.name":            "claude_code.api_request",
			"model":                 "claude-sonnet-4-5",
			"input_tokens":          400,
			"cache_read_tokens":     600,
			"cache_creation_tokens": 0,
			"output_tokens":         250,
			"session.id":            "sess-cross",
			"event.sequence":        2,
			"cost_usd_micros":       5000,
			"duration_ms":           20,
		},
	})
	w := o.post(t, o.h.Logs, "application/json", body, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("OTLP logs failed: %d %s", w.Code, w.Body.String())
	}

	// Plane-scoped correlation: reported PlaneLLM deduplicates against managed PlaneLLM via trace fallback,
	// while reported PlaneSkills stays preserved in PlaneSkills!
	summary, err := usageledger.Summarize(ctx, o.store, "tenant", usageledger.SummaryQuery{
		Filter:  usageledger.Filter{Since: baseTime.Add(-time.Hour), Until: baseTime.Add(time.Hour)},
		GroupBy: []string{"plane"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if summary.ExcludedCorrelatedReported != 1 {
		t.Fatalf("expected 1 excluded correlated reported PlaneLLM record (never PlaneSkills), got %d (%+v)", summary.ExcludedCorrelatedReported, summary.Groups)
	}
	foundSkillsGroup := false
	for _, g := range summary.Groups {
		if g.Key["plane"] == usageledger.PlaneSkills && g.Key["source"] == usageledger.SourceReported {
			foundSkillsGroup = true
			if g.Requests != 1 {
				t.Fatalf("PlaneSkills reported group dropped or wrong count: %+v", g)
			}
		}
	}
	if !foundSkillsGroup {
		t.Fatalf("PlaneSkills reported group missing after cross-plane Summarize: %+v", summary.Groups)
	}

	// Marketplace analytics corroborates pstack activation against managed PlaneLLM trace.
	ana := marketplace.NewAnalyticsService(o.store)
	rep, err := ana.Report(ctx, marketplace.AnalyticsQuery{
		TenantID:        "tenant",
		Plane:           marketplace.PlaneSkill,
		Since:           baseTime.Add(-time.Hour),
		Until:           baseTime.Add(time.Hour),
		IncludeReported: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Rows) != 1 || rep.Rows[0].ResourceID != "pstack" || rep.Rows[0].Activations == nil {
		t.Fatalf("unexpected skill analytics rows: %+v", rep.Rows)
	}
	pa := rep.Rows[0].Activations
	if pa.CorroboratedActivations != 1 || pa.CorroboratedTraces != 1 || pa.ManagedLLMRecords != 1 || pa.TriggerExplicit != 1 || pa.ManagedTokens["input_tokens"] != 1000 {
		t.Fatalf("corroboration mismatch: %+v", pa)
	}
}

func TestInterrogate_SpoofedAndServerOnlyTraceNeverCorroboratesOrPromotesTrust(t *testing.T) {
	ctx := context.Background()
	o := newOTLPHarness(t)
	resStore := resources.NewMemoryStore()
	trustSvc := trust.NewService(o.store, resStore)
	baseTime := time.Date(2026, 11, 10, 12, 0, 30, 0, time.UTC)

	bobTrace := strings.Repeat("d4", 16)
	srvTrace := strings.Repeat("f6", 16)
	callerSpan := strings.Repeat("c3", 8)

	// 1. Bob's trace (alice tries to spoof Bob's TraceID).
	if err := o.store.Append(ctx, usageledger.Record{
		ID: "bob_llm", TenantID: "tenant", StartedAt: baseTime, FinishedAt: baseTime.Add(time.Millisecond),
		Plane: usageledger.PlaneLLM, Source: usageledger.SourceManaged,
		PrincipalID: "bob", ModelID: "claude-sonnet-4-5", TraceID: bobTrace, SpanID: strings.Repeat("1", 16), CallerSpanID: callerSpan,
		Status: usageledger.StatusOK, Requests: 1, Cost: usageledger.Cost{Basis: usageledger.BasisSettled, Currency: "USD", Amount: "100", Scale: 6},
	}); err != nil {
		t.Fatal(err)
	}
	// 2. Alice's server-only trace (CallerSpanID == "", e.g., caller did not propagate traceparent).
	if err := o.store.Append(ctx, usageledger.Record{
		ID: "alice_srv_only", TenantID: "tenant", StartedAt: baseTime, FinishedAt: baseTime.Add(time.Millisecond),
		Plane: usageledger.PlaneLLM, Source: usageledger.SourceManaged,
		PrincipalID: "alice", ModelID: "claude-sonnet-4-5", TraceID: srvTrace, SpanID: strings.Repeat("2", 16), CallerSpanID: "",
		Status: usageledger.StatusOK, Requests: 1, Cost: usageledger.Cost{Basis: usageledger.BasisSettled, Currency: "USD", Amount: "100", Scale: 6},
	}); err != nil {
		t.Fatal(err)
	}

	// Alice reports activations referencing both Bob's trace and the server-only trace.
	for i, tid := range []string{bobTrace, srvTrace} {
		payload := buildInterrogateOTLPLogPayload(tid, strings.Repeat(fmt.Sprintf("%d", i+3), 16)[:16], []map[string]any{{
			"event.name":     "claude_code.skill_activated",
			"skill_name":     "spoofed-skill",
			"trigger":        "explicit",
			"session.id":     "sess-spoof",
			"event.sequence": i + 1,
		}})
		if w := o.post(t, o.h.Logs, "application/json", payload, nil); w.Code != http.StatusOK {
			t.Fatalf("post %d failed: %d %s", i, w.Code, w.Body.String())
		}
	}

	ana := marketplace.NewAnalyticsService(o.store)
	rep, err := ana.Report(ctx, marketplace.AnalyticsQuery{
		TenantID: "tenant", Plane: marketplace.PlaneSkill, Since: baseTime.Add(-time.Hour), Until: baseTime.Add(time.Hour), IncludeReported: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Rows) != 1 || rep.Rows[0].Activations == nil {
		t.Fatalf("expected 1 reported skill row, got %+v", rep.Rows)
	}
	pa := rep.Rows[0].Activations
	if pa.ReportedActivations != 2 || pa.CorroboratedActivations != 0 || pa.CorroboratedTraces != 0 || pa.ManagedLLMRecords != 0 || len(pa.ManagedCost) != 0 {
		t.Fatalf("spoofed or server-only trace leaked corroboration: %+v", pa)
	}

	sum, err := trustSvc.Evaluate(ctx, trust.Target{
		TenantID: "tenant", Plane: usageledger.PlaneSkills, ResourceID: "spoofed-skill", Owner: sharing.Owner{PrincipalID: "owner-other"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Tier != trust.TierUnverified || sum.DeduplicatedUses != 0 {
		t.Fatalf("reported/spoofed activation promoted earned trust: %+v", sum)
	}
}

func TestInterrogate_RepeatedActivationsInSingleTraceCountLLMCostOnce(t *testing.T) {
	ctx := context.Background()
	o := newOTLPHarness(t)
	baseTime := time.Date(2026, 11, 10, 12, 0, 30, 0, time.UTC)
	traceHex := strings.Repeat("e8", 16)
	callerSpan := strings.Repeat("c3", 8)

	if err := o.store.Append(ctx, usageledger.Record{
		ID: "llm_single_trace", TenantID: "tenant", StartedAt: baseTime, FinishedAt: baseTime.Add(10 * time.Millisecond),
		Plane: usageledger.PlaneLLM, Source: usageledger.SourceManaged,
		PrincipalID: "alice", ModelID: "claude-sonnet-4-5", TraceID: traceHex, SpanID: strings.Repeat("9", 16), CallerSpanID: callerSpan,
		Status: usageledger.StatusOK, Requests: 1,
		Usage: &usageledger.Usage{
			InputTokens: usageledger.Int64(1000), CacheReadTokens: usageledger.Int64(600),
			OutputTokens: usageledger.Int64(200), TotalTokens: usageledger.Int64(1200),
		},
		Cost: usageledger.Cost{Basis: usageledger.BasisSettled, Currency: "USD", Amount: "5000", Scale: 6},
	}); err != nil {
		t.Fatal(err)
	}

	triggers := []string{"explicit", "explicit", "proactive", "proactive", ""}
	events := make([]map[string]any, 0, len(triggers))
	for i, trig := range triggers {
		ev := map[string]any{
			"event.name":     "claude_code.skill_activated",
			"skill_name":     "pstack",
			"session.id":     "sess-5x",
			"event.sequence": i + 1,
		}
		if trig != "" {
			ev["trigger"] = trig
		}
		events = append(events, ev)
	}
	body := buildInterrogateOTLPLogPayload(traceHex, strings.Repeat("a", 16), events)
	if w := o.post(t, o.h.Logs, "application/json", body, nil); w.Code != http.StatusOK {
		t.Fatalf("OTLP logs failed: %d %s", w.Code, w.Body.String())
	}

	ana := marketplace.NewAnalyticsService(o.store)
	rep, err := ana.Report(ctx, marketplace.AnalyticsQuery{
		TenantID: "tenant", Plane: marketplace.PlaneSkill, Since: baseTime.Add(-time.Hour), Until: baseTime.Add(time.Hour), IncludeReported: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	pa := rep.Rows[0].Activations
	if pa.CorroboratedActivations != 5 || pa.CorroboratedTraces != 1 || pa.TriggerExplicit != 2 || pa.TriggerProactive != 2 || pa.TriggerUnknown != 1 ||
		pa.ManagedLLMRecords != 1 || pa.ManagedTokens["input_tokens"] != 1000 || len(pa.ManagedCost) != 1 || pa.ManagedCost[0].Amount != "5000" || pa.ManagedCost[0].Scale != 6 {
		t.Fatalf("5x activation inflated LLM attribution or miscounted triggers: %+v", pa)
	}
}

func TestInterrogate_OTLPMetricsAbuseFailClosedAndBoundaries(t *testing.T) {
	o := newOTLPHarness(t)
	nowNano := uint64(time.Date(2026, 11, 10, 12, 0, 30, 0, time.UTC).UnixNano())
	skillAttr := []*commonpb.KeyValue{{Key: "skill", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "pstack"}}}}

	postMetric := func(m *metricspb.Metric) int {
		raw, err := proto.Marshal(&colmetrics.ExportMetricsServiceRequest{
			ResourceMetrics: []*metricspb.ResourceMetrics{{
				ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{m}}},
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return o.post(t, o.h.Metrics, "application/x-protobuf", raw, nil).Code
	}

	// 1. Cumulative codex.skill.injected ignored (0 ledger records).
	code := postMetric(&metricspb.Metric{
		Name: "codex.skill.injected",
		Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{
			AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE,
			DataPoints: []*metricspb.NumberDataPoint{{
				TimeUnixNano: nowNano, Attributes: skillAttr, Value: &metricspb.NumberDataPoint_AsInt{AsInt: 3},
			}},
		}},
	})
	if code != http.StatusOK || len(o.records(t)) != 0 {
		t.Fatalf("cumulative codex.skill.injected got code=%d recs=%d", code, len(o.records(t)))
	}

	// 2. Delta LLM metric ignored (0 ledger records).
	code = postMetric(&metricspb.Metric{
		Name: "claude_code.token.usage",
		Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{
			AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA,
			DataPoints: []*metricspb.NumberDataPoint{{
				TimeUnixNano: nowNano, Value: &metricspb.NumberDataPoint_AsInt{AsInt: 999},
			}},
		}},
	})
	if code != http.StatusOK || len(o.records(t)) != 0 {
		t.Fatalf("LLM metric recorded unexpectedly: code=%d recs=%d", code, len(o.records(t)))
	}

	// 3. NaN, negative count, and duplicate attribute key rejected fail-closed (400, 0 records).
	badPoints := []*metricspb.NumberDataPoint{
		{TimeUnixNano: nowNano, Attributes: skillAttr, Value: &metricspb.NumberDataPoint_AsDouble{AsDouble: math.NaN()}},
		{TimeUnixNano: nowNano, Attributes: skillAttr, Value: &metricspb.NumberDataPoint_AsInt{AsInt: -1}},
		{TimeUnixNano: nowNano, Attributes: append(skillAttr, skillAttr...), Value: &metricspb.NumberDataPoint_AsInt{AsInt: 1}},
	}
	for i, dp := range badPoints {
		rawBad, _ := proto.Marshal(&colmetrics.ExportMetricsServiceRequest{
			ResourceMetrics: []*metricspb.ResourceMetrics{{
				ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{{
					Name: "codex.skill.injected",
					Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{
						AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA,
						DataPoints:             []*metricspb.NumberDataPoint{dp},
					}},
				}}}},
			}},
		})
		wBad := o.post(t, o.h.Metrics, "application/x-protobuf", rawBad, nil)
		var resp colmetrics.ExportMetricsServiceResponse
		if wBad.Code != http.StatusOK || proto.Unmarshal(wBad.Body.Bytes(), &resp) != nil || resp.GetPartialSuccess().GetRejectedDataPoints() != 1 || len(o.records(t)) != 0 {
			t.Fatalf("bad datapoint %d expected OTLP rejectedDataPoints=1 + 0 records, got code=%d resp=%+v recs=%d", i, wBad.Code, &resp, len(o.records(t)))
		}
	}

	// 4. Exceeding MaxRecords returns 413 PAYLOAD_TOO_LARGE + 0 records.
	o.h.MaxRecords = 2
	rawFlood, _ := proto.Marshal(&colmetrics.ExportMetricsServiceRequest{
		ResourceMetrics: []*metricspb.ResourceMetrics{{
			ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{{
				Name: "codex.skill.injected",
				Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{
					AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA,
					DataPoints: []*metricspb.NumberDataPoint{
						{TimeUnixNano: nowNano, Attributes: skillAttr, Value: &metricspb.NumberDataPoint_AsInt{AsInt: 1}},
						{TimeUnixNano: nowNano + 1, Attributes: skillAttr, Value: &metricspb.NumberDataPoint_AsInt{AsInt: 1}},
						{TimeUnixNano: nowNano + 2, Attributes: skillAttr, Value: &metricspb.NumberDataPoint_AsInt{AsInt: 1}},
					},
				}},
			}}}},
		}},
	})
	wFlood := o.post(t, o.h.Metrics, "application/x-protobuf", rawFlood, nil)
	if wFlood.Code != http.StatusRequestEntityTooLarge || !strings.Contains(wFlood.Body.String(), "smaller batches") || len(o.records(t)) != 0 {
		t.Fatalf("expected 413 smaller-batches refusal + 0 records, got %d body=%q recs=%d", wFlood.Code, wFlood.Body.String(), len(o.records(t)))
	}
}

func TestInterrogate_SEP2640PathTraversalAndURIConfusion(t *testing.T) {
	f := newAPFixture(t)
	_ = attachLedger(t, f.h)
	createTestSharedSkill(t, f, "alice", "safe-skill", "safe-skill", "Safe", sharing.VisibilityTenant, nil, []skillsplex.SkillFile{
		{Path: "SKILL.md", Content: "---\nname: safe-skill\ndescription: Safe\n---\n"},
	})

	badURIs := []string{
		"skill://safe-skill/../etc/passwd",
		"skill://safe-skill/%2e%2e/SKILL.md",
		"skill://safe-skill/refs%2fSKILL.md",
		"skill://safe-skill/refs%5cSKILL.md",
		"skill://safe-skill/SKILL.md?v=1",
		"skill://safe-skill/SKILL.md#frag",
		"skill://user@safe-skill/SKILL.md",
		"skill://safe-skill:80/SKILL.md",
		"skill://safe-skill/",
		"file:///etc/passwd",
	}
	for _, uri := range badURIs {
		wRead := mcpPost(f, "/ap/ide/mcp", fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":%q}}`, uri))
		if errObj, _ := decodeJSON(t, wRead)["error"].(map[string]any); errObj == nil || errObj["code"] != float64(rpcInvalidParams) {
			t.Fatalf("resources/read bad URI %q expected -32602, got %s", uri, wRead.Body.String())
		}
		wDir := mcpPost(f, "/ap/ide/mcp", fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"resources/directory/read","params":{"uri":%q}}`, uri))
		if errObj, _ := decodeJSON(t, wDir)["error"].(map[string]any); errObj == nil || errObj["code"] != float64(rpcInvalidParams) {
			t.Fatalf("resources/directory/read bad URI %q expected -32602, got %s", uri, wDir.Body.String())
		}
	}
}

func TestInterrogate_SEP2640ZeroFileExistenceOracle(t *testing.T) {
	f := newAPFixture(t)
	f.access.Roles = nil
	_ = attachLedger(t, f.h)
	bobPrincipal := auth.CanonicalPrincipalID(apIssuer, "people", "bob")
	adminCaller := sharing.Caller{TenantID: "tenant", PrincipalID: bobPrincipal, CallerKind: CallerUser, IsAdmin: true}

	// 1. Quarantined skill.
	createTestSharedSkill(t, f, "alice", "q-oracle", "q-oracle", "Quarantined", sharing.VisibilityTenant, nil, []skillsplex.SkillFile{
		{Path: "SKILL.md", Content: "# Q\n"},
	})
	if _, err := f.h.trustService().Quarantine(context.Background(), adminCaller, usageledger.PlaneSkills, "q-oracle", "", "incident"); err != nil {
		t.Fatal(err)
	}
	// 2. Private skill owned by bob.
	createTestSharedSkill(t, f, "bob", "priv-oracle", "priv-oracle", "Private", sharing.VisibilityPrivate, nil, []skillsplex.SkillFile{
		{Path: "SKILL.md", Content: "# P\n"},
	})
	// 3. Tenant skill at unverified tier when AP requires MinSkillTrustTier = trusted.
	createTestSharedSkill(t, f, "alice", "tier-oracle", "tier-oracle", "Under-tier", sharing.VisibilityTenant, nil, []skillsplex.SkillFile{
		{Path: "SKILL.md", Content: "# T\n"},
	})
	rec, err := f.store.Get(context.Background(), "tenant", AccessPointKind, "ide")
	if err != nil {
		t.Fatal(err)
	}
	ap := apSpec()
	ap.MinSkillTrustTier = trust.TierTrusted
	rawAP, _ := json.Marshal(ap)
	if _, err := f.store.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: AccessPointKind, ID: "ide", Spec: rawAP}, rec.Revision); err != nil {
		t.Fatal(err)
	}

	assertIdenticalForbidden := func(method, uriExisting, uriMissing string) {
		t.Helper()
		w1 := mcpPost(f, "/ap/ide/mcp", fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":%q,"params":{"uri":%q}}`, method, uriExisting))
		w2 := mcpPost(f, "/ap/ide/mcp", fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":%q,"params":{"uri":%q}}`, method, uriMissing))
		e1, _ := decodeJSON(t, w1)["error"].(map[string]any)
		e2, _ := decodeJSON(t, w2)["error"].(map[string]any)
		if e1 == nil || e2 == nil || e1["code"] != float64(toolexec.RPCForbidden) || e2["code"] != float64(toolexec.RPCForbidden) {
			t.Fatalf("%s expected -32001 on both %s and %s, got %s vs %s", method, uriExisting, uriMissing, w1.Body.String(), w2.Body.String())
		}
		if e1["message"] != e2["message"] {
			t.Fatalf("oracle leak on %s: existing msg=%q vs missing msg=%q", method, e1["message"], e2["message"])
		}
	}

	for _, id := range []string{"q-oracle", "priv-oracle", "tier-oracle"} {
		assertIdenticalForbidden("resources/read", "skill://"+id+"/SKILL.md", "skill://"+id+"/does-not-exist.md")
		assertIdenticalForbidden("resources/directory/read", "skill://"+id, "skill://"+id+"/missing-dir")
	}
}

var _ *models.WIFIdentity
