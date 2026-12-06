package providerlimits

import (
	"net/http"
	"testing"
	"time"
)

func TestGateEvictionNeverDropsActiveProbeWhenNonProbingScopeExists(t *testing.T) {
	// Loop across 24 trials so Go's randomized map iteration order cannot hide
	// arbitrary eviction dropping the actively probing scope.
	for trial := 0; trial < 24; trial++ {
		f := newGateFixture(t)
		f.gate.maxScopes = 2

		// s1 enters PhaseProbing with an active, unanswered probe p1.
		f.observe("t", "s1", OpenAI, 429, map[string]string{"Retry-After": "10"})
		if d := f.gate.Admit("t", "s1", cooldownPolicy, 0); d.Allow {
			t.Fatalf("trial %d: expected cooling rejection", trial)
		}
		f.now = f.now.Add(10 * time.Second)
		p1 := f.gate.Admit("t", "s1", cooldownPolicy, 0)
		if !p1.Allow || !p1.Probe {
			t.Fatalf("trial %d: expected active probe p1, got %+v", trial, p1)
		}

		// s2 enters PhaseCooling (non-probing, lossless to re-derive from Store).
		f.observe("t", "s2", OpenAI, 429, map[string]string{"Retry-After": "10"})
		if d := f.gate.Admit("t", "s2", cooldownPolicy, 0); d.Allow {
			t.Fatalf("trial %d: expected s2 cooling rejection", trial)
		}

		// s3 triggers eviction when table is at capacity (2).
		f.observe("t", "s3", OpenAI, 429, map[string]string{"Retry-After": "10"})
		if d := f.gate.Admit("t", "s3", cooldownPolicy, 0); d.Allow {
			t.Fatalf("trial %d: expected s3 cooling rejection", trial)
		}

		// While p1 is still in flight, s1 MUST NOT admit a second concurrent probe!
		p2 := f.gate.Admit("t", "s1", cooldownPolicy, 0)
		if p2.Allow {
			t.Fatalf("trial %d: active probe s1 was evicted, admitting duplicate concurrent probe %+v", trial, p2)
		}
		f.gate.mu.Lock()
		n := len(f.gate.scopes)
		f.gate.mu.Unlock()
		if n > 2 {
			t.Fatalf("trial %d: gate scopes exceeded maxScopes: %d", trial, n)
		}
	}
}

func TestGateEvictionPreservesClearedScopeOverPureCoolingScope(t *testing.T) {
	for trial := 0; trial < 24; trial++ {
		f := newGateFixture(t)
		f.gate.maxScopes = 2

		// s1 enters cooldown, probes, and clears via an empty 200 OK (Store still holds 429).
		f.observe("t", "s1", OpenAI, 429, map[string]string{"Retry-After": "10"})
		_ = f.gate.Admit("t", "s1", cooldownPolicy, 0)
		f.now = f.now.Add(10 * time.Second)
		p1 := f.gate.Admit("t", "s1", cooldownPolicy, 0)
		if !p1.Allow || !p1.Probe {
			t.Fatalf("trial %d: expected probe p1", trial)
		}
		p1.Responded(Parse(OpenAI, 200, http.Header{}, f.now))

		// s2 enters pure PhaseCooling (non-cleared, non-probing).
		f.observe("t", "s2", OpenAI, 429, map[string]string{"Retry-After": "10"})
		_ = f.gate.Admit("t", "s2", cooldownPolicy, 0)

		// s3 triggers eviction.
		f.observe("t", "s3", OpenAI, 429, map[string]string{"Retry-After": "10"})
		_ = f.gate.Admit("t", "s3", cooldownPolicy, 0)

		// s1 must remain cleared (Allow: true, Probe: false).
		d := f.gate.Admit("t", "s1", cooldownPolicy, 0)
		if !d.Allow || d.Probe {
			t.Fatalf("trial %d: cleared scope s1 was evicted, causing spurious probe/block: %+v", trial, d)
		}
	}
}
