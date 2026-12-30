package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func TestDelegateRequestLeavesOriginalUnchanged(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/ap/r/v1/chat/completions?x=1", strings.NewReader("in"))
	r.Header.Set("Content-Type", "text/plain")
	r.Header.Set("Content-Length", "2")

	inner := delegateRequest(r, &accessPointCall{}, "/api/v1/llm/gateway/s", "s", []byte("out"))
	inner.Header.Set("Content-Type", "application/json")
	inner.Header.Add("Accept", "text/event-stream")
	inner.URL.RawQuery = "y=2"

	if got := r.Header.Get("Content-Type"); got != "text/plain" || r.Header.Get("Content-Length") != "2" || r.Header.Get("Accept") != "" {
		t.Fatalf("original headers changed: %v", r.Header)
	}
	if r.URL.Path != "/ap/r/v1/chat/completions" || r.URL.RawQuery != "x=1" {
		t.Fatalf("original URL changed: %s", r.URL)
	}
	if accessPointCallFrom(r.Context()) != nil {
		t.Fatal("original context gained the call")
	}
}

func TestWithContextCopiesOnlyForANewContext(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	if withContext(r, r.Context()) != r {
		t.Fatal("copied for the same context")
	}
	type key struct{}
	ctx := context.WithValue(r.Context(), key{}, 1)
	if got := withContext(r, ctx); got == r || got.Context() != ctx || r.Context() == ctx {
		t.Fatal("a new context needs a copy that leaves the original alone")
	}
}

func TestNativeToolLeavesCallerBodyUnchanged(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, managedToolResponse)
	}))
	defer upstream.Close()
	t.Setenv("COHESION_HOST_CREDENTIAL", "operator-tool-token")
	store := resources.NewMemoryStore()
	h := cohesionHandler(t, store, upstream.URL)
	cohesionRecord(t, store, "tool-connection", "surface", managedToolConnection(upstream.URL+"/mcp"))
	if h.Drain != nil || h.TenantGate != nil || h.Ledger != nil {
		t.Fatal("admission and usage must hand back the caller's request")
	}
	r := trustedConnectedRequest("/api/v1/mcp/connections/surface/invoke", managedToolBody, []string{"mcp:tools:search"})
	r.Header.Set("Content-Type", "application/json")
	body := r.Body

	w := httptest.NewRecorder()
	h.NativeTool(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("tool call did not complete: %d %s", w.Code, w.Body.String())
	}
	if r.Body != body || r.GetBody != nil {
		t.Fatal("NativeTool changed the caller's request body")
	}
}
