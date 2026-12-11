package bridge_test

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi/bridge"
)

func TestSupportedBridges(t *testing.T) {
	if !bridge.Supported(bridge.GenAIToAnthropic) {
		t.Fatal("expected GenAIToAnthropic to be supported")
	}
	if !bridge.Supported(bridge.OpenAIChatToAnthropic) {
		t.Fatal("expected OpenAIChatToAnthropic to be supported")
	}
	if bridge.Supported("unknown-bridge") {
		t.Fatal("expected unknown bridge not to be supported")
	}
	if _, _, err := bridge.TranslateRequest("unknown-bridge", "claude-sonnet-4-5", false, []byte(`{}`)); err == nil {
		t.Fatal("expected unsupported bridge to fail")
	}
}

func TestGenAIToAnthropicRequestTranslationAndSecurity(t *testing.T) {
	imgB64 := base64.StdEncoding.EncodeToString([]byte("fakepngbytes"))
	req := `{
		"model": "models/gemini-2.5-pro",
		"systemInstruction": {"role": "system", "parts": [{"text": "be concise"}]},
		"contents": [
			{
				"role": "user",
				"parts": [
					{"text": "check image and weather"},
					{"inlineData": {"mimeType": "image/png", "data": "` + imgB64 + `"}}
				]
			},
			{
				"role": "model",
				"parts": [
					{"text": "thinking with sig", "thought": true, "thoughtSignature": "sig-valid"},
					{"text": "unsigned thought dropped", "thought": true},
					{"functionCall": {"name": "get_weather", "args": {"city": "NYC"}}}
				]
			},
			{
				"role": "function",
				"parts": [
					{"functionResponse": {"name": "get_weather", "response": {"temp": 72}}}
				]
			}
		],
		"tools": [{
			"functionDeclarations": [{
				"name": "get_weather",
				"description": "weather lookup",
				"parameters": {
					"type": "OBJECT",
					"properties": {"city": {"type": "STRING"}},
					"required": ["city"]
				}
			}]
		}],
		"toolConfig": {"functionCallingConfig": {"mode": "ANY", "allowedFunctionNames": ["get_weather"]}},
		"generationConfig": {
			"maxOutputTokens": 2048,
			"temperature": 0.4,
			"topP": 0.9,
			"topK": 40,
			"stopSequences": ["END"],
			"thinkingConfig": {"thinkingBudget": 1024, "includeThoughts": true}
		}
	}`

	out, stream, err := bridge.TranslateRequest(bridge.GenAIToAnthropic, "claude-sonnet-4-5", true, []byte(req))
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
	if doc["model"] != "claude-sonnet-4-5" || doc["stream"] != true {
		t.Fatalf("unexpected top-level fields: %s", out)
	}
	sysBlocks, _ := doc["system"].([]any)
	if len(sysBlocks) != 1 {
		t.Fatalf("expected 1 structured system block, got %+v", doc["system"])
	}
	sys0, _ := sysBlocks[0].(map[string]any)
	if sys0["type"] != "text" || sys0["text"] != "be concise" {
		t.Fatalf("unexpected system block: %+v", sys0)
	}
	if cc, _ := sys0["cache_control"].(map[string]any); cc["type"] != "ephemeral" {
		t.Fatalf("expected ephemeral cache_control on stable system block: %+v", sys0)
	}
	if doc["max_tokens"] != float64(2048) || doc["temperature"] != 0.4 || doc["top_p"] != 0.9 || doc["top_k"] != float64(40) {
		t.Fatalf("unexpected generation params: %s", out)
	}
	thinking, _ := doc["thinking"].(map[string]any)
	if thinking["type"] != "enabled" || thinking["budget_tokens"] != float64(1024) {
		t.Fatalf("unexpected thinking config: %+v", thinking)
	}
	tc, _ := doc["tool_choice"].(map[string]any)
	if tc["type"] != "tool" || tc["name"] != "get_weather" {
		t.Fatalf("unexpected tool_choice: %+v", tc)
	}
	tools, _ := doc["tools"].([]any)
	t0, _ := tools[0].(map[string]any)
	schema, _ := t0["input_schema"].(map[string]any)
	if schema["type"] != "object" {
		t.Fatalf("expected normalized lowercase schema type, got %+v", schema)
	}

	msgs, _ := doc["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("expected 3 messages, got %d: %s", len(msgs), out)
	}
	// Verify assistant message preserved signed thinking + tool_use and dropped unsigned thought.
	m1, _ := msgs[1].(map[string]any)
	m1c, _ := m1["content"].([]any)
	if len(m1c) != 2 {
		t.Fatalf("expected 2 blocks (signed thinking + tool_use), got %+v", m1c)
	}
	b0, _ := m1c[0].(map[string]any)
	if b0["type"] != "thinking" || b0["signature"] != "sig-valid" {
		t.Fatalf("unexpected thinking block: %+v", b0)
	}
	b1, _ := m1c[1].(map[string]any)
	toolUseID, _ := b1["id"].(string)
	if b1["type"] != "tool_use" || toolUseID == "" {
		t.Fatalf("unexpected tool_use block: %+v", b1)
	}
	// Verify functionResponse matched synthetic tool_use_id.
	m2, _ := msgs[2].(map[string]any)
	m2c, _ := m2["content"].([]any)
	tr, _ := m2c[0].(map[string]any)
	if tr["type"] != "tool_result" || tr["tool_use_id"] != toolUseID {
		t.Fatalf("tool_result did not match tool_use_id %q: %+v", toolUseID, tr)
	}

	// ThinkingLevel mapping + default max_tokens when omitted.
	for level, wantEffort := range map[string]string{
		"MINIMAL": "low",
		"LOW":     "low",
		"MEDIUM":  "medium",
		"HIGH":    "high",
	} {
		lvlReq := `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingLevel":"` + level + `"}}}`
		lvlOut, lvlStream, err := bridge.TranslateRequest(bridge.GenAIToAnthropic, "claude-opus-4-6", false, []byte(lvlReq))
		if err != nil || lvlStream {
			t.Fatalf("thinkingLevel %s failed: err=%v stream=%v", level, err, lvlStream)
		}
		var ldoc map[string]any
		_ = json.Unmarshal(lvlOut, &ldoc)
		th, _ := ldoc["thinking"].(map[string]any)
		oc, _ := ldoc["output_config"].(map[string]any)
		if ldoc["max_tokens"] != float64(4096) || th["type"] != "adaptive" || oc["effort"] != wantEffort {
			t.Fatalf("level %s unexpected: %s", level, lvlOut)
		}
	}

	// Fail-closed cases.
	badInputs := []string{
		`not json`,
		`{"contents":[{"parts":[{"text":"hi"}]}]}{"extra":1}`,
		`{"contents":[{"parts":[{"text":"hi"}]}],"contents":[]}`,
		`{"cachedContent":"cachedContents/1","contents":[{"parts":[{"text":"hi"}]}]}`,
		`{"unknownTop":true,"contents":[{"parts":[{"text":"hi"}]}]}`,
		`{"systemInstruction":{"parts":[{"text":"a"}]},"system_instruction":{"parts":[{"text":"b"}]},"contents":[{"parts":[{"text":"hi"}]}]}`,
		`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":0}}`,
		`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":-5}}`,
		`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingBudget":512,"thinkingLevel":"HIGH"}}}`,
		`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingLevel":"BOGUS"}}}`,
		`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":100,"thinkingConfig":{"thinkingBudget":200}}}`,
		`{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"application/pdf","data":"` + imgB64 + `"}}]}]}`,
		`{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"image/png","data":"not-base64!!!"}}]}]}`,
		`{"contents":[{"role":"model","parts":[{"thought":true,"text":"only unsigned thought"}]}]}`,
		`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"googleSearch":{}}]}`,
	}
	for _, bad := range badInputs {
		if _, _, err := bridge.TranslateRequest(bridge.GenAIToAnthropic, "claude-sonnet-4-5", false, []byte(bad)); err == nil {
			t.Fatalf("expected GenAI TranslateRequest to fail closed for %s", bad)
		}
	}
}

func TestOpenAIChatToAnthropicRequestTranslationAndSecurity(t *testing.T) {
	req := `{
		"model": "gpt-5",
		"messages": [
			{"role": "developer", "content": "follow policy"},
			{"role": "user", "content": "check NYC"},
			{"role": "assistant", "content": "", "tool_calls": [{"id": "call_1", "type": "function", "function": {"name": "weather", "arguments": "{\"city\":\"NYC\"}"}}]},
			{"role": "tool", "tool_call_id": "call_1", "content": "72F"}
		],
		"tools": [{"type": "function", "function": {"name": "weather", "description": "get weather", "parameters": {"type": "object", "properties": {"city": {"type": "string"}}}}}],
		"tool_choice": "required",
		"parallel_tool_calls": false,
		"max_completion_tokens": 1024,
		"temperature": 0.2,
		"top_p": 0.95,
		"stop": "STOP",
		"stream": true,
		"stream_options": {"include_usage": true},
		"reasoning_effort": "xhigh",
		"user": "alice"
	}`

	out, stream, err := bridge.TranslateRequest(bridge.OpenAIChatToAnthropic, "claude-opus-4-6", false, []byte(req))
	if err != nil {
		t.Fatalf("TranslateRequest: %v", err)
	}
	if !stream {
		t.Fatal("expected effective stream=true from body stream flag")
	}
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["model"] != "claude-opus-4-6" || doc["max_tokens"] != float64(1024) || doc["stream"] != true {
		t.Fatalf("unexpected OpenAI->Anthropic output: %s", out)
	}
	sysBlocks, _ := doc["system"].([]any)
	if len(sysBlocks) != 1 {
		t.Fatalf("expected 1 structured system block, got %+v", doc["system"])
	}
	sys0, _ := sysBlocks[0].(map[string]any)
	if sys0["type"] != "text" || sys0["text"] != "follow policy" {
		t.Fatalf("unexpected system block: %+v", sys0)
	}
	if cc, _ := sys0["cache_control"].(map[string]any); cc["type"] != "ephemeral" {
		t.Fatalf("expected ephemeral cache_control on stable system block: %+v", sys0)
	}
	th, _ := doc["thinking"].(map[string]any)
	oc, _ := doc["output_config"].(map[string]any)
	if th["type"] != "adaptive" || oc["effort"] != "max" {
		t.Fatalf("expected adaptive thinking + max effort for xhigh, got th=%+v oc=%+v", th, oc)
	}
	tc, _ := doc["tool_choice"].(map[string]any)
	if tc["type"] != "any" || tc["disable_parallel_tool_use"] != true {
		t.Fatalf("unexpected tool_choice: %+v", tc)
	}
	if stops, _ := doc["stop_sequences"].([]any); len(stops) != 1 || stops[0] != "STOP" {
		t.Fatalf("unexpected stop_sequences: %+v", doc["stop_sequences"])
	}

	// Verify effort mapping for none/low/medium/high/minimal and default max_tokens.
	noneOut, _, err := bridge.TranslateRequest(bridge.OpenAIChatToAnthropic, "claude-opus-4-6", false, []byte(`{"messages":[{"role":"user","content":"hi"}],"reasoning_effort":"none"}`))
	if err != nil {
		t.Fatalf("effort none: %v", err)
	}
	var noneDoc map[string]any
	_ = json.Unmarshal(noneOut, &noneDoc)
	if th, _ := noneDoc["thinking"].(map[string]any); th["type"] != "disabled" {
		t.Fatalf("effort none thinking = %+v, want disabled", th)
	}
	for effort, want := range map[string]string{"minimal": "low", "low": "low", "medium": "medium", "high": "high"} {
		r := `{"messages":[{"role":"user","content":"hi"}],"reasoning_effort":"` + effort + `"}`
		o, _, err := bridge.TranslateRequest(bridge.OpenAIChatToAnthropic, "claude-opus-4-6", false, []byte(r))
		if err != nil {
			t.Fatalf("effort %s: %v", effort, err)
		}
		var d map[string]any
		_ = json.Unmarshal(o, &d)
		eOut, _ := d["output_config"].(map[string]any)
		if d["max_tokens"] != float64(4096) || eOut["effort"] != want {
			t.Fatalf("effort %s got %s", effort, o)
		}
	}

	// Fail-closed cases.
	for _, bad := range []string{
		`{"messages":[{"role":"user","content":"hi"}],"reasoning_effort":"bogus"}`,
		`{"messages":[{"role":"user","content":"hi"}],"max_tokens":100,"max_completion_tokens":200}`,
		`{"messages":[{"role":"user","content":"hi"}],"max_tokens":0}`,
		`{"messages":[{"role":"user","content":"hi"}],"store":true}`,
		`{"messages":[{"role":"user","content":"hi"}],"n":2}`,
		`{"messages":[{"role":"user","content":"hi"}],"tools":[{"type":"web_search"}]}`,
		`{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://evil.test/a.png"}}]}]}`,
		`{"messages":[{"role":"user","content":"hi"}],"unknown_field":1}`,
		`{"messages":[{"role":"user","content":"hi"}],"Messages":[]}`,
		`{"messages":[{"role":"assistant","content":"hi"}]}`,
	} {
		if _, _, err := bridge.TranslateRequest(bridge.OpenAIChatToAnthropic, "claude-opus-4-6", false, []byte(bad)); err == nil {
			t.Fatalf("expected OpenAI TranslateRequest to fail closed for %s", bad)
		}
	}
}

func TestBridgeUnaryAndSSEStreamingResponsesAndErrorPassthrough(t *testing.T) {
	const anthropicUnary = `{
		"id": "msg_u1",
		"type": "message",
		"role": "assistant",
		"model": "claude-sonnet-4-5",
		"content": [
			{"type": "thinking", "thinking": "chain of thought", "signature": "sig-1"},
			{"type": "text", "text": "calling tool"},
			{"type": "tool_use", "id": "toolu_1", "name": "lookup", "input": {"q": "go"}}
		],
		"stop_reason": "tool_use",
		"usage": {
			"input_tokens": 100,
			"cache_read_input_tokens": 40,
			"cache_creation_input_tokens": 10,
			"output_tokens": 50,
			"output_tokens_details": {"thinking_tokens": 20}
		}
	}`

	// 1. Unary GenAI translation.
	recGen := httptest.NewRecorder()
	rwGen := bridge.NewResponseWriter(recGen, bridge.GenAIToAnthropic, "gemini-2.5-pro", false)
	rwGen.Header().Set("X-Request-Id", "req-u1")
	rwGen.WriteHeader(http.StatusOK)
	_, _ = rwGen.Write([]byte(anthropicUnary))
	if err := rwGen.Finish(); err != nil {
		t.Fatalf("Finish unary GenAI: %v", err)
	}
	if recGen.Code != http.StatusOK || recGen.Header().Get("X-Request-Id") != "req-u1" {
		t.Fatalf("unexpected unary status/headers: %d %+v", recGen.Code, recGen.Header())
	}
	var gResp map[string]any
	if err := json.Unmarshal(recGen.Body.Bytes(), &gResp); err != nil {
		t.Fatalf("unmarshal GenAI response: %v (%s)", err, recGen.Body.String())
	}
	um, _ := gResp["usageMetadata"].(map[string]any)
	// promptTotal = 100 + 40 + 10 = 150; cached = 40; candidates = 50 - 20 = 30; thoughts = 20; total = 200
	if um["promptTokenCount"] != float64(150) || um["cachedContentTokenCount"] != float64(40) || um["candidatesTokenCount"] != float64(30) || um["thoughtsTokenCount"] != float64(20) || um["totalTokenCount"] != float64(200) {
		t.Fatalf("unexpected GenAI usageMetadata: %+v", um)
	}
	cands, _ := gResp["candidates"].([]any)
	c0, _ := cands[0].(map[string]any)
	parts, _ := c0["content"].(map[string]any)["parts"].([]any)
	if len(parts) != 3 || c0["finishReason"] != "STOP" {
		t.Fatalf("unexpected GenAI candidate: %+v", c0)
	}

	// 2. Unary OpenAI translation.
	recOAI := httptest.NewRecorder()
	rwOAI := bridge.NewResponseWriter(recOAI, bridge.OpenAIChatToAnthropic, "gpt-5", false)
	rwOAI.WriteHeader(http.StatusOK)
	_, _ = rwOAI.Write([]byte(anthropicUnary))
	if err := rwOAI.Finish(); err != nil {
		t.Fatalf("Finish unary OpenAI: %v", err)
	}
	var oResp map[string]any
	if err := json.Unmarshal(recOAI.Body.Bytes(), &oResp); err != nil {
		t.Fatalf("unmarshal OpenAI response: %v", err)
	}
	if oResp["object"] != "chat.completion" {
		t.Fatalf("unexpected OpenAI object: %+v", oResp)
	}
	choices, _ := oResp["choices"].([]any)
	ch0, _ := choices[0].(map[string]any)
	msgObj, _ := ch0["message"].(map[string]any)
	if ch0["finish_reason"] != "tool_calls" || msgObj["content"] != "calling tool" || msgObj["reasoning_content"] != "chain of thought" {
		t.Fatalf("unexpected OpenAI message: %+v", ch0)
	}
	oUsage, _ := oResp["usage"].(map[string]any)
	if oUsage["prompt_tokens"] != float64(150) || oUsage["completion_tokens"] != float64(50) || oUsage["total_tokens"] != float64(200) {
		t.Fatalf("unexpected OpenAI usage: %+v", oUsage)
	}

	// 3. SSE streaming translation (chunked across arbitrary byte boundaries).
	anthropicSSE := strings.Join([]string{
		"event: message_start",
		`data: {"type":"message_start","message":{"id":"msg_s1","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[],"usage":{"input_tokens":80,"cache_read_input_tokens":20,"cache_creation_input_tokens":5,"output_tokens":2}}}`,
		"",
		"event: content_block_start",
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
		"",
		"event: ping",
		`data: {"type":"ping"}`,
		"",
		"event: content_block_delta",
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"step 1"}}`,
		"",
		"event: content_block_delta",
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig-s1"}}`,
		"",
		"event: content_block_stop",
		`data: {"type":"content_block_stop","index":0}`,
		"",
		"event: content_block_start",
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
		"",
		"event: content_block_delta",
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"hi "}}`,
		"",
		"event: content_block_stop",
		`data: {"type":"content_block_stop","index":1}`,
		"",
		"event: content_block_start",
		`data: {"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_s1","name":"lookup","input":{}}}`,
		"",
		"event: content_block_delta",
		`data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"q\":"}}`,
		"",
		"event: content_block_delta",
		`data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"\"go\"}"}}`,
		"",
		"event: content_block_stop",
		`data: {"type":"content_block_stop","index":2}`,
		"",
		"event: message_delta",
		`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":35,"output_tokens_details":{"thinking_tokens":15}}}`,
		"",
		"event: message_stop",
		`data: {"type":"message_stop"}`,
		"",
		"",
	}, "\n")

	// Feed 13-byte slices to stress incremental SSE framing under both bridges.
	recGenSSE := httptest.NewRecorder()
	rwGenSSE := bridge.NewResponseWriter(recGenSSE, bridge.GenAIToAnthropic, "gemini-2.5-pro", true)
	rwGenSSE.WriteHeader(http.StatusOK)
	for i := 0; i < len(anthropicSSE); i += 13 {
		end := i + 13
		if end > len(anthropicSSE) {
			end = len(anthropicSSE)
		}
		_, _ = rwGenSSE.Write([]byte(anthropicSSE[i:end]))
	}
	if err := rwGenSSE.Finish(); err != nil {
		t.Fatalf("Finish SSE GenAI: %v", err)
	}
	genSSEOut := recGenSSE.Body.String()
	if !strings.Contains(genSSEOut, `"thought":true`) || !strings.Contains(genSSEOut, `"thoughtSignature":"sig-s1"`) || !strings.Contains(genSSEOut, `"functionCall":{"args":{"q":"go"},"id":"toolu_s1","name":"lookup"}`) || !strings.Contains(genSSEOut, `"finishReason":"STOP"`) || !strings.Contains(genSSEOut, `"promptTokenCount":105`) || !strings.Contains(genSSEOut, `"candidatesTokenCount":20`) || !strings.Contains(genSSEOut, `"thoughtsTokenCount":15`) {
		t.Fatalf("unexpected GenAI SSE stream output:\n%s", genSSEOut)
	}

	recOAISSE := httptest.NewRecorder()
	rwOAISSE := bridge.NewResponseWriter(recOAISSE, bridge.OpenAIChatToAnthropic, "gpt-5", true)
	rwOAISSE.WriteHeader(http.StatusOK)
	for i := 0; i < len(anthropicSSE); i += 11 {
		end := i + 11
		if end > len(anthropicSSE) {
			end = len(anthropicSSE)
		}
		_, _ = rwOAISSE.Write([]byte(anthropicSSE[i:end]))
	}
	if err := rwOAISSE.Finish(); err != nil {
		t.Fatalf("Finish SSE OpenAI: %v", err)
	}
	oaiSSEOut := recOAISSE.Body.String()
	if !strings.Contains(oaiSSEOut, `"object":"chat.completion.chunk"`) || !strings.Contains(oaiSSEOut, `"reasoning_content":"step 1"`) || !strings.Contains(oaiSSEOut, `"finish_reason":"tool_calls"`) || !strings.Contains(oaiSSEOut, `"prompt_tokens":105`) || !strings.Contains(oaiSSEOut, `"completion_tokens":35`) || !strings.Contains(oaiSSEOut, "data: [DONE]\n\n") {
		t.Fatalf("unexpected OpenAI SSE stream output:\n%s", oaiSSEOut)
	}

	// Truncated SSE stream without message_stop must NOT emit [DONE] or finishReason.
	truncSSE := strings.Split(anthropicSSE, "event: message_stop")[0]
	recTrunc := httptest.NewRecorder()
	rwTrunc := bridge.NewResponseWriter(recTrunc, bridge.OpenAIChatToAnthropic, "gpt-5", true)
	rwTrunc.WriteHeader(http.StatusOK)
	_, _ = rwTrunc.Write([]byte(truncSSE))
	_ = rwTrunc.Finish()
	if strings.Contains(recTrunc.Body.String(), "[DONE]") {
		t.Fatalf("truncated Anthropic SSE emitted [DONE]: %s", recTrunc.Body.String())
	}

	// 4. Upstream error (>= 400) passes headers and body straight through unmodified.
	const errBody = `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`
	recErr := httptest.NewRecorder()
	rwErr := bridge.NewResponseWriter(recErr, bridge.GenAIToAnthropic, "gemini-2.5-pro", true)
	rwErr.Header().Set("Content-Type", "application/json")
	rwErr.Header().Set("Retry-After", "9")
	rwErr.WriteHeader(http.StatusTooManyRequests)
	_, _ = io.WriteString(rwErr, errBody)
	if err := rwErr.Finish(); err != nil {
		t.Fatalf("Finish error passthrough: %v", err)
	}
	if recErr.Code != http.StatusTooManyRequests || recErr.Header().Get("Retry-After") != "9" || recErr.Body.String() != errBody {
		t.Fatalf("upstream error was modified: code=%d hdr=%+v body=%s", recErr.Code, recErr.Header(), recErr.Body.String())
	}
}
