package execution

import (
	"context"
	"errors"
	"sync"
	"testing"
)

type runLease struct {
	claims, aborts int
	results        []Result
	claimErr       error
	finishErr      error
	canceled       bool
}

func (l *runLease) BeforeDispatch(context.Context) error       { l.claims++; return l.claimErr }
func (l *runLease) Resource(context.Context, Resource) error   { return nil }
func (l *runLease) Observe(context.Context, Observation) error { return nil }
func (l *runLease) Finish(ctx context.Context, r Result) error {
	l.results = append(l.results, r)
	l.canceled = ctx.Err() != nil
	return l.finishErr
}
func (l *runLease) Abort(ctx context.Context) error {
	l.aborts++
	l.canceled = ctx.Err() != nil
	return nil
}

func TestRunCleanupPreservesClaimBoundaryAfterCancellation(t *testing.T) {
	for _, claimed := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		lease := &runLease{}
		run := NewRun(ctx, lease)
		if claimed {
			if err := run.BeforeDispatch(ctx); err != nil {
				t.Fatal(err)
			}
		}
		cancel()
		if err := run.Close(Result{}); err != nil {
			t.Fatal(err)
		}
		if err := run.Close(Result{}); err != nil {
			t.Fatal(err)
		}
		if lease.canceled {
			t.Fatal("caller cancellation prevented durable cleanup")
		}
		if claimed {
			if lease.aborts != 0 || len(lease.results) != 1 || lease.results[0].Terminal || lease.results[0].Err == nil {
				t.Fatalf("claimed work was released or completed: %+v", lease)
			}
		} else if lease.aborts != 1 || len(lease.results) != 0 {
			t.Fatalf("unclaimed admission was not aborted once: %+v", lease)
		}
	}
}

func TestRunSaysThatTheCallerHasLeft(t *testing.T) {
	ends := map[string]func(*Run, bool) error{
		"Finish": func(run *Run, gone bool) error { return run.Finish(Result{StatusCode: 200, CallerGone: gone}) },
		"Close":  func(run *Run, gone bool) error { return run.Close(Result{StatusCode: 200, CallerGone: gone}) },
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	late, cancel := context.WithTimeout(t.Context(), -1)
	defer cancel()
	for _, test := range []struct {
		name  string
		ctx   context.Context
		known bool // by the transport itself, such as a session
		gone  bool
	}{
		{name: "caller is there", ctx: t.Context()},
		{name: "request canceled", ctx: canceled, gone: true},
		{name: "deadline passed", ctx: late},
		{name: "session of a caller that left", ctx: t.Context(), known: true, gone: true},
	} {
		for name, end := range ends {
			lease := &runLease{}
			run := NewRun(test.ctx, lease)
			if err := errors.Join(run.BeforeDispatch(t.Context()), end(run, test.known)); err != nil {
				t.Fatal(err)
			}
			if len(lease.results) != 1 || lease.results[0].CallerGone != test.gone || lease.canceled {
				t.Errorf("%s, %s: %+v, canceled %t", test.name, name, lease.results, lease.canceled)
			}
		}
	}
}

func TestRunFailedTerminalAcknowledgementIsNotReplacedByCleanup(t *testing.T) {
	lease := &runLease{finishErr: errors.New("storage acknowledgement lost")}
	run := NewRun(context.Background(), lease)
	if err := run.BeforeDispatch(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := run.Finish(Result{ResponseComplete: true, Terminal: true}); err == nil {
		t.Fatal("lost acknowledgement accepted")
	}
	_ = run.Close(Result{})
	_ = run.Abort()
	if lease.aborts != 0 || len(lease.results) != 1 || !lease.results[0].Terminal {
		t.Fatalf("terminal evidence was replaced: %+v", lease)
	}
}

func TestRunRejectsContradictionBeforeCallingLease(t *testing.T) {
	lease := &runLease{}
	run := NewRun(context.Background(), lease)
	if err := run.BeforeDispatch(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := run.Finish(Result{NotSent: true, ResponseComplete: true}); !errors.Is(err, ErrContradictoryResult) {
		t.Fatal(err)
	}
	if len(lease.results) != 0 {
		t.Fatal("contradiction reached accounting")
	}
	_ = run.Close(Result{})
	if len(lease.results) != 1 || lease.results[0].NotSent || lease.results[0].ResponseComplete {
		t.Fatalf("contradiction released exposure: %+v", lease.results)
	}
}

func TestRunConcurrentCompletionAndCleanupMakeOneDecision(t *testing.T) {
	lease := &runLease{}
	run := NewRun(context.Background(), lease)
	if err := run.BeforeDispatch(context.Background()); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _ = run.Finish(Result{ResponseComplete: true, Terminal: true}) }()
	go func() { defer wg.Done(); _ = run.Close(Result{}) }()
	wg.Wait()
	if len(lease.results) != 1 || lease.aborts != 0 {
		t.Fatalf("duplicate lifecycle decisions: %+v", lease)
	}
}
