package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	if len(lines) != 4 {
		t.Fatalf("expected 4 NDJSON lines (3 events + trailer), got %d: %s", len(lines), buf.String())
	}
	var decoded Event
	if err := json.Unmarshal([]byte(lines[0]), &decoded); err != nil || decoded.TenantID != "t1" {
		t.Fatalf("bad ndjson line: %v (%+v)", err, decoded)
	}
	var trailer ExportTrailer
	if err := json.Unmarshal([]byte(lines[3]), &trailer); err != nil || trailer.ExportStatus != ExportStatusComplete || trailer.Events != 3 {
		t.Fatalf("bad complete trailer: %v (%+v)", err, trailer)
	}
}

type stubAuditStore struct {
	listFn func(ctx context.Context, tenant string, f Filter) (Page, error)
}

func (s stubAuditStore) Append(context.Context, Event) error { return nil }
func (s stubAuditStore) List(ctx context.Context, tenant string, f Filter) (Page, error) {
	return s.listFn(ctx, tenant, f)
}

func TestExportNDJSONStatusTrailersAndFailures(t *testing.T) {
	ctx := context.Background()

	// Nil store fails closed with ErrStoreUnavailable and writes nothing.
	var nilBuf bytes.Buffer
	if n, err := ExportNDJSON(ctx, nil, "t1", Filter{}, &nilBuf); !errors.Is(err, ErrStoreUnavailable) || n != 0 || nilBuf.Len() != 0 {
		t.Fatalf("nil store export = (%d, %v, %q), want (0, ErrStoreUnavailable, empty)", n, err, nilBuf.String())
	}

	// Page-2 failure writes page-1 events followed by error trailer and returns err.
	page2Err := errors.New("db read timeout")
	storePage2Fail := stubAuditStore{
		listFn: func(_ context.Context, _ string, f Filter) (Page, error) {
			if f.Cursor == "" {
				return Page{
					Events:     []Event{{ID: "e2", TenantID: "t1", Timestamp: time.Unix(100, 0).UTC(), Method: http.MethodPut, Path: "/api/v1/budgets/b1", Action: "upsert", ResourceKind: "budget", PrincipalID: "alice", StatusCode: 200}},
					NextCursor: "cur-p2",
				}, nil
			}
			return Page{}, page2Err
		},
	}
	var errBuf bytes.Buffer
	n, err := ExportNDJSON(ctx, storePage2Fail, "t1", Filter{}, &errBuf)
	if !errors.Is(err, page2Err) || n != 1 {
		t.Fatalf("page2 failure = (%d, %v), want (1, page2Err)", n, err)
	}
	lines := strings.Split(strings.TrimSpace(errBuf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines (1 event + error trailer), got %d: %s", len(lines), errBuf.String())
	}
	var errTrailer ExportTrailer
	if err := json.Unmarshal([]byte(lines[1]), &errTrailer); err != nil || errTrailer.ExportStatus != ExportStatusError || errTrailer.Events != 1 || errTrailer.NextCursor != "cur-p2" || errTrailer.Error == "" {
		t.Fatalf("unexpected error trailer: err=%v trailer=%+v", err, errTrailer)
	}
	if strings.Contains(errTrailer.Error, "db read timeout") {
		t.Fatalf("error trailer leaked raw store error: %+v", errTrailer)
	}

	// Truncation at cap emits truncated trailer with resume cursor.
	firstPage := Page{
		Events: []Event{
			{ID: "e3", TenantID: "t1", Timestamp: time.Unix(300, 0).UTC(), Method: http.MethodPut, Path: "/api/v1/budgets/b3", Action: "upsert", ResourceKind: "budget", PrincipalID: "alice", StatusCode: 200},
			{ID: "e2", TenantID: "t1", Timestamp: time.Unix(200, 0).UTC(), Method: http.MethodPut, Path: "/api/v1/budgets/b2", Action: "upsert", ResourceKind: "budget", PrincipalID: "alice", StatusCode: 200},
		},
		NextCursor: "cur-next",
	}
	var truncBuf bytes.Buffer
	written, err := writeExportNDJSONWithCap(ctx, stubAuditStore{}, "t1", Filter{}, firstPage, &truncBuf, 1)
	if err != nil || written != 1 {
		t.Fatalf("capped export = (%d, %v), want (1, nil)", written, err)
	}
	truncLines := strings.Split(strings.TrimSpace(truncBuf.String()), "\n")
	if len(truncLines) != 2 {
		t.Fatalf("expected 2 lines (1 event + truncated trailer), got %d: %s", len(truncLines), truncBuf.String())
	}
	var truncTrailer ExportTrailer
	if err := json.Unmarshal([]byte(truncLines[1]), &truncTrailer); err != nil || truncTrailer.ExportStatus != ExportStatusTruncated || truncTrailer.Events != 1 || truncTrailer.NextCursor == "" {
		t.Fatalf("unexpected truncated trailer: err=%v trailer=%+v", err, truncTrailer)
	}
}
