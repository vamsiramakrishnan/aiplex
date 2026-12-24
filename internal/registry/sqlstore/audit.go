package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
)

type auditAdapter struct {
	s *Store
}

var (
	_ audit.Store          = (*auditAdapter)(nil)
	_ audit.BatchStore     = (*auditAdapter)(nil)
	_ audit.ChainHeadStore = (*auditAdapter)(nil)
)

func (a *auditAdapter) Append(ctx context.Context, e audit.Event) error {
	return a.append(ctx, []audit.Event{e})
}

func (a *auditAdapter) AppendAll(ctx context.Context, events []audit.Event) error {
	err := a.append(ctx, events)
	if isUniqueViolation(err) {
		return nil // an earlier call stored them all, and its answer was lost
	}
	return err
}

// append stores events at the ends of their tenants' chains. The transaction is
// serializable, because nothing in the table keeps two events from taking the
// same place in a chain.
func (a *auditAdapter) append(ctx context.Context, events []audit.Event) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	events = slices.Clone(events)
	payloads := make([][]byte, len(events))
	for i, e := range events {
		var err error
		if events[i], payloads[i], err = audit.Prepare(e); err != nil {
			return err
		}
	}
	err := a.s.withWriteTx(ctx, true, func(tx *sql.Tx) error {
		heads := map[string]audit.ChainHead{}
		for i, e := range events {
			head, read := heads[e.TenantID]
			if !read {
				var err error
				if head, err = a.chainEnd(ctx, tx, e.TenantID); err != nil {
					return err
				}
			}
			events[i], heads[e.TenantID] = head.Next(e, payloads[i])
		}
		return a.insert(ctx, tx, events)
	})
	if isRejected(err) {
		return fmt.Errorf("%w: %w", audit.ErrRejected, err)
	}
	return err
}

// chainEnd reads the last link of a tenant's chain.
func (a *auditAdapter) chainEnd(ctx context.Context, tx *sql.Tx, tenant string) (audit.ChainHead, error) {
	var seq int64
	var head audit.ChainHead
	err := tx.QueryRowContext(ctx, a.s.rebind(`SELECT chain_seq, entry_hash FROM audit_events WHERE tenant_id = ? AND chain_seq > 0 ORDER BY chain_seq DESC LIMIT 1`), tenant).
		Scan(&seq, &head.HeadHash)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return audit.ChainHead{}, err
	}
	head.ChainSeq = uint64(seq)
	return head, nil
}

var auditColumns = []string{
	"tenant_id", "id", "timestamp_ns", "principal_id", "actor_id",
	"method", "path", "action", "resource_kind", "resource_id",
	"status_code", "duration_ms", "request_id", "trace_id", "summary",
	"chain_seq", "prev_hash", "entry_hash", "canonical_uri",
}

func auditValues(e audit.Event) []any {
	return []any{
		e.TenantID, e.ID, e.Timestamp.UnixNano(), e.PrincipalID, e.ActorID,
		e.Method, e.Path, e.Action, e.ResourceKind, e.ResourceID,
		e.StatusCode, e.DurationMS, e.RequestID, e.TraceID, e.Summary,
		int64(e.ChainSeq), e.PrevHash, e.EntryHash, e.CanonicalURI,
	}
}

// insert writes all rows in one round trip to PostgreSQL, where the transaction
// conflicts with those of other replicas for as long as it runs.
func (a *auditAdapter) insert(ctx context.Context, tx *sql.Tx, events []audit.Event) error {
	columns := strings.Join(auditColumns, ", ")
	if a.s.dialect != DialectPostgres {
		insert := `INSERT INTO audit_events (` + columns + `) VALUES (?` + strings.Repeat(", ?", len(auditColumns)-1) + `)`
		for _, e := range events {
			if _, err := tx.ExecContext(ctx, insert, auditValues(e)...); err != nil {
				return err
			}
		}
		return nil
	}
	rows := make([]map[string]any, len(events))
	for i, e := range events {
		rows[i] = make(map[string]any, len(auditColumns))
		for j, value := range auditValues(e) {
			rows[i][auditColumns[j]] = value
		}
	}
	raw, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO audit_events (`+columns+`) SELECT `+columns+` FROM json_populate_recordset(NULL::audit_events, $1)`, string(raw))
	return err
}

func (a *auditAdapter) ChainHead(ctx context.Context, tenant string) (audit.ChainHead, error) {
	if err := ctx.Err(); err != nil {
		return audit.ChainHead{}, err
	}
	var count, seq int64
	var headHash string
	row := a.s.db.QueryRowContext(
		ctx,
		a.s.rebind(`SELECT
			(SELECT COUNT(*) FROM audit_events WHERE tenant_id = ?),
			COALESCE((SELECT chain_seq FROM audit_events WHERE tenant_id = ? AND chain_seq > 0 ORDER BY chain_seq DESC LIMIT 1), 0),
			COALESCE((SELECT entry_hash FROM audit_events WHERE tenant_id = ? AND chain_seq > 0 ORDER BY chain_seq DESC LIMIT 1), '')`),
		tenant, tenant, tenant,
	)
	if err := row.Scan(&count, &seq, &headHash); err != nil {
		return audit.ChainHead{}, err
	}
	head := audit.ChainHead{
		TenantID: tenant,
		HeadHash: headHash,
	}
	if seq > 0 {
		head.ChainSeq = uint64(seq)
	}
	if count > 0 {
		head.EventCount = uint64(count)
	}
	return head, nil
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
	var after time.Time
	var afterID string
	if cursor != nil {
		after, afterID = cursor.Timestamp, cursor.ID
	}
	appendPageEnd(&where, &args, "timestamp_ns", f.Until, after, afterID)

	sqlLimit := limit + 1
	if strings.TrimSpace(f.Query) != "" {
		sqlLimit = 5000
	}
	querySQL := `SELECT id, timestamp_ns, principal_id, actor_id, method, path, action, resource_kind, resource_id, status_code, duration_ms, request_id, trace_id, summary, chain_seq, prev_hash, entry_hash, canonical_uri FROM audit_events WHERE ` +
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
		var chainSeq int64
		ev.TenantID = tenant
		if err := rows.Scan(
			&ev.ID, &tsNS, &ev.PrincipalID, &ev.ActorID,
			&ev.Method, &ev.Path, &ev.Action, &ev.ResourceKind, &ev.ResourceID,
			&ev.StatusCode, &ev.DurationMS, &ev.RequestID, &ev.TraceID, &ev.Summary,
			&chainSeq, &ev.PrevHash, &ev.EntryHash, &ev.CanonicalURI,
		); err != nil {
			return audit.Page{}, err
		}
		if chainSeq > 0 {
			ev.ChainSeq = uint64(chainSeq)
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
