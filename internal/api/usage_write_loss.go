package api

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

var (
	bestEffortStoreWriteFailures atomic.Int64
	leaseFinishFailures          atomic.Int64
)

// BestEffortStoreWriteFailures returns the process-wide count of non-fatal
// store writes that failed and were logged via bestEffortStoreWrite.
func BestEffortStoreWriteFailures() int64 {
	return bestEffortStoreWriteFailures.Load()
}

// LeaseFinishFailures returns the process-wide count of quota lease
// settlements that returned an error from finishLease.
func LeaseFinishFailures() int64 {
	return leaseFinishFailures.Load()
}

// finishLease settles a quota lease with a detached cleanup timeout, counting
// and logging any failure with bounded identifiers rather than dropping it.
func finishLease(ctx context.Context, plane string, lease execution.Lease, result execution.Result) error {
	if lease == nil {
		return nil
	}
	finCtx, cancel := execution.CleanupContext(ctx, 5*time.Second)
	defer cancel()
	err := lease.Finish(finCtx, result)
	if err == nil {
		return nil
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
	return err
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

// bestEffortStoreWrite logs a non-fatal store write failure once and counts it
// rather than discarding the error silently with a bare `_ =`.
func bestEffortStoreWrite(ctx context.Context, op string, err error) {
	if err == nil {
		return
	}
	bestEffortStoreWriteFailures.Add(1)
	ev := log.Warn().Err(err).Str("store_op", op)
	if ctx != nil {
		if rid := GetRequestID(ctx); rid != "" {
			ev = ev.Str("request_id", rid)
		}
	}
	ev.Msg("best-effort store write failed")
}
