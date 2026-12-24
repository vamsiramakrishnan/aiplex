package quotaplex

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

// unluckyStore loses transactions after their callback has run: as many as
// conflicts says before one that commits, and all of them while down.
type unluckyStore struct {
	Store
	conflicts int
	down      bool
}

func (s *unluckyStore) Update(ctx context.Context, tenant string, fn func(Tx) error) error {
	lost := errors.New("transaction lost")
	for s.down || s.conflicts > 0 {
		s.conflicts--
		err := s.Store.Update(ctx, tenant, func(tx Tx) error { return errors.Join(fn(tx), lost) })
		if s.down {
			return err
		}
	}
	return s.Store.Update(ctx, tenant, fn)
}

func TestThresholdCrossingIsReportedOnceAfterItsCommit(t *testing.T) {
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return base }
	store := &unluckyStore{Store: NewMemoryStore()}
	var reported []string
	engine := func(name string) *Engine {
		e := engineFixture(t, drawPolicy(base), clock, store)
		e.OnThresholdCrossed(func(c ThresholdCrossing) {
			reported = append(reported, fmt.Sprintf("%s: %s/%s/%s %d%% at %d of %d", name, c.TenantID, c.Draw.ID, c.Draw.ScopeKey, c.Cross.Percent, c.Cross.Consumed, c.Draw.Limit))
		})
		return e
	}
	a, b := engine("a"), engine("b")
	engineActivate(t, a, "")
	team := BudgetDraw{ID: "team", Unit: DrawTokens, Limit: 100, Period: drawPeriod(base), Thresholds: []int{50, 80, 100}}
	person := BudgetDraw{ID: "person", Partition: "per_principal", ScopeKey: "principal:human", Unit: DrawTokens, Limit: 1000, Period: drawPeriod(base), Thresholds: []int{10}}
	call := func(id string, limit, reserved, used int64) (Demand, Settlement) {
		t.Helper()
		d := engineFixtureDemand(base, id, reserved)
		d.Budgets = []BudgetDraw{team, person}
		d.Budgets[0].Limit = limit
		if decision := engineAdmit(t, a, d); !decision.Allowed {
			t.Fatal(decision)
		}
		if used < 0 {
			return d, Settlement{}
		}
		claim, err := a.ClaimDispatch(t.Context(), "tenant", id)
		if err != nil {
			t.Fatal(err)
		}
		return d, Settlement{TenantID: "tenant", AttemptID: id, EventID: id + "-event", Claim: claim, Usage: Vector{"requests": 1, "tokens": used}}
	}
	evidence := func(d Demand, s Settlement) TerminalEvidence {
		return TerminalEvidence{Version: Version, ProducerID: "host", ConfigurationDigest: d.Target.ConfigurationDigest, Settlement: s}
	}
	expect := func(step string, want ...string) {
		t.Helper()
		if !slices.Equal(reported, want) {
			t.Fatalf("%s reported %q, want %q", step, reported, want)
		}
		reported = nil
	}

	_, settlement := call("direct", 100, 55, 55)
	store.down = true
	if _, err := a.Settle(t.Context(), settlement); err == nil {
		t.Fatal("settled in a store that is down")
	}
	expect("a settlement that was not committed")
	store.down, store.conflicts = false, 2
	for range 2 {
		if _, err := a.Settle(t.Context(), settlement); err != nil {
			t.Fatal(err)
		}
	}
	expect("a settlement after two conflicts, and its replay", "a: tenant/team/ 50% at 55 of 100")

	d, settlement := call("recovered", 100, 40, 30)
	if _, err := a.EnqueueTerminal(t.Context(), evidence(d, settlement)); err != nil {
		t.Fatal(err)
	}
	expect("evidence that waits")
	if _, err := b.ProcessTerminal(t.Context(), "tenant", "recovered-event"); err != nil {
		t.Fatal(err)
	}
	expect("the recovery worker of another replica", "b: tenant/team/ 80% at 85 of 100")

	d, settlement = call("completed", 100, 15, 15)
	store.conflicts = 1
	for range 2 {
		if _, err := a.CompleteTerminal(t.Context(), evidence(d, settlement)); err != nil {
			t.Fatal(err)
		}
	}
	expect("the end of a call, and its replay", "a: tenant/team/ 100% at 100 of 100", "a: tenant/person/principal:human 10% at 100 of 1000")

	// A limit that has been lowered can be reached by a call that uses nothing.
	person.Limit, person.Thresholds = 500, []int{10, 20}
	call("aborted", 1000, 1, -1)
	if err := a.Abort(t.Context(), "tenant", "aborted"); err != nil {
		t.Fatal(err)
	}
	expect("a call that was given up before its dispatch", "a: tenant/person/principal:human 20% at 100 of 500")
}
