package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/retry"
)

// postgresQuota stores quota records in PostgreSQL.
//
// Every admission and settlement of a tenant changes the same few counters. Of
// several concurrent SERIALIZABLE transactions that change one row, only one
// can commit and the others start over, so the wasted work grows with the call
// rate until hardly any transaction gets through. Transitions that change
// counters therefore use UpdateKeys: READ COMMITTED, with every record they
// decide on locked before it is read (strict two-phase locking). They wait for
// each other instead of repeating their work. Transitions that learn only while
// they run which records they need keep SERIALIZABLE Update: administration, the
// audit and the fair scheduler, which admits one attempt at a time.
type postgresQuota struct {
	db    *sql.DB
	lanes *quotaLanes
}

var _ quotaplex.KeyedStore = postgresQuota{}

// quotaIsolation is how a transaction protects what it read.
type quotaIsolation string

const (
	quotaSnapshot     quotaIsolation = `BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY`
	quotaSerializable quotaIsolation = `BEGIN ISOLATION LEVEL SERIALIZABLE`
	quotaLocking      quotaIsolation = `BEGIN ISOLATION LEVEL READ COMMITTED`
)

// The statements find each record by all three columns of the primary key and take
// all three from the list of keys, the tenant too. Given as a constant, a tenant
// that the planner's statistics do not know yet counts as one row, and every
// statement would step over all records of that tenant.
const (
	quotaKeys  = `unnest($1::text[], $2::text[], $3::text[]) AS k(tenant, kind, id)`
	atQuotaKey = `q.tenant_id = k.tenant AND q.kind = k.kind AND q.id = k.id`

	readQuotaRecords = `SELECT q.kind, q.id, q.value_json FROM ` + quotaKeys + ` JOIN quota_records q ON ` + atQuotaKey
	// One order for every transaction, so that two of them that overlap in
	// several records cannot wait for each other in a circle.
	lockQuotaRecords = `SELECT q.kind, q.id FROM ` + quotaKeys + ` JOIN quota_records q ON ` + atQuotaKey + `
		ORDER BY q.kind, q.id FOR UPDATE OF q`
	scanQuotaRecords = `SELECT kind, id, value_json FROM quota_records
		WHERE tenant_id = $1 AND kind = $2 AND id > $3 ORDER BY id LIMIT $4`

	quotaKeyValues = `unnest($1::text[], $2::text[], $3::text[], $4::text[]) AS k(tenant, kind, id, value)`

	insertQuotaRecords = `INSERT INTO quota_records (tenant_id, kind, id, value_json) SELECT tenant, kind, id, value FROM ` + quotaKeyValues
	updateQuotaRecords = `UPDATE quota_records q SET value_json = k.value FROM ` + quotaKeyValues + ` WHERE ` + atQuotaKey
	deleteQuotaRecords = `DELETE FROM quota_records q USING ` + quotaKeys + ` WHERE ` + atQuotaKey
)

func (q postgresQuota) View(ctx context.Context, tenant string, fn func(quotaplex.Tx) error) error {
	return q.isolated(ctx, quotaSnapshot, tenant, fn)
}

func (q postgresQuota) Update(ctx context.Context, tenant string, fn func(quotaplex.Tx) error) error {
	return q.isolated(ctx, quotaSerializable, tenant, fn)
}

func (q postgresQuota) isolated(ctx context.Context, isolation quotaIsolation, tenant string, fn func(quotaplex.Tx) error) error {
	if err := checkQuotaCall(tenant, fn); err != nil {
		return err
	}
	return q.transact(ctx, isolation, tenant, func(tx *pgQuotaTx) error {
		rows := newQuotaRows(tx)
		view := newQuotaTx(ctx, tenant, rows)
		view.readOnly = isolation == quotaSnapshot
		if err := view.run(fn); err != nil || view.readOnly {
			return err
		}
		view.apply()
		return tx.commit(rows.changes())
	})
}

// UpdateKeys runs a transition that knows its records in advance. One that
// changes shared counters joins the tenant's lane. Any other has its records to
// itself and commits at once on its own connection.
func (q postgresQuota) UpdateKeys(ctx context.Context, tenant string, footprint quotaplex.Footprint, fn func(quotaplex.Tx) error) error {
	if err := checkQuotaCall(tenant, fn); err != nil {
		return err
	}
	for _, keys := range [][]quotaplex.Key{footprint.Shared, footprint.Own, footprint.Reference} {
		for _, key := range keys {
			if err := quotaplex.ValidateStoreCoordinate(tenant, key.Kind, key.ID); err != nil {
				return err
			}
		}
	}
	t := newQuotaTransition(ctx, footprint, fn)
	if len(footprint.Shared) == 0 {
		t.finish(q.commitTransitions(ctx, tenant, []*quotaTransition{t}))
		return t.outcome()
	}
	q.lanes.join(tenant, t, func(batch []*quotaTransition) { q.combine(tenant, batch) })
	return t.wait()
}

// combine commits a lane's batch. The transaction belongs to all its members,
// so it does not end with the context of any one of them.
func (q postgresQuota) combine(tenant string, batch []*quotaTransition) {
	commit := func(members []*quotaTransition) error {
		ctx, cancel := context.WithTimeout(context.Background(), quotaBatchTimeout)
		defer cancel()
		return q.commitTransitions(ctx, tenant, members)
	}
	err := commit(batch)
	if len(batch) > 1 && isRejected(err) {
		// The database refused something one member wrote and discarded the
		// whole transaction. On their own, the others are not affected by it.
		for i, t := range batch {
			t.finish(commit(batch[i : i+1]))
		}
		return
	}
	for _, t := range batch {
		t.finish(err)
	}
}

// commitTransitions runs transitions one after the other in one transaction.
// The returned error is the transaction's: nothing was committed, or that is
// unknown. A transition that fails on its own keeps its error, changes nothing
// and does not affect the others.
func (q postgresQuota) commitTransitions(ctx context.Context, tenant string, batch []*quotaTransition) error {
	var write, reference []quotaplex.Key
	for _, t := range batch {
		write = append(append(write, t.footprint.Shared...), t.footprint.Own...)
		reference = append(reference, t.footprint.Reference...)
	}
	write, reference = distinctQuotaKeys(write), distinctQuotaKeys(reference)
	reference = slices.DeleteFunc(reference, func(key quotaplex.Key) bool {
		_, locked := slices.BinarySearchFunc(write, key, compareQuotaKeys)
		return locked
	})
	return q.transact(ctx, quotaLocking, tenant, func(tx *pgQuotaTx) error {
		rows := newQuotaRows(tx)
		if err := tx.loadFootprint(rows, write, reference); err != nil {
			return err
		}
		for _, t := range batch {
			t.run(tenant, rows)
			if tx.broken != nil {
				return tx.broken
			}
		}
		return tx.commit(rows.changes())
	})
}

func distinctQuotaKeys(keys []quotaplex.Key) []quotaplex.Key {
	slices.SortFunc(keys, compareQuotaKeys)
	return slices.Compact(keys)
}

// quotaBatchTimeout is long enough to wait for the locks (keyedWrite) and
// then commit on a slow database.
const quotaBatchTimeout = 10 * time.Second

// transact runs body in a transaction and repeats it while the database asks
// for that. It never repeats a transaction that may have committed.
func (q postgresQuota) transact(ctx context.Context, isolation quotaIsolation, tenant string, body func(*pgQuotaTx) error) error {
	for attempt := 1; ; attempt++ {
		again, err := q.attempt(ctx, isolation, tenant, body)
		if isLockTimeout(err) || (again && attempt == maxTxAttempts) {
			return fmt.Errorf("%w: %w", quotaplex.ErrContention, err)
		}
		if !again {
			return err
		}
		if waitErr := retry.Sleep(ctx, txRetryBackoff.Delay(attempt)); waitErr != nil {
			return fmt.Errorf("%w: %w", waitErr, err)
		}
	}
}

func (q postgresQuota) attempt(ctx context.Context, isolation quotaIsolation, tenant string, body func(*pgQuotaTx) error) (again bool, err error) {
	conn, err := q.db.Conn(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = conn.Close() }()
	err = conn.Raw(func(driverConn any) error {
		tx := &pgQuotaTx{ctx: ctx, conn: driverConn.(*stdlib.Conn).Conn(), tenant: tenant, isolation: isolation}
		defer tx.rollback()
		err := body(tx)
		again = tx.canRepeat(err)
		return err
	})
	return again, err
}

// pgQuotaTx is one PostgreSQL transaction over a tenant's quota records. BEGIN
// travels with the first statement and COMMIT with the last write. A tenant's
// budget stays locked until the commit, so every round trip saved here is
// capacity for all of the tenant's callers.
type pgQuotaTx struct {
	ctx        context.Context
	conn       *pgx.Conn
	tenant     string
	isolation  quotaIsolation
	begun      bool
	committing bool
	broken     error // the transaction cannot go on, even if a callback ignores that
}

// send queues the statements, after the start of the transaction if that is
// still due, and reads all their results.
func (tx *pgQuotaTx) send(queue func(*pgx.Batch)) error {
	var batch pgx.Batch
	if !tx.begun {
		tx.begun = true
		batch.Queue(string(tx.isolation))
		if tx.isolation == quotaLocking {
			batch.Queue(keyedWrite)
		} else {
			batch.Queue(keyLookups)
		}
	}
	queue(&batch)
	err := tx.conn.SendBatch(tx.ctx, &batch).Close()
	if err != nil && tx.conn.PgConn().TxStatus() != 'T' {
		tx.broken = err
	}
	return err
}

func (tx *pgQuotaTx) queueRead(batch *pgx.Batch, query string, each func(quotaplex.Record) error, args ...any) {
	batch.Queue(query, args...).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var kind, id string
			var value []byte
			if err := rows.Scan(&kind, &id, &value); err != nil {
				return err
			}
			if err := each(quotaplex.Record{Kind: kind, ID: id, Value: value}); err != nil {
				return err
			}
		}
		return rows.Err()
	})
}

// errQuotaRecordCreated makes a transaction start over, see lockAndRead.
var errQuotaRecordCreated = errors.New("another transaction created a quota record that this one uses")

// lockAndRead locks the records of a transaction and reads them, and others that
// need no lock, in a second statement. A statement sees only what was committed
// before it started: one that had to wait for a lock does not see the records
// that the others have created meanwhile, such as the reported usage of the very
// attempt it waited for. If the second statement finds one of these, it is not
// locked, and the transaction starts over.
func (tx *pgQuotaTx) lockAndRead(lock, others []quotaplex.Key, each func(quotaplex.Record) error) error {
	unlocked := make(map[quotaplex.Key]bool, len(lock))
	for _, key := range lock {
		unlocked[key] = true
	}
	created := false
	err := tx.send(func(batch *pgx.Batch) {
		batch.Queue(lockQuotaRecords, tx.keyColumns(lock)...).Query(func(rows pgx.Rows) error {
			var key quotaplex.Key
			_, err := pgx.ForEachRow(rows, []any{&key.Kind, &key.ID}, func() error { delete(unlocked, key); return nil })
			return err
		})
		tx.queueRead(batch, readQuotaRecords, func(record quotaplex.Record) error {
			created = created || unlocked[quotaplex.Key{Kind: record.Kind, ID: record.ID}]
			return each(record)
		}, tx.keyColumns(slices.Concat(lock, others))...)
	})
	if err == nil && created {
		tx.broken = errQuotaRecordCreated
		return tx.broken
	}
	return err
}

func (tx *pgQuotaTx) loadFootprint(rows *quotaRows, write, reference []quotaplex.Key) error {
	err := tx.lockAndRead(write, reference, func(record quotaplex.Record) error { rows.add(record); return nil })
	if err != nil {
		return err
	}
	rows.absent(write)
	rows.absent(reference)
	for _, key := range reference {
		rows.rows[key].reference = true
	}
	return nil
}

func (tx *pgQuotaTx) load(keys []quotaplex.Key, each func(quotaplex.Record) error) error {
	if tx.isolation == quotaLocking {
		return tx.lockAndRead(keys, nil, each)
	}
	return tx.send(func(batch *pgx.Batch) {
		tx.queueRead(batch, readQuotaRecords, each, tx.keyColumns(keys)...)
	})
}

func (tx *pgQuotaTx) scan(kind, after string, limit int, each func(quotaplex.Record) error) error {
	return tx.send(func(batch *pgx.Batch) {
		tx.queueRead(batch, scanQuotaRecords, each, tx.tenant, kind, after, limit)
	})
}

// keyColumns returns the arguments of quotaKeys.
func (tx *pgQuotaTx) keyColumns(keys []quotaplex.Key) []any {
	tenants, kinds, ids := make([]string, len(keys)), make([]string, len(keys)), make([]string, len(keys))
	for i, key := range keys {
		tenants[i], kinds[i], ids[i] = tx.tenant, key.Kind, key.ID
	}
	return []any{tenants, kinds, ids}
}

// commit writes the changes. A serializable transaction must commit even when
// it changed nothing: until then its reads are not known to be consistent.
func (tx *pgQuotaTx) commit(changes quotaChanges) error {
	if !tx.begun {
		return nil
	}
	tx.committing = true
	return tx.send(func(batch *pgx.Batch) {
		queue := func(query string, records []quotaplex.Record) {
			if len(records) == 0 {
				return
			}
			keys, values := make([]quotaplex.Key, len(records)), make([]string, len(records))
			for i, r := range records {
				keys[i], values[i] = quotaplex.Key{Kind: r.Kind, ID: r.ID}, string(r.Value)
			}
			batch.Queue(query, append(tx.keyColumns(keys), values)...)
		}
		queue(insertQuotaRecords, changes.insert)
		queue(updateQuotaRecords, changes.update)
		if len(changes.remove) > 0 {
			batch.Queue(deleteQuotaRecords, tx.keyColumns(changes.remove)...)
		}
		batch.Queue(`COMMIT`)
	})
}

// rollback ends a transaction that did not commit and frees the connection.
func (tx *pgQuotaTx) rollback() {
	if tx.conn.IsClosed() || tx.conn.PgConn().TxStatus() == 'I' {
		return
	}
	// The end of the caller's context may be the reason to roll back.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(tx.ctx), time.Second)
	defer cancel()
	_, _ = tx.conn.Exec(ctx, `ROLLBACK`)
}

// canRepeat reports whether the transaction certainly did not commit and may
// succeed when it runs again.
func (tx *pgQuotaTx) canRepeat(err error) bool {
	if err == nil || tx.ctx.Err() != nil {
		return false
	}
	if tx.conn.IsClosed() {
		// The connection was lost, for example in a failover. Once a commit has
		// been sent, only the records themselves can tell whether it happened.
		return !tx.committing
	}
	// A unique violation means that a record this transaction had found missing
	// was created after it had read.
	return errors.Is(err, errQuotaRecordCreated) || isRetryablePGError(err) || isUniqueViolation(err)
}
