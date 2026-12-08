package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestParseSurfaceModelLabelFlags(t *testing.T) {
	got, err := parseSurfaceModelLabelFlags([]string{
		"claude-opus-4-6:tier=frontier",
		"claude-opus-4-6:cost_band=high",
		"claude-sonnet-4-5:tier=standard",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got["claude-opus-4-6"]["tier"] != "frontier" || got["claude-opus-4-6"]["cost_band"] != "high" {
		t.Fatalf("unexpected opus labels: %+v", got["claude-opus-4-6"])
	}
	if got["claude-sonnet-4-5"]["tier"] != "standard" {
		t.Fatalf("unexpected sonnet labels: %+v", got["claude-sonnet-4-5"])
	}

	for _, bad := range []string{"missingcolon", "gpt-4o:noeq", ":k=v", "gpt-4o:=v", "gpt-4o:k="} {
		if _, err := parseSurfaceModelLabelFlags([]string{bad}); err == nil {
			t.Errorf("expected error for malformed --model-label %q", bad)
		}
	}
}

func TestLLMSurfaceCreateWithModelLabels(t *testing.T) {
	var (
		mu      sync.Mutex
		putBody string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/modules":
			_, _ = w.Write([]byte(`[{"name":"llmplex","contract_version":"v1"}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/llm/operations":
			_, _ = w.Write([]byte(`{"provider":{"id":"openai"},"operations":[{"id":"openai.v1.chat-completions","protocol":"openai-chat","method":"POST","path":"/v1/chat/completions"},{"id":"openai.v1.responses","protocol":"openai-responses","method":"POST","path":"/v1/responses"},{"id":"openai.v1.embeddings","protocol":"openai-embeddings","method":"POST","path":"/v1/embeddings"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/llm/surfaces/test-openai":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"NOT_FOUND","message":"not found"}`))
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/llm/surfaces/test-openai":
			var buf bytes.Buffer
			_, _ = buf.ReadFrom(r.Body)
			mu.Lock()
			putBody = buf.String()
			mu.Unlock()
			var spec map[string]any
			_ = json.Unmarshal(buf.Bytes(), &spec)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":       "test-openai",
				"revision": 1,
				"spec":     spec,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"NOT_FOUND","message":"unexpected path ` + r.Method + ` ` + r.URL.Path + `"}`))
		}
	}))
	defer srv.Close()

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AIPLEX_URL", srv.URL)
	t.Setenv("AIPLEX_TOKEN", "test-token")

	out, errText, code := runPoliciesCLI(t,
		"llm", "surfaces", "add", "test-openai",
		"--provider", "openai",
		"--models", "gpt-4o,gpt-4o-mini",
		"--model-label", "gpt-4o:tier=frontier",
		"--model-label", "gpt-4o-mini:tier=standard",
		"--secret-ref", "openai-key",
	)
	if code != exitOK {
		t.Fatalf("llm surfaces add failed: code=%d err=%s out=%s", code, errText, out)
	}
	mu.Lock()
	body := putBody
	mu.Unlock()
	if body == "" {
		t.Fatal("expected PUT /api/v1/llm/surfaces/test-openai request")
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("invalid PUT JSON: %v\n%s", err, body)
	}
	surf, _ := payload["surface"].(map[string]any)
	labels, _ := surf["model_labels"].(map[string]any)
	if labels == nil {
		t.Fatalf("expected surface.model_labels in PUT body: %s", body)
	}
	if !strings.Contains(body, `"tier":"frontier"`) || !strings.Contains(body, `"tier":"standard"`) {
		t.Fatalf("missing expected model_labels entries in PUT body: %s", body)
	}
}
