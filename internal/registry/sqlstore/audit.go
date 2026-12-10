package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
)

type auditAdapter struct {
	s *Store
}

var (
	_ audit.Store          = (*auditAdapter)(nil)
	_ audit.ChainHeadStore = (*auditAdapter)(nil)
)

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
	e.Summary = truncateRunes(e.Summary, audit.MaxSummaryLength)

	payload, err := audit.CanonicalPayload(e)
	if err != nil {
		return err
	}

	return a.s.withWriteTx(ctx, true, func(tx *sql.Tx) error {
		var prevSeq int64
		var prevHash string
		row := tx.QueryRowContext(
			ctx,
			a.s.rebind(`SELECT chain_seq, entry_hash FROM audit_events WHERE tenant_id = ? AND chain_seq > 0 ORDER BY chain_seq DESC LIMIT 1`),
			e.TenantID,
		)
		switch scanErr := row.Scan(&prevSeq, &prevHash); {
		case scanErr == nil:
			if prevSeq < 0 {
				return fmt.Errorf("invalid stored chain_seq %d", prevSeq)
			}
		case errors.Is(scanErr, sql.ErrNoRows):
			prevSeq = 0
			prevHash = audit.GenesisHash
		default:
			return scanErr
		}
		if prevHash == "" {
			prevHash = audit.GenesisHash
		}
		seq := uint64(prevSeq) + 1
		entryHash := audit.ComputeEntryHash(prevHash, seq, payload)

		_, err := tx.ExecContext(
			ctx,
			a.s.rebind(`INSERT INTO audit_events (
				tenant_id, id, timestamp_ns, principal_id, actor_id,
				method, path, action, resource_kind, resource_id,
				status_code, duration_ms, request_id, trace_id, summary,
				chain_seq, prev_hash, entry_hash, canonical_uri
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
			e.TenantID, e.ID, e.Timestamp.UnixNano(), e.PrincipalID, e.ActorID,
			e.Method, e.Path, e.Action, e.ResourceKind, e.ResourceID,
			e.StatusCode, e.DurationMS, e.RequestID, e.TraceID, e.Summary,
			int64(seq), prevHash, entryHash, e.CanonicalURI,
		)
		return err
	})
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

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i]
		}
		count++
	}
	return s
}
