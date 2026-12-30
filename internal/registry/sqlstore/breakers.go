package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// breakerKept is how long a row stays after its deadline has passed, so that
// replicas whose clocks run a little apart still read it.
const breakerKept = time.Hour

// BreakerStates holds the open circuit breakers shared by the replicas on this
// database: for each key, the time until which it is open. Its rows are
// disposable: losing them makes each replica find the outage again.
type BreakerStates struct{ store *Store }

// BreakerStates returns the shared breaker table on this store.
func (s *Store) BreakerStates() *BreakerStates { return &BreakerStates{store: s} }

// OpenUntil returns the deadline of the key's open breaker, or the zero time if
// none is recorded. The deadline can be in the past.
func (b *BreakerStates) OpenUntil(ctx context.Context, key string) (time.Time, error) {
	var until int64
	err := b.store.db.QueryRowContext(ctx,
		b.store.rebind(`SELECT open_until_us FROM aiplex_breaker_states WHERE breaker_key = ?`), key).Scan(&until)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("read breaker state: %w", err)
	}
	return time.UnixMicro(until), nil
}

// SetOpen records that the key's breaker is open until the given time. It
// replaces any earlier deadline, so the next open corrects a wrong row.
func (b *BreakerStates) SetOpen(ctx context.Context, key string, until time.Time) error {
	_, err := b.store.db.ExecContext(ctx, b.store.rebind(`INSERT INTO aiplex_breaker_states (breaker_key, open_until_us) VALUES (?, ?)
		ON CONFLICT (breaker_key) DO UPDATE SET open_until_us = excluded.open_until_us`), key, until.UnixMicro())
	if err != nil {
		return fmt.Errorf("write breaker state: %w", err)
	}
	// Sweep long-expired rows. The write stands whether or not this succeeds.
	_, _ = b.store.db.ExecContext(ctx, b.store.rebind(`DELETE FROM aiplex_breaker_states WHERE open_until_us < ?`),
		time.Now().Add(-breakerKept).UnixMicro())
	return nil
}

// Clear removes the key's row. A key without one is not an error.
func (b *BreakerStates) Clear(ctx context.Context, key string) error {
	_, err := b.store.db.ExecContext(ctx, b.store.rebind(`DELETE FROM aiplex_breaker_states WHERE breaker_key = ?`), key)
	if err != nil {
		return fmt.Errorf("clear breaker state: %w", err)
	}
	return nil
}
