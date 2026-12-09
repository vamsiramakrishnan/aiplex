package usageledger

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestManagedKeysSingleUseAndFilterPropagation(t *testing.T) {
	t.Run("one_managed_record_cannot_suppress_exact_and_trace_only_reported", func(t *testing.T) {
		mk := NewManagedKeys()
		mk.AddManaged(Record{
			Source:          SourceManaged,
			Plane:           PlaneLLM,
			PrincipalID:     "alice",
			RequestID:       "req-1",
			ClientRequestID: "creq-1",
			TraceID:         "0123456789abcdef0123456789abcdef",
			CallerSpanID:    "0123456789abcdef",
		})
		rExact := Record{
			Source:          SourceReported,
			Plane:           PlaneLLM,
			PrincipalID:     "alice",
			ClientRequestID: "creq-1",
			TraceID:         "0123456789abcdef0123456789abcdef",
		}
		rTraceOnly := Record{
			Source:      SourceReported,
			Plane:       PlaneLLM,
			PrincipalID: "alice",
			TraceID:     "0123456789abcdef0123456789abcdef",
		}
		if !mk.Correlates(rExact) {
			t.Fatal("exact matching reported record should correlate")
		}
		if mk.Correlates(rTraceOnly) {
			t.Fatal("trace-only reported record was suppressed after managed record was consumed by exact match")
		}
	})

	t.Run("summarize_prefers_exact_key_over_trace_only_and_never_double_suppresses", func(t *testing.T) {
		ctx := context.Background()
		store := NewMemoryStore()
		base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
		const traceID = "0123456789abcdef0123456789abcdef"

		managed := Record{
			ID:              "ul_m1",
			TenantID:        "t1",
			StartedAt:       base,
			FinishedAt:      base.Add(time.Second),
			Plane:           PlaneLLM,
			PrincipalID:     "alice",
			Operation:       "openai.v1.chat-completions",
			RequestID:       "req-1",
			ClientRequestID: "creq-1",
			TraceID:         traceID,
			CallerSpanID:    "0123456789abcdef",
			Status:          StatusOK,
			Source:          SourceManaged,
			Requests:        1,
			Usage:           &Usage{InputTokens: Int64(100), OutputTokens: Int64(20)},
			Cost:            UnknownCost(),
		}
		// Newer reported record has only trace_id (no exact key).
		repTraceOnly := Record{
			ID:          "ul_r_trace",
			TenantID:    "t1",
			StartedAt:   base.Add(2 * time.Second),
			FinishedAt:  base.Add(3 * time.Second),
			Plane:       PlaneLLM,
			PrincipalID: "alice",
			Operation:   "openai.v1.chat-completions",
			TraceID:     traceID,
			Status:      StatusOK,
			Source:      SourceReported,
			Harness:     "claude_code",
			Requests:    1,
			Usage:       &Usage{InputTokens: Int64(50), OutputTokens: Int64(10)},
			Cost:        UnknownCost(),
		}
		// Older reported record carries the exact client_request_id + trace_id.
		repExact := Record{
			ID:              "ul_r_exact",
			TenantID:        "t1",
			StartedAt:       base.Add(time.Second),
			FinishedAt:      base.Add(2 * time.Second),
			Plane:           PlaneLLM,
			PrincipalID:     "alice",
			Operation:       "openai.v1.chat-completions",
			ClientRequestID: "creq-1",
			TraceID:         traceID,
			Status:          StatusOK,
			Source:          SourceReported,
			Harness:         "claude_code",
			Requests:        1,
			Usage:           &Usage{InputTokens: Int64(100), OutputTokens: Int64(20)},
			Cost:            UnknownCost(),
		}
		for _, r := range []Record{managed, repExact, repTraceOnly} {
			if err := store.Append(ctx, r); err != nil {
				t.Fatalf("append %s: %v", r.ID, err)
			}
		}

		sum, err := Summarize(ctx, store, "t1", SummaryQuery{})
		if err != nil {
			t.Fatalf("Summarize: %v", err)
		}
		if sum.ExcludedCorrelatedReported != 1 {
			t.Fatalf("ExcludedCorrelatedReported = %d, want 1", sum.ExcludedCorrelatedReported)
		}
		// Verify the exact match was excluded and the trace-only record (50 input tokens) was retained.
		var reportedIn int64
		for _, g := range sum.Groups {
			if g.Key["source"] == SourceReported {
				reportedIn += g.Tokens[CounterInput]
			}
		}
		if reportedIn != 50 {
			t.Fatalf("reported group input tokens = %d, want 50 (exact match excluded, trace-only kept); groups=%+v", reportedIn, sum.Groups)
		}
	})

	t.Run("managed_keys_propagates_plane_and_principal_filter", func(t *testing.T) {
		ctx := context.Background()
		store := &unfilteredOverflowStore{
			now: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC),
		}
		sum, err := Summarize(ctx, store, "t1", SummaryQuery{
			Filter: Filter{
				Plane:       PlaneLLM,
				PrincipalID: "alice",
			},
		})
		if err != nil {
			t.Fatalf("Summarize: %v", err)
		}
		if sum.Truncated {
			t.Fatalf("expected non-truncated summary when Plane and PrincipalID are propagated; notes=%v", sum.Notes)
		}
		for _, note := range sum.Notes {
			if strings.Contains(strings.ToLower(note), "truncat") {
				t.Fatalf("unexpected truncation note: %q", note)
			}
		}
	})
}

type unfilteredOverflowStore struct {
	now time.Time
}

func (s *unfilteredOverflowStore) Append(context.Context, Record) error { return nil }

func (s *unfilteredOverflowStore) Get(context.Context, string, string) (Record, error) {
	return Record{}, ErrNotFound
}

func (s *unfilteredOverflowStore) List(_ context.Context, tenant string, q Query) (Page, error) {
	// If querying managed records without Plane and PrincipalID propagated,
	// simulate a large tenant overflowing MaxSummaryPages with other planes/principals.
	if len(q.Filter.Sources) > 0 && (q.Filter.Plane == "" || q.Filter.PrincipalID == "") {
		pageNum := 0
		if q.Cursor != "" {
			_, _ = fmt.Sscanf(q.Cursor, "p%d", &pageNum)
		}
		recs := make([]Record, 300)
		for i := range recs {
			recs[i] = Record{
				ID:          fmt.Sprintf("ul_other_%d_%d", pageNum, i),
				TenantID:    tenant,
				StartedAt:   s.now,
				FinishedAt:  s.now.Add(time.Millisecond),
				Plane:       PlaneMCP,
				PrincipalID: "bob",
				Operation:   "tools/call",
				Status:      StatusOK,
				Source:      SourceManaged,
				Requests:    1,
				Cost:        UnknownCost(),
			}
		}
		return Page{
			Records:    recs,
			NextCursor: fmt.Sprintf("p%d", pageNum+1),
		}, nil
	}
	return Page{
		Records: []Record{{
			ID:          "ul_alice_m1",
			TenantID:    tenant,
			StartedAt:   s.now,
			FinishedAt:  s.now.Add(time.Millisecond),
			Plane:       PlaneLLM,
			PrincipalID: "alice",
			Operation:   "openai.v1.chat-completions",
			RequestID:   "req-alice-1",
			Status:      StatusOK,
			Source:      SourceManaged,
			Requests:    1,
			Usage:       &Usage{InputTokens: Int64(10), OutputTokens: Int64(5)},
			Cost:        UnknownCost(),
		}},
	}, nil
}
