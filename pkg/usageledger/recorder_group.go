package usageledger

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"
)

// maxGroupedRecords bounds one AppendBatch call.
const maxGroupedRecords = 32

// groupWriter combines the Recorder's writes that wait for the store. One write
// runs at a time: a writer that gets the turn takes what is queued and writes
// it, without waiting for more. There is no goroutine or timer of its own, and
// every queued record has a writer that waits for it and can take the turn.
type groupWriter struct {
	store   Store
	batch   BatchAppender
	writing context.Context // the Recorder's: ends with abort
	turn    chan struct{}   // holds the one writer that may write

	mu    sync.Mutex
	queue []*queuedRecord // at most one per writer inside Submit
}

type queuedRecord struct {
	ctx    context.Context // carries the record's write timeout
	record Record
	done   chan error // buffered; receives the record's result once
}

// newGroupWriter returns nil when the store cannot group writes, or says that
// grouping does not help it.
func newGroupWriter(writing context.Context, store Store) *groupWriter {
	batch, ok := store.(BatchAppender)
	if !ok {
		return nil
	}
	if advisor, ok := store.(GroupWriteAdvisor); ok && !advisor.GroupWrites() {
		return nil
	}
	return &groupWriter{store: store, batch: batch, writing: writing, turn: make(chan struct{}, 1)}
}

// append returns when the record was stored or refused. ctx bounds the wait in
// the queue; a record whose ctx ends there is not written.
func (g *groupWriter) append(ctx context.Context, record Record) error {
	q := &queuedRecord{ctx: ctx, record: record, done: make(chan error, 1)}
	g.mu.Lock()
	g.queue = append(g.queue, q)
	g.mu.Unlock()
	expired := ctx.Done()
	for {
		select {
		case err := <-q.done:
			return err
		case <-expired:
			if g.remove(q) {
				return ctx.Err()
			}
			expired = nil // it is being written, under the batch's context
		case g.turn <- struct{}{}:
			select {
			case err := <-q.done:
				<-g.turn
				return err
			default:
				g.writeQueued()
			}
		}
	}
}

func (g *groupWriter) remove(q *queuedRecord) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	i := slices.Index(g.queue, q)
	if i < 0 {
		return false
	}
	g.queue = slices.Delete(g.queue, i, i+1)
	return true
}

func (g *groupWriter) take() []*queuedRecord {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := min(len(g.queue), maxGroupedRecords)
	taken := slices.Clone(g.queue[:n])
	g.queue = slices.Delete(g.queue, 0, n)
	return taken
}

// writeQueued writes the records queued now and gives up the turn. Each of them
// gets a result, also when the store panics.
func (g *groupWriter) writeQueued() {
	defer func() { <-g.turn }()
	var live []*queuedRecord
	for _, q := range g.take() {
		if err := q.ctx.Err(); err != nil {
			q.done <- err
			continue
		}
		live = append(live, q)
	}
	if len(live) == 0 {
		return
	}
	for i, err := range g.results(live) {
		live[i].done <- err
	}
}

// results returns one result per record. A record alone goes through Append
// under its own context, as without grouping.
func (g *groupWriter) results(live []*queuedRecord) (errs []error) {
	defer func() {
		if p := recover(); p != nil {
			errs = sameError(len(live), fmt.Errorf("%w: %v", ErrWritePanicked, p))
		}
	}()
	if len(live) == 1 {
		return []error{g.store.Append(live[0].ctx, live[0].record)}
	}
	ctx, cancel := g.batchContext(live)
	defer cancel()
	records := make([]Record, len(live))
	for i, q := range live {
		records[i] = q.record
	}
	errs = g.batch.AppendBatch(ctx, records)
	if len(errs) != len(records) {
		// Which records were stored is unknown: count all of them as lost.
		return sameError(len(records), fmt.Errorf("usage ledger store returned %d results for %d records", len(errs), len(records)))
	}
	return errs
}

// batchContext ends at the latest write timeout among the records, or with the
// Recorder's abort. A record can therefore be written after its own timeout, by
// less than one timeout.
func (g *groupWriter) batchContext(live []*queuedRecord) (context.Context, context.CancelFunc) {
	var latest time.Time
	for _, q := range live {
		if deadline, ok := q.ctx.Deadline(); ok && deadline.After(latest) {
			latest = deadline
		}
	}
	ctx, cancel := context.WithDeadline(context.Background(), latest)
	stop := context.AfterFunc(g.writing, cancel)
	return ctx, func() { stop(); cancel() }
}

func sameError(n int, err error) []error {
	errs := make([]error, n)
	for i := range errs {
		errs[i] = err
	}
	return errs
}
