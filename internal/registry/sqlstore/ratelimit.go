package sqlstore

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

// RateLimiter provides a shared multi-replica fixed-window caller rate limiter
// backed by SQLite or PostgreSQL (AIPLEX_RATE_LIMIT_BACKEND=store).
type RateLimiter struct {
	store    *Store
	initOnce sync.Once
	initErr  error
	ops      atomic.Uint64
}

// RateLimiter returns a store-backed shared rate limiter for multi-replica
// deployments. The backing table is created lazily on first use.
func (s *Store) RateLimiter() *RateLimiter {
	if s == nil || s.db == nil {
		return nil
	}
	return &RateLimiter{store: s}
}

func (r *RateLimiter) ensureTable(ctx context.Context) error {
	r.initOnce.Do(func() {
		_, r.initErr = r.store.db.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS aiplex_rate_limits (
	bucket_key TEXT NOT NULL,
	window_start BIGINT NOT NULL,
	count BIGINT NOT NULL,
	PRIMARY KEY (bucket_key, window_start)
)`)
	})
	return r.initErr
}

// Allow increments the fixed-window counter for bucketKey and reports whether
// the request is within requestsPerMinute.
func (r *RateLimiter) Allow(ctx context.Context, bucketKey string, requestsPerMinute int, now time.Time) (bool, error) {
	if r == nil || r.store == nil || r.store.db == nil || requestsPerMinute <= 0 {
		return true, nil
	}
	if err := r.ensureTable(ctx); err != nil {
		return false, fmt.Errorf("init rate limit table: %w", err)
	}
	winStart := now.UTC().Truncate(time.Minute).Unix()
	var count int64
	var q string
	if r.store.dialect == DialectPostgres {
		q = `INSERT INTO aiplex_rate_limits (bucket_key, window_start, count)
VALUES ($1, $2, 1)
ON CONFLICT (bucket_key, window_start)
DO UPDATE SET count = aiplex_rate_limits.count + 1
RETURNING count`
	} else {
		q = `INSERT INTO aiplex_rate_limits (bucket_key, window_start, count)
VALUES (?, ?, 1)
ON CONFLICT (bucket_key, window_start)
DO UPDATE SET count = aiplex_rate_limits.count + 1
RETURNING count`
	}
	if err := r.store.db.QueryRowContext(ctx, q, bucketKey, winStart).Scan(&count); err != nil {
		return false, fmt.Errorf("update rate limit bucket: %w", err)
	}
	if r.ops.Add(1)%256 == 0 {
		cutoff := winStart - 120
		var del string
		if r.store.dialect == DialectPostgres {
			del = `DELETE FROM aiplex_rate_limits WHERE window_start < $1`
		} else {
			del = `DELETE FROM aiplex_rate_limits WHERE window_start < ?`
		}
		_, _ = r.store.db.ExecContext(ctx, del, cutoff)
	}
	return count <= int64(requestsPerMinute), nil
}
