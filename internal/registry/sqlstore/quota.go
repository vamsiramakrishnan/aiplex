package sqlstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

// quotaBackend runs the statements of one open database transaction.
type quotaBackend interface {
	// load calls each for every one of the keys that exists.
	load(keys []quotaplex.Key, each func(quotaplex.Record) error) error
	// scan calls each for at most limit records after an ID, in ID order.
	scan(kind, after string, limit int, each func(quotaplex.Record) error) error
}

// quotaRows is what one database transaction has read and is about to write.
// Several callbacks can share it: a callback's changes reach it only after that
// callback has succeeded.
type quotaRows struct {
	backend quotaBackend
	rows    map[quotaplex.Key]*quotaRow
}

type quotaRow struct {
	stored    bool            // the database holds this record
	value     json.RawMessage // nil when the record is absent or deleted
	changed   bool
	reference bool // read without a lock in a locking transaction
}

func newQuotaRows(backend quotaBackend) *quotaRows {
	return &quotaRows{backend: backend, rows: make(map[quotaplex.Key]*quotaRow)}
}

func (r *quotaRows) add(record quotaplex.Record) json.RawMessage {
	key := quotaplex.Key{Kind: record.Kind, ID: record.ID}
	row := r.rows[key]
	if row == nil {
		row = &quotaRow{stored: true, value: record.Value}
		r.rows[key] = row
	}
	return row.value
}

// load reads the keys that are not known yet. At most limit bytes are kept.
func (r *quotaRows) load(keys []quotaplex.Key, limit int) error {
	missing := make([]quotaplex.Key, 0, len(keys))
	for _, key := range keys {
		if _, known := r.rows[key]; !known {
			missing = append(missing, key)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	size := 0
	err := r.backend.load(missing, func(record quotaplex.Record) error {
		if size += len(record.Value); size > limit {
			return quotaplex.ErrTransactionLimit
		}
		r.add(record)
		return nil
	})
	if err != nil {
		return err
	}
	r.absent(missing)
	return nil
}

// absent notes that every key still unknown after a read does not exist.
func (r *quotaRows) absent(keys []quotaplex.Key) {
	for _, key := range keys {
		if _, known := r.rows[key]; !known {
			r.rows[key] = &quotaRow{}
		}
	}
}

// quotaChanges are the writes that make the database match the rows, in one
// order for every transaction.
type quotaChanges struct {
	insert, update []quotaplex.Record
	remove         []quotaplex.Key
}

func (r *quotaRows) changes() quotaChanges {
	keys := slices.SortedFunc(maps.Keys(r.rows), compareQuotaKeys)
	var out quotaChanges
	for _, key := range keys {
		row := r.rows[key]
		record := quotaplex.Record{Kind: key.Kind, ID: key.ID, Value: row.value}
		switch {
		case !row.changed:
		case row.stored && row.value == nil:
			out.remove = append(out.remove, key)
		case row.stored:
			out.update = append(out.update, record)
		case row.value != nil:
			out.insert = append(out.insert, record)
		}
	}
	return out
}

func compareQuotaKeys(a, b quotaplex.Key) int {
	if byKind := strings.Compare(a.Kind, b.Kind); byKind != 0 {
		return byKind
	}
	return strings.Compare(a.ID, b.ID)
}

// quotaTx is one callback's view of a transaction. It reads through to the
// shared rows, keeps its own writes apart until apply, and enforces the limits
// of the store contract for this callback alone.
type quotaTx struct {
	ctx      context.Context
	tenant   string
	rows     *quotaRows
	readOnly bool
	keysOnly bool // the transaction locks records, so it cannot serve ranges

	closed   bool
	abortErr error // the first failure; nothing works after it
	touched  map[quotaplex.Key]struct{}
	staged   map[quotaplex.Key]json.RawMessage // nil means deleted
	bytes    int                               // read plus staged payloads
}

func newQuotaTx(ctx context.Context, tenant string, rows *quotaRows) *quotaTx {
	return &quotaTx{
		ctx:     ctx,
		tenant:  tenant,
		rows:    rows,
		touched: make(map[quotaplex.Key]struct{}),
		staged:  make(map[quotaplex.Key]json.RawMessage),
	}
}

// run calls fn and reports the error that decides the transaction: a failed
// operation counts even if the callback discarded it.
func (t *quotaTx) run(fn func(quotaplex.Tx) error) error {
	defer func() { t.closed = true }()
	if err := fn(t); err != nil {
		return err
	}
	return t.abortErr
}

// apply hands this callback's writes to the transaction.
func (t *quotaTx) apply() {
	for key, value := range t.staged {
		row := t.rows.rows[key]
		row.value, row.changed = value, true
	}
}

func (t *quotaTx) fail(err error) error {
	if err != nil && t.abortErr == nil {
		t.abortErr = err
	}
	return err
}

func (t *quotaTx) checkOpen() error {
	if t.closed {
		return quotaplex.ErrTransactionClosed
	}
	if t.abortErr != nil {
		return t.abortErr
	}
	return t.fail(t.ctx.Err())
}

// touch makes the keys part of this callback's reads, loading those the
// transaction has not seen.
func (t *quotaTx) touch(keys ...quotaplex.Key) error {
	fresh := make([]quotaplex.Key, 0, len(keys))
	for _, key := range keys {
		if err := quotaplex.ValidateStoreCoordinate(t.tenant, key.Kind, key.ID); err != nil {
			return t.fail(err)
		}
		if _, seen := t.touched[key]; seen {
			continue
		}
		if len(t.touched) == quotaplex.MaxTransactionRecords {
			return t.fail(quotaplex.ErrTransactionLimit)
		}
		t.touched[key] = struct{}{}
		fresh = append(fresh, key)
	}
	if len(fresh) == 0 {
		return nil
	}
	if err := t.rows.load(fresh, quotaplex.MaxTransactionBytes-t.bytes); err != nil {
		return t.fail(err)
	}
	for _, key := range fresh {
		t.bytes += len(t.rows.rows[key].value)
	}
	return t.checkBytes()
}

func (t *quotaTx) checkBytes() error {
	if t.bytes > quotaplex.MaxTransactionBytes {
		return t.fail(quotaplex.ErrTransactionLimit)
	}
	return nil
}

func (t *quotaTx) value(kind, id string) (json.RawMessage, error) {
	key := quotaplex.Key{Kind: kind, ID: id}
	if err := t.touch(key); err != nil {
		return nil, err
	}
	if value, staged := t.staged[key]; staged {
		return value, nil
	}
	return t.rows.rows[key].value, nil
}

func (t *quotaTx) Prefetch(keys []quotaplex.Key) error {
	if err := t.checkOpen(); err != nil {
		return err
	}
	return t.touch(keys...)
}

func (t *quotaTx) Get(kind, id string, out any) error {
	if err := t.checkOpen(); err != nil {
		return err
	}
	raw, err := t.value(kind, id)
	if err != nil {
		return err
	}
	if raw == nil {
		return quotaplex.ErrNotFound
	}
	return t.fail(quotaplex.DecodeStoreValue(raw, out))
}

func (t *quotaTx) checkWritable() error {
	if err := t.checkOpen(); err != nil {
		return err
	}
	if t.readOnly {
		return t.fail(quotaplex.ErrReadOnly)
	}
	return nil
}

func (t *quotaTx) stage(key quotaplex.Key, value json.RawMessage) error {
	if t.rows.rows[key].reference {
		return t.fail(fmt.Errorf("quota record kind %s is read-only reference data in this transition", key.Kind))
	}
	t.bytes += len(value) - len(t.staged[key])
	t.staged[key] = value
	return t.checkBytes()
}

func (t *quotaTx) Put(kind, id string, value any) error {
	if err := t.checkWritable(); err != nil {
		return err
	}
	// Whether the record exists decides between an insert and an update, and
	// a locking transaction must own the record before it replaces it.
	key := quotaplex.Key{Kind: kind, ID: id}
	if err := t.touch(key); err != nil {
		return err
	}
	raw, err := quotaplex.EncodeStoreValue(value)
	if err != nil {
		return t.fail(err)
	}
	return t.stage(key, raw)
}

func (t *quotaTx) Create(kind, id string, value any) error {
	if err := t.checkWritable(); err != nil {
		return err
	}
	current, err := t.value(kind, id)
	if err != nil {
		return err
	}
	if current != nil {
		return t.fail(quotaplex.ErrConflict)
	}
	return t.Put(kind, id, value)
}

func (t *quotaTx) Delete(kind, id string) error {
	if err := t.checkWritable(); err != nil {
		return err
	}
	current, err := t.value(kind, id)
	if err != nil {
		return err
	}
	if current == nil {
		return quotaplex.ErrNotFound
	}
	return t.stage(quotaplex.Key{Kind: kind, ID: id}, nil)
}

func (t *quotaTx) List(kind string) ([]quotaplex.Record, error) {
	if err := t.checkOpen(); err != nil {
		return nil, err
	}
	// Read one more than allowed: a truncated list must fail, not look complete.
	records, err := t.scan(kind, "", quotaplex.MaxTransactionRecords+1)
	if err != nil {
		return nil, err
	}
	if len(records) > quotaplex.MaxTransactionRecords {
		return nil, t.fail(quotaplex.ErrTransactionLimit)
	}
	return records, nil
}

func (t *quotaTx) Scan(kind, afterID string, limit int) ([]quotaplex.Record, error) {
	if err := t.checkOpen(); err != nil {
		return nil, err
	}
	if limit < 1 || limit > quotaplex.MaxTransactionRecords {
		return nil, t.fail(fmt.Errorf("quota scan limit must be in [1, %d]", quotaplex.MaxTransactionRecords))
	}
	return t.scan(kind, afterID, limit)
}

func (t *quotaTx) scan(kind, afterID string, limit int) ([]quotaplex.Record, error) {
	if err := quotaplex.ValidateStoreCoordinate(t.tenant, kind, "id"); err != nil {
		return nil, t.fail(err)
	}
	if t.keysOnly {
		return nil, t.fail(errors.New("a keyed quota transition cannot read a range of records"))
	}
	// Keep the database's order: with a linguistic collation it differs from
	// byte order, and a caller resumes the scan from the last ID it was given.
	out := make([]quotaplex.Record, 0, min(limit, 64))
	// Every staged record can hide or replace one stored record.
	err := t.rows.backend.scan(kind, afterID, limit+len(t.staged), func(record quotaplex.Record) error {
		value := t.rows.add(record)
		key := quotaplex.Key{Kind: kind, ID: record.ID}
		if _, seen := t.touched[key]; !seen {
			t.touched[key] = struct{}{}
			t.bytes += len(value)
		}
		if _, staged := t.staged[key]; !staged && value != nil {
			out = append(out, quotaplex.Record{Kind: kind, ID: record.ID, Value: bytes.Clone(value)})
		}
		return t.checkBytes()
	})
	if err != nil {
		return nil, t.fail(err)
	}
	stored := len(out)
	for key, value := range t.staged {
		if key.Kind == kind && key.ID > afterID && value != nil {
			out = append(out, quotaplex.Record{Kind: kind, ID: key.ID, Value: bytes.Clone(value)})
		}
	}
	if len(out) > stored {
		slices.SortFunc(out, func(a, b quotaplex.Record) int { return strings.Compare(a.ID, b.ID) })
	}
	return out[:min(len(out), limit)], nil
}

// checkQuotaCall rejects a tenant or callback no store operation can use.
func checkQuotaCall(tenant string, fn func(quotaplex.Tx) error) error {
	if fn == nil {
		return errors.New("quota transaction callback required")
	}
	return quotaplex.ValidateStoreCoordinate(tenant, "kind", "id")
}
