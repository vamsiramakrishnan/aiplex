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

var (
	_ resources.Store             = (*resourceAdapter)(nil)
	_ resources.BatchPutter       = (*resourceAdapter)(nil)
	_ resources.KindFingerprinter = (*resourceAdapter)(nil)
)

func (a *resourceAdapter) KindFingerprints(ctx context.Context, tenant string) (map[string]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rows, err := a.s.db.QueryContext(
		ctx,
		a.s.rebind(`SELECT kind, COUNT(*), COALESCE(SUM(revision), 0), COALESCE(SUM(deleted), 0), COALESCE(MAX(updated_at_ns), 0) FROM module_resources WHERE tenant_id = ? GROUP BY kind`),
		tenant,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make(map[string]string)
	for rows.Next() {
		var kind string
		var count, sumRev, sumDel, maxUpdated int64
		if err := rows.Scan(&kind, &count, &sumRev, &sumDel, &maxUpdated); err != nil {
			return nil, err
		}
		out[kind] = fmt.Sprintf("%d:%d:%d:%d", count, sumRev, sumDel, maxUpdated)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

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
	if scanErrNotFound(err) || isUnstorableText(err) {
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
			page.NextCursor = resources.EncodeCursorWithPrefix(tenant, kind, q.Prefix, page.Records[len(page.Records)-1].ID)
			return nil
		}
		page.Records = append(page.Records, record)
		return nil
	}
	if q.Prefix != "" {
		col := "id"
		if a.s.dialect == DialectPostgres {
			col = `id COLLATE "C"`
		}
		upper, hasUpper := resources.PrefixUpperBound(q.Prefix)
		query := fmt.Sprintf(
			`SELECT tenant_id, kind, id, revision, spec_json FROM module_resources WHERE tenant_id = ? AND kind = ? AND deleted = 0 AND %s > ? AND %s >= ?`,
			col, col,
		)
		args := []any{tenant, kind, after, q.Prefix}
		if hasUpper {
			query += fmt.Sprintf(` AND %s < ?`, col)
			args = append(args, upper)
		}
		query += fmt.Sprintf(` ORDER BY %s ASC LIMIT ?`, col)
		args = append(args, limit+1)
		rows, qerr := a.s.db.QueryContext(ctx, a.s.rebind(query), args...)
		if qerr != nil {
			return resources.Page{}, qerr
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var t, k, id, spec string
			var revision int64
			if err := rows.Scan(&t, &k, &id, &revision, &spec); err != nil {
				return resources.Page{}, err
			}
			if err := add(t, k, id, revision, spec); err != nil {
				return resources.Page{}, err
			}
		}
		if err := rows.Err(); err != nil {
			return resources.Page{}, err
		}
		return page, nil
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

const maxResourceBatchChunk = 250

func (a *resourceAdapter) Put(ctx context.Context, rec resources.Record, expected uint64) (resources.Record, error) {
	if err := ctx.Err(); err != nil {
		return resources.Record{}, err
	}
	if err := rec.Validate(); err != nil {
		return resources.Record{}, err
	}
	var saved resources.Record
	err := a.s.withWriteTx(ctx, true, func(tx *sql.Tx) error {
		var err error
		saved, err = a.putResourceInTx(ctx, tx, rec, expected, time.Now().UTC().UnixNano())
		return err
	})
	if err != nil {
		return resources.Record{}, err
	}
	return saved, nil
}

func (a *resourceAdapter) PutBatch(ctx context.Context, items []resources.BatchPutItem) ([]resources.BatchPutResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	results := make([]resources.BatchPutResult, len(items))
	if len(items) == 0 {
		return results, nil
	}
	for start := 0; start < len(items); start += maxResourceBatchChunk {
		end := start + maxResourceBatchChunk
		if end > len(items) {
			end = len(items)
		}
		chunkRes, err := a.putBatchChunk(ctx, items[start:end])
		if err != nil {
			return nil, err
		}
		copy(results[start:end], chunkRes)
	}
	return results, nil
}

func (a *resourceAdapter) putBatchChunk(ctx context.Context, chunk []resources.BatchPutItem) ([]resources.BatchPutResult, error) {
	var chunkResults []resources.BatchPutResult
	err := a.s.withWriteTx(ctx, true, func(tx *sql.Tx) error {
		chunkResults = make([]resources.BatchPutResult, len(chunk))
		now := time.Now().UTC().UnixNano()
		for i, item := range chunk {
			if err := item.Record.Validate(); err != nil {
				chunkResults[i] = resources.BatchPutResult{Err: err}
				continue
			}
			sp := fmt.Sprintf("sp_%d", i)
			if _, err := tx.ExecContext(ctx, "SAVEPOINT "+sp); err != nil {
				return err
			}
			saved, err := a.putResourceInTx(ctx, tx, item.Record, item.Expected, now)
			if err != nil {
				if isRetryablePGError(err) {
					return err
				}
				if _, rbErr := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT "+sp); rbErr != nil {
					return rbErr
				}
				if _, relErr := tx.ExecContext(ctx, "RELEASE SAVEPOINT "+sp); relErr != nil {
					return relErr
				}
				chunkResults[i] = resources.BatchPutResult{Err: err}
				continue
			}
			if _, relErr := tx.ExecContext(ctx, "RELEASE SAVEPOINT "+sp); relErr != nil {
				return relErr
			}
			chunkResults[i] = resources.BatchPutResult{Record: saved}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return chunkResults, nil
}

func (a *resourceAdapter) putResourceInTx(ctx context.Context, tx *sql.Tx, rec resources.Record, expected uint64, now int64) (resources.Record, error) {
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
		return resources.Record{}, err
	}

	// Tombstone semantics: recreating a deleted identity requires expected=0
	// and advances revision monotonically so earlier ETags are never reused.
	if (exists && deleted != 0 && expected != 0) || ((!exists || deleted == 0) && uint64(curRev) != expected) {
		return resources.Record{}, resources.ErrConflict
	}
	if curRev == math.MaxInt64 {
		return resources.Record{}, resources.ErrConflict
	}
	nextRev := curRev + 1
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
		return resources.Record{}, err
	}
	saved := rec
	saved.Revision = uint64(nextRev)
	saved.Spec = append(json.RawMessage(nil), rec.Spec...)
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

func (a *resourceAdapter) ApplyBatch(ctx context.Context, tenant, kind string, ops []resources.BatchOp) ([]resources.Record, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(ops) > resources.MaxBatchChunkOps {
		return nil, fmt.Errorf("batch size %d exceeds max chunk ops %d", len(ops), resources.MaxBatchChunkOps)
	}
	if err := resources.ValidateBatchOps(tenant, kind, ops); err != nil {
		return nil, err
	}
	if len(ops) == 0 {
		return []resources.Record{}, nil
	}

	// Sort indices by resource ID to eliminate deadlock cycles across concurrent batch writers.
	order := make([]int, len(ops))
	for i := range ops {
		order[i] = i
	}
	sortIndicesByID(order, ops)

	out := make([]resources.Record, len(ops))
	err := a.s.withWriteTx(ctx, true, func(tx *sql.Tx) error {
		now := time.Now().UTC().UnixNano()
		for _, idx := range order {
			op := ops[idx]
			id := op.Record.ID
			var curRev int64
			var deleted int
			err := tx.QueryRowContext(
				ctx,
				a.s.rebind(`SELECT revision, deleted FROM module_resources WHERE tenant_id = ? AND kind = ? AND id = ?`),
				tenant, kind, id,
			).Scan(&curRev, &deleted)
			exists := true
			if scanErrNotFound(err) {
				exists = false
				curRev = 0
				deleted = 0
			} else if err != nil {
				return err
			}

			if op.Delete {
				if !exists || deleted != 0 {
					if !op.Unconditional {
						return resources.ErrNotFound
					}
					out[idx] = resources.Record{TenantID: tenant, Kind: kind, ID: id}
					continue
				}
				if !op.Unconditional && uint64(curRev) != op.Expected {
					return resources.ErrConflict
				}
				if _, err := tx.ExecContext(
					ctx,
					a.s.rebind(`UPDATE module_resources SET deleted = 1, spec_json = 'null', updated_at_ns = ? WHERE tenant_id = ? AND kind = ? AND id = ?`),
					now, tenant, kind, id,
				); err != nil {
					return err
				}
				out[idx] = resources.Record{TenantID: tenant, Kind: kind, ID: id, Revision: uint64(curRev)}
				continue
			}

			if !op.Unconditional {
				if (exists && deleted != 0 && op.Expected != 0) || ((!exists || deleted == 0) && uint64(curRev) != op.Expected) {
					return resources.ErrConflict
				}
			}
			if curRev == math.MaxInt64 {
				return resources.ErrConflict
			}
			nextRev := curRev + 1
			specStr := string(op.Record.Spec)
			if exists {
				_, err = tx.ExecContext(
					ctx,
					a.s.rebind(`UPDATE module_resources SET revision = ?, deleted = 0, spec_json = ?, updated_at_ns = ? WHERE tenant_id = ? AND kind = ? AND id = ?`),
					nextRev, specStr, now, tenant, kind, id,
				)
			} else {
				_, err = tx.ExecContext(
					ctx,
					a.s.rebind(`INSERT INTO module_resources (tenant_id, kind, id, revision, deleted, spec_json, updated_at_ns) VALUES (?, ?, ?, ?, 0, ?, ?)`),
					tenant, kind, id, nextRev, specStr, now,
				)
			}
			if isUniqueViolation(err) {
				// Another transaction created this ID after the initial read.
				return resources.ErrConflict
			}
			if err != nil {
				return err
			}
			saved := op.Record
			saved.Revision = uint64(nextRev)
			saved.Spec = append(json.RawMessage(nil), op.Record.Spec...)
			out[idx] = saved
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func sortIndicesByID(order []int, ops []resources.BatchOp) {
	for i := 1; i < len(order); i++ {
		cur := order[i]
		j := i - 1
		for j >= 0 && ops[order[j]].Record.ID > ops[cur].Record.ID {
			order[j+1] = order[j]
			j--
		}
		order[j+1] = cur
	}
}

var _ resources.BatchStore = (*resourceAdapter)(nil)
