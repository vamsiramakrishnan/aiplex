package aiplex

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
)

// Audit wire types alias pkg/audit so callers observe identical schemas and
// export trailer semantics (complete, truncated, error).
type (
	AuditEvent         = audit.Event
	AuditPage          = audit.Page
	AuditExportTrailer = audit.ExportTrailer
)

// AuditListOptions filters and paginates GET /api/v1/audit and /api/v1/audit/export.
type AuditListOptions struct {
	ResourceKind string
	ResourceID   string
	Action       string
	PrincipalID  string
	Query        string
	StatusCode   int
	Since        time.Time
	Until        time.Time
	Limit        int
	Cursor       string
}

// AuditExportResult holds streamed NDJSON events and the mandatory completion
// trailer emitted by GET /api/v1/audit/export (H5).
type AuditExportResult struct {
	Events     []AuditEvent
	Trailer    AuditExportTrailer
	NextCursor string
	Truncated  bool
}

func buildAuditQuery(opts *AuditListOptions, forExport bool) (url.Values, error) {
	q := url.Values{}
	if opts == nil {
		return q, nil
	}
	if opts.StatusCode < 0 || opts.StatusCode > 599 {
		return nil, inputErr("status_code must be between 0 and 599")
	}
	if !opts.Since.IsZero() && !opts.Until.IsZero() && opts.Until.Before(opts.Since) {
		return nil, inputErr("until must not precede since")
	}
	if !forExport && (opts.Limit < 0 || opts.Limit > audit.MaxLimit) {
		return nil, inputErr("limit must be between 1 and %d", audit.MaxLimit)
	}
	pairs := []struct{ key, val string }{
		{"resource_kind", opts.ResourceKind},
		{"resource_id", opts.ResourceID},
		{"action", opts.Action},
		{"principal_id", opts.PrincipalID},
		{"q", opts.Query},
		{"cursor", opts.Cursor},
	}
	for _, p := range pairs {
		if v := strings.TrimSpace(p.val); v != "" {
			q.Set(p.key, v)
		}
	}
	if opts.StatusCode > 0 {
		q.Set("status_code", strconv.Itoa(opts.StatusCode))
	}
	if !opts.Since.IsZero() {
		q.Set("since", opts.Since.UTC().Format(time.RFC3339Nano))
	}
	if !opts.Until.IsZero() {
		q.Set("until", opts.Until.UTC().Format(time.RFC3339Nano))
	}
	if !forExport && opts.Limit > 0 {
		q.Set("limit", strconv.Itoa(opts.Limit))
	}
	return q, nil
}

// ListAuditEvents returns one cursor-paginated page of tenant audit events.
func (c *Client) ListAuditEvents(ctx context.Context, opts *AuditListOptions) (*AuditPage, error) {
	q, err := buildAuditQuery(opts, false)
	if err != nil {
		return nil, err
	}
	var out AuditPage
	if err := c.do(ctx, http.MethodGet, withQuery("/api/v1/audit", q), nil, &out); err != nil {
		return nil, err
	}
	if out.Events == nil {
		out.Events = []AuditEvent{}
	}
	return &out, nil
}

// StreamAuditExport streams NDJSON events from GET /api/v1/audit/export and
// verifies the terminating ExportTrailer (H5). A stream ending without a
// trailer or reporting export_status="error" returns an error.
func (c *Client) StreamAuditExport(ctx context.Context, opts *AuditListOptions, onEvent func(AuditEvent) error) (*AuditExportTrailer, error) {
	q, err := buildAuditQuery(opts, true)
	if err != nil {
		return nil, err
	}
	path := withQuery("/api/v1/audit/export", q)
	if err := validateAPIPath(path); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+path, nil)
	if err != nil {
		return nil, fmt.Errorf("aiplex: create request: %w", err)
	}
	req.Header.Set("Accept", "application/x-ndjson")
	req.Header.Set("User-Agent", c.userAgent)
	if tok := c.getToken(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := c.streamingHTTPClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("aiplex: request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if isRedirectStatus(resp.StatusCode) {
		return nil, redirectRefused(req.URL, resp)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, decodeAPIError(resp, raw)
	}
	return readAuditNDJSONStream(resp.Body, onEvent)
}

func readAuditNDJSONStream(r io.Reader, onEvent func(AuditEvent) error) (*AuditExportTrailer, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	var trailer *AuditExportTrailer
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if trailer != nil {
			return nil, fmt.Errorf("aiplex: unexpected audit data after export trailer")
		}
		isTrailer, t, ev, err := decodeAuditNDJSONLine([]byte(line))
		if err != nil {
			return nil, err
		}
		if isTrailer {
			trailer = &t
			continue
		}
		if onEvent != nil {
			if err := onEvent(ev); err != nil {
				return nil, err
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("aiplex: read audit export stream: %w", err)
	}
	if trailer == nil {
		return nil, fmt.Errorf("aiplex: audit export stream ended without export trailer")
	}
	if trailer.ExportStatus == audit.ExportStatusError {
		msg := trailer.Error
		if msg == "" {
			msg = "export failed"
		}
		return trailer, fmt.Errorf("aiplex: audit export failed: %s", msg)
	}
	return trailer, nil
}

func decodeAuditNDJSONLine(raw []byte) (isTrailer bool, trailer AuditExportTrailer, ev AuditEvent, err error) {
	var probe struct {
		ExportStatus string `json:"export_status"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return false, trailer, ev, fmt.Errorf("aiplex: decode audit export line: %w", err)
	}
	if probe.ExportStatus != "" {
		if err := json.Unmarshal(raw, &trailer); err != nil {
			return false, trailer, ev, fmt.Errorf("aiplex: decode audit export trailer: %w", err)
		}
		return true, trailer, ev, nil
	}
	if err := json.Unmarshal(raw, &ev); err != nil {
		return false, trailer, ev, fmt.Errorf("aiplex: decode audit export event: %w", err)
	}
	return false, trailer, ev, nil
}

// ExportAuditEvents streams all available events from GET /api/v1/audit/export
// and returns them with the parsed ExportTrailer (indicating truncation and NextCursor).
func (c *Client) ExportAuditEvents(ctx context.Context, opts *AuditListOptions) (*AuditExportResult, error) {
	events := []AuditEvent{}
	trailer, err := c.StreamAuditExport(ctx, opts, func(ev AuditEvent) error {
		events = append(events, ev)
		return nil
	})
	if err != nil {
		if trailer != nil {
			return &AuditExportResult{
				Events:     events,
				Trailer:    *trailer,
				NextCursor: trailer.NextCursor,
				Truncated:  trailer.ExportStatus == audit.ExportStatusTruncated,
			}, err
		}
		return nil, err
	}
	return &AuditExportResult{
		Events:     events,
		Trailer:    *trailer,
		NextCursor: trailer.NextCursor,
		Truncated:  trailer.ExportStatus == audit.ExportStatusTruncated,
	}, nil
}
