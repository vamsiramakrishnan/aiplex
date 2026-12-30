package routing

import (
	"testing"
	"time"
)

func newAdoptBreakers() (*Breakers, *time.Time) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	return NewBreakers(func() time.Time { return now }), &now
}

var adoptPolicy = Effective{
	Breaker:         true,
	BreakerFailures: 1,
	BreakerOpen:     30 * time.Second,
	BreakerMaxOpen:  time.Minute,
}

func refusedFor(t *testing.T, s *Breakers, want time.Duration) {
	t.Helper()
	if a := s.Allow("k", adoptPolicy); a.Allowed || a.RetryAfter != want {
		t.Fatalf("Allow = %+v, want a refusal for %v", a, want)
	}
}

func admitsProbe(t *testing.T, s *Breakers) Admission {
	t.Helper()
	a := s.Allow("k", adoptPolicy)
	if !a.Allowed || !a.Probe {
		t.Fatalf("Allow = %+v, want a probe", a)
	}
	return a
}

func TestAdoptOpensAClosedBreaker(t *testing.T) {
	s, now := newAdoptBreakers()
	var changes int
	s.OnTransition = func(string) { changes++ }
	s.OnChange = func(string, string) { changes++ }
	s.Adopt("k", adoptPolicy, now.Add(20*time.Second))
	if changes != 0 {
		t.Fatalf("Adopt reported %d changes, want none", changes)
	}
	refusedFor(t, s, 20*time.Second)
	*now = now.Add(20 * time.Second)
	admitsProbe(t, s)
	if a := s.Allow("k", adoptPolicy); a.Allowed {
		t.Fatalf("second request during the probe = %+v, want a refusal", a)
	}
}

func TestAdoptCapsTheDeadline(t *testing.T) {
	s, now := newAdoptBreakers()
	s.Adopt("k", adoptPolicy, now.Add(time.Hour))
	refusedFor(t, s, time.Minute)
}

func TestAdoptAppliesADeadlineOnce(t *testing.T) {
	s, now := newAdoptBreakers()
	until := now.Add(time.Hour)
	s.Adopt("k", adoptPolicy, until)
	*now = now.Add(30 * time.Second)
	s.Adopt("k", adoptPolicy, until)
	refusedFor(t, s, 30*time.Second)
	*now = now.Add(31 * time.Second)
	s.Adopt("k", adoptPolicy, until)
	admitsProbe(t, s)

	s, now = newAdoptBreakers()
	s.Adopt("k", adoptPolicy, until)
	*now = now.Add(61 * time.Second)
	s.Adopt("k", adoptPolicy, until.Add(time.Second))
	refusedFor(t, s, time.Minute)
}

// A breaker that already stays open as long as the cap allows must not take the
// same deadline up later and so restart the cap.
func TestAdoptCountsTheCapFromTheFirstRead(t *testing.T) {
	s, now := newAdoptBreakers()
	e := adoptPolicy
	e.BreakerOpen = time.Minute
	s.Record("k", e, s.Allow("k", e), OutcomeUnavailable, 503)
	until := now.Add(time.Hour)
	s.Adopt("k", e, until)
	*now = now.Add(30 * time.Second)
	s.Adopt("k", e, until)
	refusedFor(t, s, 30*time.Second)
}

func TestAdoptIgnoresPastAndDisabled(t *testing.T) {
	s, now := newAdoptBreakers()
	s.Adopt("k", adoptPolicy, time.Time{})
	s.Adopt("k", adoptPolicy, *now)
	off := adoptPolicy
	off.Breaker = false
	s.Adopt("k", off, now.Add(time.Minute))
	if a := s.Allow("k", adoptPolicy); !a.Allowed || a.Probe || a.State != StateClosed {
		t.Fatalf("Allow = %+v, want a closed breaker", a)
	}
}

func TestAdoptLeavesARunningProbe(t *testing.T) {
	s, now := newAdoptBreakers()
	s.Adopt("k", adoptPolicy, now.Add(time.Second))
	*now = now.Add(time.Second)
	probe := admitsProbe(t, s)
	s.Adopt("k", adoptPolicy, now.Add(time.Minute))
	s.Record("k", adoptPolicy, probe, OutcomeOK, 200)
	if got := s.State("k").State; got != StateClosed {
		t.Fatalf("state after a successful probe = %s, want closed", got)
	}
}

func TestAdoptNeverShortensAnOpenBreaker(t *testing.T) {
	s, now := newAdoptBreakers()
	s.Record("k", adoptPolicy, s.Allow("k", adoptPolicy), OutcomeUnavailable, 503)
	s.Adopt("k", adoptPolicy, now.Add(time.Second))
	refusedFor(t, s, 30*time.Second)
	s.Adopt("k", adoptPolicy, now.Add(45*time.Second))
	refusedFor(t, s, 45*time.Second)
}
