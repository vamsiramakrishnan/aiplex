package quotaplex

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
)

func isRaceEnabled() bool {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return false
	}
	for _, s := range info.Settings {
		if s.Key == "-race" && s.Value == "true" {
			return true
		}
	}
	return false
}

func scaleDigest(label string) string {
	sum := sha256.Sum256([]byte(label))
	return hex.EncodeToString(sum[:])
}

func scaleFixturePolicy(now time.Time) Policy {
	return Policy{
		Version:     Version,
		TenantID:    "tenant",
		ID:          "scale-policy",
		Revision:    1,
		EffectiveAt: now.Add(-time.Hour),
		Meters: map[string]Meter{
			"requests": {ID: "requests", Unit: "requests", Billable: false},
			"tokens":   {ID: "tokens", Unit: "tokens", Billable: true},
			"usd":      {ID: "usd", Unit: "money", Currency: "USD", Scale: 6, Billable: false},
		},
		PriceBooks: []PriceBook{{
			ID:       "scale-prices",
			Revision: 1,
			Prices: []UnitPrice{
				{MeterID: "tokens", MoneyMeterID: "usd", Numerator: 3, Denominator: 2},
			},
		}},
		Accounts: []Account{
			{ID: "tenant-account", Priority: 1, TenantWide: true},
		},
		Budgets: []BudgetRule{
			{
				ID:      "principal-tokens",
				Scope:   Scope{Kind: "principal"},
				MeterID: "tokens",
				Limit:   100000,
				Period:  Period{Kind: "fixed", Start: now.Add(-time.Hour), End: now.Add(24 * time.Hour)},
			},
		},
		Rates: []RateRule{
			{
				ID:       "principal-rpm",
				Scope:    Scope{Kind: "principal"},
				MeterID:  "requests",
				Rate:     1000,
				Interval: time.Minute,
				Burst:    1000,
				Basis:    "admitted",
			},
		},
		Concurrency: []ConcurrencyRule{
			{
				ID:    "principal-conc",
				Scope: Scope{Kind: "principal"},
				Limit: 16,
			},
		},
	}
}

func scalePrincipalDemand(now time.Time, principalIdx int, cfgDigest string, period Period) Demand {
	pid := "principal-" + strconv.Itoa(principalIdx)
	reqID := "req-" + strconv.Itoa(principalIdx)
	attemptID := "attempt-" + strconv.Itoa(principalIdx)
	snap := &contracts.SnapshotRef{ID: "snap-" + pid, Version: "v1"}
	return Demand{
		Version: Version,
		Context: contracts.RequestContext{
			Version:               contracts.Version,
			TenantID:              "tenant",
			RequestID:             reqID,
			PrincipalID:           pid,
			MembershipSnapshotRef: snap,
			ResourceID:            "model-a",
		},
		Principal: Subject{
			ID:   pid,
			Kind: "human",
			Membership: Membership{
				Ref:       *snap,
				TenantID:  "tenant",
				SubjectID: pid,
				IssuedAt:  now.Add(-time.Minute),
				ExpiresAt: now.Add(time.Hour),
			},
		},
		LogicalOperationID: "op-" + attemptID,
		AttemptID:          attemptID,
		PayloadDigest:      cfgDigest,
		Target: Target{
			Plane:               "models",
			Provider:            "openai",
			ResourceID:          "model-a",
			Operation:           "chat",
			ConfigurationDigest: cfgDigest,
		},
		Bounds: Vector{"requests": 1, "tokens": 10},
		Budgets: []BudgetDraw{{
			ID:            "team-net",
			Partition:     "per_principal",
			ScopeKey:      pid,
			Unit:          DrawCost,
			Currency:      "USD",
			Scale:         6,
			Limit:         100000,
			Period:        period,
			MeteringBasis: MeteringBasisNet,
		}},
		DiscountID:  "ent-20",
		DiscountNum: 4,
		DiscountDen: 5,
	}
}

func latencyPercentiles(samples []time.Duration) (p50, p95, p99, max time.Duration) {
	if len(samples) == 0 {
		return 0, 0, 0, 0
	}
	sorted := make([]time.Duration, len(samples))
	copy(sorted, samples)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	pct := func(p int) time.Duration {
		idx := (p*len(sorted)+99)/100 - 1
		if idx < 0 {
			idx = 0
		}
		if idx >= len(sorted) {
			idx = len(sorted) - 1
		}
		return sorted[idx]
	}
	return pct(50), pct(95), pct(99), sorted[len(sorted)-1]
}

func TestQuotaPlexScale4kConcurrentPrincipalsSub5msP99(t *testing.T) {
	const numPrincipals = 4000
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	policy := scaleFixturePolicy(now)
	compiled, err := Compile(policy)
	if err != nil {
		t.Fatal(err)
	}
	store := NewMemoryStore()
	engine, err := NewEngine(compiled, store, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := engine.Activate(ctx, ""); err != nil {
		t.Fatal(err)
	}

	cfgDigest := scaleDigest("scale-config")
	period := Period{Kind: "fixed", Start: now.Add(-time.Hour), End: now.Add(24 * time.Hour)}
	demands := make([]Demand, numPrincipals)
	for i := 0; i < numPrincipals; i++ {
		demands[i] = scalePrincipalDemand(now, i, cfgDigest, period)
	}

	// Phase 1: Measure Admit -> ClaimDispatch -> Settle latency across 4,000 distinct
	// principals using worker concurrency matching hardware cores (GOMAXPROCS) so
	// measurements capture QuotaPlex + sharded MemoryStore performance without
	// OS-core oversubscription scheduler stalls.
	workers := max(runtime.GOMAXPROCS(0), 1)
	jobs := make(chan int, numPrincipals)
	for i := 0; i < numPrincipals; i++ {
		jobs <- i
	}
	close(jobs)

	admitLat := make([]time.Duration, numPrincipals)
	settleLat := make([]time.Duration, numPrincipals)
	totalLat := make([]time.Duration, numPrincipals)
	errs := make(chan error, numPrincipals)

	var wg sync.WaitGroup
	startGate := make(chan struct{})
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startGate
			for idx := range jobs {
				d := demands[idx]
				t0 := time.Now()
				dec, err := engine.Admit(ctx, d)
				tAdmit := time.Since(t0)
				if err != nil {
					errs <- fmt.Errorf("admit %d: %w", idx, err)
					return
				}
				if !dec.Allowed {
					errs <- fmt.Errorf("admit %d denied: %+v", idx, dec)
					return
				}
				claim, err := engine.ClaimDispatch(ctx, "tenant", d.AttemptID)
				if err != nil {
					errs <- fmt.Errorf("claim %d: %w", idx, err)
					return
				}
				t1 := time.Now()
				if _, err := engine.Settle(ctx, Settlement{
					TenantID:  "tenant",
					AttemptID: d.AttemptID,
					EventID:   "ev-" + d.AttemptID,
					Claim:     claim,
					Usage:     Vector{"requests": 1, "tokens": 5},
				}); err != nil {
					errs <- fmt.Errorf("settle %d: %w", idx, err)
					return
				}
				tSettle := time.Since(t1)
				admitLat[idx] = tAdmit
				settleLat[idx] = tSettle
				totalLat[idx] = time.Since(t0)
			}
		}()
	}
	runtime.GC()
	close(startGate)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	policyID := compiled.Reference().ID
	const batchSize = 200
	for base := 0; base < numPrincipals; base += batchSize {
		end := min(base+batchSize, numPrincipals)
		if err := store.View(ctx, "tenant", func(tx Tx) error {
			for i := base; i < end; i++ {
				pid := "principal-" + strconv.Itoa(i)
				bal, err := loadDrawBalanceTx(tx, policyID, demands[i].Budgets[0], now)
				if err != nil {
					return fmt.Errorf("draw balance %s: %w", pid, err)
				}
				if bal.Held != 0 || bal.Consumed != 6 {
					return fmt.Errorf("principal %s cost draw=%+v (want held=0, consumed=6)", pid, bal)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	ap50, ap95, ap99, amax := latencyPercentiles(admitLat)
	sp50, sp95, sp99, smax := latencyPercentiles(settleLat)
	tp50, tp95, tp99, tmax := latencyPercentiles(totalLat)
	t.Logf("admit  n=%d workers=%d p50=%s p95=%s p99=%s max=%s", numPrincipals, workers, ap50, ap95, ap99, amax)
	t.Logf("settle n=%d workers=%d p50=%s p95=%s p99=%s max=%s", numPrincipals, workers, sp50, sp95, sp99, smax)
	t.Logf("full   n=%d workers=%d p50=%s p95=%s p99=%s max=%s", numPrincipals, workers, tp50, tp95, tp99, tmax)

	// Enforce strict <5ms p99 only in dedicated unloaded SLA runs without -race.
	if !isRaceEnabled() && os.Getenv("AIPLEX_STRICT_SCALE_SLA") == "1" {
		if ap99 >= 5*time.Millisecond || sp99 >= 5*time.Millisecond || tp99 >= 5*time.Millisecond {
			t.Fatalf("4k principal p99 exceeded 5ms threshold (admit=%s, settle=%s, full=%s)", ap99, sp99, tp99)
		}
	}

	// Phase 2: Spawn 4,000 concurrent goroutines all holding live permits simultaneously
	// on the same tenant/engine, then settle concurrently across all 4,000 goroutines.
	var burstAdmitWG sync.WaitGroup
	claims := make([]DispatchClaim, numPrincipals)
	burstErrs := make(chan error, numPrincipals)
	burstGate := make(chan struct{})
	for i := 0; i < numPrincipals; i++ {
		burstAdmitWG.Add(1)
		go func(idx int) {
			defer burstAdmitWG.Done()
			<-burstGate
			d := demands[idx]
			d.AttemptID = "burst-" + strconv.Itoa(idx)
			d.LogicalOperationID = "op-" + d.AttemptID
			dec, err := engine.Admit(ctx, d)
			if err != nil {
				burstErrs <- fmt.Errorf("burst admit %d: %w", idx, err)
				return
			}
			if !dec.Allowed {
				burstErrs <- fmt.Errorf("burst admit %d denied: %+v", idx, dec)
				return
			}
			claim, err := engine.ClaimDispatch(ctx, "tenant", d.AttemptID)
			if err != nil {
				burstErrs <- fmt.Errorf("burst claim %d: %w", idx, err)
				return
			}
			claims[idx] = claim
		}(i)
	}
	close(burstGate)
	burstAdmitWG.Wait()
	close(burstErrs)
	for err := range burstErrs {
		t.Fatal(err)
	}

	var burstSettleWG sync.WaitGroup
	settleErrs := make(chan error, numPrincipals)
	settleGate := make(chan struct{})
	for i := 0; i < numPrincipals; i++ {
		burstSettleWG.Add(1)
		go func(idx int) {
			defer burstSettleWG.Done()
			<-settleGate
			attemptID := "burst-" + strconv.Itoa(idx)
			if _, err := engine.Settle(ctx, Settlement{
				TenantID:  "tenant",
				AttemptID: attemptID,
				EventID:   "ev-" + attemptID,
				Claim:     claims[idx],
				Usage:     Vector{"requests": 1, "tokens": 5},
			}); err != nil {
				settleErrs <- fmt.Errorf("burst settle %d: %w", idx, err)
			}
		}(i)
	}
	close(settleGate)
	burstSettleWG.Wait()
	close(settleErrs)
	for err := range settleErrs {
		t.Fatal(err)
	}

	for base := 0; base < numPrincipals; base += batchSize {
		end := min(base+batchSize, numPrincipals)
		if err := store.View(ctx, "tenant", func(tx Tx) error {
			for i := base; i < end; i++ {
				pid := "principal-" + strconv.Itoa(i)
				bal, err := loadDrawBalanceTx(tx, policyID, demands[i].Budgets[0], now)
				if err != nil {
					return fmt.Errorf("burst draw balance %s: %w", pid, err)
				}
				if bal.Held != 0 || bal.Consumed != 12 {
					return fmt.Errorf("principal %s burst draw=%+v (want held=0, consumed=12)", pid, bal)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func loadDrawBalanceTx(tx Tx, policyID string, d BudgetDraw, at time.Time) (DrawBalance, error) {
	w, err := d.Period.Resolve(at)
	if err != nil {
		return DrawBalance{}, err
	}
	key := DrawKey(policyID, d, w)
	var rec budgetRecord
	if err := tx.Get(budgetKind, key, &rec); err != nil {
		return DrawBalance{}, err
	}
	avail, err := budgetAvailable(rec, d.Limit)
	if err != nil {
		return DrawBalance{}, err
	}
	return DrawBalance{
		Key:         key,
		Window:      w,
		Limit:       d.Limit,
		Held:        rec.Held,
		Consumed:    rec.Consumed,
		Available:   avail,
		UnknownCost: rec.UnknownCost,
		Crossed:     rec.Crossed,
	}, nil
}

func BenchmarkQuotaScale4kPrincipals(b *testing.B) {
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	policy := scaleFixturePolicy(now)
	compiled, err := Compile(policy)
	if err != nil {
		b.Fatal(err)
	}
	store := NewMemoryStore()
	engine, err := NewEngine(compiled, store, func() time.Time { return now })
	if err != nil {
		b.Fatal(err)
	}
	ctx := context.Background()
	if err := engine.Activate(ctx, ""); err != nil {
		b.Fatal(err)
	}
	cfgDigest := scaleDigest("scale-bench")
	period := Period{Kind: "fixed", Start: now.Add(-time.Hour), End: now.Add(24 * time.Hour)}
	const numPrincipals = 4000
	var benchSeq atomic.Int64

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			seq := int(benchSeq.Add(1) - 1)
			pid := seq % numPrincipals
			d := scalePrincipalDemand(now, pid, cfgDigest, period)
			d.AttemptID = "bench-" + strconv.Itoa(seq)
			dec, err := engine.Admit(ctx, d)
			if err != nil || !dec.Allowed {
				b.Fatalf("admit failed: %+v err=%v", dec, err)
			}
			claim, err := engine.ClaimDispatch(ctx, "tenant", d.AttemptID)
			if err != nil {
				b.Fatal(err)
			}
			if _, err := engine.Settle(ctx, Settlement{
				TenantID:  "tenant",
				AttemptID: d.AttemptID,
				EventID:   "ev-" + d.AttemptID,
				Claim:     claim,
				Usage:     Vector{"requests": 1, "tokens": 5},
			}); err != nil {
				b.Fatal(err)
			}
		}
	})
}
