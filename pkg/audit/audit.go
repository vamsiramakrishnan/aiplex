// Package audit provides a content-free, tenant-scoped control-plane audit log
// for API mutations. Records hold routing metadata and canonical identifiers;
// prompts, tokens, request bodies, and secret values are never stored.
package audit

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	DefaultLimit        = 50
	MaxLimit            = 500
	DefaultMemoryCap    = 50_000
	MaxQueryLength      = 256
	MaxSummaryLength    = 512
	PlatformAuditTenant = "__platform__"
)

var ErrInvalidFilter = errors.New("invalid audit filter")

// Event is one control-plane mutation record.
type Event struct {
	ID           string    `json:"id"`
	Timestamp    time.Time `json:"timestamp"`
	TenantID     string    `json:"tenant_id"`
	PrincipalID  string    `json:"principal_id"`
	ActorID      string    `json:"actor_id,omitempty"`
	Method       string    `json:"method"`
	Path         string    `json:"path"`
	Action       string    `json:"action"`
	ResourceKind string    `json:"resource_kind"`
	ResourceID   string    `json:"resource_id,omitempty"`
	StatusCode   int       `json:"status_code"`
	DurationMS   int64     `json:"duration_ms"`
	RequestID    string    `json:"request_id,omitempty"`
	TraceID      string    `json:"trace_id,omitempty"`
	Summary      string    `json:"summary,omitempty"`
}

// NewID returns a random audit event identifier.
func NewID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("aud_%d", time.Now().UnixNano())
	}
	return "aud_" + hex.EncodeToString(b[:])
}

// Filter selects audit events within one tenant.
type Filter struct {
	ResourceKind string
	ResourceID   string
	Action       string
	PrincipalID  string
	StatusCode   int
	Since        time.Time
	Until        time.Time
	Query        string
	Limit        int
	Cursor       string
}

// Page is one cursor-paginated slice of audit events, newest first.
type Page struct {
	Events     []Event `json:"events"`
	NextCursor string  `json:"next_cursor,omitempty"`
	Total      int     `json:"total,omitempty"`
}

// Position is a decoded pagination cursor.
type Position struct {
	Timestamp time.Time `json:"t"`
	ID        string    `json:"i"`
}

// EncodeCursor encodes an event cursor.
func EncodeCursor(e Event) string {
	raw, _ := json.Marshal(Position{Timestamp: e.Timestamp.UTC(), ID: e.ID})
	return base64.RawURLEncoding.EncodeToString(raw)
}

// DecodeCursor validates an opaque cursor.
func DecodeCursor(cursor string) (Position, error) {
	if len(cursor) > 1024 {
		return Position{}, fmt.Errorf("%w: cursor too long", ErrInvalidFilter)
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return Position{}, fmt.Errorf("%w: malformed cursor", ErrInvalidFilter)
	}
	var p Position
	if err := json.Unmarshal(raw, &p); err != nil || p.Timestamp.IsZero() || p.ID == "" {
		return Position{}, fmt.Errorf("%w: malformed cursor", ErrInvalidFilter)
	}
	return p, nil
}

// NormalizeLimit bounds a requested page size.
func NormalizeLimit(limit int) (int, error) {
	if limit == 0 {
		return DefaultLimit, nil
	}
	if limit < 1 || limit > MaxLimit {
		return 0, fmt.Errorf("%w: limit must be between 1 and %d", ErrInvalidFilter, MaxLimit)
	}
	return limit, nil
}

// Matches reports whether e satisfies f (excluding pagination cursor).
func (f Filter) Matches(e Event) bool {
	if f.ResourceKind != "" && e.ResourceKind != f.ResourceKind {
		return false
	}
	if f.ResourceID != "" && e.ResourceID != f.ResourceID {
		return false
	}
	if f.Action != "" && e.Action != f.Action {
		return false
	}
	if f.PrincipalID != "" && e.PrincipalID != f.PrincipalID && e.ActorID != f.PrincipalID {
		return false
	}
	if f.StatusCode > 0 && e.StatusCode != f.StatusCode {
		return false
	}
	if !f.Since.IsZero() && e.Timestamp.Before(f.Since) {
		return false
	}
	if !f.Until.IsZero() && !e.Timestamp.Before(f.Until) {
		return false
	}
	if q := strings.ToLower(strings.TrimSpace(f.Query)); q != "" {
		if !strings.Contains(strings.ToLower(e.ResourceKind), q) &&
			!strings.Contains(strings.ToLower(e.ResourceID), q) &&
			!strings.Contains(strings.ToLower(e.Path), q) &&
			!strings.Contains(strings.ToLower(e.Action), q) &&
			!strings.Contains(strings.ToLower(e.PrincipalID), q) &&
			!strings.Contains(strings.ToLower(e.ActorID), q) &&
			!strings.Contains(strings.ToLower(e.RequestID), q) &&
			!strings.Contains(strings.ToLower(e.TraceID), q) &&
			!strings.Contains(strings.ToLower(e.Summary), q) {
			return false
		}
	}
	return true
}

// After reports whether e sorts after cursor p in newest-first order.
func (p Position) After(e Event) bool {
	if e.Timestamp.Equal(p.Timestamp) {
		return e.ID < p.ID
	}
	return e.Timestamp.Before(p.Timestamp)
}

// Less orders events newest first by (timestamp, id).
func Less(a, b Event) bool {
	if a.Timestamp.Equal(b.Timestamp) {
		return a.ID > b.ID
	}
	return a.Timestamp.After(b.Timestamp)
}

// MaxExportEvents bounds a single audit NDJSON export response.
const MaxExportEvents = 10_000

// MaxExportPages bounds the number of store pages one NDJSON export scans so
// sparse filtered queries cannot spin unboundedly.
const MaxExportPages = 200

const (
	ExportStatusComplete  = "complete"
	ExportStatusTruncated = "truncated"
	ExportStatusError     = "error"
)

// ErrStoreUnavailable indicates an audit store was not configured.
var ErrStoreUnavailable = errors.New("audit store unavailable")

// ExportTrailer is emitted as the final JSON line of an audit NDJSON export
// so SIEM consumers can distinguish a complete export from truncation or read errors.
type ExportTrailer struct {
	ExportStatus string `json:"export_status"`
	Events       int    `json:"events"`
	NextCursor   string `json:"next_cursor,omitempty"`
	Error        string `json:"error,omitempty"`
}

// Store persists tenant-scoped audit events.
type Store interface {
	Append(ctx context.Context, e Event) error
	List(ctx context.Context, tenant string, f Filter) (Page, error)
}

// ExportNDJSON writes matching events as newline-delimited JSON for SIEM ingestion,
// ending with a final ExportTrailer line. Returns ErrStoreUnavailable if store is nil.
func ExportNDJSON(ctx context.Context, store Store, tenant string, f Filter, w io.Writer) (int, error) {
	if store == nil {
		return 0, ErrStoreUnavailable
	}
	f.Limit = MaxLimit
	firstPage, err := store.List(ctx, tenant, f)
	if err != nil {
		return 0, err
	}
	return writeExportNDJSONWithCap(ctx, store, tenant, f, firstPage, w, MaxExportEvents)
}

// WriteExportNDJSON streams NDJSON starting from an already-fetched first page,
// ending with an ExportTrailer line indicating complete, truncated, or error status.
func WriteExportNDJSON(ctx context.Context, store Store, tenant string, f Filter, firstPage Page, w io.Writer) (int, error) {
	return writeExportNDJSONWithCap(ctx, store, tenant, f, firstPage, w, MaxExportEvents)
}

func writeExportNDJSONWithCap(ctx context.Context, store Store, tenant string, f Filter, firstPage Page, w io.Writer, maxEvents int) (int, error) {
	return writeExportNDJSONWithLimits(ctx, store, tenant, f, firstPage, w, maxEvents, MaxExportPages)
}

func writeExportNDJSONWithLimits(ctx context.Context, store Store, tenant string, f Filter, firstPage Page, w io.Writer, maxEvents, maxPages int) (int, error) {
	enc := json.NewEncoder(w)
	if maxEvents <= 0 {
		maxEvents = MaxExportEvents
	}
	if maxPages <= 0 {
		maxPages = MaxExportPages
	}
	f.Limit = MaxLimit
	written := 0
	pages := 1
	page := firstPage
	for {
		for i, ev := range page.Events {
			if written >= maxEvents {
				nextCursor := f.Cursor
				if i > 0 {
					nextCursor = EncodeCursor(page.Events[i-1])
				}
				return written, enc.Encode(ExportTrailer{ExportStatus: ExportStatusTruncated, Events: written, NextCursor: nextCursor})
			}
			if err := enc.Encode(ev); err != nil {
				return written, err
			}
			written++
		}
		if page.NextCursor == "" {
			return written, enc.Encode(ExportTrailer{ExportStatus: ExportStatusComplete, Events: written})
		}
		if written >= maxEvents || pages >= maxPages {
			return written, enc.Encode(ExportTrailer{ExportStatus: ExportStatusTruncated, Events: written, NextCursor: page.NextCursor})
		}
		f.Cursor = page.NextCursor
		if store == nil {
			_ = enc.Encode(ExportTrailer{ExportStatus: ExportStatusError, Events: written, NextCursor: f.Cursor, Error: "audit store read failed"})
			return written, ErrStoreUnavailable
		}
		var err error
		page, err = store.List(ctx, tenant, f)
		if err != nil {
			_ = enc.Encode(ExportTrailer{ExportStatus: ExportStatusError, Events: written, NextCursor: f.Cursor, Error: "audit store read failed"})
			return written, err
		}
		pages++
	}
}

// MemoryStore is an in-process bounded audit store for tests and development.
type MemoryStore struct {
	mu     sync.RWMutex
	events map[string][]Event // tenant -> events
	cap    int
}

// NewMemoryStore creates a bounded in-memory audit store.
func NewMemoryStore(capPerTenant int) *MemoryStore {
	if capPerTenant <= 0 {
		capPerTenant = DefaultMemoryCap
	}
	return &MemoryStore{
		events: make(map[string][]Event),
		cap:    capPerTenant,
	}
}

func (s *MemoryStore) Append(ctx context.Context, e Event) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if e.ID == "" {
		e.ID = NewID()
	}
	if e.Timestamp.IsZero() {
		e.Timestamp = time.Now().UTC()
	} else {
		e.Timestamp = e.Timestamp.UTC()
	}
	if e.TenantID == "" {
		e.TenantID = PlatformAuditTenant
	}
	e.Summary = truncateRunes(e.Summary, MaxSummaryLength)

	s.mu.Lock()
	defer s.mu.Unlock()
	list := append(s.events[e.TenantID], e)
	if len(list) > s.cap {
		list = list[len(list)-s.cap:]
	}
	s.events[e.TenantID] = list
	return nil
}

func (s *MemoryStore) List(ctx context.Context, tenant string, f Filter) (Page, error) {
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	limit, err := NormalizeLimit(f.Limit)
	if err != nil {
		return Page{}, err
	}
	if len(f.Query) > MaxQueryLength {
		return Page{}, fmt.Errorf("%w: query too long", ErrInvalidFilter)
	}
	var cursor *Position
	if f.Cursor != "" {
		pos, err := DecodeCursor(f.Cursor)
		if err != nil {
			return Page{}, err
		}
		cursor = &pos
	}

	s.mu.RLock()
	raw := append([]Event(nil), s.events[tenant]...)
	s.mu.RUnlock()

	sort.Slice(raw, func(i, j int) bool { return Less(raw[i], raw[j]) })

	out := make([]Event, 0, limit)
	hasMore := false
	for _, ev := range raw {
		if !f.Matches(ev) {
			continue
		}
		if cursor != nil && !cursor.After(ev) {
			continue
		}
		if len(out) == limit {
			hasMore = true
			break
		}
		out = append(out, ev)
	}
	page := Page{Events: out}
	if hasMore && len(out) > 0 {
		page.NextCursor = EncodeCursor(out[len(out)-1])
	}
	return page, nil
}

// actionOnlyRoutes lists the control-plane routes whose single segment under a
// rule prefix is an action verb rather than a resource identifier. Only these
// exact paths are affected: a single segment elsewhere (for example
// PUT /api/v1/access-points/test) still names a resource.
var actionOnlyRoutes = map[string]string{
	"/api/v1/integrations/mdm/render":        "render",
	"/api/v1/integrations/envoylite/render":  "render",
	"/api/v1/usage/price-catalog/import":     "import",
	"/api/v1/budgets/preview":                "preview",
	"/api/v1/quota/preview":                  "preview",
	"/api/v1/quota/policy/validate":          "validate",
	"/api/v1/agents/identities/verify":       "verify",
	"/api/v1/identity/user-providers/verify": "verify",
	"/api/v1/policies/explain":               "explain",
	"/api/v1/policies/project":               "project",
}

// ClassifyMutation maps a control-plane HTTP method and path to a structured
// resource kind, optional resource identifier, and action verb. Data-plane
// invocations (/ap/*, /otlp/*) return skip=true because they are recorded in
// the usage ledger instead of the control-plane audit log.
type auditRouteRule struct {
	prefix string
	kind   string
}

var mutationRules = []auditRouteRule{
	{"/api/v1/access-points", "access_point"},
	{"/api/v1/tenants", "tenant"},
	{"/api/v1/budgets", "budget"},
	{"/api/v1/fleet/rings", "fleet-ring"},
	{"/api/v1/fleet/rollouts", "fleet-rollout"},
	{"/api/v1/fleet/devices", "fleet-device"},
	{"/api/v1/alerts/webhooks", "alert_webhook"},
	{"/api/v1/llm/surfaces", "model_surface"},
	{"/api/v1/llm/routes", "llm_route"},
	{"/api/v1/llm/providers", "llm_provider"},
	{"/api/v1/llm/usage", "llm_usage"},
	{"/api/v1/mcp/connections", "tool_connection"},
	{"/api/v1/a2a/connections", "agent_connection"},
	{"/api/v1/a2a/delegations", "delegation"},
	{"/api/v1/a2a/shared", "shared_agent"},
	{"/api/v1/clients/registrations", "client_registration"},
	{"/api/v1/clients/destinations", "client_destination"},
	{"/api/v1/hooks/policies", "hook_policy"},
	{"/api/v1/policies", "access_policy"},
	{"/api/v1/usage/prices", "model_price"},
	{"/api/v1/usage/price-catalog", "price_catalog"},
	{"/api/v1/usage/backfill", "usage_backfill"},
	{"/api/v1/usage/records", "usage_feedback"},
	{"/api/v1/quota/loans", "quota_loan"},
	{"/api/v1/quota/reconciliations", "quota_reconciliation"},
	{"/api/v1/quota/policy", "quota_policy"},
	{"/api/v1/quota", "quota"},
	{"/api/v1/iam/role-bindings", "role_binding"},
	{"/api/v1/iam/native/bindings", "native_governance_binding"},
	{"/api/v1/iam/native/plans", "native_governance_plan"},
	{"/api/v1/iam/validate-principal", "iam_validation"},
	{"/api/v1/identity/user-providers", "user_identity_provider"},
	{"/api/v1/identity/oauth-profiles", "oauth_profile"},
	{"/api/v1/identity/discover", "oidc_discovery"},
	{"/api/v1/agents/identities", "agent_identity"},
	{"/api/v1/agents", "agent"},
	{"/api/v1/network/profiles", "network_profile"},
	{"/api/v1/network/deployment-intents", "deployment_intent"},
	{"/api/v1/network/plans", "deployment_plan"},
	{"/api/v1/network/deployment-providers", "deployment_provider"},
	{"/api/v1/integrations/mdm", "mdm_bundle"},
	{"/api/v1/integrations/envoylite", "envoylite_bundle"},
	{"/api/v1/runs", "execution_run"},
	{"/api/v1/instances", "instance"},
	{"/api/v1/skills/invocations", "skill_invocation"},
	{"/api/v1/skills", "skill"},
	{"/api/v1/dashboard/denials", "policy_denial"},
	{"/auth/consent", "consent"},
	{"/auth/users", "user_scopes"},
	{"/auth/token-hook", "token_hook"},
}

func ClassifyMutation(method, path string) (resourceKind, resourceID, action string, skip bool) {
	if strings.HasPrefix(path, "/ap/") || strings.HasPrefix(path, "/otlp/") || path == "/internal/tape/events" || path == "/internal/policy-denials" || path == "/internal/envoy/authorize" {
		return "", "", "", true
	}

	// Fleet receipts and inference egress callouts are high-volume data-plane
	// evidence/authorization calls, not control-plane changes.
	if path == "/api/v1/fleet/receipts" || path == "/api/v1/egress/evaluate" || path == "/api/v1/egress/settle" {
		return "", "", "", true
	}

	switch method {
	case http.MethodPost:
		action = "create"
	case http.MethodPut:
		action = "upsert"
	case http.MethodPatch:
		action = "update"
	case http.MethodDelete:
		action = "delete"
	default:
		action = strings.ToLower(method)
	}

	for _, r := range mutationRules {
		if path == r.prefix || strings.HasPrefix(path, r.prefix+"/") {
			resourceKind = r.kind
			if verb, ok := actionOnlyRoutes[path]; ok {
				// The single segment is an action verb, not a resource ID.
				return resourceKind, "", verb, false
			}
			rest := strings.TrimPrefix(path, r.prefix)
			rest = strings.TrimPrefix(rest, "/")
			if rest != "" {
				parts := strings.Split(rest, "/")
				if len(parts) > 0 && parts[0] != "" {
					resourceID = parts[0]
				}
				if len(parts) > 1 {
					sub := parts[len(parts)-1]
					switch sub {
					case "test", "verify", "plan", "preview", "validate", "render", "import":
						action = sub
					case "purge", "return", "apply", "approve", "execute", "observe", "invalidate", "redrive", "reconcile", "cancel", "signal", "compensate", "compact", "feedback":
						action = sub
					case "identities":
						resourceKind = "agent_identity"
					case "authorization":
						resourceKind = "tool_authorization"
					case "registration":
						resourceKind = "tool_oauth_registration"
					}
					if len(parts) >= 3 && parts[1] == "identities" {
						resourceKind = "agent_identity"
						resourceID = parts[0] + "/" + parts[2]
					}
				}
			}
			return resourceKind, resourceID, action, false
		}
	}

	return "other", "", action, false
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || len(s) <= maxRunes {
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
