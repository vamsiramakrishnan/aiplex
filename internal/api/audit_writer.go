package api

import (
	"context"
	"errors"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
	"golang.org/x/time/rate"

	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
	"github.com/vamsiramakrishnan/aiplex/pkg/retry"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
)

const (
	// auditAppendTimeout bounds one transaction, and how long a request waits
	// for its event. The SDKs give up after 30 seconds: a caller must hear before
	// that that its change was made.
	auditAppendTimeout = 10 * time.Second
	// auditBatch is how many events one transaction stores.
	auditBatch = 200
	// auditBacklog is how many events that nobody waits for may wait themselves.
	auditBacklog = 10_000
	// auditCloseTimeout is how long a shutdown waits for the events left.
	auditCloseTimeout = 5 * time.Second
)

var auditRetry = retry.Backoff{Base: 50 * time.Millisecond, Max: 5 * time.Second}

// AuditWriter stores the audit events of this replica. One transaction takes
// everything that gathered during the one before it. However many requests end at
// once, the audit log therefore needs one database connection, and replicas
// rarely compete for the end of a tenant's chain.
type AuditWriter struct {
	store audit.Store
	batch int
	ctx   context.Context // ends when Close stops waiting
	stop  context.CancelFunc

	storeAway, backlogFull rate.Sometimes // bound the log

	mu      sync.Mutex
	changes []auditEntry
	others  []auditEntry
	writing chan struct{} // closed when the goroutine that writes ends; nil without one
}

// auditEntry is an event on its way to the store.
type auditEntry struct {
	event audit.Event
	done  chan struct{} // closed when the event is stored or lost; nil if nobody waits
}

// NewAuditWriter returns a writer that Close must end.
func NewAuditWriter(store audit.Store) *AuditWriter {
	w := &AuditWriter{store: store, batch: 1, storeAway: rate.Sometimes{Interval: time.Minute}, backlogFull: rate.Sometimes{Interval: time.Minute}}
	if _, ok := store.(audit.BatchStore); ok {
		w.batch = auditBatch
	}
	w.ctx, w.stop = context.WithCancel(context.Background())
	return w
}

// RecordChange stores the event of a change that was made. It returns when the
// event is stored, or when nobody waits for that any longer: ctx has ended, or
// auditAppendTimeout has passed. The event keeps its place either way.
func (w *AuditWriter) RecordChange(ctx context.Context, e audit.Event) {
	done := make(chan struct{})
	w.enqueue(auditEntry{event: e, done: done})
	ctx, cancel := context.WithTimeout(ctx, auditAppendTimeout)
	defer cancel()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// Record stores the event of a request that changed nothing, in the background.
// It drops the event if auditBacklog of them wait already.
func (w *AuditWriter) Record(e audit.Event) {
	if w.enqueue(auditEntry{event: e}) {
		return
	}
	telemetry.Metrics().RecordAuditEventsLost(w.ctx, telemetry.AuditBacklogFull, 1)
	w.backlogFull.Do(func() {
		log.Error().Str("reason", telemetry.AuditBacklogFull).Int("waiting", auditBacklog).Msg("audit events lost")
	})
}

func (w *AuditWriter) enqueue(e auditEntry) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case e.done != nil:
		w.changes = append(w.changes, e)
	case len(w.others) < auditBacklog:
		w.others = append(w.others, e)
	default:
		return false
	}
	if w.writing == nil {
		w.writing = make(chan struct{})
		go w.run(w.writing)
	}
	return true
}

func (w *AuditWriter) run(ended chan struct{}) {
	defer close(ended)
	for batch := w.next(); len(batch) > 0; batch = w.next() {
		w.write(batch)
	}
}

// next returns the events to store next, changes first: a flood of refused
// requests never delays a change.
func (w *AuditWriter) next() []auditEntry {
	w.mu.Lock()
	defer w.mu.Unlock()
	changes := min(len(w.changes), w.batch)
	others := min(len(w.others), w.batch-changes)
	batch := slices.Concat(w.changes[:changes], w.others[:others])
	w.changes, w.others = w.changes[changes:], w.others[others:]
	if len(batch) == 0 {
		w.writing = nil
	}
	return batch
}

// write stores a batch, however long the store is away. It gives events up only
// if the store rejects them, or when Close stops waiting.
func (w *AuditWriter) write(batch []auditEntry) {
	events := make([]audit.Event, len(batch))
	for i, e := range batch {
		events[i] = e.event
	}
	err := retry.Do(w.ctx, retry.Policy{Backoff: auditRetry, MaxAttempts: math.MaxInt}, func(ctx context.Context, _ int) error {
		err := w.append(ctx, events)
		switch {
		case errors.Is(err, audit.ErrRejected):
			return retry.Permanent(err)
		case err != nil:
			w.storeAway.Do(func() {
				log.Warn().Err(err).Int("waiting", w.waiting()+len(events)).Msg("audit events wait for the store")
			})
		}
		return err
	})
	if errors.Is(err, audit.ErrRejected) && len(batch) > 1 {
		// One event spoils the batch. The others are stored without it.
		for i := range batch {
			w.write(batch[i : i+1])
		}
		return
	}
	if err != nil {
		reason := telemetry.AuditShutdown
		if errors.Is(err, audit.ErrRejected) {
			reason = telemetry.AuditRejected
		}
		telemetry.Metrics().RecordAuditEventsLost(w.ctx, reason, len(events))
		log.Error().Err(err).Str("reason", reason).Int("events", len(events)).Str("first_audit_id", events[0].ID).Msg("audit events lost")
	}
	for _, e := range batch {
		if err == nil {
			telemetry.Metrics().RecordAuditMutation(w.ctx, e.event.ResourceKind, e.event.Action, e.event.StatusCode)
		}
		if e.done != nil {
			close(e.done)
		}
	}
}

func (w *AuditWriter) append(ctx context.Context, events []audit.Event) error {
	ctx, cancel := context.WithTimeout(ctx, auditAppendTimeout)
	defer cancel()
	if store, ok := w.store.(audit.BatchStore); ok {
		return store.AppendAll(ctx, events)
	}
	return w.store.Append(ctx, events[0]) // w.batch is 1
}

func (w *AuditWriter) waiting() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.changes) + len(w.others)
}

// Close stores the events that are left, for at most auditCloseTimeout.
func (w *AuditWriter) Close() {
	defer w.stop()
	timer := time.AfterFunc(auditCloseTimeout, w.stop)
	defer timer.Stop()
	w.mu.Lock()
	writing := w.writing
	w.mu.Unlock()
	if writing != nil {
		<-writing
	}
}
