package accounting

import (
	"context"
	"errors"
	"maps"
	"sync"

	"github.com/rs/zerolog/log"

	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

// Unreported remembers how calls ended while the quota store did not take it, for
// example because the database was failing over. Only this process knows these
// facts. If nobody repeated them, the usage would be lost and the calls would hold
// their budget until recovery gives them up.
//
// The zero value is ready for use. A nil *Unreported remembers nothing.
type Unreported struct {
	mu    sync.Mutex
	calls map[attemptKey]report
}

type attemptKey struct{ tenant, attempt string }

// report tells the store how one call ended. The engine recognizes a report that it
// has already taken, so one can also be repeated if only its answer got lost.
type report func(context.Context) error

// maxUnreported bounds the memory. While the store is away no calls are admitted, so
// there are usually no more reports than there were open calls.
const maxUnreported = 10_000

// note remembers a report that the store did not take, and forgets one that it
// answered.
func (u *Unreported) note(key attemptKey, r report, err error) {
	if u == nil {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if err == nil || refused(err) {
		delete(u.calls, key)
		return
	}
	if _, known := u.calls[key]; !known && len(u.calls) >= maxUnreported {
		log.Error().Str("tenant", key.tenant).Str("attempt_id", key.attempt).Msg("too many calls wait for the quota store; what this one used is lost")
		return
	}
	if u.calls == nil {
		u.calls = map[attemptKey]report{}
	}
	u.calls[key] = r
}

// refused tells whether the store has answered: the call ended in another way, or
// there is no such call. It would say the same again.
func refused(err error) bool {
	return errors.Is(err, quotaplex.ErrConflict) || errors.Is(err, quotaplex.ErrInvalidTransition) || errors.Is(err, quotaplex.ErrNotFound)
}

// Retry repeats the reports until the store fails to take one, and returns how many
// it took. The next try begins with another report, so one that can never be stored
// does not hold up the others.
func (u *Unreported) Retry(ctx context.Context) (taken int, err error) {
	if u == nil {
		return 0, nil
	}
	u.mu.Lock()
	calls := maps.Clone(u.calls)
	u.mu.Unlock()
	for key, r := range calls { // in no fixed order
		if err := ctx.Err(); err != nil {
			return taken, err
		}
		bounded, cancel := context.WithTimeout(ctx, durableTimeout)
		err := r(bounded)
		cancel()
		u.note(key, r, err)
		switch {
		case err == nil:
			taken++
		case refused(err):
			log.Warn().Err(err).Str("tenant", key.tenant).Str("attempt_id", key.attempt).Msg("the quota store refused a late report about a call")
		default:
			return taken, err
		}
	}
	return taken, nil
}

// Len returns how many calls wait to be reported.
func (u *Unreported) Len() int {
	if u == nil {
		return 0
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.calls)
}
