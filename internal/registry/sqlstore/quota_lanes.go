package sqlstore

import (
	"context"
	"fmt"
	"runtime/debug"
	"sync"
	"sync/atomic"

	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

// quotaLanes combines transitions that change shared counters. A counter stays
// locked until the transaction that changed it is durable, so a tenant-wide
// budget admits at most one transaction per commit, however many connections
// there are. Each replica therefore has one such transaction in flight per
// tenant, and everything that arrives meanwhile shares the next one. A quiet
// tenant commits single transitions without delay; a busy one spreads the cost
// of a commit over all transitions that would have waited for it.
type quotaLanes struct {
	mu sync.Mutex
	// waiting has an entry for every tenant whose lane is running, even when
	// nobody waits behind the current batch.
	waiting map[string][]*quotaTransition
}

// maxQuotaBatch bounds how long the last member of a batch waits for the
// callbacks before it.
const maxQuotaBatch = 64

func (l *quotaLanes) join(tenant string, t *quotaTransition, commit func([]*quotaTransition)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	queue, running := l.waiting[tenant]
	if l.waiting == nil {
		l.waiting = make(map[string][]*quotaTransition)
	}
	l.waiting[tenant] = append(queue, t)
	if !running {
		go l.run(tenant, commit)
	}
}

func (l *quotaLanes) run(tenant string, commit func([]*quotaTransition)) {
	for {
		batch, more := l.next(tenant)
		if !more {
			return
		}
		if len(batch) > 0 {
			commit(batch)
		}
	}
}

// next takes the transitions of the next batch. It reports false, and ends the
// lane, when nobody is waiting.
func (l *quotaLanes) next(tenant string) (batch []*quotaTransition, more bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	queue := l.waiting[tenant]
	if len(queue) == 0 {
		delete(l.waiting, tenant)
		return nil, false
	}
	taken := 0
	for _, t := range queue {
		if len(batch) == maxQuotaBatch {
			break
		}
		taken++
		if t.state.CompareAndSwap(transitionWaiting, transitionRunning) {
			batch = append(batch, t)
		}
	}
	l.waiting[tenant] = queue[taken:]
	return batch, true
}

const (
	transitionWaiting = iota
	transitionRunning
	transitionWithdrawn
)

// quotaTransition is one keyed update on its way through a transaction.
type quotaTransition struct {
	ctx       context.Context
	footprint quotaplex.Footprint
	fn        func(quotaplex.Tx) error

	state atomic.Int32
	done  chan struct{}
	err   error
}

func newQuotaTransition(ctx context.Context, footprint quotaplex.Footprint, fn func(quotaplex.Tx) error) *quotaTransition {
	return &quotaTransition{ctx: ctx, footprint: footprint, fn: fn, done: make(chan struct{})}
}

// run executes the callback against the transaction's rows. Its changes reach
// them only if it succeeds.
func (t *quotaTransition) run(tenant string, rows *quotaRows) {
	view := newQuotaTx(t.ctx, tenant, rows)
	view.keysOnly = true
	t.err = view.run(func(tx quotaplex.Tx) (err error) {
		defer func() {
			if value := recover(); value != nil {
				err = &transitionPanic{value: value, stack: debug.Stack()}
			}
		}()
		return t.fn(tx)
	})
	if t.err == nil {
		view.apply()
	}
}

// finish publishes the outcome. An error of the transaction outranks the
// callback's own result, which was never committed.
func (t *quotaTransition) finish(err error) {
	if err != nil {
		t.err = err
	}
	close(t.done)
}

// wait returns the outcome. A caller that gives up before its turn withdraws;
// after that the transition can commit, so its real outcome is what counts.
func (t *quotaTransition) wait() error {
	select {
	case <-t.done:
	case <-t.ctx.Done():
		if t.state.CompareAndSwap(transitionWaiting, transitionWithdrawn) {
			return t.ctx.Err()
		}
		<-t.done
	}
	return t.outcome()
}

// outcome returns the result of a finished transition.
func (t *quotaTransition) outcome() error {
	if failure, ok := t.err.(*transitionPanic); ok {
		panic(failure)
	}
	return t.err
}

// transitionPanic carries a panic from the goroutine that ran the callback to
// the one that asked for it, so that it fails one request and not the process.
type transitionPanic struct {
	value any
	stack []byte
}

func (p *transitionPanic) Error() string { return fmt.Sprintf("%v\n\n%s", p.value, p.stack) }
