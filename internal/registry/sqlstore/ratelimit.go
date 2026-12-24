package sqlstore

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"
)

// CallerWindows counts each caller's requests in windows shared by the
// replicas on this database. Its rows are disposable: losing them opens new
// windows and nothing else.
type CallerWindows struct {
	store  *Store
	counts atomic.Uint64
}

// CallerWindows returns a request counter on this store.
func (s *Store) CallerWindows() *CallerWindows { return &CallerWindows{store: s} }

// Replicas pass their own clocks. A window opened less than one length before
// or after now is the current one, so replicas a little apart share a window
// and a clock that steps back does not keep an old one open.
const countRequestSQL = `INSERT INTO aiplex_caller_windows AS w (caller_key, opened_at_us, requests) VALUES (?, ?, 1)
	ON CONFLICT (caller_key) DO UPDATE SET
		requests = CASE WHEN w.opened_at_us > ? AND w.opened_at_us < ? THEN w.requests + 1 ELSE 1 END,
		opened_at_us = CASE WHEN w.opened_at_us > ? AND w.opened_at_us < ? THEN w.opened_at_us ELSE excluded.opened_at_us END
	RETURNING requests, opened_at_us`

// CountRequest adds one request to the caller's current window, or opens one
// at now, and returns the requests in it and when it opened.
func (c *CallerWindows) CountRequest(ctx context.Context, callerKey string, now time.Time, window time.Duration) (int64, time.Time, error) {
	after, before := now.Add(-window).UnixMicro(), now.Add(window).UnixMicro()
	var requests, opened int64
	err := c.store.db.QueryRowContext(ctx, c.store.rebind(countRequestSQL),
		callerKey, now.UnixMicro(), after, before, after, before).Scan(&requests, &opened)
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("count caller request: %w", err)
	}
	// Sweep on the first and every 256th count. A count adds at most one row
	// and a sweep removes up to 512, so a backlog always drains. The count
	// stands whether or not the sweep succeeds.
	if c.counts.Add(1)%256 == 1 {
		_ = c.sweep(ctx, now.Add(-2*window))
	}
	return requests, time.UnixMicro(opened), nil
}

// sweep deletes a batch of windows that opened before cutoff. Replicas can
// sweep at the same time: PostgreSQL skips rows another one holds.
func (c *CallerWindows) sweep(ctx context.Context, cutoff time.Time) error {
	q := `DELETE FROM aiplex_caller_windows WHERE caller_key IN (
		SELECT caller_key FROM aiplex_caller_windows WHERE opened_at_us < ? ORDER BY opened_at_us LIMIT 512`
	if c.store.dialect == DialectPostgres {
		q += " FOR UPDATE SKIP LOCKED"
	}
	_, err := c.store.db.ExecContext(ctx, c.store.rebind(q+")"), cutoff.UnixMicro())
	return err
}
