package api

import (
	"context"
	"sync/atomic"

	"github.com/rs/zerolog/log"

	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

var bestEffortStoreWriteFailures atomic.Int64

// BestEffortStoreWriteFailures returns the process-wide count of non-fatal
// store writes that failed and were logged via bestEffortStoreWrite.
func BestEffortStoreWriteFailures() int64 {
	return bestEffortStoreWriteFailures.Load()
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
