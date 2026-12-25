package trust

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type faultResourceStore struct {
	resources.Store
	listErr error
	putErr  func(rec resources.Record) error
}

func (f *faultResourceStore) List(ctx context.Context, tenant, kind string) ([]resources.Record, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.Store.List(ctx, tenant, kind)
}

func (f *faultResourceStore) Put(ctx context.Context, rec resources.Record, expected uint64) (resources.Record, error) {
	if f.putErr != nil {
		if err := f.putErr(rec); err != nil {
			return resources.Record{}, err
		}
	}
	return f.Store.Put(ctx, rec, expected)
}

func TestClearQuarantinePropagatesErrors(t *testing.T) {
	ctx := context.Background()
	op := sharing.Caller{TenantID: "t1", PrincipalID: "op-1", IsAdmin: true}

	t.Run("list_error_propagated_on_wildcard_clear", func(t *testing.T) {
		wantErr := errors.New("backing store list failed")
		rs := &faultResourceStore{
			Store:   resources.NewMemoryStore(),
			listErr: wantErr,
		}
		svc := NewService(usageledger.NewMemoryStore(), rs)
		if _, err := svc.ClearQuarantine(ctx, op, usageledger.PlaneSkills, "skill-1", "", "reset"); !errors.Is(err, wantErr) {
			t.Fatalf("ClearQuarantine error = %v, want %v", err, wantErr)
		}
	})

	t.Run("writeClear_error_propagated_on_digest_sweep", func(t *testing.T) {
		wantErr := errors.New("per-digest clear put failed")
		digest := "sha256:" + strings.Repeat("a", 64)
		wantID := RecordKey(usageledger.PlaneSkills, "skill-1", digest)
		base := resources.NewMemoryStore()
		svc := NewService(usageledger.NewMemoryStore(), base)
		if _, err := svc.Quarantine(ctx, op, usageledger.PlaneSkills, "skill-1", digest, "bad"); err != nil {
			t.Fatal(err)
		}
		faultRS := &faultResourceStore{
			Store: base,
			putErr: func(rec resources.Record) error {
				if rec.ID == wantID {
					return wantErr
				}
				return nil
			},
		}
		faultSvc := NewService(usageledger.NewMemoryStore(), faultRS)
		if _, err := faultSvc.ClearQuarantine(ctx, op, usageledger.PlaneSkills, "skill-1", "", "reset"); !errors.Is(err, wantErr) {
			t.Fatalf("ClearQuarantine error = %v, want %v", err, wantErr)
		}
	})
}

func TestOnAutoQuarantineHookInvokedOnceOnTransition(t *testing.T) {
	ctx := context.Background()
	ledger := usageledger.NewMemoryStore()
	judgements := usageledger.NewMemoryFeedbackStore(0)
	rs := resources.NewMemoryStore()
	base := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	digest := "sha256:" + strings.Repeat("b", 64)

	for i := 0; i < 3; i++ {
		record := usageledger.Record{
			ID:             fmt.Sprintf("ul_%d", i),
			TenantID:       "t1",
			StartedAt:      base.Add(time.Duration(i) * time.Second),
			FinishedAt:     base.Add(time.Duration(i)*time.Second + time.Millisecond),
			Plane:          usageledger.PlaneSkills,
			Operation:      "skills.invoke",
			ResourceID:     "skill-flaky",
			ResourceDigest: digest,
			PrincipalID:    fmt.Sprintf("user-%d", i),
			Status:         usageledger.StatusOK,
			Source:         usageledger.SourceManaged,
			Requests:       1,
			Cost:           usageledger.UnknownCost(),
		}
		if err := ledger.Append(ctx, record); err != nil {
			t.Fatal(err)
		}
		if err := judgements.Append(ctx, usageledger.Feedback{
			ID: fmt.Sprintf("fb_%d", i), TenantID: "t1", RecordID: record.ID, By: record.PrincipalID, CreatedAt: record.FinishedAt, Score: -1,
		}); err != nil {
			t.Fatal(err)
		}
	}

	var calls int
	var gotTarget Target
	var gotVerdict Verdict
	svc := NewService(ledger, rs, WithFeedbackStore(judgements), WithOnAutoQuarantine(func(_ context.Context, target Target, verdict Verdict) {
		calls++
		gotTarget = target
		gotVerdict = verdict
	}))

	target := Target{
		TenantID:     "t1",
		Plane:        usageledger.PlaneSkills,
		ResourceID:   "skill-flaky",
		TargetDigest: digest,
	}
	sum, err := svc.Evaluate(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	if !sum.Quarantined || sum.Tier != TierQuarantined {
		t.Fatalf("expected auto-quarantined summary, got %+v", sum)
	}
	if calls != 1 {
		t.Fatalf("OnAutoQuarantine calls = %d, want 1", calls)
	}
	if gotTarget.ResourceID != "skill-flaky" || !gotVerdict.Summary.Quarantined || !strings.Contains(gotVerdict.Reason, "3 negative feedback principals") {
		t.Fatalf("unexpected hook args: target=%+v verdict=%+v", gotTarget, gotVerdict)
	}

	// Subsequent Evaluate reads persisted quarantine and must not re-fire the hook.
	if _, err := svc.Evaluate(ctx, target); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("expected hook not to re-fire once quarantined; calls=%d", calls)
	}
}
