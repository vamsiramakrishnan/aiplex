package sqlstore

import (
	"context"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

var _ resources.NonceStore = (*resourceAdapter)(nil)

func (a *resourceAdapter) ClaimOnce(ctx context.Context, tenant, namespace, nonce string, retainUntil time.Time) (bool, error) {
	key, deadline, err := resources.NonceKey(tenant, namespace, nonce, retainUntil)
	if err != nil {
		return false, err
	}
	// Sweep bounded batches on the first and every 64th attempt thereafter.
	// This drains even a backlog faster than new claims without a scheduler.
	if a.s.nonceAttempts.Add(1)%64 == 1 {
		if err := a.s.pruneNonces(ctx); err != nil {
			return false, err
		}
	}
	result, err := a.s.db.ExecContext(ctx, a.s.rebind(
		`INSERT INTO aiplex_nonces (id, expires_at_us) VALUES (?, ?) ON CONFLICT (id) DO NOTHING`),
		key, deadline.UnixMicro())
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1 && err == nil, err
}

func (s *Store) pruneNonces(ctx context.Context) error {
	q := `DELETE FROM aiplex_nonces WHERE id IN (
		SELECT id FROM aiplex_nonces WHERE expires_at_us <= ? ORDER BY expires_at_us LIMIT 256`
	if s.dialect == DialectPostgres {
		q += " FOR UPDATE SKIP LOCKED"
	}
	_, err := s.db.ExecContext(ctx, s.rebind(q+")"), time.Now().UnixMicro())
	return err
}
