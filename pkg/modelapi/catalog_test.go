package modelapi

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func int64Ptr(v int64) *int64 { return &v }
func boolPtr(v bool) *bool    { return &v }

func TestModelCapabilitiesValidateCloneMergeAndOmitUnknowns(t *testing.T) {
	empty := ModelCapabilities{}
	if err := empty.Validate(); err != nil {
		t.Fatalf("empty ModelCapabilities failed Validate: %v", err)
	}
	rawEmpty, err := json.Marshal(empty)
	if err != nil {
		t.Fatal(err)
	}
	if string(rawEmpty) != "{}" {
		t.Fatalf("unset capabilities must omit unknown fields, got %s", rawEmpty)
	}

	valid := ModelCapabilities{
		InputTokenLimit:   int64Ptr(200_000),
		OutputTokenLimit:  int64Ptr(64_000),
		ThinkingSupported: boolPtr(true),
		DefaultTier:       "flashLite",
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid ModelCapabilities failed Validate: %v", err)
	}

	cloned := CloneModelCapabilities(&valid)
	if cloned == nil || cloned == &valid {
		t.Fatalf("expected non-nil independent clone, got %v", cloned)
	}
	*cloned.InputTokenLimit = 999
	*cloned.OutputTokenLimit = 888
	*cloned.ThinkingSupported = false
	cloned.DefaultTier = "mutated"
	if *valid.InputTokenLimit != 200_000 || *valid.OutputTokenLimit != 64_000 || !*valid.ThinkingSupported || valid.DefaultTier != "flashLite" {
		t.Fatalf("CloneModelCapabilities mutated original: %+v", valid)
	}
	if CloneModelCapabilities(nil) != nil {
		t.Fatal("CloneModelCapabilities(nil) must return nil")
	}

	// Merge behavior: non-nil/non-empty override wins without synthesizing zeros.
	base := &ModelCapabilities{
		InputTokenLimit: int64Ptr(1_000_000),
		DefaultTier:     "primary",
	}
	override := &ModelCapabilities{
		OutputTokenLimit:  int64Ptr(16_384),
		ThinkingSupported: boolPtr(false),
	}
	merged := MergeModelCapabilities(base, override)
	if merged == nil {
		t.Fatal("expected non-nil merged ModelCapabilities")
	}
	if *merged.InputTokenLimit != 1_000_000 || *merged.OutputTokenLimit != 16_384 || merged.ThinkingSupported == nil || *merged.ThinkingSupported || merged.DefaultTier != "primary" {
		t.Fatalf("unexpected merged capabilities: %+v", merged)
	}
	// Mutating merged must not affect base or override.
	*merged.InputTokenLimit = 42
	*merged.OutputTokenLimit = 42
	if *base.InputTokenLimit != 1_000_000 || *override.OutputTokenLimit != 16_384 {
		t.Fatal("MergeModelCapabilities aliased input pointers")
	}
	if MergeModelCapabilities(nil, nil) != nil {
		t.Fatal("MergeModelCapabilities(nil, nil) must return nil")
	}
	onlyBase := MergeModelCapabilities(&ModelCapabilities{DefaultTier: "flash"}, nil)
	if onlyBase == nil || onlyBase.DefaultTier != "flash" || onlyBase.InputTokenLimit != nil || onlyBase.ThinkingSupported != nil {
		t.Fatalf("MergeModelCapabilities(base, nil) synthesized fields: %+v", onlyBase)
	}

	// Invalid values must fail closed.
	invalidCases := []struct {
		name string
		cap  ModelCapabilities
	}{
		{"zero_input", ModelCapabilities{InputTokenLimit: int64Ptr(0)}},
		{"negative_input", ModelCapabilities{InputTokenLimit: int64Ptr(-1)}},
		{"over_max_input", ModelCapabilities{InputTokenLimit: int64Ptr(100_000_001)}},
		{"zero_output", ModelCapabilities{OutputTokenLimit: int64Ptr(0)}},
		{"over_max_output", ModelCapabilities{OutputTokenLimit: int64Ptr(100_000_001)}},
		{"tier_whitespace", ModelCapabilities{DefaultTier: "flash lite"}},
		{"tier_too_long", ModelCapabilities{DefaultTier: strings.Repeat("a", 65)}},
		{"tier_leading_dash", ModelCapabilities{DefaultTier: "-flash"}},
	}
	for _, tc := range invalidCases {
		if err := tc.cap.Validate(); err == nil {
			t.Errorf("%s: expected ModelCapabilities.Validate() to fail", tc.name)
		}
	}
}

func TestSurfaceModelCapabilitiesCloneLookupAndPromptCacheValidation(t *testing.T) {
	anthOps, err := SelectProviderOperations(ProviderAnthropic, "anthropic.messages")
	if err != nil {
		t.Fatal(err)
	}
	anthSurface := Surface{
		ID:       "anth-cache",
		Protocol: ProtocolAnthropic,
		Origin:   "https://api.anthropic.com",
		Models:   []string{"claude-sonnet-4-5", "claude-haiku-4-5"},
		Provider: &Provider{ID: ProviderAnthropic, AnthropicVersion: "2023-06-01"},
		ModelCapabilities: map[string]ModelCapabilities{
			"claude-sonnet-4-5": {
				InputTokenLimit:   int64Ptr(200_000),
				OutputTokenLimit:  int64Ptr(64_000),
				ThinkingSupported: boolPtr(true),
				DefaultTier:       "primary",
			},
		},
		PromptCacheInjection: PromptCacheInjectionAuto,
		Operations:           anthOps,
	}
	if err := anthSurface.Validate(); err != nil {
		t.Fatalf("valid Anthropic surface failed Validate: %v", err)
	}

	// Registry deep-clones pointers and maps.
	reg, err := NewRegistry(anthSurface)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	*anthSurface.ModelCapabilities["claude-sonnet-4-5"].InputTokenLimit = 1
	stored, ok := reg.Get("anth-cache")
	if !ok {
		t.Fatal("missing stored surface")
	}
	gotCap := stored.CapabilitiesForModel("claude-sonnet-4-5")
	if gotCap == nil || *gotCap.InputTokenLimit != 200_000 || gotCap.DefaultTier != "primary" {
		t.Fatalf("CapabilitiesForModel did not preserve deep-cloned capabilities: %+v", gotCap)
	}
	*gotCap.InputTokenLimit = 777
	if *stored.CapabilitiesForModel("claude-sonnet-4-5").InputTokenLimit != 200_000 {
		t.Fatal("CapabilitiesForModel returned shared pointer")
	}
	if stored.CapabilitiesForModel("unknown-model") != nil {
		t.Fatal("expected nil capabilities for unconfigured model")
	}

	// Normalized ModelID fallback for Google/Vertex surfaces.
	googleOps, err := SelectOperations("models.rawPredict", "models.streamRawPredict")
	if err != nil {
		t.Fatal(err)
	}
	vertexSurface := Surface{
		ID:                   "vertex-anth",
		Protocol:             ProtocolVertexAnthropic,
		Origin:               "https://us-east5-aiplatform.googleapis.com",
		APIVersion:           "v1",
		Project:              "proj-1",
		Location:             "us-east5",
		Publisher:            "anthropic",
		Models:               []string{"claude-sonnet-4-5@20250929"},
		Operations:           googleOps,
		PromptCacheInjection: PromptCacheInjectionAuto,
		ModelCapabilities: map[string]ModelCapabilities{
			"claude-sonnet-4-5@20250929": {
				InputTokenLimit: int64Ptr(200_000),
			},
		},
	}
	if err := vertexSurface.Validate(); err != nil {
		t.Fatalf("valid Vertex Anthropic surface failed Validate: %v", err)
	}
	fullModel := "projects/proj-1/locations/us-east5/publishers/anthropic/models/claude-sonnet-4-5@20250929"
	if cap := vertexSurface.CapabilitiesForModel(fullModel); cap == nil || *cap.InputTokenLimit != 200_000 {
		t.Fatalf("expected ModelID fallback lookup for %q, got %+v", fullModel, cap)
	}

	// PromptCacheInjection validation: non-Anthropic surfaces fail closed for "auto", allow ""/"off".
	openAIOps, err := SelectProviderOperations(ProviderOpenAI, "openai.v1.chat-completions")
	if err != nil {
		t.Fatal(err)
	}
	openAISurface := Surface{
		ID:         "openai-s",
		Protocol:   ProtocolOpenAIChat,
		Origin:     "https://api.openai.com",
		Models:     []string{"gpt-4o"},
		Provider:   &Provider{ID: ProviderOpenAI},
		Operations: openAIOps,
	}
	for _, allowed := range []string{"", PromptCacheInjectionOff} {
		s := openAISurface
		s.PromptCacheInjection = allowed
		if err := s.Validate(); err != nil {
			t.Errorf("non-Anthropic surface with prompt_cache_injection=%q failed: %v", allowed, err)
		}
	}
	badAuto := openAISurface
	badAuto.PromptCacheInjection = PromptCacheInjectionAuto
	if err := badAuto.Validate(); err == nil {
		t.Fatal("expected non-Anthropic surface with prompt_cache_injection=auto to fail closed")
	}

	badValue := anthSurface
	badValue.PromptCacheInjection = "always"
	if err := badValue.Validate(); err == nil {
		t.Fatal("expected invalid prompt_cache_injection value to fail closed")
	}

	// ModelCapabilities key and size limits.
	badKey := anthSurface
	badKey.ModelCapabilities = map[string]ModelCapabilities{"../evil": {DefaultTier: "flash"}}
	if err := badKey.Validate(); err == nil {
		t.Fatal("expected traversal model_capabilities key to fail validation")
	}
	tooMany := anthSurface
	tooMany.ModelCapabilities = make(map[string]ModelCapabilities, 257)
	for i := 0; i < 257; i++ {
		tooMany.ModelCapabilities[fmt.Sprintf("model-%d", i)] = ModelCapabilities{DefaultTier: "flash"}
	}
	if err := tooMany.Validate(); err == nil {
		t.Fatal("expected >256 model_capabilities entries to fail validation")
	}
}
