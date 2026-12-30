package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
	"golang.org/x/time/rate"
)

// SharedBreakerStore holds, for all replicas, the time until which an open
// breaker stays open. key is 64 hexadecimal characters. OpenUntil returns the
// zero time and no error for a key with no open breaker.
type SharedBreakerStore interface {
	OpenUntil(ctx context.Context, key string) (time.Time, error)
	SetOpen(ctx context.Context, key string, until time.Time) error
	Clear(ctx context.Context, key string) error
}

// sharedBreakers bounds access to a SharedBreakerStore the way the shared rate
// limit bounds its counter: a call waits at most sharedCountTimeout, and after a
// failure the replica leaves the store alone for sharedCountPause. Callers keep
// using their local breakers, so a failure only means nothing is learned from,
// or told to, the other replicas. A nil *sharedBreakers does nothing.
type sharedBreakers struct {
	store SharedBreakerStore
	now   func() time.Time

	paused atomic.Pointer[sharedPause] // set while the store fails
	warn   rate.Sometimes
}

func newSharedBreakers(store SharedBreakerStore, now func() time.Time) *sharedBreakers {
	return &sharedBreakers{store: store, now: now, warn: rate.Sometimes{Interval: time.Minute}}
}

// openUntil returns the zero time when no replica has the breaker open, and
// also when the store cannot say.
func (s *sharedBreakers) openUntil(ctx context.Context, key string) time.Time {
	var until time.Time
	ok := s.call(ctx, key, func(ctx context.Context, hashed string) (err error) {
		until, err = s.store.OpenUntil(ctx, hashed)
		return err
	})
	if !ok {
		return time.Time{}
	}
	return until
}

func (s *sharedBreakers) setOpen(key string, until time.Time) {
	s.call(context.Background(), key, func(ctx context.Context, hashed string) error {
		return s.store.SetOpen(ctx, hashed, until)
	})
}

func (s *sharedBreakers) clear(key string) {
	s.call(context.Background(), key, func(ctx context.Context, hashed string) error {
		return s.store.Clear(ctx, hashed)
	})
}

// publish tells the other replicas that a local breaker opened or closed. A
// half-open breaker is this replica's own probe and is not shared.
func (s *sharedBreakers) publish(breakers *routing.Breakers, key, state string) {
	if s == nil {
		return
	}
	switch state {
	case routing.StateOpen:
		if current := breakers.State(key); current.RetryAt != nil {
			s.setOpen(key, *current.RetryAt)
		}
	case routing.StateClosed:
		s.clear(key)
	}
}

// call runs one bounded store operation on the hash of key, so that no tenant or
// model name reaches the store. It reports whether the operation succeeded.
func (s *sharedBreakers) call(parent context.Context, key string, op func(context.Context, string) error) bool {
	if s == nil {
		return false
	}
	now := s.now()
	paused := s.paused.Load()
	if paused != nil {
		next := &sharedPause{until: now.Add(sharedCountPause), reason: paused.reason}
		if now.Before(paused.until) || !s.paused.CompareAndSwap(paused, next) {
			telemetry.Metrics().RecordBreakerSharedFallback(parent, paused.reason)
			return false
		}
	}
	// Without the client's cancellation: hanging up must neither cost a pooled
	// connection nor pass for a failing database.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), sharedCountTimeout)
	defer cancel()
	sum := sha256.Sum256([]byte(key))
	if err := op(ctx, hex.EncodeToString(sum[:])); err != nil {
		reason := telemetry.RateLimitStoreError
		if ctx.Err() != nil {
			reason = telemetry.RateLimitTimeout
		}
		s.paused.Store(&sharedPause{until: now.Add(sharedCountPause), reason: reason})
		telemetry.Metrics().RecordBreakerSharedFallback(parent, reason)
		s.warn.Do(func() {
			log.Warn().Err(err).Str("reason", reason).
				Msg("shared circuit breaker state unavailable: this replica uses its own")
		})
		return false
	}
	if paused != nil {
		s.paused.Store(nil)
	}
	return true
}
