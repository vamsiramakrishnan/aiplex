package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

func TestThinkingEffortBoundsGemini(t *testing.T) {
	textBinding := QuotaBinding{Profile: quotaProfileGemini, OperationID: "models.generateContent", Model: "gemini-2.5-pro"}
	agenticBinding := QuotaBinding{Profile: quotaProfileGeminiAgentic, OperationID: "models.generateContent", Model: "gemini-2.5-pro"}

	for _, level := range []string{"MINIMAL", "LOW", "MEDIUM", "HIGH"} {
		bodyCamel := `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":16,"thinkingConfig":{"thinkingLevel":"` + level + `","includeThoughts":true}}}`
		if out, err := quotaGeminiTextOutput(textBinding, []byte(bodyCamel)); err != nil || out != 16 {
			t.Fatalf("gemini-text valid thinkingLevel %s failed: out=%d err=%v", level, out, err)
		}
		if out, err := quotaGeminiAgenticOutput(agenticBinding, []byte(bodyCamel)); err != nil || out != 16 {
			t.Fatalf("gemini-agentic-text valid thinkingLevel %s failed: out=%d err=%v", level, out, err)
		}
		bodySnake := `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generation_config":{"max_output_tokens":16,"thinking_config":{"thinking_level":"` + level + `","include_thoughts":true}}}`
		if out, err := quotaGeminiAgenticOutput(agenticBinding, []byte(bodySnake)); err != nil || out != 16 {
			t.Fatalf("gemini-agentic-text valid snake thinking_level %s failed: out=%d err=%v", level, out, err)
		}
		if out, err := quotaGeminiTextOutput(textBinding, []byte(bodySnake)); err == nil {
			t.Fatalf("gemini-text unexpectedly accepted snake_case payload: out=%d", out)
		}
	}

	// Valid integer thinking budgets within maxOutputTokens remain supported.
	for _, tc := range []struct {
		name  string
		body  string
		snake bool
	}{
		{"zero_budget", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":16,"thinkingConfig":{"thinkingBudget":0}}}`, false},
		{"bounded_budget", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":16,"thinkingConfig":{"thinkingBudget":16,"includeThoughts":false}}}`, false},
		{"snake_budget", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generation_config":{"max_output_tokens":16,"thinking_config":{"thinking_budget":8}}}`, true},
	} {
		if !tc.snake {
			if out, err := quotaGeminiTextOutput(textBinding, []byte(tc.body)); err != nil || out != 16 {
				t.Fatalf("gemini-text %s failed: out=%d err=%v", tc.name, out, err)
			}
		}
		if out, err := quotaGeminiAgenticOutput(agenticBinding, []byte(tc.body)); err != nil || out != 16 {
			t.Fatalf("gemini-agentic-text %s failed: out=%d err=%v", tc.name, out, err)
		}
	}

	invalidBoth := []struct {
		name string
		body string
	}{
		{"unspecified", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":16,"thinkingConfig":{"thinkingLevel":"THINKING_LEVEL_UNSPECIFIED"}}}`},
		{"lowercase_high", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":16,"thinkingConfig":{"thinkingLevel":"high"}}}`},
		{"lowercase_minimal", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":16,"thinkingConfig":{"thinkingLevel":"minimal"}}}`},
		{"xhigh_unsupported", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":16,"thinkingConfig":{"thinkingLevel":"XHIGH"}}}`},
		{"ultra_unknown", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":16,"thinkingConfig":{"thinkingLevel":"ULTRA"}}}`},
		{"empty_string", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":16,"thinkingConfig":{"thinkingLevel":""}}}`},
		{"padded_string", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":16,"thinkingConfig":{"thinkingLevel":" HIGH"}}}`},
		{"null_level", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":16,"thinkingConfig":{"thinkingLevel":null}}}`},
		{"numeric_level", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":16,"thinkingConfig":{"thinkingLevel":3}}}`},
		{"bool_level", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":16,"thinkingConfig":{"thinkingLevel":true}}}`},
		{"object_level", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":16,"thinkingConfig":{"thinkingLevel":{}}}}`},
		{"null_thinkingConfig", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":16,"thinkingConfig":null}}`},
		{"unknown_field", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":16,"thinkingConfig":{"thinkingLevel":"HIGH","extra":true}}}`},
		{"budget_and_level_conflict", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":16,"thinkingConfig":{"thinkingBudget":8,"thinkingLevel":"LOW"}}}`},
		{"zero_budget_and_level_conflict", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":16,"thinkingConfig":{"thinkingBudget":0,"thinkingLevel":"MINIMAL"}}}`},
		{"budget_exceeds_output", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":16,"thinkingConfig":{"thinkingBudget":17}}}`},
		{"negative_budget", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":16,"thinkingConfig":{"thinkingBudget":-1}}}`},
		{"missing_maxOutputTokens_with_level", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"thinkingConfig":{"thinkingLevel":"HIGH"}}}`},
		{"zero_maxOutputTokens_with_level", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":0,"thinkingConfig":{"thinkingLevel":"HIGH"}}}`},
	}
	for _, tc := range invalidBoth {
		if out, err := quotaGeminiTextOutput(textBinding, []byte(tc.body)); err == nil {
			t.Errorf("gemini-text %s: expected error, got out=%d", tc.name, out)
		}
		if out, err := quotaGeminiAgenticOutput(agenticBinding, []byte(tc.body)); err == nil {
			t.Errorf("gemini-agentic-text %s: expected error, got out=%d", tc.name, out)
		}
	}

	invalidAgenticOnly := []struct {
		name string
		body string
	}{
		{"dup_thinkingLevel", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":16,"thinkingConfig":{"thinkingLevel":"HIGH","thinking_level":"HIGH"}}}`},
		{"dup_thinkingLevel_null", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":16,"thinkingConfig":{"thinkingLevel":"HIGH","thinking_level":null}}}`},
		{"mixed_budget_camel_level_snake", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":16,"thinkingConfig":{"thinkingBudget":4,"thinking_level":"LOW"}}}`},
		{"mixed_budget_snake_level_camel", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":16,"thinkingConfig":{"thinking_budget":4,"thinkingLevel":"LOW"}}}`},
		{"snake_level_invalid", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generation_config":{"max_output_tokens":16,"thinking_config":{"thinking_level":"low"}}}`},
		{"snake_level_null", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generation_config":{"max_output_tokens":16,"thinking_config":{"thinking_level":null}}}`},
	}
	for _, tc := range invalidAgenticOnly {
		if out, err := quotaGeminiAgenticOutput(agenticBinding, []byte(tc.body)); err == nil {
			t.Errorf("gemini-agentic-text %s: expected error, got out=%d", tc.name, out)
		}
	}
}

func TestThinkingEffortBoundsGeminiInteraction(t *testing.T) {
	bindings := []QuotaBinding{
		{Profile: quotaProfileInteraction, OperationID: "interaction.create", Model: "model-v1"},
		{Profile: quotaProfileInteraction, OperationID: "gemini.interactions.create", Model: "model-v1"},
	}

	for _, b := range bindings {
		for _, level := range []string{"MINIMAL", "LOW", "MEDIUM", "HIGH"} {
			snake := `{"model":"model-v1","input":"hello","system_instruction":"be brief","generation_config":{"max_output_tokens":12,"top_p":0.9,"thinking_level":"` + level + `"},"store":false}`
			if out, err := quotaProviderTextOutput(b, []byte(snake)); err != nil || out != 12 {
				t.Fatalf("%s snake thinking_level %s failed: out=%d err=%v", b.OperationID, level, out, err)
			}
			camel := `{"model":"model-v1","input":"hello","systemInstruction":"be brief","generationConfig":{"maxOutputTokens":12,"topP":0.9,"thinkingLevel":"` + level + `"},"store":false}`
			if out, err := quotaProviderTextOutput(b, []byte(camel)); err != nil || out != 12 {
				t.Fatalf("%s camel thinkingLevel %s failed: out=%d err=%v", b.OperationID, level, out, err)
			}
		}

		invalid := []struct {
			name string
			body string
		}{
			{"thinking_level_null", `{"model":"model-v1","input":"hello","generation_config":{"max_output_tokens":12,"thinking_level":null},"store":false}`},
			{"thinkingLevel_null", `{"model":"model-v1","input":"hello","generationConfig":{"maxOutputTokens":12,"thinkingLevel":null},"store":false}`},
			{"thinking_level_lowercase", `{"model":"model-v1","input":"hello","generation_config":{"max_output_tokens":12,"thinking_level":"high"},"store":false}`},
			{"thinking_level_unspecified", `{"model":"model-v1","input":"hello","generation_config":{"max_output_tokens":12,"thinking_level":"THINKING_LEVEL_UNSPECIFIED"},"store":false}`},
			{"thinking_level_unknown", `{"model":"model-v1","input":"hello","generation_config":{"max_output_tokens":12,"thinking_level":"ULTRA"},"store":false}`},
			{"thinking_level_number", `{"model":"model-v1","input":"hello","generation_config":{"max_output_tokens":12,"thinking_level":2},"store":false}`},
			{"generation_config_null", `{"model":"model-v1","input":"hello","generation_config":null,"store":false}`},
			{"generationConfig_null", `{"model":"model-v1","input":"hello","generationConfig":null,"store":false}`},
			{"dup_generation_config", `{"model":"model-v1","input":"hello","generation_config":{"max_output_tokens":12},"generationConfig":{"maxOutputTokens":12},"store":false}`},
			{"dup_system_instruction", `{"model":"model-v1","input":"hello","system_instruction":"a","systemInstruction":"b","generation_config":{"max_output_tokens":12},"store":false}`},
			{"dup_thinking_level", `{"model":"model-v1","input":"hello","generation_config":{"max_output_tokens":12,"thinking_level":"LOW","thinkingLevel":"HIGH"},"store":false}`},
			{"dup_max_output_tokens", `{"model":"model-v1","input":"hello","generation_config":{"max_output_tokens":12,"maxOutputTokens":12},"store":false}`},
			{"dup_top_p", `{"model":"model-v1","input":"hello","generation_config":{"max_output_tokens":12,"top_p":0.5,"topP":0.5},"store":false}`},
			{"missing_max_output_tokens", `{"model":"model-v1","input":"hello","generation_config":{"thinking_level":"HIGH"},"store":false}`},
		}
		for _, tc := range invalid {
			if out, err := quotaProviderTextOutput(b, []byte(tc.body)); err == nil {
				t.Errorf("%s %s: expected fail-closed error, got out=%d", b.OperationID, tc.name, out)
			}
		}
	}
}

func TestThinkingEffortBoundsAnthropic(t *testing.T) {
	textBinding := QuotaBinding{Profile: quotaProfileAnthropic, OperationID: "anthropic.messages", Model: "claude-sonnet-4-6"}
	agenticBinding := QuotaBinding{Profile: quotaProfileAnthropicAgentic, OperationID: "anthropic.messages", Model: "claude-sonnet-4-6"}

	validBoth := []struct {
		name string
		body string
	}{
		{"enabled_budget", `{"model":"claude-sonnet-4-6","max_tokens":16,"thinking":{"type":"enabled","budget_tokens":8},"messages":[{"role":"user","content":"hi"}]}`},
		{"disabled", `{"model":"claude-sonnet-4-6","max_tokens":16,"thinking":{"type":"disabled"},"messages":[{"role":"user","content":"hi"}]}`},
		{"adaptive", `{"model":"claude-sonnet-4-6","max_tokens":16,"thinking":{"type":"adaptive"},"messages":[{"role":"user","content":"hi"}]}`},
		{"effort_low", `{"model":"claude-sonnet-4-6","max_tokens":16,"output_config":{"effort":"low"},"messages":[{"role":"user","content":"hi"}]}`},
		{"effort_medium", `{"model":"claude-sonnet-4-6","max_tokens":16,"output_config":{"effort":"medium"},"messages":[{"role":"user","content":"hi"}]}`},
		{"effort_high", `{"model":"claude-sonnet-4-6","max_tokens":16,"output_config":{"effort":"high"},"messages":[{"role":"user","content":"hi"}]}`},
		{"effort_max", `{"model":"claude-sonnet-4-6","max_tokens":16,"thinking":{"type":"adaptive"},"output_config":{"effort":"max"},"messages":[{"role":"user","content":"hi"}]}`},
		{"empty_output_config", `{"model":"claude-sonnet-4-6","max_tokens":16,"output_config":{},"messages":[{"role":"user","content":"hi"}]}`},
	}
	for _, tc := range validBoth {
		if out, err := quotaProviderTextOutput(textBinding, []byte(tc.body)); err != nil || out != 16 {
			t.Fatalf("anthropic-text %s failed: out=%d err=%v", tc.name, out, err)
		}
		if out, err := quotaAgenticTextOutput(agenticBinding, []byte(tc.body)); err != nil || out != 16 {
			t.Fatalf("anthropic-agentic-text %s failed: out=%d err=%v", tc.name, out, err)
		}
	}

	// Structured JSON schema output_config.format is permitted on agentic, rejected on strict text.
	agenticFormat := `{"model":"claude-sonnet-4-6","max_tokens":16,"thinking":{"type":"adaptive"},"output_config":{"effort":"high","format":{"type":"json_schema","schema":{"type":"object","properties":{"ok":{"type":"boolean"}}}}},"messages":[{"role":"user","content":"hi"}]}`
	if out, err := quotaAgenticTextOutput(agenticBinding, []byte(agenticFormat)); err != nil || out != 16 {
		t.Fatalf("anthropic-agentic-text output_config.format failed: out=%d err=%v", out, err)
	}
	if out, err := quotaProviderTextOutput(textBinding, []byte(agenticFormat)); err == nil {
		t.Errorf("anthropic-text unexpectedly accepted output_config.format: out=%d", out)
	}

	invalidBoth := []struct {
		name string
		body string
	}{
		{"thinking_null", `{"model":"claude-sonnet-4-6","max_tokens":16,"thinking":null,"messages":[{"role":"user","content":"hi"}]}`},
		{"thinking_type_null", `{"model":"claude-sonnet-4-6","max_tokens":16,"thinking":{"type":null},"messages":[{"role":"user","content":"hi"}]}`},
		{"thinking_disabled_with_budget", `{"model":"claude-sonnet-4-6","max_tokens":16,"thinking":{"type":"disabled","budget_tokens":4},"messages":[{"role":"user","content":"hi"}]}`},
		{"thinking_disabled_with_null_budget", `{"model":"claude-sonnet-4-6","max_tokens":16,"thinking":{"type":"disabled","budget_tokens":null},"messages":[{"role":"user","content":"hi"}]}`},
		{"thinking_adaptive_with_budget", `{"model":"claude-sonnet-4-6","max_tokens":16,"thinking":{"type":"adaptive","budget_tokens":4},"messages":[{"role":"user","content":"hi"}]}`},
		{"thinking_adaptive_with_null_budget", `{"model":"claude-sonnet-4-6","max_tokens":16,"thinking":{"type":"adaptive","budget_tokens":null},"messages":[{"role":"user","content":"hi"}]}`},
		{"thinking_enabled_over_max", `{"model":"claude-sonnet-4-6","max_tokens":16,"thinking":{"type":"enabled","budget_tokens":17},"messages":[{"role":"user","content":"hi"}]}`},
		{"thinking_enabled_zero", `{"model":"claude-sonnet-4-6","max_tokens":16,"thinking":{"type":"enabled","budget_tokens":0},"messages":[{"role":"user","content":"hi"}]}`},
		{"output_config_null", `{"model":"claude-sonnet-4-6","max_tokens":16,"output_config":null,"messages":[{"role":"user","content":"hi"}]}`},
		{"output_config_array", `{"model":"claude-sonnet-4-6","max_tokens":16,"output_config":[],"messages":[{"role":"user","content":"hi"}]}`},
		{"output_config_unknown_key", `{"model":"claude-sonnet-4-6","max_tokens":16,"output_config":{"effort":"high","extra":true},"messages":[{"role":"user","content":"hi"}]}`},
		{"output_config_effort_null", `{"model":"claude-sonnet-4-6","max_tokens":16,"output_config":{"effort":null},"messages":[{"role":"user","content":"hi"}]}`},
		{"output_config_effort_empty", `{"model":"claude-sonnet-4-6","max_tokens":16,"output_config":{"effort":""},"messages":[{"role":"user","content":"hi"}]}`},
		{"output_config_effort_xhigh", `{"model":"claude-sonnet-4-6","max_tokens":16,"output_config":{"effort":"xhigh"},"messages":[{"role":"user","content":"hi"}]}`},
		{"output_config_effort_minimal", `{"model":"claude-sonnet-4-6","max_tokens":16,"output_config":{"effort":"minimal"},"messages":[{"role":"user","content":"hi"}]}`},
		{"output_config_effort_upper", `{"model":"claude-sonnet-4-6","max_tokens":16,"output_config":{"effort":"HIGH"},"messages":[{"role":"user","content":"hi"}]}`},
		{"output_config_effort_number", `{"model":"claude-sonnet-4-6","max_tokens":16,"output_config":{"effort":1},"messages":[{"role":"user","content":"hi"}]}`},
		{"missing_max_tokens", `{"model":"claude-sonnet-4-6","thinking":{"type":"adaptive"},"output_config":{"effort":"max"},"messages":[{"role":"user","content":"hi"}]}`},
	}
	for _, tc := range invalidBoth {
		if out, err := quotaProviderTextOutput(textBinding, []byte(tc.body)); err == nil {
			t.Errorf("anthropic-text %s: expected fail-closed error, got out=%d", tc.name, out)
		}
		if out, err := quotaAgenticTextOutput(agenticBinding, []byte(tc.body)); err == nil {
			t.Errorf("anthropic-agentic-text %s: expected fail-closed error, got out=%d", tc.name, out)
		}
	}

	invalidAgenticFormat := []struct {
		name string
		body string
	}{
		{"format_null", `{"model":"claude-sonnet-4-6","max_tokens":16,"output_config":{"format":null},"messages":[{"role":"user","content":"hi"}]}`},
		{"format_empty", `{"model":"claude-sonnet-4-6","max_tokens":16,"output_config":{"format":{}},"messages":[{"role":"user","content":"hi"}]}`},
		{"format_wrong_type", `{"model":"claude-sonnet-4-6","max_tokens":16,"output_config":{"format":{"type":"text"}},"messages":[{"role":"user","content":"hi"}]}`},
		{"format_missing_schema", `{"model":"claude-sonnet-4-6","max_tokens":16,"output_config":{"format":{"type":"json_schema"}},"messages":[{"role":"user","content":"hi"}]}`},
		{"format_null_schema", `{"model":"claude-sonnet-4-6","max_tokens":16,"output_config":{"format":{"type":"json_schema","schema":null}},"messages":[{"role":"user","content":"hi"}]}`},
		{"format_unknown_field", `{"model":"claude-sonnet-4-6","max_tokens":16,"output_config":{"format":{"type":"json_schema","schema":{"type":"object"},"extra":1}},"messages":[{"role":"user","content":"hi"}]}`},
	}
	for _, tc := range invalidAgenticFormat {
		if out, err := quotaAgenticTextOutput(agenticBinding, []byte(tc.body)); err == nil {
			t.Errorf("anthropic-agentic-text %s: expected fail-closed error, got out=%d", tc.name, out)
		}
	}
}

func TestThinkingEffortBoundsOpenAI(t *testing.T) {
	chatBindings := []QuotaBinding{
		{Profile: quotaProfileOpenAI, OperationID: "openai.chat-completions", Model: "gpt-5.4"},
		{Profile: quotaProfileVertexOpenAI, OperationID: "openai.chat-completions", Model: "gpt-5.4"},
	}
	chatAgentic := QuotaBinding{Profile: quotaProfileOpenAIAgentic, OperationID: "openai.chat-completions", Model: "gpt-5.4"}

	for _, effort := range []string{"none", "minimal", "low", "medium", "high", "xhigh"} {
		body := `{"model":"gpt-5.4","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":24,"reasoning_effort":"` + effort + `"}`
		for _, b := range chatBindings {
			if out, err := quotaProviderTextOutput(b, []byte(body)); err != nil || out != 24 {
				t.Fatalf("%s reasoning_effort %s failed: out=%d err=%v", b.Profile, effort, out, err)
			}
		}
		if out, err := quotaAgenticTextOutput(chatAgentic, []byte(body)); err != nil || out != 24 {
			t.Fatalf("openai-agentic-text chat reasoning_effort %s failed: out=%d err=%v", effort, out, err)
		}
	}

	invalidChat := []struct {
		name string
		body string
	}{
		{"null", `{"model":"gpt-5.4","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":24,"reasoning_effort":null}`},
		{"empty", `{"model":"gpt-5.4","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":24,"reasoning_effort":""}`},
		{"max", `{"model":"gpt-5.4","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":24,"reasoning_effort":"max"}`},
		{"uppercase", `{"model":"gpt-5.4","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":24,"reasoning_effort":"HIGH"}`},
		{"number", `{"model":"gpt-5.4","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":24,"reasoning_effort":2}`},
		{"missing_cap", `{"model":"gpt-5.4","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"xhigh"}`},
	}
	for _, tc := range invalidChat {
		for _, b := range chatBindings {
			if out, err := quotaProviderTextOutput(b, []byte(tc.body)); err == nil {
				t.Errorf("%s chat %s: expected error, got out=%d", b.Profile, tc.name, out)
			}
		}
		if out, err := quotaAgenticTextOutput(chatAgentic, []byte(tc.body)); err == nil {
			t.Errorf("openai-agentic-text chat %s: expected error, got out=%d", tc.name, out)
		}
	}

	respText := QuotaBinding{Profile: quotaProfileOpenAI, OperationID: "openai.v1.responses", Model: "gpt-5.4"}
	respWS := QuotaBinding{Profile: quotaProfileOpenAI, OperationID: "openai.v1.responses-websocket", Model: "gpt-5.4"}
	respAgentic := QuotaBinding{Profile: quotaProfileOpenAIAgentic, OperationID: "openai.v1.responses", Model: "gpt-5.4"}
	respAgenticWS := QuotaBinding{Profile: quotaProfileOpenAIAgentic, OperationID: "openai.v1.responses-websocket", Model: "gpt-5.4"}

	validResp := []string{
		`{"model":"gpt-5.4","input":"hi","max_output_tokens":24,"store":false,"reasoning":{}}`,
		`{"model":"gpt-5.4","input":"hi","max_output_tokens":24,"store":false,"reasoning":{"effort":"none"}}`,
		`{"model":"gpt-5.4","input":"hi","max_output_tokens":24,"store":false,"reasoning":{"effort":"minimal","summary":"auto"}}`,
		`{"model":"gpt-5.4","input":"hi","max_output_tokens":24,"store":false,"reasoning":{"effort":"xhigh","summary":"concise"}}`,
		`{"model":"gpt-5.4","input":"hi","max_output_tokens":24,"store":false,"reasoning":{"effort":"high","generate_summary":"detailed"}}`,
	}
	for _, body := range validResp {
		if out, err := quotaProviderTextOutput(respText, []byte(body)); err != nil || out != 24 {
			t.Fatalf("openai-text responses valid %s failed: out=%d err=%v", body, out, err)
		}
		if out, err := quotaAgenticTextOutput(respAgentic, []byte(body)); err != nil || out != 24 {
			t.Fatalf("openai-agentic-text responses valid %s failed: out=%d err=%v", body, out, err)
		}
		wsBody := `{"type":"response.create",` + body[1:]
		if out, err := quotaProviderTextOutput(respWS, []byte(wsBody)); err != nil || out != 24 {
			t.Fatalf("openai-text responses-ws valid %s failed: out=%d err=%v", wsBody, out, err)
		}
		if out, err := quotaAgenticTextOutput(respAgenticWS, []byte(wsBody)); err != nil || out != 24 {
			t.Fatalf("openai-agentic-text responses-ws valid %s failed: out=%d err=%v", wsBody, out, err)
		}
	}

	invalidResp := []struct {
		name string
		body string
	}{
		{"reasoning_null", `{"model":"gpt-5.4","input":"hi","max_output_tokens":24,"store":false,"reasoning":null}`},
		{"reasoning_string", `{"model":"gpt-5.4","input":"hi","max_output_tokens":24,"store":false,"reasoning":"high"}`},
		{"reasoning_array", `{"model":"gpt-5.4","input":"hi","max_output_tokens":24,"store":false,"reasoning":[]}`},
		{"reasoning_unknown_key", `{"model":"gpt-5.4","input":"hi","max_output_tokens":24,"store":false,"reasoning":{"effort":"high","budget":100}}`},
		{"effort_null", `{"model":"gpt-5.4","input":"hi","max_output_tokens":24,"store":false,"reasoning":{"effort":null}}`},
		{"effort_max", `{"model":"gpt-5.4","input":"hi","max_output_tokens":24,"store":false,"reasoning":{"effort":"max"}}`},
		{"effort_upper", `{"model":"gpt-5.4","input":"hi","max_output_tokens":24,"store":false,"reasoning":{"effort":"XHIGH"}}`},
		{"summary_null", `{"model":"gpt-5.4","input":"hi","max_output_tokens":24,"store":false,"reasoning":{"summary":null}}`},
		{"summary_invalid", `{"model":"gpt-5.4","input":"hi","max_output_tokens":24,"store":false,"reasoning":{"summary":"full"}}`},
		{"generate_summary_null", `{"model":"gpt-5.4","input":"hi","max_output_tokens":24,"store":false,"reasoning":{"generate_summary":null}}`},
		{"generate_summary_bool", `{"model":"gpt-5.4","input":"hi","max_output_tokens":24,"store":false,"reasoning":{"generate_summary":true}}`},
		{"generate_summary_invalid", `{"model":"gpt-5.4","input":"hi","max_output_tokens":24,"store":false,"reasoning":{"generate_summary":"brief"}}`},
		{"missing_cap", `{"model":"gpt-5.4","input":"hi","store":false,"reasoning":{"effort":"xhigh"}}`},
	}
	for _, tc := range invalidResp {
		if out, err := quotaProviderTextOutput(respText, []byte(tc.body)); err == nil {
			t.Errorf("openai-text responses %s: expected error, got out=%d", tc.name, out)
		}
		if out, err := quotaAgenticTextOutput(respAgentic, []byte(tc.body)); err == nil {
			t.Errorf("openai-agentic-text responses %s: expected error, got out=%d", tc.name, out)
		}
		wsBody := `{"type":"response.create",` + tc.body[1:]
		if out, err := quotaProviderTextOutput(respWS, []byte(wsBody)); err == nil {
			t.Errorf("openai-text responses-ws %s: expected error, got out=%d", tc.name, out)
		}
		if out, err := quotaAgenticTextOutput(respAgenticWS, []byte(wsBody)); err == nil {
			t.Errorf("openai-agentic-text responses-ws %s: expected error, got out=%d", tc.name, out)
		}
	}
}

func TestThinkingEffortBoundsBedrockConverse(t *testing.T) {
	converseAgentic := QuotaBinding{Profile: quotaProfileBedrockConverseAgentic, OperationID: "bedrock.converse", Model: "claude-bedrock"}

	valid := []struct {
		name string
		body string
	}{
		{"enabled_budget", `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":16},"additionalModelRequestFields":{"thinking":{"type":"enabled","budget_tokens":8}}}`},
		{"disabled", `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":16},"additionalModelRequestFields":{"thinking":{"type":"disabled"}}}`},
		{"adaptive", `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":16},"additionalModelRequestFields":{"thinking":{"type":"adaptive"}}}`},
		{"output_config_low", `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":16},"additionalModelRequestFields":{"output_config":{"effort":"low"}}}`},
		{"output_config_medium", `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":16},"additionalModelRequestFields":{"output_config":{"effort":"medium"}}}`},
		{"output_config_high", `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":16},"additionalModelRequestFields":{"output_config":{"effort":"high"}}}`},
		{"adaptive_and_max", `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":16},"additionalModelRequestFields":{"thinking":{"type":"adaptive"},"output_config":{"effort":"max"}}}`},
	}
	for _, tc := range valid {
		if out, err := quotaAgenticTextOutput(converseAgentic, []byte(tc.body)); err != nil || out != 16 {
			t.Fatalf("bedrock-converse-agentic-text %s failed: out=%d err=%v", tc.name, out, err)
		}
	}

	invalid := []struct {
		name string
		body string
	}{
		{"additional_null", `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":16},"additionalModelRequestFields":null}`},
		{"thinking_null", `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":16},"additionalModelRequestFields":{"thinking":null}}`},
		{"thinking_type_null", `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":16},"additionalModelRequestFields":{"thinking":{"type":null}}}`},
		{"disabled_with_budget", `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":16},"additionalModelRequestFields":{"thinking":{"type":"disabled","budget_tokens":4}}}`},
		{"disabled_with_null_budget", `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":16},"additionalModelRequestFields":{"thinking":{"type":"disabled","budget_tokens":null}}}`},
		{"adaptive_with_budget", `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":16},"additionalModelRequestFields":{"thinking":{"type":"adaptive","budget_tokens":4}}}`},
		{"adaptive_with_null_budget", `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":16},"additionalModelRequestFields":{"thinking":{"type":"adaptive","budget_tokens":null}}}`},
		{"enabled_exceeds_maxTokens", `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":16},"additionalModelRequestFields":{"thinking":{"type":"enabled","budget_tokens":17}}}`},
		{"output_config_null", `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":16},"additionalModelRequestFields":{"output_config":null}}`},
		{"output_config_unknown_key", `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":16},"additionalModelRequestFields":{"output_config":{"effort":"high","extra":1}}}`},
		{"output_config_format_rejected", `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":16},"additionalModelRequestFields":{"output_config":{"format":{"type":"json_schema","schema":{"type":"object"}}}}}`},
		{"output_config_effort_null", `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":16},"additionalModelRequestFields":{"output_config":{"effort":null}}}`},
		{"output_config_effort_xhigh", `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":16},"additionalModelRequestFields":{"output_config":{"effort":"xhigh"}}}`},
		{"output_config_effort_upper", `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":16},"additionalModelRequestFields":{"output_config":{"effort":"HIGH"}}}`},
		{"missing_maxTokens", `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{},"additionalModelRequestFields":{"thinking":{"type":"adaptive"},"output_config":{"effort":"max"}}}`},
	}
	for _, tc := range invalid {
		if out, err := quotaAgenticTextOutput(converseAgentic, []byte(tc.body)); err == nil {
			t.Errorf("bedrock-converse-agentic-text %s: expected fail-closed error, got out=%d", tc.name, out)
		}
	}
}

func TestThinkingEffortBoundsQuotaHostAdmissionAndQuarantine(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	identity := quotaHostTestIdentity(t, now, nil)

	geminiMeters := map[string]string{
		"requests": "requests", "uncached_input_tokens": "uncached_input_tokens",
		"cached_tokens": "cached_tokens", "output_tokens": "output_tokens", "thought_tokens": "thought_tokens",
	}
	stdMeters := map[string]string{
		"requests": "requests", "uncached_input_tokens": "uncached_input_tokens",
		"cached_tokens": "cached_tokens", "output_tokens": "output_tokens",
	}

	makePolicy := func() quotaplex.Policy {
		return quotaplex.Policy{
			Version: quotaplex.Version, TenantID: "tenant", ID: "thinking-bounds", Revision: 1, EffectiveAt: now.Add(-time.Hour),
			Meters: map[string]quotaplex.Meter{
				"requests":              {ID: "requests", Unit: "requests"},
				"uncached_input_tokens": {ID: "uncached_input_tokens", Unit: "tokens"},
				"cached_tokens":         {ID: "cached_tokens", Unit: "tokens"},
				"output_tokens":         {ID: "output_tokens", Unit: "tokens"},
				"thought_tokens":        {ID: "thought_tokens", Unit: "tokens"},
			},
			Accounts:    []quotaplex.Account{{ID: "corp", TenantWide: true}},
			Concurrency: []quotaplex.ConcurrencyRule{{ID: "conc", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 8}},
		}
	}

	newHost := func(t *testing.T, binding QuotaBinding) (*QuotaHost, *quotaplex.MemoryStore, *quotaHostTestRecordingBounds) {
		t.Helper()
		store := quotaplex.NewMemoryStore()
		authority := &quotaHostTestRecordingBounds{quotaHostTestBounds: quotaHostTestBounds{input: 100, expiry: now.Add(time.Hour)}}
		host, err := NewQuotaHost(context.Background(), QuotaHostConfig{
			Tenants:  []QuotaTenantConfig{{Policy: makePolicy(), Activate: true}},
			Bindings: []QuotaBinding{binding},
		}, store, func() time.Time { return now }, nil, authority)
		if err != nil {
			t.Fatalf("NewQuotaHost failed: %v", err)
		}
		return host, store, authority
	}

	invoke := func(host *QuotaHost, binding QuotaBinding, key, body string) (execution.Lease, error) {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		ctx := context.WithValue(r.Context(), keyWIFIdentity, identity)
		ctx = context.WithValue(ctx, keyWIFAccess, &models.ResolvedAccess{
			Identity: *identity,
			Scopes:   []string{"llm:surface:surface:" + binding.OperationID, "llm:model:" + binding.Model},
		})
		r = r.WithContext(ctx)
		r.Header.Set("Idempotency-Key", key)
		return host.Prepare(r.Context(), r, QuotaInvocation{
			Context:       contracts.RequestContext{Version: contracts.Version, TenantID: "tenant", RequestID: "req-" + key, PrincipalID: identity.PrincipalID, ResourceID: "surface"},
			Plane:         "llmplex",
			ResourceID:    "surface",
			OperationID:   binding.OperationID,
			Model:         binding.Model,
			Target:        quotaplex.Target{Plane: "llmplex", Provider: binding.Provider, ResourceID: "surface", Operation: binding.OperationID, BillingAccount: binding.BillingAccount, Region: binding.Region, ModelVersion: binding.ModelVersion},
			Body:          []byte(body),
			Method:        http.MethodPost,
			Path:          "/",
			Headers:       r.Header.Clone(),
			Configuration: map[string]any{"rev": 1},
			Reauthorize:   func(context.Context) error { return nil },
		})
	}

	t.Run("gemini-text thinkingLevel HIGH settles and quarantines overrun", func(t *testing.T) {
		binding := QuotaBinding{
			ID: "gem", TenantID: "tenant", Plane: "llmplex", ResourceID: "surface",
			OperationID: "models.generateContent", Provider: "google", BillingAccount: "proj", Region: "global",
			Model: "gemini-2.5-pro", ModelVersion: "gemini-2.5-pro", Profile: quotaProfileGemini,
			FundingAccountID: "corp", Meters: geminiMeters,
		}
		host, store, authority := newHost(t, binding)

		// Invalid level fails closed before TrustedBoundsAuthority or reservation.
		badBody := `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":10,"thinkingConfig":{"thinkingLevel":"ULTRA"}}}`
		if _, err := invoke(host, binding, "bad", badBody); err == nil {
			t.Fatal("expected invalid thinkingLevel to fail closed")
		} else {
			quotaHostTestStatus(t, err, 400)
		}
		if len(authority.bodies) != 0 || len(quotaHostTestAttempts(t, store)) != 0 {
			t.Fatalf("invalid thinkingLevel reached bounds/reservation: bodies=%d attempts=%d", len(authority.bodies), len(quotaHostTestAttempts(t, store)))
		}

		// Valid thinkingLevel reserves output_tokens=10, thought_tokens=10, and settles within cap.
		goodBody := `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":10,"thinkingConfig":{"thinkingLevel":"HIGH","includeThoughts":true}}}`
		lease, err := invoke(host, binding, "good", goodBody)
		if err != nil {
			t.Fatalf("expected valid thinkingLevel HIGH admission, got %v", err)
		}
		if err := lease.BeforeDispatch(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := lease.Observe(context.Background(), execution.Observation{
			Source: "upstream", ModelVersion: "gemini-2.5-pro",
			Counters:   map[string]int64{"requests": 1, "uncached_input_tokens": 5, "cached_tokens": 0, "output_tokens": 4, "thought_tokens": 6},
			Cumulative: true, Terminal: true,
		}); err != nil {
			t.Fatal(err)
		}
		if err := lease.Finish(context.Background(), execution.Result{StatusCode: 200, ResponseComplete: true, Terminal: true}); err != nil {
			t.Fatal(err)
		}
		info, err := host.Engines()["tenant"].GetAttempt(context.Background(), "tenant", quotaHostTestAttempt(t, lease))
		if err != nil || info.Decision.State != "settled" || info.Decision.Overrun || info.Demand.Bounds["output_tokens"] != 10 || info.Demand.Bounds["thought_tokens"] != 10 {
			t.Fatalf("unexpected settled attempt for gemini-text thinkingLevel HIGH: %+v err=%v", info, err)
		}

		// Overrun (candidates + thoughts = 11 > 10) settles actual and quarantines next call.
		overrunLease, err := invoke(host, binding, "overrun", goodBody)
		if err != nil {
			t.Fatal(err)
		}
		if err := overrunLease.BeforeDispatch(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := overrunLease.Observe(context.Background(), execution.Observation{
			Source: "upstream", ModelVersion: "gemini-2.5-pro",
			Counters:   map[string]int64{"requests": 1, "uncached_input_tokens": 5, "cached_tokens": 0, "output_tokens": 6, "thought_tokens": 5},
			Cumulative: true, Terminal: true,
		}); err != nil {
			t.Fatal(err)
		}
		if err := overrunLease.Finish(context.Background(), execution.Result{StatusCode: 200, ResponseComplete: true, Terminal: true}); err != nil {
			t.Fatal(err)
		}
		if _, err := invoke(host, binding, "after-quarantine", goodBody); err == nil {
			t.Fatal("expected quarantine after output+thoughts > maxOutputTokens")
		} else {
			quotaHostTestStatus(t, err, 503)
		}
	})

	cases := []struct {
		name      string
		binding   QuotaBinding
		validBody string
		badBody   string
		counters  map[string]int64
	}{
		{
			name: "gemini-interaction-text",
			binding: QuotaBinding{
				ID: "inter", TenantID: "tenant", Plane: "llmplex", ResourceID: "surface",
				OperationID: "interaction.create", Provider: "google", BillingAccount: "proj", Region: "global",
				Model: "gemini-2.5-pro", ModelVersion: "gemini-2.5-pro", Profile: quotaProfileInteraction,
				FundingAccountID: "corp", Meters: geminiMeters,
			},
			validBody: `{"model":"gemini-2.5-pro","input":"hi","generation_config":{"max_output_tokens":10,"thinking_level":"MEDIUM"},"store":false}`,
			badBody:   `{"model":"gemini-2.5-pro","input":"hi","generation_config":{"max_output_tokens":10,"thinking_level":"low"},"store":false}`,
			counters:  map[string]int64{"requests": 1, "uncached_input_tokens": 4, "cached_tokens": 0, "output_tokens": 5, "thought_tokens": 4},
		},
		{
			name: "anthropic-text",
			binding: QuotaBinding{
				ID: "anth", TenantID: "tenant", Plane: "llmplex", ResourceID: "surface",
				OperationID: "anthropic.messages", Provider: modelapi.ProviderAnthropic,
				Model: "claude-sonnet-4-6", ModelVersion: "claude-sonnet-4-6", Profile: quotaProfileAnthropic,
				FundingAccountID: "corp", Meters: stdMeters,
			},
			validBody: `{"model":"claude-sonnet-4-6","max_tokens":10,"thinking":{"type":"adaptive"},"output_config":{"effort":"max"},"messages":[{"role":"user","content":"hi"}]}`,
			badBody:   `{"model":"claude-sonnet-4-6","max_tokens":10,"thinking":{"type":"adaptive","budget_tokens":5},"output_config":{"effort":"max"},"messages":[{"role":"user","content":"hi"}]}`,
			counters:  map[string]int64{"requests": 1, "uncached_input_tokens": 4, "cached_tokens": 0, "output_tokens": 8},
		},
		{
			name: "openai-text-responses",
			binding: QuotaBinding{
				ID: "oai", TenantID: "tenant", Plane: "llmplex", ResourceID: "surface",
				OperationID: "openai.v1.responses", Provider: modelapi.ProviderOpenAI,
				Model: "gpt-5.4", ModelVersion: "gpt-5.4", Profile: quotaProfileOpenAI,
				FundingAccountID: "corp", Meters: stdMeters,
			},
			validBody: `{"model":"gpt-5.4","input":"hi","max_output_tokens":10,"store":false,"reasoning":{"effort":"xhigh","summary":"concise"}}`,
			badBody:   `{"model":"gpt-5.4","input":"hi","max_output_tokens":10,"store":false,"reasoning":{"effort":"xhigh","summary":"invalid"}}`,
			counters:  map[string]int64{"requests": 1, "uncached_input_tokens": 4, "cached_tokens": 0, "output_tokens": 7},
		},
		{
			name: "bedrock-converse-agentic-text",
			binding: QuotaBinding{
				ID: "bed", TenantID: "tenant", Plane: "llmplex", ResourceID: "surface",
				OperationID: "bedrock.converse", Provider: modelapi.ProviderBedrock,
				Model: "claude-bedrock", ModelVersion: "claude-bedrock", Profile: quotaProfileBedrockConverseAgentic,
				FundingAccountID: "corp", Meters: stdMeters,
			},
			validBody: `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":10},"additionalModelRequestFields":{"thinking":{"type":"adaptive"},"output_config":{"effort":"high"}}}`,
			badBody:   `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":10},"additionalModelRequestFields":{"thinking":{"type":"adaptive","budget_tokens":5}}}`,
			counters:  map[string]int64{"requests": 1, "uncached_input_tokens": 4, "cached_tokens": 0, "output_tokens": 7},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host, store, authority := newHost(t, tc.binding)
			if _, err := invoke(host, tc.binding, "bad", tc.badBody); err == nil {
				t.Fatalf("%s: expected fail-closed rejection on bad body", tc.name)
			} else {
				quotaHostTestStatus(t, err, 400)
			}
			if len(authority.bodies) != 0 || len(quotaHostTestAttempts(t, store)) != 0 {
				t.Fatalf("%s: bad body reached bounds/reservation", tc.name)
			}

			lease, err := invoke(host, tc.binding, "good", tc.validBody)
			if err != nil {
				t.Fatalf("%s: valid body rejected: %v", tc.name, err)
			}
			if err := lease.BeforeDispatch(context.Background()); err != nil {
				t.Fatal(err)
			}
			if err := lease.Observe(context.Background(), execution.Observation{
				Source: "upstream", ModelVersion: tc.binding.ModelVersion,
				Counters: tc.counters, Cumulative: true, Terminal: true,
			}); err != nil {
				t.Fatal(err)
			}
			if err := lease.Finish(context.Background(), execution.Result{StatusCode: 200, ResponseComplete: true, Terminal: true}); err != nil {
				t.Fatal(err)
			}
			info, err := host.Engines()["tenant"].GetAttempt(context.Background(), "tenant", quotaHostTestAttempt(t, lease))
			if err != nil || info.Decision.State != "settled" || info.Demand.Bounds["output_tokens"] != 10 {
				t.Fatalf("%s: unexpected settled state: %+v err=%v", tc.name, info, err)
			}
		})
	}
}
