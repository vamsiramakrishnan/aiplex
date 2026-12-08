package modelapi

import (
	"testing"
)

func TestInterrogate_ValidateJSONAndEnvelopeUnicodeDuplicateSmuggling(t *testing.T) {
	smuggled := map[string]string{
		"unicode_dup_thinkingBudget":        `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingBudget":100,"\u0074hinkingBudget":999999}}}`,
		"unicode_dup_thinkingLevel":         `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingLevel":"LOW","\u0074hinkingLevel":"HIGH"}}}`,
		"unicode_dup_thinkingConfig":        `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingBudget":100},"\u0074hinkingConfig":{"thinkingBudget":999999}}}`,
		"unicode_dup_generationConfig":      `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":16},"\u0067enerationConfig":{"maxOutputTokens":999999}}`,
		"unicode_dup_anthropic_output_cfg":  `{"model":"claude-opus-4-6","max_tokens":100,"output_config":{"effort":"low"},"\u006futput_config":{"effort":"max"}}`,
		"unicode_dup_anthropic_thinking":    `{"model":"claude-opus-4-6","max_tokens":100,"thinking":{"type":"disabled"},"\u0074hinking":{"type":"enabled","budget_tokens":90}}`,
		"unicode_dup_openai_reasoning":      `{"model":"gpt-5","input":"hi","reasoning":{"effort":"low"},"\u0072easoning":{"effort":"xhigh"}}`,
		"unicode_dup_openai_effort":         `{"model":"gpt-5","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"low","\u0072easoning_effort":"high"}`,
		"unicode_dup_bedrock_reasoning":     `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"reasoningConfig":{"effort":"low"},"\u0072easoningConfig":{"effort":"high"}}`,
		"unicode_dup_converse_add_fields":   `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"additionalModelRequestFields":{"thinking":{"type":"enabled","budget_tokens":10,"\u0062udget_tokens":99999}}}`,
		"trailing_second_json_object":       `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}{"generationConfig":{"maxOutputTokens":999999}}`,
	}
	for name, raw := range smuggled {
		t.Run("ValidateJSON_"+name, func(t *testing.T) {
			if err := ValidateJSON([]byte(raw)); err == nil {
				t.Fatalf("ValidateJSON unexpectedly accepted %s", name)
			}
		})
	}

	ccOps, _ := SelectOperations(CloudCodePAGenerateOperation, CloudCodePAStreamGenerateOperation)
	ccSurf := Surface{
		ID:         "ccpa",
		Protocol:   ProtocolCloudCodePA,
		Origin:     "https://cloudcode-pa.googleapis.com",
		APIVersion: "v1internal",
		Project:    "pinned-proj",
		Models:     []string{"gemini-2.5-pro"},
		Operations: ccOps,
	}
	baicOps, _ := SelectOperations(BusinessAICodeGenerateOperation)
	baicSurf := Surface{
		ID:         "baic",
		Protocol:   ProtocolBusinessAICode,
		Origin:     "https://businessaicode.googleapis.com",
		APIVersion: "v1beta",
		Project:    "ge-prod",
		Location:   "global",
		Models:     []string{"gemini-3.8-flash-low"},
		Operations: baicOps,
		BusinessAICode: &BusinessAICodeConfig{
			UserTier: "gcp-ge-plus-tier",
		},
	}

	mixedPayloads := map[string]string{
		"mixed_generationConfig_and_snake": `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":16},"generation_config":{"maxOutputTokens":999999}}`,
		"unicode_genCfg_and_snake":         `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"\u0067enerationConfig":{"maxOutputTokens":16},"generation_config":{"maxOutputTokens":999999}}`,
		"case_trick_GenerationConfig":      `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"GenerationConfig":{"maxOutputTokens":999999}}`,
		"unicode_dup_budget":               smuggled["unicode_dup_thinkingBudget"],
	}
	for name, raw := range mixedPayloads {
		t.Run("CloudCodePA_"+name, func(t *testing.T) {
			if _, err := TranslateGenAIToCloudCodePA(ccSurf, "gemini-2.5-pro", []byte(raw)); err == nil {
				t.Fatalf("TranslateGenAIToCloudCodePA accepted %s", name)
			}
		})
		t.Run("BusinessAICode_"+name, func(t *testing.T) {
			if _, err := TranslateGenAIToBusinessAICode(baicSurf, "gemini-3.8-flash-low", []byte(raw)); err == nil {
				t.Fatalf("TranslateGenAIToBusinessAICode accepted %s", name)
			}
		})
	}
}
