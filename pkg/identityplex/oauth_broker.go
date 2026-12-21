package identityplex

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/golang-lru/v2/simplelru"

	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolcredential"
	"golang.org/x/sync/singleflight"
)

const (
	KindOAuthProfile           = "identity-oauth-profile"
	KindOAuthSession           = "identity-oauth-session"
	KindPendingState           = "identity-oauth-pending-state"
	PendingStatePlatformTenant = "_platform"

	OAuthPresetGoogleWorkspace = "google-workspace"
	OAuthPresetOIDC            = "oidc"

	GoogleWorkspaceIssuer        = "https://accounts.google.com"
	GoogleWorkspaceAuthEndpoint  = "https://accounts.google.com/o/oauth2/v2/auth"
	GoogleWorkspaceTokenEndpoint = "https://oauth2.googleapis.com/token"

	DefaultPendingStateTTL = 10 * time.Minute
	MaxPendingStates       = 4096
	DefaultRefreshLead     = 60 * time.Second

	maxOAuthResponseBytes = 1 << 20 // 1 MiB
	maxOAuthExpiresIn     = 365 * 24 * 3600
)

var (
	// ErrDelegatedOAuthRequired indicates no usable delegated OAuth session
	// exists (missing, expired without refresh, or refresh rejected/revoked).
	ErrDelegatedOAuthRequired = errors.New("delegated OAuth session required")

	// ErrSessionNotFound is returned by SessionSecretStore when no session exists.
	ErrSessionNotFound = errors.New("delegated OAuth session not found")

	// ErrSessionRefreshUnavailable means the provider exchange did not start.
	// Keep the existing grant and retry after storage recovers.
	ErrSessionRefreshUnavailable = errors.New("delegated OAuth refresh temporarily unavailable")

	// ErrSessionStoragePolicyMismatch means an existing session secret does not
	// satisfy the configured replication location or Cloud KMS encryption key
	// policy and must be deleted and re-authorized.
	ErrSessionStoragePolicyMismatch = errors.New("delegated OAuth session storage policy mismatch")

	// ErrInvalidOAuthState indicates a missing, expired, replayed, or mismatched
	// OAuth authorization state parameter.
	ErrInvalidOAuthState = errors.New("invalid or expired OAuth state")

	// ErrInvalidState aliases ErrInvalidOAuthState for PendingStateBackend callers.
	ErrInvalidState = ErrInvalidOAuthState

	oauthProfileIDPat = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9._-]{0,126}[a-z0-9])?$`)
)

// SecretResolver resolves a tenant-scoped secret reference without ever
// accepting cross-tenant references or literal secrets.
type SecretResolver interface {
	Resolve(ctx context.Context, tenant, ref string) (string, error)
}

// OAuthProfile configures a delegated user OAuth 2.0 client profile. It stores
// only a secret reference (never a secret value) and enforces PKCE S256.
type OAuthProfile struct {
	ID                    string   `json:"id"`
	DisplayName           string   `json:"display_name,omitempty"`
	Preset                string   `json:"preset,omitempty"`
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	RevocationEndpoint    string   `json:"revocation_endpoint,omitempty"`
	ClientID              string   `json:"client_id"`
	ClientSecretRef       string   `json:"client_secret_ref,omitempty"`
	Scopes                []string `json:"scopes,omitempty"`
	RedirectURIs          []string `json:"redirect_uris"`
	PKCERequired          bool     `json:"pkce_required"`
	HostedDomain          string   `json:"hosted_domain,omitempty"`
	AccessTypeOffline     bool     `json:"access_type_offline,omitempty"`
}

// NormalizeOAuthProfile validates p under strict production rules (HTTPS
// required on issuer and OAuth server endpoints; loopback HTTP is allowed only
// in RedirectURIs for native/CLI PKCE callbacks) and fills Google Workspace
// endpoints when Preset == "google-workspace" and endpoints are omitted.
func NormalizeOAuthProfile(id string, p OAuthProfile) (OAuthProfile, error) {
	return normalizeOAuthProfile(id, p, false)
}

// NormalizeOAuthProfileWithOptions validates p with explicit loopback opt-in
// for development or local test OAuth servers.
func NormalizeOAuthProfileWithOptions(id string, p OAuthProfile, allowLoopback bool) (OAuthProfile, error) {
	return normalizeOAuthProfile(id, p, allowLoopback)
}

func normalizeOAuthProfile(id string, p OAuthProfile, allowLoopback bool) (OAuthProfile, error) {
	if !oauthProfileIDPat.MatchString(id) || strings.Contains(id, "..") {
		return OAuthProfile{}, fmt.Errorf("oauth profile id must be a clean lower-case identifier")
	}
	if p.ID != "" && p.ID != id {
		return OAuthProfile{}, fmt.Errorf("oauth profile id %q does not match %q", p.ID, id)
	}
	p.ID = id
	if p.DisplayName != "" && !boundedPrintable(p.DisplayName, 256) {
		return OAuthProfile{}, fmt.Errorf("display_name must be bounded printable text")
	}
	switch p.Preset {
	case "", OAuthPresetGoogleWorkspace, OAuthPresetOIDC:
	default:
		return OAuthProfile{}, fmt.Errorf("preset must be empty, %q, or %q", OAuthPresetGoogleWorkspace, OAuthPresetOIDC)
	}
	if p.Preset == OAuthPresetGoogleWorkspace {
		if p.Issuer == "" {
			p.Issuer = GoogleWorkspaceIssuer
		}
		if p.AuthorizationEndpoint == "" {
			p.AuthorizationEndpoint = GoogleWorkspaceAuthEndpoint
		}
		if p.TokenEndpoint == "" {
			p.TokenEndpoint = GoogleWorkspaceTokenEndpoint
		}
	}
	if err := validateStrictHTTPSURL(p.Issuer, "issuer", allowLoopback); err != nil {
		return OAuthProfile{}, err
	}
	if err := validateStrictHTTPSURL(p.AuthorizationEndpoint, "authorization_endpoint", allowLoopback); err != nil {
		return OAuthProfile{}, err
	}
	if err := validateStrictHTTPSURL(p.TokenEndpoint, "token_endpoint", allowLoopback); err != nil {
		return OAuthProfile{}, err
	}
	if p.RevocationEndpoint != "" {
		if err := validateStrictHTTPSURL(p.RevocationEndpoint, "revocation_endpoint", allowLoopback); err != nil {
			return OAuthProfile{}, err
		}
	}
	if !boundedPrintable(p.ClientID, 512) || strings.ContainsAny(p.ClientID, "* \t\r\n") {
		return OAuthProfile{}, fmt.Errorf("client_id must be a bounded non-empty identifier without whitespace or wildcards")
	}
	if p.ClientSecretRef != "" && !toolcredential.ValidSecretRef(p.ClientSecretRef) {
		return OAuthProfile{}, fmt.Errorf("client_secret_ref must be a secret reference name in the tenant secret namespace, not a secret value")
	}
	if !p.PKCERequired {
		return OAuthProfile{}, fmt.Errorf("pkce_required must be true for delegated OAuth profiles")
	}
	if p.HostedDomain != "" {
		if p.Preset != OAuthPresetGoogleWorkspace {
			return OAuthProfile{}, fmt.Errorf("hosted_domain applies to %s profiles only", OAuthPresetGoogleWorkspace)
		}
		if !dnsDomainPat.MatchString(p.HostedDomain) {
			return OAuthProfile{}, fmt.Errorf("hosted_domain must be a lower-case DNS domain")
		}
	}
	if len(p.Scopes) > 64 {
		return OAuthProfile{}, fmt.Errorf("at most 64 scopes are allowed")
	}
	if len(p.Scopes) > 0 {
		scopes := make([]string, 0, len(p.Scopes))
		seenScope := make(map[string]bool, len(p.Scopes))
		for _, s := range p.Scopes {
			if !boundedPrintable(s, 256) || strings.ContainsAny(s, " \"\\") || seenScope[s] {
				return OAuthProfile{}, fmt.Errorf("scopes must contain unique clean scope tokens")
			}
			seenScope[s] = true
			scopes = append(scopes, s)
		}
		p.Scopes = scopes
	} else {
		p.Scopes = nil
	}
	if len(p.RedirectURIs) == 0 || len(p.RedirectURIs) > 32 {
		return OAuthProfile{}, fmt.Errorf("redirect_uris must contain between 1 and 32 exact redirect URIs")
	}
	redirects := make([]string, 0, len(p.RedirectURIs))
	seenRedirect := make(map[string]bool, len(p.RedirectURIs))
	for _, r := range p.RedirectURIs {
		if err := ValidateRedirectURI(r); err != nil {
			return OAuthProfile{}, err
		}
		if seenRedirect[r] {
			return OAuthProfile{}, fmt.Errorf("duplicate redirect_uri %q", r)
		}
		seenRedirect[r] = true
		redirects = append(redirects, r)
	}
	p.RedirectURIs = redirects
	return p, nil
}

// ValidateRedirectURI validates an exact redirect URI: exact https://... or
// literal loopback http://127.0.0.1[:port]/..., http://[::1][:port]/..., or
// http://localhost[:port]/..., with no open wildcards, credentials, or fragment.
func ValidateRedirectURI(raw string) error {
	if raw == "" || len(raw) > 2048 || strings.ContainsAny(raw, "*\\ \t\r\n") {
		return fmt.Errorf("redirect_uri must be an exact URI without wildcards or whitespace")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return fmt.Errorf("invalid redirect_uri")
	}
	if strings.Contains(u.Host, "%") || strings.HasSuffix(u.Host, ":") {
		return fmt.Errorf("redirect_uri has an invalid host")
	}
	if port := u.Port(); port != "" {
		n, perr := strconv.Atoi(port)
		if perr != nil || n < 1 || n > 65535 || port[0] == '0' {
			return fmt.Errorf("redirect_uri has an invalid port")
		}
	}
	host := u.Hostname()
	if host == "" || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") || strings.Contains(host, "..") {
		return fmt.Errorf("redirect_uri has an invalid hostname")
	}
	switch u.Scheme {
	case "https":
		ip := net.ParseIP(host)
		if ip != nil {
			if ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
				return fmt.Errorf("redirect_uri IP address is not allowed")
			}
			return nil
		}
		for _, label := range strings.Split(host, ".") {
			if !hostLabelPat.MatchString(label) {
				return fmt.Errorf("redirect_uri has an invalid hostname")
			}
		}
		return nil
	case "http":
		// Accept ONLY literal loopback hosts 127.0.0.1, ::1, or localhost.
		if host == "127.0.0.1" || host == "::1" || strings.EqualFold(host, "localhost") {
			return nil
		}
		return fmt.Errorf("plain http redirect_uri is permitted only for literal loopback hosts (127.0.0.1, [::1], localhost)")
	default:
		return fmt.Errorf("redirect_uri requires https or literal loopback http")
	}
}

// OAuthSession holds delegated user OAuth session metadata and secret tokens.
// Secret tokens carry `json:"-"` and are always redacted by String/GoString.
type OAuthSession struct {
	TenantID      string    `json:"tenant_id"`
	PrincipalID   string    `json:"principal_id"`
	ProfileID     string    `json:"profile_id"`
	Issuer        string    `json:"issuer"`
	GrantedScopes []string  `json:"granted_scopes,omitempty"`
	ExpiresAt     time.Time `json:"expires_at"`
	UpdatedAt     time.Time `json:"updated_at"`

	AccessToken  string `json:"-"`
	RefreshToken string `json:"-"`
	IDToken      string `json:"-"`
}

func (s OAuthSession) String() string {
	return fmt.Sprintf("OAuthSession{tenant=%s principal=%s profile=%s expires=%s access=redacted refresh=redacted id_token=redacted}",
		s.TenantID, s.PrincipalID, s.ProfileID, s.ExpiresAt.UTC().Format(time.RFC3339))
}

func (s OAuthSession) GoString() string { return s.String() }

// SealedSessionEnvelope is the explicit persistence representation ONLY for
// encrypted/secret session store adapters.
type SealedSessionEnvelope struct {
	Version       string    `json:"version"`
	TenantID      string    `json:"tenant_id"`
	PrincipalID   string    `json:"principal_id"`
	ProfileID     string    `json:"profile_id"`
	Issuer        string    `json:"issuer"`
	GrantedScopes []string  `json:"granted_scopes,omitempty"`
	ExpiresAt     time.Time `json:"expires_at"`
	UpdatedAt     time.Time `json:"updated_at"`
	AccessToken   string    `json:"access_token"`
	RefreshToken  string    `json:"refresh_token,omitempty"`
	IDToken       string    `json:"id_token,omitempty"`
}

func (SealedSessionEnvelope) String() string   { return "SealedSessionEnvelope(redacted)" }
func (SealedSessionEnvelope) GoString() string { return "SealedSessionEnvelope(redacted)" }

// MarshalSealedSession encodes s into a versioned envelope ONLY for secret-store persistence.
func MarshalSealedSession(s OAuthSession) ([]byte, error) {
	if !boundedPrintable(s.TenantID, 512) || !boundedPrintable(s.PrincipalID, 512) || !boundedPrintable(s.ProfileID, 128) || s.Issuer == "" || s.AccessToken == "" {
		return nil, fmt.Errorf("cannot seal incomplete OAuth session")
	}
	env := SealedSessionEnvelope{
		Version:       "v1",
		TenantID:      s.TenantID,
		PrincipalID:   s.PrincipalID,
		ProfileID:     s.ProfileID,
		Issuer:        s.Issuer,
		GrantedScopes: append([]string(nil), s.GrantedScopes...),
		ExpiresAt:     s.ExpiresAt.UTC(),
		UpdatedAt:     s.UpdatedAt.UTC(),
		AccessToken:   s.AccessToken,
		RefreshToken:  s.RefreshToken,
		IDToken:       s.IDToken,
	}
	return json.Marshal(env)
}

// UnmarshalSealedSession decodes a sealed session envelope read from a SessionSecretStore.
func UnmarshalSealedSession(raw []byte) (OAuthSession, error) {
	if len(raw) == 0 || len(raw) > maxOAuthResponseBytes {
		return OAuthSession{}, fmt.Errorf("invalid sealed OAuth session size")
	}
	var env SealedSessionEnvelope
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&env); err != nil {
		return OAuthSession{}, fmt.Errorf("invalid sealed OAuth session")
	}
	if dec.Decode(new(any)) != io.EOF {
		return OAuthSession{}, fmt.Errorf("invalid sealed OAuth session")
	}
	if env.Version != "v1" || !boundedPrintable(env.TenantID, 512) || !boundedPrintable(env.PrincipalID, 512) || !boundedPrintable(env.ProfileID, 128) || env.Issuer == "" || env.AccessToken == "" {
		return OAuthSession{}, fmt.Errorf("incomplete sealed OAuth session")
	}
	return OAuthSession{
		TenantID:      env.TenantID,
		PrincipalID:   env.PrincipalID,
		ProfileID:     env.ProfileID,
		Issuer:        env.Issuer,
		GrantedScopes: append([]string(nil), env.GrantedScopes...),
		ExpiresAt:     env.ExpiresAt.UTC(),
		UpdatedAt:     env.UpdatedAt.UTC(),
		AccessToken:   env.AccessToken,
		RefreshToken:  env.RefreshToken,
		IDToken:       env.IDToken,
	}, nil
}

// SessionSecretStore persists sealed delegated OAuth session bytes tenant-scoped.
// Production hosts back this with an encrypted secret vault or envelope-encrypted store.
type SessionSecretStore interface {
	Get(ctx context.Context, tenant, key string) ([]byte, error)
	Put(ctx context.Context, tenant, key string, value []byte) error
	Delete(ctx context.Context, tenant, key string) error
}

// A store with version cleanup can use the broker's existing refresh read
// to complete pending maintenance before the provider rotates a grant.
type sessionRefreshReader interface {
	GetForRefresh(ctx context.Context, tenant, key string) ([]byte, error)
}

// SessionStoreKey computes the collision-free SHA-256 hex digest key for a
// (tenant, principalID, profileID) session binding.
func SessionStoreKey(tenant, principalID, profileID string) string {
	raw, _ := json.Marshal([3]string{tenant, principalID, profileID})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

type memoryStoreKey struct {
	tenant string
	key    string
}

// MemorySessionSecretStore is an in-memory SessionSecretStore for dev and tests.
type MemorySessionSecretStore struct {
	mu      sync.RWMutex
	records map[memoryStoreKey][]byte
}

// NewMemorySessionSecretStore constructs an empty MemorySessionSecretStore.
func NewMemorySessionSecretStore() *MemorySessionSecretStore {
	return &MemorySessionSecretStore{records: make(map[memoryStoreKey][]byte)}
}

func (m *MemorySessionSecretStore) Get(ctx context.Context, tenant, key string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if tenant == "" || key == "" {
		return nil, fmt.Errorf("tenant and key are required")
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	raw, ok := m.records[memoryStoreKey{tenant: tenant, key: key}]
	if !ok {
		return nil, ErrSessionNotFound
	}
	return append([]byte(nil), raw...), nil
}

func (m *MemorySessionSecretStore) Put(ctx context.Context, tenant, key string, value []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if tenant == "" || key == "" || len(value) == 0 {
		return fmt.Errorf("tenant, key, and non-empty value are required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.records == nil {
		m.records = make(map[memoryStoreKey][]byte)
	}
	m.records[memoryStoreKey{tenant: tenant, key: key}] = append([]byte(nil), value...)
	return nil
}

func (m *MemorySessionSecretStore) Delete(ctx context.Context, tenant, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if tenant == "" || key == "" {
		return fmt.Errorf("tenant and key are required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.records, memoryStoreKey{tenant: tenant, key: key})
	return nil
}

// OAuthPendingState records one pending PKCE authorization flow bound to a
// tenant, principal, profile, and redirect URI.
type OAuthPendingState struct {
	State       string    `json:"-"`
	Verifier    string    `json:"-"`
	TenantID    string    `json:"tenant_id"`
	PrincipalID string    `json:"principal_id"`
	ProfileID   string    `json:"profile_id"`
	RedirectURI string    `json:"redirect_uri"`
	CreatedAt   time.Time `json:"created_at"`
	ExpiresAt   time.Time `json:"expires_at"`
}

func (s OAuthPendingState) String() string {
	return fmt.Sprintf("OAuthPendingState{tenant=%s principal=%s profile=%s state=redacted verifier=redacted}", s.TenantID, s.PrincipalID, s.ProfileID)
}

func (s OAuthPendingState) GoString() string { return s.String() }

// PendingStateStore is a bounded, TTL-enforcing, single-use store for PKCE
// state and verifier tuples.
type PendingStateStore struct {
	mu         sync.Mutex
	ttl        time.Duration
	maxEntries int
	clock      func() time.Time
	// entries holds states in the order they were stored (lookups use Peek);
	// beyond maxEntries, expired states go first, then the oldest.
	entries *simplelru.LRU[string, OAuthPendingState]
}

// NewPendingStateStore creates a bounded pending-state store. When ttl <= 0 it
// defaults to 10m; when maxEntries <= 0 it defaults to 4096.
func NewPendingStateStore(ttl time.Duration, maxEntries int, clock func() time.Time) *PendingStateStore {
	if ttl <= 0 {
		ttl = DefaultPendingStateTTL
	}
	if maxEntries <= 0 {
		maxEntries = MaxPendingStates
	}
	if clock == nil {
		clock = time.Now
	}
	return &PendingStateStore{
		ttl:        ttl,
		maxEntries: maxEntries,
		clock:      clock,
	}
}

func (s *PendingStateStore) purgeExpiredLocked(now time.Time) {
	for _, state := range s.entries.Keys() {
		if st, ok := s.entries.Peek(state); ok && !now.Before(st.ExpiresAt) {
			s.entries.Remove(state)
		}
	}
}

// initLocked builds the store's map on first use, so a zero-value store
// works too.
func (s *PendingStateStore) initLocked() bool {
	if s.entries != nil {
		return true
	}
	if s.maxEntries <= 0 {
		s.maxEntries = MaxPendingStates
	}
	entries, err := simplelru.NewLRU[string, OAuthPendingState](s.maxEntries, nil)
	if err != nil {
		return false
	}
	s.entries = entries
	return true
}

// Put stores a pending state entry, evicting expired entries first and oldest
// FIFO entries if capacity (max 4096) is reached.
func (s *PendingStateStore) Put(st OAuthPendingState) error {
	if st.State == "" || st.Verifier == "" || st.TenantID == "" || st.PrincipalID == "" || st.ProfileID == "" || st.RedirectURI == "" {
		return fmt.Errorf("incomplete OAuth pending state")
	}
	now := s.clock().UTC()
	if st.CreatedAt.IsZero() {
		st.CreatedAt = now
	}
	if st.ExpiresAt.IsZero() {
		st.ExpiresAt = st.CreatedAt.Add(s.ttl)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.initLocked() {
		return fmt.Errorf("OAuth pending state store unavailable")
	}
	s.purgeExpiredLocked(now)
	// Remove first so a re-stored state moves to the newest position; Add
	// then evicts the oldest state if the store is still full.
	s.entries.Remove(st.State)
	s.entries.Add(st.State, st)
	return nil
}

// Consume atomically verifies (State, TenantID, PrincipalID, ProfileID) and
// expiry, deleting the state on single-use consumption.
func (s *PendingStateStore) Consume(state, tenantID, principalID, profileID string) (OAuthPendingState, error) {
	if state == "" || tenantID == "" || principalID == "" || profileID == "" {
		return OAuthPendingState{}, ErrInvalidOAuthState
	}
	now := s.clock().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entries == nil {
		return OAuthPendingState{}, ErrInvalidOAuthState
	}
	st, ok := s.entries.Peek(state)
	if !ok {
		return OAuthPendingState{}, ErrInvalidOAuthState
	}
	if !now.Before(st.ExpiresAt) {
		s.entries.Remove(state)
		return OAuthPendingState{}, ErrInvalidOAuthState
	}
	if subtle.ConstantTimeCompare([]byte(st.State), []byte(state)) != 1 ||
		st.TenantID != tenantID ||
		st.PrincipalID != principalID ||
		st.ProfileID != profileID {
		return OAuthPendingState{}, ErrInvalidOAuthState
	}
	s.entries.Remove(state)
	return st, nil
}

// Len returns the number of entries currently held (excluding lazily purged ones).
func (s *PendingStateStore) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entries == nil {
		return 0
	}
	return s.entries.Len()
}

func (s *PendingStateStore) consumeUnbound(state string) (OAuthPendingState, error) {
	if s == nil || state == "" {
		return OAuthPendingState{}, ErrInvalidOAuthState
	}
	now := s.clock().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entries == nil {
		return OAuthPendingState{}, ErrInvalidOAuthState
	}
	st, ok := s.entries.Peek(state)
	if !ok {
		return OAuthPendingState{}, ErrInvalidOAuthState
	}
	if !now.Before(st.ExpiresAt) {
		s.entries.Remove(state)
		return OAuthPendingState{}, ErrInvalidOAuthState
	}
	if subtle.ConstantTimeCompare([]byte(st.State), []byte(state)) != 1 {
		return OAuthPendingState{}, ErrInvalidOAuthState
	}
	s.entries.Remove(state)
	return st, nil
}

// PutContext stores st respecting ctx cancellation while preserving the legacy
// Put(OAuthPendingState) signature on PendingStateStore.
func (s *PendingStateStore) PutContext(ctx context.Context, st OAuthPendingState) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s == nil {
		return fmt.Errorf("pending OAuth state store is unavailable")
	}
	return s.Put(st)
}

// ConsumeContext validates and atomically consumes a pending state by state
// parameter while respecting ctx cancellation.
func (s *PendingStateStore) ConsumeContext(ctx context.Context, state string) (OAuthPendingState, error) {
	if err := ctx.Err(); err != nil {
		return OAuthPendingState{}, err
	}
	if s == nil {
		return OAuthPendingState{}, fmt.Errorf("pending OAuth state store is unavailable")
	}
	return s.consumeUnbound(state)
}

// Backend adapts s to PendingStateBackend without altering PendingStateStore's
// existing Put/Consume signatures.
func (s *PendingStateStore) Backend() PendingStateBackend {
	return &pendingStateAdapter{store: s}
}

// PendingStateBackend persists single-use OAuth PKCE pending state entries.
type PendingStateBackend interface {
	Put(ctx context.Context, st OAuthPendingState) error
	Consume(ctx context.Context, state string) (OAuthPendingState, error)
}

type boundPendingStateBackend interface {
	PendingStateBackend
	ConsumeBound(ctx context.Context, state, tenantID, principalID, profileID string) (OAuthPendingState, error)
}

type ttlPendingStateBackend interface {
	ttlDuration() time.Duration
}

type pendingStateAdapter struct {
	store *PendingStateStore
}

var (
	_ PendingStateBackend      = (*pendingStateAdapter)(nil)
	_ boundPendingStateBackend = (*pendingStateAdapter)(nil)
	_ ttlPendingStateBackend   = (*pendingStateAdapter)(nil)
)

func (a *pendingStateAdapter) Put(ctx context.Context, st OAuthPendingState) error {
	if a == nil || a.store == nil {
		return fmt.Errorf("pending OAuth state store is unavailable")
	}
	return a.store.PutContext(ctx, st)
}

func (a *pendingStateAdapter) Consume(ctx context.Context, state string) (OAuthPendingState, error) {
	if a == nil || a.store == nil {
		return OAuthPendingState{}, fmt.Errorf("pending OAuth state store is unavailable")
	}
	return a.store.ConsumeContext(ctx, state)
}

func (a *pendingStateAdapter) ConsumeBound(ctx context.Context, state, tenantID, principalID, profileID string) (OAuthPendingState, error) {
	if err := ctx.Err(); err != nil {
		return OAuthPendingState{}, err
	}
	if a == nil || a.store == nil {
		return OAuthPendingState{}, fmt.Errorf("pending OAuth state store is unavailable")
	}
	return a.store.Consume(state, tenantID, principalID, profileID)
}

func (a *pendingStateAdapter) ttlDuration() time.Duration {
	if a == nil || a.store == nil || a.store.ttl <= 0 {
		return DefaultPendingStateTTL
	}
	return a.store.ttl
}

// PendingStateResourceID computes the deterministic SHA-256 hex digest used as
// the resources.Store record ID for state so raw OAuth state tokens are never
// stored as resource IDs.
func PendingStateResourceID(state string) string {
	sum := sha256.Sum256([]byte(state))
	return hex.EncodeToString(sum[:])
}

type pendingStateRecordSpec struct {
	Version     string    `json:"version"`
	StateDigest string    `json:"state_digest"`
	Verifier    string    `json:"verifier"`
	TenantID    string    `json:"tenant_id"`
	PrincipalID string    `json:"principal_id"`
	ProfileID   string    `json:"profile_id"`
	RedirectURI string    `json:"redirect_uri"`
	CreatedAt   time.Time `json:"created_at"`
	ExpiresAt   time.Time `json:"expires_at"`
}

func (pendingStateRecordSpec) String() string   { return "pendingStateRecordSpec(redacted)" }
func (pendingStateRecordSpec) GoString() string { return "pendingStateRecordSpec(redacted)" }

// ResourcePendingStateStore persists single-use OAuth PKCE pending state
// tuples in a resources.Store using CAS creation and revision-checked deletion
// so concurrent replicas cannot consume the same state twice.
type ResourcePendingStateStore struct {
	store resources.Store
	ttl   time.Duration
	clock func() time.Time
}

var (
	_ PendingStateBackend      = (*ResourcePendingStateStore)(nil)
	_ boundPendingStateBackend = (*ResourcePendingStateStore)(nil)
	_ ttlPendingStateBackend   = (*ResourcePendingStateStore)(nil)
)

// NewResourcePendingStateStore constructs a durable PendingStateBackend over store.
// When ttl <= 0 it defaults to DefaultPendingStateTTL; when clock is nil it uses time.Now.
func NewResourcePendingStateStore(store resources.Store, ttl time.Duration, clock func() time.Time) *ResourcePendingStateStore {
	if ttl <= 0 {
		ttl = DefaultPendingStateTTL
	}
	if clock == nil {
		clock = time.Now
	}
	return &ResourcePendingStateStore{
		store: store,
		ttl:   ttl,
		clock: clock,
	}
}

func (*ResourcePendingStateStore) String() string   { return "ResourcePendingStateStore{redacted}" }
func (*ResourcePendingStateStore) GoString() string { return "ResourcePendingStateStore{redacted}" }

func (s *ResourcePendingStateStore) ttlDuration() time.Duration {
	if s == nil || s.ttl <= 0 {
		return DefaultPendingStateTTL
	}
	return s.ttl
}

func (s *ResourcePendingStateStore) now() time.Time {
	if s != nil && s.clock != nil {
		return s.clock().UTC()
	}
	return time.Now().UTC()
}

// Put persists st using CAS creation (expected=0) keyed by the SHA-256 hex
// digest of st.State under PendingStatePlatformTenant / KindPendingState.
func (s *ResourcePendingStateStore) Put(ctx context.Context, st OAuthPendingState) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s == nil || s.store == nil {
		return fmt.Errorf("delegated OAuth pending state store is unavailable")
	}
	if st.State == "" || st.Verifier == "" || st.TenantID == "" || st.PrincipalID == "" || st.ProfileID == "" || st.RedirectURI == "" {
		return fmt.Errorf("incomplete OAuth pending state")
	}
	if len(st.State) > 4096 || len(st.Verifier) > 4096 || len(st.TenantID) > 512 || len(st.PrincipalID) > 512 || len(st.ProfileID) > 128 || len(st.RedirectURI) > 2048 {
		return fmt.Errorf("OAuth pending state exceeds field bounds")
	}
	now := s.now()
	if st.CreatedAt.IsZero() {
		st.CreatedAt = now
	}
	if st.ExpiresAt.IsZero() {
		st.ExpiresAt = st.CreatedAt.Add(s.ttlDuration())
	}
	if !st.ExpiresAt.After(st.CreatedAt) {
		return fmt.Errorf("OAuth pending state expiration must follow creation")
	}

	digest := PendingStateResourceID(st.State)
	raw, err := json.Marshal(pendingStateRecordSpec{
		Version:     "v1",
		StateDigest: digest,
		Verifier:    st.Verifier,
		TenantID:    st.TenantID,
		PrincipalID: st.PrincipalID,
		ProfileID:   st.ProfileID,
		RedirectURI: st.RedirectURI,
		CreatedAt:   st.CreatedAt.UTC(),
		ExpiresAt:   st.ExpiresAt.UTC(),
	})
	if err != nil {
		return fmt.Errorf("failed to encode OAuth pending state")
	}
	rec := resources.Record{
		TenantID: PendingStatePlatformTenant,
		Kind:     KindPendingState,
		ID:       digest,
		Spec:     raw,
	}
	if _, err := s.store.Put(ctx, rec, 0); err != nil {
		if errors.Is(err, resources.ErrConflict) {
			existing, gerr := s.store.Get(ctx, PendingStatePlatformTenant, KindPendingState, digest)
			if gerr == nil {
				if existingSpec, derr := decodePendingStateSpec(existing.Spec); derr == nil && !now.Before(existingSpec.ExpiresAt) {
					if delErr := s.store.Delete(ctx, PendingStatePlatformTenant, KindPendingState, digest, existing.Revision); delErr == nil {
						if _, retryErr := s.store.Put(ctx, rec, 0); retryErr == nil {
							return nil
						} else if errors.Is(retryErr, context.Canceled) || errors.Is(retryErr, context.DeadlineExceeded) {
							return retryErr
						}
					} else if errors.Is(delErr, context.Canceled) || errors.Is(delErr, context.DeadlineExceeded) {
						return delErr
					}
				}
			} else if errors.Is(gerr, context.Canceled) || errors.Is(gerr, context.DeadlineExceeded) {
				return gerr
			}
			return fmt.Errorf("OAuth pending state conflict")
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return fmt.Errorf("failed to persist OAuth pending state")
	}
	return nil
}

// Consume atomically verifies and deletes the pending state identified by state.
// Expired, missing, or concurrently consumed entries fail closed with ErrInvalidOAuthState.
func (s *ResourcePendingStateStore) Consume(ctx context.Context, state string) (OAuthPendingState, error) {
	return s.consume(ctx, state, "", "", "", false)
}

// ConsumeBound atomically verifies binding (tenantID, principalID, profileID) and
// expiry before deleting the pending state so cross-principal replay attempts
// fail closed without invalidating the legitimate owner's state.
func (s *ResourcePendingStateStore) ConsumeBound(ctx context.Context, state, tenantID, principalID, profileID string) (OAuthPendingState, error) {
	if tenantID == "" || principalID == "" || profileID == "" {
		return OAuthPendingState{}, ErrInvalidOAuthState
	}
	return s.consume(ctx, state, tenantID, principalID, profileID, true)
}

func (s *ResourcePendingStateStore) consume(ctx context.Context, state, tenantID, principalID, profileID string, checkBinding bool) (OAuthPendingState, error) {
	if err := ctx.Err(); err != nil {
		return OAuthPendingState{}, err
	}
	if s == nil || s.store == nil {
		return OAuthPendingState{}, fmt.Errorf("delegated OAuth pending state store is unavailable")
	}
	if state == "" || len(state) > 4096 {
		return OAuthPendingState{}, ErrInvalidOAuthState
	}
	digest := PendingStateResourceID(state)
	rec, err := s.store.Get(ctx, PendingStatePlatformTenant, KindPendingState, digest)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return OAuthPendingState{}, ErrInvalidOAuthState
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return OAuthPendingState{}, err
		}
		return OAuthPendingState{}, fmt.Errorf("failed to read OAuth pending state")
	}
	spec, err := decodePendingStateSpec(rec.Spec)
	if err != nil {
		return OAuthPendingState{}, ErrInvalidOAuthState
	}
	if subtle.ConstantTimeCompare([]byte(spec.StateDigest), []byte(digest)) != 1 {
		return OAuthPendingState{}, ErrInvalidOAuthState
	}
	now := s.now()
	if !now.Before(spec.ExpiresAt) {
		if delErr := s.store.Delete(ctx, PendingStatePlatformTenant, KindPendingState, digest, rec.Revision); delErr != nil &&
			!errors.Is(delErr, resources.ErrNotFound) &&
			!errors.Is(delErr, resources.ErrConflict) {
			if errors.Is(delErr, context.Canceled) || errors.Is(delErr, context.DeadlineExceeded) {
				return OAuthPendingState{}, delErr
			}
			return OAuthPendingState{}, fmt.Errorf("%w: expired state cleanup failed", ErrInvalidOAuthState)
		}
		return OAuthPendingState{}, ErrInvalidOAuthState
	}
	if checkBinding {
		if spec.TenantID != tenantID || spec.PrincipalID != principalID || spec.ProfileID != profileID {
			return OAuthPendingState{}, ErrInvalidOAuthState
		}
	}
	if delErr := s.store.Delete(ctx, PendingStatePlatformTenant, KindPendingState, digest, rec.Revision); delErr != nil {
		if errors.Is(delErr, resources.ErrNotFound) || errors.Is(delErr, resources.ErrConflict) {
			return OAuthPendingState{}, ErrInvalidOAuthState
		}
		if errors.Is(delErr, context.Canceled) || errors.Is(delErr, context.DeadlineExceeded) {
			return OAuthPendingState{}, delErr
		}
		return OAuthPendingState{}, fmt.Errorf("failed to consume OAuth pending state")
	}
	return OAuthPendingState{
		State:       state,
		Verifier:    spec.Verifier,
		TenantID:    spec.TenantID,
		PrincipalID: spec.PrincipalID,
		ProfileID:   spec.ProfileID,
		RedirectURI: spec.RedirectURI,
		CreatedAt:   spec.CreatedAt.UTC(),
		ExpiresAt:   spec.ExpiresAt.UTC(),
	}, nil
}

func decodePendingStateSpec(raw []byte) (pendingStateRecordSpec, error) {
	if len(raw) == 0 || len(raw) > maxOAuthResponseBytes {
		return pendingStateRecordSpec{}, fmt.Errorf("invalid OAuth pending state size")
	}
	var spec pendingStateRecordSpec
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&spec); err != nil || dec.Decode(new(any)) != io.EOF {
		return pendingStateRecordSpec{}, fmt.Errorf("invalid OAuth pending state")
	}
	if spec.Version != "v1" || spec.StateDigest == "" || spec.Verifier == "" ||
		spec.TenantID == "" || spec.PrincipalID == "" || spec.ProfileID == "" || spec.RedirectURI == "" ||
		spec.CreatedAt.IsZero() || spec.ExpiresAt.IsZero() || !spec.ExpiresAt.After(spec.CreatedAt) {
		return pendingStateRecordSpec{}, fmt.Errorf("incomplete OAuth pending state")
	}
	return spec, nil
}

// OAuthAuthorizationStart is the public output of StartAuthorization.
// It NEVER returns the PKCE code_verifier.
type OAuthAuthorizationStart struct {
	AuthorizationURL string    `json:"authorization_url"`
	State            string    `json:"state"`
	ExpiresAt        time.Time `json:"expires_at"`
}

// OAuthSessionStatus is the public status of a delegated OAuth session.
// It NEVER returns raw tokens.
type OAuthSessionStatus struct {
	ProfileID       string    `json:"profile_id"`
	Connected       bool      `json:"connected"`
	Scopes          []string  `json:"scopes,omitempty"`
	ExpiresAt       time.Time `json:"expires_at,omitempty"`
	HasRefreshToken bool      `json:"has_refresh_token"`
}

// OAuthBrokerConfig configures an OAuthBroker.
type OAuthBrokerConfig struct {
	HTTP                 *http.Client
	Secrets              SecretResolver
	Sessions             SessionSecretStore
	PendingStates        *PendingStateStore
	PendingStatesBackend PendingStateBackend
	Clock                func() time.Time
	RefreshLead          time.Duration
	// SessionCacheTTL enables a bounded short-lived per-replica cache of
	// validated delegated access tokens (0 disables; max 5m).
	SessionCacheTTL time.Duration
	AllowLoopback   bool
}

type keyedMutex struct {
	mu   sync.Mutex
	refs int
}

// OAuthBroker brokers plane-agnostic delegated user OAuth PKCE authorization
// and refresh flows without leaking tokens or secrets.
type OAuthBroker struct {
	httpClient    *http.Client
	secrets       SecretResolver
	sessions      SessionSecretStore
	pendingStates PendingStateBackend
	pendingTTL    time.Duration
	clock         func() time.Time
	refreshLead   time.Duration
	allowLoopback bool

	local     *accessOverlay
	readCache *sessionReadCache
	reads     singleflight.Group
	refreshes singleflight.Group
	locksMu   sync.Mutex
	locks     map[string]*keyedMutex
	clientsMu sync.Mutex
	clients   map[string]*http.Client
}

// NewOAuthBroker validates cfg and builds a fail-closed OAuthBroker.
func NewOAuthBroker(cfg OAuthBrokerConfig) (*OAuthBroker, error) {
	if cfg.Sessions == nil {
		return nil, fmt.Errorf("delegated OAuth broker requires a SessionSecretStore")
	}
	clock := cfg.Clock
	if clock == nil {
		clock = time.Now
	}
	lead := cfg.RefreshLead
	if lead == 0 {
		lead = DefaultRefreshLead
	}
	if lead < 0 || lead > 15*time.Minute {
		return nil, fmt.Errorf("invalid OAuth refresh lead")
	}
	if cfg.SessionCacheTTL < 0 || cfg.SessionCacheTTL > 5*time.Minute {
		return nil, fmt.Errorf("invalid OAuth session cache TTL")
	}
	pendingBackend := cfg.PendingStatesBackend
	if pendingBackend == nil {
		pendingStore := cfg.PendingStates
		if pendingStore == nil {
			pendingStore = NewPendingStateStore(DefaultPendingStateTTL, MaxPendingStates, clock)
		}
		pendingBackend = pendingStore.Backend()
	}
	pendingTTL := DefaultPendingStateTTL
	if ttlProvider, ok := pendingBackend.(ttlPendingStateBackend); ok {
		if d := ttlProvider.ttlDuration(); d > 0 {
			pendingTTL = d
		}
	}
	var clientCopy *http.Client
	if cfg.HTTP != nil {
		c := *cfg.HTTP
		if c.Timeout == 0 || c.Timeout > 30*time.Second {
			c.Timeout = 15 * time.Second
		}
		c.Jar = nil
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		clientCopy = &c
	}
	return &OAuthBroker{
		httpClient:    clientCopy,
		secrets:       cfg.Secrets,
		sessions:      cfg.Sessions,
		local:         newAccessOverlay(cfg.Sessions),
		readCache:     newSessionReadCache(cfg.SessionCacheTTL),
		pendingStates: pendingBackend,
		pendingTTL:    pendingTTL,
		clock:         clock,
		refreshLead:   lead,
		allowLoopback: cfg.AllowLoopback,
		locks:         make(map[string]*keyedMutex),
		clients:       make(map[string]*http.Client),
	}, nil
}

// Close clears local access tokens and closes pooled idle HTTP connections.
func (b *OAuthBroker) Close() {
	if b == nil {
		return
	}
	b.local.close()
	b.readCache.close()
	b.clientsMu.Lock()
	for orig, c := range b.clients {
		c.CloseIdleConnections()
		delete(b.clients, orig)
	}
	b.clientsMu.Unlock()
}

// EvictCachedAccessToken drops any short-lived per-replica cached access token
// for (tenant, principalID, profileID), forcing the next AccessToken call to
// consult authoritative storage (for example after an upstream 401/403).
func (b *OAuthBroker) EvictCachedAccessToken(tenant, principalID, profileID string) {
	if b == nil || tenant == "" || principalID == "" || profileID == "" {
		return
	}
	b.readCache.invalidate(SessionStoreKey(tenant, principalID, profileID))
}

func (b *OAuthBroker) now() time.Time {
	if b != nil && b.clock != nil {
		return b.clock().UTC()
	}
	return time.Now().UTC()
}

// Serialize session mutations in one broker. A refresh must never hold this
// lock across the provider round trip, which can outlast a new login.
func (b *OAuthBroker) lockSession(key string) func() {
	b.locksMu.Lock()
	kl := b.locks[key]
	if kl == nil {
		kl = &keyedMutex{}
		b.locks[key] = kl
	}
	kl.refs++
	b.locksMu.Unlock()
	kl.mu.Lock()
	return func() {
		kl.mu.Unlock()
		b.locksMu.Lock()
		kl.refs--
		if kl.refs == 0 {
			delete(b.locks, key)
		}
		b.locksMu.Unlock()
	}
}

func randomURLSafe32() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

func pkceS256Challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func (b *OAuthBroker) checkReady() error {
	if b == nil || b.sessions == nil || b.pendingStates == nil {
		return fmt.Errorf("delegated OAuth broker is not initialized")
	}
	return nil
}

func (b *OAuthBroker) validateInputs(tenant, principalID string, profile OAuthProfile) (OAuthProfile, error) {
	if !boundedPrintable(tenant, 512) || !boundedPrintable(principalID, 512) {
		return OAuthProfile{}, fmt.Errorf("tenant and principal_id are required")
	}
	return normalizeOAuthProfile(profile.ID, profile, b.allowLoopback)
}

// StartAuthorization initiates a PKCE S256 authorization code flow for
// (tenant, principalID, profile) bound to an allowlisted redirectURI.
func (b *OAuthBroker) StartAuthorization(ctx context.Context, tenant, principalID string, profile OAuthProfile, redirectURI string) (OAuthAuthorizationStart, error) {
	if err := ctx.Err(); err != nil {
		return OAuthAuthorizationStart{}, err
	}
	if err := b.checkReady(); err != nil {
		return OAuthAuthorizationStart{}, err
	}
	norm, err := b.validateInputs(tenant, principalID, profile)
	if err != nil {
		return OAuthAuthorizationStart{}, err
	}
	if err := ValidateRedirectURI(redirectURI); err != nil || !slices.Contains(norm.RedirectURIs, redirectURI) {
		return OAuthAuthorizationStart{}, fmt.Errorf("redirect_uri is not registered on profile %q", norm.ID)
	}
	state, err := randomURLSafe32()
	if err != nil {
		return OAuthAuthorizationStart{}, fmt.Errorf("could not generate OAuth state")
	}
	verifier, err := randomURLSafe32()
	if err != nil {
		return OAuthAuthorizationStart{}, fmt.Errorf("could not generate PKCE verifier")
	}
	now := b.now()
	ttl := b.pendingTTL
	if ttl <= 0 {
		ttl = DefaultPendingStateTTL
	}
	expiresAt := now.Add(ttl)
	if err := b.pendingStates.Put(ctx, OAuthPendingState{
		State:       state,
		Verifier:    verifier,
		TenantID:    tenant,
		PrincipalID: principalID,
		ProfileID:   norm.ID,
		RedirectURI: redirectURI,
		CreatedAt:   now,
		ExpiresAt:   expiresAt,
	}); err != nil {
		return OAuthAuthorizationStart{}, err
	}
	authURL, err := url.Parse(norm.AuthorizationEndpoint)
	if err != nil {
		return OAuthAuthorizationStart{}, fmt.Errorf("invalid authorization endpoint")
	}
	q := authURL.Query()
	q.Set("response_type", "code")
	q.Set("client_id", norm.ClientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("state", state)
	q.Set("code_challenge", pkceS256Challenge(verifier))
	q.Set("code_challenge_method", "S256")
	if len(norm.Scopes) > 0 {
		q.Set("scope", strings.Join(norm.Scopes, " "))
	}
	if norm.HostedDomain != "" {
		q.Set("hd", norm.HostedDomain)
	}
	if norm.AccessTypeOffline {
		q.Set("access_type", "offline")
		if norm.Preset == OAuthPresetGoogleWorkspace {
			q.Set("prompt", "consent")
		}
	}
	authURL.RawQuery = q.Encode()
	return OAuthAuthorizationStart{
		AuthorizationURL: authURL.String(),
		State:            state,
		ExpiresAt:        expiresAt,
	}, nil
}

// CompleteAuthorization validates and atomically consumes the single-use state,
// exchanges the authorization code + PKCE verifier at TokenEndpoint, persists
// the sealed OAuthSession, and returns public session status (never tokens).
func (b *OAuthBroker) CompleteAuthorization(ctx context.Context, tenant, principalID string, profile OAuthProfile, code, state string) (OAuthSessionStatus, error) {
	if err := ctx.Err(); err != nil {
		return OAuthSessionStatus{}, err
	}
	if err := b.checkReady(); err != nil {
		return OAuthSessionStatus{}, err
	}
	if code == "" || len(code) > 8192 || strings.ContainsAny(code, "\x00\r\n") {
		return OAuthSessionStatus{}, fmt.Errorf("authorization code is required")
	}
	norm, err := b.validateInputs(tenant, principalID, profile)
	if err != nil {
		return OAuthSessionStatus{}, err
	}
	if state == "" {
		return OAuthSessionStatus{}, ErrInvalidOAuthState
	}
	var pending OAuthPendingState
	if bound, ok := b.pendingStates.(boundPendingStateBackend); ok {
		pending, err = bound.ConsumeBound(ctx, state, tenant, principalID, norm.ID)
	} else {
		pending, err = b.pendingStates.Consume(ctx, state)
		if err == nil && (subtle.ConstantTimeCompare([]byte(pending.State), []byte(state)) != 1 ||
			pending.TenantID != tenant ||
			pending.PrincipalID != principalID ||
			pending.ProfileID != norm.ID ||
			pending.Verifier == "" ||
			pending.RedirectURI == "" ||
			!b.now().Before(pending.ExpiresAt)) {
			err = ErrInvalidOAuthState
		}
	}
	if err != nil {
		return OAuthSessionStatus{}, err
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"code_verifier": {pending.Verifier},
		"redirect_uri":  {pending.RedirectURI},
		"client_id":     {norm.ClientID},
	}
	if err := b.attachClientSecret(ctx, tenant, norm, form); err != nil {
		return OAuthSessionStatus{}, err
	}
	tok, statusCode, _, err := b.postTokenForm(ctx, norm.TokenEndpoint, form)
	if err != nil {
		if statusCode == http.StatusBadRequest || statusCode == http.StatusUnauthorized {
			return OAuthSessionStatus{}, fmt.Errorf("OAuth code exchange was rejected (HTTP %d)", statusCode)
		}
		return OAuthSessionStatus{}, err
	}
	scopes := tok.scopes
	if len(scopes) == 0 && len(norm.Scopes) > 0 {
		scopes = append([]string(nil), norm.Scopes...)
	}
	now := b.now()
	sess := OAuthSession{
		TenantID:      tenant,
		PrincipalID:   principalID,
		ProfileID:     norm.ID,
		Issuer:        norm.Issuer,
		GrantedScopes: scopes,
		ExpiresAt:     now.Add(time.Duration(tok.expiresIn) * time.Second),
		UpdatedAt:     now,
		AccessToken:   tok.accessToken,
		RefreshToken:  tok.refreshToken,
		IDToken:       tok.idToken,
	}
	sealed, err := MarshalSealedSession(sess)
	if err != nil {
		return OAuthSessionStatus{}, err
	}
	storeKey := SessionStoreKey(tenant, principalID, norm.ID)
	unlock := b.lockSession(storeKey)
	defer unlock()
	b.local.forget(storeKey)
	b.readCache.invalidate(storeKey)
	if err := b.sessions.Put(ctx, tenant, storeKey, sealed); err != nil {
		if errors.Is(err, ErrSessionStoragePolicyMismatch) {
			return OAuthSessionStatus{}, ErrSessionStoragePolicyMismatch
		}
		return OAuthSessionStatus{}, fmt.Errorf("failed to persist delegated OAuth session")
	}
	return OAuthSessionStatus{
		ProfileID:       norm.ID,
		Connected:       true,
		Scopes:          append([]string(nil), sess.GrantedScopes...),
		ExpiresAt:       sess.ExpiresAt,
		HasRefreshToken: sess.RefreshToken != "",
	}, nil
}

// AccessToken returns a valid delegated access token for (tenant, principalID,
// profile), transparently refreshing via singleflight when within the refresh
// lead window. It returns ErrDelegatedOAuthRequired when no usable session or
// refresh path remains.
func (b *OAuthBroker) AccessToken(ctx context.Context, tenant, principalID string, profile OAuthProfile) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := b.checkReady(); err != nil {
		return "", err
	}
	norm, err := b.validateInputs(tenant, principalID, profile)
	if err != nil {
		return "", err
	}
	storeKey := SessionStoreKey(tenant, principalID, norm.ID)
	var digest [sha256.Size]byte
	if b.readCache != nil {
		digest = profileDigest(norm)
		if tok, ok := b.readCache.get(storeKey, digest, b.now(), b.refreshLead); ok {
			return tok, nil
		}
	}
	sess, refresh, err := b.loadOrCoalesceSessionForAccess(ctx, tenant, principalID, norm, storeKey, digest)
	if err != nil || !refresh {
		return sess.AccessToken, err
	}

	// Share failures as well as successes. A new grant or profile revision
	// must never join a refresh for a different credential configuration.
	binding := sess.binding
	flight := string(binding[:])
	result := b.refreshes.DoChan(flight, func() (any, error) {
		// The initiating caller can time out after the provider rotates the
		// grant. Bound this work independently of every caller's deadline.
		shared, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		return b.refreshAccessToken(shared, tenant, principalID, norm, binding)
	})
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case r := <-result:
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if r.Err != nil {
			return "", r.Err
		}
		return r.Val.(string), nil
	}
}

type accessLoadResult struct {
	sess    grantSnapshot
	refresh bool
}

func (b *OAuthBroker) loadOrCoalesceSessionForAccess(ctx context.Context, tenant, principalID string, norm OAuthProfile, storeKey string, digest [sha256.Size]byte) (grantSnapshot, bool, error) {
	if b.readCache == nil {
		return b.sessionForAccess(ctx, tenant, principalID, norm, false)
	}
	flightKey := storeKey + "\x00" + string(digest[:])
	ch := b.reads.DoChan(flightKey, func() (any, error) {
		shared, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		gen := b.readCache.generation(storeKey)
		sess, refresh, err := b.sessionForAccess(shared, tenant, principalID, norm, false)
		if err != nil {
			return nil, err
		}
		if !refresh && sess.AccessToken != "" {
			b.readCache.put(storeKey, digest, gen, sess.AccessToken, sess.UpdatedAt, sess.ExpiresAt, b.now(), b.refreshLead, sess.RefreshToken != "")
		}
		return accessLoadResult{sess: sess, refresh: refresh}, nil
	})
	select {
	case <-ctx.Done():
		return grantSnapshot{}, false, ctx.Err()
	case r := <-ch:
		if err := ctx.Err(); err != nil {
			return grantSnapshot{}, false, err
		}
		if r.Err != nil {
			return grantSnapshot{}, false, r.Err
		}
		res := r.Val.(accessLoadResult)
		return res.sess, res.refresh, nil
	}
}

// sessionForAccess returns a usable session, one requiring refresh, or an
// error with no credentials. A non-refreshable token stays usable until expiry.
func (b *OAuthBroker) sessionForAccess(ctx context.Context, tenant, principalID string, profile OAuthProfile, forRefresh bool) (grantSnapshot, bool, error) {
	sess, exists, err := b.loadSession(ctx, tenant, principalID, profile, forRefresh)
	if err != nil {
		return grantSnapshot{}, false, err
	}
	now := b.now()
	if !exists || (sess.RefreshToken == "" && !now.Before(sess.ExpiresAt)) {
		return grantSnapshot{}, false, ErrDelegatedOAuthRequired
	}
	b.local.apply(&sess, now, b.refreshLead)
	return sess, sess.RefreshToken != "" && !now.Add(b.refreshLead).Before(sess.ExpiresAt), nil
}

func (b *OAuthBroker) refreshAccessToken(ctx context.Context, tenant, principalID string, norm OAuthProfile, binding [sha256.Size]byte) (string, error) {
	// A previous refresh may have completed between the fast read and
	// joining the flight. Never exchange a new grant under an old flight.
	sess, refresh, err := b.sessionForAccess(ctx, tenant, principalID, norm, true)
	if err != nil || !refresh {
		return sess.AccessToken, err
	}
	if sess.binding != binding {
		return "", fmt.Errorf("delegated OAuth session changed before refresh")
	}
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {sess.RefreshToken},
		"client_id":     {norm.ClientID},
	}
	if err := b.attachClientSecret(ctx, tenant, norm, form); err != nil {
		return "", err
	}
	tok, _, rejection, err := b.postTokenForm(ctx, norm.TokenEndpoint, form)
	if err != nil && rejection == "" {
		return "", err
	}

	return b.finishRefresh(ctx, norm, sess, tok, rejection)
}

// Recheck after the provider responds. A login or revocation can finish
// while the refresh is in flight. This is not a cross-replica store CAS.
func (b *OAuthBroker) finishRefresh(ctx context.Context, norm OAuthProfile, sess grantSnapshot, tok parsedTokenResponse, rejection refreshRejection) (string, error) {
	now := b.now()
	ttl := time.Duration(tok.expiresIn) * time.Second
	deadline := time.Now().Add(ttl)
	unlock := b.lockSession(sess.key)
	defer unlock()
	commitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	current, exists, err := b.loadSession(commitCtx, sess.TenantID, sess.PrincipalID, norm, false)
	if err != nil {
		return "", err
	}
	if !exists {
		return "", ErrDelegatedOAuthRequired
	}
	if current.binding != sess.binding {
		b.local.apply(&current, b.now(), 0)
		if b.now().Before(current.ExpiresAt) {
			return current.AccessToken, nil
		}
		return "", fmt.Errorf("delegated OAuth session changed during refresh")
	}
	if rejection != "" {
		b.local.forget(sess.key)
		b.readCache.invalidate(sess.key)
		if err := b.sessions.Delete(commitCtx, sess.TenantID, sess.key); err != nil {
			return "", fmt.Errorf("failed to retire rejected delegated OAuth session")
		}
		return "", rejection
	}

	sess.AccessToken = tok.accessToken
	if tok.refreshToken != "" {
		sess.RefreshToken = tok.refreshToken
	}
	if tok.idToken != "" {
		sess.IDToken = tok.idToken
	}
	if len(tok.scopes) > 0 {
		sess.GrantedScopes = tok.scopes
	}
	sess.ExpiresAt = now.Add(ttl)
	sess.UpdatedAt = now
	return b.saveRefresh(commitCtx, norm, current.OAuthSession, sess, deadline)
}

func (b *OAuthBroker) saveRefresh(ctx context.Context, norm OAuthProfile, old OAuthSession, next grantSnapshot, deadline time.Time) (string, error) {
	// OIDC providers mint a fresh id_token on every refresh when openid is in
	// scope. OAuthBroker serves access tokens only and never exposes IDToken,
	// so an id_token-only rotation stays in broker memory alongside the access
	// token instead of writing a new Secret Manager version every hour.
	stable := b.local != nil && old.RefreshToken == next.RefreshToken &&
		sameScopeSet(old.GrantedScopes, next.GrantedScopes) &&
		next.AccessToken != next.RefreshToken && next.AccessToken != next.IDToken
	b.readCache.invalidate(next.key)
	if !stable {
		// Preserve rotations even if the caller disconnects or the access
		// token expires while waiting for the durable write.
		b.local.forget(next.key)
		sealed, err := MarshalSealedSession(next.OAuthSession)
		if err != nil {
			return "", err
		}
		if err := b.sessions.Put(ctx, next.TenantID, next.key, sealed); err != nil {
			if errors.Is(err, ErrSessionStoragePolicyMismatch) {
				return "", ErrSessionStoragePolicyMismatch
			}
			return "", fmt.Errorf("failed to persist refreshed OAuth session")
		}
	}
	now := b.now()
	if now.Before(next.UpdatedAt) || !now.Before(next.ExpiresAt) || time.Until(deadline) <= 0 {
		return "", fmt.Errorf("refreshed OAuth access token expired before dispatch")
	}
	if stable {
		b.local.remember(next, deadline)
	}
	if b.readCache != nil {
		gen := b.readCache.generation(next.key)
		b.readCache.put(next.key, profileDigest(norm), gen, next.AccessToken, next.UpdatedAt, next.ExpiresAt, now, b.refreshLead, next.RefreshToken != "")
	}
	return next.AccessToken, nil
}

// Status returns the public status of (tenant, principalID, profile) without
// returning any token material.
func (b *OAuthBroker) Status(ctx context.Context, tenant, principalID string, profile OAuthProfile) (OAuthSessionStatus, error) {
	if err := ctx.Err(); err != nil {
		return OAuthSessionStatus{}, err
	}
	if err := b.checkReady(); err != nil {
		return OAuthSessionStatus{}, err
	}
	norm, err := b.validateInputs(tenant, principalID, profile)
	if err != nil {
		return OAuthSessionStatus{}, err
	}
	sess, exists, err := b.loadSession(ctx, tenant, principalID, norm, false)
	if err != nil {
		return OAuthSessionStatus{}, err
	}
	if !exists {
		return OAuthSessionStatus{ProfileID: norm.ID, Connected: false}, nil
	}
	now := b.now()
	b.local.apply(&sess, now, 0)
	connected := now.Before(sess.ExpiresAt) || sess.RefreshToken != ""
	return OAuthSessionStatus{
		ProfileID:       norm.ID,
		Connected:       connected,
		Scopes:          append([]string(nil), sess.GrantedScopes...),
		ExpiresAt:       sess.ExpiresAt,
		HasRefreshToken: sess.RefreshToken != "",
	}, nil
}

// Revoke deletes the stored delegated OAuth session and, when
// RevocationEndpoint is configured, submits an RFC 7009 token revocation.
func (b *OAuthBroker) Revoke(ctx context.Context, tenant, principalID string, profile OAuthProfile) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := b.checkReady(); err != nil {
		return err
	}
	norm, err := b.validateInputs(tenant, principalID, profile)
	if err != nil {
		return err
	}
	storeKey := SessionStoreKey(tenant, principalID, norm.ID)
	unlock := b.lockSession(storeKey)
	defer unlock()
	sess, exists, loadErr := b.loadSession(ctx, tenant, principalID, norm, false)
	var remoteErr error
	if loadErr == nil && exists && norm.RevocationEndpoint != "" {
		token := sess.RefreshToken
		if token == "" {
			token = sess.AccessToken
		}
		if token != "" {
			remoteErr = b.postRevocation(ctx, tenant, norm, token)
		}
	}
	b.local.forget(storeKey)
	b.readCache.invalidate(storeKey)
	delErr := b.sessions.Delete(ctx, tenant, storeKey)
	if delErr != nil {
		if errors.Is(delErr, ErrSessionStoragePolicyMismatch) {
			return ErrSessionStoragePolicyMismatch
		}
		return fmt.Errorf("failed to delete delegated OAuth session")
	}
	if remoteErr != nil {
		return remoteErr
	}
	return nil
}

func isNotFoundErr(err error) bool {
	return errors.Is(err, ErrSessionNotFound) || errors.Is(err, resources.ErrNotFound)
}

func (b *OAuthBroker) readSession(ctx context.Context, tenant, key string, forRefresh bool) ([]byte, string, error) {
	if store, ok := b.sessions.(VersionedSessionSecretStore); ok {
		raw, version, err := store.GetSessionVersion(ctx, tenant, key, forRefresh)
		if err == nil && version == "" {
			return nil, "", fmt.Errorf("missing delegated OAuth session version")
		}
		return raw, version, err
	}
	read := b.sessions.Get
	if guarded, ok := b.sessions.(sessionRefreshReader); forRefresh && ok {
		read = guarded.GetForRefresh
	}
	raw, err := read(ctx, tenant, key)
	return raw, "", err
}

func (b *OAuthBroker) loadSession(ctx context.Context, tenant, principalID string, profile OAuthProfile, forRefresh bool) (grantSnapshot, bool, error) {
	key := SessionStoreKey(tenant, principalID, profile.ID)
	raw, version, err := b.readSession(ctx, tenant, key, forRefresh)
	if err != nil {
		b.local.forget(key)
		b.readCache.invalidate(key)
		if isNotFoundErr(err) {
			return grantSnapshot{}, false, nil
		}
		if errors.Is(err, ErrSessionRefreshUnavailable) {
			return grantSnapshot{}, false, ErrSessionRefreshUnavailable
		}
		if errors.Is(err, ErrSessionStoragePolicyMismatch) {
			return grantSnapshot{}, false, ErrSessionStoragePolicyMismatch
		}
		return grantSnapshot{}, false, fmt.Errorf("failed to read delegated OAuth session")
	}
	sess, err := UnmarshalSealedSession(raw)
	if err != nil {
		b.local.forget(key)
		b.readCache.invalidate(key)
		return grantSnapshot{}, false, err
	}
	if sess.TenantID != tenant || sess.PrincipalID != principalID || sess.ProfileID != profile.ID || sess.Issuer != profile.Issuer {
		b.local.forget(key)
		b.readCache.invalidate(key)
		return grantSnapshot{}, false, fmt.Errorf("delegated OAuth session binding mismatch")
	}
	return grantSnapshot{OAuthSession: sess, key: key, binding: grantBinding(raw, version, profile)}, true, nil
}

func (b *OAuthBroker) attachClientSecret(ctx context.Context, tenant string, profile OAuthProfile, form url.Values) error {
	if profile.ClientSecretRef == "" {
		return nil
	}
	if b.secrets == nil {
		return fmt.Errorf("secret resolver is not configured")
	}
	secret, err := b.secrets.Resolve(ctx, tenant, profile.ClientSecretRef)
	if err != nil || secret == "" || strings.ContainsAny(secret, "\x00\r\n") {
		return fmt.Errorf("delegated OAuth client secret could not be resolved")
	}
	form.Set("client_secret", secret)
	return nil
}

const maxBrokerPooledClients = 256

func (b *OAuthBroker) clientForEndpoint(endpoint string) (*http.Client, func(), error) {
	if b.httpClient != nil {
		return b.httpClient, func() {}, nil
	}
	orig, err := toolcredential.Origin(endpoint)
	if err != nil {
		return nil, func() {}, fmt.Errorf("invalid OAuth endpoint origin")
	}
	b.clientsMu.Lock()
	if c, ok := b.clients[orig]; ok {
		b.clientsMu.Unlock()
		return c, func() {}, nil
	}
	b.clientsMu.Unlock()

	client, err := endpointpolicy.NewClient(endpointpolicy.Config{
		AllowedOrigins: []string{orig},
		AllowLoopback:  b.allowLoopback,
		Timeout:        15 * time.Second,
	})
	if err != nil {
		return nil, func() {}, fmt.Errorf("OAuth endpoint rejected by outbound policy")
	}
	b.clientsMu.Lock()
	if b.clients == nil {
		b.clients = make(map[string]*http.Client)
	}
	if existing, ok := b.clients[orig]; ok {
		b.clientsMu.Unlock()
		client.CloseIdleConnections()
		return existing, func() {}, nil
	}
	if len(b.clients) >= maxBrokerPooledClients {
		b.clientsMu.Unlock()
		return client, client.CloseIdleConnections, nil
	}
	b.clients[orig] = client
	b.clientsMu.Unlock()
	return client, func() {}, nil
}

type parsedTokenResponse struct {
	accessToken  string
	refreshToken string
	idToken      string
	expiresIn    int64
	scopes       []string
}

func (b *OAuthBroker) postTokenForm(ctx context.Context, endpoint string, form url.Values) (parsedTokenResponse, int, refreshRejection, error) {
	client, cleanup, err := b.clientForEndpoint(endpoint)
	if err != nil {
		return parsedTokenResponse{}, 0, "", err
	}
	defer cleanup()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return parsedTokenResponse{}, 0, "", fmt.Errorf("could not construct token request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return parsedTokenResponse{}, 0, "", fmt.Errorf("OAuth token endpoint request failed")
	}
	defer resp.Body.Close()

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxOAuthResponseBytes+1))
	if readErr != nil || len(body) > maxOAuthResponseBytes {
		return parsedTokenResponse{}, resp.StatusCode, "", fmt.Errorf("OAuth token response exceeded size limit or was unreadable")
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return parsedTokenResponse{}, resp.StatusCode, "", fmt.Errorf("OAuth token endpoint returned redirect (HTTP %d), which is never followed", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		var rejection refreshRejection
		if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized {
			rejection = parseRefreshRejection(body)
		}
		return parsedTokenResponse{}, resp.StatusCode, rejection, fmt.Errorf("OAuth token endpoint returned HTTP %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		mediaType, _, merr := mime.ParseMediaType(ct)
		if merr != nil || mediaType != "application/json" {
			return parsedTokenResponse{}, resp.StatusCode, "", fmt.Errorf("OAuth token response is not JSON")
		}
	}

	token, err := parseOAuthTokenResponse(body)
	return token, resp.StatusCode, "", err
}

func parseOAuthTokenResponse(body []byte) (parsedTokenResponse, error) {
	var wire struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		IDToken      string `json:"id_token"`
		TokenType    string `json:"token_type"`
		ExpiresIn    int64  `json:"expires_in"`
		Scope        string `json:"scope"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(&wire); err != nil || dec.Decode(new(any)) != io.EOF {
		return parsedTokenResponse{}, fmt.Errorf("OAuth token response was malformed")
	}
	if !strings.EqualFold(wire.TokenType, "Bearer") {
		return parsedTokenResponse{}, fmt.Errorf("OAuth token endpoint did not return a Bearer token")
	}
	if wire.AccessToken == "" || len(wire.AccessToken) > 65536 || strings.ContainsAny(wire.AccessToken, "\x00\r\n") {
		return parsedTokenResponse{}, fmt.Errorf("OAuth token response missing usable access_token")
	}
	if len(wire.RefreshToken) > 65536 || strings.ContainsAny(wire.RefreshToken, "\x00\r\n") {
		return parsedTokenResponse{}, fmt.Errorf("OAuth token response contained invalid refresh_token")
	}
	if len(wire.IDToken) > 65536 || strings.ContainsAny(wire.IDToken, "\x00\r\n") {
		return parsedTokenResponse{}, fmt.Errorf("OAuth token response contained invalid id_token")
	}
	if wire.ExpiresIn < 1 || wire.ExpiresIn > maxOAuthExpiresIn {
		return parsedTokenResponse{}, fmt.Errorf("OAuth token response contained invalid expires_in")
	}
	var scopes []string
	if wire.Scope != "" {
		fields := strings.Fields(wire.Scope)
		seen := make(map[string]bool, len(fields))
		for _, f := range fields {
			if !boundedPrintable(f, 256) || strings.ContainsAny(f, " \"\\") {
				return parsedTokenResponse{}, fmt.Errorf("OAuth token response contained invalid scope")
			}
			if !seen[f] {
				seen[f] = true
				scopes = append(scopes, f)
			}
		}
	}
	return parsedTokenResponse{
		accessToken:  wire.AccessToken,
		refreshToken: wire.RefreshToken,
		idToken:      wire.IDToken,
		expiresIn:    wire.ExpiresIn,
		scopes:       scopes,
	}, nil
}

func (b *OAuthBroker) postRevocation(ctx context.Context, tenant string, profile OAuthProfile, token string) error {
	client, cleanup, err := b.clientForEndpoint(profile.RevocationEndpoint)
	if err != nil {
		return err
	}
	defer cleanup()
	form := url.Values{
		"token":     {token},
		"client_id": {profile.ClientID},
	}
	if err := b.attachClientSecret(ctx, tenant, profile, form); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, profile.RevocationEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return fmt.Errorf("could not construct revocation request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("OAuth revocation endpoint request failed")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxOAuthResponseBytes))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("OAuth revocation endpoint returned HTTP %d", resp.StatusCode)
	}
	return nil
}

// OAuth challenge reasons derived from an explicit invalid_grant response.
const (
	OAuthReasonInvalidGrant  = "invalid_grant"
	OAuthReasonSessionPolicy = "invalid_rapt"
)

type refreshRejection string

func (r refreshRejection) Error() string { return ErrDelegatedOAuthRequired.Error() + ": " + string(r) }
func (refreshRejection) Unwrap() error   { return ErrDelegatedOAuthRequired }

// DelegatedOAuthReason exposes only a fixed reason for a consent challenge.
// Provider descriptions, arbitrary subtypes and storage errors stay private.
func DelegatedOAuthReason(err error) string {
	var reason refreshRejection
	if errors.As(err, &reason) {
		return string(reason)
	}
	return "delegated OAuth authorization required"
}

// A malformed or ambiguous error is insufficient evidence to destroy a
// session. Read the exact OAuth fields, allowing other provider extensions.
func parseRefreshRejection(body []byte) refreshRejection {
	if !json.Valid(body) {
		return ""
	}
	d := json.NewDecoder(bytes.NewReader(body))
	if first, _ := d.Token(); first != json.Delim('{') {
		return ""
	}
	var code, subtype string
	seen := map[string]bool{}
	for d.More() {
		name, err := d.Token()
		key, ok := name.(string)
		if err != nil || !ok || seen[key] {
			return ""
		}
		seen[key] = true
		switch key {
		case "error":
			err = d.Decode(&code)
		case "error_subtype":
			err = d.Decode(&subtype)
		default:
			if strings.EqualFold(key, "error") || strings.EqualFold(key, "error_subtype") {
				return ""
			}
			err = d.Decode(new(json.RawMessage))
		}
		if err != nil {
			return ""
		}
	}
	if code != OAuthReasonInvalidGrant {
		return ""
	}
	if subtype == OAuthReasonSessionPolicy {
		return OAuthReasonSessionPolicy
	}
	return OAuthReasonInvalidGrant
}
