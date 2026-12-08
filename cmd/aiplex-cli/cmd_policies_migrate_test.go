package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestPoliciesMigrateCLI(t *testing.T) {
	var (
		mu   sync.Mutex
		puts []struct {
			path    string
			ifMatch string
			body    string
		}
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/mcp/connections/github":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tenant_id": "tenant",
				"kind":      "tool-connections",
				"id":        "github",
				"revision":  2,
				"spec": map[string]any{
					"id": "github",
					"tools": map[string]any{
						"allow":     []string{"issues.*"},
						"deny":      []string{"issues.delete"},
						"read_only": true,
						"rules": []map[string]any{
							{
								"id":      "agent-guard",
								"when":    `caller.agent == "intern" && !tool.annotations.read_only`,
								"effect":  "deny",
								"message": "blocked",
							},
						},
					},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/access-points/team-ap":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tenant_id": "tenant",
				"kind":      "access-point",
				"id":        "team-ap",
				"revision":  4,
				"spec": map[string]any{
					"id":           "team-ap",
					"caller_kinds": []string{"user"},
					"tools": []map[string]any{
						{
							"connection_ref": "github",
							"expose":         []string{"issues.list"},
						},
					},
					"skill_rules": []map[string]any{
						{
							"id":      "trusted-skill",
							"when":    `trust.tier == "unverified"`,
							"effect":  "deny",
							"message": "unverified skill blocked",
						},
					},
				},
			})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/policies/"):
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "NOT_FOUND", "message": "not found"})
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/v1/policies/"):
			raw, _ := io.ReadAll(r.Body)
			id := strings.TrimPrefix(r.URL.Path, "/api/v1/policies/")
			mu.Lock()
			puts = append(puts, struct {
				path    string
				ifMatch string
				body    string
			}{path: r.URL.Path, ifMatch: r.Header.Get("If-Match"), body: string(raw)})
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":       id,
				"revision": 1,
				"spec":     json.RawMessage(raw),
			})
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "NOT_FOUND", "message": r.Method + " " + r.URL.Path})
		}
	}))
	defer srv.Close()

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AIPLEX_URL", srv.URL)
	t.Setenv("AIPLEX_TOKEN", "test-token")

	// 1. Missing both --connection and --access-point fails cleanly with exitUsage.
	_, errOut, code := gpRun(t, "policies", "migrate")
	if code != exitUsage || !strings.Contains(errOut, "--connection") {
		t.Fatalf("expected usage error when flags omitted, got code=%d err=%s", code, errOut)
	}

	// 2. Dry-run with -o json converts without issuing any PUT calls.
	out, errOut, code := gpRun(t, "policies", "migrate", "--connection", "github", "--access-point", "team-ap", "-o", "json")
	if code != exitOK {
		t.Fatalf("dry-run migrate failed: code=%d err=%s out=%s", code, errOut, out)
	}
	var dryPayload struct {
		Policies []map[string]any `json:"policies"`
	}
	if err := json.Unmarshal([]byte(out), &dryPayload); err != nil {
		t.Fatalf("invalid JSON dry-run output: %v\n%s", err, out)
	}
	if len(dryPayload.Policies) != 3 {
		t.Fatalf("expected 3 migrated policies (connection + AP tool + AP skill), got %d:\n%s", len(dryPayload.Policies), out)
	}
	if !strings.Contains(out, "caller.workload") || !strings.Contains(out, "tool.annotations.read_only_hint") {
		t.Fatalf("expected rewritten CEL identifiers in output:\n%s", out)
	}
	mu.Lock()
	if len(puts) != 0 {
		mu.Unlock()
		t.Fatalf("dry-run must not write policies, saw %+v", puts)
	}
	mu.Unlock()

	// 3. Dry-run YAML default format.
	yamlOut, errOut, code := gpRun(t, "policies", "migrate", "--connection", "github")
	if code != exitOK || !strings.Contains(yamlOut, "kind: tool_connection") {
		t.Fatalf("dry-run YAML failed: code=%d err=%s out=%s", code, errOut, yamlOut)
	}

	// 4. --apply sends PUT requests to /api/v1/policies/{id} with If-Match: 0.
	applyOut, errOut, code := gpRun(t, "policies", "migrate", "--connection", "github", "--access-point", "team-ap", "--apply")
	if code != exitOK {
		t.Fatalf("--apply failed: code=%d err=%s out=%s", code, errOut, applyOut)
	}
	if !strings.Contains(applyOut, "Applied access policy migrated-tool-conn-github") {
		t.Fatalf("expected apply confirmation message, got:\n%s", applyOut)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(puts) != 3 {
		t.Fatalf("expected 3 PUT calls on --apply, got %d", len(puts))
	}
	for _, p := range puts {
		if p.ifMatch != "0" {
			t.Fatalf("expected If-Match 0 for %s, got %q", p.path, p.ifMatch)
		}
	}
}
