package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/registry/sqlstore/internal/postgresqueries"
	"github.com/vamsiramakrishnan/aiplex/internal/registry/sqlstore/internal/sqlitequeries"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

type resourceAdapter struct {
	s *Store
}

var _ resources.Store = (*resourceAdapter)(nil)

// The generated accessors keep SQL parameter and row types checked for each
// dialect; domain revision validation and error semantics remain in this adapter.
func resourceRecord(tenant, kind, id string, revision int64, spec string) (resources.Record, error) {
	if revision <= 0 {
		return resources.Record{}, fmt.Errorf("invalid persisted resource revision")
	}
	r := resources.Record{TenantID: tenant, Kind: kind, ID: id, Revision: uint64(revision), Spec: json.RawMessage(spec)}
	return r, r.Validate()
}
func (a *resourceAdapter) Get(ctx context.Context, tenant, kind, id string) (resources.Record, error) {
	var record resources.Record
	var err error
	if a.s.dialect == DialectPostgres {
		row, e := postgresqueries.New(a.s.db).GetResource(ctx, postgresqueries.GetResourceParams{TenantID: tenant, Kind: kind, ID: id})
		err = e
		if err == nil {
			record, err = resourceRecord(row.TenantID, row.Kind, row.ID, row.Revision, row.SpecJson)
		}
	} else {
		row, e := sqlitequeries.New(a.s.db).GetResource(ctx, sqlitequeries.GetResourceParams{TenantID: tenant, Kind: kind, ID: id})
		err = e
		if err == nil {
			record, err = resourceRecord(row.TenantID, row.Kind, row.ID, row.Revision, row.SpecJson)
		}
	}
	if scanErrNotFound(err) {
		return resources.Record{}, resources.ErrNotFound
	}
	return record, err
}
func (a *resourceAdapter) List(ctx context.Context, tenant, kind string) ([]resources.Record, error) {
	out := []resources.Record{}
	cursor := ""
	for {
		page, err := a.ListPage(ctx, tenant, kind, resources.Query{Limit: resources.MaxLimit, Cursor: cursor})
		if err != nil {
			return nil, err
		}
		out = append(out, page.Records...)
		if page.NextCursor == "" {
			return out, nil
		}
		cursor = page.NextCursor
	}
}
func (a *resourceAdapter) ListPage(ctx context.Context, tenant, kind string, q resources.Query) (resources.Page, error) {
	limit, after, err := resources.NormalizeQuery(tenant, kind, q)
	if err != nil {
		return resources.Page{}, err
	}
	page := resources.Page{Records: []resources.Record{}}
	add := func(t, k, id string, revision int64, spec string) error {
		record, err := resourceRecord(t, k, id, revision, spec)
		if err != nil {
			return err
		}
		page.Scanned++
		if len(page.Records) == limit {
			page.NextCursor = resources.EncodeCursor(tenant, kind, page.Records[len(page.Records)-1].ID)
			return nil
		}
		page.Records = append(page.Records, record)
		return nil
	}
	if a.s.dialect == DialectPostgres {
		rows, err := postgresqueries.New(a.s.db).ListResourcePage(ctx, postgresqueries.ListResourcePageParams{TenantID: tenant, Kind: kind, AfterID: after, PageLimit: int32(limit + 1)})
		if err != nil {
			return resources.Page{}, err
		}
		for _, row := range rows {
			if err = add(row.TenantID, row.Kind, row.ID, row.Revision, row.SpecJson); err != nil {
				return resources.Page{}, err
			}
		}
	} else {
		rows, err := sqlitequeries.New(a.s.db).ListResourcePage(ctx, sqlitequeries.ListResourcePageParams{TenantID: tenant, Kind: kind, AfterID: after, PageLimit: int64(limit + 1)})
		if err != nil {
			return resources.Page{}, err
		}
		for _, row := range rows {
			if err = add(row.TenantID, row.Kind, row.ID, row.Revision, row.SpecJson); err != nil {
				return resources.Page{}, err
			}
		}
	}
	return page, nil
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
		if curRev == math.MaxInt64 {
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
