package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

type sparseAuditStore struct {
	pagesCalled int
	maxPages    int
}

func (s *sparseAuditStore) Append(context.Context, Event) error { return nil }

func (s *sparseAuditStore) List(_ context.Context, _ string, _ Filter) (Page, error) {
	s.pagesCalled++
	if s.pagesCalled >= s.maxPages {
		return Page{}, nil
	}
	return Page{
		NextCursor: fmt.Sprintf("cur-%d", s.pagesCalled),
	}, nil
}

func TestAuditRegressions(t *testing.T) {
	t.Run("sparse_export_truncates_at_max_pages", func(t *testing.T) {
		store := &sparseAuditStore{maxPages: 500}
		var buf bytes.Buffer
		written, err := ExportNDJSON(context.Background(), store, "t1", Filter{}, &buf)
		if err != nil {
			t.Fatalf("ExportNDJSON error: %v", err)
		}
		if written != 0 {
			t.Fatalf("written = %d, want 0", written)
		}
		if store.pagesCalled >= 500 {
			t.Fatalf("sparse export scanned unboundedly (%d pages)", store.pagesCalled)
		}
		lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
		var trailer ExportTrailer
		if err := json.Unmarshal([]byte(lines[len(lines)-1]), &trailer); err != nil {
			t.Fatalf("decode trailer: %v (%q)", err, lines[len(lines)-1])
		}
		if trailer.ExportStatus != ExportStatusTruncated || trailer.NextCursor == "" {
			t.Fatalf("trailer = %+v, want export_status=truncated with next_cursor", trailer)
		}
	})

	t.Run("classify_mutation_routes_and_egress_skip", func(t *testing.T) {
		for _, path := range []string{"/api/v1/egress/evaluate", "/api/v1/egress/settle"} {
			_, _, _, skip := ClassifyMutation(http.MethodPost, path)
			if !skip {
				t.Errorf("%s should be skipped from control-plane audit log", path)
			}
		}

		kind, _, _, skip := ClassifyMutation(http.MethodPost, "/api/v1/skills/invocations")
		if skip || kind != "skill_invocation" {
			t.Errorf("/api/v1/skills/invocations = (%q, %v), want (skill_invocation, false)", kind, skip)
		}
		for _, tc := range []struct {
			method string
			path   string
		}{
			{http.MethodPost, "/api/v1/skills"},
			{http.MethodPost, "/api/v1/a2a/shared"},
			{http.MethodPut, "/api/v1/identity/oauth-profiles/corp"},
		} {
			kind, _, _, skip := ClassifyMutation(tc.method, tc.path)
			if skip || kind == "" || kind == "other" {
				t.Errorf("ClassifyMutation(%s, %s) = (%q, skip=%v), want specific resource_kind", tc.method, tc.path, kind, skip)
			}
		}
	})

	t.Run("filter_query_matches_actor_id_and_summary", func(t *testing.T) {
		ev := Event{
			ID:           "aud_1",
			TenantID:     "t1",
			Timestamp:    time.Now().UTC(),
			PrincipalID:  "alice",
			ActorID:      "agent:worker-bot",
			Method:       http.MethodPost,
			Path:         "/api/v1/budgets",
			Action:       "create",
			ResourceKind: "budget",
			Summary:      "Updated quota ceiling for team",
		}
		if !(Filter{Query: "worker-bot"}).Matches(ev) {
			t.Fatal("Filter.Query did not match ActorID")
		}
		if !(Filter{Query: "quota ceiling"}).Matches(ev) {
			t.Fatal("Filter.Query did not match Summary")
		}
	})

	t.Run("summary_truncates_by_runes_without_splitting_utf8", func(t *testing.T) {
		store := NewMemoryStore(10)
		summary := strings.Repeat("é", MaxSummaryLength+10)
		if err := store.Append(context.Background(), Event{
			TenantID:     "t1",
			PrincipalID:  "alice",
			Method:       http.MethodPost,
			Path:         "/api/v1/budgets",
			Action:       "create",
			ResourceKind: "budget",
			Summary:      summary,
		}); err != nil {
			t.Fatal(err)
		}
		page, err := store.List(context.Background(), "t1", Filter{})
		if err != nil || len(page.Events) != 1 {
			t.Fatalf("List = (%+v, %v)", page, err)
		}
		got := page.Events[0].Summary
		if !utf8.ValidString(got) {
			t.Fatalf("truncated summary is invalid UTF-8: %q", got)
		}
		if gotRunes := utf8.RuneCountInString(got); gotRunes != MaxSummaryLength {
			t.Fatalf("truncated summary rune count = %d, want %d", gotRunes, MaxSummaryLength)
		}
	})
}
