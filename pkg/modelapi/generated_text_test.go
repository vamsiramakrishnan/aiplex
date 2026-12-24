package modelapi

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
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

func TestGeneratedTextOfCompleteAnswers(t *testing.T) {
	for _, tc := range []struct {
		name, answer string
		want         int64
	}{
		{"chat", `{"choices":[{"message":{"role":"assistant","content":"hello","refusal":null}}]}`, 5},
		{"chat reasoning and tool call", `{"choices":[{"message":{"content":null,"reasoning_content":"why","tool_calls":[{"id":"call_1","function":{"name":"read","arguments":"{\"a\":1}"}}]}}]}`, 10},
		{"chat probabilities repeat the answer", `{"choices":[{"message":{"content":"hi"},"logprobs":{"content":[{"token":"hi","bytes":[104,105]}]}}]}`, 2},
		{"messages", `{"type":"message","content":[{"type":"thinking","thinking":"why","signature":"EqQBCg"},{"type":"text","text":"hello","citations":[{"cited_text":"a page"}]},{"type":"tool_use","name":"read","input":{"a":1}}]}`, 15},
		{"messages results of tools", `{"type":"message","content":[{"type":"mcp_tool_result","content":[{"type":"text","text":"from the server"}]},{"type":"code_execution_tool_result","content":{"stdout":"1"}},{"type":"text","text":"hello"}]}`, 5},
		{"responses", `{"instructions":"be kind","output":[{"type":"reasoning","summary":[{"type":"summary_text","text":"why"}],"encrypted_content":"gAAAA"},{"type":"message","content":[{"type":"output_text","text":"hello"},{"type":"refusal","refusal":"no"}]}]}`, 10},
		{"responses tool calls", `{"output":[{"type":"function_call","name":"read","arguments":"{\"a\":1}"},{"type":"custom_tool_call","name":"sh","input":"ls"}]}`, 9},
		{"interaction", `{"steps":[{"type":"thought","signature":"Eq","summary":[{"type":"text","text":"why"}]},{"type":"model_output","content":[{"type":"text","text":"hello"}]},{"type":"function_call","name":"read","arguments":{"a":1}},{"type":"function_result","content":[{"type":"text","text":"from the client"}]}]}`, 15},
		{"converse", `{"output":{"message":{"content":[{"reasoningContent":{"reasoningText":{"text":"why","signature":"Eq"}}},{"text":"hello"},{"toolUse":{"name":"read","input":{"a":1}}}]}}}`, 15},
		{"embedding", `{"object":"list","data":[{"object":"embedding","embedding":[0.1]}]}`, 0},
	} {
		payload := nativePayload{data: []byte(tc.answer)}
		if err := payload.decodeRoot(); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := payload.generatedText(); got != tc.want {
			t.Errorf("%s: got %d bytes, want %d", tc.name, got, tc.want)
		}
	}
}

// Every recorded answer that is not a stream and can meet a token lease: without a
// usage report that the lease can use, the lease learns the size of the text.
func TestLeaseReceivesTheSizeOfACompleteAnswer(t *testing.T) {
	texts := map[string][]string{
		"Hello from the fixture.":   {"openai/chat.json", "openai/responses.json"},
		"{}Hello from the fixture.": {"openai/responses-web-search.json"},
		"Synthetic answer.": {
			"azure-openai/chat.json", "azure-openai/deployments-chat.json", "azure-openai/responses.json", "openai-compatible/chat.json",
			"openai-compatible/deepseek-chat.json", "openai-compatible/deepseek-chat-cache-hit.json", "openai-compatible/deepseek-chat-inconsistent.json",
			"anthropic/vertex-raw.json", "anthropic/bedrock-invoke.json", "anthropic/bedrock-converse.json", "anthropic/bedrock-invoke-nova.json",
			"google/gemini-interactions.json", "google/vertex-generate.json",
		},
		"Summarized reasoning text.Synthetic answer.": {"anthropic/messages.json"},
		"Synthetic.":                  {"anthropic/messages-code-execution.json", "google/vertex-claude-rawpredict.json", "google/vertex-generate.stream.json"},
		"Synthetic answer text.":      {"google/gemini-generate.json"},
		"Synthetic grounded answer.":  {"google/gemini-generate-tooluse.json", "google/gemini-generate-grounded.json"},
		"Part two.":                   {"google/gemini-generate.stream.json"},
		"Response to sample request.": {"google/vertex-generate-flex.json"},
		"Synthetic reply.":            {"google/vertex-openai-chat.json"},
		"Synthetic open-model reply.": {"google/vertex-maas-chat.json"},
		"": {
			"anthropic/messages-iterations.json", "google/vertex-interactions.json", // recorded without an answer
			"openai/embeddings.json", "google/gemini-embed.json", "google/vertex-embed-predict.json", "google/vertex-generate-image.json",
			"google/gemini-generate-error-429.json", "google/vertex-generate-error-429.json",
			"anthropic/bedrock-invoke-titan-text.json", "anthropic/bedrock-invoke-llama.json", // no token profile reads them
		},
	}
	want := map[string]string{}
	for text, files := range texts {
		for _, file := range files {
			want[file] = text
		}
	}
	for _, route := range usageRoutes() {
		if !strings.HasPrefix(route.transport, "json") || route.strict == strictNotApplicable {
			continue
		}
		name := route.provider + "/" + route.file
		t.Run(name, func(t *testing.T) {
			text, listed := want[name]
			if !listed {
				t.Fatal("say above which text this answer has")
			}
			data, err := os.ReadFile(filepath.Join("testdata", "usage-formats", route.provider, route.file))
			if err != nil {
				t.Fatal(err)
			}
			if route.strict == strictSettles {
				data = regexp.MustCompile(`"(usage|usageMetadata|token_count)"`).ReplaceAll(data, []byte(`"unreported"`))
			}
			run := runFixtureHTTP(t, route, data, modeStrict)
			if len(run.results) != 1 || run.results[0].Terminal || run.results[0].OutputTextBytes != int64(len(text)) {
				t.Fatalf("results %+v, want one without usage and with %d bytes of text", run.results, len(text))
			}
			if run = runFixtureHTTP(t, route, data, modeCount); run.results[0].OutputTextBytes != 0 {
				t.Fatalf("results of a request-count lease: %+v", run.results)
			}
		})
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
			if len(run.results) != 1 || run.results[0].OutputTextBytes != int64(len(text)) {
				t.Fatalf("results %+v, want one with %d bytes of text", run.results, len(text))
			}
			// A lease that counts requests has no use for it.
			if run = runFixtureHTTP(t, route, data, modeCount); len(run.results) != 1 || run.results[0].OutputTextBytes != 0 {
				t.Fatalf("results of a request-count lease: %+v", run.results)
			}
		})
	}
	for name := range want {
		t.Errorf("no route for fixture %s", name)
	}
}
