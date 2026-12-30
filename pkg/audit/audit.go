// Package audit provides a content-free, tenant-scoped control-plane audit log
// for API mutations. Records hold routing metadata and canonical identifiers;
// prompts, tokens, request bodies, and secret values are never stored.
package audit

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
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
	"unicode/utf8"
)

const (
	DefaultLimit        = 50
	MaxLimit            = 500
	DefaultMemoryCap    = 50_000
	MaxQueryLength      = 256
	MaxSummaryLength    = 512
	MaxFieldBytes       = 2048
	PlatformAuditTenant = "__platform__"
	GenesisHash         = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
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
	ChainSeq     uint64    `json:"chain_seq,omitempty"`
	PrevHash     string    `json:"prev_hash,omitempty"`
	EntryHash    string    `json:"entry_hash,omitempty"`
	CanonicalURI string    `json:"canonical_uri,omitempty"`
}

// canonicalEventPayload defines the deterministic JSON serialization of an
// event's content-free metadata fields (excluding ChainSeq, PrevHash, EntryHash).
// Struct fields are ordered lexicographically by JSON key.
type canonicalEventPayload struct {
	Action       string `json:"action"`
	ActorID      string `json:"actor_id"`
	CanonicalURI string `json:"canonical_uri"`
	DurationMS   int64  `json:"duration_ms"`
	ID           string `json:"id"`
	Method       string `json:"method"`
	Path         string `json:"path"`
	PrincipalID  string `json:"principal_id"`
	RequestID    string `json:"request_id"`
	ResourceID   string `json:"resource_id"`
	ResourceKind string `json:"resource_kind"`
	StatusCode   int    `json:"status_code"`
	Summary      string `json:"summary"`
	TenantID     string `json:"tenant_id"`
	Timestamp    string `json:"timestamp"`
	TraceID      string `json:"trace_id"`
}

// CanonicalPayload returns the deterministic JSON encoding of e's content-free
// metadata fields, normalizing Timestamp to UTC RFC3339Nano and excluding
// ChainSeq, PrevHash, and EntryHash.
func CanonicalPayload(e Event) ([]byte, error) {
	p := canonicalEventPayload{
		Action:       e.Action,
		ActorID:      e.ActorID,
		CanonicalURI: e.CanonicalURI,
		DurationMS:   e.DurationMS,
		ID:           e.ID,
		Method:       e.Method,
		Path:         e.Path,
		PrincipalID:  e.PrincipalID,
		RequestID:    e.RequestID,
		ResourceID:   e.ResourceID,
		ResourceKind: e.ResourceKind,
		StatusCode:   e.StatusCode,
		Summary:      e.Summary,
		TenantID:     e.TenantID,
		Timestamp:    e.Timestamp.UTC().Format(time.RFC3339Nano),
		TraceID:      e.TraceID,
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(p); err != nil {
		return nil, err
	}
	out := buf.Bytes()
	if len(out) > 0 && out[len(out)-1] == '\n' {
		out = out[:len(out)-1]
	}
	return out, nil
}

// Prepare completes e the way every store keeps it, and returns the payload its
// hash covers. What a request brought along is made storable before it is hashed:
// a path can be a megabyte long, and an id can hold bytes no database takes as
// text.
func Prepare(e Event) (Event, []byte, error) {
	if e.ID == "" {
		e.ID = NewID()
	}
	if e.Timestamp.IsZero() {
		e.Timestamp = time.Now()
	}
	e.Timestamp = e.Timestamp.UTC()
	if e.TenantID == "" {
		e.TenantID = PlatformAuditTenant
	}
	for _, field := range []*string{&e.PrincipalID, &e.ActorID, &e.Path, &e.ResourceID, &e.RequestID, &e.TraceID, &e.Summary, &e.CanonicalURI} {
		*field = storable(*field)
	}
	e.Summary = truncateRunes(e.Summary, MaxSummaryLength)
	payload, err := CanonicalPayload(e)
	return e, payload, err
}

// storable cuts s to MaxFieldBytes and replaces what is not text to every store.
func storable(s string) string {
	const replacement = string(utf8.RuneError)
	s = strings.ToValidUTF8(s[:min(len(s), MaxFieldBytes)], replacement)
	s = strings.ReplaceAll(s, "\x00", replacement)
	for len(s) > MaxFieldBytes { // a replacement is longer than what it replaces
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
	}
	return s
}

// ComputeEntryHash computes the domain-separated SHA-256 hash linking
// (prevHash, seq, payload) and returns it formatted as "sha256:<hex>".
func ComputeEntryHash(prevHash string, seq uint64, payload []byte) string {
	h := sha256.New()
	h.Write([]byte("aiplex.audit.v1\x00"))
	var u64 [8]byte
	binary.BigEndian.PutUint64(u64[:], seq)
	h.Write(u64[:])
	binary.BigEndian.PutUint64(u64[:], uint64(len(prevHash)))
	h.Write(u64[:])
	h.Write([]byte(prevHash))
	binary.BigEndian.PutUint64(u64[:], uint64(len(payload)))
	h.Write(u64[:])
	h.Write(payload)
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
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
			!strings.Contains(strings.ToLower(e.Summary), q) &&
			!strings.Contains(strings.ToLower(e.CanonicalURI), q) {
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

// ErrRejected marks an event that the store will never take. Any other error of
// a store can pass, so the same event may be stored later.
var ErrRejected = errors.New("audit event rejected by the store")

// ChainHead summarizes the latest tamper-evident hash chain state for a tenant.
type ChainHead struct {
	TenantID   string `json:"tenant_id"`
	ChainSeq   uint64 `json:"chain_seq"`
	HeadHash   string `json:"head_hash"`
	EventCount uint64 `json:"event_count"`
}

// Next links e, whose hash covers payload, to the end of the chain that h
// describes. It returns the linked event and the chain's new head.
func (h ChainHead) Next(e Event, payload []byte) (Event, ChainHead) {
	e.ChainSeq = h.ChainSeq + 1
	e.PrevHash = cmp.Or(h.HeadHash, GenesisHash)
	e.EntryHash = ComputeEntryHash(e.PrevHash, e.ChainSeq, payload)
	return e, ChainHead{TenantID: e.TenantID, ChainSeq: e.ChainSeq, HeadHash: e.EntryHash, EventCount: h.EventCount + 1}
}

// BatchStore is an optional interface implemented by stores that append several
// events at once, in the order given: all of them, or none if it returns an
// error. Events that are already stored are not stored again, so a caller that
// did not hear the answer repeats the call with the same events.
type BatchStore interface {
	AppendAll(ctx context.Context, events []Event) error
}

// ChainHeadStore is an optional interface implemented by stores that track
// per-tenant hash chain heads.
type ChainHeadStore interface {
	ChainHead(ctx context.Context, tenant string) (ChainHead, error)
}

// ExportSigner signs an ExportTrailer before it is written to an NDJSON export stream.
type ExportSigner interface {
	SignExport(ctx context.Context, trailer ExportTrailer) (ExportTrailer, error)
}

// ExportTrailer is emitted as the final JSON line of an audit NDJSON export
// so SIEM consumers can distinguish a complete export from truncation or read errors.
type ExportTrailer struct {
	ExportStatus  string `json:"export_status"`
	Events        int    `json:"events"`
	NextCursor    string `json:"next_cursor,omitempty"`
	Error         string `json:"error,omitempty"`
	TenantID      string `json:"tenant_id,omitempty"`
	FirstSeq      uint64 `json:"first_seq,omitempty"`
	LastSeq       uint64 `json:"last_seq,omitempty"`
	ChainHeadSeq  uint64 `json:"chain_head_seq,omitempty"`
	ChainHeadHash string `json:"chain_head_hash,omitempty"`
	KeyID         string `json:"key_id,omitempty"`
	Algorithm     string `json:"algorithm,omitempty"`
	Signature     string `json:"signature,omitempty"`
	PublicKeyPEM  string `json:"public_key_pem,omitempty"`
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

// WriteSignedExportNDJSON streams newest-first NDJSON starting from firstPage,
// tracks chain sequence bounds across chained events (gracefully handling legacy
// seq=0 events), and signs the terminating ExportTrailer when signer is non-nil.
func WriteSignedExportNDJSON(ctx context.Context, store Store, tenant string, f Filter, firstPage Page, w io.Writer, signer ExportSigner) (int, error) {
	return writeExportNDJSONWithLimits(ctx, store, tenant, f, firstPage, w, MaxExportEvents, MaxExportPages, signer)
}

func writeExportNDJSONWithCap(ctx context.Context, store Store, tenant string, f Filter, firstPage Page, w io.Writer, maxEvents int) (int, error) {
	return writeExportNDJSONWithLimits(ctx, store, tenant, f, firstPage, w, maxEvents, MaxExportPages, nil)
}

func writeExportNDJSONWithLimits(ctx context.Context, store Store, tenant string, f Filter, firstPage Page, w io.Writer, maxEvents, maxPages int, signer ExportSigner) (int, error) {
	if w == nil {
		return 0, errors.New("audit export writer is nil")
	}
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

	var firstSeq uint64
	var lastSeq uint64
	var chainHeadHash string

	emitTrailer := func(status, nextCursor, errMsg string) error {
		tr := ExportTrailer{
			ExportStatus:  status,
			Events:        written,
			NextCursor:    nextCursor,
			Error:         errMsg,
			TenantID:      tenant,
			FirstSeq:      firstSeq,
			LastSeq:       lastSeq,
			ChainHeadSeq:  lastSeq,
			ChainHeadHash: chainHeadHash,
		}
		if signer != nil {
			signed, signErr := signer.SignExport(ctx, tr)
			if signErr != nil {
				return signErr
			}
			tr = signed
		}
		return enc.Encode(tr)
	}

	for {
		for i, ev := range page.Events {
			if written >= maxEvents {
				nextCursor := f.Cursor
				if i > 0 {
					nextCursor = EncodeCursor(page.Events[i-1])
				}
				return written, emitTrailer(ExportStatusTruncated, nextCursor, "")
			}
			if err := enc.Encode(ev); err != nil {
				return written, err
			}
			written++
			if ev.ChainSeq > 0 {
				if firstSeq == 0 || ev.ChainSeq < firstSeq {
					firstSeq = ev.ChainSeq
				}
				if ev.ChainSeq > lastSeq {
					lastSeq = ev.ChainSeq
					chainHeadHash = ev.EntryHash
				}
			}
		}
		if page.NextCursor == "" {
			return written, emitTrailer(ExportStatusComplete, "", "")
		}
		if written >= maxEvents || pages >= maxPages {
			return written, emitTrailer(ExportStatusTruncated, page.NextCursor, "")
		}
		f.Cursor = page.NextCursor
		if store == nil {
			if signErr := emitTrailer(ExportStatusError, f.Cursor, "audit store read failed"); signErr != nil {
				return written, fmt.Errorf("%w (trailer signing failed: %v)", ErrStoreUnavailable, signErr)
			}
			return written, ErrStoreUnavailable
		}
		var err error
		page, err = store.List(ctx, tenant, f)
		if err != nil {
			if signErr := emitTrailer(ExportStatusError, f.Cursor, "audit store read failed"); signErr != nil {
				return written, fmt.Errorf("%w (trailer signing failed: %v)", err, signErr)
			}
			return written, err
		}
		pages++
	}
}

// MemoryStore is an in-process bounded audit store for tests and development.
type MemoryStore struct {
	mu     sync.RWMutex
	events map[string][]Event   // tenant -> events
	heads  map[string]ChainHead // tenant -> latest chain head
	cap    int
}

var (
	_ Store          = (*MemoryStore)(nil)
	_ ChainHeadStore = (*MemoryStore)(nil)
)

// NewMemoryStore creates a bounded in-memory audit store.
func NewMemoryStore(capPerTenant int) *MemoryStore {
	if capPerTenant <= 0 {
		capPerTenant = DefaultMemoryCap
	}
	return &MemoryStore{
		events: make(map[string][]Event),
		heads:  make(map[string]ChainHead),
		cap:    capPerTenant,
	}
}

func (s *MemoryStore) Append(ctx context.Context, e Event) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	e, payload, err := Prepare(e)
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.events == nil {
		s.events = make(map[string][]Event)
	}
	if s.heads == nil {
		s.heads = make(map[string]ChainHead)
	}

	e, head := s.heads[e.TenantID].Next(e, payload)
	list := append(s.events[e.TenantID], e)
	if len(list) > s.cap {
		list = list[len(list)-s.cap:]
	}
	s.events[e.TenantID] = list
	s.heads[e.TenantID] = head
	return nil
}

// ChainHead returns the latest hash-chain head state for tenant.
func (s *MemoryStore) ChainHead(ctx context.Context, tenant string) (ChainHead, error) {
	if err := ctx.Err(); err != nil {
		return ChainHead{}, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	head := s.heads[tenant]
	head.TenantID = tenant
	head.EventCount = uint64(len(s.events[tenant]))
	return head, nil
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
	"/api/v1/usage/licensed-roster:sync":     "sync",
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
	{"/api/v1/approvals", "elevation_request"},
	{"/api/v1/memory/namespaces", "memory_namespace"},
	{"/api/v1/attestations", "workspace_attestation"},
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
	{"/api/v1/usage/licensed-roster:sync", "licensed_roster"},
	{"/api/v1/usage/licensed-roster", "licensed_roster"},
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
	if strings.HasPrefix(path, "/ap/") || strings.HasPrefix(path, "/otlp/") || path == "/internal/tape/events" || path == "/internal/policy-denials" {
		return "", "", "", true
	}
	// An Envoy gateway asks about every request, with the request's own path behind this one.
	if rest, ok := strings.CutPrefix(path, "/internal/envoy/authorize"); ok && (rest == "" || rest[0] == '/') {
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
					case "test", "verify", "plan", "preview", "simulate", "validate", "render", "import":
						action = sub
					case "purge", "return", "apply", "approve", "deny", "revoke", "execute", "observe", "invalidate", "redrive", "reconcile", "cancel", "signal", "compensate", "compact", "feedback", "accept":
						action = sub
					case "adjustments:bulk":
						action = "bulk"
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
