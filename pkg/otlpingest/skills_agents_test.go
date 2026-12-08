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

func TestNativeHarnessSkillTelemetryMappings(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	sender := otlpingest.Sender{
		TenantID:    "tenant-acme",
		PrincipalID: "p-alice",
		CallerKind:  "user",
	}
	traceBytes := []byte{0x0a, 0xf7, 0x65, 0x19, 0x16, 0xcd, 0x43, 0xdd, 0x84, 0x48, 0xeb, 0x21, 0x1c, 0x80, 0x31, 0x9c}
	spanBytes := []byte{0xb7, 0xad, 0x6b, 0x71, 0x69, 0x20, 0x33, 0x31}

	req := &collogs.ExportLogsServiceRequest{
		ResourceLogs: []*logspb.ResourceLogs{
			{
				Resource: &resourcepb.Resource{
					Attributes: []*commonpb.KeyValue{kvStr("service.name", "claude-code")},
				},
				ScopeLogs: []*logspb.ScopeLogs{{
					LogRecords: []*logspb.LogRecord{
						{
							TimeUnixNano: uint64(now.UnixNano()),
							TraceId:      traceBytes,
							SpanId:       spanBytes,
							EventName:    "claude_code.skill_activated",
							Attributes: []*commonpb.KeyValue{
								kvStr("skill.name", "pstack"),
								kvStr("invocation_trigger", "claude-proactive"),
								kvStr("skill.source", "plugin"),
								kvStr("skill.kind", "workflow"),
								kvStr("plugin.name", "eng-kit"),
								kvStr("marketplace.name", "acme-internal"),
								kvStr("session.id", "sess-1"),
							},
						},
						{
							TimeUnixNano: uint64(now.Add(time.Millisecond).UnixNano()),
							TraceId:      traceBytes,
							SpanId:       spanBytes,
							EventName:    "claude_code.skill_activated",
							Attributes: []*commonpb.KeyValue{
								kvStr("skill.name", "custom_skill"),
								kvStr("invocation_trigger", "user-slash"),
							},
						},
						{
							TimeUnixNano: uint64(now.Add(2 * time.Millisecond).UnixNano()),
							EventName:    "claude_code.plugin_installed",
							Attributes: []*commonpb.KeyValue{
								kvStr("plugin.name", "eng-kit"),
								kvStr("marketplace.name", "acme-internal"),
								kvStr("install.trigger", "cli"),
							},
						},
						{
							TimeUnixNano: uint64(now.Add(3 * time.Millisecond).UnixNano()),
							EventName:    "claude_code.plugin_loaded",
							Attributes: []*commonpb.KeyValue{
								kvStr("plugin.name", "third-party"),
								kvStr("plugin.scope", "community"),
								kvStr("enabled_via", "user-install"),
							},
						},
						{
							TimeUnixNano: uint64(now.Add(4 * time.Millisecond).UnixNano()),
							TraceId:      traceBytes,
							SpanId:       spanBytes,
							EventName:    "claude_code.tool_result",
							Attributes: []*commonpb.KeyValue{
								kvStr("tool_name", "Skill"),
								kvStr("skill.name", "dstack"),
								kvStr("invocation_trigger", "nested-skill"),
								kvStr("tool_parameters", "SECRET_ARG_NEVER_STORED"),
								kvStr("success", "false"),
								kvInt("duration_ms", 25),
							},
						},
						{
							TimeUnixNano: uint64(now.Add(5 * time.Millisecond).UnixNano()),
							EventName:    "claude_code.tool_result",
							Attributes: []*commonpb.KeyValue{
								kvStr("tool_name", "Bash"),
								kvStr("full_command", "echo hi"),
							},
						},
						{
							TimeUnixNano: uint64(now.Add(6 * time.Millisecond).UnixNano()),
							EventName:    "claude_code.api_request",
							Attributes: []*commonpb.KeyValue{
								kvStr("model", "claude-sonnet-4-5"),
								kvStr("skill.name", "pstack"),
								kvInt("input_tokens", 100),
								kvInt("cache_read_tokens", 50),
								kvInt("cache_creation_tokens", 10),
								kvInt("output_tokens", 20),
							},
						},
					},
				}},
			},
			{
				Resource: &resourcepb.Resource{
					Attributes: []*commonpb.KeyValue{kvStr("service.name", "gemini-cli")},
				},
				ScopeLogs: []*logspb.ScopeLogs{{
					LogRecords: []*logspb.LogRecord{
						{
							TimeUnixNano: uint64(now.Add(10 * time.Millisecond).UnixNano()),
							EventName:    "gemini_cli.tool_call",
							Attributes: []*commonpb.KeyValue{
								kvStr("function_name", "activate_skill"),
								kvStr("gen_ai.skill.name", "ctx-harness"),
								kvStr("gen_ai.skill.id", "ctx-harness"),
								kvStr("gen_ai.skill.trigger", "explicit"),
								kvInt("duration_ms", 18),
							},
						},
						{
							TimeUnixNano: uint64(now.Add(11 * time.Millisecond).UnixNano()),
							EventName:    "gemini_cli.tool_call",
							Attributes: []*commonpb.KeyValue{
								kvStr("function_name", "read_file"),
							},
						},
						{
							TimeUnixNano: uint64(now.Add(12 * time.Millisecond).UnixNano()),
							EventName:    "gen_ai.skill.activated",
							Attributes: []*commonpb.KeyValue{
								kvStr("gen_ai.skill.name", "architect"),
								kvStr("gen_ai.skill.version", "v2"),
							},
						},
					},
				}},
			},
			{
				Resource: &resourcepb.Resource{
					Attributes: []*commonpb.KeyValue{kvStr("service.name", "codex")},
				},
				ScopeLogs: []*logspb.ScopeLogs{{
					LogRecords: []*logspb.LogRecord{{
						TimeUnixNano: uint64(now.Add(20 * time.Millisecond).UnixNano()),
						EventName:    "codex.skill_invocation",
						Attributes: []*commonpb.KeyValue{
							kvStr("skill_name", "security-review"),
							kvStr("invoke_type", "implicit"),
						},
					}},
				}},
			},
		},
	}

	res := otlpingest.MapLogs(req, sender, now, usageledger.DefaultRetention)
	if res.Rejected != 0 || res.Unmapped != 2 || len(res.Records) != 9 {
		t.Fatalf("records=%d rejected=%d unmapped=%d errors=%v", len(res.Records), res.Rejected, res.Unmapped, res.Errors)
	}

	// 0: claude_code.skill_activated (pstack)
	r0 := res.Records[0]
	if r0.Plane != usageledger.PlaneSkills || r0.Harness != otlpingest.HarnessClaudeCode || r0.SkillName != "pstack" || r0.TraceID != "0af7651916cd43dd8448eb211c80319c" {
		t.Fatalf("r0 mismatch: %+v", r0)
	}
	if r0.ReportedAttributes["skill_event"] != "activated" || r0.ReportedAttributes["trigger"] != "proactive" || r0.ReportedAttributes["plugin_name"] != "eng-kit" || r0.ReportedAttributes["redacted"] != "" {
		t.Fatalf("r0 attrs mismatch: %+v", r0.ReportedAttributes)
	}

	// 1: redacted custom_skill
	r1 := res.Records[1]
	if r1.SkillName != "custom_skill" || r1.ReportedAttributes["trigger"] != "explicit" || r1.ReportedAttributes["redacted"] != "true" {
		t.Fatalf("r1 redacted mismatch: %+v attrs=%+v", r1, r1.ReportedAttributes)
	}

	// 2 & 3: plugin_installed & plugin_loaded
	if res.Records[2].ReportedAttributes["skill_event"] != "plugin_installed" || res.Records[2].ReportedAttributes["install_trigger"] != "cli" {
		t.Fatalf("r2 plugin_installed mismatch: %+v", res.Records[2].ReportedAttributes)
	}
	if res.Records[3].ReportedAttributes["skill_event"] != "plugin_loaded" || res.Records[3].ReportedAttributes["redacted"] != "true" {
		t.Fatalf("r3 plugin_loaded mismatch: %+v", res.Records[3].ReportedAttributes)
	}

	// 4: Skill tool_result failure with no tool_parameters leak
	r4 := res.Records[4]
	if r4.Plane != usageledger.PlaneSkills || r4.SkillName != "dstack" || r4.Status != usageledger.StatusError || r4.ErrorClass != "tool_error" || r4.ReportedAttributes["trigger"] != "nested" {
		t.Fatalf("r4 Skill tool_result mismatch: %+v attrs=%+v", r4, r4.ReportedAttributes)
	}
	if r4.ReportedAttributes["tool_parameters"] != "" {
		t.Fatalf("tool_parameters leaked: %+v", r4.ReportedAttributes)
	}

	// 5: api_request with skill.name
	r5 := res.Records[5]
	if r5.Plane != usageledger.PlaneLLM || r5.SkillName != "pstack" || r5.ReportedAttributes["skill_name"] != "pstack" {
		t.Fatalf("r5 api_request skill mismatch: %+v attrs=%+v", r5, r5.ReportedAttributes)
	}

	// 6: gemini_cli.tool_call activate_skill
	r6 := res.Records[6]
	if r6.Plane != usageledger.PlaneSkills || r6.Harness != otlpingest.HarnessGeminiCLI || r6.SkillName != "ctx-harness" || r6.ReportedAttributes["trigger"] != "explicit" {
		t.Fatalf("r6 gemini skill tool mismatch: %+v attrs=%+v", r6, r6.ReportedAttributes)
	}

	// 7: gen_ai.skill.activated preserves unknown trigger as absent
	r7 := res.Records[7]
	if r7.Plane != usageledger.PlaneSkills || r7.Harness != otlpingest.HarnessGeminiCLI || r7.SkillName != "architect" || r7.ReportedAttributes["trigger"] != "" {
		t.Fatalf("r7 gen_ai.skill.activated mismatch: %+v attrs=%+v", r7, r7.ReportedAttributes)
	}

	// 8: codex.skill_invocation implicit -> proactive
	r8 := res.Records[8]
	if r8.Plane != usageledger.PlaneSkills || r8.Harness != otlpingest.HarnessCodex || r8.SkillName != "security-review" || r8.ReportedAttributes["trigger"] != "proactive" {
		t.Fatalf("r8 codex.skill_invocation mismatch: %+v attrs=%+v", r8, r8.ReportedAttributes)
	}
}
