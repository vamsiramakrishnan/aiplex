package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

func TestAccessPointMCPIgnoresTaskAugmentation(t *testing.T) {
	f := newAPFixture(t)
	call := func(task string) *httptest.ResponseRecorder {
		return mcpPost(f, "/ap/ide/mcp", `{"jsonrpc":"2.0","id":"q","method":"tools/call","params":{"name":"github__search","task":`+task+`}}`)
	}
	if body := call(`{"ttl":60000}`).Body.String(); !strings.Contains(body, "github:search") {
		t.Fatalf("task-augmented call did not run normally: %s", body)
	}
	calls := f.upstreamCalls()
	if len(calls) == 0 {
		t.Fatal("no upstream call")
	}
	for _, c := range calls {
		if strings.Contains(c.Body, `"task"`) {
			t.Fatalf("task augmentation reached the tool server: %s", c.Body)
		}
	}
	if w := call(`1`); w.Header().Get(errorcode.Header) != "INVALID_PARAMS" || !strings.Contains(w.Body.String(), "params.task must be an object") {
		t.Fatalf("non-object task accepted: %s", w.Body.String())
	}
	if got := len(f.upstreamCalls()); got != len(calls) {
		t.Fatalf("invalid task reached the tool server: %d calls, want %d", got, len(calls))
	}
}

func TestAccessPointTaskHandleKeepsQuotaHold(t *testing.T) {
	f := newAPFixture(t)
	quota := withAPQuota(t, f, []quotaplex.ConcurrencyRule{{ID: "tenant", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 1}})
	// The github tool server answers tools/call with a task handle. The handler
	// is replaced before the first request reaches the server.
	normal := f.upstream.Config.Handler
	f.upstream.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var message struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.Unmarshal(body, &message)
		if r.URL.Path != "/mcp/github" || message.Method != "tools/call" {
			r.Body = io.NopCloser(bytes.NewReader(body))
			normal.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(message.ID)+`,"result":{"task":{"taskId":"task-handle-t1","status":"working"}}}`)
	})

	w := mcpPost(f, "/ap/ide/mcp", apSearchCall)
	if w.Header().Get(errorcode.Header) != "UPSTREAM_TASK_UNSUPPORTED" || strings.Contains(w.Body.String(), "task-handle-t1") {
		t.Fatalf("task handle answer: %s %s", w.Header().Get(errorcode.Header), w.Body.String())
	}
	attempt := w.Header().Get("X-Aiplex-Attempt-ID")
	if attempt == "" {
		t.Fatalf("no attempt ID: %s", w.Body.String())
	}
	info, err := quota.Engines()["tenant"].GetAttempt(context.Background(), "tenant", attempt)
	if err != nil || info.Decision.State != "unknown" || info.UnknownReason == quotaplex.UnknownProviderEnded {
		t.Fatalf("attempt after a task handle: state %q reason %q %v", info.Decision.State, info.UnknownReason, err)
	}
	if w = mcpPost(f, "/ap/ide/mcp", apSearchCall); w.Header().Get(errorcode.Header) != "QUOTA_CONCURRENCY_EXHAUSTED" {
		t.Fatalf("unknown attempt gave up its concurrency place: %s %s", w.Header().Get(errorcode.Header), w.Body.String())
	}
}
