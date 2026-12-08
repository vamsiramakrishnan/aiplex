package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestOrgApplyConvergesCurrentTenantAccessPoliciesAndSkipsForeignTenants(t *testing.T) {
	var (
		mu       sync.Mutex
		puts     []string
		policies = map[string]struct {
			Revision uint64          `json:"revision"`
			Spec     json.RawMessage `json:"spec"`
		}{
			"existing-pol": {
				Revision: 4,
				Spec:     json.RawMessage(`{"id":"existing-pol","scope":{"kind":"tenant"},"planes":["model"],"mode":"enforce","rules":[{"id":"r1","effect":"deny","subjects":{"any":true},"targets":{"models":["gpt-4o"]}}]}`),
			},
		}
		tenantsMap = map[string]bool{"platform": true, "product": true}
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/tenant":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tenant": map[string]any{
					"id":         "platform",
					"revision":   1,
					"registered": true,
					"is_home":    true,
					"spec": map[string]any{
						"id":                 "platform",
						"display_name":       "Platform Engineering",
						"status":             "active",
						"isolation_tier":     "shared",
						"allowed_domains":    []string{"platform.example.com"},
						"default_budget_usd": "500",
					},
				},
				"tenancy_mode": "multi",
				"home_tenant":  "platform",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/tenants":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{
						"id": "platform", "revision": 1, "registered": true,
						"spec": map[string]any{"id": "platform", "display_name": "Platform Engineering", "status": "active", "isolation_tier": "shared", "allowed_domains": []string{"platform.example.com"}, "default_budget_usd": "500"},
					},
					{
						"id": "product", "revision": 1, "registered": true,
						"spec": map[string]any{"id": "product", "display_name": "Product Engineering", "status": "active", "isolation_tier": "shared", "allowed_domains": []string{"product.example.com"}, "default_budget_usd": "1000"},
					},
				},
			})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/tenants/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/v1/tenants/")
			mu.Lock()
			exists := tenantsMap[id]
			mu.Unlock()
			if !exists {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "NOT_FOUND", "message": "not found"}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": id, "revision": 1, "registered": true,
				"spec": map[string]any{"id": id, "display_name": id, "status": "active", "isolation_tier": "shared", "allowed_domains": []string{id + ".example.com"}, "default_budget_usd": "500"},
			})
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/v1/tenants/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/v1/tenants/")
			mu.Lock()
			tenantsMap[id] = true
			mu.Unlock()
			raw, _ := io.ReadAll(r.Body)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "revision": 2, "registered": true, "spec": json.RawMessage(raw)})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/policies/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/v1/policies/")
			mu.Lock()
			rec, ok := policies[id]
			mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "NOT_FOUND", "message": "not found"}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "revision": rec.Revision, "spec": rec.Spec})
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/v1/policies/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/v1/policies/")
			raw, _ := io.ReadAll(r.Body)
			mu.Lock()
			prev := policies[id]
			nextRev := prev.Revision + 1
			policies[id] = struct {
				Revision uint64          `json:"revision"`
				Spec     json.RawMessage `json:"spec"`
			}{Revision: nextRev, Spec: json.RawMessage(raw)}
			puts = append(puts, id+"@ifmatch="+r.Header.Get("If-Match"))
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "revision": nextRev, "spec": json.RawMessage(raw)})
		default:
			t.Errorf("unexpected HTTP call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	oldURL, oldToken, oldOutput := apiURL, token, output
	apiURL, token, output = srv.URL, "session", "table"
	t.Cleanup(func() { apiURL, token, output = oldURL, oldToken, oldOutput })

	manifestPath := filepath.Join(t.TempDir(), "org.yaml")
	manifestYAML := `version: aiplex.org/v1
organization:
  name: acme
  aiplex_url: https://aiplex.example.com
tenants:
  - id: platform
    display_name: Platform Engineering
    status: active
    isolation_tier: shared
    allowed_domains:
      - platform.example.com
    default_budget_usd: "500"
    access_points:
      - id: platform-ide
        models:
          - name: claude-sonnet-4-5
            api: anthropic
    access_policies:
      - id: existing-pol
        scope:
          kind: tenant
        planes: [model]
        mode: enforce
        rules:
          - id: r1
            effect: deny
            subjects:
              any: true
            targets:
              models: [claude-opus-*]
      - id: new-pol
        scope:
          kind: access_point
          id: platform-ide
        planes: [model]
        mode: enforce
        rules:
          - id: r2
            effect: deny
            subjects:
              groups:
                - source: okta
                  id: interns
            targets:
              models: [gpt-4o]
  - id: product
    display_name: Product Engineering
    status: active
    isolation_tier: shared
    allowed_domains:
      - product.example.com
    default_budget_usd: "1000"
    access_points:
      - id: product-ide
        models:
          - name: gemini-2.5-pro
            api: genai
    access_policies:
      - id: product-only-pol
        scope:
          kind: tenant
        planes: [model]
        mode: enforce
        rules:
          - id: r3
            effect: deny
            subjects:
              any: true
            targets:
              models: [gemini-2.5-pro]
`
	if err := os.WriteFile(manifestPath, []byte(manifestYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Dry-run makes zero PUT /policies calls and reports planned actions + foreign tenant skip.
	var dryOut, dryErr bytes.Buffer
	cmd := orgApplyCmd()
	cmd.SetOut(&dryOut)
	cmd.SetErr(&dryErr)
	cmd.SetArgs([]string{"-f", manifestPath, "--dry-run"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("org apply --dry-run failed: %v\nstderr=%s", err, dryErr.String())
	}
	mu.Lock()
	dryPuts := len(puts)
	mu.Unlock()
	if dryPuts != 0 {
		t.Fatalf("expected 0 PUT policy writes during --dry-run, got %v", puts)
	}
	if !strings.Contains(dryOut.String(), "product") || !strings.Contains(dryOut.String(), "platform") {
		t.Fatalf("unexpected dry-run output:\n%s", dryOut.String())
	}

	// 2. Real apply converges current tenant ("platform") policies with proper If-Match and skips "product".
	var out, errBuf bytes.Buffer
	cmd = orgApplyCmd()
	cmd.SetOut(&out)
	cmd.SetErr(&errBuf)
	cmd.SetArgs([]string{"-f", manifestPath})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("org apply failed: %v\nstderr=%s", err, errBuf.String())
	}
	mu.Lock()
	putsCopy := append([]string(nil), puts...)
	mu.Unlock()
	joinedPuts := strings.Join(putsCopy, ",")
	if !strings.Contains(joinedPuts, "existing-pol@ifmatch=4") || !strings.Contains(joinedPuts, "new-pol@ifmatch=0") {
		t.Fatalf("unexpected policy PUT calls: %v", putsCopy)
	}
	if strings.Contains(joinedPuts, "product-only-pol") {
		t.Fatalf("non-current tenant policy should have been skipped: %v", putsCopy)
	}
	outStr := out.String()
	for _, want := range []string{
		"policy/existing-pol: updated (revision=5)",
		"policy/new-pol: created (revision=1)",
		"tenant/product: skipped 1 access policy(s)",
	} {
		if !strings.Contains(outStr, want) {
			t.Errorf("expected %q in org apply output:\n%s", want, outStr)
		}
	}
}
