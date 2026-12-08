package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestClassifyMutation(t *testing.T) {
	cases := []struct {
		method, path     string
		kind, id, action string
		wantSkip         bool
	}{
		{http.MethodPost, "/ap/team-a/v1/chat/completions", "", "", "", true},
		{http.MethodPost, "/otlp/v1/logs", "", "", "", true},
		{http.MethodPost, "/internal/envoy/authorize", "", "", "", true},
		{http.MethodPut, "/api/v1/access-points/eng-prod", "access_point", "eng-prod", "upsert", false},
		{http.MethodDelete, "/api/v1/budgets/monthly-cap", "budget", "monthly-cap", "delete", false},
		{http.MethodPost, "/api/v1/budgets/preview", "budget", "", "preview", false},
		{http.MethodPost, "/api/v1/fleet/rollouts/r1/decisions", "fleet-rollout", "r1", "create", false},
		{http.MethodPut, "/api/v1/fleet/rings/canary", "fleet-ring", "canary", "upsert", false},
		{http.MethodDelete, "/api/v1/fleet/devices/dev-abc", "fleet-device", "dev-abc", "delete", false},
		{http.MethodPost, "/api/v1/fleet/receipts", "", "", "", true},
		{http.MethodPut, "/api/v1/llm/surfaces/vertex-us", "model_surface", "vertex-us", "upsert", false},
		{http.MethodPost, "/api/v1/mcp/connections/github/rules/test", "tool_connection", "github", "test", false},
		{http.MethodPut, "/api/v1/hooks/policies/pii-guard", "hook_policy", "pii-guard", "upsert", false},
		{http.MethodPost, "/api/v1/hooks/policies/pii-guard/test", "hook_policy", "pii-guard", "test", false},
		{http.MethodPut, "/api/v1/policies/interns-no-opus", "access_policy", "interns-no-opus", "upsert", false},
		{http.MethodDelete, "/api/v1/policies/interns-no-opus", "access_policy", "interns-no-opus", "delete", false},
		{http.MethodPost, "/api/v1/policies/interns-no-opus/test", "access_policy", "interns-no-opus", "test", false},
		{http.MethodPost, "/api/v1/policies/explain", "access_policy", "", "explain", false},
		{http.MethodPost, "/api/v1/policies/project", "access_policy", "", "project", false},
		{http.MethodPut, "/api/v1/tenants/acme", "tenant", "acme", "upsert", false},
		{http.MethodPost, "/api/v1/alerts/webhooks/slack-ops/test", "alert_webhook", "slack-ops", "test", false},
		{http.MethodPut, "/api/v1/agents/bot-1/identities/gha", "agent_identity", "bot-1/gha", "upsert", false},
		{http.MethodPost, "/api/v1/usage/price-catalog/import", "price_catalog", "", "import", false},
		{http.MethodPost, "/api/v1/integrations/mdm/render", "mdm_bundle", "", "render", false},
		{http.MethodPost, "/api/v1/integrations/envoylite/render", "envoylite_bundle", "", "render", false},
		{http.MethodPost, "/api/v1/quota/preview", "quota", "", "preview", false},
		{http.MethodPost, "/api/v1/quota/policy/validate", "quota_policy", "", "validate", false},
		{http.MethodPost, "/api/v1/agents/identities/verify", "agent_identity", "", "verify", false},
		{http.MethodPost, "/api/v1/identity/user-providers/verify", "user_identity_provider", "", "verify", false},
		{http.MethodPut, "/api/v1/access-points/test", "access_point", "test", "upsert", false},
	}
	for _, tc := range cases {
		kind, id, action, skip := ClassifyMutation(tc.method, tc.path)
		if skip != tc.wantSkip || kind != tc.kind || id != tc.id || action != tc.action {
			t.Errorf("ClassifyMutation(%s, %s) = (%q, %q, %q, %v), want (%q, %q, %q, %v)",
				tc.method, tc.path, kind, id, action, skip, tc.kind, tc.id, tc.action, tc.wantSkip)
		}
	}
}

func TestMemoryStorePaginationFilterAndExport(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore(100)
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	events := []Event{
		{ID: "e1", Timestamp: base, TenantID: "t1", PrincipalID: "p1", Method: "PUT", Path: "/api/v1/budgets/b1", Action: "upsert", ResourceKind: "budget", ResourceID: "b1", StatusCode: 200},
		{ID: "e2", Timestamp: base.Add(time.Minute), TenantID: "t1", PrincipalID: "p2", Method: "PUT", Path: "/api/v1/access-points/ap1", Action: "upsert", ResourceKind: "access_point", ResourceID: "ap1", StatusCode: 200},
		{ID: "e3", Timestamp: base.Add(2 * time.Minute), TenantID: "t1", PrincipalID: "p1", Method: "DELETE", Path: "/api/v1/budgets/b1", Action: "delete", ResourceKind: "budget", ResourceID: "b1", StatusCode: 204},
		{ID: "e4", Timestamp: base.Add(3 * time.Minute), TenantID: "t2", PrincipalID: "p9", Method: "PUT", Path: "/api/v1/budgets/other", Action: "upsert", ResourceKind: "budget", ResourceID: "other", StatusCode: 200},
	}
	for _, ev := range events {
		if err := store.Append(ctx, ev); err != nil {
			t.Fatalf("append: %v", err)
		}
	}

	page1, err := store.List(ctx, "t1", Filter{Limit: 2})
	if err != nil {
		t.Fatalf("list page 1: %v", err)
	}
	if len(page1.Events) != 2 || page1.Events[0].ID != "e3" || page1.Events[1].ID != "e2" || page1.NextCursor == "" {
		t.Fatalf("unexpected page1: %+v", page1)
	}

	page2, err := store.List(ctx, "t1", Filter{Limit: 2, Cursor: page1.NextCursor})
	if err != nil {
		t.Fatalf("list page 2: %v", err)
	}
	if len(page2.Events) != 1 || page2.Events[0].ID != "e1" || page2.NextCursor != "" {
		t.Fatalf("unexpected page2: %+v", page2)
	}

	filtered, err := store.List(ctx, "t1", Filter{ResourceKind: "budget", Query: "b1"})
	if err != nil {
		t.Fatalf("filtered list: %v", err)
	}
	if len(filtered.Events) != 2 {
		t.Fatalf("expected 2 budget events, got %d", len(filtered.Events))
	}

	var buf bytes.Buffer
	n, err := ExportNDJSON(ctx, store, "t1", Filter{}, &buf)
	if err != nil || n != 3 {
		t.Fatalf("export got (%d, %v), want (3, nil)", n, err)
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 NDJSON lines, got %d", len(lines))
	}
	var decoded Event
	if err := json.Unmarshal([]byte(lines[0]), &decoded); err != nil || decoded.TenantID != "t1" {
		t.Fatalf("bad ndjson line: %v (%+v)", err, decoded)
	}
}
