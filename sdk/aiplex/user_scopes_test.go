package aiplex_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// SetUserScopes is apply: it writes at the revision it reads itself.
// SetUserScopesAtRevision is pinned: it sends the caller's revision without
// reading, and a stale one is a revision conflict that is not retried.
func TestUserScopesApplyReadsAndPinnedDoesNot(t *testing.T) {
	principal := "principal-" + strings.Repeat("b", 64)
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, strings.TrimSpace(r.Method+" "+r.Header.Get("If-Match")))
		if r.Method == http.MethodPut {
			if r.Header.Get("If-Match") != "5" {
				w.WriteHeader(http.StatusPreconditionFailed)
				_, _ = w.Write([]byte(`{"code":"REVISION_CONFLICT","message":"configuration changed; reload before retrying"}`))
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"user_id": principal, "revision": 5, "scopes": []string{}})
	}))
	defer server.Close()
	c := aiplex.NewClient(server.URL)

	if _, err := c.SetUserScopes(context.Background(), principal, []string{"llm:model:a"}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(seen, ",") != "GET,PUT 5,GET" {
		t.Fatalf("apply requests %v, want a read and a write at the revision read", seen)
	}

	seen = nil
	_, err := c.SetUserScopesAtRevision(context.Background(), principal, []string{"llm:model:a"}, 4)
	if !aiplex.IsRevisionConflict(err) {
		t.Fatalf("stale pinned revision: %v", err)
	}
	if strings.Join(seen, ",") != "PUT 4" {
		t.Fatalf("pinned requests %v, want only the PUT at the given revision", seen)
	}
}
