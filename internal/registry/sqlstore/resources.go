package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

type resourceAdapter struct {
	s *Store
}

var _ resources.Store = (*resourceAdapter)(nil)

func (a *resourceAdapter) Get(ctx context.Context, tenant, kind, id string) (resources.Record, error) {
	if err := ctx.Err(); err != nil {
		return resources.Record{}, err
	}
	var rev int64
	var deleted int
	var spec string
	err := a.s.db.QueryRowContext(
		ctx,
		a.s.rebind(`SELECT revision, deleted, spec_json FROM module_resources WHERE tenant_id = ? AND kind = ? AND id = ?`),
		tenant, kind, id,
	).Scan(&rev, &deleted, &spec)
	if scanErrNotFound(err) || deleted != 0 {
		if err != nil && !scanErrNotFound(err) {
			return resources.Record{}, err
		}
		return resources.Record{}, resources.ErrNotFound
	}
	if err != nil {
		return resources.Record{}, err
	}
	return resources.Record{
		TenantID: tenant,
		Kind:     kind,
		ID:       id,
		Revision: uint64(rev),
		Spec:     json.RawMessage(spec),
	}, nil
}

func (a *resourceAdapter) List(ctx context.Context, tenant, kind string) ([]resources.Record, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rows, err := a.s.db.QueryContext(
		ctx,
		a.s.rebind(`SELECT id, revision, spec_json FROM module_resources WHERE tenant_id = ? AND kind = ? AND deleted = 0 ORDER BY id ASC`),
		tenant, kind,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []resources.Record{}
	for rows.Next() {
		var id, spec string
		var rev int64
		if err := rows.Scan(&id, &rev, &spec); err != nil {
			return nil, err
		}
		out = append(out, resources.Record{
			TenantID: tenant,
			Kind:     kind,
			ID:       id,
			Revision: uint64(rev),
			Spec:     json.RawMessage(spec),
		})
	}
	return out, rows.Err()
}

func (a *resourceAdapter) Put(ctx context.Context, rec resources.Record, expected uint64) (resources.Record, error) {
	if err := ctx.Err(); err != nil {
		return resources.Record{}, err
	}
	if err := rec.Validate(); err != nil {
		return resources.Record{}, err
	}
	var saved resources.Record
	err := a.s.withWriteTx(ctx, true, func(tx *sql.Tx) error {
		var curRev int64
		var deleted int
		err := tx.QueryRowContext(
			ctx,
			a.s.rebind(`SELECT revision, deleted FROM module_resources WHERE tenant_id = ? AND kind = ? AND id = ?`),
			rec.TenantID, rec.Kind, rec.ID,
		).Scan(&curRev, &deleted)
		exists := true
		if scanErrNotFound(err) {
			exists = false
			curRev = 0
			deleted = 0
		} else if err != nil {
			return err
		}

		// Tombstone semantics: recreating a deleted identity requires expected=0
		// and advances revision monotonically so earlier ETags are never reused.
		if (exists && deleted != 0 && expected != 0) || ((!exists || deleted == 0) && uint64(curRev) != expected) {
			return resources.ErrConflict
		}
		if curRev >= math.MaxInt64 {
			return resources.ErrConflict
		}
		nextRev := curRev + 1
		now := time.Now().UTC().UnixNano()
		specStr := string(rec.Spec)
		if exists {
			_, err = tx.ExecContext(
				ctx,
				a.s.rebind(`UPDATE module_resources SET revision = ?, deleted = 0, spec_json = ?, updated_at_ns = ? WHERE tenant_id = ? AND kind = ? AND id = ?`),
				nextRev, specStr, now, rec.TenantID, rec.Kind, rec.ID,
			)
		} else {
			_, err = tx.ExecContext(
				ctx,
				a.s.rebind(`INSERT INTO module_resources (tenant_id, kind, id, revision, deleted, spec_json, updated_at_ns) VALUES (?, ?, ?, ?, 0, ?, ?)`),
				rec.TenantID, rec.Kind, rec.ID, nextRev, specStr, now,
			)
		}
		if err != nil {
			return err
		}
		saved = rec
		saved.Revision = uint64(nextRev)
		saved.Spec = append(json.RawMessage(nil), rec.Spec...)
		return nil
	})
	if err != nil {
		return resources.Record{}, err
	}
	return saved, nil
}

func (a *resourceAdapter) Delete(ctx context.Context, tenant, kind, id string, expected uint64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.s.withWriteTx(ctx, true, func(tx *sql.Tx) error {
		var curRev int64
		var deleted int
		err := tx.QueryRowContext(
			ctx,
			a.s.rebind(`SELECT revision, deleted FROM module_resources WHERE tenant_id = ? AND kind = ? AND id = ?`),
			tenant, kind, id,
		).Scan(&curRev, &deleted)
		if scanErrNotFound(err) || deleted != 0 {
			if err != nil && !scanErrNotFound(err) {
				return err
			}
			return resources.ErrNotFound
		}
		if err != nil {
			return err
		}
		if uint64(curRev) != expected {
			return resources.ErrConflict
		}
		_, err = tx.ExecContext(
			ctx,
			a.s.rebind(`UPDATE module_resources SET deleted = 1, spec_json = 'null', updated_at_ns = ? WHERE tenant_id = ? AND kind = ? AND id = ?`),
			time.Now().UTC().UnixNano(), tenant, kind, id,
		)
		return err
	})
}
