package execution

import (
	"context"
	"errors"
	"maps"
	"sync"
	"time"
)

// CleanupContext gives durable acknowledgement/cleanup its own bounded lifetime
// after a caller disconnects. It never extends upstream execution's lifetime.
func CleanupContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(context.WithoutCancel(ctx), timeout)
}

// CallerGone reports that the caller of a request has left it: net/http cancels the
// context when the caller resets the request or closes its connection, and when a write
// to the caller fails, before that write returns. A passed deadline is no such sign.
func CallerGone(ctx context.Context) bool { return ctx != nil && ctx.Err() == context.Canceled }

// Finish settles the lease of the request that ctx belongs to, within a time limit of
// its own, and tells the lease if the caller has left.
func Finish(ctx context.Context, timeout time.Duration, lease Lease, result Result) error {
	result.CallerGone = result.CallerGone || CallerGone(ctx)
	bounded, cancel := CleanupContext(ctx, timeout)
	defer cancel()
	return lease.Finish(bounded, result)
}

// Run serializes one transport's claim and acknowledgement lifecycle. Before a
// successful claim Close aborts unconsumed admission. After a claim it records an
// uncertain Finish. Once Finish starts, cleanup must not replace its evidence,
// including when durable acknowledgement failed. The host owns recovery/replay.
// A nil Run is the uncontrolled path and every operation is a no-op.
type Run struct {
	mu      sync.Mutex
	ctx     context.Context
	lease   Lease
	claimed bool
	closed  bool
}

func NewRun(ctx context.Context, lease Lease) *Run {
	if lease == nil {
		return nil
	}
	return &Run{ctx: ctx, lease: lease}
}

var ErrRunClosed = errors.New("execution run is closed")
var ErrRunClaimed = errors.New("execution run is already claimed")

func (r *Run) BeforeDispatch(ctx context.Context) error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return ErrRunClosed
	}
	if r.claimed {
		return ErrRunClaimed
	}
	if err := r.lease.BeforeDispatch(ctx); err != nil {
		return err
	}
	r.claimed = true
	return nil
}

func (r *Run) Observe(value Observation) error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return ErrRunClosed
	}
	ctx, cancel := CleanupContext(r.ctx, 10*time.Second)
	defer cancel()
	value.Counters = maps.Clone(value.Counters)
	value.Dimensions = maps.Clone(value.Dimensions)
	return r.lease.Observe(ctx, value)
}

func (r *Run) Resource(value Resource) error {
	if r == nil || value.ID == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return ErrRunClosed
	}
	ctx, cancel := CleanupContext(r.ctx, 10*time.Second)
	defer cancel()
	return r.lease.Resource(ctx, value)
}

func (r *Run) Finish(result Result) error {
	if r == nil {
		return nil
	}
	normalized, err := result.Normalize()
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	r.closed = true
	return Finish(r.ctx, 10*time.Second, r.lease, normalized)
}

func (r *Run) Abort() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	if r.claimed {
		return ErrRunClaimed
	}
	r.closed = true
	ctx, cancel := CleanupContext(r.ctx, 10*time.Second)
	defer cancel()
	return r.lease.Abort(ctx)
}

// Close is deferred by a transport. The supplied result may retain a known
// status, error, a caller that has left and the size of the received text, but cannot
// assert completion: a normal completion uses Finish.
func (r *Run) Close(incomplete Result) error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	r.closed = true
	if !r.claimed {
		ctx, cancel := CleanupContext(r.ctx, 10*time.Second)
		defer cancel()
		return r.lease.Abort(ctx)
	}
	if incomplete.Err == nil {
		incomplete.Err = errors.New("execution response incomplete")
	}
	// Cleanup cannot manufacture finality or change the disposition of work
	// whose transport never reached Finish.
	return Finish(r.ctx, 10*time.Second, r.lease, Result{
		StatusCode: incomplete.StatusCode, Err: incomplete.Err, CallerGone: incomplete.CallerGone, OutputTextBytes: incomplete.OutputTextBytes,
		Evidence: ResultEvidence{Dispatch: DispatchPossible, Protocol: ProtocolIncomplete},
	})
}
