package quotaplex

import (
	"context"
	"errors"
	"fmt"
	"time"
)

const (
	// SchedulerPoll is how often a waiting call asks for a decision, unless a
	// deployment sets something else.
	SchedulerPoll = 100 * time.Millisecond

	schedulerWithdrawal = 5 * time.Second
)

// Admit queues a call and waits until the scheduler has decided about it, at most
// until the deadline of the request or of ctx. It asks at once and then after every
// poll. A call that waits no longer is taken back, so that it holds no quota.
//
// The calls of one replica take turns. All of them change the queue, and if they
// did so at the same time the database would let all but one start over.
func (s *AtomicScheduler) Admit(ctx context.Context, request ScheduledRequest, poll time.Duration) (_ Decision, err error) {
	id := request.Demand.AttemptID
	if stop, ok := ctx.Deadline(); ok && stop.Before(request.Deadline) {
		request.Deadline = stop
	}
	before, err := s.Get(ctx, id)
	switch {
	case errors.Is(err, ErrNotFound):
	case err != nil:
		return Decision{}, err
	case before.Decision != nil: // a repeated call: the engine knows what became of it
		return s.engine.Admit(ctx, request.Demand)
	default:
		request.Deadline = before.Deadline
	}
	s.turn.Lock()
	_, err = s.Enqueue(ctx, request)
	s.turn.Unlock()
	if err != nil {
		return Decision{}, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, s.withdraw(ctx, id))
		}
	}()
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		var status ScheduledStatus
		status, err = s.advance(ctx, id)
		switch {
		case err != nil:
			return Decision{}, err
		case status.Decision != nil:
			return *status.Decision, nil
		case status.State == "expired":
			return Decision{}, context.DeadlineExceeded
		case status.State != "queued":
			return Decision{}, fmt.Errorf("scheduled attempt is %s", status.State)
		}
		select {
		case <-ctx.Done():
			return Decision{}, ctx.Err()
		case <-ticker.C:
		}
	}
}

// advance admits the call whose turn it is in the queue, and returns the state of
// the given one.
func (s *AtomicScheduler) advance(ctx context.Context, id string) (ScheduledStatus, error) {
	selection, err := randomRecoveryNonce()
	if err != nil {
		return ScheduledStatus{}, err
	}
	s.turn.Lock()
	defer s.turn.Unlock()
	if _, err := s.Next(ctx, selection); err != nil {
		return ScheduledStatus{}, err
	}
	return s.Get(ctx, id)
}

// withdraw takes back a call that waits no longer. If the queue does not confirm
// that it was still waiting, only the engine can tell whether its hold may go.
func (s *AtomicScheduler) withdraw(ctx context.Context, id string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), schedulerWithdrawal)
	defer cancel()
	s.turn.Lock()
	status, err := s.Cancel(ctx, id)
	s.turn.Unlock()
	if err == nil && (status.Decision == nil || !status.Decision.Allowed) {
		return nil
	}
	if err = errors.Join(err, s.engine.Abort(ctx, s.engine.tenant, id)); err != nil {
		return fmt.Errorf("take back a scheduled call: %w", err)
	}
	return nil
}
