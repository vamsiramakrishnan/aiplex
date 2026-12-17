package retry

import (
	"context"
	"errors"
	"time"
)

// Policy bounds a retry loop.
type Policy struct {
	// Backoff is the wait schedule between attempts.
	Backoff Backoff
	// MaxAttempts is the total number of attempts, the first included.
	// Values below 1 mean a single attempt: retrying is opt-in.
	MaxAttempts int
	// MaxElapsed stops the loop before a wait that would end later than
	// MaxElapsed after the first attempt started. 0 means no time budget.
	MaxElapsed time.Duration
	// Clock is the time source; nil uses the real clock.
	Clock Clock
}

type permanentError struct{ err error }

func (e *permanentError) Error() string { return e.err.Error() }
func (e *permanentError) Unwrap() error { return e.err }

// Permanent marks err as not retryable: Do returns it (unwrapped) at once.
// Permanent(nil) is nil.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return &permanentError{err: err}
}

type hintedError struct {
	err   error
	after time.Duration
}

func (e *hintedError) Error() string { return e.err.Error() }
func (e *hintedError) Unwrap() error { return e.err }

// After marks err as retryable no sooner than d, for example from an
// upstream Retry-After. The next wait is the larger of d and the backoff.
// After(nil, d) is nil.
func After(err error, d time.Duration) error {
	if err == nil {
		return nil
	}
	return &hintedError{err: err, after: d}
}

// Do calls op until it succeeds, returns a Permanent error, the attempts or
// the time budget run out, or ctx ends. op is always called at least once and
// receives the attempt number, starting at 1.
//
// Do returns nil on success, otherwise the last error op returned with the
// Permanent and After markers removed. It never replaces that error with
// ctx.Err(): op sees the same ctx and reports cancellation itself, and callers
// that need to tell the two apart can check ctx.Err().
func Do(ctx context.Context, p Policy, op func(ctx context.Context, attempt int) error) error {
	clock := p.Clock
	if clock == nil {
		clock = realClock{}
	}
	attempts := max(p.MaxAttempts, 1)
	start := clock.Now()
	var last error
	for attempt := 1; ; attempt++ {
		err := op(ctx, attempt)
		if err == nil {
			return nil
		}
		var permanent *permanentError
		if errors.As(err, &permanent) {
			return permanent.err
		}
		wait := p.Backoff.Delay(attempt)
		var hinted *hintedError
		if errors.As(err, &hinted) {
			wait = max(wait, hinted.after)
			err = hinted.err
		}
		last = err
		if attempt >= attempts || ctx.Err() != nil {
			return last
		}
		if p.MaxElapsed > 0 && clock.Now().Add(wait).Sub(start) > p.MaxElapsed {
			return last
		}
		if clock.Sleep(ctx, wait) != nil {
			return last
		}
	}
}
