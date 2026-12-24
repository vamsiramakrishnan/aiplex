package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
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

// An attempt that was durably recorded as unknown has not failed to settle. Every
// upstream timeout under quota ends so, and must not raise the alert on this count.
func TestLeaseFinishMetricIgnoresRecordedUnknown(t *testing.T) {
	recorded := fmt.Errorf("usage missing: %w", quotaplex.ErrTerminalEvidenceRequired)
	lost := &execution.StatusError{Status: 503, Code: "QUOTA_UNKNOWN_UNACKNOWLEDGED", Message: "not recorded"}
	for _, plane := range []string{usageledger.PlaneLLM, usageledger.PlaneMCP, usageledger.PlaneA2A, usageledger.PlaneSkills} {
		// The gateways settle the lease themselves, the handlers of this package
		// through finishLease.
		for name, finish := range map[string]func(execution.Lease) error{
			"by a gateway": func(lease execution.Lease) error {
				return lease.Finish(t.Context(), execution.Result{Err: errors.New("cut")})
			},
			"by a handler": func(lease execution.Lease) error {
				return finishLease(t.Context(), plane, lease, execution.Result{Err: errors.New("cut")})
			},
		} {
			t.Run(plane+" "+name, func(t *testing.T) {
				for err, want := range map[error]int64{recorded: 0, lost: 1} {
					usage := &usageCapture{record: usageledger.Record{Plane: plane}}
					before := LeaseFinishFailures()
					if got := finish(usage.wrapLease(stubFailingLease{err: err})); got != err {
						t.Fatalf("returned %v, want %v", got, err)
					}
					if got := LeaseFinishFailures() - before; got != want {
						t.Fatalf("%v counted %d times, want %d", err, got, want)
					}
				}
			})
		}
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
