package sqlstore

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func parityBackends(t *testing.T) map[string]registry.Store {
	t.Helper()
	return map[string]registry.Store{
		"memory": registry.NewMemoryStore(),
		"sqlite": contractStore(t),
	}
}

func TestParity_AppendDelegationAndSkillInvocationDuplicateConflict(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)

	for name, store := range parityBackends(t) {
		t.Run(name, func(t *testing.T) {
			d1 := &models.Delegation{
				ID:            "del-dup",
				CallerAgentID: "caller-1",
				CalleeAgentID: "callee-1",
				TaskType:      "research",
				Status:        "pending",
				StartedAt:     now,
				ReportedAt:    now,
			}
			if err := store.AppendDelegation(ctx, d1); err != nil {
				t.Fatalf("first AppendDelegation: %v", err)
			}
			d2 := *d1
			d2.TaskType = "mutated"
			if err := store.AppendDelegation(ctx, &d2); !errors.Is(err, registry.ErrAlreadyExists) {
				t.Fatalf("duplicate AppendDelegation got %v, want ErrAlreadyExists", err)
			}
			gotD, err := store.GetDelegation(ctx, "del-dup")
			if err != nil || gotD.TaskType != "research" {
				t.Fatalf("duplicate AppendDelegation mutated stored record: %+v err=%v", gotD, err)
			}

			inv1 := &models.SkillInvocation{
				ID:         "inv-dup",
				AgentID:    "agent-1",
				InstanceID: "inst-1",
				SkillName:  "search",
				Status:     "success",
				StartedAt:  now,
				ReportedAt: now,
			}
			if err := store.AppendSkillInvocation(ctx, inv1); err != nil {
				t.Fatalf("first AppendSkillInvocation: %v", err)
			}
			inv2 := *inv1
			inv2.Status = "failed"
			if err := store.AppendSkillInvocation(ctx, &inv2); !errors.Is(err, registry.ErrAlreadyExists) {
				t.Fatalf("duplicate AppendSkillInvocation got %v, want ErrAlreadyExists", err)
			}
			invs, err := store.ListSkillInvocations(ctx, "agent-1", "search", 10)
			if err != nil || len(invs) != 1 || invs[0].Status != "success" {
				t.Fatalf("duplicate AppendSkillInvocation mutated or duplicated record: %+v err=%v", invs, err)
			}
		})
	}
}

func TestParity_UpdateDelegationTransitions(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)

	for name, store := range parityBackends(t) {
		t.Run(name, func(t *testing.T) {
			missing := &models.Delegation{ID: "missing", Status: "running", StartedAt: now, ReportedAt: now}
			if err := store.UpdateDelegation(ctx, missing); !errors.Is(err, registry.ErrNotFound) {
				t.Fatalf("missing UpdateDelegation got %v, want ErrNotFound", err)
			}

			orig := &models.Delegation{
				ID:            "del-1",
				CallerAgentID: "caller-1",
				CalleeAgentID: "callee-1",
				TaskType:      "research",
				Status:        "pending",
				StartedAt:     now,
				ReportedAt:    now,
				TraceID:       "0123456789abcdef0123456789abcdef",
			}
			if err := store.AppendDelegation(ctx, orig); err != nil {
				t.Fatal(err)
			}

			// Invalid status must conflict.
			badStatus := *orig
			badStatus.Status = "bogus"
			if err := store.UpdateDelegation(ctx, &badStatus); !errors.Is(err, registry.ErrConflict) {
				t.Fatalf("invalid status got %v, want ErrConflict", err)
			}

			// Immutable topology change must conflict.
			badCaller := *orig
			badCaller.Status = "running"
			badCaller.CallerAgentID = "hijacked"
			if err := store.UpdateDelegation(ctx, &badCaller); !errors.Is(err, registry.ErrConflict) {
				t.Fatalf("caller mutation got %v, want ErrConflict", err)
			}

			// Valid transition pending -> running.
			running := *orig
			running.Status = "running"
			if err := store.UpdateDelegation(ctx, &running); err != nil {
				t.Fatalf("pending->running: %v", err)
			}

			// Regression running -> pending must conflict.
			backToPending := running
			backToPending.Status = "pending"
			if err := store.UpdateDelegation(ctx, &backToPending); !errors.Is(err, registry.ErrConflict) {
				t.Fatalf("running->pending got %v, want ErrConflict", err)
			}

			// Concurrent completion must have exactly one winner.
			done := make(chan struct{})
			var wg sync.WaitGroup
			var wins atomic.Int32
			for i := 0; i < 16; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					cand := running
					cand.Status = "completed"
					at := now.Add(time.Duration(i+1) * time.Second)
					cand.CompletedAt = &at
					<-done
					err := store.UpdateDelegation(ctx, &cand)
					if err == nil {
						wins.Add(1)
					} else if !errors.Is(err, registry.ErrConflict) {
						t.Errorf("concurrent update unexpected err: %v", err)
					}
				}(i)
			}
			close(done)
			wg.Wait()
			if wins.Load() != 1 {
				t.Fatalf("expected exactly 1 completion winner, got %d", wins.Load())
			}

			// Terminal -> terminal must conflict.
			secondComplete := running
			secondComplete.Status = "failed"
			if err := store.UpdateDelegation(ctx, &secondComplete); !errors.Is(err, registry.ErrConflict) {
				t.Fatalf("terminal->failed got %v, want ErrConflict", err)
			}
		})
	}
}

func TestParity_ListTemplatesZeroIndexed(t *testing.T) {
	ctx := context.Background()
	templates := []*models.Template{
		{ID: "t-a", Plane: models.PlaneMCPlex, Name: "Alpha"},
		{ID: "t-b1", Plane: models.PlaneMCPlex, Name: "Beta"},
		{ID: "t-b2", Plane: models.PlaneMCPlex, Name: "Beta"},
		{ID: "t-c", Plane: models.PlaneMCPlex, Name: "Gamma"},
		{ID: "t-d", Plane: models.PlaneMCPlex, Name: "Delta"},
		{ID: "t-other", Plane: models.PlaneA2APlex, Name: "Other"},
	}

	results := make(map[string][][]string)
	for name, store := range parityBackends(t) {
		for _, tmpl := range templates {
			if err := store.PutTemplate(ctx, tmpl); err != nil {
				t.Fatalf("%s PutTemplate: %v", name, err)
			}
		}
		var pages [][]string
		for page := 0; page <= 3; page++ {
			got, total, err := store.ListTemplates(ctx, models.PlaneMCPlex, page, 2)
			if err != nil {
				t.Fatalf("%s ListTemplates(page=%d): %v", name, page, err)
			}
			if total != 5 {
				t.Fatalf("%s ListTemplates(page=%d): total=%d, want 5", name, page, total)
			}
			var ids []string
			for _, item := range got {
				ids = append(ids, item.ID)
			}
			pages = append(pages, ids)
		}
		results[name] = pages

		overflow, total, err := store.ListTemplates(ctx, models.PlaneMCPlex, math.MaxInt, math.MaxInt)
		if err != nil || total != 5 || len(overflow) != 0 {
			t.Fatalf("%s overflow page: len=%d total=%d err=%v", name, len(overflow), total, err)
		}
	}

	want := [][]string{
		{"t-a", "t-b1"},
		{"t-b2", "t-d"}, // Sorted by Name: Alpha, Beta(t-b1), Beta(t-b2), Delta, Gamma
		{"t-c"},
		nil,
	}
	for name, pages := range results {
		if !reflect.DeepEqual(pages, want) {
			t.Fatalf("%s pages=%v, want %v", name, pages, want)
		}
	}
}

func TestSQLite_AppendEventConcurrentEmptyID(t *testing.T) {
	ctx := context.Background()
	s := contractStore(t)

	const n = 40
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			err := s.AppendHistory(ctx, &models.DeployHistory{
				InstanceID: "inst-1",
				Action:     fmt.Sprintf("action-%d", i),
				Timestamp:  time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
			})
			if err != nil {
				t.Errorf("AppendHistory %d: %v", i, err)
			}
		}(i)
	}
	close(start)
	wg.Wait()

	got, err := s.ListHistory(ctx, "inst-1", 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != n {
		t.Fatalf("concurrent empty-ID appendEvent dropped rows: got %d, want %d", len(got), n)
	}
}

func TestParity_UpsertExecutionRunZeroStartedAtAndSortedList(t *testing.T) {
	ctx := context.Background()
	oldTime := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

	s := contractStore(t)
	if err := s.UpsertExecutionRun(ctx, &models.ExecutionRun{
		RunID:     "run-old",
		TenantID:  "acme",
		AgentID:   "a1",
		StartedAt: oldTime,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertExecutionRun(ctx, &models.ExecutionRun{
		RunID:    "run-zero-ts",
		TenantID: "acme",
		AgentID:  "a1",
	}); err != nil {
		t.Fatal(err)
	}

	var updatedNS int64
	if err := s.db.QueryRowContext(ctx, `SELECT updated_at_ns FROM execution_runs WHERE run_id = 'run-zero-ts'`).Scan(&updatedNS); err != nil {
		t.Fatal(err)
	}
	if updatedNS <= 0 {
		t.Fatalf("expected positive updated_at_ns for zero StartedAt, got %d", updatedNS)
	}
	runs, err := s.ListExecutionRuns(ctx, "acme", "a1", 1)
	if err != nil || len(runs) != 1 || runs[0].RunID != "run-zero-ts" {
		t.Fatalf("expected zero-StartedAt run (stamped with now) before 2020 run, got %+v err=%v", runs, err)
	}

	// Parity check between MemoryStore and SQLite for sorted runs & events before limit.
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for name, store := range parityBackends(t) {
		t.Run(name, func(t *testing.T) {
			for _, r := range []models.ExecutionRun{
				{RunID: "r1", TenantID: "t", AgentID: "a", StartedAt: base},
				{RunID: "r2", TenantID: "t", AgentID: "a", StartedAt: base.Add(time.Minute)},
				{RunID: "r3", TenantID: "t", AgentID: "a", StartedAt: base.Add(time.Minute)},
				{RunID: "r4", TenantID: "t", AgentID: "a", StartedAt: base.Add(2 * time.Minute)},
			} {
				rCopy := r
				if err := store.UpsertExecutionRun(ctx, &rCopy); err != nil {
					t.Fatal(err)
				}
			}
			gotRuns, err := store.ListExecutionRuns(ctx, "t", "a", 3)
			if err != nil {
				t.Fatal(err)
			}
			wantRuns := []string{"r4", "r3", "r2"}
			if len(gotRuns) != 3 || gotRuns[0].RunID != wantRuns[0] || gotRuns[1].RunID != wantRuns[1] || gotRuns[2].RunID != wantRuns[2] {
				t.Fatalf("%s ListExecutionRuns got %+v, want %v", name, gotRuns, wantRuns)
			}

			for _, seq := range []int64{9, 3, 1, 5} {
				if _, err := store.AppendExecutionEvent(ctx, &models.ExecutionEvent{RunID: "r4", Seq: seq, Kind: models.ExecutionEventDecisionRecorded}); err != nil {
					t.Fatal(err)
				}
			}
			gotEvs, err := store.ListExecutionEvents(ctx, "r4", 0, 2)
			if err != nil {
				t.Fatal(err)
			}
			if len(gotEvs) != 2 || gotEvs[0].Seq != 1 || gotEvs[1].Seq != 3 {
				t.Fatalf("%s ListExecutionEvents got %+v, want seqs [1, 3]", name, gotEvs)
			}
		})
	}
}

func TestParity_ListDelegationsOrderLimitAndTraceReader(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	traceA := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	traceB := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

	seed := []models.Delegation{
		{ID: "d-old", CallerAgentID: "agent-x", CalleeAgentID: "other", TraceID: traceA, StartedAt: base},
		{ID: "d-tie-b", CallerAgentID: "other", CalleeAgentID: "agent-x", TraceID: traceA, StartedAt: base.Add(time.Minute)},
		{ID: "d-tie-a", CallerAgentID: "agent-x", CalleeAgentID: "other", TraceID: traceA, StartedAt: base.Add(time.Minute)},
		{ID: "d-other-trace", CallerAgentID: "agent-x", CalleeAgentID: "other", TraceID: traceB, StartedAt: base.Add(2 * time.Minute)},
		{ID: "d-unrelated", CallerAgentID: "u1", CalleeAgentID: "u2", TraceID: traceB, StartedAt: base.Add(3 * time.Minute)},
	}

	for name, store := range parityBackends(t) {
		t.Run(name, func(t *testing.T) {
			for i := range seed {
				dCopy := seed[i]
				if err := store.AppendDelegation(ctx, &dCopy); err != nil {
					t.Fatal(err)
				}
			}

			gotAgent, err := store.ListDelegations(ctx, "agent-x", 3)
			if err != nil {
				t.Fatal(err)
			}
			wantAgent := []string{"d-other-trace", "d-tie-a", "d-tie-b"}
			if len(gotAgent) != len(wantAgent) {
				t.Fatalf("%s ListDelegations len=%d, want %d (%+v)", name, len(gotAgent), len(wantAgent), gotAgent)
			}
			for i, w := range wantAgent {
				if gotAgent[i].ID != w {
					t.Fatalf("%s ListDelegations[%d]=%q, want %q", name, i, gotAgent[i].ID, w)
				}
			}

			tr, ok := any(store).(registry.DelegationTraceReader)
			if !ok {
				t.Fatalf("%s does not implement registry.DelegationTraceReader", name)
			}
			gotTrace, err := tr.ListDelegationTrace(ctx, traceA, 2)
			if err != nil {
				t.Fatal(err)
			}
			wantTrace := []string{"d-tie-a", "d-tie-b"}
			if len(gotTrace) != len(wantTrace) || gotTrace[0].ID != wantTrace[0] || gotTrace[1].ID != wantTrace[1] {
				t.Fatalf("%s ListDelegationTrace got %+v, want %v", name, gotTrace, wantTrace)
			}
		})
	}
}

func TestParity_LegacyDeleteConfiguration(t *testing.T) {
	ctx := context.Background()
	s := contractStore(t)

	// Seed a legacy provider_config directly in legacy_entities without a configuration_revisions row.
	if _, err := s.db.ExecContext(ctx, `INSERT INTO legacy_entities (kind, id, group_key, payload_json, updated_at_ns) VALUES ('provider_config', 'legacy-prov', '', '{"provider":"legacy-prov"}', 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO legacy_entities (kind, id, group_key, payload_json, updated_at_ns) VALUES ('agent', 'legacy-agent', '', '{"client_id":"legacy-agent"}', 0)`); err != nil {
		t.Fatal(err)
	}

	got, err := s.GetConfiguration(ctx, registry.ConfigProvider, "legacy-prov")
	if err != nil || got.Revision != 1 {
		t.Fatalf("GetConfiguration legacy: rec=%+v err=%v", got, err)
	}

	// Wrong expected revision must conflict.
	if err := s.DeleteConfiguration(ctx, registry.ConfigProvider, "legacy-prov", 0, -1); !errors.Is(err, registry.ErrConfigurationConflict) {
		t.Fatalf("stale legacy delete got %v, want ErrConfigurationConflict", err)
	}

	// Matching revision 1 must delete cleanly and write tombstone.
	if err := s.DeleteConfiguration(ctx, registry.ConfigProvider, "legacy-prov", 1, -1); err != nil {
		t.Fatalf("DeleteConfiguration legacy: %v", err)
	}
	if _, err := s.GetConfiguration(ctx, registry.ConfigProvider, "legacy-prov"); !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("deleted legacy still readable: %v", err)
	}
	if err := s.DeleteConfiguration(ctx, registry.ConfigProvider, "legacy-prov", 1, -1); !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("second delete got %v, want ErrNotFound", err)
	}
	// Stale revision recreate must conflict; expectedRev=0 advances revision past tombstone (>1).
	if _, err := s.PutConfiguration(ctx, got, 1, -1); !errors.Is(err, registry.ErrConfigurationConflict) {
		t.Fatalf("stale recreate after legacy delete got %v, want ErrConfigurationConflict", err)
	}
	recreated, err := s.PutConfiguration(ctx, got, 0, -1)
	if err != nil || recreated.Revision <= 1 {
		t.Fatalf("recreate after legacy delete: %+v err=%v", recreated, err)
	}

	// Unconditional DeleteAgent on a legacy row must also succeed cleanly.
	if err := s.DeleteAgent(ctx, "legacy-agent"); err != nil {
		t.Fatalf("DeleteAgent legacy: %v", err)
	}
	if _, err := s.GetAgent(ctx, "legacy-agent"); !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("deleted legacy agent still readable: %v", err)
	}
}

func TestParity_QuotaDeleteNotFoundAndAbortErrorLatch(t *testing.T) {
	ctx := context.Background()
	stores := map[string]quotaplex.Store{
		"memory": quotaplex.NewMemoryStore(),
		"sqlite": contractStore(t).QuotaStore(),
	}

	for name, qs := range stores {
		t.Run(name, func(t *testing.T) {
			// 1. Delete missing record returns ErrNotFound and does NOT abort the transaction.
			err := qs.Update(ctx, "acme", func(tx quotaplex.Tx) error {
				if err := tx.Delete("bucket", "missing"); !errors.Is(err, quotaplex.ErrNotFound) {
					t.Fatalf("%s Delete missing got %v, want ErrNotFound", name, err)
				}
				return tx.Create("bucket", "survives", 42)
			})
			if err != nil {
				t.Fatalf("%s Update after ErrNotFound Delete failed: %v", name, err)
			}
			var got int
			if err := qs.View(ctx, "acme", func(tx quotaplex.Tx) error {
				return tx.Get("bucket", "survives", &got)
			}); err != nil || got != 42 {
				t.Fatalf("%s Get survives: got=%d err=%v", name, got, err)
			}

			// 2. Delete existing then delete again returns ErrNotFound on second delete.
			if err := qs.Update(ctx, "acme", func(tx quotaplex.Tx) error {
				if err := tx.Delete("bucket", "survives"); err != nil {
					return err
				}
				if err := tx.Delete("bucket", "survives"); !errors.Is(err, quotaplex.ErrNotFound) {
					t.Fatalf("%s second Delete got %v, want ErrNotFound", name, err)
				}
				return nil
			}); err != nil {
				t.Fatalf("%s double Delete failed: %v", name, err)
			}

			// 3. Discarded non-ErrNotFound error latches abortErr across all subsequent Tx methods.
			if err := qs.Update(ctx, "acme", func(tx quotaplex.Tx) error {
				return tx.Create("bucket", "k1", 10)
			}); err != nil {
				t.Fatal(err)
			}

			err = qs.Update(ctx, "acme", func(tx quotaplex.Tx) error {
				_ = tx.Put("bucket", "k2", 99)
				if err := tx.Create("bucket", "k1", 20); !errors.Is(err, quotaplex.ErrConflict) {
					t.Fatalf("%s Create duplicate got %v, want ErrConflict", name, err)
				}
				// Every subsequent operation must immediately return the latched ErrConflict.
				if e := tx.Prefetch([]quotaplex.Key{{Kind: "bucket", ID: "k1"}}); !errors.Is(e, quotaplex.ErrConflict) {
					t.Fatalf("%s Prefetch after abort got %v, want ErrConflict", name, e)
				}
				var v int
				if e := tx.Get("bucket", "k1", &v); !errors.Is(e, quotaplex.ErrConflict) {
					t.Fatalf("%s Get after abort got %v, want ErrConflict", name, e)
				}
				if e := tx.Put("bucket", "k3", 1); !errors.Is(e, quotaplex.ErrConflict) {
					t.Fatalf("%s Put after abort got %v, want ErrConflict", name, e)
				}
				if e := tx.Create("bucket", "k4", 1); !errors.Is(e, quotaplex.ErrConflict) {
					t.Fatalf("%s Create after abort got %v, want ErrConflict", name, e)
				}
				if e := tx.Delete("bucket", "k1"); !errors.Is(e, quotaplex.ErrConflict) {
					t.Fatalf("%s Delete after abort got %v, want ErrConflict", name, e)
				}
				if _, e := tx.List("bucket"); !errors.Is(e, quotaplex.ErrConflict) {
					t.Fatalf("%s List after abort got %v, want ErrConflict", name, e)
				}
				if _, e := tx.Scan("bucket", "", 10); !errors.Is(e, quotaplex.ErrConflict) {
					t.Fatalf("%s Scan after abort got %v, want ErrConflict", name, e)
				}
				return nil
			})
			if !errors.Is(err, quotaplex.ErrConflict) {
				t.Fatalf("%s Update with latched abortErr got %v, want ErrConflict", name, err)
			}
			// Staged Put("k2") must NOT have committed.
			if err := qs.View(ctx, "acme", func(tx quotaplex.Tx) error {
				var v int
				return tx.Get("bucket", "k2", &v)
			}); !errors.Is(err, quotaplex.ErrNotFound) {
				t.Fatalf("%s aborted Put committed: %v", name, err)
			}
		})
	}
}

func TestSQLite_UsageFeedbackLatestChunkingOver1000(t *testing.T) {
	ctx := context.Background()
	fb := contractStore(t).UsageFeedback(24 * time.Hour)
	now := time.Now().UTC()

	const totalRecords = 1205
	ids := make([]string, 0, totalRecords+5)
	for i := 0; i < totalRecords; i++ {
		recID := fmt.Sprintf("rec-%04d", i)
		ids = append(ids, recID)
		// Append an older entry and a newer entry for every 10th record.
		if i%10 == 0 {
			if err := fb.Append(ctx, usageledger.Feedback{
				ID:        fmt.Sprintf("fb-old-%04d", i),
				TenantID:  "acme",
				RecordID:  recID,
				By:        "alice",
				CreatedAt: now.Add(-10 * time.Minute),
				Score:     -1,
			}); err != nil {
				t.Fatal(err)
			}
		}
		if err := fb.Append(ctx, usageledger.Feedback{
			ID:        fmt.Sprintf("fb-new-%04d", i),
			TenantID:  "acme",
			RecordID:  recID,
			By:        "alice",
			CreatedAt: now.Add(-time.Minute),
			Score:     1,
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Include expired feedback and duplicate IDs across chunk boundaries.
	if err := fb.Append(ctx, usageledger.Feedback{
		ID:        "fb-expired",
		TenantID:  "acme",
		RecordID:  "rec-expired",
		By:        "alice",
		CreatedAt: now.Add(-48 * time.Hour),
		Score:     1,
	}); err != nil {
		t.Fatal(err)
	}
	ids = append(ids, "rec-expired", "rec-0000", "rec-0600", "rec-missing")
	for i := 0; i < 33000; i++ {
		ids = append(ids, fmt.Sprintf("absent-%05d", i))
	}

	got, err := fb.Latest(ctx, "acme", ids)
	if err != nil {
		t.Fatalf("Latest over >1000 IDs failed: %v", err)
	}
	if len(got) != totalRecords {
		t.Fatalf("got %d feedback records, want %d", len(got), totalRecords)
	}
	if _, ok := got["rec-expired"]; ok {
		t.Fatal("expired feedback returned in Latest")
	}
	for i := 0; i < totalRecords; i++ {
		recID := fmt.Sprintf("rec-%04d", i)
		wantID := fmt.Sprintf("fb-new-%04d", i)
		if got[recID].ID != wantID {
			t.Fatalf("Latest[%s].ID = %q, want %q", recID, got[recID].ID, wantID)
		}
	}
}

func TestPostgresRebind_DelegationAndConfigQueries(t *testing.T) {
	// Verify every SQL query shape with DialectPostgres rebinds cleanly to $N placeholders.
	queries := []string{
		`INSERT INTO legacy_entities (kind, id, group_key, payload_json, updated_at_ns) VALUES (?, ?, ?, ?, ?) ON CONFLICT (kind, id) DO NOTHING`,
		`INSERT INTO legacy_events (kind, id, scope_key, secondary_key, timestamp_ns, payload_json) VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT (kind, id) DO NOTHING`,
		`UPDATE legacy_entities SET group_key = ?, payload_json = ?, updated_at_ns = ? WHERE kind = ? AND id = ?`,
		`SELECT payload_json FROM legacy_entities WHERE kind = ? AND (group_key = ? OR ` + payloadField(DialectPostgres, "caller_agent_id") + ` = ? OR ` + payloadField(DialectPostgres, "callee_agent_id") + ` = ?) ORDER BY updated_at_ns DESC, id ASC LIMIT ?`,
		`SELECT payload_json FROM legacy_entities WHERE kind = ? AND ` + payloadField(DialectPostgres, "trace_id") + ` = ? ORDER BY updated_at_ns DESC, id ASC LIMIT ?`,
		`INSERT INTO configuration_revisions (config_key, revision, deleted) VALUES (?, ?, 1) ON CONFLICT (config_key) DO UPDATE SET revision = excluded.revision, deleted = 1`,
	}
	for _, q := range queries {
		rebound := RebindForDialect(DialectPostgres, q)
		if strings.Contains(rebound, "?") || !strings.Contains(rebound, "$1") {
			t.Fatalf("postgres rebind failed on %q -> %q", q, rebound)
		}
	}
}
