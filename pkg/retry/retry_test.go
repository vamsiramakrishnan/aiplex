package retry

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"
)

func fixed(r float64) func() float64 { return func() float64 { return r } }

func TestBackoffDelaySchedule(t *testing.T) {
	b := Backoff{Base: 100 * time.Millisecond, Max: time.Second, Jitter: NoJitter}
	want := []time.Duration{0, 100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond, 800 * time.Millisecond, time.Second, time.Second}
	for n, w := range want {
		if got := b.Delay(n); got != w {
			t.Fatalf("Delay(%d) = %v, want %v", n, got, w)
		}
	}
	if got := (Backoff{Base: 0, Max: time.Second}).Delay(3); got != 0 {
		t.Fatalf("zero base waited %v", got)
	}
}

func TestBackoffJitterBounds(t *testing.T) {
	d := 400 * time.Millisecond
	cases := []struct {
		jitter Jitter
		r      float64
		want   time.Duration
	}{
		{FullJitter, 0, 0},
		{FullJitter, 0.5, d / 2},
		{EqualJitter, 0, d / 2},
		{EqualJitter, 0.5, 3 * d / 4},
		{NoJitter, 0.9, d},
	}
	for _, tc := range cases {
		b := Backoff{Base: d, Max: d, Jitter: tc.jitter, Rand: fixed(tc.r)}
		if got := b.Delay(1); got != tc.want {
			t.Fatalf("jitter %d r=%v: got %v, want %v", tc.jitter, tc.r, got, tc.want)
		}
	}
	// A near-1 random never reaches the un-jittered delay.
	for _, j := range []Jitter{FullJitter, EqualJitter} {
		if got := (Backoff{Base: d, Max: d, Jitter: j, Rand: fixed(0.9999999)}).Delay(1); got >= d {
			t.Fatalf("jitter %d reached %v", j, got)
		}
	}
	// A broken random source never lengthens the wait.
	for _, r := range []float64{-1, 1, 2, math.NaN(), math.Inf(1)} {
		if got := (Backoff{Base: d, Max: d, Rand: fixed(r)}).Delay(1); got != 0 {
			t.Fatalf("full jitter with r=%v waited %v", r, got)
		}
	}
}

func TestBackoffDefaultRandomStaysInRange(t *testing.T) {
	b := Backoff{Base: time.Millisecond, Max: 8 * time.Millisecond}
	for n := 1; n < 200; n++ {
		if got := b.Delay(n); got < 0 || got >= 8*time.Millisecond {
			t.Fatalf("Delay(%d) = %v outside [0, 8ms)", n, got)
		}
	}
}

func TestBackoffDoesNotOverflow(t *testing.T) {
	uncapped := Backoff{Base: time.Hour, Jitter: NoJitter}
	for _, n := range []int{63, 64, 1000, math.MaxInt32} {
		if got := uncapped.Delay(n); got <= 0 {
			t.Fatalf("Delay(%d) overflowed to %v", n, got)
		}
	}
	full := Backoff{Base: time.Hour, Rand: fixed(0.5)}
	if got := full.Delay(1000); got <= 0 {
		t.Fatalf("full jitter overflowed to %v", got)
	}
	if got := (Backoff{Base: time.Hour, Rand: fixed(0)}).Delay(5000); got != 0 {
		t.Fatalf("zero random on an infinite schedule waited %v", got)
	}
	if got := (Backoff{Base: time.Hour, Jitter: EqualJitter, Rand: fixed(0.9999999)}).Delay(5000); got <= 0 {
		t.Fatalf("equal jitter overflowed to %v", got)
	}
}

// fakeClock advances on Sleep so retry loops run without waiting.
type fakeClock struct {
	now    time.Time
	sleeps []time.Duration
	cancel context.CancelFunc
}

func (c *fakeClock) Now() time.Time { return c.now }

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	c.sleeps = append(c.sleeps, d)
	if c.cancel != nil {
		c.cancel()
		return context.Canceled
	}
	c.now = c.now.Add(d)
	return ctx.Err()
}

var errFlaky = errors.New("flaky")

func TestDoRetriesUntilSuccess(t *testing.T) {
	clock := &fakeClock{now: time.Unix(0, 0)}
	calls := 0
	err := Do(context.Background(), Policy{
		Backoff:     Backoff{Base: 10 * time.Millisecond, Max: time.Second, Jitter: NoJitter},
		MaxAttempts: 5,
		Clock:       clock,
	}, func(_ context.Context, attempt int) error {
		calls++
		if attempt != calls {
			t.Fatalf("attempt %d on call %d", attempt, calls)
		}
		if attempt < 3 {
			return errFlaky
		}
		return nil
	})
	if err != nil || calls != 3 {
		t.Fatalf("err=%v calls=%d", err, calls)
	}
	if want := []time.Duration{10 * time.Millisecond, 20 * time.Millisecond}; !equalDurations(clock.sleeps, want) {
		t.Fatalf("sleeps %v, want %v", clock.sleeps, want)
	}
}

func TestDoStopsAtMaxAttemptsWithLastError(t *testing.T) {
	clock := &fakeClock{now: time.Unix(0, 0)}
	calls := 0
	err := Do(context.Background(), Policy{MaxAttempts: 3, Clock: clock}, func(context.Context, int) error {
		calls++
		return errors.New("attempt " + string(rune('0'+calls)))
	})
	if calls != 3 || err == nil || err.Error() != "attempt 3" {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
	if len(clock.sleeps) != 2 {
		t.Fatalf("slept %d times", len(clock.sleeps))
	}
}

func TestDoSingleAttemptByDefault(t *testing.T) {
	calls := 0
	err := Do(context.Background(), Policy{Clock: &fakeClock{}}, func(context.Context, int) error {
		calls++
		return errFlaky
	})
	if calls != 1 || !errors.Is(err, errFlaky) {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}

func TestDoPermanentStopsAndUnwraps(t *testing.T) {
	calls := 0
	err := Do(context.Background(), Policy{MaxAttempts: 5, Clock: &fakeClock{}}, func(context.Context, int) error {
		calls++
		return Permanent(errFlaky)
	})
	if calls != 1 || err != errFlaky {
		t.Fatalf("calls=%d err=%#v", calls, err)
	}
	if Permanent(nil) != nil || After(nil, time.Second) != nil {
		t.Fatal("nil errors must stay nil")
	}
}

func TestDoHonoursHintAndElapsedBudget(t *testing.T) {
	clock := &fakeClock{now: time.Unix(0, 0)}
	calls := 0
	err := Do(context.Background(), Policy{
		Backoff:     Backoff{Base: 10 * time.Millisecond, Jitter: NoJitter},
		MaxAttempts: 10,
		MaxElapsed:  5 * time.Second,
		Clock:       clock,
	}, func(context.Context, int) error {
		calls++
		return After(errFlaky, 2*time.Second)
	})
	// Waits of 2s and 2s fit in 5s; a third would end at 6s.
	if calls != 3 || err != errFlaky {
		t.Fatalf("calls=%d err=%#v", calls, err)
	}
	if want := []time.Duration{2 * time.Second, 2 * time.Second}; !equalDurations(clock.sleeps, want) {
		t.Fatalf("sleeps %v, want %v", clock.sleeps, want)
	}
}

func TestDoStopsWhenContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	clock := &fakeClock{now: time.Unix(0, 0), cancel: cancel}
	calls := 0
	err := Do(ctx, Policy{MaxAttempts: 5, Backoff: Backoff{Base: time.Second}, Clock: clock}, func(context.Context, int) error {
		calls++
		return errFlaky
	})
	if calls != 1 || err != errFlaky {
		t.Fatalf("calls=%d err=%v", calls, err)
	}

	ctx2, cancel2 := context.WithCancel(context.Background())
	calls = 0
	err = Do(ctx2, Policy{MaxAttempts: 5, Clock: &fakeClock{}}, func(context.Context, int) error {
		calls++
		cancel2()
		return errFlaky
	})
	if calls != 1 || err != errFlaky {
		t.Fatalf("cancelled during attempt: calls=%d err=%v", calls, err)
	}
}

func TestSleepReportsEndedContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Sleep(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("Sleep = %v", err)
	}
	if err := Sleep(ctx, 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("zero Sleep = %v", err)
	}
	if err := Sleep(context.Background(), 0); err != nil {
		t.Fatalf("zero Sleep = %v", err)
	}
	if err := Sleep(context.Background(), time.Nanosecond); err != nil {
		t.Fatalf("short Sleep = %v", err)
	}
}

func equalDurations(a, b []time.Duration) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	day := DefaultMaxRetryAfter
	cases := []struct {
		in         string
		max        time.Duration
		want       time.Duration
		ok, capped bool
	}{
		{in: "", ok: false},
		{in: "   ", ok: false},
		{in: "soon", ok: false},
		{in: "-5", ok: false},
		{in: "-Inf", ok: false},
		{in: "NaN", ok: false},
		{in: "0", want: 0, ok: true},
		{in: " 12 ", want: 12 * time.Second, ok: true},
		{in: "1.5", want: 1500 * time.Millisecond, ok: true},
		{in: "86400", want: day, ok: true},
		{in: "86401", want: day, ok: true, capped: true},
		{in: "+Inf", want: day, ok: true, capped: true},
		{in: strings.Repeat("9", 320), want: day, ok: true, capped: true},
		{in: "61", max: time.Minute, want: time.Minute, ok: true, capped: true},
		{in: "1.2", max: 1500 * time.Millisecond, want: 1200 * time.Millisecond, ok: true},
		{in: now.Add(45 * time.Second).Format(http.TimeFormat), want: 45 * time.Second, ok: true},
		{in: now.Add(-time.Hour).Format(http.TimeFormat), want: 0, ok: true},
		{in: now.Add(48 * time.Hour).Format(http.TimeFormat), want: day, ok: true, capped: true},
	}
	for _, tc := range cases {
		d, ok, capped := ParseRetryAfter(tc.in, now, tc.max)
		if d != tc.want || ok != tc.ok || capped != tc.capped {
			t.Errorf("ParseRetryAfter(%q, max=%v) = (%v, %v, %v), want (%v, %v, %v)", tc.in, tc.max, d, ok, capped, tc.want, tc.ok, tc.capped)
		}
	}
}

func TestFromHeaderPrefersUsableMillis(t *testing.T) {
	now := time.Unix(0, 0)
	h := http.Header{}
	h.Set("Retry-After-Ms", "250")
	h.Set("Retry-After", "9")
	if d, ok, _ := FromHeader(h, now, 0); !ok || d != 250*time.Millisecond {
		t.Fatalf("got %v %v", d, ok)
	}
	h.Set("Retry-After-Ms", "bogus")
	if d, ok, _ := FromHeader(h, now, 0); !ok || d != 9*time.Second {
		t.Fatalf("fallback got %v %v", d, ok)
	}
	if _, ok, _ := FromHeader(nil, now, 0); ok {
		t.Fatal("nil header has a hint")
	}
	if _, ok, _ := ParseRetryAfterMillis(now.Format(http.TimeFormat), 0); ok {
		t.Fatal("Retry-After-Ms accepted an HTTP-date")
	}
}

func TestFormatRetryAfter(t *testing.T) {
	cases := map[time.Duration]string{
		-time.Second:            "",
		0:                       "",
		time.Nanosecond:         "1",
		time.Second:             "1",
		1500 * time.Millisecond: "2",
		90 * time.Second:        "90",
	}
	for d, want := range cases {
		if got := FormatRetryAfter(d); got != want {
			t.Errorf("FormatRetryAfter(%v) = %q, want %q", d, got, want)
		}
	}
}

func FuzzParseRetryAfter(f *testing.F) {
	for _, s := range []string{"", "0", "45", "1.5", "-1", "+Inf", "NaN", "1e999", "soon", "Tue, 08 Dec 2026 12:01:00 GMT", "Wed, 01 Jan 2999 00:00:00 GMT"} {
		f.Add(s, int64(0))
	}
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	f.Fuzz(func(t *testing.T, raw string, maxNS int64) {
		if len(raw) > 4096 {
			return
		}
		limit := time.Duration(maxNS)
		effective := maxOrDefault(limit)
		for _, parse := range []func() (time.Duration, bool, bool){
			func() (time.Duration, bool, bool) { return ParseRetryAfter(raw, now, limit) },
			func() (time.Duration, bool, bool) { return ParseRetryAfterMillis(raw, limit) },
		} {
			d, ok, capped := parse()
			if !ok && (d != 0 || capped) {
				t.Fatalf("%q: invalid value returned (%v, false, %v)", raw, d, capped)
			}
			if d < 0 || d > effective {
				t.Fatalf("%q: %v outside [0, %v]", raw, d, effective)
			}
			if capped && d != effective {
				t.Fatalf("%q: capped at %v, not %v", raw, d, effective)
			}
		}
	})
}
