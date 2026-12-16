package quotaplex

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"
)

// The model holds at most four simultaneous reservations. Its oracle uses
// small integers in sevenths of a micro-dollar, with a 2/3 net multiplier.
// It never reads the implementation's computed plan to derive expectations.
func FuzzQuotaSettlementHistory(f *testing.F) {
	for _, seed := range []uint64{0, 1, 2, 7, 42, 101, 20261216, ^uint64(0)} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, seed uint64) {
		rng := rand.New(rand.NewPCG(seed, 1))
		ctx := t.Context()
		now := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
		p := drawPolicy(now)
		p.PriceBooks[0].Prices = nil
		for _, rate := range []struct {
			id string
			n  int64
		}{{"tokens", 3}, {"cache", 1}, {"output", 4}, {"thoughts", 5}} {
			p.Meters[rate.id] = Meter{ID: rate.id, Unit: "tokens", Billable: true}
			p.PriceBooks[0].Prices = append(p.PriceBooks[0].Prices, UnitPrice{rate.id, "usd", rate.n, 7})
		}
		period := drawPeriod(now)
		draws := []BudgetDraw{
			{ID: "team", Unit: DrawCost, Currency: "USD", Scale: 6, Period: period, MeteringBasis: MeteringBasisGross, Limit: 100},
			{ID: "user", Unit: DrawCost, Currency: "USD", Scale: 6, Period: period, MeteringBasis: MeteringBasisGross, Partition: "per_principal", ScopeKey: "principal:human", Limit: 77},
			{ID: "contract", Unit: DrawCost, Currency: "USD", Scale: 6, Period: period, Limit: 53},
			{ID: "tokens", Unit: DrawTokens, Period: period, Limit: 147},
			{ID: "calls", Unit: DrawRequests, Period: period, Limit: 14},
		}
		type amounts [5]int64
		charge := func(sevenths, tokens, requests int64) amounts {
			gross := (sevenths + 6) / 7
			return amounts{gross, gross, (2*sevenths + 20) / 21, tokens, requests}
		}
		store := NewMemoryStore()
		restart := func() *Engine { return engineFixture(t, p, func() time.Time { return now }, store) }
		e := restart()
		engineActivate(t, e, "")
		var held, spent amounts
		check := func(step int, action string) {
			t.Helper()
			for i, draw := range draws {
				got, err := e.DrawBalance(ctx, "tenant", draw, now)
				if err != nil || got.Held != held[i] || got.Consumed != spent[i] || got.Available != draw.Limit-held[i]-spent[i] {
					t.Fatalf("seed=%d step=%d %s %s want held=%d spent=%d got %+v err=%v", seed, step, action, draw.ID, held[i], spent[i], got, err)
				}
			}
		}
		type reservation struct {
			d    Demand
			hold amounts
		}
		var pending []reservation
		for step := 0; step < 32 || len(pending) > 0; step++ {
			if step < 32 && (len(pending) == 0 || len(pending) < 4 && rng.IntN(3) != 0) {
				input, output := 1+rng.Int64N(33), 1+rng.Int64N(21)
				d := engineFixtureDemand(now, fmt.Sprint(step), input)
				d.Budgets = draws
				d.Bounds["cache"], d.Bounds["output"], d.Bounds["thoughts"] = input, output, output
				d.TokenBoundGroups = map[string]string{"tokens": "in", "cache": "in", "output": "out", "thoughts": "out"}
				d.RequireModelVersion = true
				d.DiscountNum, d.DiscountDen = 2, 3
				hold := charge(3*input+5*output, input+output, 1)
				fits := true
				for i, draw := range draws {
					fits = fits && spent[i]+held[i]+hold[i] <= draw.Limit
				}
				for range 2 {
					got := engineAdmit(t, e, d)
					if got.Allowed != fits || !fits && got.Reason != ReasonBudgetExhausted {
						t.Fatalf("step %d fits=%t decision=%+v", step, fits, got)
					}
				}
				if fits {
					for i := range held {
						held[i] += hold[i]
					}
					pending = append(pending, reservation{d, hold})
				}
				check(step, "admit twice")
				continue
			}
			n := rng.IntN(len(pending))
			r := pending[n]
			pending = append(pending[:n], pending[n+1:]...)
			d := r.d
			if rng.IntN(4) == 0 {
				for range 2 {
					if err := e.Abort(ctx, "tenant", d.AttemptID); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				claim, err := e.ClaimDispatch(ctx, "tenant", d.AttemptID)
				if err != nil {
					t.Fatal(err)
				}
				if err = e.MarkUnknown(ctx, claim, "disconnect"); err != nil {
					t.Fatal(err)
				}
				if err = e.Abort(ctx, "tenant", d.AttemptID); !errors.Is(err, ErrInvalidTransition) {
					t.Fatalf("refunded dispatched work: %v", err)
				}
				e = restart()
				check(step, "recover unknown")
				input, output := rng.Int64N(d.Bounds["tokens"]+1), rng.Int64N(d.Bounds["output"]+1)
				cache, thoughts := rng.Int64N(input+1), rng.Int64N(output+1)
				actual := charge(3*(input-cache)+cache+4*(output-thoughts)+5*thoughts, input+output, 1)
				s := Settlement{TenantID: "tenant", AttemptID: d.AttemptID, EventID: "event-" + d.AttemptID, Claim: claim, ModelVersion: d.Target.ModelVersion,
					Usage: Vector{"requests": 1, "tokens": input - cache, "cache": cache, "output": output - thoughts, "thoughts": thoughts}}
				if rng.IntN(2) == 0 {
					_, err = e.EnqueueTerminal(ctx, TerminalEvidence{Version: Version, ProducerID: "model", ConfigurationDigest: d.Target.ConfigurationDigest, Settlement: s})
					if err != nil {
						t.Fatal(err)
					}
					check(step, "pending evidence")
					e = restart()
					if ack, err := e.ProcessTerminal(ctx, "tenant", s.EventID); err != nil || ack.Status != UsageSettled {
						t.Fatal(ack, err)
					}
				}
				for range 2 {
					if got, err := e.Settle(ctx, s); err != nil || got.Overrun || got.State != "settled" {
						t.Fatal(got, err)
					}
				}
				s.Usage["cache"]++
				if _, err = e.Settle(ctx, s); !errors.Is(err, ErrConflict) {
					t.Fatalf("changed replay accepted: %v", err)
				}
				for i := range spent {
					if actual[i] > r.hold[i] {
						t.Fatalf("under-reserved draw %s", draws[i].ID)
					}
					spent[i] += actual[i]
				}
			}
			for i := range held {
				held[i] -= r.hold[i]
			}
			check(step, "release once")
		}
	})
}
