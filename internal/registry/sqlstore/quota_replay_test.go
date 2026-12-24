package sqlstore

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

// TestSQLiteQuotaReplay schedules operations serially across independent pools.
// TestSQLiteResilience separately exercises simultaneous writers. A case is a
// decimal seed, optionally followed by :N to replay only the first N steps.
func TestSQLiteQuotaReplay(t *testing.T) {
	seeds := []uint64{0, 42, 20261213}
	var prefix uint64
	if raw, ok := os.LookupEnv("AIPLEX_REPLAY_CASE"); ok {
		s, n, hasPrefix := strings.Cut(raw, ":")
		seed, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			t.Fatal("AIPLEX_REPLAY_CASE requires a decimal seed")
		}
		seeds = []uint64{seed}
		if hasPrefix {
			prefix, err = strconv.ParseUint(n, 10, 64)
			if err != nil || prefix == 0 {
				t.Fatal("AIPLEX_REPLAY_CASE requires a positive step count after ':'")
			}
		}
	}
	for _, seed := range seeds {
		t.Run(strconv.FormatUint(seed, 10), func(t *testing.T) {
			replaySQLiteQuota(t, seed, prefix)
		})
	}
}

func replaySQLiteQuota(t *testing.T, seed, prefix uint64) {
	ctx := t.Context()
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	now := start
	policy, err := quotaplex.Compile(sqliteLinPolicy(start))
	if err != nil {
		t.Fatal(err)
	}
	key, _ := sqliteBudgetKeys(t, policy, start)
	path := filepath.Join(t.TempDir(), "quota.db")
	var pools [2]*Store
	var replicas [2]*quotaplex.Engine
	open := func() {
		for i := range pools {
			pool, err := Open(ctx, DialectSQLite, path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = pool.Close() })
			pools[i] = pool
			replicas[i], err = quotaplex.NewEngine(policy, pool.QuotaStore(), func() time.Time { return now })
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	open()
	if err := replicas[0].Activate(ctx, ""); err != nil {
		t.Fatal(err)
	}

	// Partition one full budget into an uncertain dispatch, a charge whose
	// settlement is interrupted and an undispatched reservation. Compute
	// expected balances solely from inputs, never from stored decisions.
	const limit = 10
	rng := rand.New(rand.NewPCG(seed, 1))
	charge := 2 + rng.Int64N(4)
	used := 1 + rng.Int64N(charge-1)
	uncertain := 1 + rng.Int64N(limit-charge-1)
	expiring := limit - charge - uncertain
	var held, consumed int64
	var step uint64
	var actor int
	run := func(name string, f func(*quotaplex.Engine)) {
		t.Helper()
		if prefix != 0 && step >= prefix {
			return
		}
		step++
		actor = rng.IntN(2)
		t.Logf("%d replica=%d %s", step, actor, name)
		f(replicas[actor])
		for i, e := range replicas {
			b, err := e.BudgetBalance(ctx, "tenant", key)
			if err != nil || b.Limit != limit || b.Held != held || b.Consumed != consumed || b.Available != limit-held-consumed {
				t.Fatalf("replica %d: want held=%d consumed=%d available=%d, got %+v %v", i, held, consumed, limit-held-consumed, b, err)
			}
		}
		checkOpenList(t, pools[actor].QuotaStore())
	}
	t.Cleanup(func() {
		if t.Failed() && step > 0 && (prefix == 0 || prefix <= step) {
			t.Logf("replay: AIPLEX_REPLAY_CASE=%d:%d go test -count=1 -v ./internal/registry/sqlstore -run '^TestSQLiteQuotaReplay$'", seed, step)
		}
	})
	admit := func(id string, bound int64) {
		run(fmt.Sprintf("admit %s bound=%d", id, bound), func(e *quotaplex.Engine) {
			want := bound <= limit-held-consumed
			d, err := e.Admit(ctx, sqliteLinDemand(now, id, "lender", bound))
			if err != nil || d.AttemptID != id || d.Allowed != want || (!want && d.Reason != quotaplex.ReasonBudgetExhausted) {
				t.Fatalf("want allowed=%v: %+v %v", want, d, err)
			}
			if want {
				held += bound
			}
		})
	}
	claim := func(id string, dest *quotaplex.DispatchClaim) {
		run("claim "+id, func(e *quotaplex.Engine) {
			c, err := e.ClaimDispatch(ctx, "tenant", id)
			if err != nil || c.AttemptID != id || c.Fence != 1 {
				t.Fatalf("claim: %+v %v", c, err)
			}
			*dest = c
		})
	}
	var late, lost quotaplex.DispatchClaim
	evidence := func(c quotaplex.DispatchClaim, amount int64) quotaplex.TerminalEvidence {
		return quotaplex.TerminalEvidence{
			Version: quotaplex.Version, ProducerID: "worker",
			ConfigurationDigest: sqliteLinDemand(start, c.AttemptID, "lender", 1).Target.ConfigurationDigest,
			Settlement: quotaplex.Settlement{
				TenantID: "tenant", AttemptID: c.AttemptID, EventID: "event-" + c.AttemptID, Claim: c,
				Usage: quotaplex.Vector{"requests": 1, "tokens": amount}, ModelVersion: "resolved-v1",
			},
		}
	}
	// Preserve each client's causal order while varying the interleaving.
	clients := [][]func(){
		{func() { admit("expires", expiring) }},
		{
			func() { admit("late", uncertain) },
			func() { claim("late", &late) },
			func() {
				run("provider timeout", func(e *quotaplex.Engine) {
					if err := e.MarkUnknown(ctx, late, "timeout"); err != nil {
						t.Fatal(err)
					}
				})
			},
		},
		{
			func() { admit("lost", charge) },
			func() { claim("lost", &lost) },
			func() {
				run(fmt.Sprintf("queue lost usage=%d", used), func(e *quotaplex.Engine) {
					if ack, err := e.EnqueueTerminal(ctx, evidence(lost, used)); err != nil || ack.Status != quotaplex.UsagePending {
						t.Fatalf("queue: %+v %v", ack, err)
					}
				})
			},
		},
	}
	for len(clients) > 0 {
		i := rng.IntN(len(clients))
		clients[i][0]()
		clients[i] = clients[i][1:]
		if len(clients[i]) == 0 {
			clients = append(clients[:i], clients[i+1:]...)
		}
	}
	admit("denied", 1)
	// The charge and its acknowledgement commit together, so refusing the one
	// must undo the other: run checks that the balances stay as they were.
	run("refuse the acknowledgement", func(e *quotaplex.Engine) {
		const block = `CREATE TRIGGER lose_ack BEFORE UPDATE ON quota_records
			WHEN NEW.kind='terminal-work' AND json_extract(NEW.value_json, '$.ack.status')='settled'
			BEGIN SELECT RAISE(ABORT, 'lose_ack'); END`
		db := pools[actor].db
		if _, err := db.ExecContext(ctx, block); err != nil {
			t.Fatal(err)
		}
		if _, err := e.ProcessTerminal(ctx, "tenant", "event-lost"); err == nil || !strings.Contains(err.Error(), "lose_ack") {
			t.Fatalf("missing injected failure: %v", err)
		}
		if _, err := db.ExecContext(ctx, "DROP TRIGGER lose_ack"); err != nil {
			t.Fatal(err)
		}
	})
	run("restart both replicas", func(*quotaplex.Engine) {
		if err := errors.Join(pools[0].Close(), pools[1].Close()); err != nil {
			t.Fatal(err)
		}
		open()
	})
	run("reject duplicate dispatch", func(e *quotaplex.Engine) {
		for _, id := range []string{"denied", "late", "lost"} {
			if _, err := e.ClaimDispatch(ctx, "tenant", id); !errors.Is(err, quotaplex.ErrDispatchClaimed) {
				t.Fatalf("dispatch %s: %v", id, err)
			}
		}
	})
	page := quotaplex.RecoveryPage{TenantID: "tenant", Limit: 16}
	// The failed settlement is due again after exactly one second. A restarted
	// worker must then complete it once and drain the queue.
	for _, sweep := range []struct {
		at                time.Duration
		deferred, settled int
		status            string
		attempts          uint64
	}{
		{time.Second - time.Nanosecond, 1, 0, quotaplex.UsagePending, 1},
		{time.Second, 0, 1, quotaplex.UsageSettled, 2},
		{time.Minute, 0, 0, quotaplex.UsageSettled, 2},
	} {
		run("recover at "+sweep.at.String(), func(e *quotaplex.Engine) {
			now = start.Add(sweep.at)
			worker, err := quotaplex.NewRecovery(e, nil)
			if err != nil {
				t.Fatal(err)
			}
			r, err := worker.RunOnce(ctx, page)
			if err != nil || r.Scanned != sweep.deferred+sweep.settled || r.Deferred != sweep.deferred || r.Settled != sweep.settled || r.Failed != 0 {
				t.Fatalf("recovery: %+v %v", r, err)
			}
			ack, err := replicas[1-actor].GetUsageAcknowledgement(ctx, "tenant", "event-lost")
			if err != nil || ack.Status != sweep.status || ack.Attempts != sweep.attempts {
				t.Fatalf("acknowledgement: %+v %v", ack, err)
			}
			if sweep.settled == 1 {
				held -= charge
				consumed += used
			}
		})
	}
	run("replay denial after capacity returned", func(e *quotaplex.Engine) {
		d, err := e.Admit(ctx, sqliteLinDemand(start, "denied", "lender", 1))
		if err != nil || d.Allowed || d.Reason != quotaplex.ReasonBudgetExhausted {
			t.Fatalf("denial changed: %+v %v", d, err)
		}
	})
	run("reject changed evidence", func(e *quotaplex.Engine) {
		if _, err := e.EnqueueTerminal(ctx, evidence(lost, used+1)); !errors.Is(err, quotaplex.ErrConflict) {
			t.Fatalf("changed evidence: %v", err)
		}
	})
	run("membership expires", func(e *quotaplex.Engine) {
		now = start.Add(time.Hour)
		if _, err := e.ClaimDispatch(ctx, "tenant", "expires"); !errors.Is(err, quotaplex.ErrDenied) {
			t.Fatalf("expired dispatch: %v", err)
		}
		worker, err := quotaplex.NewRecovery(e, nil)
		if err != nil {
			t.Fatal(err)
		}
		r, err := worker.RecoverAttempts(ctx, page)
		if err != nil || r.Aborted != 1 || r.Pending != 1 || r.Failed != 0 || r.Unknown == nil || r.Unknown.Attempts != 1 {
			t.Fatalf("must abort only undispatched work: %+v %v", r, err)
		}
		held -= expiring
	})
	admit("too-large", limit-held-consumed+1)
	for i := range 2 {
		run("late settlement", func(e *quotaplex.Engine) {
			d, err := e.Settle(ctx, evidence(late, uncertain).Settlement)
			if err != nil || d.State != "settled" {
				t.Fatalf("late settlement: %+v %v", d, err)
			}
			if i == 0 {
				held -= uncertain
				consumed += uncertain
			}
		})
	}
	admit("last", limit-held-consumed)
	admit("refused", 1)
	if prefix > step {
		t.Fatalf("requested %d steps, case has only %d", prefix, step)
	}
	t.Logf("seed=%d steps=%d held=%d consumed=%d", seed, step, held, consumed)
}
