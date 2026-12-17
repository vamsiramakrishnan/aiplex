package sqlstore

import (
	"context"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/semaphore"

	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/retry"
)

// Concurrent SERIALIZABLE snapshots of a shared budget can all do the work
// but only one can commit. Queue overlapping local admissions before taking a
// connection or snapshot. PostgreSQL still arbitrates across pools and replicas.
type quotaAdmissions struct {
	mu   sync.Mutex
	busy map[budgetCoordinate]*budgetSlot
}

type budgetCoordinate struct{ tenant, key string }

type budgetSlot struct {
	permit *semaphore.Weighted
	refs   int // holders and waiters, protected by quotaAdmissions.mu
}

func (a *quotaAdapter) UpdateAdmission(ctx context.Context, tenant string, keys []string, fn func(quotaplex.Tx) error) error {
	if a.s.dialect != DialectPostgres || len(keys) == 0 {
		return a.Update(ctx, tenant, fn)
	}
	release, err := a.s.admissions.acquire(ctx, tenant, keys)
	if err != nil {
		return err
	}
	if release != nil {
		defer release()
	}
	return a.Update(ctx, tenant, fn)
}

// acquire returns (nil, nil) when multi-key contention should be resolved
// directly by PostgreSQL. Cancellation always aborts the caller's update.
func (q *quotaAdmissions) acquire(ctx context.Context, tenant string, keys []string) (func(), error) {
	// Engine passes a private copy. Duplicate coordinates must never self-block.
	slices.Sort(keys)
	keys = slices.Compact(keys)
	slots := make([]*budgetSlot, len(keys))
	q.mu.Lock()
	if q.busy == nil {
		q.busy = make(map[budgetCoordinate]*budgetSlot)
	}
	for i, key := range keys {
		id := budgetCoordinate{tenant, key}
		slot := q.busy[id]
		if slot == nil {
			slot = &budgetSlot{permit: semaphore.NewWeighted(1)}
			q.busy[id] = slot
		}
		slot.refs++
		slots[i] = slot
	}
	q.mu.Unlock()
	unref := func() {
		q.mu.Lock()
		for i, slot := range slots {
			slot.refs--
			if slot.refs == 0 {
				delete(q.busy, budgetCoordinate{tenant, keys[i]})
			}
		}
		q.mu.Unlock()
	}
	if claimed, err := claimBudgetSlots(ctx, slots); !claimed {
		unref()
		return nil, err
	}
	return func() {
		for _, slot := range slots {
			slot.permit.Release(1)
		}
		unref()
	}, nil
}

const maxBudgetWakeups = 8

// Queue on just the contended key, never while holding other permits. A release
// wakes one waiter, outside the map mutex. Try the remaining keys in stable order.
func claimBudgetSlots(ctx context.Context, slots []*budgetSlot) (bool, error) {
	if len(slots) == 1 {
		err := slots[0].permit.Acquire(ctx, 1)
		return err == nil, err
	}
	var held *budgetSlot
	for wakeups := 0; ; wakeups++ {
		if err := ctx.Err(); err != nil {
			if held != nil {
				held.permit.Release(1)
			}
			return false, err
		}
		blocked := -1
		for i, slot := range slots {
			if slot != held && !slot.permit.TryAcquire(1) {
				blocked = i
				break
			}
		}
		if blocked < 0 {
			return true, nil
		}
		for _, slot := range slots[:blocked] {
			if slot != held {
				slot.permit.Release(1)
			}
		}
		if held != nil {
			held.permit.Release(1)
		}
		// Alternating hot keys can keep invalidating this local optimization.
		// Fall back to the same SERIALIZABLE transaction with no permits held.
		if wakeups >= maxBudgetWakeups {
			return false, ctx.Err()
		}
		held = slots[blocked]
		if err := held.permit.Acquire(ctx, 1); err != nil {
			return false, err
		}
	}
}

// quotaRetryBackoff is full jitter over a window that doubles from 2ms to
// 32ms: the mean wait per attempt (1, 2, 4, 8, 16ms) is the same as the
// earlier [w/2, 3w/2) schedule, with a wider spread.
var quotaRetryBackoff = retry.Backoff{Base: 2 * time.Millisecond, Max: 32 * time.Millisecond}

// Other processes can still commit a competing update. Jitter retries only
// after rollback releases the connection. Never retry ambiguous commits.
func waitQuotaRetry(ctx context.Context, attempt int) error {
	return retry.Sleep(ctx, quotaRetryBackoff.Delay(attempt))
}
