package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type usageAdapter struct {
	s         *Store
	retention time.Duration
}

var (
	_ usageledger.Store          = (*usageAdapter)(nil)
	_ usageledger.CostBackfiller = (*usageAdapter)(nil)
)

func (a *usageAdapter) Append(ctx context.Context, r usageledger.Record) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := r.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	expiresAt := r.StartedAt.UTC().Add(a.retention).UnixNano()
	return a.s.withWriteTx(ctx, false, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(
			ctx,
			a.s.rebind(`INSERT INTO usage_ledger_records (
				tenant_id, id, started_at_ns, expires_at_ns,
				plane, provider, model_id, tool_name, access_point_id, caller_kind,
				principal_id, actor_id, client_id, request_id, client_request_id, trace_id,
				status, source, error_class, cost_basis, harness, record_json
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
			r.TenantID, r.ID, r.StartedAt.UTC().UnixNano(), expiresAt,
			r.Plane, r.Provider, r.ModelID, r.ToolName, r.AccessPointID, r.CallerKind,
			r.PrincipalID, r.ActorID, r.ClientID, r.RequestID, r.ClientRequestID, r.TraceID,
			r.Status, r.Source, r.ErrorClass, r.Cost.Basis, r.Harness, string(raw),
		)
		if isUniqueViolation(err) {
			return usageledger.ErrConflict
		}
		return err
	})
}

func (a *usageAdapter) Get(ctx context.Context, tenant, id string) (usageledger.Record, error) {
	if err := ctx.Err(); err != nil {
		return usageledger.Record{}, err
	}
	var raw string
	err := a.s.db.QueryRowContext(
		ctx,
		a.s.rebind(`SELECT record_json FROM usage_ledger_records WHERE tenant_id = ? AND id = ?`),
		tenant, id,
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

	var where []string
	var args []any
	where = append(where, "tenant_id = ?")
	args = append(args, tenant)

	addEq := func(col, val string) {
		if val != "" {
			where = append(where, col+" = ?")
			args = append(args, val)
		}
	}
	f := q.Filter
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
	addEq("error_class", f.ErrorClass)
	addEq("cost_basis", f.CostBasis)
	addEq("harness", f.Harness)

	if !f.Since.IsZero() {
		where = append(where, "started_at_ns >= ?")
		args = append(args, f.Since.UTC().UnixNano())
	}
	if !f.Until.IsZero() {
		where = append(where, "started_at_ns < ?")
		args = append(args, f.Until.UTC().UnixNano())
	}
	if cursor != nil {
		where = append(where, "(started_at_ns < ? OR (started_at_ns = ? AND id < ?))")
		ns := cursor.StartedAt.UTC().UnixNano()
		args = append(args, ns, ns, cursor.ID)
	}

	// Pull in batches so post-filters (tags, budget_ids, visibility, usage_bound, hook_decision, resource/skill filters)
	// never artificially truncate a page.
	needsPostFilter := f.BudgetID != "" || f.UsageBound != "" || len(f.Tags) > 0 || f.HookDecision != "" || f.Batch != nil || len(f.Visibility) > 0 ||
		f.ResourceID != "" || f.Operation != "" || f.ResourceDigest != "" || f.SkillName != "" || f.ParentRequestID != ""
	sqlLimit := limit + 1
	if needsPostFilter {
		sqlLimit = 10_000
	}

	querySQL := `SELECT record_json FROM usage_ledger_records WHERE ` + strings.Join(where, " AND ") +
		` ORDER BY started_at_ns DESC, id DESC LIMIT ?`
	args = append(args, sqlLimit)

	rows, err := a.s.db.QueryContext(ctx, a.s.rebind(querySQL), args...)
	if err != nil {
		return usageledger.Page{}, err
	}
	defer rows.Close()

	out := make([]usageledger.Record, 0, limit)
	hasMore := false
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return usageledger.Page{}, err
		}
		var rec usageledger.Record
		if err := json.Unmarshal([]byte(raw), &rec); err != nil {
			return usageledger.Page{}, err
		}
		if !f.Matches(rec) {
			continue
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
	page := usageledger.Page{Records: out}
	if hasMore && len(out) > 0 {
		page.NextCursor = usageledger.EncodeCursor(out[len(out)-1])
	}
	return page, nil
}

func (a *usageAdapter) BackfillCost(ctx context.Context, tenant, id string, cost usageledger.Cost) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	updated := false
	err := a.s.withWriteTx(ctx, true, func(tx *sql.Tx) error {
		var raw string
		err := tx.QueryRowContext(
			ctx,
			a.s.rebind(`SELECT record_json FROM usage_ledger_records WHERE tenant_id = ? AND id = ?`),
			tenant, id,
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
	return updated, err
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

func (a *feedbackAdapter) Latest(ctx context.Context, tenant string, recordIDs []string) (map[string]usageledger.Feedback, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make(map[string]usageledger.Feedback)
	if len(recordIDs) == 0 {
		return out, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(recordIDs)), ",")
	args := make([]any, 0, len(recordIDs)+1)
	args = append(args, tenant)
	for _, id := range recordIDs {
		args = append(args, id)
	}
	rows, err := a.s.db.QueryContext(
		ctx,
		a.s.rebind(`SELECT record_id, feedback_json FROM usage_feedback WHERE tenant_id = ? AND record_id IN (`+placeholders+`) ORDER BY record_id ASC, created_at_ns DESC, id DESC`),
		args...,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var recordID, raw string
		if err := rows.Scan(&recordID, &raw); err != nil {
			return nil, err
		}
		if _, seen := out[recordID]; seen {
			continue
		}
		var fb usageledger.Feedback
		if err := json.Unmarshal([]byte(raw), &fb); err != nil {
			return nil, err
		}
		out[recordID] = fb
	}
	return out, rows.Err()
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
		a.s.rebind(`SELECT feedback_json FROM usage_feedback WHERE tenant_id = ? AND record_id = ? ORDER BY created_at_ns DESC, id DESC LIMIT ?`),
		tenant, recordID, limit,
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
