package devstack

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func mockPost(t *testing.T, path, body string) string {
	t.Helper()
	srv := httptest.NewServer(&MockModels{})
	defer srv.Close()
	resp, err := http.Post(srv.URL+path, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("%s: %d %s", path, resp.StatusCode, raw)
	}
	return string(raw)
}

// The Responses mock answers JSON and SSE with usage on the terminal event
// and is deterministic.
func TestMockResponses(t *testing.T) {
	out := mockPost(t, "/v1/responses", `{"model":"mock-responses","input":"hi there"}`)
	for _, want := range []string{`"object":"response"`, `"status":"completed"`, `"input_tokens":2`, `"output_tokens":`, "You said: hi there"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %s in %s", want, out)
		}
	}
	stream := mockPost(t, "/v1/responses", `{"model":"mock-responses","stream":true,"input":[{"role":"user","content":[{"type":"input_text","text":"hi there"}]}]}`)
	created := strings.Index(stream, "event: response.created")
	delta := strings.Index(stream, "event: response.output_text.delta")
	completed := strings.Index(stream, "event: response.completed")
	if created < 0 || delta < created || completed < delta {
		t.Fatalf("event order wrong: %s", stream)
	}
	// Only the terminal event carries usage; the created snapshot has null.
	if strings.Count(stream, `"usage":{`) != 1 || !strings.Contains(stream[completed:], `"input_tokens":2`) {
		t.Fatalf("usage must appear once, on response.completed: %s", stream)
	}
	if mockPost(t, "/v1/responses", `{"model":"mock-responses","input":"x"}`) == "" {
		t.Fatal("empty")
	}
}

// The seeded placeholder price sets only the token meters: a per-request rate
// of zero the operator never chose would show as "request USD 0".
func TestMockPriceHasNoRequestMeter(t *testing.T) {
	meters := MockPrice("mock-gpt")["meters"].(map[string]any)
	if _, ok := meters["requests"]; ok {
		t.Fatalf("mock price sets a requests meter: %v", meters)
	}
	if _, ok := meters["input_tokens"]; !ok {
		t.Fatalf("mock price lacks token meters: %v", meters)
	}
}

func TestMockResponsesRejectsMissingInput(t *testing.T) {
	srv := httptest.NewServer(&MockModels{})
	defer srv.Close()
	resp, err := http.Post(srv.URL+"/v1/responses", "application/json", strings.NewReader(`{"model":"m"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

func TestMockAnthropicSystemAndPromptCache(t *testing.T) {
	srv := httptest.NewServer(&MockModels{})
	defer srv.Close()
	post := func(path, body string) map[string]any {
		t.Helper()
		resp, err := http.Post(srv.URL+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 {
			t.Fatalf("%s: %d %s", path, resp.StatusCode, raw)
		}
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
		return out
	}

	// Plain string system prompt must be counted in input_tokens (both /messages and /count_tokens).
	plainReq := `{"model":"mock-claude","max_tokens":16,"system":"one two three four five","messages":[{"role":"user","content":"six seven"}]}`
	plain := post("/v1/messages", plainReq)
	usage := plain["usage"].(map[string]any)
	if usage["input_tokens"] != float64(7) || usage["cache_creation_input_tokens"] != float64(0) || usage["cache_read_input_tokens"] != float64(0) {
		t.Fatalf("plain system usage = %+v", usage)
	}
	counted := post("/v1/messages/count_tokens", plainReq)
	if counted["input_tokens"] != float64(7) {
		t.Fatalf("count_tokens with system = %+v", counted)
	}

	// Cached system block: 1st call writes cache, 2nd call hits cache.
	cachedReq := `{"model":"mock-claude","max_tokens":16,"system":[{"type":"text","text":"alpha beta gamma delta epsilon","cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":"user turn one"}]}`
	first := post("/v1/messages", cachedReq)["usage"].(map[string]any)
	if first["input_tokens"] != float64(3) || first["cache_creation_input_tokens"] != float64(5) || first["cache_read_input_tokens"] != float64(0) {
		t.Fatalf("first cached call usage = %+v", first)
	}
	cachedReq2 := `{"model":"mock-claude","max_tokens":16,"system":[{"type":"text","text":"alpha beta gamma delta epsilon","cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":"user turn two"}]}`
	second := post("/v1/messages", cachedReq2)["usage"].(map[string]any)
	if second["input_tokens"] != float64(3) || second["cache_creation_input_tokens"] != float64(0) || second["cache_read_input_tokens"] != float64(5) {
		t.Fatalf("second cached call usage = %+v", second)
	}
}

func TestMockResponsesPromptCache(t *testing.T) {
	srv := httptest.NewServer(&MockModels{})
	defer srv.Close()
	post := func(body string) map[string]any {
		t.Helper()
		resp, err := http.Post(srv.URL+"/v1/responses", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 {
			t.Fatalf("%d %s", resp.StatusCode, raw)
		}
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	r1 := post(`{"model":"mock-responses","instructions":"sys one two three four","input":"first call"}`)
	u1 := r1["usage"].(map[string]any)
	d1 := u1["input_tokens_details"].(map[string]any)
	if u1["input_tokens"] != float64(7) || d1["cached_tokens"] != float64(0) {
		t.Fatalf("first responses usage = %+v", u1)
	}
	r2 := post(`{"model":"mock-responses","instructions":"sys one two three four","input":"second call"}`)
	u2 := r2["usage"].(map[string]any)
	d2 := u2["input_tokens_details"].(map[string]any)
	if u2["input_tokens"] != float64(7) || d2["cached_tokens"] != float64(5) {
		t.Fatalf("second responses usage = %+v", u2)
	}
}

