package sqlstore

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
)

type auditAdapter struct {
	s *Store
}

var _ audit.Store = (*auditAdapter)(nil)

func (a *auditAdapter) Append(ctx context.Context, e audit.Event) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if e.ID == "" {
		e.ID = audit.NewID()
	}
	if e.Timestamp.IsZero() {
		e.Timestamp = time.Now().UTC()
	} else {
		e.Timestamp = e.Timestamp.UTC()
	}
	if e.TenantID == "" {
		e.TenantID = audit.PlatformAuditTenant
	}
	if len(e.Summary) > audit.MaxSummaryLength {
		e.Summary = e.Summary[:audit.MaxSummaryLength]
	}
	return a.s.withWriteTx(ctx, false, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(
			ctx,
			a.s.rebind(`INSERT INTO audit_events (
				tenant_id, id, timestamp_ns, principal_id, actor_id,
				method, path, action, resource_kind, resource_id,
				status_code, duration_ms, request_id, trace_id, summary
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
			e.TenantID, e.ID, e.Timestamp.UnixNano(), e.PrincipalID, e.ActorID,
			e.Method, e.Path, e.Action, e.ResourceKind, e.ResourceID,
			e.StatusCode, e.DurationMS, e.RequestID, e.TraceID, e.Summary,
		)
		return err
	})
}

func (a *auditAdapter) List(ctx context.Context, tenant string, f audit.Filter) (audit.Page, error) {
	if err := ctx.Err(); err != nil {
		return audit.Page{}, err
	}
	limit, err := audit.NormalizeLimit(f.Limit)
	if err != nil {
		return audit.Page{}, err
	}
	if len(f.Query) > audit.MaxQueryLength {
		return audit.Page{}, fmt.Errorf("%w: query too long", audit.ErrInvalidFilter)
	}
	var cursor *audit.Position
	if f.Cursor != "" {
		pos, err := audit.DecodeCursor(f.Cursor)
		if err != nil {
			return audit.Page{}, err
		}
		cursor = &pos
	}

	var where []string
	var args []any
	where = append(where, "tenant_id = ?")
	args = append(args, tenant)
	if f.ResourceKind != "" {
		where = append(where, "resource_kind = ?")
		args = append(args, f.ResourceKind)
	}
	if f.ResourceID != "" {
		where = append(where, "resource_id = ?")
		args = append(args, f.ResourceID)
	}
	if f.Action != "" {
		where = append(where, "action = ?")
		args = append(args, f.Action)
	}
	if f.PrincipalID != "" {
		where = append(where, "(principal_id = ? OR actor_id = ?)")
		args = append(args, f.PrincipalID, f.PrincipalID)
	}
	if f.StatusCode > 0 {
		where = append(where, "status_code = ?")
		args = append(args, f.StatusCode)
	}
	if !f.Since.IsZero() {
		where = append(where, "timestamp_ns >= ?")
		args = append(args, f.Since.UTC().UnixNano())
	}
	if !f.Until.IsZero() {
		where = append(where, "timestamp_ns < ?")
		args = append(args, f.Until.UTC().UnixNano())
	}
	if cursor != nil {
		ns := cursor.Timestamp.UTC().UnixNano()
		where = append(where, "(timestamp_ns < ? OR (timestamp_ns = ? AND id < ?))")
		args = append(args, ns, ns, cursor.ID)
	}

	sqlLimit := limit + 1
	if strings.TrimSpace(f.Query) != "" {
		sqlLimit = 5000
	}
	querySQL := `SELECT id, timestamp_ns, principal_id, actor_id, method, path, action, resource_kind, resource_id, status_code, duration_ms, request_id, trace_id, summary FROM audit_events WHERE ` +
		strings.Join(where, " AND ") + ` ORDER BY timestamp_ns DESC, id DESC LIMIT ?`
	args = append(args, sqlLimit)

	rows, err := a.s.db.QueryContext(ctx, a.s.rebind(querySQL), args...)
	if err != nil {
		return audit.Page{}, err
	}
	defer rows.Close()

	out := make([]audit.Event, 0, limit)
	hasMore := false
	scanned := 0
	var last audit.Event
	for rows.Next() {
		var ev audit.Event
		var tsNS int64
		ev.TenantID = tenant
		if err := rows.Scan(
			&ev.ID, &tsNS, &ev.PrincipalID, &ev.ActorID,
			&ev.Method, &ev.Path, &ev.Action, &ev.ResourceKind, &ev.ResourceID,
			&ev.StatusCode, &ev.DurationMS, &ev.RequestID, &ev.TraceID, &ev.Summary,
		); err != nil {
			return audit.Page{}, err
		}
		ev.Timestamp = time.Unix(0, tsNS).UTC()
		scanned++
		last = ev
		if !f.Matches(ev) {
			continue
		}
		if len(out) == limit {
			hasMore = true
			break
		}
		out = append(out, ev)
	}
	if err := rows.Err(); err != nil {
		return audit.Page{}, err
	}
	page := audit.Page{Events: out}
	if hasMore && len(out) > 0 {
		page.NextCursor = audit.EncodeCursor(out[len(out)-1])
	} else if strings.TrimSpace(f.Query) != "" && scanned == sqlLimit {
		// A sparse search can fill the scan bound without filling the page.
		// Keep it resumable even when no event matched this batch.
		page.NextCursor = audit.EncodeCursor(last)
	}
	return page, nil
}
