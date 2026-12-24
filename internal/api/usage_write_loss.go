package api

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

var leaseFinishFailures atomic.Int64

// LeaseFinishFailures returns the process-wide count of quota lease
// settlements that failed (reportLeaseFinish).
func LeaseFinishFailures() int64 {
	return leaseFinishFailures.Load()
}

// finishLease settles a quota lease with a detached cleanup timeout. A lease that
// the usage capture wraps reports its own failures.
func finishLease(ctx context.Context, plane string, lease execution.Lease, result execution.Result) error {
	if lease == nil {
		return nil
	}
	finCtx, cancel := execution.CleanupContext(ctx, 5*time.Second)
	defer cancel()
	err := lease.Finish(finCtx, result)
	if _, wrapped := lease.(*usageLease); !wrapped {
		reportLeaseFinish(ctx, plane, lease, err)
	}
	return err
}

// reportLeaseFinish counts and logs a failed settlement with bounded identifiers
// rather than dropping it. An attempt that was durably recorded as unknown has not
// failed to settle: it keeps its hold and has gauges and alerts of its own.
func reportLeaseFinish(ctx context.Context, plane string, lease execution.Lease, err error) {
	if err == nil || errors.Is(err, quotaplex.ErrTerminalEvidenceRequired) {
		return
	}
	leaseFinishFailures.Add(1)
	telemetry.Metrics().RecordQuotaLeaseFinishFailed(context.Background(), plane)
	ev := log.Error().Err(err).Str("plane", plane)
	if rid := GetRequestID(ctx); rid != "" {
		ev = ev.Str("request_id", rid)
	}
	if receipt, ok := lease.(execution.Receipt); ok {
		if attemptID := receipt.AttemptID(); attemptID != "" {
			ev = ev.Str("attempt_id", attemptID)
		}
	}
	ev.Msg("quota lease finish failed")
}

// LogAndCountUsageWriteFailure is the single log-once-and-count handler for
// usage-ledger write failures. It increments aiplex_usage_record_write_failed_total
// with bounded plane and reason labels and logs identifiers only (no payloads).
// It never retries or re-issues an upstream call.
func LogAndCountUsageWriteFailure(record usageledger.Record, err error) {
	if err == nil {
		return
	}
	reason := usageledger.ClassifyWriteError(err)
	plane := record.Plane
	if plane == "" {
		plane = "unknown"
	}
	telemetry.Metrics().RecordUsageWriteFailed(context.Background(), plane, reason)
	log.Error().Err(err).
		Str("usage_record", record.ID).
		Str("tenant", record.TenantID).
		Str("plane", plane).
		Str("reason", reason).
		Msg("usage ledger write failed")
}

// bestEffortStoreWrite logs a non-fatal store write failure once rather than
// discarding the error silently with a bare `_ =`.
func bestEffortStoreWrite(ctx context.Context, op string, err error) {
	if err == nil {
		return
	}
	ev := log.Warn().Err(err).Str("store_op", op)
	if ctx != nil {
		if rid := GetRequestID(ctx); rid != "" {
			ev = ev.Str("request_id", rid)
		}
	}
	ev.Msg("best-effort store write failed")
}
