package modelapi

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGeneratedTextOfStreamEvents(t *testing.T) {
	for _, tc := range []struct {
		name, event string
		want        int64
	}{
		{"gemini text and thought", `{"candidates":[{"content":{"parts":[{"text":"plan","thought":true},{"text":"héllo"}]}}],"usageMetadata":{"promptTokenCount":4}}`, 10},
		{"gemini tool call", `{"candidates":[{"content":{"parts":[{"functionCall":{"name":"read","args":{"path":"a"}}}]}}]}`, 12},
		{"gemini envelope", `{"response":{"candidates":[{"content":{"parts":[{"text":"hello"}]}}]},"traceId":"abc"}`, 5},
		{"gemini grounding repeats the answer", `{"candidates":[{"content":{"parts":[{"text":"hi"}]},"groundingMetadata":{"groundingSupports":[{"segment":{"text":"hi, once more"}}]}}]}`, 2},
		{"chat", `{"choices":[{"delta":{"role":"assistant","content":"hello"}}]}`, 5},
		{"chat reasoning and refusal", `{"choices":[{"delta":{"content":null,"reasoning_content":"why","refusal":"no"}}]}`, 5},
		{"chat reasoning of vLLM", `{"choices":[{"delta":{"reasoning":"why"}}]}`, 3},
		{"chat reasoning under both names", `{"choices":[{"delta":{"reasoning":"why","reasoning_content":"why"}}]}`, 3},
		{"chat tool call", `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"read","arguments":"{\"a\":"}}]}}]}`, 5},
		{"chat with content of another type", `{"choices":[{"delta":{"content":[{"text":"unknown"}],"refusal":"no"}}]}`, 2},
		{"legacy completion", `{"choices":[{"text":"hello"}]}`, 5},
		{"responses text", `{"type":"response.output_text.delta","delta":"hello"}`, 5},
		{"responses tool call", `{"type":"response.function_call_arguments.delta","delta":"{\"a\":1}"}`, 7},
		{"responses sound", `{"type":"response.audio.delta","delta":"UklGRg=="}`, 0},
		{"responses transcript of the sound", `{"type":"response.audio_transcript.delta","delta":"hello"}`, 5},
		{"responses closing event", `{"type":"response.output_text.done","text":"hello"}`, 0},
		{"responses completed", `{"type":"response.completed","response":{"output":[{"content":[{"text":"hello"}]}]}}`, 0},
		{"messages text", `{"type":"content_block_delta","delta":{"type":"text_delta","text":"hello"}}`, 5},
		{"messages thinking", `{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"why"}}`, 3},
		{"messages tool call", `{"type":"content_block_delta","delta":{"type":"input_json_delta","partial_json":"{\"a\":"}}`, 5},
		{"messages signature", `{"type":"content_block_delta","delta":{"type":"signature_delta","signature":"EqQBCg"}}`, 0},
		{"messages end", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":12}}`, 0},
		{"interaction text", `{"event_type":"step.delta","delta":{"type":"text","text":"hello"}}`, 5},
		{"interaction thought", `{"event_type":"step.delta","delta":{"type":"thought_summary","content":{"type":"text","text":"why"}}}`, 3},
		{"converse text", `{"contentBlockIndex":0,"delta":{"text":"hello"}}`, 5},
		{"converse reasoning", `{"contentBlockIndex":0,"delta":{"reasoningContent":{"text":"why"}}}`, 3},
		{"converse tool call", `{"contentBlockIndex":0,"delta":{"toolUse":{"input":"{\"a\":"}}}`, 5},
		{"unknown event", `{"type":"ping"}`, 0},
	} {
		payload := nativePayload{data: []byte(tc.event)}
		if err := payload.decodeRoot(); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := payload.generatedText(); got != tc.want {
			t.Errorf("%s: got %d bytes, want %d", tc.name, got, tc.want)
		}
	}
}

// A lease learns how much text arrived, also if the stream breaks off.
func TestLeaseReceivesTheSizeOfTheGeneratedText(t *testing.T) {
	want := map[string]string{
		"azure-openai/responses.sse":                          "Hi",
		"azure-openai/chat.interrupted.sse":                   "Partial",
		"anthropic/messages.sse":                              "Summarized reasoning." + "Synthetic answer.",
		"anthropic/messages-interrupted.sse":                  "Partial answer that never",
		"anthropic/bedrock-converse-stream.jsonl":             "Synthetic answer.",
		"anthropic/bedrock-converse-stream-interrupted.jsonl": "Synthetic",
		"anthropic/bedrock-invoke-stream-interrupted.jsonl":   "Synthetic",
		"google/vertex-generate-interrupted.sse":              "Synthetic ",
		"google/vertex-openai-chat-interrupted.sse":           "Synthetic",
		"google/vertex-interactions-interrupted.sse":          "Synthetic.",
	}
	for _, route := range usageRoutes() {
		name := route.provider + "/" + route.file
		text, listed := want[name]
		if !listed {
			continue
		}
		delete(want, name)
		t.Run(name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("testdata", "usage-formats", route.provider, route.file))
			if err != nil {
				t.Fatal(err)
			}
			run := runFixtureHTTP(t, route, data, modeStrict)
			if len(run.results) != 1 || run.results[0].OutputText != int64(len(text)) {
				t.Fatalf("results %+v, want one with %d bytes of text", run.results, len(text))
			}
			// A lease that counts requests has no use for it.
			if run = runFixtureHTTP(t, route, data, modeCount); len(run.results) != 1 || run.results[0].OutputText != 0 {
				t.Fatalf("results of a request-count lease: %+v", run.results)
			}
		})
	}
	for name := range want {
		t.Errorf("no route for fixture %s", name)
	}
}
