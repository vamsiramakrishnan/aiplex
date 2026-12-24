package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

// sqliteQuota stores quota records in SQLite. The database has one connection,
// so its transactions already take turns.
type sqliteQuota struct{ db *sql.DB }

var _ quotaplex.Store = sqliteQuota{}

func (q sqliteQuota) Update(ctx context.Context, tenant string, fn func(quotaplex.Tx) error) error {
	return q.transact(ctx, tenant, false, fn)
}

func (q sqliteQuota) View(ctx context.Context, tenant string, fn func(quotaplex.Tx) error) error {
	return q.transact(ctx, tenant, true, fn)
}

func (q sqliteQuota) transact(ctx context.Context, tenant string, readOnly bool, fn func(quotaplex.Tx) error) error {
	if err := checkQuotaCall(tenant, fn); err != nil {
		return err
	}
	tx, err := q.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: readOnly})
	if err != nil {
		return err
	}
	return runWriteTx(tx, func(tx *sql.Tx) error {
		backend := sqliteQuotaTx{ctx: ctx, tx: tx, tenant: tenant}
		rows := newQuotaRows(backend)
		view := newQuotaTx(ctx, tenant, rows)
		view.readOnly = readOnly
		if err := view.run(fn); err != nil {
			return err
		}
		view.apply()
		return backend.write(rows.changes())
	})
}

type sqliteQuotaTx struct {
	ctx    context.Context
	tx     *sql.Tx
	tenant string
}

func (q sqliteQuotaTx) load(keys []quotaplex.Key, each func(quotaplex.Record) error) error {
	byKind := make(map[string][]any)
	for _, key := range keys {
		byKind[key.Kind] = append(byKind[key.Kind], key.ID)
	}
	for kind, ids := range byKind {
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
		query := `SELECT id, value_json FROM quota_records WHERE tenant_id = ? AND kind = ? AND id IN (` + placeholders + `)`
		if err := q.query(kind, each, query, append([]any{q.tenant, kind}, ids...)...); err != nil {
			return err
		}
	}
	return nil
}

func (q sqliteQuotaTx) scan(kind, after string, limit int, each func(quotaplex.Record) error) error {
	return q.query(kind, each,
		`SELECT id, value_json FROM quota_records WHERE tenant_id = ? AND kind = ? AND id > ? ORDER BY id LIMIT ?`,
		q.tenant, kind, after, limit)
}

func (q sqliteQuotaTx) query(kind string, each func(quotaplex.Record) error, query string, args ...any) error {
	rows, err := q.tx.QueryContext(q.ctx, query, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		record := quotaplex.Record{Kind: kind}
		var value string
		if err := rows.Scan(&record.ID, &value); err != nil {
			return err
		}
		record.Value = json.RawMessage(value)
		if err := each(record); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (q sqliteQuotaTx) write(changes quotaChanges) error {
	for _, r := range changes.insert {
		if _, err := q.tx.ExecContext(q.ctx, `INSERT INTO quota_records (tenant_id, kind, id, value_json) VALUES (?, ?, ?, ?)`, q.tenant, r.Kind, r.ID, string(r.Value)); err != nil {
			return err
		}
	}
	for _, r := range changes.update {
		if _, err := q.tx.ExecContext(q.ctx, `UPDATE quota_records SET value_json = ? WHERE tenant_id = ? AND kind = ? AND id = ?`, string(r.Value), q.tenant, r.Kind, r.ID); err != nil {
			return err
		}
	}
	for _, r := range changes.remove {
		if _, err := q.tx.ExecContext(q.ctx, `DELETE FROM quota_records WHERE tenant_id = ? AND kind = ? AND id = ?`, q.tenant, r.Kind, r.ID); err != nil {
			return err
		}
	}
	return nil
}
