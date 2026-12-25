package trust

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// faultResourceStore fails one operation, "Get" or "Put", on one record.
type faultResourceStore struct {
	resources.Store
	operation, id string
}

var errFault = errors.New("backing store failed")

func (f faultResourceStore) Get(ctx context.Context, tenant, kind, id string) (resources.Record, error) {
	if f.operation == "Get" && f.id == id {
		return resources.Record{}, errFault
	}
	return f.Store.Get(ctx, tenant, kind, id)
}

func (f faultResourceStore) Put(ctx context.Context, rec resources.Record, expected uint64) (resources.Record, error) {
	if f.operation == "Put" && f.id == rec.ID {
		return resources.Record{}, errFault
	}
	return f.Store.Put(ctx, rec, expected)
}

// A clear of all versions that fails at any of its records says so, and the version stays
// closed.
func TestClearQuarantinePropagatesErrors(t *testing.T) {
	ctx := context.Background()
	const plane, skill = usageledger.PlaneSkills, "skill-1"
	for _, operation := range []string{"Get", "Put"} {
		for _, digest := range []string{"", testDigestA} {
			store := resources.NewMemoryStore()
			svc := NewService(usageledger.NewMemoryStore(), store)
			if _, err := svc.Quarantine(ctx, operator, plane, skill, "", "bad"); err != nil {
				t.Fatal(err)
			}
			failing := NewService(usageledger.NewMemoryStore(), faultResourceStore{store, operation, RecordKey(plane, skill, digest)})
			if _, err := failing.ClearQuarantine(ctx, operator, plane, skill, "", "reset", testDigestA); !errors.Is(err, errFault) {
				t.Errorf("%s of the record for %q fails: %v", operation, digest, err)
			}
			if sum, err := svc.Evaluate(ctx, Target{TenantID: "t1", Plane: plane, ResourceID: skill, TargetDigest: testDigestA}); err != nil || !sum.Quarantined {
				t.Errorf("%s of the record for %q fails: %+v %v", operation, digest, sum, err)
			}
		}
	}
	svc := NewService(usageledger.NewMemoryStore(), resources.NewMemoryStore())
	if _, err := svc.ClearQuarantine(ctx, operator, plane, skill, "", "reset"); !errors.Is(err, ErrInvalid) {
		t.Errorf("a clear of all versions that names none: %v", err)
	}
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
