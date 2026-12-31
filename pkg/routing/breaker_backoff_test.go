package routing

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// upstreamPolicy is the policy of a model with one backend: 5 failures, 30s
// open, doubling to 5m, 429 and 408 not counted.
func upstreamPolicy() Effective {
	return Effective{Breaker: true, BreakerFailures: 5, BreakerOpen: 30 * time.Second, BreakerMaxOpen: 5 * time.Minute, BreakerIgnoresRateLimits: true}
}

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func fail(t *testing.T, b *Breakers, key string, e Effective, n int) {
	t.Helper()
	for range n {
		a := b.Allow(key, e)
		if !a.Allowed {
			t.Fatalf("refused while counting failures: %+v", a)
		}
		b.Record(key, e, a, OutcomeUnavailable, 503)
	}
}

func TestBreakerLifecycleWithBackoff(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1000, 0)}
	b := NewBreakers(clock.Now)
	var changes []string
	b.OnChange = func(key, state string) { changes = append(changes, key+"="+state) }
	e, key := upstreamPolicy(), "k"

	fail(t, b, key, e, 4)
	if s := b.State(key); s.State != StateClosed || s.ConsecutiveFailures != 4 {
		t.Fatalf("four failures keep it closed: %+v", s)
	}
	fail(t, b, key, e, 1)
	a := b.Allow(key, e)
	if a.Allowed || a.State != StateOpen || a.RetryAfter != 30*time.Second {
		t.Fatalf("the fifth failure opens it for 30s: %+v", a)
	}
	clock.Add(10 * time.Second)
	if a = b.Allow(key, e); a.Allowed || a.RetryAfter != 20*time.Second {
		t.Fatalf("Retry-After is what is left: %+v", a)
	}

	// Each failed probe doubles the interval, up to the cap.
	for _, open := range []time.Duration{60 * time.Second, 120 * time.Second, 240 * time.Second, 5 * time.Minute, 5 * time.Minute} {
		clock.Add(b.State(key).RetryAt.Sub(clock.Now()))
		probe := b.Allow(key, e)
		if !probe.Allowed || !probe.Probe || probe.State != StateHalfOpen {
			t.Fatalf("half open after the interval: %+v", probe)
		}
		if other := b.Allow(key, e); other.Allowed || other.State != StateHalfOpen || other.RetryAfter != 0 {
			t.Fatalf("only one probe at a time: %+v", other)
		}
		b.Record(key, e, probe, OutcomeBadGateway, 502)
		if a = b.Allow(key, e); a.Allowed || a.RetryAfter != open {
			t.Fatalf("failed probe reopens for %s: %+v", open, a)
		}
	}

	clock.Add(5 * time.Minute)
	probe := b.Allow(key, e)
	b.Record(key, e, probe, OutcomeOK, 200)
	if s := b.State(key); s.State != StateClosed || s.ConsecutiveFailures != 0 {
		t.Fatalf("a good probe closes it: %+v", s)
	}
	// The next opening starts again at 30s.
	fail(t, b, key, e, 5)
	if a = b.Allow(key, e); a.Allowed || a.RetryAfter != 30*time.Second {
		t.Fatalf("backoff forgotten after closing: %+v", a)
	}
	got := strings.Join(changes, ",")
	if !strings.HasPrefix(got, "k=open,k=half_open,k=open") || !strings.HasSuffix(got, "k=half_open,k=closed,k=open") {
		t.Fatalf("changes %s", got)
	}
}

func TestBreakerWithoutMaxOpenKeepsInterval(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1000, 0)}
	b := NewBreakers(clock.Now)
	e := (&Routing{Breaker: &Breaker{FailureThreshold: 1, OpenMS: 1000}}).Effective()
	fail(t, b, "k", e, 1)
	for range 3 {
		clock.Add(time.Second)
		probe := b.Allow("k", e)
		b.Record("k", e, probe, OutcomeUnavailable, 503)
		if a := b.Allow("k", e); a.RetryAfter != time.Second {
			t.Fatalf("a routing block keeps open_ms: %+v", a)
		}
	}
}

func TestBreakerCountsOnlyProviderFailures(t *testing.T) {
	b := NewBreakers(nil)
	e, key := upstreamPolicy(), "k"
	neutral := []string{OutcomeRateLimited, OutcomeRequestTimeout, OutcomeUpstreamError, OutcomeClientDisconnected, OutcomeRefused, OutcomeQuotaDenied, OutcomeCapacity}
	for range 3 {
		for _, outcome := range neutral {
			a := b.Allow(key, e)
			b.Record(key, e, a, outcome, 0)
		}
	}
	if s := b.State(key); s.State != StateClosed || s.ConsecutiveFailures != 0 {
		t.Fatalf("429, 408, 4xx, caller and AIPlex refusals count: %+v", s)
	}
	for _, outcome := range []string{OutcomeServerError, OutcomeBadGateway, OutcomeUnavailable, OutcomeGatewayTimeout, OutcomeOverloaded, OutcomeConnectError, OutcomeTransportError, OutcomeStreamAborted} {
		if !e.counts(outcome) {
			t.Errorf("%s is a failure of the provider", outcome)
		}
	}
	// A success in between starts the count again.
	fail(t, b, key, e, 4)
	a := b.Allow(key, e)
	b.Record(key, e, a, OutcomeOK, 200)
	fail(t, b, key, e, 4)
	if s := b.State(key); s.State != StateClosed || s.ConsecutiveFailures != 4 {
		t.Fatalf("a success resets the count: %+v", s)
	}
	// A routing block still counts 429: another backend can take the call.
	if !(&Routing{}).Effective().counts(OutcomeRateLimited) {
		t.Fatal("routed models count 429 against the backend")
	}
}

func TestBreakerProbeEndedWithoutAnswerFreesTheProbe(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1000, 0)}
	b := NewBreakers(clock.Now)
	e, key := upstreamPolicy(), "k"
	fail(t, b, key, e, 5)
	clock.Add(30 * time.Second)
	probe := b.Allow(key, e)
	// The probe was refused by AIPlex (quota, grants) and never sent.
	b.Release(key, probe)
	next := b.Allow(key, e)
	if !next.Allowed || !next.Probe {
		t.Fatalf("an unsent probe lets the next call probe: %+v", next)
	}
	// A caller that leaves ends the probe without a verdict.
	b.Record(key, e, next, OutcomeClientDisconnected, 0)
	if s := b.State(key); s.State != StateHalfOpen {
		t.Fatalf("still half open: %+v", s)
	}
	if again := b.Allow(key, e); !again.Allowed || !again.Probe {
		t.Fatalf("another probe: %+v", again)
	}
}

// TestBreakerConcurrentProbe runs under -race: of many calls that arrive when the
// interval is over, exactly one is let through.
func TestBreakerConcurrentProbe(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1000, 0)}
	b := NewBreakers(clock.Now)
	e, key := upstreamPolicy(), "k"
	fail(t, b, key, e, 5)
	clock.Add(30 * time.Second)
	var allowed atomic.Int32
	var probe atomic.Value
	var wg sync.WaitGroup
	for range 64 {
		wg.Go(func() {
			if a := b.Allow(key, e); a.Allowed {
				allowed.Add(1)
				probe.Store(a)
			}
		})
	}
	wg.Wait()
	if allowed.Load() != 1 || !probe.Load().(Admission).Probe {
		t.Fatalf("%d calls let through in half open", allowed.Load())
	}
}

// TestBreakerConcurrentUse runs under -race: calls on several keys, with every
// outcome, while the clock moves. The state stays one of the three, and a
// breaker never lets two probes through at once.
func TestBreakerConcurrentUse(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1000, 0)}
	b := NewBreakers(clock.Now)
	var transitions atomic.Int64
	b.OnChange = func(string, string) { transitions.Add(1) }
	e := upstreamPolicy()
	e.BreakerFailures = 2
	outcomes := []string{OutcomeOK, OutcomeUnavailable, OutcomeServerError, OutcomeRateLimited, OutcomeClientDisconnected, OutcomeTransportError}
	var probes [3]atomic.Int32
	var wg sync.WaitGroup
	for worker := range 16 {
		wg.Go(func() {
			for i := range 400 {
				k := (worker + i) % 3
				key := string(rune('a' + k))
				a := b.Allow(key, e)
				if !a.Allowed {
					continue
				}
				if a.Probe {
					// No other probe can start before this one is recorded.
					if probes[k].Add(1) > 1 {
						t.Errorf("two probes on %s", key)
					}
					probes[k].Add(-1)
				}
				outcome := outcomes[(worker*7+i)%len(outcomes)]
				if i%3 == 0 {
					a = b.AcceptProbe(key, e, a, 200)
				}
				if i%11 == 0 {
					b.Release(key, a)
				} else {
					b.Record(key, e, a, outcome, 0)
				}
				if i%50 == 0 {
					clock.Add(time.Minute)
				}
			}
		})
	}
	wg.Wait()
	for _, key := range []string{"a", "b", "c"} {
		switch s := b.State(key); s.State {
		case StateClosed, StateOpen, StateHalfOpen:
		default:
			t.Fatalf("%s in state %q", key, s.State)
		}
	}
	if transitions.Load() == 0 {
		t.Fatal("no breaker changed state; the test does not exercise it")
	}
}

// TestBreakerAcceptProbe: the 2xx response head of a probe lets the others through.
// The backoff is only forgotten once an attempt has ended well.
func TestBreakerAcceptProbe(t *testing.T) {
	e, key := upstreamPolicy(), "k"
	for _, tc := range []struct {
		name     string
		then     func(t *testing.T, b *Breakers, probe Admission)
		state    string
		failures int
		next     time.Duration // how long the next opening lasts
	}{
		{"it ends well", func(_ *testing.T, b *Breakers, probe Admission) {
			b.Record(key, e, probe, OutcomeOK, 200)
		}, StateClosed, 0, 30 * time.Second},
		{"its caller leaves", func(_ *testing.T, b *Breakers, probe Admission) {
			b.Record(key, e, probe, OutcomeClientDisconnected, 200)
		}, StateClosed, 0, time.Minute},
		{"it breaks off", func(_ *testing.T, b *Breakers, probe Admission) {
			b.Record(key, e, probe, OutcomeStreamAborted, 200)
		}, StateOpen, 1, time.Minute},
		{"it breaks off after another attempt has ended well", func(_ *testing.T, b *Breakers, probe Admission) {
			b.Record(key, e, b.Allow(key, e), OutcomeOK, 200)
			b.Record(key, e, probe, OutcomeStreamAborted, 200)
		}, StateClosed, 1, 30 * time.Second},
		{"it breaks off after a session has opened", func(_ *testing.T, b *Breakers, probe Admission) {
			session := b.Allow(key, e)
			session.Session = true
			b.Record(key, e, session, OutcomeOK, 101)
			b.Record(key, e, probe, OutcomeStreamAborted, 200)
		}, StateOpen, 1, time.Minute},
		{"the others fail first", func(t *testing.T, b *Breakers, probe Admission) {
			fail(t, b, key, e, 5)
			b.Record(key, e, probe, OutcomeOK, 200) // too late to count
		}, StateOpen, 5, time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := &fakeClock{now: time.Unix(1000, 0)}
			b := NewBreakers(clock.Now)
			var changes []string
			b.OnTransition = func(state string) { changes = append(changes, state) }
			fail(t, b, key, e, 5)
			clock.Add(30 * time.Second)
			probe := b.AcceptProbe(key, e, b.Allow(key, e), 200)
			if got := strings.Join(changes, ","); got != "open,half_open,closed" {
				t.Fatalf("changes %s", got)
			}
			if a := b.Allow(key, e); !a.Allowed || a.Probe {
				t.Fatalf("the others wait for the end of the probe: %+v", a)
			}
			tc.then(t, b, probe)
			s := b.State(key)
			if s.State != tc.state || s.ConsecutiveFailures != tc.failures {
				t.Fatalf("state %+v", s)
			}
			if s.State == StateClosed {
				fail(t, b, key, e, 5-tc.failures)
			}
			if a := b.Allow(key, e); a.Allowed || a.RetryAfter != tc.next {
				t.Fatalf("next opening %+v, want %s", a, tc.next)
			}
		})
	}
}

// TestBreakerSessions: an opened session makes up for sessions that did not open, but
// not for calls that failed. As the probe it closes the breaker.
func TestBreakerSessions(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1000, 0)}
	b := NewBreakers(clock.Now)
	e, key := upstreamPolicy(), "k"
	attempt := func(session bool, outcome string) {
		a := b.Allow(key, e)
		a.Session = session
		b.Record(key, e, a, outcome, 0)
	}
	expect := func(when, state string, failures int) {
		t.Helper()
		if s := b.State(key); s.State != state || s.ConsecutiveFailures != failures {
			t.Errorf("%s: %s with %d failures, want %s with %d", when, s.State, s.ConsecutiveFailures, state, failures)
		}
	}
	for range 5 {
		attempt(true, OutcomeUnavailable)
		attempt(true, OutcomeOK)
	}
	expect("sessions that open in between", StateClosed, 0)
	attempt(false, OutcomeUnavailable)
	attempt(true, OutcomeConnectError)
	attempt(false, OutcomeUnavailable)
	attempt(true, OutcomeOK)
	attempt(true, OutcomeOK)
	expect("two failed calls and an opened session", StateClosed, 2)
	attempt(true, OutcomeConnectError)
	attempt(false, OutcomeOK)
	attempt(true, OutcomeOK)
	expect("a good call", StateClosed, 0)
	for range 2 {
		attempt(true, OutcomeConnectError)
		attempt(false, OutcomeUnavailable)
	}
	attempt(true, OutcomeConnectError)
	expect("five failures of both kinds", StateOpen, 5)
	clock.Add(30 * time.Second)
	b.AcceptProbe(key, e, b.Allow(key, e), 200)
	attempt(true, OutcomeOK)
	expect("the head of a probe and an opened session", StateClosed, 0)
	fail(t, b, key, e, 5)
	clock.Add(time.Minute)
	attempt(true, OutcomeOK)
	expect("the probe opens a session", StateClosed, 0)
	attempt(false, OutcomeUnavailable)
	attempt(true, OutcomeOK)
	expect("a failed call after it", StateClosed, 1)
}

func TestBreakerAcceptsOnlyTheProbeWithSuccess(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1000, 0)}
	b := NewBreakers(clock.Now)
	e, key := upstreamPolicy(), "k"
	fail(t, b, key, e, 5)
	clock.Add(30 * time.Second)
	earlier := b.Allow(key, e)
	b.Release(key, earlier)
	probe := b.Allow(key, e)
	for _, tc := range []struct {
		name, key string
		e         Effective
		a         Admission
		status    int
	}{
		{"a failure", key, e, probe, 503},
		{"a client error", key, e, probe, 400},
		{"a handshake", key, e, probe, 101},
		{"an earlier probe", key, e, earlier, 200},
		{"no probe", key, e, Admission{Allowed: true, gen: probe.gen}, 200},
		{"another backend", "other", e, probe, 200},
		{"no breaker", key, Effective{}, probe, 200},
	} {
		if got := b.AcceptProbe(tc.key, tc.e, tc.a, tc.status); got != tc.a || b.State(key).State != StateHalfOpen {
			t.Errorf("%s closed the breaker: %+v %+v", tc.name, got, b.State(key))
		}
	}
	accepted := b.AcceptProbe(key, e, probe, 200)
	if accepted == probe || b.State(key).State != StateClosed || b.AcceptProbe(key, e, accepted, 200) != accepted {
		t.Fatalf("the probe is accepted once: %+v %+v", accepted, b.State(key))
	}
}
