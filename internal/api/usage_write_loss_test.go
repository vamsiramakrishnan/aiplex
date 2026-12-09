package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type stubFailingLease struct {
	err error
}

func (s stubFailingLease) BeforeDispatch(context.Context) error                 { return nil }
func (s stubFailingLease) Observe(context.Context, execution.Observation) error { return nil }
func (s stubFailingLease) Resource(context.Context, execution.Resource) error   { return nil }
func (s stubFailingLease) Finish(context.Context, execution.Result) error       { return s.err }
func (s stubFailingLease) Abort(context.Context) error                          { return nil }

type stubFailingReceiptLease struct {
	stubFailingLease
	attemptID string
}

func (s stubFailingReceiptLease) AttemptID() string { return s.attemptID }

func TestFinishLeaseLogsAndCountsErrors(t *testing.T) {
	before := LeaseFinishFailures()
	if err := finishLease(context.Background(), usageledger.PlaneMCP, nil, execution.Result{}); err != nil {
		t.Fatalf("nil lease returned error: %v", err)
	}
	if got := LeaseFinishFailures(); got != before {
		t.Fatalf("nil lease incremented counter: before=%d after=%d", before, got)
	}

	okLease := stubFailingLease{err: nil}
	if err := finishLease(context.Background(), usageledger.PlaneSkills, okLease, execution.Result{StatusCode: 200, ResponseComplete: true, Terminal: true}); err != nil {
		t.Fatalf("succeeding lease returned error: %v", err)
	}
	if got := LeaseFinishFailures(); got != before {
		t.Fatalf("succeeding lease incremented counter: before=%d after=%d", before, got)
	}

	wantErr := &execution.StatusError{Status: 503, Code: "QUOTA_UNKNOWN_UNACKNOWLEDGED", Message: "unacknowledged"}
	ctx := context.WithValue(context.Background(), keyRequestID, "req-finish-fail-1")
	if err := finishLease(ctx, usageledger.PlaneA2A, stubFailingReceiptLease{
		stubFailingLease: stubFailingLease{err: wantErr},
		attemptID:        "att-123",
	}, execution.Result{Err: errors.New("boom"), NotSent: true}); !errors.Is(err, wantErr) {
		t.Fatalf("finishLease returned %v, want %v", err, wantErr)
	}
	if got := LeaseFinishFailures(); got != before+1 {
		t.Fatalf("LeaseFinishFailures = %d, want %d", got, before+1)
	}
}

func TestFinishLeaseDoesNotDependOnCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var sawLiveDeadline bool
	lease := cancelCheckingLease{onFinish: func(c context.Context) error {
		_, hasDeadline := c.Deadline()
		sawLiveDeadline = c.Err() == nil && hasDeadline
		return errors.New("write error")
	}}
	before := LeaseFinishFailures()
	err := finishLease(ctx, usageledger.PlaneMCP, lease, execution.Result{StatusCode: 500})
	if err == nil {
		t.Fatal("expected finishLease error")
	}
	if !sawLiveDeadline {
		t.Fatal("expected finishLease to use a live context with deadline")
	}
	if got := LeaseFinishFailures(); got != before+1 {
		t.Fatalf("LeaseFinishFailures = %d, want %d", got, before+1)
	}
	var _ = bytes.Buffer{}
	var _ = json.RawMessage{}
}

type cancelCheckingLease struct {
	onFinish func(context.Context) error
}

func (c cancelCheckingLease) BeforeDispatch(context.Context) error                 { return nil }
func (c cancelCheckingLease) Observe(context.Context, execution.Observation) error { return nil }
func (c cancelCheckingLease) Resource(context.Context, execution.Resource) error   { return nil }
func (c cancelCheckingLease) Finish(ctx context.Context, _ execution.Result) error {
	return c.onFinish(ctx)
}
func (c cancelCheckingLease) Abort(context.Context) error { return nil }
