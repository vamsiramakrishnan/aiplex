package usageledger

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// Recorder writes records off the request path. A write failure is counted on
// WriteLoss, reported to OnError, and never propagates to or re-issues the
// exchange that produced the record.
type Recorder struct {
	store     Store
	onError   func(Record, error)
	writeLoss *WriteLossTracker
	timeout   time.Duration
	maxTokens int64
	sem       chan struct{}
	mu        sync.RWMutex
	wg        sync.WaitGroup
	writing   context.Context // ends with abort
	abort     context.CancelFunc
	group     *groupWriter // nil: each record is written with Append
}

type RecorderOption func(*Recorder)

// WithErrorHandler receives records that could not be built or stored.
func WithErrorHandler(fn func(Record, error)) RecorderOption {
	return func(r *Recorder) {
		if fn != nil {
			r.onError = fn
		}
	}
}

// WithWriteLossTracker attaches a shared tracker so summaries can reflect
// write failures observed by this recorder.
func WithWriteLossTracker(tracker *WriteLossTracker) RecorderOption {
	return func(r *Recorder) {
		if tracker != nil {
			r.writeLoss = tracker
		}
	}
}

// WithConcurrency bounds background writes; extra writes run inline.
func WithConcurrency(n int) RecorderOption {
	return func(r *Recorder) {
		if n > 0 {
			r.sem = make(chan struct{}, n)
		}
	}
}

// WithWriteTimeout bounds per-record background store append time.
func WithWriteTimeout(d time.Duration) RecorderOption {
	return func(r *Recorder) {
		if d > 0 {
			r.timeout = d
		}
	}
}

// WithRecorderMaxTokens bounds single-record token counters before appending.
func WithRecorderMaxTokens(maxTokens int64) RecorderOption {
	return func(r *Recorder) {
		if maxTokens > 0 {
			r.maxTokens = maxTokens
		}
	}
}

func NewRecorder(store Store, opts ...RecorderOption) *Recorder {
	r := &Recorder{
		store:     store,
		writeLoss: NewWriteLossTracker(),
		timeout:   10 * time.Second,
		sem:       make(chan struct{}, 64),
		onError:   func(Record, error) {},
	}
	r.writing, r.abort = context.WithCancel(context.Background())
	for _, opt := range opts {
		opt(r)
	}
	r.group = newGroupWriter(r.writing, store)
	return r
}

// Store returns the underlying store.
func (r *Recorder) Store() Store {
	if r == nil {
		return nil
	}
	return r.store
}

// WriteLoss returns the tracker recording failed usage-ledger writes.
func (r *Recorder) WriteLoss() *WriteLossTracker {
	if r == nil {
		return nil
	}
	return r.writeLoss
}

// Submit builds and appends a record in the background. build runs with a
// bounded context detached from the request's cancellation, so a client that
// disconnects is still recorded.
func (r *Recorder) Submit(ctx context.Context, build func(context.Context) (Record, error)) {
	if r == nil || r.store == nil || build == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	detached := context.WithoutCancel(ctx)
	r.mu.RLock()
	r.wg.Add(1)
	select {
	case r.sem <- struct{}{}:
		r.mu.RUnlock()
		go func() {
			defer func() { <-r.sem }()
			r.write(detached, build)
		}()
	default:
		r.mu.RUnlock()
		r.write(detached, build)
	}
}

func (r *Recorder) write(ctx context.Context, build func(context.Context) (Record, error)) {
	defer r.wg.Done()
	var record Record
	defer func() {
		if p := recover(); p != nil {
			err := fmt.Errorf("%w: %v", ErrWritePanicked, p)
			r.writeLoss.RecordFailure(record.TenantID)
			r.onError(record, err)
		}
	}()
	bounded, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	defer context.AfterFunc(r.writing, cancel)()
	var err error
	record, err = build(bounded)
	if err != nil {
		err = fmt.Errorf("%w: %w", ErrBuildFailed, err)
	}
	if err == nil && r.maxTokens > 0 {
		err = record.ValidateWith(ValidationOptions{MaxTokens: r.maxTokens})
	}
	if err == nil {
		err = r.append(bounded, record)
	}
	if err != nil {
		r.writeLoss.RecordFailure(record.TenantID)
		r.onError(record, err)
	}
}

func (r *Recorder) append(ctx context.Context, record Record) error {
	if r.group == nil {
		return r.store.Append(ctx, record)
	}
	return r.group.append(ctx, record)
}

// Flush waits for submitted records to be written.
func (r *Recorder) Flush() { r.Shutdown(context.Background()) }

// Shutdown is Flush with a time limit. When ctx ends, the writes that still run
// are aborted and count as failed.
func (r *Recorder) Shutdown(ctx context.Context) {
	if r == nil {
		return
	}
	defer context.AfterFunc(ctx, r.abort)()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.wg.Wait()
}
