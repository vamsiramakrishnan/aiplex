package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func TestInterrogate_ThinkingAndEffortSmugglingAndCeilingEnforcement(t *testing.T) {
	geminiText := QuotaBinding{Profile: quotaProfileGemini, OperationID: "models.generateContent", Model: "gemini-3.1-pro"}
	geminiAgentic := QuotaBinding{Profile: quotaProfileGeminiAgentic, OperationID: "models.generateContent", Model: "gemini-3.1-pro"}
	cloudCodeText := QuotaBinding{Profile: quotaProfileGemini, OperationID: "cloudcodepa.v1internal.generateContent", Model: "gemini-3.1-pro"}
	cloudCodeAgentic := QuotaBinding{Profile: quotaProfileGeminiAgentic, OperationID: "cloudcodepa.v1internal.generateContent", Model: "gemini-3.1-pro"}
	interaction := QuotaBinding{Profile: quotaProfileInteraction, OperationID: "gemini.interactions.create", Model: "gemini-3.1-pro"}
	anthropicText := QuotaBinding{Profile: quotaProfileAnthropic, OperationID: "anthropic.messages", Model: "claude-opus-4-6"}
	anthropicAgentic := QuotaBinding{Profile: quotaProfileAnthropicAgentic, OperationID: "anthropic.messages", Model: "claude-opus-4-6"}
	openAIChatText := QuotaBinding{Profile: quotaProfileOpenAI, OperationID: "openai.chat-completions", Model: "gpt-5.4"}
	openAIChatAgentic := QuotaBinding{Profile: quotaProfileOpenAIAgentic, OperationID: "openai.chat-completions", Model: "gpt-5.4"}
	openAIRespText := QuotaBinding{Profile: quotaProfileOpenAI, OperationID: "openai.v1.responses", Model: "gpt-5.4"}
	openAIRespAgentic := QuotaBinding{Profile: quotaProfileOpenAIAgentic, OperationID: "openai.v1.responses", Model: "gpt-5.4"}
	converseText := QuotaBinding{Profile: quotaProfileBedrockConverse, OperationID: "bedrock.converse", Model: "claude-bedrock"}
	converseAgentic := QuotaBinding{Profile: quotaProfileBedrockConverseAgentic, OperationID: "bedrock.converse", Model: "claude-bedrock"}

	checkBound := func(b QuotaBinding, body string) error {
		switch {
		case b.Profile == quotaProfileGemini:
			_, err := quotaGeminiTextOutput(b, []byte(body))
			return err
		case quotaAgenticProfile(b.Profile):
			_, err := quotaAgenticTextOutput(b, []byte(body))
			return err
		default:
			_, err := quotaProviderTextOutput(b, []byte(body))
			return err
		}
	}

	// 1. Gemini & CloudCodePA smuggling (text + agentic).
	geminiSmuggling := map[string]string{
		"simultaneous_level_budget":      `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":1024,"thinkingConfig":{"thinkingLevel":"HIGH","thinkingBudget":256}}}`,
		"mixed_camel_snake_tc":           `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":1024,"thinkingConfig":{"thinkingBudget":100},"thinking_config":{"thinkingBudget":200}}}`,
		"mixed_camel_snake_level_budget": `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":1024,"thinkingConfig":{"thinkingLevel":"LOW","thinking_budget":200}}}`,
		"mixed_camel_snake_gencfg":       `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":128},"generation_config":{"maxOutputTokens":99999}}`,
		"unicode_dup_budget":             `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":1024,"thinkingConfig":{"thinkingBudget":100,"\u0074hinkingBudget":999999}}}`,
		"unicode_dup_level":              `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":1024,"thinkingConfig":{"thinkingLevel":"LOW","\u0074hinkingLevel":"HIGH"}}}`,
		"unicode_dup_gencfg":             `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":16},"\u0067enerationConfig":{"maxOutputTokens":999999}}`,
		"unicode_solo_budget_gt_max":     `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":100,"thinkingConfig":{"\u0074hinkingBudget":500}}}`,
		"unicode_solo_bad_level":         `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":100,"thinkingConfig":{"\u0074hinkingLevel":"ULTRA"}}}`,
		"enum_trailing_space":            `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":1024,"thinkingConfig":{"thinkingLevel":"high "}}}`,
		"enum_ultra":                     `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":1024,"thinkingConfig":{"thinkingLevel":"ULTRA"}}}`,
		"negative_budget":                `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":1024,"thinkingConfig":{"thinkingBudget":-1}}}`,
		"float_budget":                   `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":1024,"thinkingConfig":{"thinkingBudget":100.5}}}`,
		"huge_overflow_budget":           `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":1024,"thinkingConfig":{"thinkingBudget":9223372036854775808}}}`,
		"budget_exceeds_max_output":      `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":100,"thinkingConfig":{"thinkingBudget":101}}}`,
	}
	for _, b := range []QuotaBinding{geminiText, geminiAgentic} {
		for name, body := range geminiSmuggling {
			t.Run(b.Profile+"_"+name, func(t *testing.T) {
				if err := checkBound(b, body); err == nil {
					t.Fatalf("%s accepted smuggled Gemini payload %s", b.Profile, name)
				}
			})
		}
	}
	for _, b := range []QuotaBinding{cloudCodeText, cloudCodeAgentic} {
		for name, body := range geminiSmuggling {
			wrapped := `{"model":"gemini-3.1-pro","project":"proj","request":` + body + `}`
			t.Run("ccpa_"+b.Profile+"_"+name, func(t *testing.T) {
				if err := checkBound(b, wrapped); err == nil {
					t.Fatalf("CloudCodePA %s accepted smuggled payload %s", b.Profile, name)
				}
			})
		}
	}

	// Interactions API smuggling.
	for name, body := range map[string]string{
		"mixed_camel_snake_level": `{"model":"gemini-3.1-pro","input":"hi","generation_config":{"max_output_tokens":128,"thinking_level":"low","thinkingLevel":"high"}}`,
		"unicode_dup_level":       `{"model":"gemini-3.1-pro","input":"hi","generation_config":{"max_output_tokens":128,"thinking_level":"low","\u0074hinking_level":"high"}}`,
		"enum_trailing_space":     `{"model":"gemini-3.1-pro","input":"hi","generation_config":{"max_output_tokens":128,"thinking_level":"high "}}`,
		"enum_ultra":              `{"model":"gemini-3.1-pro","input":"hi","generation_config":{"max_output_tokens":128,"thinking_level":"ULTRA"}}`,
		"thinking_budget_smuggle": `{"model":"gemini-3.1-pro","input":"hi","generation_config":{"max_output_tokens":128,"thinking_budget":128}}`,
	} {
		t.Run("interaction_"+name, func(t *testing.T) {
			if err := checkBound(interaction, body); err == nil {
				t.Fatalf("interaction accepted %s", name)
			}
		})
	}

	// 2. Anthropic smuggling (text + agentic).
	anthropicSmuggling := map[string]string{
		"adaptive_with_budget":         `{"model":"claude-opus-4-6","max_tokens":1024,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"adaptive","budget_tokens":128}}`,
		"adaptive_with_null_budget":    `{"model":"claude-opus-4-6","max_tokens":1024,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"adaptive","budget_tokens":null}}`,
		"disabled_with_budget":         `{"model":"claude-opus-4-6","max_tokens":1024,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"disabled","budget_tokens":128}}`,
		"adaptive_invalid_effort":      `{"model":"claude-opus-4-6","max_tokens":1024,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"adaptive"},"output_config":{"effort":"ultra"}}`,
		"adaptive_effort_space":        `{"model":"claude-opus-4-6","max_tokens":1024,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"adaptive"},"output_config":{"effort":"high "}}`,
		"adaptive_effort_case":         `{"model":"claude-opus-4-6","max_tokens":1024,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"adaptive"},"output_config":{"effort":"MAX"}}`,
		"unicode_dup_output_config":    `{"model":"claude-opus-4-6","max_tokens":1024,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"adaptive"},"output_config":{"effort":"low"},"\u006futput_config":{"effort":"max"}}`,
		"unicode_solo_bad_output_cfg":  `{"model":"claude-opus-4-6","max_tokens":1024,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"adaptive"},"\u006futput_config":{"effort":"ultra"}}`,
		"unicode_dup_thinking":         `{"model":"claude-opus-4-6","max_tokens":1024,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"disabled"},"\u0074hinking":{"type":"enabled","budget_tokens":999999}}`,
		"enabled_budget_gt_max_tokens": `{"model":"claude-opus-4-6","max_tokens":200,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"enabled","budget_tokens":201}}`,
	}
	for _, b := range []QuotaBinding{anthropicText, anthropicAgentic} {
		for name, body := range anthropicSmuggling {
			t.Run(b.Profile+"_"+name, func(t *testing.T) {
				if err := checkBound(b, body); err == nil {
					t.Fatalf("%s accepted smuggled Anthropic payload %s", b.Profile, name)
				}
			})
		}
	}

	// 3. OpenAI Chat + Responses conflict/escalation/unicode duplicates.
	openAIChatBad := map[string]string{
		"reasoning_object_plus_effort": `{"model":"gpt-5.4","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":128,"reasoning":{"effort":"low"},"reasoning_effort":"high"}`,
		"reasoning_object_only":        `{"model":"gpt-5.4","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":128,"reasoning":{"effort":"high"}}`,
		"unicode_dup_reasoning_effort": `{"model":"gpt-5.4","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":128,"reasoning_effort":"low","\u0072easoning_effort":"xhigh"}`,
		"effort_trailing_space":        `{"model":"gpt-5.4","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":128,"reasoning_effort":"high "}`,
		"effort_ultra":                 `{"model":"gpt-5.4","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":128,"reasoning_effort":"ULTRA"}`,
	}
	for _, b := range []QuotaBinding{openAIChatText, openAIChatAgentic} {
		for name, body := range openAIChatBad {
			t.Run(b.Profile+"_chat_"+name, func(t *testing.T) {
				if err := checkBound(b, body); err == nil {
					t.Fatalf("%s accepted smuggled OpenAI Chat payload %s", b.Profile, name)
				}
			})
		}
	}
	openAIRespBad := map[string]string{
		"reasoning_plus_reasoning_effort": `{"model":"gpt-5.4","input":"hi","max_output_tokens":128,"store":false,"reasoning":{"effort":"low"},"reasoning_effort":"xhigh"}`,
		"reasoning_effort_flat":           `{"model":"gpt-5.4","input":"hi","max_output_tokens":128,"store":false,"reasoning_effort":"high"}`,
		"unicode_dup_reasoning":           `{"model":"gpt-5.4","input":"hi","max_output_tokens":128,"store":false,"reasoning":{"effort":"low"},"\u0072easoning":{"effort":"xhigh"}}`,
		"unicode_dup_effort":              `{"model":"gpt-5.4","input":"hi","max_output_tokens":128,"store":false,"reasoning":{"effort":"low","\u0065ffort":"xhigh"}}`,
		"effort_trailing_space":           `{"model":"gpt-5.4","input":"hi","max_output_tokens":128,"store":false,"reasoning":{"effort":"high "}}`,
		"effort_ultra":                    `{"model":"gpt-5.4","input":"hi","max_output_tokens":128,"store":false,"reasoning":{"effort":"ULTRA"}}`,
	}
	for _, b := range []QuotaBinding{openAIRespText, openAIRespAgentic} {
		for name, body := range openAIRespBad {
			t.Run(b.Profile+"_resp_"+name, func(t *testing.T) {
				if err := checkBound(b, body); err == nil {
					t.Fatalf("%s accepted smuggled OpenAI Responses payload %s", b.Profile, name)
				}
			})
		}
	}

	// 4. Bedrock Converse ceiling escapes (text + agentic).
	converseSmuggling := map[string]string{
		"top_level_output_config":        `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":128},"output_config":{"effort":"max"}}`,
		"top_level_reasoningConfig":      `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":128},"reasoningConfig":{"effort":"high"}}`,
		"add_thinking_exceeds_maxTokens": `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":128},"additionalModelRequestFields":{"thinking":{"type":"enabled","budget_tokens":200}}}`,
		"add_adaptive_budget_smuggle":    `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":128},"additionalModelRequestFields":{"thinking":{"type":"adaptive","budget_tokens":64}}}`,
		"add_output_config_bad_effort":   `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":128},"additionalModelRequestFields":{"output_config":{"effort":"ultra"}}}`,
		"add_unicode_dup_output_cfg":     `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":128},"additionalModelRequestFields":{"output_config":{"effort":"low"},"\u006futput_config":{"effort":"max"}}}`,
	}
	for _, b := range []QuotaBinding{converseText, converseAgentic} {
		for name, body := range converseSmuggling {
			t.Run(b.Profile+"_"+name, func(t *testing.T) {
				if err := checkBound(b, body); err == nil {
					t.Fatalf("%s accepted smuggled Converse payload %s", b.Profile, name)
				}
			})
		}
	}

	// 5. QuotaHost ceiling test: maxOutputTokens (600) + thinkingBudget (600) => 1200 + input(10) > 1000 ceiling => 429!
	now := time.Date(2026, 12, 7, 16, 0, 0, 0, time.UTC)
	policy := quotaplex.Policy{
		Version:     quotaplex.Version,
		TenantID:    "tenant",
		ID:          "tight-token-ceiling",
		Revision:    1,
		EffectiveAt: now.Add(-time.Hour),
		Meters: map[string]quotaplex.Meter{
			"uncached_input_tokens": {ID: "uncached_input_tokens", Unit: "tokens"},
			"cached_tokens":         {ID: "cached_tokens", Unit: "tokens"},
			"output_tokens":         {ID: "output_tokens", Unit: "tokens"},
			"thought_tokens":        {ID: "thought_tokens", Unit: "tokens"},
			"requests":              {ID: "requests", Unit: "requests"},
		},
		Accounts: []quotaplex.Account{{ID: "team", Priority: 10, TenantWide: true}},
		Budgets: []quotaplex.BudgetRule{
			{ID: "token-cap", Scope: quotaplex.Scope{Kind: "tenant"}, MeterID: "output_tokens", Limit: 1000, Period: quotaplex.Period{Kind: "fixed", Start: now.Add(-time.Hour), End: now.Add(time.Hour)}},
			{ID: "thought-cap", Scope: quotaplex.Scope{Kind: "tenant"}, MeterID: "thought_tokens", Limit: 1000, Period: quotaplex.Period{Kind: "fixed", Start: now.Add(-time.Hour), End: now.Add(time.Hour)}},
		},
		Rates:       []quotaplex.RateRule{{ID: "r1", Scope: quotaplex.Scope{Kind: "tenant"}, MeterID: "requests", Rate: 100, Interval: time.Second, Burst: 100, Basis: "admitted"}},
		Concurrency: []quotaplex.ConcurrencyRule{{ID: "c1", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 4}},
	}
	// Also test combined "tokens" account-level budget of 1000 covering output_tokens + thought_tokens sum!
	policy.Budgets = append(policy.Budgets, quotaplex.BudgetRule{
		ID: "combined-sum-cap", Scope: quotaplex.Scope{Kind: "account"}, MeterID: "output_tokens", Limit: 1000,
		Period: quotaplex.Period{Kind: "fixed", Start: now.Add(-time.Hour), End: now.Add(time.Hour)},
	})
	_ = policy
	cfg := QuotaHostConfig{
		MaxMembershipAge: 5 * time.Minute,
		Tenants:          []QuotaTenantConfig{{Policy: policy, Activate: true}},
		Bindings: []QuotaBinding{{
			ID:           "gemini-call",
			TenantID:     "tenant",
			Plane:        "llmplex",
			ResourceID:   "surface",
			OperationID:  "models.generateContent",
			Model:        "gemini-3.1-pro",
			Profile:      quotaProfileGemini,
			Provider:     "google",
			ModelVersion: "gemini-3.1-pro",
			Meters: map[string]string{
				"requests":              "requests",
				"uncached_input_tokens": "uncached_input_tokens",
				"cached_tokens":         "cached_tokens",
				"output_tokens":         "output_tokens",
				"thought_tokens":        "thought_tokens",
			},
		}},
	}
	authority := &quotaHostTestBounds{input: 10, expiry: now.Add(time.Hour)}
	host, err := NewQuotaHost(context.Background(), cfg, quotaplex.NewMemoryStore(), func() time.Time { return now }, nil, authority)
	if err != nil {
		t.Fatal(err)
	}
	id := quotaHostTestIdentity(t, now, nil)
	invoke := func(key, body string) error {
		r, in := quotaHostTestInvocation(id, key, body)
		in.Model = "gemini-3.1-pro"
		in.Target.ModelVersion = "gemini-3.1-pro"
		lease, perr := host.Prepare(r.Context(), r, in)
		if perr != nil {
			return perr
		}
		return lease.Abort(context.Background())
	}
	// Single unicode-escaped thinkingBudget > maxOutputTokens must be refused 400.
	if err := invoke("k-unicode", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":400,"thinkingConfig":{"\u0074hinkingBudget":401}}}`); err == nil {
		t.Fatal("expected Prepare to reject unicode-escaped thinkingBudget > maxOutputTokens")
	} else {
		quotaHostTestStatus(t, err, http.StatusBadRequest)
	}
	// Duplicate escaped key must fail 400 before bounds authority.
	if err := invoke("k-dup", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":400,"thinkingConfig":{"thinkingBudget":100,"\u0074hinkingBudget":999999}}}`); err == nil {
		t.Fatal("expected Prepare to reject duplicate escaped thinkingBudget")
	} else {
		quotaHostTestStatus(t, err, http.StatusBadRequest)
	}
	// Request exceeding 1000 token ceiling (output 1001, thought 1001) fails 429.
	if err := invoke("k-over", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":1001,"thinkingConfig":{"thinkingBudget":500}}}`); err == nil {
		t.Fatal("expected Prepare to deny request exceeding output ceiling")
	} else {
		quotaHostTestStatus(t, err, http.StatusTooManyRequests)
	}
	// Also test with a shared token budget (600 maxOutputTokens + 600 thinkingBudget + 10 input = 1210 > 1000 ceiling) -> 429!
	resStore := resources.NewMemoryStore()
	tokenBudget := budgets.Budget{
		ID:        "sum-token-cap",
		Partition: budgets.PartitionPerPrincipal,
		Limit:     budgets.Limit{Unit: budgets.UnitTokens, Amount: "1000"},
		Window:    budgets.Window{Kind: budgets.WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Members:   budgets.Members{Principals: []string{id.PrincipalID}},
	}
	bRaw, err := json.Marshal(tokenBudget)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resStore.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: BudgetKind, ID: tokenBudget.ID, Spec: bRaw}, 0); err != nil {
		t.Fatal(err)
	}
	host.SetBudgets(&BudgetCache{Store: resStore})
	if err := invoke("k-sum-over", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":600,"thinkingConfig":{"thinkingBudget":600}}}`); err == nil {
		t.Fatal("expected Prepare to deny maxOutputTokens(600)+thinkingBudget(600) against 1000 token budget")
	} else {
		quotaHostTestStatus(t, err, http.StatusTooManyRequests)
	}
	if err := invoke("k-sum-ok", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":400,"thinkingConfig":{"thinkingBudget":400}}}`); err != nil {
		t.Fatalf("expected maxOutputTokens(400)+thinkingBudget(400)+input(10)=810 <= 1000 to pass, got %v", err)
	}
	_ = contracts.Version
	_ = models.RoleAdmin
}
