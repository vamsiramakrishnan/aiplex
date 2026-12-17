package routing

import (
	"net/http"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/retry"
)

// Backoff is the wait before retry number n (n >= 1 is the second attempt
// on a backend): exponential from base, capped at max, with equal jitter
// (half fixed, half uniformly random). random returns a value in [0, 1).
func Backoff(n int, base, max time.Duration, random func() float64) time.Duration {
	if max <= 0 {
		// The shared schedule reads max <= 0 as "uncapped"; here it has always
		// meant a zero cap.
		return 0
	}
	if random == nil {
		random = func() float64 { return 0 }
	}
	return retry.Backoff{Base: base, Max: max, Jitter: retry.EqualJitter, Rand: random}.Delay(n)
}

// MaxRetryAfterHint is the upper bound applied by RetryAfter to any parsed
// provider backoff hint (Retry-After-Ms, Retry-After seconds, or HTTP-date).
// Hints above this bound are returned capped at MaxRetryAfterHint with
// ok=true and capped=true so callers like Wait still treat them as "do not
// retry here" rather than falling back to normal backoff.
const MaxRetryAfterHint = retry.DefaultMaxRetryAfter

// RetryAfter reads a provider's backoff hint: Retry-After-Ms (milliseconds,
// sent by some OpenAI-compatible providers) or Retry-After (delay seconds or
// an HTTP date). ok is false when there is no usable hint (absent, negative,
// NaN, or unparseable). A parsed hint above MaxRetryAfterHint returns
// (MaxRetryAfterHint, true, true) so callers can distinguish "above the bound"
// from "absent". A hint is never negative. It is retry.FromHeader with the
// routing bound.
func RetryAfter(h http.Header, now time.Time) (d time.Duration, ok bool, capped bool) {
	return retry.FromHeader(h, now, MaxRetryAfterHint)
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
