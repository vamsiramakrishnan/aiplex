package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolauth"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
)

func TestToolSamplingValidation(t *testing.T) {
	u := newDiscoveryUpstream(t, func() string { return searchListing })
	h, _ := authHandler(t, resources.NewMemoryStore(), u.url, apiSecrets{})
	valid := ToolSampling{Model: "chat-model", MaxTokens: 64, MaxRequests: 2}
	with := func(edit func(*ToolSampling)) func(*ToolConnection) {
		return func(c *ToolConnection) {
			s := valid
			edit(&s)
			c.Sampling = &s
		}
	}
	for _, tc := range []struct {
		name string
		edit func(*ToolConnection)
		want string // empty means accepted
	}{
		{"valid", with(func(*ToolSampling) {}), ""},
		{"upper bounds", with(func(s *ToolSampling) {
			s.Model, s.MaxTokens, s.MaxRequests = strings.Repeat("m", 256), 32768, 8
		}), ""},
		{"missing model", with(func(s *ToolSampling) { s.Model = "" }), "sampling model"},
		{"long model", with(func(s *ToolSampling) { s.Model = strings.Repeat("m", 257) }), "sampling model"},
		{"control character", with(func(s *ToolSampling) { s.Model = "chat\nmodel" }), "sampling model"},
		{"zero max_tokens", with(func(s *ToolSampling) { s.MaxTokens = 0 }), "max_tokens"},
		{"large max_tokens", with(func(s *ToolSampling) { s.MaxTokens = 32769 }), "max_tokens"},
		{"zero max_requests", with(func(s *ToolSampling) { s.MaxRequests = 0 }), "max_requests"},
		{"nine max_requests", with(func(s *ToolSampling) { s.MaxRequests = 9 }), "max_requests"},
		{"stateless mode", func(c *ToolConnection) {
			c.Sampling = &valid
			c.Execution.Mode, c.Execution.ProtocolVersion = toolexec.StatelessJSON, "2025-03-26"
		}, "sampling requires"},
		{"no execution", func(c *ToolConnection) {
			// Without execution, auth and tool policy are refused first.
			*c = ToolConnection{ID: c.ID, ResourceURL: c.ResourceURL, Issuer: "https://issuer.example", Sampling: &valid}
			c.Client = toolauth.ClientProfile{ID: "profile", Name: "Tool", ApplicationType: "native", RedirectURIs: []string{"http://127.0.0.1:4321/callback"}}
		}, "sampling requires"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := u.connection()
			tc.edit(&c)
			raw, err := json.Marshal(c)
			if err != nil {
				t.Fatal(err)
			}
			err = h.validateToolConnection(t.Context(), "tenant", c.ID, raw)
			if tc.want == "" && err != nil {
				t.Fatalf("refused: %v", err)
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("error %v, want %q", err, tc.want)
			}
		})
	}
	t.Run("unknown key", func(t *testing.T) {
		c := u.connection()
		c.Sampling = &valid
		raw, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		edited := strings.Replace(string(raw), `"sampling":{`, `"sampling":{"temperature":1,`, 1)
		if edited == string(raw) {
			t.Fatal("no sampling block to edit")
		}
		err = h.validateToolConnection(t.Context(), "tenant", c.ID, []byte(edited))
		if err == nil || !strings.Contains(err.Error(), `unknown field "temperature"`) {
			t.Fatalf("error %v", err)
		}
	})
}

func TestSamplingChatRequest(t *testing.T) {
	cfg := ToolSampling{Model: "chat-model", MaxTokens: 64, MaxRequests: 1}
	const hi = `[{"role":"user","content":{"type":"text","text":"hi"}}]`
	with := func(extra string) string { return `{"messages":` + hi + `,"maxTokens":10` + extra + `}` }
	messages := func(m string) string { return `{"messages":` + m + `,"maxTokens":10}` }
	many := func(n int) string {
		one := `{"role":"user","content":{"type":"text","text":"hi"}}`
		return messages(`[` + strings.Repeat(one+",", n-1) + one + `]`)
	}
	const plain = `{"model":"chat-model","messages":[{"role":"user","content":"hi"}],"max_tokens":10,"stream":false}`
	for _, tc := range []struct {
		name, params string
		want         string // empty means refused
	}{
		{"minimal", with(""), plain},
		{"system prompt first", with(`,"systemPrompt":"be brief","temperature":0,"stopSequences":["x"]`),
			`{"model":"chat-model","messages":[{"role":"system","content":"be brief"},{"role":"user","content":"hi"}],"max_tokens":10,"stream":false,"temperature":0,"stop":["x"]}`},
		{"array parts in order", messages(`[{"role":"assistant","_meta":{},"content":[{"type":"text","text":"a","annotations":{}},{"type":"text","text":"b","_meta":{}}]}]`),
			`{"model":"chat-model","messages":[{"role":"assistant","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]}],"max_tokens":10,"stream":false}`},
		{"max tokens capped", `{"messages":` + hi + `,"maxTokens":100000}`, strings.Replace(plain, `"max_tokens":10`, `"max_tokens":64`, 1)},
		{"ignored fields", with(`,"modelPreferences":{"hints":[{"name":"other-model"}]},"metadata":{"a":1},"_meta":{},"includeContext":"none"`), plain},
		{"missing maxTokens", `{"messages":` + hi + `}`, ""},
		{"zero maxTokens", `{"messages":` + hi + `,"maxTokens":0}`, ""},
		{"fractional maxTokens", `{"messages":` + hi + `,"maxTokens":1.5}`, ""},
		{"image content", messages(`[{"role":"user","content":{"type":"image","data":"eA==","mimeType":"image/png"}}]`), ""},
		{"audio in array", messages(`[{"role":"user","content":[{"type":"text","text":"a"},{"type":"audio","data":"eA=="}]}]`), ""},
		{"tool result", messages(`[{"role":"user","content":{"type":"tool_result","toolUseId":"1","content":[]}}]`), ""},
		{"empty content array", messages(`[{"role":"user","content":[]}]`), ""},
		{"missing content", messages(`[{"role":"user"}]`), ""},
		{"missing text", messages(`[{"role":"user","content":{"type":"text"}}]`), ""},
		{"tools", with(`,"tools":[]`), ""},
		{"toolChoice", with(`,"toolChoice":{"mode":"auto"}`), ""},
		{"task", with(`,"task":{}`), ""},
		{"includeContext", with(`,"includeContext":"allServers"`), ""},
		{"system role", messages(`[{"role":"system","content":{"type":"text","text":"a"}}]`), ""},
		{"unknown field", with(`,"model":"other-model"`), ""},
		{"unknown message field", messages(`[{"role":"user","name":"x","content":{"type":"text","text":"a"}}]`), ""},
		{"too many stopSequences", with(`,"stopSequences":[` + strings.Repeat(`"x",`, 16) + `"x"]`), ""},
		{"no messages", messages(`[]`), ""},
		{"129 messages", many(129), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := samplingChatRequest(cfg, json.RawMessage(tc.params))
			if tc.want == "" {
				if err == nil {
					t.Fatalf("accepted: %s", got)
				}
				return
			}
			if err != nil || string(got) != tc.want {
				t.Fatalf("got %s (%v), want %s", got, err, tc.want)
			}
		})
	}
	if _, err := samplingChatRequest(cfg, json.RawMessage(many(128))); err != nil {
		t.Fatalf("128 messages: %v", err)
	}
}

func TestSamplingResult(t *testing.T) {
	answer := func(reason, message string) string {
		return `{"model":"served-model","choices":[{"finish_reason":"` + reason + `","message":` + message + `}]}`
	}
	const text = `{"role":"assistant","content":"yes"}`
	result := func(stop string) string {
		return `{"role":"assistant","content":{"type":"text","text":"yes"},"model":"served-model","stopReason":"` + stop + `"}`
	}
	for _, tc := range []struct {
		name, body string
		want       string // empty means refused
	}{
		{"stop", answer("stop", text), result("endTurn")},
		{"length", answer("length", text), result("maxTokens")},
		{"content_filter", answer("content_filter", text), ""},
		{"no finish reason", answer("", text), ""},
		{"tool_calls", answer("stop", `{"content":"yes","tool_calls":[{"id":"1"}]}`), ""},
		{"missing content", answer("stop", `{"role":"assistant"}`), ""},
		{"null content", answer("stop", `{"content":null}`), ""},
		{"content not a string", answer("stop", `{"content":[]}`), ""},
		{"missing model", `{"choices":[{"finish_reason":"stop","message":` + text + `}]}`, ""},
		{"no choices", `{"model":"served-model","choices":[]}`, ""},
		{"not JSON", `nope`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := samplingResult([]byte(tc.body))
			if tc.want == "" {
				if err == nil {
					t.Fatalf("accepted: %s", got)
				}
				return
			}
			if err != nil || string(got) != tc.want {
				t.Fatalf("got %s (%v), want %s", got, err, tc.want)
			}
		})
	}
}
