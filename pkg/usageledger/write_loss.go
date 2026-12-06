package usageledger

import (
	"context"
	"errors"
	"sync"
)

// Sentinel errors wrapped by Recorder so write-failure telemetry classifies
// build errors and panics distinctly from storage failures.
var (
	ErrBuildFailed   = errors.New("usage record build failed")
	ErrWritePanicked = errors.New("usage record write panicked")
)

// Bounded write-failure reason labels for telemetry and logging.
const (
	WriteFailureStoreError = "store_error"
	WriteFailureTimeout    = "timeout"
	WriteFailureConflict   = "conflict"
	WriteFailureInvalid    = "invalid"
	WriteFailureBuildError = "build_error"
	WriteFailurePanic      = "panic"
)

// ClassifyWriteError maps a usage-record write error to a bounded reason label.
func ClassifyWriteError(err error) string {
	switch {
	case err == nil:
		return WriteFailureStoreError
	case errors.Is(err, ErrWritePanicked):
		return WriteFailurePanic
	case errors.Is(err, ErrBuildFailed):
		return WriteFailureBuildError
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return WriteFailureTimeout
	case errors.Is(err, ErrConflict):
		return WriteFailureConflict
	case errors.Is(err, ErrInvalid):
		return WriteFailureInvalid
	default:
		return WriteFailureStoreError
	}
}

// WriteLossTracker records in-process usage-ledger write failures per tenant
// so summaries can disclose known write loss rather than silently undercounting.
type WriteLossTracker struct {
	mu       sync.RWMutex
	byTenant map[string]int64
	total    int64
}

// NewWriteLossTracker creates an empty write-loss tracker.
func NewWriteLossTracker() *WriteLossTracker {
	return &WriteLossTracker{byTenant: make(map[string]int64)}
}

// RecordFailure increments the known write-failure counter for tenantID.
// A nil receiver is a no-op.
func (t *WriteLossTracker) RecordFailure(tenantID string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	if t.byTenant == nil {
		t.byTenant = make(map[string]int64)
	}
	t.byTenant[tenantID]++
	t.total++
	t.mu.Unlock()
}

// Count returns the number of usage-record write failures known for tenantID
// (plus any unscoped failures whose tenant could not be determined).
func (t *WriteLossTracker) Count(tenantID string) int64 {
	if t == nil {
		return 0
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	n := t.byTenant[tenantID]
	if tenantID != "" {
		n += t.byTenant[""]
	}
	return n
}

// Total returns the total number of known write failures across all tenants.
func (t *WriteLossTracker) Total() int64 {
	if t == nil {
		return 0
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.total
}
