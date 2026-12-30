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
		{http.MethodPost, "/internal/envoy/authorize/ap/team-a/v1/chat/completions", "", "", "", true},
		{http.MethodDelete, "/internal/envoy/authorize/api/v1/budgets/monthly-cap", "", "", "", true},
		{http.MethodPut, "/api/v1/access-points/eng-prod", "access_point", "eng-prod", "upsert", false},
		{http.MethodPost, "/api/v1/access-points/eng-prod/simulate", "access_point", "eng-prod", "simulate", false},
		{http.MethodDelete, "/api/v1/budgets/monthly-cap", "budget", "monthly-cap", "delete", false},
		{http.MethodPost, "/api/v1/budgets/preview", "budget", "", "preview", false},
		{http.MethodPost, "/api/v1/budgets/monthly-cap/adjustments:bulk", "budget", "monthly-cap", "bulk", false},
		{http.MethodPost, "/api/v1/budgets/override-groups/eng/adjustments:bulk", "budget", "override-groups", "bulk", false},
		{http.MethodPost, "/api/v1/usage/licensed-roster:sync", "licensed_roster", "", "sync", false},
		{http.MethodDelete, "/api/v1/usage/licensed-roster/default", "licensed_roster", "default", "delete", false},
		{http.MethodPost, "/api/v1/fleet/rollouts/r1/decisions", "fleet-rollout", "r1", "create", false},
		{http.MethodPut, "/api/v1/fleet/rings/canary", "fleet-ring", "canary", "upsert", false},
		{http.MethodDelete, "/api/v1/fleet/devices/dev-abc", "fleet-device", "dev-abc", "delete", false},
		{http.MethodPost, "/api/v1/fleet/receipts", "", "", "", true},
		{http.MethodPut, "/api/v1/llm/surfaces/vertex-us", "model_surface", "vertex-us", "upsert", false},
		{http.MethodPost, "/api/v1/mcp/connections/github/rules/test", "tool_connection", "github", "test", false},
		{http.MethodPost, "/api/v1/mcp/connections/gh/schema-quarantine/accept", "tool_connection", "gh", "accept", false},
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

func TestCanonicalPayloadAndComputeEntryHash(t *testing.T) {
	loc := time.FixedZone("EST", -5*3600)
	ts := time.Date(2026, 12, 5, 8, 30, 0, 123456789, loc)
	base := Event{
		ID:           "aud_1",
		Timestamp:    ts,
		TenantID:     "acme",
		PrincipalID:  "alice",
		ActorID:      "agent:bot-1",
		Method:       http.MethodPost,
		Path:         "/api/v1/budgets",
		Action:       "create",
		ResourceKind: "budget",
		ResourceID:   "monthly",
		StatusCode:   201,
		DurationMS:   42,
		RequestID:    "req-1",
		TraceID:      "trace-1",
		Summary:      "Budget <monthly> & alert",
		CanonicalURI: "aiplex://acme/budget/monthly",
	}
	p1, err := CanonicalPayload(base)
	if err != nil {
		t.Fatalf("CanonicalPayload: %v", err)
	}
	if !strings.Contains(string(p1), `"timestamp":"2026-12-05T13:30:00.123456789Z"`) {
		t.Fatalf("timestamp not normalized to UTC RFC3339Nano: %s", p1)
	}
	if !strings.Contains(string(p1), `"summary":"Budget <monthly> & alert"`) {
		t.Fatalf("HTML chars escaped unexpectedly: %s", p1)
	}

	withChain := base
	withChain.Timestamp = ts.UTC()
	withChain.ChainSeq = 99
	withChain.PrevHash = GenesisHash
	withChain.EntryHash = "sha256:deadbeef"
	p2, err := CanonicalPayload(withChain)
	if err != nil {
		t.Fatalf("CanonicalPayload withChain: %v", err)
	}
	if !bytes.Equal(p1, p2) {
		t.Fatalf("CanonicalPayload differed across timezone/chain fields:\np1=%s\np2=%s", p1, p2)
	}

	h1 := ComputeEntryHash(GenesisHash, 1, p1)
	if !strings.HasPrefix(h1, "sha256:") || len(h1) != len("sha256:")+64 {
		t.Fatalf("unexpected hash format: %q", h1)
	}
	if h2 := ComputeEntryHash(GenesisHash, 2, p1); h2 == h1 {
		t.Fatal("ComputeEntryHash did not change when seq changed")
	}
	if h3 := ComputeEntryHash("sha256:"+strings.Repeat("1", 64), 1, p1); h3 == h1 {
		t.Fatal("ComputeEntryHash did not change when prevHash changed")
	}
	if h4 := ComputeEntryHash("ab", 1, []byte("cd")); h4 == ComputeEntryHash("a", 1, []byte("bcd")) {
		t.Fatal("ComputeEntryHash collided on boundary shift")
	}
}

func TestMemoryStoreHashChainAndCapWrap(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore(3)
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	// Append 5 events to tenant t1 (exceeds cap=3) and 1 to t2.
	for i := 0; i < 5; i++ {
		err := store.Append(ctx, Event{
			ID:           "e" + string(rune('1'+i)),
			Timestamp:    base.Add(time.Duration(i) * time.Minute),
			TenantID:     "t1",
			PrincipalID:  "alice",
			Method:       http.MethodPut,
			Path:         "/api/v1/budgets/b1",
			Action:       "upsert",
			ResourceKind: "budget",
			ResourceID:   "b1",
			StatusCode:   200,
			CanonicalURI: "aiplex://t1/budget/b1",
			// Caller-supplied chain metadata must be ignored/overwritten.
			ChainSeq:  999,
			PrevHash:  "spoofed",
			EntryHash: "spoofed",
		})
		if err != nil {
			t.Fatalf("append t1[%d]: %v", i, err)
		}
	}
	if err := store.Append(ctx, Event{
		ID:           "other-1",
		Timestamp:    base,
		TenantID:     "t2",
		PrincipalID:  "bob",
		Method:       http.MethodPost,
		Path:         "/api/v1/budgets",
		Action:       "create",
		ResourceKind: "budget",
		StatusCode:   201,
	}); err != nil {
		t.Fatalf("append t2: %v", err)
	}

	page, err := store.List(ctx, "t1", Filter{})
	if err != nil || len(page.Events) != 3 {
		t.Fatalf("list t1 after wrap = (%d, %v), want 3", len(page.Events), err)
	}
	// Newest first: e5 (seq 5), e4 (seq 4), e3 (seq 3).
	if page.Events[0].ChainSeq != 5 || page.Events[1].ChainSeq != 4 || page.Events[2].ChainSeq != 3 {
		t.Fatalf("unexpected seqs after wrap: %d, %d, %d", page.Events[0].ChainSeq, page.Events[1].ChainSeq, page.Events[2].ChainSeq)
	}
	if page.Events[0].PrevHash != page.Events[1].EntryHash || page.Events[1].PrevHash != page.Events[2].EntryHash {
		t.Fatalf("broken prev/entry link across wrap: %+v", page.Events)
	}

	headT1, err := store.ChainHead(ctx, "t1")
	if err != nil {
		t.Fatalf("ChainHead(t1): %v", err)
	}
	if headT1.TenantID != "t1" || headT1.ChainSeq != 5 || headT1.HeadHash != page.Events[0].EntryHash || headT1.EventCount != 3 {
		t.Fatalf("unexpected headT1: %+v", headT1)
	}

	// Appending one more event after wrap links to seq 5's hash.
	if err := store.Append(ctx, Event{
		ID:           "e6",
		Timestamp:    base.Add(6 * time.Minute),
		TenantID:     "t1",
		PrincipalID:  "alice",
		Method:       http.MethodDelete,
		Path:         "/api/v1/budgets/b1",
		Action:       "delete",
		ResourceKind: "budget",
		ResourceID:   "b1",
		StatusCode:   204,
	}); err != nil {
		t.Fatalf("append e6: %v", err)
	}
	after, err := store.List(ctx, "t1", Filter{Limit: 1})
	if err != nil || len(after.Events) != 1 {
		t.Fatalf("list after e6: %+v %v", after, err)
	}
	if after.Events[0].ChainSeq != 6 || after.Events[0].PrevHash != headT1.HeadHash {
		t.Fatalf("e6 did not chain from wrapped head: ev=%+v head=%+v", after.Events[0], headT1)
	}

	headT2, err := store.ChainHead(ctx, "t2")
	if err != nil {
		t.Fatalf("ChainHead(t2): %v", err)
	}
	if headT2.ChainSeq != 1 || headT2.EventCount != 1 {
		t.Fatalf("unexpected headT2: %+v", headT2)
	}

	headEmpty, err := store.ChainHead(ctx, "missing")
	if err != nil {
		t.Fatalf("ChainHead(missing): %v", err)
	}
	if headEmpty.ChainSeq != 0 || headEmpty.HeadHash != "" || headEmpty.EventCount != 0 {
		t.Fatalf("unexpected headEmpty: %+v", headEmpty)
	}
}

type stubExportSigner struct {
	signFn func(ctx context.Context, trailer ExportTrailer) (ExportTrailer, error)
}

func (s stubExportSigner) SignExport(ctx context.Context, trailer ExportTrailer) (ExportTrailer, error) {
	return s.signFn(ctx, trailer)
}

func TestWriteSignedExportNDJSON(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore(50)
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	for i := 0; i < 3; i++ {
		if err := store.Append(ctx, Event{
			ID:           "ev-" + string(rune('1'+i)),
			Timestamp:    base.Add(time.Duration(i) * time.Minute),
			TenantID:     "acme",
			PrincipalID:  "alice",
			Method:       http.MethodPut,
			Path:         "/api/v1/budgets/b1",
			Action:       "upsert",
			ResourceKind: "budget",
			ResourceID:   "b1",
			StatusCode:   200,
		}); err != nil {
			t.Fatal(err)
		}
	}

	firstPage, err := store.List(ctx, "acme", Filter{Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	signer := stubExportSigner{
		signFn: func(_ context.Context, tr ExportTrailer) (ExportTrailer, error) {
			tr.KeyID = "k1"
			tr.Algorithm = "Ed25519"
			tr.Signature = "sig-placeholder"
			return tr, nil
		},
	}

	var buf bytes.Buffer
	written, err := WriteSignedExportNDJSON(ctx, store, "acme", Filter{}, firstPage, &buf, signer)
	if err != nil || written != 3 {
		t.Fatalf("WriteSignedExportNDJSON = (%d, %v), want (3, nil)", written, err)
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("got %d lines, want 4", len(lines))
	}
	var ev0, ev2 Event
	_ = json.Unmarshal([]byte(lines[0]), &ev0)
	_ = json.Unmarshal([]byte(lines[2]), &ev2)
	if ev0.ChainSeq != 3 || ev2.ChainSeq != 1 {
		t.Fatalf("expected newest-first export ordering (3..1), got %d..%d", ev0.ChainSeq, ev2.ChainSeq)
	}
	var tr ExportTrailer
	if err := json.Unmarshal([]byte(lines[3]), &tr); err != nil {
		t.Fatalf("unmarshal trailer: %v", err)
	}
	if tr.TenantID != "acme" || tr.FirstSeq != 1 || tr.LastSeq != 3 || tr.ChainHeadSeq != 3 || tr.ChainHeadHash != ev0.EntryHash || tr.Signature != "sig-placeholder" {
		t.Fatalf("unexpected signed trailer: %+v", tr)
	}

	// Legacy seq=0 rows fall back gracefully without error.
	legacyPage := Page{
		Events: []Event{
			{ID: "leg-2", TenantID: "acme", Timestamp: base.Add(time.Minute), Method: http.MethodPut, Path: "/api/v1/budgets/b1", Action: "upsert", ResourceKind: "budget", PrincipalID: "alice", StatusCode: 200},
			{ID: "leg-1", TenantID: "acme", Timestamp: base, Method: http.MethodPut, Path: "/api/v1/budgets/b1", Action: "upsert", ResourceKind: "budget", PrincipalID: "alice", StatusCode: 200},
		},
	}
	var legBuf bytes.Buffer
	written, err = WriteSignedExportNDJSON(ctx, nil, "acme", Filter{}, legacyPage, &legBuf, signer)
	if err != nil || written != 2 {
		t.Fatalf("legacy signed export = (%d, %v), want (2, nil)", written, err)
	}
	legLines := strings.Split(strings.TrimSpace(legBuf.String()), "\n")
	var legTr ExportTrailer
	if err := json.Unmarshal([]byte(legLines[2]), &legTr); err != nil {
		t.Fatal(err)
	}
	if legTr.FirstSeq != 0 || legTr.LastSeq != 0 || legTr.ChainHeadSeq != 0 || legTr.ChainHeadHash != "" || legTr.Events != 2 || legTr.Signature != "sig-placeholder" {
		t.Fatalf("unexpected legacy trailer: %+v", legTr)
	}

	// Signer failure fails closed and does not emit an unsigned trailer.
	failSigner := stubExportSigner{
		signFn: func(context.Context, ExportTrailer) (ExportTrailer, error) {
			return ExportTrailer{}, errors.New("kms unavailable")
		},
	}
	var failBuf bytes.Buffer
	if _, err := WriteSignedExportNDJSON(ctx, nil, "acme", Filter{}, legacyPage, &failBuf, failSigner); err == nil {
		t.Fatal("expected signer error")
	}
	if strings.Contains(failBuf.String(), "export_status") {
		t.Fatalf("unsigned trailer emitted despite signing failure: %s", failBuf.String())
	}
}
