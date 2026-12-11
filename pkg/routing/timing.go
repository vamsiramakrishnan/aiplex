package routing

import (
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Backoff is the wait before retry number n (n >= 1 is the second attempt
// on a backend): exponential from base, capped at max, with equal jitter
// (half fixed, half uniformly random). random returns a value in [0, 1).
func Backoff(n int, base, max time.Duration, random func() float64) time.Duration {
	if n < 1 || base <= 0 {
		return 0
	}
	d := float64(base) * math.Pow(2, float64(n-1))
	if d > float64(max) {
		d = float64(max)
	}
	r := 0.0
	if random != nil {
		r = random()
		if r < 0 || r >= 1 {
			r = 0
		}
	}
	return time.Duration(d/2 + r*d/2)
}

// MaxRetryAfterHint is the upper bound applied by RetryAfter to any parsed
// provider backoff hint (Retry-After-Ms, Retry-After seconds, or HTTP-date).
// Hints above this bound are returned capped at MaxRetryAfterHint with
// ok=true and capped=true so callers like Wait still treat them as "do not
// retry here" rather than falling back to normal backoff.
const MaxRetryAfterHint = 24 * time.Hour

// RetryAfter reads a provider's backoff hint: Retry-After-Ms (milliseconds,
// sent by some OpenAI-compatible providers) or Retry-After (delay seconds or
// an HTTP date). ok is false when there is no usable hint (absent, negative,
// NaN, or unparseable). A parsed hint above MaxRetryAfterHint returns
// (MaxRetryAfterHint, true, true) so callers can distinguish "above the bound"
// from "absent". A hint is never negative.
func RetryAfter(h http.Header, now time.Time) (d time.Duration, ok bool, capped bool) {
	if h == nil {
		return 0, false, false
	}
	if v := strings.TrimSpace(h.Get("Retry-After-Ms")); v != "" {
		if d, ok, capped := numericRetryAfter(v, time.Millisecond); ok {
			return d, true, capped
		}
	}
	v := strings.TrimSpace(h.Get("Retry-After"))
	if v == "" {
		return 0, false, false
	}
	if d, ok, capped := numericRetryAfter(v, time.Second); ok {
		return d, true, capped
	}
	if t, err := http.ParseTime(v); err == nil {
		d := t.Sub(now)
		if d < 0 {
			d = 0
		}
		if d > MaxRetryAfterHint {
			return MaxRetryAfterHint, true, true
		}
		return d, true, false
	}
	return 0, false, false
}

func numericRetryAfter(v string, unit time.Duration) (time.Duration, bool, bool) {
	n, err := strconv.ParseFloat(v, 64)
	// ParseFloat returns +Inf AND ErrRange for a positive overflow.
	// Treat it as a long hint, never as permission to retry immediately.
	if math.IsInf(n, 1) {
		return MaxRetryAfterHint, true, true
	}
	if err != nil || math.IsNaN(n) || n < 0 {
		return 0, false, false
	}
	if n > float64(MaxRetryAfterHint/unit) {
		return MaxRetryAfterHint, true, true
	}
	return time.Duration(math.Ceil(n * float64(unit))), true, false
}

// Wait decides the wait before retrying on the same backend. It honours the
// provider's hint: a hint above maxRetryAfter is not shortened, it means
// "do not retry here" (ok false), as does a wait that would not leave the
// retry inside the remaining budget.
func Wait(backoff, hint time.Duration, hinted bool, maxRetryAfter, remaining time.Duration) (time.Duration, bool) {
	wait := backoff
	if hinted {
		if hint > maxRetryAfter {
			return 0, false
		}
		if hint > wait {
			wait = hint
		}
	}
	if wait >= remaining {
		return 0, false
	}
	return wait, true
}
