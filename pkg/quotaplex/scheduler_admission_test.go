package quotaplex

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

// A call that waits no longer gives its hold back, also if the scheduler admitted
// it before it could say so. A call that was sent keeps it.
func TestScheduledCallIsTakenBackUnlessItWasSent(t *testing.T) {
	now := queueTestNow
	engine, s := atomicSchedulerFixture(t, &now, NewMemoryStore(), nil)
	if err := s.withdraw(t.Context(), "unknown"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a call that the queue does not know: %v", err)
	}
	for _, tc := range []struct {
		id, want string
		sent     bool
		err      error
	}{
		{"admitted", "aborted", false, nil},
		{"sent", "dispatching", true, ErrInvalidTransition},
	} {
		request := ScheduledRequest{Demand: engineFixtureDemand(now, tc.id, 1), FlowID: "a", Deadline: now.Add(30 * time.Second)}
		if decision, err := s.Admit(t.Context(), request, SchedulerPoll); err != nil || !decision.Allowed {
			t.Fatalf("%s: %+v %v", tc.id, decision, err)
		}
		if tc.sent {
			if _, err := engine.ClaimDispatch(t.Context(), "tenant", tc.id); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.withdraw(t.Context(), tc.id); !errors.Is(err, tc.err) {
			t.Errorf("%s: %v, want %v", tc.id, err, tc.err)
		}
		requireAttempt(t, engine, tc.id, tc.want, "")
	}
}

// A client may repeat a call that still waits in the queue. The repeat waits as well,
// and does not count as another request because its own deadline differs.
func TestRepeatedCallWaitsInTheQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := queueTestNow
		_, s := atomicSchedulerFixture(t, &now, NewMemoryStore(), nil)
		atomicEnqueue(t, s, now, "first", "a", 10)
		atomicNext(t, s, "takes the whole capacity")
		queued := atomicEnqueue(t, s, now, "repeated", "b", 4)

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		repeat := queued
		repeat.Deadline = now.Add(5 * time.Second)
		if _, err := s.Admit(ctx, repeat, SchedulerPoll); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrConflict) {
			t.Errorf("the repeat ended with %v", err)
		}
		if status, err := s.Get(t.Context(), "repeated"); err != nil || !status.Deadline.Equal(queued.Deadline) {
			t.Errorf("the queued call has the deadline %v, want %v: %v", status.Deadline, queued.Deadline, err)
		}
	})
}
