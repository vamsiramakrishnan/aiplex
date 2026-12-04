package devstack

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestAPIUpsertUpdatesExistingResourceWithETag(t *testing.T) {
	var (
		mu       sync.Mutex
		revision = 0
		seen     []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, r.Method+" "+r.Header.Get("If-Match"))
		switch r.Method {
		case http.MethodGet:
			if revision == 0 {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("ETag", `"1"`)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":"local-models","spec":{"surface":{"id":"local-models","origin":"http://127.0.0.1:10001","protocol":"openai-chat","provider":{"id":"openai-compatible"},"models":["mock-gpt"]},"auth":{"type":"none"}}}`))
		case http.MethodPut:
			ifMatch := r.Header.Get("If-Match")
			if revision == 0 && ifMatch == "0" {
				revision = 1
				w.Header().Set("ETag", `"1"`)
				w.WriteHeader(http.StatusCreated)
				return
			}
			if revision == 1 && ifMatch == `"1"` {
				revision = 2
				w.Header().Set("ETag", `"2"`)
				w.WriteHeader(http.StatusOK)
				return
			}
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"code":"REVISION_CONFLICT"}`))
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	api := API{URL: srv.URL, Token: "dev-tok", HTTP: srv.Client()}

	// First call creates with If-Match: 0.
	first, _, err := SurfaceSpec(SeedSurface, "mock", "http://127.0.0.1:10001", MockModel)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.Upsert(context.Background(), "/api/v1/llm/surfaces/local-models", first); err != nil {
		t.Fatalf("first Upsert failed: %v", err)
	}
	// Second call hits 409 on If-Match: 0, reads ETag "1", and succeeds with If-Match: "1".
	second, _, err := SurfaceSpec(SeedSurface, "mock", "http://127.0.0.1:20001", MockModel)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.Upsert(context.Background(), "/api/v1/llm/surfaces/local-models", second); err != nil {
		t.Fatalf("second Upsert failed: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if revision != 2 {
		t.Fatalf("revision = %d, want 2 (seen=%v)", revision, seen)
	}
}
