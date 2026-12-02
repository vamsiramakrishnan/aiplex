package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

type quotaAdapter struct {
	s *Store
}

var _ quotaplex.Store = (*quotaAdapter)(nil)

func (a *quotaAdapter) Update(ctx context.Context, tenant string, fn func(quotaplex.Tx) error) error {
	if err := quotaplex.ValidateStoreCoordinate(tenant, "k", "id"); err != nil {
		return err
	}
	if fn == nil {
		return fmt.Errorf("quota update callback required")
	}
	return a.s.withWriteTx(ctx, true, func(tx *sql.Tx) error {
		qtx := newSQLQuotaTx(ctx, a.s, tx, tenant, false)
		defer func() { qtx.closed = true }()
		if err := fn(qtx); err != nil {
			return err
		}
		if qtx.abortErr != nil {
			return qtx.abortErr
		}
		return qtx.flush()
	})
}

func (a *quotaAdapter) View(ctx context.Context, tenant string, fn func(quotaplex.Tx) error) error {
	if err := quotaplex.ValidateStoreCoordinate(tenant, "k", "id"); err != nil {
		return err
	}
	if fn == nil {
		return fmt.Errorf("quota view callback required")
	}
	if a.s.dialect == DialectSQLite {
		a.s.sqliteMu.Lock()
		defer a.s.sqliteMu.Unlock()
	}
	opts := &sql.TxOptions{ReadOnly: true}
	if a.s.dialect == DialectPostgres {
		opts.Isolation = sql.LevelRepeatableRead
	}
	tx, err := a.s.db.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	qtx := newSQLQuotaTx(ctx, a.s, tx, tenant, true)
	defer func() { qtx.closed = true }()
	if err := fn(qtx); err != nil {
		return err
	}
	if qtx.abortErr != nil {
		return qtx.abortErr
	}
	return nil
}

type quotaStage struct {
	deleted bool
	value   json.RawMessage
}

type sqlQuotaTx struct {
	ctx       context.Context
	s         *Store
	tx        *sql.Tx
	tenant    string
	readOnly  bool
	closed    bool
	abortErr  error
	readCache map[quotaplex.Key]json.RawMessage // nil value means known absent
	staged    map[quotaplex.Key]quotaStage
	readBytes int
}

func newSQLQuotaTx(ctx context.Context, s *Store, tx *sql.Tx, tenant string, readOnly bool) *sqlQuotaTx {
	return &sqlQuotaTx{
		ctx:       ctx,
		s:         s,
		tx:        tx,
		tenant:    tenant,
		readOnly:  readOnly,
		readCache: make(map[quotaplex.Key]json.RawMessage),
		staged:    make(map[quotaplex.Key]quotaStage),
	}
}

func (t *sqlQuotaTx) fail(err error) error {
	if err != nil && !errors.Is(err, quotaplex.ErrNotFound) && t.abortErr == nil {
		t.abortErr = err
	}
	return err
}

func (t *sqlQuotaTx) checkOpen() error {
	if t.closed {
		return t.fail(quotaplex.ErrTransactionClosed)
	}
	if err := t.ctx.Err(); err != nil {
		return t.fail(err)
	}
	return nil
}

func (t *sqlQuotaTx) totalTouched() int {
	seen := make(map[quotaplex.Key]struct{}, len(t.readCache)+len(t.staged))
	for k := range t.readCache {
		seen[k] = struct{}{}
	}
	for k := range t.staged {
		seen[k] = struct{}{}
	}
	return len(seen)
}

func (t *sqlQuotaTx) stagedBytes() int {
	sum := 0
	for _, st := range t.staged {
		if !st.deleted {
			sum += len(st.value)
		}
	}
	return sum
}

func (t *sqlQuotaTx) Prefetch(keys []quotaplex.Key) error {
	if err := t.checkOpen(); err != nil {
		return err
	}
	toFetch := make([]quotaplex.Key, 0, len(keys))
	seen := make(map[quotaplex.Key]struct{}, len(keys))
	for _, k := range keys {
		if err := quotaplex.ValidateStoreCoordinate(t.tenant, k.Kind, k.ID); err != nil {
			return t.fail(err)
		}
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		if _, cached := t.readCache[k]; cached {
			continue
		}
		if _, staged := t.staged[k]; staged {
			continue
		}
		toFetch = append(toFetch, k)
	}
	if len(toFetch) == 0 {
		return nil
	}
	if t.totalTouched()+len(toFetch) > quotaplex.MaxTransactionRecords {
		return t.fail(quotaplex.ErrTransactionLimit)
	}
	// Group by kind for compact IN queries.
	byKind := make(map[string][]string)
	for _, k := range toFetch {
		byKind[k.Kind] = append(byKind[k.Kind], k.ID)
		t.readCache[k] = nil
	}
	for kind, ids := range byKind {
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
		args := make([]any, 0, len(ids)+2)
		args = append(args, t.tenant, kind)
		for _, id := range ids {
			args = append(args, id)
		}
		q := t.s.rebind(`SELECT id, value_json FROM quota_records WHERE tenant_id = ? AND kind = ? AND id IN (` + placeholders + `)`)
		rows, err := t.tx.QueryContext(t.ctx, q, args...)
		if err != nil {
			return t.fail(err)
		}
		for rows.Next() {
			var id, val string
			if err := rows.Scan(&id, &val); err != nil {
				_ = rows.Close()
				return t.fail(err)
			}
			raw := json.RawMessage(val)
			t.readBytes += len(raw)
			if t.readBytes+t.stagedBytes() > quotaplex.MaxTransactionBytes {
				_ = rows.Close()
				return t.fail(quotaplex.ErrTransactionLimit)
			}
			t.readCache[quotaplex.Key{Kind: kind, ID: id}] = raw
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return t.fail(err)
		}
		_ = rows.Close()
	}
	return nil
}

func (t *sqlQuotaTx) loadRaw(kind, id string) (json.RawMessage, bool, error) {
	k := quotaplex.Key{Kind: kind, ID: id}
	if st, ok := t.staged[k]; ok {
		if st.deleted {
			return nil, false, nil
		}
		return st.value, true, nil
	}
	if raw, cached := t.readCache[k]; cached {
		if raw == nil {
			return nil, false, nil
		}
		return raw, true, nil
	}
	if t.totalTouched()+1 > quotaplex.MaxTransactionRecords {
		return nil, false, t.fail(quotaplex.ErrTransactionLimit)
	}
	var val string
	err := t.tx.QueryRowContext(
		t.ctx,
		t.s.rebind(`SELECT value_json FROM quota_records WHERE tenant_id = ? AND kind = ? AND id = ?`),
		t.tenant, kind, id,
	).Scan(&val)
	if scanErrNotFound(err) {
		t.readCache[k] = nil
		return nil, false, nil
	}
	if err != nil {
		return nil, false, t.fail(err)
	}
	raw := json.RawMessage(val)
	t.readBytes += len(raw)
	if t.readBytes+t.stagedBytes() > quotaplex.MaxTransactionBytes {
		return nil, false, t.fail(quotaplex.ErrTransactionLimit)
	}
	t.readCache[k] = raw
	return raw, true, nil
}

func (t *sqlQuotaTx) Get(kind, id string, out any) error {
	if err := t.checkOpen(); err != nil {
		return err
	}
	if err := quotaplex.ValidateStoreCoordinate(t.tenant, kind, id); err != nil {
		return t.fail(err)
	}
	raw, exists, err := t.loadRaw(kind, id)
	if err != nil {
		return err
	}
	if !exists {
		return quotaplex.ErrNotFound
	}
	if err := quotaplex.DecodeStoreValue(raw, out); err != nil {
		return t.fail(err)
	}
	return nil
}

func (t *sqlQuotaTx) Put(kind, id string, value any) error {
	if err := t.checkOpen(); err != nil {
		return err
	}
	if t.readOnly {
		return t.fail(quotaplex.ErrReadOnly)
	}
	if err := quotaplex.ValidateStoreCoordinate(t.tenant, kind, id); err != nil {
		return t.fail(err)
	}
	raw, err := quotaplex.EncodeStoreValue(value)
	if err != nil {
		return t.fail(err)
	}
	k := quotaplex.Key{Kind: kind, ID: id}
	if _, already := t.staged[k]; !already {
		if _, cached := t.readCache[k]; !cached && t.totalTouched()+1 > quotaplex.MaxTransactionRecords {
			return t.fail(quotaplex.ErrTransactionLimit)
		}
	}
	prev, hadPrev := t.staged[k]
	t.staged[k] = quotaStage{value: raw}
	if t.readBytes+t.stagedBytes() > quotaplex.MaxTransactionBytes {
		if hadPrev {
			t.staged[k] = prev
		} else {
			delete(t.staged, k)
		}
		return t.fail(quotaplex.ErrTransactionLimit)
	}
	return nil
}

func (t *sqlQuotaTx) Create(kind, id string, value any) error {
	if err := t.checkOpen(); err != nil {
		return err
	}
	if t.readOnly {
		return t.fail(quotaplex.ErrReadOnly)
	}
	if err := quotaplex.ValidateStoreCoordinate(t.tenant, kind, id); err != nil {
		return t.fail(err)
	}
	_, exists, err := t.loadRaw(kind, id)
	if err != nil {
		return err
	}
	if exists {
		return t.fail(quotaplex.ErrConflict)
	}
	return t.Put(kind, id, value)
}

func (t *sqlQuotaTx) Delete(kind, id string) error {
	if err := t.checkOpen(); err != nil {
		return err
	}
	if t.readOnly {
		return t.fail(quotaplex.ErrReadOnly)
	}
	if err := quotaplex.ValidateStoreCoordinate(t.tenant, kind, id); err != nil {
		return t.fail(err)
	}
	k := quotaplex.Key{Kind: kind, ID: id}
	if _, already := t.staged[k]; !already {
		if _, cached := t.readCache[k]; !cached && t.totalTouched()+1 > quotaplex.MaxTransactionRecords {
			return t.fail(quotaplex.ErrTransactionLimit)
		}
	}
	t.staged[k] = quotaStage{deleted: true}
	return nil
}

func (t *sqlQuotaTx) List(kind string) ([]quotaplex.Record, error) {
	if err := t.checkOpen(); err != nil {
		return nil, err
	}
	if err := quotaplex.ValidateStoreCoordinate(t.tenant, kind, "id"); err != nil {
		return nil, t.fail(err)
	}
	rows, err := t.tx.QueryContext(
		t.ctx,
		t.s.rebind(`SELECT id, value_json FROM quota_records WHERE tenant_id = ? AND kind = ? ORDER BY id ASC LIMIT ?`),
		t.tenant, kind, quotaplex.MaxTransactionRecords+1,
	)
	if err != nil {
		return nil, t.fail(err)
	}
	defer rows.Close()

	merged := make(map[string]json.RawMessage)
	count := 0
	for rows.Next() {
		count++
		if count > quotaplex.MaxTransactionRecords {
			return nil, t.fail(quotaplex.ErrTransactionLimit)
		}
		var id, val string
		if err := rows.Scan(&id, &val); err != nil {
			return nil, t.fail(err)
		}
		raw := json.RawMessage(val)
		k := quotaplex.Key{Kind: kind, ID: id}
		if _, cached := t.readCache[k]; !cached {
			t.readBytes += len(raw)
			if t.readBytes+t.stagedBytes() > quotaplex.MaxTransactionBytes {
				return nil, t.fail(quotaplex.ErrTransactionLimit)
			}
			t.readCache[k] = raw
		}
		merged[id] = raw
	}
	if err := rows.Err(); err != nil {
		return nil, t.fail(err)
	}
	for k, st := range t.staged {
		if k.Kind != kind {
			continue
		}
		if st.deleted {
			delete(merged, k.ID)
		} else {
			merged[k.ID] = st.value
		}
	}
	if len(merged) > quotaplex.MaxTransactionRecords {
		return nil, t.fail(quotaplex.ErrTransactionLimit)
	}
	ids := make([]string, 0, len(merged))
	for id := range merged {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]quotaplex.Record, 0, len(ids))
	for _, id := range ids {
		out = append(out, quotaplex.Record{
			Kind:  kind,
			ID:    id,
			Value: append(json.RawMessage(nil), merged[id]...),
		})
	}
	return out, nil
}

func (t *sqlQuotaTx) Scan(kind, afterID string, limit int) ([]quotaplex.Record, error) {
	if err := t.checkOpen(); err != nil {
		return nil, err
	}
	if err := quotaplex.ValidateStoreCoordinate(t.tenant, kind, "id"); err != nil {
		return nil, t.fail(err)
	}
	if limit < 1 || limit > quotaplex.MaxTransactionRecords {
		return nil, t.fail(fmt.Errorf("quota scan limit must be in [1, %d]", quotaplex.MaxTransactionRecords))
	}
	var rows *sql.Rows
	var err error
	if afterID == "" {
		rows, err = t.tx.QueryContext(
			t.ctx,
			t.s.rebind(`SELECT id, value_json FROM quota_records WHERE tenant_id = ? AND kind = ? ORDER BY id ASC LIMIT ?`),
			t.tenant, kind, limit+len(t.staged),
		)
	} else {
		rows, err = t.tx.QueryContext(
			t.ctx,
			t.s.rebind(`SELECT id, value_json FROM quota_records WHERE tenant_id = ? AND kind = ? AND id > ? ORDER BY id ASC LIMIT ?`),
			t.tenant, kind, afterID, limit+len(t.staged),
		)
	}
	if err != nil {
		return nil, t.fail(err)
	}
	defer rows.Close()

	merged := make(map[string]json.RawMessage)
	for rows.Next() {
		var id, val string
		if err := rows.Scan(&id, &val); err != nil {
			return nil, t.fail(err)
		}
		raw := json.RawMessage(val)
		k := quotaplex.Key{Kind: kind, ID: id}
		if _, cached := t.readCache[k]; !cached {
			t.readBytes += len(raw)
			if t.readBytes+t.stagedBytes() > quotaplex.MaxTransactionBytes {
				return nil, t.fail(quotaplex.ErrTransactionLimit)
			}
			t.readCache[k] = raw
		}
		merged[id] = raw
	}
	if err := rows.Err(); err != nil {
		return nil, t.fail(err)
	}
	for k, st := range t.staged {
		if k.Kind != kind || (afterID != "" && k.ID <= afterID) {
			continue
		}
		if st.deleted {
			delete(merged, k.ID)
		} else {
			merged[k.ID] = st.value
		}
	}
	ids := make([]string, 0, len(merged))
	for id := range merged {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	if len(ids) > limit {
		ids = ids[:limit]
	}
	out := make([]quotaplex.Record, 0, len(ids))
	for _, id := range ids {
		out = append(out, quotaplex.Record{
			Kind:  kind,
			ID:    id,
			Value: append(json.RawMessage(nil), merged[id]...),
		})
	}
	return out, nil
}

func (t *sqlQuotaTx) flush() error {
	if len(t.staged) == 0 {
		return nil
	}
	keys := make([]quotaplex.Key, 0, len(t.staged))
	for k := range t.staged {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Kind == keys[j].Kind {
			return keys[i].ID < keys[j].ID
		}
		return keys[i].Kind < keys[j].Kind
	})
	for _, k := range keys {
		st := t.staged[k]
		if st.deleted {
			if _, err := t.tx.ExecContext(
				t.ctx,
				t.s.rebind(`DELETE FROM quota_records WHERE tenant_id = ? AND kind = ? AND id = ?`),
				t.tenant, k.Kind, k.ID,
			); err != nil {
				return err
			}
		} else {
			if _, err := t.tx.ExecContext(
				t.ctx,
				t.s.rebind(`INSERT INTO quota_records (tenant_id, kind, id, value_json) VALUES (?, ?, ?, ?) ON CONFLICT (tenant_id, kind, id) DO UPDATE SET value_json = excluded.value_json`),
				t.tenant, k.Kind, k.ID, string(st.value),
			); err != nil {
				return err
			}
		}
	}
	return nil
}
