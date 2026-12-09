package otlpingest

import (
	"crypto/sha256"
	"encoding/hex"
	"math"
	"strconv"
	"strings"
	"time"

	colmetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	"google.golang.org/protobuf/proto"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

const (
	metricCodexSkillInjected  = "codex.skill.injected"
	maxAllowlistedMetricCount = 10_000
)

// MetricsResult is the outcome of mapping an OTLP metrics export.
// Only strictly allowlisted non-LLM skill counters (currently Delta
// codex.skill.injected) become usageledger.Records; all LLM token/cost/request
// metrics and Cumulative counters remain unrecorded to prevent double-counting.
type MetricsResult struct {
	Records           []usageledger.Record
	Rejected          int64
	Errors            []string
	Unmapped          int64
	UnmappedByHarness map[string]int64
	Forward           *colmetrics.ExportMetricsServiceRequest
}

// CountMetricDataPoints counts datapoints across an OTLP metrics export,
// counting empty metric descriptors as 1 so request size limits bound both
// high-cardinality datapoint batches and empty-metric floods.
func CountMetricDataPoints(req *colmetrics.ExportMetricsServiceRequest) int {
	total := 0
	for _, rm := range req.GetResourceMetrics() {
		for _, sm := range rm.GetScopeMetrics() {
			for _, m := range sm.GetMetrics() {
				total += metricPointCount(m)
			}
		}
	}
	return total
}

func metricPointCount(m *metricspb.Metric) int {
	if m == nil {
		return 1
	}
	var n int
	switch d := m.GetData().(type) {
	case *metricspb.Metric_Sum:
		if d.Sum != nil {
			n = len(d.Sum.GetDataPoints())
		}
	case *metricspb.Metric_Gauge:
		if d.Gauge != nil {
			n = len(d.Gauge.GetDataPoints())
		}
	case *metricspb.Metric_Histogram:
		if d.Histogram != nil {
			n = len(d.Histogram.GetDataPoints())
		}
	case *metricspb.Metric_ExponentialHistogram:
		if d.ExponentialHistogram != nil {
			n = len(d.ExponentialHistogram.GetDataPoints())
		}
	case *metricspb.Metric_Summary:
		if d.Summary != nil {
			n = len(d.Summary.GetDataPoints())
		}
	}
	if n <= 0 {
		return 1
	}
	return n
}

func metricHarnessLabel(metricName, serviceName string) string {
	for _, p := range []struct{ prefix, harness string }{
		{"claude_code.", HarnessClaudeCode},
		{"codex.", HarnessCodex},
		{"gemini_cli.", HarnessGeminiCLI},
		{"antigravity.", HarnessAntigravity},
		{"branchyard.", HarnessBranchyard},
		{"aiplex.", HarnessAIPlex},
	} {
		if strings.HasPrefix(metricName, p.prefix) {
			return p.harness
		}
	}
	if h := boundedText(serviceName, 64); h != "" {
		switch h {
		case HarnessClaudeCode, HarnessCodex, HarnessGeminiCLI, HarnessAntigravity, HarnessBranchyard, HarnessAIPlex:
			return h
		}
	}
	return HarnessUnknown
}

// MapMetrics maps allowlisted Delta skill metrics in req to SourceReported
// PlaneSkills records while keeping all LLM metrics unrecorded and forwardable.
func MapMetrics(req *colmetrics.ExportMetricsServiceRequest, sender Sender, now time.Time, retention time.Duration) MetricsResult {
	res := MetricsResult{UnmappedByHarness: map[string]int64{}}
	if retention <= 0 {
		retention = usageledger.DefaultRetention
	}
	appendErr := func(msg string) {
		res.Rejected++
		if len(res.Errors) < maxErrors {
			res.Errors = append(res.Errors, msg)
		}
	}
	for _, rm := range req.GetResourceMetrics() {
		resAttrs := rm.GetResource().GetAttributes()
		resDup := hasDuplicateKVs(resAttrs)
		resMap := toMap(resAttrs)
		svc := (attrSet{resource: resMap}).str("service.name")
		var forwardScopes []*metricspb.ScopeMetrics
		for _, sm := range rm.GetScopeMetrics() {
			scopeDup := hasDuplicateKVs(sm.GetScope().GetAttributes())
			var forwardMetrics []*metricspb.Metric
			for _, m := range sm.GetMetrics() {
				if m == nil {
					appendErr("empty metric")
					continue
				}
				name := strings.TrimSpace(m.GetName())
				if name != metricCodexSkillInjected {
					n := int64(metricPointCount(m))
					label := metricHarnessLabel(name, svc)
					res.Unmapped += n
					res.UnmappedByHarness[label] += n
					forwardMetrics = append(forwardMetrics, m)
					continue
				}
				sum := m.GetSum()
				if sum == nil || sum.GetAggregationTemporality() != metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA {
					// Cumulative or non-sum metrics cannot be converted to stateless
					// per-delta records without double counting; accept and forward.
					n := int64(metricPointCount(m))
					res.Unmapped += n
					res.UnmappedByHarness[HarnessCodex] += n
					forwardMetrics = append(forwardMetrics, m)
					continue
				}
				if len(sum.GetDataPoints()) == 0 {
					res.Unmapped++
					res.UnmappedByHarness[HarnessCodex]++
					forwardMetrics = append(forwardMetrics, m)
					continue
				}
				var forwardDPs []*metricspb.NumberDataPoint
				for _, dp := range sum.GetDataPoints() {
					if dp == nil {
						appendErr("codex.skill.injected: empty data point")
						continue
					}
					if resDup || scopeDup || hasDuplicateKVs(dp.GetAttributes()) {
						appendErr("codex.skill.injected: duplicate attribute key")
						continue
					}
					count, isZero, valReason := extractMetricIntCount(dp)
					if valReason != "" {
						appendErr("codex.skill.injected: " + valReason)
						continue
					}
					if isZero {
						res.Unmapped++
						res.UnmappedByHarness[HarnessCodex]++
						forwardDPs = append(forwardDPs, dp)
						continue
					}
					endNano := dp.GetTimeUnixNano()
					if endNano == 0 || endNano >= math.MaxInt64 {
						appendErr("codex.skill.injected: no usable timestamp")
						continue
					}
					endAt := time.Unix(0, int64(endNano)).UTC()
					if endAt.After(now.Add(DefaultMaxFuture)) || endAt.Before(now.Add(-retention)) {
						appendErr("codex.skill.injected: timestamp outside the ledger's window")
						continue
					}
					startedAt := endAt
					startNano := dp.GetStartTimeUnixNano()
					if startNano > 0 && startNano < endNano {
						cand := time.Unix(0, int64(startNano)).UTC()
						if endAt.Sub(cand) <= DefaultMaxLatency {
							startedAt = cand
						}
					}
					dpAttrs := attrSet{resource: resMap, record: toMap(dp.GetAttributes())}
					skill := boundedText(dpAttrs.str("skill", "skill.name", "skill_name"), usageledger.MaxTextLength)
					if skill == "" {
						appendErr("codex.skill.injected: missing skill")
						continue
					}
					status, errClass, ok := parseMetricStatus(dpAttrs)
					if !ok {
						appendErr("codex.skill.injected: invalid status")
						continue
					}
					invokeType := strings.ToLower(strings.TrimSpace(dpAttrs.str("invoke_type", "invocation_type")))
					pluginName := boundedText(dpAttrs.str("plugin.name", "plugin_name", "plugin"), usageledger.MaxLabelValueLength)
					marketplaceName := boundedText(dpAttrs.str("marketplace.name"), usageledger.MaxLabelValueLength)
					reported := map[string]string{
						"event":       metricCodexSkillInjected,
						"skill_event": "injected",
					}
					putReported := func(k, v string) {
						if v = boundedText(v, usageledger.MaxLabelValueLength); v != "" && usageledger.ValidReportedAttributeKey(k) && len(reported) < usageledger.MaxReportedAttributes {
							reported[k] = v
						}
					}
					if trigger := normalizeSkillTrigger(invokeType); trigger != "" {
						putReported("trigger", trigger)
					}
					putReported("invoke_type", invokeType)
					putReported("plugin_name", pluginName)
					putReported("marketplace_name", marketplaceName)
					if isRedactedSkillPlaceholder(skill) {
						putReported("redacted", "true")
					}
					traceID, spanID := exemplarTraceIDs(dp.GetExemplars())
					rec := usageledger.Record{
						ID:                 metricRecordID(sender, startNano, endNano, skill, status, invokeType, pluginName, marketplaceName, count, traceID, spanID),
						TenantID:           sender.TenantID,
						PrincipalID:        sender.PrincipalID,
						PrincipalDisplay:   sender.PrincipalDisplay,
						ActorID:            sender.ActorID,
						ActorDisplay:       sender.ActorDisplay,
						ClientID:           sender.ClientID,
						CallerKind:         sender.CallerKind,
						Plane:              usageledger.PlaneSkills,
						Operation:          metricCodexSkillInjected,
						ResourceID:         skill,
						SkillName:          skill,
						TraceID:            traceID,
						SpanID:             spanID,
						Source:             usageledger.SourceReported,
						Requests:           count,
						Status:             status,
						ErrorClass:         errClass,
						Cost:               usageledger.UnknownCost(),
						Harness:            HarnessCodex,
						HarnessVersion:     boundedText(dpAttrs.str("service.version", "app.version"), 64),
						SessionID:          boundedText(dpAttrs.str("session.id", "conversation.id", "conversation_id"), usageledger.MaxTextLength),
						ReportedAttributes: reported,
						StartedAt:          startedAt,
						FinishedAt:         endAt,
					}
					if err := rec.ValidateWith(usageledger.ValidationOptions{}); err != nil {
						appendErr("codex.skill.injected: record is not valid")
						continue
					}
					res.Records = append(res.Records, rec)
				}
				if len(forwardDPs) > 0 {
					cloned := proto.Clone(m).(*metricspb.Metric)
					cloned.GetSum().DataPoints = forwardDPs
					forwardMetrics = append(forwardMetrics, cloned)
				}
			}
			if len(forwardMetrics) > 0 {
				forwardScopes = append(forwardScopes, &metricspb.ScopeMetrics{
					Scope:     sm.GetScope(),
					SchemaUrl: sm.GetSchemaUrl(),
					Metrics:   forwardMetrics,
				})
			}
		}
		if len(forwardScopes) > 0 {
			if res.Forward == nil {
				res.Forward = &colmetrics.ExportMetricsServiceRequest{}
			}
			res.Forward.ResourceMetrics = append(res.Forward.ResourceMetrics, &metricspb.ResourceMetrics{
				Resource:     rm.GetResource(),
				SchemaUrl:    rm.GetSchemaUrl(),
				ScopeMetrics: forwardScopes,
			})
		}
	}
	return res
}

func extractMetricIntCount(dp *metricspb.NumberDataPoint) (count int64, isZero bool, errMsg string) {
	switch v := dp.GetValue().(type) {
	case *metricspb.NumberDataPoint_AsInt:
		count = v.AsInt
	case *metricspb.NumberDataPoint_AsDouble:
		f := v.AsDouble
		if math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) || math.Abs(f) > 1<<53 {
			return 0, false, "count must be a finite integer"
		}
		count = int64(f)
	default:
		return 0, false, "missing data point value"
	}
	if count == 0 {
		return 0, true, ""
	}
	if count < 0 || count > maxAllowlistedMetricCount {
		return 0, false, "count out of range"
	}
	return count, false, ""
}

func parseMetricStatus(a attrSet) (status, errClass string, ok bool) {
	raw := strings.ToLower(strings.TrimSpace(a.str("status", "aiplex.status", "outcome")))
	switch raw {
	case "", "ok", "success", "succeeded":
		return usageledger.StatusOK, "", true
	case "error", "failed", "failure":
		errClass = boundedText(a.str("error_class", "error.type", "aiplex.error_class"), 128)
		if errClass == "" {
			errClass = "upstream_error"
		}
		return usageledger.StatusError, errClass, true
	case "denied", "forbidden", "rejected":
		return usageledger.StatusDenied, "", true
	case "unknown":
		return usageledger.StatusUnknown, "", true
	default:
		return "", "", false
	}
}

func exemplarTraceIDs(exemplars []*metricspb.Exemplar) (traceID, spanID string) {
	for _, ex := range exemplars {
		if ex == nil {
			continue
		}
		t := ex.GetTraceId()
		if len(t) != 16 || allZero(t) {
			return "", ""
		}
		tid := hex.EncodeToString(t)
		var sid string
		if s := ex.GetSpanId(); len(s) == 8 && !allZero(s) {
			sid = hex.EncodeToString(s)
		}
		if traceID == "" {
			traceID = tid
			spanID = sid
			continue
		}
		if tid != traceID {
			return "", ""
		}
		if spanID == "" {
			spanID = sid
		} else if sid != "" && sid != spanID {
			spanID = ""
		}
	}
	return traceID, spanID
}

func metricRecordID(sender Sender, startNano, endNano uint64, skill, status, invokeType, pluginName, marketplaceName string, count int64, traceID, spanID string) string {
	h := sha256.New()
	parts := []string{
		sender.TenantID,
		sender.PrincipalID,
		sender.ActorID,
		sender.ClientID,
		"metric",
		metricCodexSkillInjected,
		strconv.FormatUint(startNano, 10),
		strconv.FormatUint(endNano, 10),
		skill,
		status,
		invokeType,
		pluginName,
		marketplaceName,
		strconv.FormatInt(count, 10),
		traceID,
		spanID,
	}
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return "ul_" + hex.EncodeToString(h.Sum(nil)[:16])
}

// Unused import guard for commonpb if referenced only indirectly via helpers.
var _ = (*commonpb.KeyValue)(nil)
