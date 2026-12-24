package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type stubFailingLease struct {
	err error
}

func (s stubFailingLease) BeforeDispatch(context.Context) error                 { return nil }
func (s stubFailingLease) Observe(context.Context, execution.Observation) error { return s.err }
func (s stubFailingLease) Resource(context.Context, execution.Resource) error   { return s.err }
func (s stubFailingLease) Finish(context.Context, execution.Result) error       { return s.err }
func (s stubFailingLease) Abort(context.Context) error                          { return nil }

type stubFailingReceiptLease struct {
	stubFailingLease
	attemptID string
}

func (s stubFailingReceiptLease) AttemptID() string { return s.attemptID }

func TestFinishLeaseLogsAndCountsErrors(t *testing.T) {
	var logged bytes.Buffer
	previous := log.Logger
	log.Logger = zerolog.New(&logged)
	t.Cleanup(func() { log.Logger = previous })
	usage := &usageCapture{record: usageledger.Record{Plane: usageledger.PlaneA2A}}
	before := LeaseFinishFailures()
	if err := finishLease(t.Context(), usage.wrapLease(stubFailingLease{}), execution.Result{StatusCode: 200, ResponseComplete: true, Terminal: true}); err != nil {
		t.Fatalf("succeeding lease returned error: %v", err)
	}
	if got := LeaseFinishFailures(); got != before || logged.Len() != 0 {
		t.Fatalf("succeeding lease counted %d times, logged %s", got-before, logged.String())
	}

	wantErr := &execution.StatusError{Status: 503, Code: "QUOTA_UNKNOWN_UNACKNOWLEDGED", Message: "unacknowledged"}
	ctx := context.WithValue(t.Context(), keyRequestID, "req-finish-fail-1")
	if err := finishLease(ctx, usage.wrapLease(stubFailingReceiptLease{
		stubFailingLease: stubFailingLease{err: wantErr},
		attemptID:        "att-123",
	}), execution.Result{Err: errors.New("boom"), NotSent: true}); !errors.Is(err, wantErr) {
		t.Fatalf("finishLease returned %v, want %v", err, wantErr)
	}
	var line map[string]any
	if err := json.Unmarshal(logged.Bytes(), &line); err != nil {
		t.Fatalf("logged %q: %v", logged.String(), err)
	}
	if got := LeaseFinishFailures(); got != before+1 || line["plane"] != "a2aplex" || line["request_id"] != "req-finish-fail-1" || line["attempt_id"] != "att-123" {
		t.Fatalf("counted %d times, logged %v", got-before, line)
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
				return finishLease(t.Context(), lease, execution.Result{Err: errors.New("cut")})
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

// An answer is refused if the id in it cannot be recorded. The ledger says why, and not
// only with which status.
func TestUnrecordedResourceIsTheLedgerClass(t *testing.T) {
	refusal := &execution.StatusError{Status: 503, Code: "QUOTA_RESOURCE_UNACKNOWLEDGED", Message: "not recorded"}
	usage := &usageCapture{}
	if err := usage.wrapLease(stubFailingLease{err: refusal}).Resource(t.Context(), execution.Resource{}); err != refusal || usage.errorCode != "quota_resource_unacknowledged" {
		t.Fatalf("returned %v, ledger class %q", err, usage.errorCode)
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
	err := finishLease(ctx, lease, execution.Result{StatusCode: 500})
	if err == nil {
		t.Fatal("expected finishLease error")
	}
	if !sawLiveDeadline {
		t.Fatal("expected finishLease to use a live context with deadline")
	}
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
