package otlpingest_test

import (
	"strings"
	"testing"
	"time"

	collogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"

	"github.com/vamsiramakrishnan/aiplex/pkg/otlpingest"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func kvStr(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
}

func kvInt(k string, v int64) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: v}}}
}

func TestMapLogsSkillAndAgentInvocationsAreAlwaysSourceReported(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	sender := otlpingest.Sender{
		TenantID:    "tenant-acme",
		PrincipalID: "p-alice",
		CallerKind:  "user",
	}
	digest := "sha256:" + strings.Repeat("b", 64)

	req := &collogs.ExportLogsServiceRequest{
		ResourceLogs: []*logspb.ResourceLogs{{
			Resource: &resourcepb.Resource{
				Attributes: []*commonpb.KeyValue{kvStr("service.name", "branchyard")},
			},
			ScopeLogs: []*logspb.ScopeLogs{{
				LogRecords: []*logspb.LogRecord{
					{
						TimeUnixNano: uint64(now.UnixNano()),
						EventName:    "branchyard.skill_usage",
						Attributes: []*commonpb.KeyValue{
							kvStr("skill_name", "ctx-harness"),
							kvStr("resource_id", "ctx-harness"),
							kvStr("resource_version", "v3"),
							kvStr("resource_digest", digest),
							kvInt("duration_ms", 42),
							kvStr("status", "ok"),
							kvStr("source", "managed"), // spoof attempt MUST be ignored!
							kvStr("parent_request_id", "req_parent_1"),
						},
					},
					{
						TimeUnixNano: uint64(now.Add(time.Millisecond).UnixNano()),
						EventName:    "aiplex.skill_invocation",
						Attributes: []*commonpb.KeyValue{
							kvStr("skill.name", "pstack"),
							kvStr("skill.version", "v1"),
							kvInt("latency_ms", 15),
							kvStr("status", "denied"),
						},
					},
					{
						TimeUnixNano: uint64(now.Add(2 * time.Millisecond).UnixNano()),
						EventName:    "skill_invocation",
						Attributes: []*commonpb.KeyValue{
							kvStr("skill_id", "dstack"),
							kvInt("duration_ms", 80),
						},
					},
					{
						TimeUnixNano: uint64(now.Add(3 * time.Millisecond).UnixNano()),
						EventName:    "aiplex.agent_invocation",
						Attributes: []*commonpb.KeyValue{
							kvStr("agent_id", "reviewer-agent"),
							kvStr("agent_version", "v2"),
							kvStr("agent_digest", digest),
							kvInt("duration_ms", 250),
							kvInt("input_tokens", 120),
							kvInt("output_tokens", 45),
							kvStr("status", "error"),
						},
					},
					{
						TimeUnixNano: uint64(now.Add(4 * time.Millisecond).UnixNano()),
						EventName:    "agent_invocation",
						Attributes: []*commonpb.KeyValue{
							kvStr("gen_ai.agent.id", "planner-agent"),
							kvInt("duration_ms", 95),
						},
					},
					{
						// Missing skill_name and resource_id -> must fail closed and reject!
						TimeUnixNano: uint64(now.Add(5 * time.Millisecond).UnixNano()),
						EventName:    "aiplex.skill_invocation",
						Attributes: []*commonpb.KeyValue{
							kvInt("duration_ms", 10),
						},
					},
				},
			}},
		}},
	}

	res := otlpingest.MapLogs(req, sender, now, usageledger.DefaultRetention)
	if res.Rejected != 1 {
		t.Fatalf("expected 1 rejected record (missing skill_name), got %d (%v)", res.Rejected, res.Errors)
	}
	if len(res.Records) != 5 {
		t.Fatalf("expected 5 mapped records, got %d", len(res.Records))
	}

	// 1: branchyard.skill_usage
	r0 := res.Records[0]
	if r0.Plane != usageledger.PlaneSkills || r0.Source != usageledger.SourceReported {
		t.Fatalf("r0 plane=%q source=%q", r0.Plane, r0.Source)
	}
	if r0.SkillName != "ctx-harness" || r0.ResourceID != "ctx-harness" || r0.ResourceVersion != "v3" || r0.ResourceDigest != digest || r0.LatencyMS != 42 || r0.Status != usageledger.StatusOK || r0.ParentRequestID != "req_parent_1" {
		t.Fatalf("r0 fields mismatch: %+v", r0)
	}

	// 2: aiplex.skill_invocation
	r1 := res.Records[1]
	if r1.Plane != usageledger.PlaneSkills || r1.Source != usageledger.SourceReported || r1.SkillName != "pstack" || r1.Status != usageledger.StatusDenied || r1.LatencyMS != 15 {
		t.Fatalf("r1 fields mismatch: %+v", r1)
	}

	// 3: skill_invocation
	r2 := res.Records[2]
	if r2.Plane != usageledger.PlaneSkills || r2.SkillName != "dstack" || r2.ResourceID != "dstack" {
		t.Fatalf("r2 fields mismatch: %+v", r2)
	}

	// 4: aiplex.agent_invocation
	r3 := res.Records[3]
	if r3.Plane != usageledger.PlaneA2A || r3.Source != usageledger.SourceReported || r3.ResourceID != "reviewer-agent" || r3.ResourceVersion != "v2" || r3.ResourceDigest != digest || r3.Status != usageledger.StatusError || r3.LatencyMS != 250 {
		t.Fatalf("r3 fields mismatch: %+v", r3)
	}
	if r3.Usage == nil || *r3.Usage.InputTokens != 120 || *r3.Usage.OutputTokens != 45 || r3.Usage.CacheReadTokens != nil {
		t.Fatalf("r3 usage mismatch (unknowns must stay nil): %+v", r3.Usage)
	}

	// 5: agent_invocation
	r4 := res.Records[4]
	if r4.Plane != usageledger.PlaneA2A || r4.ResourceID != "planner-agent" || r4.Status != usageledger.StatusOK || r4.Usage != nil {
		t.Fatalf("r4 fields mismatch: %+v", r4)
	}
}
