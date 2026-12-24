package bridge_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi/bridge"
)

func TestBridgeSpecsLookupAndPassthroughHelpers(t *testing.T) {
	wantSpecs := map[string]bridge.BridgeSpec{
		bridge.GenAIToAnthropic: {
			Name:       bridge.GenAIToAnthropic,
			SourceWire: bridge.WireGenAI,
			TargetWire: bridge.WireAnthropic,
		},
		bridge.OpenAIChatToAnthropic: {
			Name:       bridge.OpenAIChatToAnthropic,
			SourceWire: bridge.WireOpenAIChat,
			TargetWire: bridge.WireAnthropic,
		},
		bridge.AnthropicToOpenAIChat: {
			Name:       bridge.AnthropicToOpenAIChat,
			SourceWire: bridge.WireAnthropic,
			TargetWire: bridge.WireOpenAIChat,
		},
		bridge.AnthropicToGenAI: {
			Name:       bridge.AnthropicToGenAI,
			SourceWire: bridge.WireAnthropic,
			TargetWire: bridge.WireGenAI,
		},
	}

	specs := bridge.Specs()
	if len(specs) != len(wantSpecs) {
		t.Fatalf("Specs() returned %d entries, want %d", len(specs), len(wantSpecs))
	}
	for name, want := range wantSpecs {
		if !bridge.Supported(name) {
			t.Fatalf("expected Supported(%q) == true", name)
		}
		got, ok := bridge.LookupSpec(name)
		if !ok || got != want {
			t.Fatalf("LookupSpec(%q) = (%+v, %v), want (%+v, true)", name, got, ok, want)
		}
	}
	if _, ok := bridge.LookupSpec("unknown"); ok {
		t.Fatal("expected LookupSpec(unknown) == false")
	}
	if _, err := bridge.TranslateResponse("unknown", "m", []byte(`{}`)); err == nil {
		t.Fatal("expected TranslateResponse(unknown) to fail")
	}
	if _, err := bridge.NewStreamTranslator(&bytes.Buffer{}, "unknown", "m"); err == nil {
		t.Fatal("expected NewStreamTranslator(unknown) to fail")
	}
	if _, err := bridge.NewStreamTranslator(nil, bridge.AnthropicToOpenAIChat, "m"); err == nil {
		t.Fatal("expected NewStreamTranslator(nil writer) to fail")
	}

	for _, status := range []int{100, 101, 302, 400, 401, 429, 500, 503} {
		if !bridge.IsPassthroughStatus(status) {
			t.Errorf("expected IsPassthroughStatus(%d) == true", status)
		}
	}
	for _, status := range []int{200, 201, 204} {
		if bridge.IsPassthroughStatus(status) {
			t.Errorf("expected IsPassthroughStatus(%d) == false", status)
		}
	}

	// Verify WriteBridgeError emits client-wire-appropriate JSON for all 4 bridges.
	for name, wantType := range map[string]string{
		bridge.AnthropicToOpenAIChat: "error",
		bridge.AnthropicToGenAI:      "error",
		bridge.GenAIToAnthropic:      "",
		bridge.OpenAIChatToAnthropic: "",
	} {
		rec := httptest.NewRecorder()
		bridge.WriteBridgeError(rec, name, http.StatusBadGateway, "boom")
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("%s status = %d, want 502", name, rec.Code)
		}
		if code, retry := rec.Header().Get("X-Aiplex-Error-Code"), rec.Header().Get("X-Should-Retry"); code != "UPSTREAM_RESPONSE_INVALID" || retry != "false" {
			t.Fatalf("%s error code %q, X-Should-Retry %q", name, code, retry)
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s unmarshal error body: %v", name, err)
		}
		if wantType != "" && body["type"] != wantType {
			t.Fatalf("%s expected top-level type %q, got %+v", name, wantType, body)
		}
		errObj, _ := body["error"].(map[string]any)
		if errObj["type"] != "bridge_error" || errObj["message"] != "boom" {
			t.Fatalf("%s unexpected error object: %+v", name, body)
		}
	}
}

func TestAnthropicToOpenAIChatRequestTranslationAndSecurity(t *testing.T) {
	imgB64 := base64.StdEncoding.EncodeToString([]byte("fakepngbytes"))
	req := `{
		"model": "claude-sonnet-4-6",
		"system": [
			{"type": "text", "text": "be concise"},
			{"type": "text", "text": "verify facts"}
		],
		"messages": [
			{
				"role": "user",
				"content": [
					{"type": "text", "text": "check image and weather"},
					{"type": "image", "source": {"type": "base64", "media_type": "image/png", "data": "` + imgB64 + `"}}
				]
			},
			{
				"role": "assistant",
				"content": [
					{"type": "thinking", "thinking": "internal thought", "signature": "sig-1"},
					{"type": "text", "text": "calling weather tool"},
					{"type": "tool_use", "id": "toolu_1", "name": "get_weather", "input": {"city": "NYC"}}
				]
			},
			{
				"role": "user",
				"content": [
					{"type": "tool_result", "tool_use_id": "toolu_1", "content": "72F"},
					{"type": "text", "text": "summarize"}
				]
			}
		],
		"tools": [
			{
				"type": "custom",
				"name": "get_weather",
				"description": "weather lookup",
				"strict": true,
				"input_schema": {
					"type": "OBJECT",
					"properties": {"city": {"type": "STRING"}},
					"required": ["city"]
				}
			}
		],
		"tool_choice": {"type": "tool", "name": "get_weather", "disable_parallel_tool_use": true},
		"max_tokens": 1024,
		"temperature": 0.3,
		"top_p": 0.9,
		"stop_sequences": ["DONE"],
		"stream": true,
		"thinking": {"type": "adaptive"},
		"output_config": {"effort": "max"},
		"metadata": {"user_id": "alice"}
	}`

	out, stream, err := bridge.TranslateRequest(bridge.AnthropicToOpenAIChat, "gpt-5", false, []byte(req))
	if err != nil {
		t.Fatalf("TranslateRequest: %v", err)
	}
	if !stream {
		t.Fatal("expected stream=true from Anthropic body")
	}

	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if doc["model"] != "gpt-5" || doc["max_completion_tokens"] != float64(1024) || doc["stream"] != true || doc["user"] != "alice" {
		t.Fatalf("unexpected top-level fields: %s", out)
	}
	if doc["temperature"] != 0.3 || doc["top_p"] != 0.9 || doc["parallel_tool_calls"] != false {
		t.Fatalf("unexpected sampling/parallel params: %s", out)
	}
	if doc["reasoning_effort"] != "high" {
		t.Fatalf("expected conservative reasoning_effort \"high\" for output_config.effort \"max\", got %v", doc["reasoning_effort"])
	}
	so, _ := doc["stream_options"].(map[string]any)
	if so["include_usage"] != true {
		t.Fatalf("expected stream_options.include_usage=true, got %+v", so)
	}
	tc, _ := doc["tool_choice"].(map[string]any)
	tcFn, _ := tc["function"].(map[string]any)
	if tc["type"] != "function" || tcFn["name"] != "get_weather" {
		t.Fatalf("unexpected tool_choice: %+v", doc["tool_choice"])
	}
	tools, _ := doc["tools"].([]any)
	t0, _ := tools[0].(map[string]any)
	t0Fn, _ := t0["function"].(map[string]any)
	params, _ := t0Fn["parameters"].(map[string]any)
	if t0["type"] != "function" || t0Fn["name"] != "get_weather" || t0Fn["strict"] != true || params["type"] != "object" {
		t.Fatalf("unexpected tool translation: %+v", t0)
	}

	msgs, _ := doc["messages"].([]any)
	if len(msgs) != 5 {
		t.Fatalf("expected 5 messages (system, user, assistant, tool, user), got %d: %s", len(msgs), out)
	}
	m0 := msgs[0].(map[string]any)
	if m0["role"] != "system" || m0["content"] != "be concise\n\nverify facts" {
		t.Fatalf("unexpected system message: %+v", m0)
	}
	m1 := msgs[1].(map[string]any)
	m1Parts := m1["content"].([]any)
	if len(m1Parts) != 2 || m1Parts[1].(map[string]any)["type"] != "image_url" {
		t.Fatalf("unexpected multimodal user message: %+v", m1)
	}
	imgURL := m1Parts[1].(map[string]any)["image_url"].(map[string]any)["url"].(string)
	if imgURL != "data:image/png;base64,"+imgB64 {
		t.Fatalf("unexpected image_url: %q", imgURL)
	}
	m2 := msgs[2].(map[string]any)
	if m2["role"] != "assistant" || m2["content"] != "calling weather tool" {
		t.Fatalf("unexpected assistant message: %+v", m2)
	}
	m3 := msgs[3].(map[string]any)
	if m3["role"] != "tool" || m3["tool_call_id"] != "toolu_1" || m3["content"] != "72F" {
		t.Fatalf("unexpected tool message: %+v", m3)
	}
	m4 := msgs[4].(map[string]any)
	if m4["role"] != "user" || m4["content"] != "summarize" {
		t.Fatalf("unexpected trailing user message: %+v", m4)
	}

	// Verify thinking/effort conservative mappings.
	effortCases := []struct {
		name   string
		extra  string
		wantRE string
	}{
		{"disabled", `"thinking":{"type":"disabled"}`, "none"},
		{"adaptive_default", `"thinking":{"type":"adaptive"}`, "medium"},
		{"budget_low", `"thinking":{"type":"enabled","budget_tokens":1024}`, "low"},
		{"budget_med", `"thinking":{"type":"enabled","budget_tokens":4096}`, "medium"},
		{"budget_high", `"thinking":{"type":"enabled","budget_tokens":12000}`, "high"},
		{"effort_low", `"output_config":{"effort":"low"}`, "low"},
		{"effort_med", `"output_config":{"effort":"medium"}`, "medium"},
		{"effort_high", `"output_config":{"effort":"high"}`, "high"},
		{"effort_max", `"output_config":{"effort":"max"}`, "high"},
	}
	for _, tc := range effortCases {
		body := `{"model":"claude-sonnet-4-6","max_tokens":16384,"messages":[{"role":"user","content":"hi"}],` + tc.extra + `}`
		res, _, err := bridge.TranslateRequest(bridge.AnthropicToOpenAIChat, "gpt-5", false, []byte(body))
		if err != nil {
			t.Fatalf("%s failed: %v", tc.name, err)
		}
		var d map[string]any
		_ = json.Unmarshal(res, &d)
		if d["reasoning_effort"] != tc.wantRE {
			t.Fatalf("%s: reasoning_effort = %v, want %q", tc.name, d["reasoning_effort"], tc.wantRE)
		}
	}

	// Fail-closed cases.
	badInputs := []string{
		`not json`,
		`{"max_tokens":32,"messages":[{"role":"user","content":"hi"}]}{"extra":1}`,
		`{"messages":[{"role":"user","content":"hi"}]}`,
		`{"max_tokens":0,"messages":[{"role":"user","content":"hi"}]}`,
		`{"max_tokens":-5,"messages":[{"role":"user","content":"hi"}]}`,
		`{"max_tokens":10.5,"messages":[{"role":"user","content":"hi"}]}`,
		`{"max_tokens":null,"messages":[{"role":"user","content":"hi"}]}`,
		`{"max_tokens":32,"messages":[]}`,
		`{"max_tokens":32,"messages":[{"role":"assistant","content":"hi"}]}`,
		`{"max_tokens":32,"messages":[{"role":"system","content":"hi"}]}`,
		`{"max_tokens":32,"messages":[{"role":"user","content":"hi"}],"top_k":10}`,
		`{"max_tokens":32,"messages":[{"role":"user","content":"hi"}],"cache_control":{"type":"persistent"}}`,
		`{"max_tokens":32,"messages":[{"role":"user","content":"hi"}],"cache_control":{"type":"ephemeral","ttl":"2h"}}`,
		`{"max_tokens":32,"system":[{"type":"text","text":"sys","cache_control":{"type":"persistent"}}],"messages":[{"role":"user","content":"hi"}]}`,
		`{"max_tokens":32,"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"t","signature":"s","cache_control":{"type":"ephemeral"}},{"type":"text","text":"ok"}]},{"role":"user","content":"hi"}]}`,
		`{"max_tokens":32,"messages":[{"role":"assistant","content":[{"type":"redacted_thinking","data":"enc","cache_control":{"type":"ephemeral"}},{"type":"text","text":"ok"}]},{"role":"user","content":"hi"}]}`,
		`{"max_tokens":32,"messages":[{"role":"assistant","content":[{"type":"redacted_thinking","data":"enc"}]}]}`,
		`{"max_tokens":32,"messages":[{"role":"user","content":"hi"}],"unknown_field":true}`,
		`{"max_tokens":32,"messages":[{"role":"user","content":"hi"}],"Max_Tokens":64}`,
		`{"max_tokens":32,"messages":[{"role":"user","content":"hi"}],"thinking":null}`,
		`{"max_tokens":32,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":null}}`,
		`{"max_tokens":32,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"disabled","budget_tokens":null}}`,
		`{"max_tokens":32,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"adaptive","budget_tokens":4}}`,
		`{"max_tokens":32,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"enabled","budget_tokens":0}}`,
		`{"max_tokens":32,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"enabled","budget_tokens":33}}`,
		`{"max_tokens":32,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"enabled","budget_tokens":10},"\u0074hinking":{"type":"disabled"}}`,
		`{"max_tokens":32,"messages":[{"role":"user","content":"hi"}],"output_config":null}`,
		`{"max_tokens":32,"messages":[{"role":"user","content":"hi"}],"output_config":{"effort":null}}`,
		`{"max_tokens":32,"messages":[{"role":"user","content":"hi"}],"output_config":{"effort":"xhigh"}}`,
		`{"max_tokens":32,"messages":[{"role":"user","content":"hi"}],"output_config":{"effort":"HIGH"}}`,
		`{"max_tokens":32,"messages":[{"role":"user","content":"hi"}],"output_config":{"format":{"type":"json_schema","schema":{"type":"object"}}}}`,
		`{"max_tokens":32,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"enabled","budget_tokens":10},"output_config":{"effort":"high"}}`,
		`{"max_tokens":32,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"disabled"},"output_config":{"effort":"low"}}`,
		`{"max_tokens":32,"messages":[{"role":"user","content":"hi"}],"tools":[{"type":"web_search_20250305","name":"web_search"}]}`,
		`{"max_tokens":32,"messages":[{"role":"user","content":"hi"}],"tool_choice":{"type":"tool","name":"undeclared"}}`,
		`{"max_tokens":32,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"url","url":"https://evil.test/a.png"}}]}]}`,
		`{"max_tokens":32,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"application/pdf","data":"` + imgB64 + `"}}]}]}`,
		`{"max_tokens":32,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"not-base64!!!"}}]}]}`,
		`{"max_tokens":32,"messages":[{"role":"user","content":[{"type":"thinking","thinking":"smuggled"}]}]}`,
		`{"max_tokens":32,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + imgB64 + `"}}]}]}]}`,
	}
	for _, bad := range badInputs {
		if _, _, err := bridge.TranslateRequest(bridge.AnthropicToOpenAIChat, "gpt-5", false, []byte(bad)); err == nil {
			t.Fatalf("expected AnthropicToOpenAIChat to fail closed for %s", bad)
		}
	}
	if _, _, err := bridge.TranslateRequest(bridge.AnthropicToOpenAIChat, "gpt-5", true, []byte(`{"max_tokens":16,"stream":false,"messages":[{"role":"user","content":"hi"}]}`)); err == nil {
		t.Fatal("expected conflicting stream flags to fail closed")
	}

	validCached := `{
		"max_tokens": 64,
		"cache_control": {"type": "ephemeral", "ttl": "1h"},
		"system": [{"type": "text", "text": "Be precise.", "cache_control": {"type": "ephemeral"}}],
		"tools": [{"name": "lookup", "input_schema": {"type": "object", "properties": {"q": {"type": "string"}}}, "cache_control": {"type": "ephemeral"}}],
		"messages": [
			{"role": "user", "content": [{"type": "text", "text": "find a", "cache_control": {"type": "ephemeral"}}]},
			{"role": "assistant", "content": [
				{"type": "redacted_thinking", "data": "encrypted_blob"},
				{"type": "tool_use", "id": "call_1", "name": "lookup", "input": {"q": "a"}, "cache_control": {"type": "ephemeral"}}
			]},
			{"role": "user", "content": [
				{"type": "tool_result", "tool_use_id": "call_1", "cache_control": {"type": "ephemeral"}, "content": [{"type": "text", "text": "done", "cache_control": {"type": "ephemeral"}}]}
			]}
		]
	}`
	for _, brName := range []string{bridge.AnthropicToOpenAIChat, bridge.AnthropicToGenAI} {
		outCached, _, err := bridge.TranslateRequest(brName, "target-m", false, []byte(validCached))
		if err != nil {
			t.Fatalf("%s failed on valid cached Anthropic SDK payload: %v", brName, err)
		}
		if strings.Contains(string(outCached), "cache_control") {
			t.Fatalf("%s leaked cache_control into target wire output: %s", brName, outCached)
		}
	}
}

func TestAnthropicToGenAIRequestTranslationAndSecurity(t *testing.T) {
	imgB64 := base64.StdEncoding.EncodeToString([]byte("fakepngbytes"))
	req := `{
		"model": "claude-sonnet-4-6",
		"system": "be brief",
		"messages": [
			{
				"role": "user",
				"content": [
					{"type": "text", "text": "inspect and lookup"},
					{"type": "image", "source": {"type": "base64", "media_type": "image/png", "data": "` + imgB64 + `"}}
				]
			},
			{
				"role": "assistant",
				"content": [
					{"type": "thinking", "thinking": "plan", "signature": "sig-valid"},
					{"type": "tool_use", "id": "call_1", "name": "lookup", "input": {"city": "NYC"}}
				]
			},
			{
				"role": "user",
				"content": [
					{"type": "tool_result", "tool_use_id": "call_1", "content": "72F"}
				]
			}
		],
		"tools": [
			{
				"name": "lookup",
				"description": "weather lookup",
				"input_schema": {"type": "object", "properties": {"city": {"type": "string"}}, "required": ["city"]}
			}
		],
		"tool_choice": {"type": "tool", "name": "lookup"},
		"max_tokens": 2048,
		"temperature": 0.4,
		"top_p": 0.95,
		"top_k": 40,
		"stop_sequences": ["END"],
		"thinking": {"type": "enabled", "budget_tokens": 512}
	}`

	out, stream, err := bridge.TranslateRequest(bridge.AnthropicToGenAI, "gemini-2.5-pro", true, []byte(req))
	if err != nil {
		t.Fatalf("TranslateRequest: %v", err)
	}
	if !stream {
		t.Fatal("expected stream=true")
	}
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, hasStream := doc["stream"]; hasStream {
		t.Fatalf("GenAI request body must not include stream field: %s", out)
	}
	sys, _ := doc["systemInstruction"].(map[string]any)
	sysParts, _ := sys["parts"].([]any)
	if sys["role"] != "system" || sysParts[0].(map[string]any)["text"] != "be brief" {
		t.Fatalf("unexpected systemInstruction: %+v", sys)
	}
	gc, _ := doc["generationConfig"].(map[string]any)
	if gc["maxOutputTokens"] != float64(2048) || gc["temperature"] != 0.4 || gc["topP"] != 0.95 || gc["topK"] != float64(40) {
		t.Fatalf("unexpected generationConfig: %+v", gc)
	}
	tc, _ := gc["thinkingConfig"].(map[string]any)
	if tc["thinkingBudget"] != float64(512) {
		t.Fatalf("expected thinkingBudget=512, got %+v", tc)
	}
	if _, hasLevel := tc["thinkingLevel"]; hasLevel {
		t.Fatalf("thinkingBudget and thinkingLevel must never both be set: %+v", tc)
	}
	toolCfg := doc["toolConfig"].(map[string]any)["functionCallingConfig"].(map[string]any)
	if toolCfg["mode"] != "ANY" || toolCfg["allowedFunctionNames"].([]any)[0] != "lookup" {
		t.Fatalf("unexpected toolConfig: %+v", toolCfg)
	}

	contents := doc["contents"].([]any)
	if len(contents) != 3 {
		t.Fatalf("expected 3 contents, got %d: %s", len(contents), out)
	}
	c0Parts := contents[0].(map[string]any)["parts"].([]any)
	if c0Parts[1].(map[string]any)["inlineData"].(map[string]any)["mimeType"] != "image/png" {
		t.Fatalf("expected inlineData image in user content, got %+v", c0Parts)
	}
	c1 := contents[1].(map[string]any)
	c1Parts := c1["parts"].([]any)
	if c1["role"] != "model" || c1Parts[0].(map[string]any)["thought"] != true || c1Parts[0].(map[string]any)["thoughtSignature"] != "sig-valid" {
		t.Fatalf("unexpected model content: %+v", c1)
	}
	fc := c1Parts[1].(map[string]any)["functionCall"].(map[string]any)
	if fc["id"] != "call_1" || fc["name"] != "lookup" {
		t.Fatalf("unexpected functionCall: %+v", fc)
	}
	c2Parts := contents[2].(map[string]any)["parts"].([]any)
	fr := c2Parts[0].(map[string]any)["functionResponse"].(map[string]any)
	if fr["id"] != "call_1" || fr["name"] != "lookup" || fr["response"].(map[string]any)["result"] != "72F" {
		t.Fatalf("unexpected functionResponse: %+v", fr)
	}

	// Verify thinkingLevel / disabled / adaptive never set both budget & level.
	thinkingCases := []struct {
		name       string
		extra      string
		wantBudget *float64
		wantLevel  string
	}{
		{"disabled", `"thinking":{"type":"disabled"}`, floatp(0), ""},
		{"adaptive", `"thinking":{"type":"adaptive"}`, nil, "MEDIUM"},
		{"effort_low", `"output_config":{"effort":"low"}`, nil, "LOW"},
		{"effort_medium", `"output_config":{"effort":"medium"}`, nil, "MEDIUM"},
		{"effort_high", `"output_config":{"effort":"high"}`, nil, "HIGH"},
		{"effort_max", `"output_config":{"effort":"max"}`, nil, "HIGH"},
		{"adaptive_high", `"thinking":{"type":"adaptive"},"output_config":{"effort":"high"}`, nil, "HIGH"},
	}
	for _, tc := range thinkingCases {
		body := `{"max_tokens":1024,"messages":[{"role":"user","content":"hi"}],` + tc.extra + `}`
		res, _, err := bridge.TranslateRequest(bridge.AnthropicToGenAI, "gemini-2.5-pro", false, []byte(body))
		if err != nil {
			t.Fatalf("%s failed: %v", tc.name, err)
		}
		var d map[string]any
		_ = json.Unmarshal(res, &d)
		tcfg := d["generationConfig"].(map[string]any)["thinkingConfig"].(map[string]any)
		if tc.wantBudget != nil {
			if tcfg["thinkingBudget"] != *tc.wantBudget {
				t.Fatalf("%s: thinkingBudget=%v, want %v", tc.name, tcfg["thinkingBudget"], *tc.wantBudget)
			}
			if _, ok := tcfg["thinkingLevel"]; ok {
				t.Fatalf("%s: simultaneous thinkingLevel found: %+v", tc.name, tcfg)
			}
		} else {
			if tcfg["thinkingLevel"] != tc.wantLevel {
				t.Fatalf("%s: thinkingLevel=%v, want %q", tc.name, tcfg["thinkingLevel"], tc.wantLevel)
			}
			if _, ok := tcfg["thinkingBudget"]; ok {
				t.Fatalf("%s: simultaneous thinkingBudget found: %+v", tc.name, tcfg)
			}
		}
	}

	// Fail-closed cases specific to AnthropicToGenAI.
	badGenAI := []string{
		`{"max_tokens":32,"messages":[{"role":"user","content":"hi"}],"metadata":{"user_id":"alice"}}`,
		`{"max_tokens":32,"messages":[{"role":"user","content":"hi"}],"tools":[{"name":"f","strict":true,"input_schema":{"type":"object"}}]}`,
		`{"max_tokens":32,"messages":[{"role":"user","content":"hi"}],"tools":[{"name":"f","input_schema":{"type":"object"}}],"tool_choice":{"type":"auto","disable_parallel_tool_use":true}}`,
		`{"max_tokens":32,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"unknown_id","content":"72F"}]}]}`,
		`{"max_tokens":32,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"enabled","budget_tokens":16},"output_config":{"effort":"low"}}`,
	}
	for _, bad := range badGenAI {
		if _, _, err := bridge.TranslateRequest(bridge.AnthropicToGenAI, "gemini-2.5-pro", false, []byte(bad)); err == nil {
			t.Fatalf("expected AnthropicToGenAI to fail closed for %s", bad)
		}
	}
}

func TestAnthropicToOpenAIChatUnarySSEAndUsageUnknownVsZero(t *testing.T) {
	// 1. Unary with full usage + reasoning + tool_calls.
	openAIUnary := `{
		"id": "chatcmpl-1",
		"object": "chat.completion",
		"created": 1700000001,
		"model": "gpt-5",
		"choices": [{
			"index": 0,
			"message": {
				"role": "assistant",
				"reasoning_content": "plan step",
				"content": "calling tool",
				"tool_calls": [{
					"id": "call_1",
					"type": "function",
					"function": {"name": "lookup", "arguments": "{\"q\":\"go\"}"}
				}]
			},
			"finish_reason": "tool_calls"
		}],
		"usage": {
			"prompt_tokens": 150,
			"completion_tokens": 50,
			"total_tokens": 200,
			"prompt_tokens_details": {"cached_tokens": 40, "cache_write_tokens": 10},
			"completion_tokens_details": {"reasoning_tokens": 20}
		}
	}`
	out, err := bridge.TranslateResponse(bridge.AnthropicToOpenAIChat, "claude-sonnet-4-6", []byte(openAIUnary))
	if err != nil {
		t.Fatalf("TranslateResponse: %v", err)
	}
	var resp map[string]any
	if err := json.Unmarshal(out, &resp); err != nil {
		t.Fatal(err)
	}
	if resp["type"] != "message" || resp["role"] != "assistant" || resp["stop_reason"] != "tool_use" || resp["model"] != "gpt-5" {
		t.Fatalf("unexpected Anthropic response: %s", out)
	}
	blocks := resp["content"].([]any)
	if len(blocks) != 3 || blocks[0].(map[string]any)["type"] != "thinking" || blocks[1].(map[string]any)["type"] != "text" || blocks[2].(map[string]any)["type"] != "tool_use" {
		t.Fatalf("unexpected content blocks: %+v", blocks)
	}
	u := resp["usage"].(map[string]any)
	if u["input_tokens"] != float64(100) || u["cache_read_input_tokens"] != float64(40) || u["cache_creation_input_tokens"] != float64(10) || u["output_tokens"] != float64(50) {
		t.Fatalf("unexpected usage: %+v", u)
	}
	if u["output_tokens_details"].(map[string]any)["thinking_tokens"] != float64(20) {
		t.Fatalf("unexpected thinking_tokens: %+v", u)
	}

	// 2. Finish reason mappings.
	for fr, wantSR := range map[string]string{
		"stop":           "end_turn",
		"length":         "max_tokens",
		"tool_calls":     "tool_use",
		"content_filter": "refusal",
	} {
		raw := `{"id":"c1","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"` + fr + `"}]}`
		b, err := bridge.TranslateResponse(bridge.AnthropicToOpenAIChat, "claude-sonnet-4-6", []byte(raw))
		if err != nil {
			t.Fatalf("finish_reason %s: %v", fr, err)
		}
		var d map[string]any
		_ = json.Unmarshal(b, &d)
		if d["stop_reason"] != wantSR || d["model"] != "claude-sonnet-4-6" {
			t.Fatalf("finish_reason %s -> %s, want %q", fr, b, wantSR)
		}
		if _, hasUsage := d["usage"]; hasUsage {
			t.Fatalf("missing OpenAI usage must stay nil/omitted, got %+v", d["usage"])
		}
	}

	// 3. Explicit 0 vs unknown (nil) in usage.
	explicitZero := `{"id":"c0","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":0,"prompt_tokens_details":{"cached_tokens":0,"cache_write_tokens":0},"completion_tokens_details":{"reasoning_tokens":0}}}`
	zeroOut, err := bridge.TranslateResponse(bridge.AnthropicToOpenAIChat, "claude-sonnet-4-6", []byte(explicitZero))
	if err != nil {
		t.Fatal(err)
	}
	var zeroDoc map[string]any
	_ = json.Unmarshal(zeroOut, &zeroDoc)
	zu := zeroDoc["usage"].(map[string]any)
	for _, k := range []string{"input_tokens", "output_tokens", "cache_read_input_tokens", "cache_creation_input_tokens"} {
		v, ok := zu[k]
		if !ok || (k == "input_tokens" && v != float64(10)) || (k != "input_tokens" && v != float64(0)) {
			t.Fatalf("explicit zero check failed for %s: %+v", k, zu)
		}
	}
	if zt, ok := zu["output_tokens_details"].(map[string]any)["thinking_tokens"]; !ok || zt != float64(0) {
		t.Fatalf("expected explicit 0 thinking_tokens, got %+v", zu)
	}

	unknownDetails := `{"id":"cnil","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":33,"completion_tokens":12}}`
	nilOut, err := bridge.TranslateResponse(bridge.AnthropicToOpenAIChat, "claude-sonnet-4-6", []byte(unknownDetails))
	if err != nil {
		t.Fatal(err)
	}
	var nilDoc map[string]any
	_ = json.Unmarshal(nilOut, &nilDoc)
	nu := nilDoc["usage"].(map[string]any)
	if nu["input_tokens"] != float64(33) || nu["output_tokens"] != float64(12) {
		t.Fatalf("unexpected base counts: %+v", nu)
	}
	for _, absent := range []string{"cache_read_input_tokens", "cache_creation_input_tokens", "output_tokens_details"} {
		if _, exists := nu[absent]; exists {
			t.Fatalf("absent OpenAI detail %q must remain unknown/omitted, got %+v", absent, nu)
		}
	}

	// 4. Incremental SSE translation via NewStreamTranslator with 7-byte chunks.
	openAISSE := strings.Join([]string{
		`data: {"id":"chatcmpl-s1","object":"chat.completion.chunk","created":1700,"model":"gpt-5","choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}],"usage":null}`,
		"",
		`data: {"id":"chatcmpl-s1","object":"chat.completion.chunk","created":1700,"model":"gpt-5","choices":[{"index":0,"delta":{"reasoning_content":"step 1"},"finish_reason":null}],"usage":null}`,
		"",
		`data: {"id":"chatcmpl-s1","object":"chat.completion.chunk","created":1700,"model":"gpt-5","choices":[{"index":0,"delta":{"content":"hi "},"finish_reason":null}],"usage":null}`,
		"",
		`data: {"id":"chatcmpl-s1","object":"chat.completion.chunk","created":1700,"model":"gpt-5","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"lookup","arguments":""}}]},"finish_reason":null}],"usage":null}`,
		"",
		`data: {"id":"chatcmpl-s1","object":"chat.completion.chunk","created":1700,"model":"gpt-5","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"q\":"}}]},"finish_reason":null}],"usage":null}`,
		"",
		`data: {"id":"chatcmpl-s1","object":"chat.completion.chunk","created":1700,"model":"gpt-5","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"go\"}"}}]},"finish_reason":null}],"usage":null}`,
		"",
		`data: {"id":"chatcmpl-s1","object":"chat.completion.chunk","created":1700,"model":"gpt-5","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}],"usage":null}`,
		"",
		`data: {"id":"chatcmpl-s1","object":"chat.completion.chunk","created":1700,"model":"gpt-5","choices":[],"usage":{"prompt_tokens":100,"completion_tokens":35,"total_tokens":135,"prompt_tokens_details":{"cached_tokens":20,"cache_write_tokens":5},"completion_tokens_details":{"reasoning_tokens":15}}}`,
		"",
		`data: [DONE]`,
		"",
		"",
	}, "\n")

	var sseBuf bytes.Buffer
	st, err := bridge.NewStreamTranslator(&sseBuf, bridge.AnthropicToOpenAIChat, "claude-sonnet-4-6")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(openAISSE); i += 7 {
		end := i + 7
		if end > len(openAISSE) {
			end = len(openAISSE)
		}
		if _, err := st.Write([]byte(openAISSE[i:end])); err != nil {
			t.Fatalf("StreamTranslator Write: %v", err)
		}
	}
	if err := st.Finish(); err != nil {
		t.Fatalf("StreamTranslator Finish: %v", err)
	}
	sseOut := sseBuf.String()
	for _, want := range []string{
		"event: message_start",
		"event: content_block_start",
		`"thinking":"step 1","type":"thinking_delta"`,
		`"text":"hi ","type":"text_delta"`,
		`"id":"call_1","input":{},"name":"lookup","type":"tool_use"`,
		`"partial_json":"{\"q\":","type":"input_json_delta"`,
		"event: content_block_stop",
		"event: message_delta",
		`"stop_reason":"tool_use"`,
		`"input_tokens":75`,
		`"cache_read_input_tokens":20`,
		`"cache_creation_input_tokens":5`,
		`"output_tokens":35`,
		`"thinking_tokens":15`,
		"event: message_stop",
	} {
		if !strings.Contains(sseOut, want) {
			t.Fatalf("missing %q in Anthropic SSE output:\n%s", want, sseOut)
		}
	}

	// 5. Clean OpenAI EOF after finish_reason without [DONE] emits cleanly;
	// stream truncated BEFORE finish_reason and without [DONE] must NOT emit terminal events.
	cleanNoDone := strings.Split(openAISSE, "data: [DONE]")[0]
	var cleanNoDoneBuf bytes.Buffer
	stCleanNoDone, _ := bridge.NewStreamTranslator(&cleanNoDoneBuf, bridge.AnthropicToOpenAIChat, "claude-sonnet-4-6")
	if _, err := stCleanNoDone.Write([]byte(cleanNoDone)); err != nil {
		t.Fatal(err)
	}
	if err := stCleanNoDone.Finish(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cleanNoDoneBuf.String(), "event: message_delta") || !strings.Contains(cleanNoDoneBuf.String(), `"input_tokens":75`) || !strings.Contains(cleanNoDoneBuf.String(), "event: message_stop") {
		t.Fatalf("clean OpenAI EOF without [DONE] did not emit terminal events:\n%s", cleanNoDoneBuf.String())
	}

	truncBeforeFinish := strings.Split(openAISSE, `"finish_reason":"tool_calls"`)[0]
	truncParts := strings.Split(truncBeforeFinish, "\n\n")
	truncComplete := strings.Join(truncParts[:len(truncParts)-1], "\n\n") + "\n\n"
	var truncBuf bytes.Buffer
	stTrunc, _ := bridge.NewStreamTranslator(&truncBuf, bridge.AnthropicToOpenAIChat, "claude-sonnet-4-6")
	_, _ = stTrunc.Write([]byte(truncComplete))
	_ = stTrunc.Finish()
	if strings.Contains(truncBuf.String(), "message_stop") || strings.Contains(truncBuf.String(), "message_delta") {
		t.Fatalf("truncated stream emitted terminal event:\n%s", truncBuf.String())
	}

	// 6. Clean stream with [DONE] and NO usage must NOT fabricate zero usage.
	noUsageSSE := strings.Join([]string{
		`data: {"id":"chatcmpl-nu","object":"chat.completion.chunk","created":1,"model":"gpt-5","choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":null}],"usage":null}`,
		"",
		`data: {"id":"chatcmpl-nu","object":"chat.completion.chunk","created":1,"model":"gpt-5","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":null}`,
		"",
		`data: [DONE]`,
		"",
		"",
	}, "\n")
	var noUsageBuf bytes.Buffer
	stNoUsage, _ := bridge.NewStreamTranslator(&noUsageBuf, bridge.AnthropicToOpenAIChat, "claude-sonnet-4-6")
	_, _ = stNoUsage.Write([]byte(noUsageSSE))
	_ = stNoUsage.Finish()
	if strings.Contains(noUsageBuf.String(), `"input_tokens"`) || strings.Contains(noUsageBuf.String(), `"output_tokens"`) {
		t.Fatalf("stream without usage fabricated token counts:\n%s", noUsageBuf.String())
	}

	// 7. ResponseWriter error passthrough (>= 400).
	const errBody = `{"error":{"message":"rate limited","type":"rate_limit_error"}}`
	recErr := httptest.NewRecorder()
	rwErr := bridge.NewResponseWriter(recErr, bridge.AnthropicToOpenAIChat, "claude-sonnet-4-6", true)
	rwErr.Header().Set("Content-Type", "application/json")
	rwErr.Header().Set("Retry-After", "12")
	rwErr.WriteHeader(http.StatusTooManyRequests)
	_, _ = io.WriteString(rwErr, errBody)
	if err := rwErr.Finish(); err != nil {
		t.Fatal(err)
	}
	if !rwErr.Passthrough() || recErr.Code != http.StatusTooManyRequests || recErr.Header().Get("Retry-After") != "12" || recErr.Body.String() != errBody {
		t.Fatalf("error passthrough failed: code=%d hdr=%+v body=%s", recErr.Code, recErr.Header(), recErr.Body.String())
	}
}

func TestAnthropicToGenAIUnarySSEAndUsageUnknownVsZero(t *testing.T) {
	// 1. Unary Gemini -> Anthropic.
	genAIUnary := `{
		"responseId": "resp-g1",
		"modelVersion": "gemini-2.5-pro",
		"candidates": [{
			"index": 0,
			"content": {
				"role": "model",
				"parts": [
					{"text": "thinking step", "thought": true, "thoughtSignature": "sig-g1"},
					{"text": "calling tool"},
					{"functionCall": {"name": "lookup", "args": {"q": "go"}}}
				]
			},
			"finishReason": "STOP"
		}],
		"usageMetadata": {
			"promptTokenCount": 150,
			"cachedContentTokenCount": 40,
			"candidatesTokenCount": 30,
			"thoughtsTokenCount": 20,
			"totalTokenCount": 200
		}
	}`
	rec := httptest.NewRecorder()
	rw := bridge.NewResponseWriter(rec, bridge.AnthropicToGenAI, "claude-sonnet-4-6", false)
	rw.Header().Set("X-Trace-Id", "tr-1")
	rw.WriteHeader(http.StatusOK)
	_, _ = rw.Write([]byte(genAIUnary))
	if err := rw.Finish(); err != nil {
		t.Fatalf("ResponseWriter Finish: %v", err)
	}
	if rec.Code != http.StatusOK || rec.Header().Get("X-Trace-Id") != "tr-1" {
		t.Fatalf("unexpected status/headers: %d %+v", rec.Code, rec.Header())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["id"] != "resp-g1" || resp["model"] != "gemini-2.5-pro" || resp["stop_reason"] != "tool_use" {
		t.Fatalf("unexpected Anthropic response: %s", rec.Body.String())
	}
	blocks := resp["content"].([]any)
	if len(blocks) != 3 || blocks[0].(map[string]any)["signature"] != "sig-g1" || blocks[2].(map[string]any)["id"] == "" {
		t.Fatalf("unexpected translated blocks: %+v", blocks)
	}
	u := resp["usage"].(map[string]any)
	if u["input_tokens"] != float64(110) || u["cache_read_input_tokens"] != float64(40) || u["output_tokens"] != float64(50) {
		t.Fatalf("unexpected usage: %+v", u)
	}
	if u["output_tokens_details"].(map[string]any)["thinking_tokens"] != float64(20) {
		t.Fatalf("unexpected thinking_tokens: %+v", u)
	}
	if _, hasCreate := u["cache_creation_input_tokens"]; hasCreate {
		t.Fatalf("cache_creation_input_tokens must stay nil/omitted: %+v", u)
	}

	// 2. Explicit zero vs absent/nil counters.
	zeroGen := `{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":0,"cachedContentTokenCount":0,"candidatesTokenCount":0,"thoughtsTokenCount":0,"totalTokenCount":0}}`
	zeroOut, err := bridge.TranslateResponse(bridge.AnthropicToGenAI, "claude-sonnet-4-6", []byte(zeroGen))
	if err != nil {
		t.Fatal(err)
	}
	var zeroDoc map[string]any
	_ = json.Unmarshal(zeroOut, &zeroDoc)
	zu := zeroDoc["usage"].(map[string]any)
	if zu["input_tokens"] != float64(0) || zu["cache_read_input_tokens"] != float64(0) || zu["output_tokens"] != float64(0) || zu["output_tokens_details"].(map[string]any)["thinking_tokens"] != float64(0) {
		t.Fatalf("explicit 0 lost: %+v", zu)
	}

	nilGen := `{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"MAX_TOKENS"}],"usageMetadata":{"promptTokenCount":40,"candidatesTokenCount":15}}`
	nilOut, err := bridge.TranslateResponse(bridge.AnthropicToGenAI, "claude-sonnet-4-6", []byte(nilGen))
	if err != nil {
		t.Fatal(err)
	}
	var nilDoc map[string]any
	_ = json.Unmarshal(nilOut, &nilDoc)
	if nilDoc["stop_reason"] != "max_tokens" {
		t.Fatalf("expected stop_reason max_tokens, got %v", nilDoc["stop_reason"])
	}
	nu := nilDoc["usage"].(map[string]any)
	if nu["input_tokens"] != float64(40) || nu["output_tokens"] != float64(15) {
		t.Fatalf("unexpected base usage: %+v", nu)
	}
	for _, absent := range []string{"cache_read_input_tokens", "cache_creation_input_tokens", "output_tokens_details"} {
		if _, exists := nu[absent]; exists {
			t.Fatalf("absent GenAI field %q must remain nil/omitted, got %+v", absent, nu)
		}
	}

	// 3. Streaming Gemini SSE -> Anthropic SSE with 9-byte chunk boundaries.
	genAISSE := strings.Join([]string{
		`data: {"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"step 1","thought":true},{"thought":true,"thoughtSignature":"sig-s1"}]}}],"usageMetadata":{"promptTokenCount":105,"cachedContentTokenCount":20,"candidatesTokenCount":0,"thoughtsTokenCount":15},"modelVersion":"gemini-2.5-pro","responseId":"resp-s1"}`,
		"",
		`data: {"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"hi "}]}}],"usageMetadata":{"promptTokenCount":105,"cachedContentTokenCount":20,"candidatesTokenCount":5,"thoughtsTokenCount":15}}`,
		"",
		`data: {"candidates":[{"index":0,"content":{"role":"model","parts":[{"functionCall":{"id":"toolu_s1","name":"lookup","args":{"q":"go"}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":105,"cachedContentTokenCount":20,"candidatesTokenCount":20,"thoughtsTokenCount":15,"totalTokenCount":140},"modelVersion":"gemini-2.5-pro","responseId":"resp-s1"}`,
		"",
		"",
	}, "\n")

	recSSE := httptest.NewRecorder()
	rwSSE := bridge.NewResponseWriter(recSSE, bridge.AnthropicToGenAI, "claude-sonnet-4-6", true)
	rwSSE.WriteHeader(http.StatusOK)
	for i := 0; i < len(genAISSE); i += 9 {
		end := i + 9
		if end > len(genAISSE) {
			end = len(genAISSE)
		}
		if _, err := rwSSE.Write([]byte(genAISSE[i:end])); err != nil {
			t.Fatalf("ResponseWriter SSE write: %v", err)
		}
	}
	if err := rwSSE.Finish(); err != nil {
		t.Fatalf("ResponseWriter SSE finish: %v", err)
	}
	sseOut := recSSE.Body.String()
	for _, want := range []string{
		"event: message_start",
		`"thinking":"step 1","type":"thinking_delta"`,
		`"signature":"sig-s1","type":"signature_delta"`,
		`"text":"hi ","type":"text_delta"`,
		`"id":"toolu_s1","input":{},"name":"lookup","type":"tool_use"`,
		`"partial_json":"{\"q\":\"go\"}","type":"input_json_delta"`,
		"event: content_block_stop",
		"event: message_delta",
		`"stop_reason":"tool_use"`,
		`"input_tokens":85`,
		`"cache_read_input_tokens":20`,
		`"output_tokens":35`,
		`"thinking_tokens":15`,
		"event: message_stop",
	} {
		if !strings.Contains(sseOut, want) {
			t.Fatalf("missing %q in GenAI->Anthropic SSE output:\n%s", want, sseOut)
		}
	}

	// 4. Truncated Gemini SSE without finishReason must NOT emit message_delta or message_stop.
	truncSSE := strings.Split(genAISSE, `"finishReason":"STOP"`)[0]
	// Keep only the first two complete events.
	parts := strings.Split(truncSSE, "\n\n")
	truncComplete := strings.Join(parts[:2], "\n\n") + "\n\n"
	var truncBuf bytes.Buffer
	stTrunc, _ := bridge.NewStreamTranslator(&truncBuf, bridge.AnthropicToGenAI, "claude-sonnet-4-6")
	_, _ = stTrunc.Write([]byte(truncComplete))
	_ = stTrunc.Finish()
	if strings.Contains(truncBuf.String(), "message_stop") || strings.Contains(truncBuf.String(), "message_delta") {
		t.Fatalf("truncated GenAI stream emitted terminal event:\n%s", truncBuf.String())
	}

	// 5. Upstream error passthrough (>= 400).
	const genErr = `{"error":{"code":503,"message":"unavailable","status":"UNAVAILABLE"}}`
	recErr := httptest.NewRecorder()
	rwErr := bridge.NewResponseWriter(recErr, bridge.AnthropicToGenAI, "claude-sonnet-4-6", false)
	rwErr.Header().Set("Content-Type", "application/json")
	rwErr.WriteHeader(http.StatusServiceUnavailable)
	_, _ = io.WriteString(rwErr, genErr)
	if err := rwErr.Finish(); err != nil {
		t.Fatal(err)
	}
	if !rwErr.Passthrough() || recErr.Code != http.StatusServiceUnavailable || recErr.Body.String() != genErr {
		t.Fatalf("error passthrough failed: code=%d body=%s", recErr.Code, recErr.Body.String())
	}
}

func floatp(v float64) *float64 { return &v }
