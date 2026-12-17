// Package retry holds the repository's one implementation of retry timing:
// exponential backoff with jitter, a bounded retry loop that honours a
// context, and the Retry-After parser and formatter.
//
// The package has no global state. Randomness and time are injectable so
// callers can test retry schedules deterministically.
package retry

import (
	"context"
	"math"
	"math/rand/v2"
	"time"
)

// Jitter selects how a backoff delay is randomised.
type Jitter uint8

const (
	// FullJitter waits a uniformly random duration in [0, d). It spreads
	// competing retries the most and is the default.
	FullJitter Jitter = iota
	// EqualJitter waits d/2 plus a uniformly random duration in [0, d/2).
	EqualJitter
	// NoJitter waits exactly d. Use it for schedules that must be
	// reproducible, such as a persisted next-attempt time.
	NoJitter
)

// Backoff is an exponential schedule: the wait before retry n (n >= 1) is
// Base * 2^(n-1), capped at Max, then randomised by Jitter.
type Backoff struct {
	// Base is the un-jittered wait before the first retry. A Base <= 0 means
	// no wait.
	Base time.Duration
	// Max caps the un-jittered wait. Max <= 0 means no cap beyond the largest
	// representable duration.
	Max time.Duration
	// Jitter selects the randomisation. The zero value is FullJitter.
	Jitter Jitter
	// Rand returns a value in [0, 1). nil uses math/rand/v2. A value outside
	// [0, 1) or NaN is treated as 0, so a broken source never lengthens a wait
	// beyond the schedule.
	Rand func() float64
}

// Delay returns the wait before retry n, where n = 1 is the wait between the
// first and the second attempt. n < 1 returns 0.
func (b Backoff) Delay(n int) time.Duration {
	if n < 1 || b.Base <= 0 {
		return 0
	}
	// Float arithmetic keeps large n from overflowing; math.Pow returns +Inf
	// rather than wrapping, and the caps below bring it back into range.
	d := float64(b.Base) * math.Pow(2, float64(n-1))
	if b.Max > 0 && d > float64(b.Max) {
		d = float64(b.Max)
	}
	if d > math.MaxInt64 {
		d = math.MaxInt64 // also turns +Inf finite, so jitter never yields NaN
	}
	switch b.Jitter {
	case NoJitter:
		return clampDuration(d)
	case EqualJitter:
		return clampDuration(d/2 + b.random()*d/2)
	default:
		return clampDuration(b.random() * d)
	}
}

func (b Backoff) random() float64 {
	r := 0.0
	if b.Rand != nil {
		r = b.Rand()
	} else {
		r = rand.Float64()
	}
	if !(r >= 0 && r < 1) {
		return 0
	}
	return r
}

func clampDuration(d float64) time.Duration {
	if d >= math.MaxInt64 { // float64(math.MaxInt64) is 2^63, one past the range
		return math.MaxInt64
	}
	if d <= 0 {
		return 0
	}
	return time.Duration(d)
}

// Clock is the time source of a retry loop. Tests inject a fake clock that
// advances on Sleep instead of waiting.
type Clock interface {
	Now() time.Time
	// Sleep waits for d or until ctx ends, returning ctx.Err() in that case.
	Sleep(ctx context.Context, d time.Duration) error
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

func (realClock) Sleep(ctx context.Context, d time.Duration) error { return Sleep(ctx, d) }

// Sleep waits for d or until ctx ends. It returns ctx.Err() when the context
// ended first and nil otherwise. A non-positive d still reports a context
// that has already ended.
func Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
