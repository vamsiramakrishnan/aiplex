package bridge

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBridgeWave2BRegressions(t *testing.T) {
	t.Run("build_usage_never_substitutes_zero_for_nil_counters", func(t *testing.T) {
		inOnly := int64(12)
		gIn := buildGeminiUsage(&anthropicUsage{InputTokens: &inOnly})
		if gIn["promptTokenCount"] != int64(12) {
			t.Fatalf("expected promptTokenCount=12, got %+v", gIn)
		}
		for _, absent := range []string{"candidatesTokenCount", "totalTokenCount", "cachedContentTokenCount", "thoughtsTokenCount"} {
			if _, ok := gIn[absent]; ok {
				t.Fatalf("Gemini usage fabricated %q for nil pointer: %+v", absent, gIn)
			}
		}

		oIn := buildOpenAIUsage(&anthropicUsage{InputTokens: &inOnly})
		if oIn["prompt_tokens"] != int64(12) {
			t.Fatalf("expected prompt_tokens=12, got %+v", oIn)
		}
		for _, absent := range []string{"completion_tokens", "total_tokens", "prompt_tokens_details", "completion_tokens_details"} {
			if _, ok := oIn[absent]; ok {
				t.Fatalf("OpenAI usage fabricated %q for nil pointer: %+v", absent, oIn)
			}
		}

		outOnly := int64(9)
		gOut := buildGeminiUsage(&anthropicUsage{OutputTokens: &outOnly})
		if gOut["candidatesTokenCount"] != int64(9) {
			t.Fatalf("expected candidatesTokenCount=9, got %+v", gOut)
		}
		for _, absent := range []string{"promptTokenCount", "totalTokenCount"} {
			if _, ok := gOut[absent]; ok {
				t.Fatalf("Gemini output-only usage fabricated %q: %+v", absent, gOut)
			}
		}

		oOut := buildOpenAIUsage(&anthropicUsage{OutputTokens: &outOnly})
		if oOut["completion_tokens"] != int64(9) {
			t.Fatalf("expected completion_tokens=9, got %+v", oOut)
		}
		for _, absent := range []string{"prompt_tokens", "total_tokens", "prompt_tokens_details"} {
			if _, ok := oOut[absent]; ok {
				t.Fatalf("OpenAI output-only usage fabricated %q: %+v", absent, oOut)
			}
		}
	})

	t.Run("interleaved_parallel_openai_tool_calls_preserve_block_identity", func(t *testing.T) {
		sse := strings.Join([]string{
			`data: {"id":"chatcmpl-p","object":"chat.completion.chunk","created":1,"model":"gpt-5","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"weather","arguments":""}}]},"finish_reason":null}]}`,
			"",
			`data: {"id":"chatcmpl-p","object":"chat.completion.chunk","created":1,"model":"gpt-5","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_b","type":"function","function":{"name":"clock","arguments":""}}]},"finish_reason":null}]}`,
			"",
			`data: {"id":"chatcmpl-p","object":"chat.completion.chunk","created":1,"model":"gpt-5","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"city\":"}}]},"finish_reason":null}]}`,
			"",
			`data: {"id":"chatcmpl-p","object":"chat.completion.chunk","created":1,"model":"gpt-5","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"arguments":"{\"tz\":"}}]},"finish_reason":null}]}`,
			"",
			`data: {"id":"chatcmpl-p","object":"chat.completion.chunk","created":1,"model":"gpt-5","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"NYC\"}"}}]},"finish_reason":null}]}`,
			"",
			`data: {"id":"chatcmpl-p","object":"chat.completion.chunk","created":1,"model":"gpt-5","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"arguments":"\"UTC\"}"}}]},"finish_reason":null}]}`,
			"",
			`data: {"id":"chatcmpl-p","object":"chat.completion.chunk","created":1,"model":"gpt-5","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
			"",
			`data: [DONE]`,
			"",
			"",
		}, "\n")

		var out bytes.Buffer
		st, err := NewStreamTranslator(&out, AnthropicToOpenAIChat, "claude-sonnet-4-6")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Write([]byte(sse)); err != nil {
			t.Fatal(err)
		}
		if err := st.Finish(); err != nil {
			t.Fatal(err)
		}
		text := out.String()
		if strings.Contains(text, "toolu_b_") || strings.Contains(text, `"name":""`) {
			t.Fatalf("interleaved tool call deltas corrupted into bogus blocks:\n%s", text)
		}
		if strings.Count(text, `"type":"content_block_start"`) != 2 || strings.Count(text, `"type":"content_block_stop"`) != 2 {
			t.Fatalf("expected exactly 2 tool block starts and stops:\n%s", text)
		}
		if !strings.Contains(text, `"index":0,"type":"content_block_delta"`) && !strings.Contains(text, `"index":0`) {
			t.Fatalf("missing index 0 delta in:\n%s", text)
		}
	})

	t.Run("trailing_gemini_usage_chunk_after_finishReason_is_captured", func(t *testing.T) {
		sse := strings.Join([]string{
			`data: {"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"hello"}]},"finishReason":"STOP"}],"modelVersion":"gemini-2.5-pro","responseId":"resp-1"}`,
			"",
			`data: {"usageMetadata":{"promptTokenCount":40,"candidatesTokenCount":10,"totalTokenCount":50},"modelVersion":"gemini-2.5-pro","responseId":"resp-1"}`,
			"",
			"",
		}, "\n")

		var out bytes.Buffer
		st, err := NewStreamTranslator(&out, AnthropicToGenAI, "claude-sonnet-4-6")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Write([]byte(sse)); err != nil {
			t.Fatal(err)
		}
		if err := st.Finish(); err != nil {
			t.Fatal(err)
		}
		text := out.String()
		if !strings.Contains(text, `"input_tokens":40`) || !strings.Contains(text, `"output_tokens":10`) || !strings.Contains(text, "event: message_stop") {
			t.Fatalf("trailing Gemini usageMetadata lost before finish():\n%s", text)
		}
	})

	t.Run("finish_flushes_trailing_line_without_newline_and_multiline_sse_data", func(t *testing.T) {
		sseNoTrailingNL := "data: {\"id\":\"chatcmpl-nl\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"gpt-5\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]"
		var out bytes.Buffer
		st, err := NewStreamTranslator(&out, AnthropicToOpenAIChat, "claude-sonnet-4-6")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Write([]byte(sseNoTrailingNL)); err != nil {
			t.Fatal(err)
		}
		if err := st.Finish(); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "event: message_stop") {
			t.Fatalf("Finish() dropped trailing SSE line without newline:\n%s", out.String())
		}

		var frame bytes.Buffer
		if err := writeSSEEvent(&frame, "message", []byte("line1\nline2")); err != nil {
			t.Fatal(err)
		}
		wantFrame := "event: message\ndata: line1\ndata: line2\n\n"
		if frame.String() != wantFrame {
			t.Fatalf("writeSSEEvent multi-line = %q, want %q", frame.String(), wantFrame)
		}
	})

	t.Run("stream_and_response_writer_enforce_buffer_caps", func(t *testing.T) {
		var out bytes.Buffer
		st, err := NewStreamTranslator(&out, AnthropicToOpenAIChat, "claude-sonnet-4-6")
		if err != nil {
			t.Fatal(err)
		}
		oversizedLine := bytes.Repeat([]byte("a"), 4<<20+1)
		if _, err := st.Write(oversizedLine); err == nil {
			t.Fatal("expected error when SSE lineBuf exceeds cap")
		}

		stData, _ := NewStreamTranslator(&out, AnthropicToOpenAIChat, "claude-sonnet-4-6")
		chunk := []byte("data: " + strings.Repeat("b", 1024*1024) + "\n")
		var dataErr error
		for i := 0; i < 20; i++ {
			if _, dataErr = stData.Write(chunk); dataErr != nil {
				break
			}
		}
		if dataErr == nil {
			t.Fatal("expected error when SSE dataLines exceed cap")
		}

		rec := httptest.NewRecorder()
		rw := NewResponseWriter(rec, AnthropicToOpenAIChat, "claude-sonnet-4-6", false)
		rw.WriteHeader(200)
		oversizedUnary := bytes.Repeat([]byte("z"), 16<<20+1)
		if _, err := rw.Write(oversizedUnary); err == nil {
			t.Fatal("expected error when unary ResponseWriter.buf exceeds cap")
		}
	})

	t.Run("temperature_above_one_and_single_any_undeclared_tool_rejected", func(t *testing.T) {
		oaiHighTemp := `{"messages":[{"role":"user","content":"hi"}],"temperature":1.5}`
		if _, _, err := TranslateRequest(OpenAIChatToAnthropic, "claude-sonnet-4-6", false, []byte(oaiHighTemp)); err == nil {
			t.Fatal("expected OpenAIChatToAnthropic to reject temperature > 1.0")
		}

		genHighTemp := `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"temperature":1.5}}`
		if _, _, err := TranslateRequest(GenAIToAnthropic, "claude-sonnet-4-6", false, []byte(genHighTemp)); err == nil {
			t.Fatal("expected GenAIToAnthropic to reject temperature > 1.0")
		}

		genUndeclaredSingleAny := `{
			"contents":[{"role":"user","parts":[{"text":"hi"}]}],
			"tools":[{"functionDeclarations":[{"name":"get_weather","parameters":{"type":"OBJECT"}}]}],
			"toolConfig":{"functionCallingConfig":{"mode":"ANY","allowedFunctionNames":["undeclared_fn"]}}
		}`
		if _, _, err := TranslateRequest(GenAIToAnthropic, "claude-sonnet-4-6", false, []byte(genUndeclaredSingleAny)); err == nil {
			t.Fatal("expected GenAIToAnthropic to reject undeclared single tool in ANY mode")
		}

		oaiNoneEffort := `{"messages":[{"role":"user","content":"hi"}],"reasoning_effort":"none"}`
		out, _, err := TranslateRequest(OpenAIChatToAnthropic, "claude-sonnet-4-6", false, []byte(oaiNoneEffort))
		if err != nil {
			t.Fatalf("expected reasoning_effort=none to succeed, got %v", err)
		}
		var doc map[string]any
		if err := json.Unmarshal(out, &doc); err != nil {
			t.Fatal(err)
		}
		th, _ := doc["thinking"].(map[string]any)
		if th["type"] != "disabled" {
			t.Fatalf("reasoning_effort=none thinking = %+v, want type=disabled", th)
		}
	})

	t.Run("corrupt_tool_json_refused_in_unary_and_streaming", func(t *testing.T) {
		for _, badInput := range []string{`{"broken":}`, `[1,2]`, `"not-an-object"`} {
			corruptMsg := `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"tool_use","id":"tu_1","name":"lookup","input":` + badInput + `}]}`
			if _, err := TranslateResponse(GenAIToAnthropic, "gemini-2.5-pro", []byte(corruptMsg)); err == nil {
				t.Fatalf("expected GenAIToAnthropic unary response translation to refuse %s", badInput)
			}
			if _, err := TranslateResponse(OpenAIChatToAnthropic, "gpt-5", []byte(corruptMsg)); err == nil {
				t.Fatalf("expected OpenAIChatToAnthropic unary response translation to refuse %s", badInput)
			}
		}

		corruptSSE := strings.Join([]string{
			`event: message_start`,
			`data: {"type":"message_start","message":{"id":"m1","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[]}}`,
			"",
			`event: content_block_start`,
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"tu_1","name":"lookup","input":{}}}`,
			"",
			`event: content_block_delta`,
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"bad\":"}}`,
			"",
			`event: content_block_stop`,
			`data: {"type":"content_block_stop","index":0}`,
			"",
			"",
		}, "\n")
		var out bytes.Buffer
		st, err := NewStreamTranslator(&out, GenAIToAnthropic, "gemini-2.5-pro")
		if err != nil {
			t.Fatal(err)
		}
		if _, writeErr := st.Write([]byte(corruptSSE)); writeErr == nil {
			t.Fatal("expected GenAIToAnthropic stream to refuse corrupt tool_use input JSON instead of emitting {}")
		}
	})
}
