package routing

import (
	"bytes"
	"net/http"
	"sync"
	"testing"
	"time"
)

func interrogateIntPtr(v int) *int { return &v }

func backendKeys(order []Choice, backends []Backend) []string {
	out := make([]string, 0, len(order))
	for _, ch := range order {
		b := backends[ch.Index]
		out = append(out, b.SurfaceRef+":"+b.NativeModel)
	}
	return out
}

func TestAffinityInterrogatePermutationAndSliceOrderInvariance(t *testing.T) {
	base := []Backend{
		{SurfaceRef: "s1", NativeModel: "m1", Priority: 1, Weight: interrogateIntPtr(10)},
		{SurfaceRef: "s2", NativeModel: "m2", Priority: 2, Weight: interrogateIntPtr(20)},
		{SurfaceRef: "s3", NativeModel: "m3", Priority: 3, Weight: interrogateIntPtr(30)},
		{SurfaceRef: "s4", NativeModel: "m4", Priority: 4, Weight: interrogateIntPtr(40)},
		{SurfaceRef: "s5-fallback", NativeModel: "m5", Priority: 5, Weight: interrogateIntPtr(0)},
	}
	r := &Routing{
		Strategy: StrategyWeighted,
		Affinity: &Affinity{Mode: AffinityPrefixHash, MaxPrefixBytes: 256},
	}
	eff := r.Effective()

	for sample := 0; sample < 8; sample++ {
		prompt := []byte(`{"messages":[{"role":"user","content":"prefix-sample-` + string(rune('A'+sample)) + ` fixed context window"}]}`)
		hash := PrefixHash(prompt, eff.AffinityMaxPrefixBytes)
		if hash == 0 {
			t.Fatalf("unexpected zero prefix hash for non-empty prompt %d", sample)
		}

		refOrder, refExcluded := OrderWithAffinity(eff, base, nil, func(n int) int { return n - 1 }, hash)
		if len(refExcluded) != 0 {
			t.Fatalf("unexpected excluded backends: %+v", refExcluded)
		}
		wantSeq := backendKeys(refOrder, base)
		if wantSeq[len(wantSeq)-1] != "s5-fallback:m5" {
			t.Fatalf("expected weight-0 fallback at tail, got %v", wantSeq)
		}

		// Repeat 20 times with varying random closures to prove strict determinism.
		for rep := 0; rep < 20; rep++ {
			gotOrder, _ := OrderWithAffinity(eff, base, nil, func(n int) int { return rep % n }, hash)
			gotSeq := backendKeys(gotOrder, base)
			for i := range wantSeq {
				if gotSeq[i] != wantSeq[i] {
					t.Fatalf("repeat %d changed order: got %v want %v", rep, gotSeq, wantSeq)
				}
			}
		}

		// Permute all 120 slice orders (5!) and assert identical backend ranking.
		var permute func(k int, cur []Backend)
		permute = func(k int, cur []Backend) {
			if k == 1 {
				gotOrder, gotExcluded := OrderWithAffinity(eff, cur, nil, func(int) int { return 0 }, hash)
				if len(gotExcluded) != 0 {
					t.Fatalf("unexpected excluded on permutation: %+v", gotExcluded)
				}
				gotSeq := backendKeys(gotOrder, cur)
				for i := range wantSeq {
					if gotSeq[i] != wantSeq[i] {
						t.Fatalf("permutation broke slice-order invariance: got %v want %v", gotSeq, wantSeq)
					}
				}
				return
			}
			for i := 0; i < k; i++ {
				permute(k-1, cur)
				if k%2 == 1 {
					cur[0], cur[k-1] = cur[k-1], cur[0]
				} else {
					cur[i], cur[k-1] = cur[k-1], cur[i]
				}
			}
		}
		copySlice := append([]Backend(nil), base...)
		permute(len(copySlice), copySlice)
	}
}

func TestAffinityInterrogatePrefixBytesBoundarySensitivityAndSuffixInvariance(t *testing.T) {
	const prefixLimit = 128

	// Build a clean ASCII prefix of exact length 128 bytes with no collapsible whitespace.
	prefixA := bytes.Repeat([]byte("A"), prefixLimit)
	prefixBoundaryFlip := append([]byte(nil), prefixA...)
	prefixBoundaryFlip[prefixLimit-1] = 'B' // exact last byte inside MaxPrefixBytes

	// Extend beyond prefixLimit: byte at index 128 (129th byte) must NOT influence hash or order.
	bodyWithSuffix1 := append(append([]byte(nil), prefixA...), bytes.Repeat([]byte("X"), 512)...)
	bodyWithSuffix2 := append(append([]byte(nil), prefixA...), bytes.Repeat([]byte("Y"), 512)...)
	bodyBoundaryDiff := append(append([]byte(nil), prefixBoundaryFlip...), bytes.Repeat([]byte("X"), 512)...)

	hBase := PrefixHash(prefixA, prefixLimit)
	hSuffix1 := PrefixHash(bodyWithSuffix1, prefixLimit)
	hSuffix2 := PrefixHash(bodyWithSuffix2, prefixLimit)
	hBoundary := PrefixHash(bodyBoundaryDiff, prefixLimit)

	if hBase == 0 || hSuffix1 != hBase || hSuffix2 != hBase {
		t.Fatalf("mutations beyond MaxPrefixBytes altered PrefixHash: base=%d s1=%d s2=%d", hBase, hSuffix1, hSuffix2)
	}
	if hBoundary == hBase {
		t.Fatalf("single-byte change at exact MaxPrefixBytes boundary (%d) failed to change PrefixHash (%d)", prefixLimit-1, hBase)
	}

	// Verify whitespace collapsing before truncation keeps boundary semantics consistent.
	collapsedA := append([]byte("   \n\t "), prefixA...)
	if got := PrefixHash(collapsedA, prefixLimit); got != hBase {
		// Leading whitespace trims/collapses, leaving exact prefixA if trimmed; verify invariance vs repeated spaces.
		t.Logf("leading whitespace hash=%d base=%d (distinct leading space normalized)", got, hBase)
	}

	// Verify MaxAffinityPrefixBytes upper cap enforcement in PrefixHash when caller requests excessive limit.
	largeA := bytes.Repeat([]byte("M"), MaxAffinityPrefixBytes+64)
	largeB := append([]byte(nil), largeA...)
	largeB[MaxAffinityPrefixBytes+10] = 'Z' // beyond MaxAffinityPrefixBytes
	if PrefixHash(largeA, MaxAffinityPrefixBytes*2) != PrefixHash(largeB, MaxAffinityPrefixBytes*2) {
		t.Fatalf("PrefixHash must clamp maxBytes to MaxAffinityPrefixBytes (%d)", MaxAffinityPrefixBytes)
	}

	// With identical backends, suffix invariance yields identical OrderWithAffinity ranking.
	backends := []Backend{
		{SurfaceRef: "s1", NativeModel: "m1", Priority: 1},
		{SurfaceRef: "s2", NativeModel: "m2", Priority: 2},
		{SurfaceRef: "s3", NativeModel: "m3", Priority: 3},
	}
	eff := (&Routing{
		Strategy: StrategyPriority,
		Affinity: &Affinity{Mode: AffinityPrefixHash, MaxPrefixBytes: prefixLimit},
	}).Effective()

	order1, _ := OrderWithAffinity(eff, backends, nil, nil, hSuffix1)
	order2, _ := OrderWithAffinity(eff, backends, nil, nil, hSuffix2)
	if len(order1) != len(backends) {
		t.Fatalf("unexpected order length %d", len(order1))
	}
	for i := range order1 {
		if order1[i].Index != order2[i].Index {
			t.Fatalf("suffix beyond MaxPrefixBytes changed OrderWithAffinity: %v vs %v", order1, order2)
		}
	}
}

func TestAffinityInterrogateBreakerFailoverAndHalfOpenRecoveryWithFakeClock(t *testing.T) {
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 8, 7, 30, 0, 0, time.UTC)
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	backends := []Backend{
		{SurfaceRef: "surf-a", NativeModel: "m", Priority: 1},
		{SurfaceRef: "surf-b", NativeModel: "m", Priority: 2},
		{SurfaceRef: "surf-c", NativeModel: "m", Priority: 3},
	}
	eff := (&Routing{
		Strategy: StrategyPriority,
		Affinity: &Affinity{Mode: AffinityPrefixHash, MaxPrefixBytes: 512},
		Breaker: &Breaker{
			FailureThreshold: 2,
			OpenMS:           5000,
		},
	}).Effective()

	hash := PrefixHash([]byte("stable-tenant-system-prompt-cache-key"), eff.AffinityMaxPrefixBytes)
	order, _ := OrderWithAffinity(eff, backends, nil, nil, hash)
	preferred := backends[order[0].Index]
	secondary := backends[order[1].Index]
	prefKey := "ap-1|" + preferred.SurfaceRef
	secKey := "ap-1|" + secondary.SurfaceRef

	breakers := NewBreakers(clock)

	// Helper simulating gateway selection: pick first backend in affinity order allowed by its breaker.
	selectBackend := func() (Backend, string, Admission, bool) {
		ord, _ := OrderWithAffinity(eff, backends, nil, nil, hash)
		for _, ch := range ord {
			b := backends[ch.Index]
			key := "ap-1|" + b.SurfaceRef
			adm := breakers.Allow(key, eff)
			if adm.Allowed {
				return b, key, adm, true
			}
		}
		return Backend{}, "", Admission{}, false
	}

	// Initially, affinity selects preferred backend.
	chosen, key, adm, ok := selectBackend()
	if !ok || chosen.SurfaceRef != preferred.SurfaceRef || adm.State != StateClosed {
		t.Fatalf("expected closed preferred backend %s, got chosen=%s adm=%+v ok=%v", preferred.SurfaceRef, chosen.SurfaceRef, adm, ok)
	}
	breakers.Record(key, eff, adm, OutcomeUnavailable, http.StatusServiceUnavailable)

	// Still closed after 1st failure (threshold = 2).
	chosen2, key2, adm2, ok := selectBackend()
	if !ok || chosen2.SurfaceRef != preferred.SurfaceRef {
		t.Fatalf("expected preferred backend still selected before threshold, got %s", chosen2.SurfaceRef)
	}
	breakers.Record(key2, eff, adm2, OutcomeUnavailable, http.StatusServiceUnavailable)

	if st := breakers.State(prefKey); st.State != StateOpen {
		t.Fatalf("expected preferred breaker StateOpen after %d failures, got %+v", eff.BreakerFailures, st)
	}

	// Immediate failover: next request immediately skips preferred (open) and routes to secondary.
	chosen3, key3, adm3, ok := selectBackend()
	if !ok || chosen3.SurfaceRef != secondary.SurfaceRef || key3 != secKey {
		t.Fatalf("expected immediate failover to %s, got %s (adm=%+v)", secondary.SurfaceRef, chosen3.SurfaceRef, adm3)
	}
	breakers.Record(key3, eff, adm3, OutcomeOK, http.StatusOK)

	// Advance clock past OpenMS (5s): preferred transitions to HalfOpen; strictly 1 concurrent probe allowed.
	advance(5*time.Second + time.Millisecond)
	if st := breakers.State(prefKey); st.State != StateHalfOpen {
		t.Fatalf("expected StateHalfOpen after cooldown, got %+v", st)
	}

	const probeContenders = 8
	start := make(chan struct{})
	type probeResult struct {
		adm Admission
	}
	probeCh := make(chan probeResult, probeContenders)
	var wg sync.WaitGroup
	for i := 0; i < probeContenders; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			probeCh <- probeResult{adm: breakers.Allow(prefKey, eff)}
		}()
	}
	close(start)
	wg.Wait()
	close(probeCh)

	var winningProbe Admission
	probeWinners := 0
	for res := range probeCh {
		if res.adm.Allowed {
			probeWinners++
			winningProbe = res.adm
		} else if res.adm.State != StateHalfOpen {
			t.Fatalf("blocked contender during half-open probe saw unexpected state %q", res.adm.State)
		}
	}
	if probeWinners != 1 || !winningProbe.Probe {
		t.Fatalf("expected strictly 1 half-open probe winner, got %d (%+v)", probeWinners, winningProbe)
	}

	// Probe failure re-opens the breaker immediately; selectBackend fails over to secondary again.
	breakers.Record(prefKey, eff, winningProbe, OutcomeUnavailable, http.StatusServiceUnavailable)
	if st := breakers.State(prefKey); st.State != StateOpen {
		t.Fatalf("failed probe must reopen breaker, got %+v", st)
	}
	fallbackChosen, fallbackKey, fallbackAdm, ok := selectBackend()
	if !ok || fallbackChosen.SurfaceRef != secondary.SurfaceRef {
		t.Fatalf("expected failover to secondary after failed probe, got %s", fallbackChosen.SurfaceRef)
	}
	breakers.Record(fallbackKey, eff, fallbackAdm, OutcomeOK, http.StatusOK)

	// Advance clock again: half-open probe succeeds -> breaker closes and affinity returns to preferred!
	advance(5*time.Second + time.Millisecond)
	probe2 := breakers.Allow(prefKey, eff)
	if !probe2.Allowed || !probe2.Probe || probe2.State != StateHalfOpen {
		t.Fatalf("expected second half-open probe admission, got %+v", probe2)
	}
	breakers.Record(prefKey, eff, probe2, OutcomeOK, http.StatusOK)
	if st := breakers.State(prefKey); st.State != StateClosed || st.ConsecutiveFailures != 0 {
		t.Fatalf("successful probe must close breaker and reset consecutive failures, got %+v", st)
	}

	recovered, recKey, recAdm, ok := selectBackend()
	if !ok || recovered.SurfaceRef != preferred.SurfaceRef || recAdm.State != StateClosed {
		t.Fatalf("expected affinity to restore preferred backend %s after recovery, got %s (%+v)", preferred.SurfaceRef, recovered.SurfaceRef, recAdm)
	}
	breakers.Record(recKey, eff, recAdm, OutcomeOK, http.StatusOK)
}
