package devstack

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestSeedRestartPreservesUserSettings(t *testing.T) {
	for _, tc := range []struct {
		name, path, current, defaults, want string
	}{
		{
			name:     "surface controls and model additions",
			path:     "/api/v1/llm/surfaces/local-models",
			current:  `{"surface":{"id":"local-models","origin":"http://127.0.0.1:10001","protocol":"openai-chat","provider":{"id":"openai-compatible","stream_usage":"off"},"models":["mock-gpt","extra"],"limits":{"max_body_bytes":12345}},"auth":{"type":"bearer","secret_ref":"operator-key"}}`,
			defaults: `{"surface":{"id":"local-models","origin":"http://127.0.0.1:20001","protocol":"openai-chat","provider":{"id":"openai-compatible","stream_usage":"inject"},"models":["mock-gpt"]},"auth":{"type":"none"}}`,
			want:     `{"surface":{"id":"local-models","origin":"http://127.0.0.1:20001","protocol":"openai-chat","provider":{"id":"openai-compatible","stream_usage":"off"},"models":["mock-gpt","extra"],"limits":{"max_body_bytes":12345}},"auth":{"type":"bearer","secret_ref":"operator-key"}}`,
		},
		{
			name:     "tool allowlist and authentication",
			path:     "/api/v1/mcp/connections/local-tools",
			current:  `{"id":"local-tools","resource_url":"http://127.0.0.1:10002","execution":{"endpoint":"http://127.0.0.1:10002","allowed_tools":["echo"]},"auth":{"type":"bearer","secret_ref":"operator-key"}}`,
			defaults: `{"id":"local-tools","resource_url":"http://127.0.0.1:20002","execution":{"endpoint":"http://127.0.0.1:20002","allowed_tools":["echo","add","reset_counter"]},"auth":{"type":"none"}}`,
			want:     `{"id":"local-tools","resource_url":"http://127.0.0.1:20002","execution":{"endpoint":"http://127.0.0.1:20002","allowed_tools":["echo"]},"auth":{"type":"bearer","secret_ref":"operator-key"}}`,
		},
		{
			name:     "agent identity selection",
			path:     "/api/v1/a2a/connections/local-agent",
			current:  `{"id":"local-agent","provider":"google-agent-runtime","endpoint":"http://127.0.0.1:10003","identity_ref":"operator-identity"}`,
			defaults: `{"id":"local-agent","provider":"google-agent-runtime","endpoint":"http://127.0.0.1:20003","identity_ref":"dev-agent-identity"}`,
			want:     `{"id":"local-agent","provider":"google-agent-runtime","endpoint":"http://127.0.0.1:20003","identity_ref":"operator-identity"}`,
		},
		{
			name:     "access point restrictions",
			path:     "/api/v1/access-points/local",
			current:  `{"id":"local","display_name":"Restricted local","caller_kinds":["user"],"subjects":{"principals":["alice"]},"models":[]}`,
			defaults: `{"id":"local","display_name":"Local development","caller_kinds":["user","agent","client"],"subjects":{},"models":[{"name":"mock-gpt","surface_ref":"local-models"}]}`,
		},
		{
			name:     "exact custom price",
			path:     "/api/v1/usage/prices/mock-gpt",
			current:  `{"id":"mock-gpt","meters":{"input_tokens":{"numerator":9007199254740993,"denominator":100}}}`,
			defaults: `{"id":"mock-gpt","meters":{"input_tokens":{"numerator":15,"denominator":100}}}`,
		},
		{
			name:     "custom names are never rewired",
			path:     "/api/v1/llm/surfaces/my-models",
			current:  `{"surface":{"id":"my-models","origin":"http://127.0.0.1:10004","models":["mine"]}}`,
			defaults: `{"surface":{"id":"my-models","origin":"http://127.0.0.1:20004","models":["default"]}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			stored := json.RawMessage(tc.current)
			updates := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch r.Method {
				case http.MethodGet:
					w.Header().Set("ETag", `"7"`)
					_ = json.NewEncoder(w).Encode(map[string]any{"revision": 7, "spec": stored})
				case http.MethodPut:
					if r.Header.Get("If-Match") == "0" {
						w.WriteHeader(http.StatusConflict)
						return
					}
					if r.Header.Get("If-Match") != `"7"` {
						t.Errorf("update lost optimistic concurrency: %q", r.Header.Get("If-Match"))
						w.WriteHeader(http.StatusPreconditionFailed)
						return
					}
					stored, _ = io.ReadAll(r.Body)
					updates++
					w.WriteHeader(http.StatusNoContent)
				}
			}))
			defer srv.Close()
			api := API{URL: srv.URL, HTTP: srv.Client()}
			if err := api.Upsert(context.Background(), tc.path, json.RawMessage(tc.defaults)); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			want := tc.want
			if want == "" {
				want = tc.current
				if updates != 0 {
					t.Errorf("resource without launcher-owned fields received %d updates", updates)
				}
			}
			decode := func(raw []byte) any {
				var value any
				d := json.NewDecoder(strings.NewReader(string(raw)))
				d.UseNumber()
				if err := d.Decode(&value); err != nil {
					t.Fatal(err)
				}
				return value
			}
			if !reflect.DeepEqual(decode(stored), decode([]byte(want))) {
				t.Fatalf("restart replaced user configuration:\n got %s\nwant %s", stored, want)
			}
		})
	}
}

func TestSeedRestartRejectsIncompatibleModelSurface(t *testing.T) {
	for _, field := range []string{"provider", "protocol", "models"} {
		t.Run(field, func(t *testing.T) {
			current := map[string]any{"surface": map[string]any{
				"origin": "http://127.0.0.1:10001", "protocol": "openai-chat",
				"provider": map[string]any{"id": "openai-compatible"}, "models": []string{"mock-gpt"},
			}}
			surface := current["surface"].(map[string]any)
			switch field {
			case "provider":
				surface[field] = map[string]any{"id": "anthropic"}
			case "protocol":
				surface[field] = "anthropic-messages"
			case "models":
				surface[field] = []string{"custom-only"}
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					w.Header().Set("ETag", `"3"`)
					_ = json.NewEncoder(w).Encode(map[string]any{"spec": current})
					return
				}
				if r.Header.Get("If-Match") != "0" {
					t.Error("incompatible surface was overwritten")
				}
				w.WriteHeader(http.StatusConflict)
			}))
			defer srv.Close()
			defaults, _, err := SurfaceSpec(SeedSurface, "mock", "http://127.0.0.1:20001", MockModel)
			if err != nil {
				t.Fatal(err)
			}
			err = (API{URL: srv.URL, HTTP: srv.Client()}).Upsert(context.Background(), "/api/v1/llm/surfaces/"+SeedSurface, defaults)
			if err == nil || !strings.Contains(err.Error(), "incompatible") {
				t.Fatalf("expected incompatibility error, got %v", err)
			}
			for _, want := range []string{"stored surface.", "selected=", PersistedStatePath, "without --persist", "docs/local-development.md#persistent-restarts", "No changes written to this resource"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q lacks %q", err, want)
				}
			}
			if strings.Contains(err.Error(), "127.0.0.1") {
				t.Errorf("error leaks endpoint: %v", err)
			}
		})
	}
}
