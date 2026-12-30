package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type usageAdapter struct {
	s         *Store
	retention time.Duration
}

const insertUsageRecord = `INSERT INTO usage_ledger_records (
	tenant_id, id, started_at_ns, expires_at_ns,
	plane, provider, model_id, tool_name, access_point_id, caller_kind,
	principal_id, actor_id, client_id, request_id, client_request_id, trace_id,
	status, source, error_class, cost_basis, harness,
	billing_tier, workflow_loop, actor_origin, record_json
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

var (
	_ usageledger.Store          = (*usageAdapter)(nil)
	_ usageledger.CostBackfiller = (*usageAdapter)(nil)
	_ usageledger.BatchAppender  = (*usageAdapter)(nil)

	_ usageledger.GroupWriteAdvisor = (*usageAdapter)(nil)
)

// GroupWrites is true on SQLite only, where one connection runs one transaction
// at a time. On PostgreSQL a batch saves no round trips (each record needs its
// savepoint), and one batch at a time would replace parallel writes.
func (a *usageAdapter) GroupWrites() bool { return a.s.dialect == DialectSQLite }

func (a *usageAdapter) Append(ctx context.Context, r usageledger.Record) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	raw, err := encodeUsage(r)
	if err != nil {
		return err
	}
	stmt := a.insertStatement(ctx)
	return a.s.withWriteTx(ctx, false, func(tx *sql.Tx) error {
		return a.insertUsage(ctx, tx, stmt, r, raw)
	})
}

// AppendBatch is Append for several records in one write transaction, with a
// savepoint around each, so that a refused record does not drop the others.
func (a *usageAdapter) AppendBatch(ctx context.Context, records []usageledger.Record) []error {
	errs := make([]error, len(records))
	raws := make([]string, len(records))
	pending := make([]int, 0, len(records))
	for i, r := range records {
		if errs[i] = ctx.Err(); errs[i] != nil {
			continue
		}
		if raws[i], errs[i] = encodeUsage(r); errs[i] == nil {
			pending = append(pending, i)
		}
	}
	if len(pending) == 0 {
		return errs
	}
	stmt := a.insertStatement(ctx)
	err := a.s.withWriteTx(ctx, false, func(tx *sql.Tx) error {
		for _, i := range pending {
			// A retried transaction decides every record again.
			var txErr error
			if errs[i], txErr = a.insertUsageSavepoint(ctx, tx, stmt, records[i], raws[i]); txErr != nil {
				return txErr
			}
		}
		return nil
	})
	if err != nil {
		for _, i := range pending {
			errs[i] = err
		}
	}
	return errs
}

// insertUsageSavepoint inserts one record of a batch. recordErr refuses that
// record only, and leaves nothing of it behind; txErr ends the transaction.
func (a *usageAdapter) insertUsageSavepoint(ctx context.Context, tx *sql.Tx, stmt *sql.Stmt, r usageledger.Record, raw string) (recordErr, txErr error) {
	if _, err := tx.ExecContext(ctx, "SAVEPOINT usage_record"); err != nil {
		return nil, err
	}
	recordErr = a.insertUsage(ctx, tx, stmt, r, raw)
	if isRetryablePGError(recordErr) {
		// PostgreSQL chose this transaction to give way: run all of it again.
		return nil, recordErr
	}
	if recordErr != nil {
		// This fails if the database already ended the transaction, and then
		// no later record may run outside it.
		if _, err := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT usage_record"); err != nil {
			return nil, fmt.Errorf("%w: %w", recordErr, err)
		}
	}
	if _, err := tx.ExecContext(ctx, "RELEASE SAVEPOINT usage_record"); err != nil {
		return nil, err
	}
	return recordErr, nil
}

// encodeUsage validates a record and returns its stored JSON.
func encodeUsage(r usageledger.Record) (string, error) {
	if err := r.Validate(); err != nil {
		return "", err
	}
	raw, err := json.Marshal(r)
	return string(raw), err
}

// insertUsage writes one encoded record. The projection columns and tables are
// filled by triggers on this insert.
func (a *usageAdapter) insertUsage(ctx context.Context, tx *sql.Tx, stmt *sql.Stmt, r usageledger.Record, raw string) error {
	expiresAt := r.StartedAt.UTC().Add(a.retention).UnixNano()
	args := []any{
		r.TenantID, r.ID, r.StartedAt.UTC().UnixNano(), expiresAt,
		r.Plane, r.Provider, r.ModelID, r.ToolName, r.AccessPointID, r.CallerKind,
		r.PrincipalID, r.ActorID, r.ClientID, r.RequestID, r.ClientRequestID, r.TraceID,
		r.Status, r.Source, r.ErrorClass, r.Cost.Basis, r.Harness,
		r.BillingTier, r.WorkflowLoop, r.ActorOrigin, raw,
	}
	var err error
	if stmt != nil {
		_, err = tx.StmtContext(ctx, stmt).ExecContext(ctx, args...)
	} else {
		_, err = tx.ExecContext(ctx, a.s.rebind(insertUsageRecord), args...)
	}
	if isUniqueViolation(err) {
		return usageledger.ErrConflict
	}
	return err
}

// insertStatement prepares the usage insert where the store caches
// statements (SQLite), or returns nil. Call it before the write transaction
// takes the connection.
func (a *usageAdapter) insertStatement(ctx context.Context) *sql.Stmt {
	return a.s.statement(ctx, a.s.rebind(insertUsageRecord))
}

func (a *usageAdapter) Get(ctx context.Context, tenant, id string) (usageledger.Record, error) {
	if err := ctx.Err(); err != nil {
		return usageledger.Record{}, err
	}
	var raw string
	err := a.s.db.QueryRowContext(
		ctx,
		a.s.rebind(`SELECT record_json FROM usage_ledger_records WHERE tenant_id = ? AND id = ? AND started_at_ns >= ?`),
		tenant, id, time.Now().UTC().Add(-a.retention).UnixNano(),
	).Scan(&raw)
	if scanErrNotFound(err) {
		return usageledger.Record{}, usageledger.ErrNotFound
	}
	if err != nil {
		return usageledger.Record{}, err
	}
	var rec usageledger.Record
	if err := json.Unmarshal([]byte(raw), &rec); err != nil {
		return usageledger.Record{}, err
	}
	return rec, nil
}

func appendFinOpsFilter(where *[]string, args *[]any, f usageledger.Filter) {
	addDim := func(col, val, unknownVal string) {
		if val == "" {
			return
		}
		if val == unknownVal {
			*where = append(*where, "("+col+" = ? OR "+col+" = '')")
			*args = append(*args, val)
			return
		}
		*where = append(*where, col+" = ?")
		*args = append(*args, val)
	}
	addDim("billing_tier", f.BillingTier, usageledger.BillingTierUnknown)
	addDim("workflow_loop", f.WorkflowLoop, usageledger.WorkflowLoopUnknown)
	addDim("actor_origin", f.ActorOrigin, usageledger.ActorOriginUnknown)
}

func (a *usageAdapter) List(ctx context.Context, tenant string, q usageledger.Query) (usageledger.Page, error) {
	if err := ctx.Err(); err != nil {
		return usageledger.Page{}, err
	}
	limit, err := usageledger.NormalizeLimit(q.Limit)
	if err != nil {
		return usageledger.Page{}, err
	}
	var cursor *usageledger.Position
	if q.Cursor != "" {
		pos, err := usageledger.DecodeCursor(q.Cursor)
		if err != nil {
			return usageledger.Page{}, err
		}
		cursor = &pos
	}
	whereClause, args := a.buildUsageWhere(tenant, q.Filter, cursor)
	querySQL := `SELECT record_json FROM usage_ledger_records WHERE ` + whereClause +
		` ORDER BY started_at_ns DESC, id DESC LIMIT ?`
	args = append(args, limit+1)

	rows, err := a.s.db.QueryContext(ctx, a.s.rebind(querySQL), args...)
	if err != nil {
		return usageledger.Page{}, err
	}
	defer func() { _ = rows.Close() }()
	return scanUsagePage(rows, q.Filter, limit)
}

func (a *usageAdapter) buildUsageWhere(tenant string, f usageledger.Filter, cursor *usageledger.Position) (string, []any) {
	where := []string{"tenant_id = ?"}
	args := []any{tenant}
	appendScalarUsageFilters(&where, &args, f)
	appendExtraUsageFilters(&where, &args, a.s.dialect, tenant, f, a.retention, cursor)
	return strings.Join(where, " AND "), args
}

func appendScalarUsageFilters(where *[]string, args *[]any, f usageledger.Filter) {
	addEq := func(col, val string) {
		if val != "" {
			*where = append(*where, col+" = ?")
			*args = append(*args, val)
		}
	}
	addEq("plane", f.Plane)
	addEq("provider", f.Provider)
	addEq("model_id", f.ModelID)
	addEq("tool_name", f.ToolName)
	addEq("access_point_id", f.AccessPointID)
	addEq("caller_kind", f.CallerKind)
	addEq("principal_id", f.PrincipalID)
	addEq("actor_id", f.ActorID)
	addEq("client_id", f.ClientID)
	addEq("request_id", f.RequestID)
	addEq("client_request_id", f.ClientRequestID)
	addEq("trace_id", f.TraceID)
	addEq("status", f.Status)
	addEq("source", f.Source)
	if len(f.Sources) > 0 {
		markers := strings.TrimSuffix(strings.Repeat("?,", len(f.Sources)), ",")
		*where = append(*where, "source IN ("+markers+")")
		for _, src := range f.Sources {
			*args = append(*args, src)
		}
	}
	addEq("error_class", f.ErrorClass)
	addEq("cost_basis", f.CostBasis)
	addEq("harness", f.Harness)
	addEq("resource_id", f.ResourceID)
	addEq("operation", f.Operation)
	addEq("resource_digest", f.ResourceDigest)
	addEq("skill_name", f.SkillName)
	addEq("parent_request_id", f.ParentRequestID)
	if f.UsageBound == usageledger.UsageBoundNone {
		*where = append(*where, "usage_bound = ''")
	} else {
		addEq("usage_bound", f.UsageBound)
	}
	addEq("hook_decision", f.HookDecision)
	appendFinOpsFilter(where, args, f)
}

func appendExtraUsageFilters(where *[]string, args *[]any, dialect Dialect, tenant string, f usageledger.Filter, retention time.Duration, cursor *usageledger.Position) {
	addJSONEq := func(jsonField, val string) {
		if val == "" {
			return
		}
		if dialect == DialectPostgres {
			*where = append(*where, "COALESCE(record_json::jsonb ->> '"+jsonField+"', '') = ?")
		} else {
			*where = append(*where, "COALESCE(json_extract(record_json, '$."+jsonField+"'), '') = ?")
		}
		*args = append(*args, val)
	}
	addJSONEq("policy_id", f.PolicyID)
	addJSONEq("policy_rule", f.PolicyRule)
	if f.Batch != nil {
		batch := 0
		if *f.Batch {
			batch = 1
		}
		*where = append(*where, "batch = ?")
		*args = append(*args, batch)
	}
	if len(f.Visibility) > 0 {
		markers := strings.TrimSuffix(strings.Repeat("?,", len(f.Visibility)), ",")
		*where = append(*where, "(principal_id IN ("+markers+") OR actor_id IN ("+markers+"))")
		for i := 0; i < 2; i++ {
			for _, subject := range f.Visibility {
				*args = append(*args, subject)
			}
		}
	}
	if f.BudgetID != "" {
		*where = append(*where, `id IN (SELECT record_id FROM usage_ledger_budgets WHERE tenant_id = ? AND budget_id = ?)`)
		*args = append(*args, tenant, f.BudgetID)
	}
	tagKeys := make([]string, 0, len(f.Tags))
	for key := range f.Tags {
		tagKeys = append(tagKeys, key)
	}
	sort.Strings(tagKeys)
	for _, key := range tagKeys {
		*where = append(*where, `id IN (SELECT record_id FROM usage_ledger_tags WHERE tenant_id = ? AND tag_key = ? AND tag_value = ?)`)
		*args = append(*args, tenant, key, f.Tags[key])
	}
	since := f.Since
	if cutoff := time.Now().UTC().Add(-retention); since.Before(cutoff) {
		since = cutoff
	}
	*where = append(*where, "started_at_ns >= ?")
	*args = append(*args, since.UTC().UnixNano())
	var after time.Time
	var afterID string
	if cursor != nil {
		after, afterID = cursor.StartedAt, cursor.ID
	}
	appendPageEnd(where, args, "started_at_ns", f.Until, after, afterID)
}

// appendPageEnd ends a newest-first page before until, or behind the last row
// of the page before it. Exactly one upper bound stands alone on column: with
// two of them, or with the bound inside an OR, PostgreSQL starts every page at
// the newest row again and reads all pages before it.
func appendPageEnd(where *[]string, args *[]any, column string, until, after time.Time, afterID string) {
	if afterID != "" && (until.IsZero() || after.Before(until)) {
		ns := after.UTC().UnixNano()
		*where = append(*where, column+" <= ?", "("+column+" < ? OR id < ?)")
		*args = append(*args, ns, ns, afterID)
		return
	}
	if !until.IsZero() {
		*where = append(*where, column+" < ?")
		*args = append(*args, until.UTC().UnixNano())
	}
}

func scanUsagePage(rows *sql.Rows, f usageledger.Filter, limit int) (usageledger.Page, error) {
	out := make([]usageledger.Record, 0, limit)
	hasMore := false
	scanned := 0
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return usageledger.Page{}, err
		}
		var rec usageledger.Record
		if err := json.Unmarshal([]byte(raw), &rec); err != nil {
			return usageledger.Page{}, err
		}
		scanned++
		if !f.Matches(rec) {
			return usageledger.Page{}, fmt.Errorf("usage projection does not match its record")
		}
		if len(out) == limit {
			hasMore = true
			break
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return usageledger.Page{}, err
	}
	page := usageledger.Page{Records: out, Scanned: scanned}
	if hasMore && len(out) > 0 {
		page.NextCursor = usageledger.EncodeCursor(out[len(out)-1])
	}
	return page, nil
}

func (a *usageAdapter) BackfillCost(ctx context.Context, tenant, id string, cost usageledger.Cost) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := cost.Validate(); err != nil || cost.Basis == usageledger.BasisUnknown {
		return false, fmt.Errorf("backfilled cost must be a valid known cost")
	}
	updated := false
	err := a.s.withWriteTx(ctx, true, func(tx *sql.Tx) error {
		updated = false
		var raw string
		err := tx.QueryRowContext(
			ctx,
			a.s.rebind(`SELECT record_json FROM usage_ledger_records WHERE tenant_id = ? AND id = ? AND started_at_ns >= ?`),
			tenant, id, time.Now().UTC().Add(-a.retention).UnixNano(),
		).Scan(&raw)
		if scanErrNotFound(err) {
			return usageledger.ErrNotFound
		}
		if err != nil {
			return err
		}
		var rec usageledger.Record
		if err := json.Unmarshal([]byte(raw), &rec); err != nil {
			return err
		}
		if rec.Cost.Basis != usageledger.BasisUnknown {
			updated = false
			return nil
		}
		rec.Cost = cost
		if err := rec.Validate(); err != nil {
			return err
		}
		nextRaw, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(
			ctx,
			a.s.rebind(`UPDATE usage_ledger_records SET cost_basis = ?, record_json = ? WHERE tenant_id = ? AND id = ?`),
			rec.Cost.Basis, string(nextRaw), tenant, id,
		)
		if err != nil {
			return err
		}
		updated = true
		return nil
	})
	if err != nil {
		return false, err
	}
	return updated, nil
}

type feedbackAdapter struct {
	s         *Store
	retention time.Duration
}

var _ usageledger.FeedbackStore = (*feedbackAdapter)(nil)

func (a *feedbackAdapter) Append(ctx context.Context, f usageledger.Feedback) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := f.Validate(true); err != nil {
		return err
	}
	raw, err := json.Marshal(f)
	if err != nil {
		return err
	}
	expiresAt := f.CreatedAt.UTC().Add(a.retention).UnixNano()
	return a.s.withWriteTx(ctx, false, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(
			ctx,
			a.s.rebind(`INSERT INTO usage_feedback (tenant_id, record_id, id, created_at_ns, expires_at_ns, feedback_json) VALUES (?, ?, ?, ?, ?, ?)`),
			f.TenantID, f.RecordID, f.ID, f.CreatedAt.UTC().UnixNano(), expiresAt, string(raw),
		)
		return err
	})
}

const maxFeedbackBatch = 500

func (a *feedbackAdapter) Latest(ctx context.Context, tenant string, recordIDs []string) (map[string]usageledger.Feedback, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make(map[string]usageledger.Feedback)
	if len(recordIDs) == 0 {
		return out, nil
	}
	nowNS := time.Now().UTC().UnixNano()
	for start := 0; start < len(recordIDs); start += maxFeedbackBatch {
		end := start + maxFeedbackBatch
		if end > len(recordIDs) {
			end = len(recordIDs)
		}
		if err := a.latestChunk(ctx, tenant, nowNS, recordIDs[start:end], out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (a *feedbackAdapter) latestChunk(ctx context.Context, tenant string, nowNS int64, chunk []string, out map[string]usageledger.Feedback) error {
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")
	args := make([]any, 0, len(chunk)+2)
	args = append(args, tenant, nowNS)
	for _, id := range chunk {
		args = append(args, id)
	}
	rows, err := a.s.db.QueryContext(
		ctx,
		a.s.rebind(`SELECT record_id, feedback_json FROM usage_feedback WHERE tenant_id = ? AND expires_at_ns >= ? AND record_id IN (`+placeholders+`) ORDER BY record_id ASC, created_at_ns DESC, id DESC`),
		args...,
	)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var recordID, raw string
		if err := rows.Scan(&recordID, &raw); err != nil {
			return err
		}
		if _, seen := out[recordID]; seen {
			continue
		}
		var fb usageledger.Feedback
		if err := json.Unmarshal([]byte(raw), &fb); err != nil {
			return err
		}
		out[recordID] = fb
	}
	return rows.Err()
}

func (a *feedbackAdapter) History(ctx context.Context, tenant, recordID string, limit int) ([]usageledger.Feedback, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit < 1 || limit > usageledger.MaxFeedbackHistory {
		limit = usageledger.MaxFeedbackHistory
	}
	rows, err := a.s.db.QueryContext(
		ctx,
		a.s.rebind(`SELECT feedback_json FROM usage_feedback WHERE tenant_id = ? AND record_id = ? AND expires_at_ns >= ? ORDER BY created_at_ns DESC, id DESC LIMIT ?`),
		tenant, recordID, time.Now().UTC().UnixNano(), limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []usageledger.Feedback{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var fb usageledger.Feedback
		if err := json.Unmarshal([]byte(raw), &fb); err != nil {
			return nil, err
		}
		out = append(out, fb)
	}
	return out, rows.Err()
}
