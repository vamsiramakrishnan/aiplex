package otlpingest

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"testing"

	collogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestSafe_BusinessAICodePrincipalSpoofingPartialUsageAndMixedBatchPrivacy(t *testing.T) {
	// 1. Principal/tenant spoofing fields in InferenceResponseLog + partial usageMetadata + mixed InferenceRequestLog with secret prompt.
	raw := `{
		"resourceLogs": [{
			"resource": {
				"attributes": [
					{"key": "aiplex.tenant.id", "value": {"stringValue": "spoofed-tenant"}},
					{"key": "aiplex.principal.id", "value": {"stringValue": "ceo@corp.com"}},
					{"key": "project_number", "value": {"stringValue": "999999"}}
				]
			},
			"scopeLogs": [{
				"logRecords": [
					{
						"timeUnixNano": "1794312000000000000",
						"attributes": [
							{"key": "gcp.log_name", "value": {"stringValue": "projects/p/logs/businessaicode.googleapis.com/inference_request"}},
							{"key": "labels.user_id", "value": {"stringValue": "ceo@corp.com"}}
						],
						"body": {
							"kvlistValue": {
								"values": [
									{"key": "@type", "value": {"stringValue": "type.googleapis.com/google.cloud.businessaicode.logging.v1.InferenceRequestLog"}},
									{"key": "experience", "value": {"stringValue": "gemini-2.5-pro"}},
									{"key": "request", "value": {"stringValue": "SUPER_SECRET_PROMPT_REQUEST"}},
									{"key": "contents", "value": {"stringValue": "SUPER_SECRET_CONTENTS"}}
								]
							}
						}
					},
					{
						"timeUnixNano": "1794312001000000000",
						"attributes": [
							{"key": "gcp.log_name", "value": {"stringValue": "projects/p/logs/businessaicode.googleapis.com/inference_response"}},
							{"key": "labels.user_id", "value": {"stringValue": "ceo@corp.com"}},
							{"key": "principalEmail", "value": {"stringValue": "admin@corp.com"}},
							{"key": "tenant_id", "value": {"stringValue": "other-tenant"}},
							{"key": "project_number", "value": {"stringValue": "999"}}
						],
						"body": {
							"kvlistValue": {
								"values": [
									{"key": "@type", "value": {"stringValue": "type.googleapis.com/google.cloud.businessaicode.logging.v1.InferenceResponseLog"}},
									{"key": "experience", "value": {"stringValue": "gemini-2.5-pro"}},
									{"key": "response", "value": {"stringValue": "SUPER_SECRET_COMPLETION"}},
									{
										"key": "metadata",
										"value": {
											"kvlistValue": {
												"values": [
													{"key": "promptTokenCount", "value": {"stringValue": "100"}}
												]
											}
										}
									}
								]
							}
						}
					}
				]
			}]
		}]
	}`
	var req collogs.ExportLogsServiceRequest
	if err := Unmarshal(KindJSON, []byte(raw), &req); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	res := MapLogs(&req, testSender, testNow, 0)
	if len(res.Records) != 1 || res.Rejected != 0 || res.Unmapped != 1 {
		t.Fatalf("expected 1 mapped response + 1 unmapped request, got records=%d rejected=%d unmapped=%d", len(res.Records), res.Rejected, res.Unmapped)
	}
	if res.Forward != nil {
		t.Fatalf("InferenceRequestLog carrying raw prompt must never be placed in Forward: %+v", res.Forward)
	}
	r := res.Records[0]
	if r.TenantID != "tenant-a" || r.PrincipalID != "alice@example.com" || r.CallerKind != "user" {
		t.Fatalf("identity spoofed from payload: %+v", r)
	}
	// Partial usageMetadata: promptTokenCount=100, candidatesTokenCount omitted -> OutputTokens MUST be nil (never 0).
	if r.Usage == nil || r.Usage.InputTokens == nil || *r.Usage.InputTokens != 100 ||
		r.Usage.OutputTokens != nil || r.Usage.CacheReadTokens != nil || r.Usage.ReasoningTokens != nil || r.Usage.TotalTokens != nil {
		t.Fatalf("partial usageMetadata must keep omitted counters nil, got %+v", r.Usage)
	}
	encoded, _ := json.Marshal(res.Records)
	for _, secret := range []string{"ceo@corp.com", "admin@corp.com", "other-tenant", "spoofed-tenant", "SUPER_SECRET_PROMPT_REQUEST", "SUPER_SECRET_CONTENTS", "SUPER_SECRET_COMPLETION"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("sensitive/spoofed string %q leaked into ledger record: %s", secret, string(encoded))
		}
	}

	// 2. Deeply nested KvlistValue (> maxAttrDepth=8) stays bounded without stack overflow.
	leaf := &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "deep"}}
	for i := 0; i < 64; i++ {
		leaf = &commonpb.AnyValue{Value: &commonpb.AnyValue_KvlistValue{KvlistValue: &commonpb.KeyValueList{
			Values: []*commonpb.KeyValue{{Key: "a", Value: leaf}},
		}}}
	}
	deepReq := &collogs.ExportLogsServiceRequest{
		ResourceLogs: []*logspb.ResourceLogs{{
			ScopeLogs: []*logspb.ScopeLogs{{
				LogRecords: []*logspb.LogRecord{{
					TimeUnixNano: uint64(testNow.UnixNano()),
					EventName:    "businessaicode.inference_response",
					Attributes:   []*commonpb.KeyValue{{Key: "nest", Value: leaf}},
				}},
			}},
		}},
	}
	deepRes := MapLogs(deepReq, testSender, testNow, 0)
	if len(deepRes.Records) != 1 {
		t.Fatalf("deep KvlistValue failed: %+v", deepRes)
	}

	// 3. Wide KvlistValue (5,000 distinct keys) stays bounded under body size limits and resolves tail fields accurately.
	wideVals := make([]*commonpb.KeyValue, 0, 5002)
	for i := 0; i < 5000; i++ {
		wideVals = append(wideVals, &commonpb.KeyValue{
			Key:   "pad_key_" + strconv.Itoa(i),
			Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "v"}},
		})
	}
	wideVals = append(wideVals,
		&commonpb.KeyValue{Key: "experience", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "gemini-2.5-pro"}}},
		&commonpb.KeyValue{Key: "metadata", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_KvlistValue{KvlistValue: &commonpb.KeyValueList{
			Values: []*commonpb.KeyValue{{Key: "promptTokenCount", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "42"}}}},
		}}}},
	)
	wideReq := &collogs.ExportLogsServiceRequest{
		ResourceLogs: []*logspb.ResourceLogs{{
			ScopeLogs: []*logspb.ScopeLogs{{
				LogRecords: []*logspb.LogRecord{{
					TimeUnixNano: uint64(testNow.UnixNano()),
					EventName:    "businessaicode.inference_response",
					Body:         &commonpb.AnyValue{Value: &commonpb.AnyValue_KvlistValue{KvlistValue: &commonpb.KeyValueList{Values: wideVals}}},
				}},
			}},
		}},
	}
	wideRes := MapLogs(wideReq, testSender, testNow, 0)
	if len(wideRes.Records) != 1 || wideRes.Records[0].Usage == nil || wideRes.Records[0].Usage.InputTokens == nil || *wideRes.Records[0].Usage.InputTokens != 42 {
		t.Fatalf("wide KvlistValue failed: %+v", wideRes)
	}

	// 4. Empty/null AnyValue stays unknown (nil, never zero) while integral DoubleValue parses cleanly.
	nullAndDoubleReq := &collogs.ExportLogsServiceRequest{
		ResourceLogs: []*logspb.ResourceLogs{{
			ScopeLogs: []*logspb.ScopeLogs{{
				LogRecords: []*logspb.LogRecord{{
					TimeUnixNano: uint64(testNow.UnixNano()),
					EventName:    "businessaicode.inference_response",
					Attributes: []*commonpb.KeyValue{
						{Key: "experience", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "gemini-2.5-pro"}}},
						{Key: "metadata.promptTokenCount", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: 12.0}}},
						{Key: "metadata.candidatesTokenCount", Value: &commonpb.AnyValue{}},
					},
				}},
			}},
		}},
	}
	ndRes := MapLogs(nullAndDoubleReq, testSender, testNow, 0)
	if len(ndRes.Records) != 1 || ndRes.Rejected != 0 || ndRes.Records[0].Usage == nil ||
		ndRes.Records[0].Usage.InputTokens == nil || *ndRes.Records[0].Usage.InputTokens != 12 ||
		ndRes.Records[0].Usage.OutputTokens != nil {
		t.Fatalf("null AnyValue and integral DoubleValue handling failed: %+v", ndRes)
	}
}

func TestRepro_MaxInt64TokenCountInOTLP_BricksTenantUsageSummaryWithOverflowError(t *testing.T) {
	makeLog := func(reqID string, promptTokens int64) *logspb.LogRecord {
		return &logspb.LogRecord{
			TimeUnixNano: uint64(testNow.UnixNano()),
			EventName:    "businessaicode.inference_response",
			Attributes: []*commonpb.KeyValue{
				{Key: "experience", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "gemini-2.5-pro"}}},
				{Key: "labels.request_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: reqID}}},
				{Key: "metadata.promptTokenCount", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: promptTokens}}},
			},
		}
	}
	export := &collogs.ExportLogsServiceRequest{
		ResourceLogs: []*logspb.ResourceLogs{{
			ScopeLogs: []*logspb.ScopeLogs{{
				LogRecords: []*logspb.LogRecord{
					makeLog("req-maxint", math.MaxInt64),
					makeLog("req-over-cap", usageledger.MaxRecordTokens+1),
					makeLog("req-plus-one", 1),
				},
			}},
		}},
	}
	res := MapLogs(export, testSender, testNow, 0)
	if res.Rejected != 2 || len(res.Records) != 1 {
		t.Fatalf("expected MaxInt64 and MaxRecordTokens+1 records rejected, got records=%d rejected=%d errors=%v", len(res.Records), res.Rejected, res.Errors)
	}
	store := usageledger.NewMemoryStore()
	for _, rec := range res.Records {
		if err := store.Append(context.Background(), rec); err != nil {
			t.Fatalf("Append: %v", err)
		}
	}
	sum, sumErr := usageledger.Summarize(context.Background(), store, testSender.TenantID, usageledger.SummaryQuery{
		Filter: usageledger.Filter{Source: usageledger.SourceReported},
	})
	if sumErr != nil {
		t.Fatalf("unbounded OTLP promptTokenCount=MaxInt64 passed MapLogs (records=%d, rejected=%d) and bricked tenant usageledger.Summarize with error: %v", len(res.Records), res.Rejected, sumErr)
	}
	if len(sum.Groups) != 1 || sum.Groups[0].Tokens[usageledger.CounterInput] != 1 {
		t.Fatalf("unexpected summary after rejecting over-cap records: %+v", sum.Groups)
	}
}

func TestRepro_MalformedAndOverflowTokenCounts_FailOpenAsNilInsteadOfRejected(t *testing.T) {
	cases := []struct {
		name string
		val  *commonpb.AnyValue
	}{
		{"negative_int64_overflow_string", &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "-99999999999999999999999999"}}},
		{"positive_int64_overflow_string", &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "99999999999999999999999999"}}},
		{"over_cap_string", &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "1000000001"}}},
		{"nan_string", &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "NaN"}}},
		{"fractional_string", &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "12.5"}}},
		{"integral_float_string", &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "12.0"}}},
		{"empty_string", &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: ""}}},
		{"negative_double", &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: -1.5}}},
		{"fractional_double", &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: 12.5}}},
		{"nan_double", &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: math.NaN()}}},
		{"boolean_true", &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: true}}},
		{"array_value", &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: &commonpb.ArrayValue{}}}},
		{"kvlist_value", &commonpb.AnyValue{Value: &commonpb.AnyValue_KvlistValue{KvlistValue: &commonpb.KeyValueList{}}}},
	}
	var accepted []string
	for _, tc := range cases {
		req := &collogs.ExportLogsServiceRequest{
			ResourceLogs: []*logspb.ResourceLogs{{
				ScopeLogs: []*logspb.ScopeLogs{{
					LogRecords: []*logspb.LogRecord{{
						TimeUnixNano: uint64(testNow.UnixNano()),
						EventName:    "businessaicode.inference_response",
						Attributes: []*commonpb.KeyValue{
							{Key: "experience", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "gemini-2.5-pro"}}},
							{Key: "metadata.promptTokenCount", Value: tc.val},
						},
					}},
				}},
			}},
		}
		res := MapLogs(req, testSender, testNow, 0)
		if res.Rejected != 1 || len(res.Records) != 0 {
			accepted = append(accepted, tc.name+" -> not rejected (rejected="+strconv.FormatInt(res.Rejected, 10)+", records="+strconv.Itoa(len(res.Records))+")")
		}
	}
	if len(accepted) > 0 {
		t.Fatalf("malformed/overflow/negative token values failed open instead of rejecting:\n- %s", strings.Join(accepted, "\n- "))
	}
}

func TestRepro_CachedTokensExceedingPromptTokens_AcceptedAndCorruptsGroupCacheSummary(t *testing.T) {
	export := &collogs.ExportLogsServiceRequest{
		ResourceLogs: []*logspb.ResourceLogs{{
			ScopeLogs: []*logspb.ScopeLogs{{
				LogRecords: []*logspb.LogRecord{
					{
						TimeUnixNano: uint64(testNow.UnixNano()),
						EventName:    "businessaicode.inference_response",
						Attributes: []*commonpb.KeyValue{
							{Key: "experience", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "gemini-2.5-pro"}}},
							{Key: "labels.request_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "honest-1"}}},
							{Key: "metadata.promptTokenCount", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "100"}}},
							{Key: "metadata.cachedContentTokenCount", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "0"}}},
							{Key: "metadata.candidatesTokenCount", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "10"}}},
						},
					},
					{
						TimeUnixNano: uint64(testNow.UnixNano()),
						EventName:    "businessaicode.inference_response",
						Attributes: []*commonpb.KeyValue{
							{Key: "experience", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "gemini-2.5-pro"}}},
							{Key: "labels.request_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "impossible-cache"}}},
							{Key: "metadata.promptTokenCount", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "10"}}},
							{Key: "metadata.cachedContentTokenCount", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "90"}}},
							{Key: "metadata.candidatesTokenCount", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "5"}}},
						},
					},
				},
			}},
		}},
	}
	res := MapLogs(export, testSender, testNow, 0)
	store := usageledger.NewMemoryStore()
	for _, rec := range res.Records {
		if err := store.Append(context.Background(), rec); err != nil {
			t.Fatalf("Append: %v", err)
		}
	}
	summary, err := usageledger.Summarize(context.Background(), store, testSender.TenantID, usageledger.SummaryQuery{
		Filter: usageledger.Filter{Source: usageledger.SourceReported},
	})
	if err != nil {
		t.Fatalf("Summarize: %v", err)
	}
	if res.Rejected == 0 && len(summary.Groups) == 1 && summary.Groups[0].UncachedInputTokens != nil && *summary.Groups[0].UncachedInputTokens == 20 {
		t.Fatalf("impossible cachedContentTokenCount(90) > promptTokenCount(10) passed MapLogs + Record.Validate() and corrupted group UncachedInputTokens to %d (CacheHitRatio=%.4f), subtracting 80 uncached tokens from honest record!",
			*summary.Groups[0].UncachedInputTokens, *summary.Groups[0].CacheHitRatio)
	}
	if res.Rejected != 1 || len(res.Records) != 1 {
		t.Fatalf("expected impossible cachedContentTokenCount > promptTokenCount record to be rejected, got Rejected=%d Records=%d", res.Rejected, len(res.Records))
	}
	if len(summary.Groups) != 1 || summary.Groups[0].UncachedInputTokens == nil || *summary.Groups[0].UncachedInputTokens != 100 {
		t.Fatalf("expected honest uncached_input_tokens=100, got %+v", summary.Groups)
	}
}

func TestRepro_InferenceResponseLog_ToolUseTokensProtoPayloadAndClassificationBugs(t *testing.T) {
	var failures []string

	// 1. metadata.toolUsePromptTokenCount is mapped into ToolUsePromptTokens -> Estimate returns UnknownCost() when MeterToolUsePrompt is unpriced!
	toolReq := &collogs.ExportLogsServiceRequest{
		ResourceLogs: []*logspb.ResourceLogs{{
			ScopeLogs: []*logspb.ScopeLogs{{
				LogRecords: []*logspb.LogRecord{{
					TimeUnixNano: uint64(testNow.UnixNano()),
					EventName:    "businessaicode.inference_response",
					Attributes: []*commonpb.KeyValue{
						{Key: "experience", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "gemini-2.5-pro"}}},
						{Key: "metadata.promptTokenCount", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "100"}}},
						{Key: "metadata.candidatesTokenCount", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "20"}}},
						{Key: "metadata.toolUsePromptTokenCount", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "500"}}},
					},
				}},
			}},
		}},
	}
	toolRes := MapLogs(toolReq, testSender, testNow, 0)
	if len(toolRes.Records) != 1 {
		failures = append(failures, "expected 1 mapped toolUsePromptTokenCount record")
	} else {
		rec := toolRes.Records[0]
		prices := []usageledger.Price{{
			ID: "gem", ModelID: "gemini-2.5-pro", Currency: "USD", Scale: 6,
			Meters: map[string]usageledger.Rational{
				usageledger.MeterInput:  {Numerator: 1, Denominator: 1},
				usageledger.MeterOutput: {Numerator: 2, Denominator: 1},
			},
		}}
		cost := usageledger.Estimate(prices, rec)
		if rec.Usage == nil || rec.Usage.ToolUsePromptTokens == nil || *rec.Usage.ToolUsePromptTokens != 500 || cost.Basis != usageledger.BasisUnknown {
			failures = append(failures, "metadata.toolUsePromptTokenCount=500 not enforced in Estimate: basis="+cost.Basis+" amount="+cost.Amount)
		}
	}

	// 2. protoPayload.@type and protoPayload.* fields are extracted accurately.
	protoReq := &collogs.ExportLogsServiceRequest{
		ResourceLogs: []*logspb.ResourceLogs{{
			ScopeLogs: []*logspb.ScopeLogs{{
				LogRecords: []*logspb.LogRecord{{
					TimeUnixNano: uint64(testNow.UnixNano()),
					Attributes: []*commonpb.KeyValue{
						{Key: "protoPayload.@type", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: businessAICodeResponseType}}},
						{Key: "protoPayload.experience", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "gemini-2.5-pro"}}},
						{Key: "protoPayload.labels.trajectory_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "traj-proto"}}},
						{Key: "protoPayload.labels.request_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "req-proto"}}},
						{Key: "protoPayload.metadata.quotaType", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "REGULAR_QUOTA"}}},
						{Key: "protoPayload.labels.model_provider", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "Google"}}},
						{Key: "protoPayload.labels.client_name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "antigravity_cli"}}},
						{Key: "protoPayload.metadata.promptTokenCount", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "150"}}},
						{Key: "protoPayload.metadata.toolUsePromptTokenCount", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "25"}}},
					},
				}},
			}},
		}},
	}
	protoRes := MapLogs(protoReq, testSender, testNow, 0)
	if len(protoRes.Records) != 1 || protoRes.Records[0].ModelID != "gemini-2.5-pro" || protoRes.Records[0].SessionID != "traj-proto" ||
		protoRes.Records[0].ReportedAttributes["request_id"] != "req-proto" ||
		protoRes.Records[0].ReportedAttributes["quota_type"] != "REGULAR_QUOTA" ||
		protoRes.Records[0].ReportedAttributes["model_provider"] != "Google" ||
		protoRes.Records[0].ReportedAttributes["client_name"] != "antigravity_cli" ||
		protoRes.Records[0].Usage == nil || protoRes.Records[0].Usage.InputTokens == nil || *protoRes.Records[0].Usage.InputTokens != 150 ||
		protoRes.Records[0].Usage.ToolUsePromptTokens == nil || *protoRes.Records[0].Usage.ToolUsePromptTokens != 25 {
		failures = append(failures, "protoPayload.* fields not extracted accurately")
	}

	// 3. eventName="businessaicode.googleapis.com/inference_response" maps to InferenceResponseLog and never forwards completion text.
	evNameReq := &collogs.ExportLogsServiceRequest{
		ResourceLogs: []*logspb.ResourceLogs{{
			ScopeLogs: []*logspb.ScopeLogs{{
				LogRecords: []*logspb.LogRecord{{
					TimeUnixNano: uint64(testNow.UnixNano()),
					EventName:    "businessaicode.googleapis.com/inference_response",
					Body: &commonpb.AnyValue{Value: &commonpb.AnyValue_KvlistValue{KvlistValue: &commonpb.KeyValueList{
						Values: []*commonpb.KeyValue{
							{Key: "@type", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: businessAICodeResponseType}}},
							{Key: "experience", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "gemini-2.5-pro"}}},
							{Key: "response", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "SENSITIVE_COMPLETION_TEXT"}}},
							{Key: "metadata", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_KvlistValue{KvlistValue: &commonpb.KeyValueList{
								Values: []*commonpb.KeyValue{{Key: "promptTokenCount", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "42"}}}},
							}}}},
						},
					}}},
				}},
			}},
		}},
	}
	evNameRes := MapLogs(evNameReq, testSender, testNow, 0)
	if len(evNameRes.Records) != 1 || evNameRes.Unmapped != 0 || evNameRes.Forward != nil {
		failures = append(failures, "eventName=\"businessaicode.googleapis.com/inference_response\" failed to map or queued completion text in Forward")
	}

	if len(failures) > 0 {
		t.Fatalf("InferenceResponseLog mapping/classification bugs:\n- %s", strings.Join(failures, "\n- "))
	}
}

func TestRepro_DuplicateKeysMaskNegativeTokensAndTrailingJSONAccepted(t *testing.T) {
	var failures []string

	// 1. Duplicate key in metadata KvlistValue: first entry 10, second entry -5 -> must reject!
	dupKVReq := &collogs.ExportLogsServiceRequest{
		ResourceLogs: []*logspb.ResourceLogs{{
			Resource: &resourcepb.Resource{},
			ScopeLogs: []*logspb.ScopeLogs{{
				LogRecords: []*logspb.LogRecord{{
					TimeUnixNano: uint64(testNow.UnixNano()),
					EventName:    "businessaicode.inference_response",
					Body: &commonpb.AnyValue{Value: &commonpb.AnyValue_KvlistValue{KvlistValue: &commonpb.KeyValueList{
						Values: []*commonpb.KeyValue{
							{Key: "experience", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "gemini-2.5-pro"}}},
							{Key: "metadata", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_KvlistValue{KvlistValue: &commonpb.KeyValueList{
								Values: []*commonpb.KeyValue{
									{Key: "promptTokenCount", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 10}}},
									{Key: "promptTokenCount", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: -5}}},
								},
							}}}},
						},
					}}},
				}},
			}},
		}},
	}
	dupRes := MapLogs(dupKVReq, testSender, testNow, 0)
	if dupRes.Rejected != 1 || len(dupRes.Records) != 0 || dupRes.Forward != nil {
		failures = append(failures, "duplicate promptTokenCount (10 then -5) in metadata KvlistValue was not rejected")
	}

	// 2. Duplicate key in LogRecord.Attributes and Resource.Attributes must also reject.
	dupAttrReq := &collogs.ExportLogsServiceRequest{
		ResourceLogs: []*logspb.ResourceLogs{{
			ScopeLogs: []*logspb.ScopeLogs{{
				LogRecords: []*logspb.LogRecord{{
					TimeUnixNano: uint64(testNow.UnixNano()),
					EventName:    "businessaicode.inference_response",
					Attributes: []*commonpb.KeyValue{
						{Key: "metadata.promptTokenCount", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: -5}}},
						{Key: "metadata.promptTokenCount", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 10}}},
					},
				}},
			}},
		}},
	}
	if r := MapLogs(dupAttrReq, testSender, testNow, 0); r.Rejected != 1 || len(r.Records) != 0 {
		failures = append(failures, "duplicate key in LogRecord.Attributes was not rejected")
	}

	// 3. Trailing '}' or non-EOF tokens in JSON must return ErrMalformed.
	var req collogs.ExportLogsServiceRequest
	for _, badJSON := range []string{`{"resourceLogs":[]}}`, `{"resourceLogs":[]} extra`, `null`} {
		if err := Unmarshal(KindJSON, []byte(badJSON), &req); !errors.Is(err, ErrMalformed) {
			failures = append(failures, "Unmarshal(KindJSON) accepted malformed input "+badJSON+" without ErrMalformed")
		}
	}

	if len(failures) > 0 {
		t.Fatalf("duplicate-key / JSON decode bugs:\n- %s", strings.Join(failures, "\n- "))
	}
}

func TestRepro_ResourceLogNameHijacksNonBAICEventsAndRecordIDCollision(t *testing.T) {
	var failures []string

	// 1. Resource-level gcp.log_name = ".../inference_response" in a mixed batch must NOT hijack claude_code.user_prompt or other explicit events!
	mixedReq := &collogs.ExportLogsServiceRequest{
		ResourceLogs: []*logspb.ResourceLogs{{
			Resource: &resourcepb.Resource{
				Attributes: []*commonpb.KeyValue{
					{Key: "gcp.log_name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "projects/p/logs/businessaicode.googleapis.com/inference_response"}}},
				},
			},
			ScopeLogs: []*logspb.ScopeLogs{{
				LogRecords: []*logspb.LogRecord{
					{
						TimeUnixNano: uint64(testNow.UnixNano()),
						EventName:    "claude_code.user_prompt",
						Attributes: []*commonpb.KeyValue{
							{Key: "prompt", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "user typed this"}}},
						},
					},
					{
						TimeUnixNano: uint64(testNow.UnixNano()),
						EventName:    "other_service.heartbeat",
					},
				},
			}},
		}},
	}
	mixedRes := MapLogs(mixedReq, testSender, testNow, 0)
	if len(mixedRes.Records) != 0 || mixedRes.Unmapped != 2 {
		failures = append(failures, "resource-level gcp.log_name hijacked non-BAIC events into LLM inference records")
	}

	// 2. Distinct InferenceResponseLog records at the same timestamp with distinct insertId / TraceId / SpanId never collide on RecordID, and ModelID is trimmed.
	trace1 := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	trace2 := []byte{16, 15, 14, 13, 12, 11, 10, 9, 8, 7, 6, 5, 4, 3, 2, 1}
	span1 := []byte{1, 2, 3, 4, 5, 6, 7, 8}
	span2 := []byte{8, 7, 6, 5, 4, 3, 2, 1}
	colReq := &collogs.ExportLogsServiceRequest{
		ResourceLogs: []*logspb.ResourceLogs{{
			ScopeLogs: []*logspb.ScopeLogs{{
				LogRecords: []*logspb.LogRecord{
					{
						TimeUnixNano: uint64(testNow.UnixNano()),
						TraceId:      trace1,
						SpanId:       span1,
						EventName:    "businessaicode.inference_response",
						Attributes: []*commonpb.KeyValue{
							{Key: "gcp.insert_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "ins-1"}}},
							{Key: "experience", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: " gemini-2.5-pro "}}},
							{Key: "labels.trajectory_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "traj-1"}}},
							{Key: "metadata.promptTokenCount", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 100}}},
						},
					},
					{
						TimeUnixNano: uint64(testNow.UnixNano()),
						TraceId:      trace2,
						SpanId:       span1,
						EventName:    "businessaicode.inference_response",
						Attributes: []*commonpb.KeyValue{
							{Key: "gcp.insert_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "ins-2"}}},
							{Key: "experience", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: " gemini-2.5-pro "}}},
							{Key: "labels.trajectory_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "traj-1"}}},
							{Key: "metadata.promptTokenCount", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 200}}},
						},
					},
					{
						TimeUnixNano: uint64(testNow.UnixNano()),
						TraceId:      trace2,
						SpanId:       span2,
						EventName:    "businessaicode.inference_response",
						Attributes: []*commonpb.KeyValue{
							{Key: "gcp.insert_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "ins-2"}}},
							{Key: "experience", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: " gemini-2.5-pro "}}},
							{Key: "labels.trajectory_id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "traj-1"}}},
							{Key: "metadata.promptTokenCount", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 300}}},
						},
					},
				},
			}},
		}},
	}
	colRes := MapLogs(colReq, testSender, testNow, 0)
	if len(colRes.Records) != 3 {
		failures = append(failures, "expected 3 mapped records")
	} else {
		ids := map[string]bool{}
		for _, rec := range colRes.Records {
			if ids[rec.ID] {
				failures = append(failures, "RecordID collision on "+rec.ID)
			}
			ids[rec.ID] = true
			if rec.ModelID != "gemini-2.5-pro" {
				failures = append(failures, "untrimmed experience stored verbatim in ModelID=\""+rec.ModelID+"\"")
			}
		}
	}

	if len(failures) > 0 {
		t.Fatalf("Mixed-batch resource isolation / RecordID / ModelID bugs:\n- %s", strings.Join(failures, "\n- "))
	}
}
