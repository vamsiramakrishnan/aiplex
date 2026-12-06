package routing

import (
	"testing"
	"time"
)

func TestBreakerStaleReleaseCannotFreeActiveProbeAfterReset(t *testing.T) {
	now := time.Unix(1000, 0)
	b := NewBreakers(func() time.Time { return now })
	e := (&Routing{Breaker: &Breaker{FailureThreshold: 1, OpenMS: 100}}).Effective()
	key := "k"

	// Open the breaker and acquire half-open probe p1.
	a1 := b.Allow(key, e)
	b.Record(key, e, a1, OutcomeUnavailable, 503)
	now = now.Add(200 * time.Millisecond)
	p1 := b.Allow(key, e)
	if !p1.Allowed || !p1.Probe {
		t.Fatalf("expected p1 probe, got %+v", p1)
	}

	// Admin resets breakers while p1 is still in flight.
	b.Reset("")

	// New request fails, opens the new breaker, and p2 acquires the new half-open probe.
	a2 := b.Allow(key, e)
	b.Record(key, e, a2, OutcomeUnavailable, 503)
	now = now.Add(200 * time.Millisecond)
	p2 := b.Allow(key, e)
	if !p2.Allowed || !p2.Probe {
		t.Fatalf("expected p2 probe, got %+v", p2)
	}

	// Stale p1 fails pre-dispatch and calls Release: must NOT clear p2's active probe!
	b.Release(key, p1)
	if p3 := b.Allow(key, e); p3.Allowed {
		t.Fatalf("stale probe Release freed live probe p2, allowing concurrent probe %+v", p3)
	}

	// Stale p1 calling Record(OutcomeOK) or Record(OutcomeUnavailable) must NOT mutate p2's breaker!
	b.Record(key, e, p1, OutcomeOK, 200)
	if st := b.State(key); st.State != StateHalfOpen {
		t.Fatalf("stale probe Record(OK) closed live half-open breaker: %+v", st)
	}
	if p4 := b.Allow(key, e); p4.Allowed {
		t.Fatalf("stale probe Record allowed concurrent probe %+v", p4)
	}

	// Live probe p2 succeeding still closes the breaker cleanly.
	b.Record(key, e, p2, OutcomeOK, 200)
	if st := b.State(key); st.State != StateClosed {
		t.Fatalf("live probe p2 failed to close breaker: %+v", st)
	}
}

func TestBreakerStaleClosedAdmissionCannotCorruptHalfOpenProbe(t *testing.T) {
	now := time.Unix(1000, 0)
	b := NewBreakers(func() time.Time { return now })
	e := (&Routing{Breaker: &Breaker{FailureThreshold: 1, OpenMS: 100}}).Effective()
	key := "k"

	// Two concurrent closed-state admissions.
	c1 := b.Allow(key, e)
	c2 := b.Allow(key, e)

	// c2 trips the breaker open; clock advances; p1 starts half-open probing.
	b.Record(key, e, c2, OutcomeUnavailable, 503)
	now = now.Add(200 * time.Millisecond)
	p1 := b.Allow(key, e)
	if !p1.Allowed || !p1.Probe {
		t.Fatalf("expected half-open probe p1, got %+v", p1)
	}

	// Stale pre-open c1 returns late with 503 or 200: must not corrupt the newer half-open probe epoch.
	b.Record(key, e, c1, OutcomeUnavailable, 503)
	if st := b.State(key); st.State != StateHalfOpen {
		t.Fatalf("stale closed-epoch failure corrupted half-open breaker: %+v", st)
	}
	if p2 := b.Allow(key, e); p2.Allowed {
		t.Fatalf("duplicate probe allowed after stale closed failure: %+v", p2)
	}

	// Duplicate Record/Release on p1 after p1 already closed/reopened cannot affect a subsequent probe.
	b.Record(key, e, p1, OutcomeUnavailable, 503)
	now = now.Add(200 * time.Millisecond)
	p3 := b.Allow(key, e)
	if !p3.Allowed || !p3.Probe {
		t.Fatalf("expected half-open probe p3, got %+v", p3)
	}
	b.Release(key, p1)
	if p4 := b.Allow(key, e); p4.Allowed {
		t.Fatalf("stale probe p1 Release freed live probe p3: %+v", p4)
	}
}
