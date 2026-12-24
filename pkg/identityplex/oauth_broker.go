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
	"math"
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

	lru "github.com/hashicorp/golang-lru/v2"
	"github.com/hashicorp/golang-lru/v2/simplelru"
	"github.com/rs/zerolog/log"

	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/retry"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolcredential"
	"golang.org/x/sync/singleflight"
	"golang.org/x/time/rate"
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

	// ErrSessionStoragePolicyMismatch means that a new sign-in cannot be stored
	// in the configured location or under the configured key: the secret made for
	// exactly this setting does not satisfy it.
	ErrSessionStoragePolicyMismatch = errors.New("delegated OAuth session storage policy mismatch")

	// ErrInvalidOAuthState indicates a missing, expired, replayed, or mismatched
	// OAuth authorization state parameter.
	ErrInvalidOAuthState = errors.New("invalid or expired OAuth state")

	// ErrInvalidState aliases ErrInvalidOAuthState for PendingStateBackend callers.
	ErrInvalidState = ErrInvalidOAuthState

	oauthProfileIDPat = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9._-]{0,126}[a-z0-9])?$`)
)

// SecretResolver resolves a tenant-scoped secret reference without ever
// accepting cross-tenant references or literal secrets. The log shows its errors.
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
//
// A store that is no SharedSessionStore is read for every call and stores every
// refresh. It cannot hold a claim either, so a sign-out can miss the refresh
// token of a refresh that is running.
type SessionSecretStore interface {
	Get(ctx context.Context, tenant, key string) ([]byte, error)
	Put(ctx context.Context, tenant, key string, value []byte) error
	Delete(ctx context.Context, tenant, key string) error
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

// MemorySessionSecretStore is an in-memory SharedSessionStore for dev and tests.
type MemorySessionSecretStore struct {
	mu      sync.RWMutex
	records map[memoryStoreKey]memorySession
}

// NewMemorySessionSecretStore constructs an empty MemorySessionSecretStore.
func NewMemorySessionSecretStore() *MemorySessionSecretStore {
	return &MemorySessionSecretStore{records: make(map[memoryStoreKey]memorySession)}
}

func (m *MemorySessionSecretStore) Get(ctx context.Context, tenant, key string) ([]byte, error) {
	raw, _, err := m.GetSessionVersion(ctx, tenant, key)
	return raw, err
}

func (m *MemorySessionSecretStore) Put(ctx context.Context, tenant, key string, value []byte) error {
	if len(value) == 0 {
		return fmt.Errorf("tenant, key, and non-empty value are required")
	}
	return m.change(ctx, tenant, key, func(s *memorySession) error {
		*s = s.next(value, "")
		return nil
	})
}

func (m *MemorySessionSecretStore) Delete(ctx context.Context, tenant, key string) error {
	return m.change(ctx, tenant, key, func(s *memorySession) error {
		*s = s.next(nil, OAuthReasonSignedOut)
		return nil
	})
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
	ExpiresAt       time.Time `json:"expires_at,omitzero"`
	HasRefreshToken bool      `json:"has_refresh_token"`
	// Reason says why the session is not connected.
	Reason string `json:"reason,omitempty"`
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
	// SessionCacheTTL is how long an access token is used without reading the
	// stored session again (0 reads it for every call; max 5m). With a
	// SharedSessionStore the broker still checks the version for every call.
	SessionCacheTTL time.Duration
	// CurrentProfile turns on refresh ahead of expiry for tokens in use. It
	// loads the profile again before each background refresh. Close must be
	// called to stop them.
	CurrentProfile func(ctx context.Context, tenant, profileID string) (OAuthProfile, error)
	AllowLoopback  bool
}

// OAuthBroker brokers plane-agnostic delegated user OAuth PKCE authorization
// and refresh flows without leaking tokens or secrets.
type OAuthBroker struct {
	httpClient    *http.Client
	secrets       SecretResolver
	sessions      SharedSessionStore
	pendingStates PendingStateBackend
	pendingTTL    time.Duration
	clock         func() time.Time
	refreshLead   time.Duration
	allowLoopback bool

	shared    bool // the store shares versions, so tokens may stay in memory
	tokens    *accessTokens
	cacheTTL  time.Duration
	reads     singleflight.Group
	refreshes singleflight.Group
	// stableGrants has the digest of every profile whose provider kept the
	// refresh token in the last exchange. Replicas can use such a token at the
	// same time, so they do not claim it.
	stableGrants *lru.Cache[[sha256.Size]byte, struct{}]
	unstored     unstoredSessions
	storing      chan struct{}                    // slots of storeAgain
	pauses       *lru.Cache[string, refreshPause] // by session key
	renewals     chan struct{}
	runningMu    sync.Mutex
	running      sync.WaitGroup
	closed       bool
	// currentProfile is nil without refresh ahead of expiry.
	currentProfile func(ctx context.Context, tenant, profileID string) (OAuthProfile, error)
	clientsMu      sync.Mutex
	clients        map[string]*http.Client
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
	b := &OAuthBroker{
		httpClient:    clientCopy,
		secrets:       cfg.Secrets,
		tokens:        newAccessTokens(lead),
		renewals:      make(chan struct{}, maxTokenRenewals),
		pendingStates: pendingBackend,
		pendingTTL:    pendingTTL,
		clock:         clock,
		refreshLead:   lead,
		allowLoopback: cfg.AllowLoopback,
		clients:       make(map[string]*http.Client),
		unstored:      unstoredSessions{entries: make(map[string]*unstoredSession), warn: rate.Sometimes{Interval: storeRetryWait}},
		storing:       make(chan struct{}, maxStoreRetries),
	}
	b.stableGrants, _ = lru.New[[sha256.Size]byte, struct{}](maxStableGrants)
	b.pauses, _ = lru.New[string, refreshPause](maxLocalAccessTokens)
	if store, ok := cfg.Sessions.(SharedSessionStore); ok {
		b.sessions, b.shared, b.cacheTTL = store, true, cfg.SessionCacheTTL
		if b.currentProfile = cfg.CurrentProfile; b.currentProfile != nil {
			b.tokens.renew = b.renewAhead
		}
	} else {
		b.sessions = &plainSessions{SessionSecretStore: cfg.Sessions, locks: make(map[string]*keyedMutex)}
		b.tokens.close()
	}
	telemetry.Metrics().AddOAuthSessionsNotStored(context.Background(), 0) // Show the 0.
	return b, nil
}

// closeTimeout covers a normal exchange and its write. A pod has 10 to 15
// seconds left after draining, and others have to finish in them too.
const closeTimeout = 5 * time.Second

// Close stops refresh ahead of expiry, waits for reads and refreshes that
// already started, tries once more to store what the store did not take, and
// drops the access tokens.
func (b *OAuthBroker) Close() {
	if b == nil {
		return
	}
	b.tokens.close()
	b.runningMu.Lock()
	b.closed = true
	b.runningMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), closeTimeout)
	defer cancel()
	// Nobody else has a new refresh token that is not stored.
	stored := make(chan struct{})
	go func() {
		b.storeAll(ctx)
		b.running.Wait()
		b.storeAll(ctx) // what the last refreshes could not store
		close(stored)
	}()
	select {
	case <-stored:
	case <-ctx.Done():
	}
	if lost := len(b.unstored.all()); lost > 0 {
		log.Error().Str("event", "oauth_sessions_lost").Int("sessions", lost).
			Msg("the replica stops with refreshed delegated OAuth sessions that are not stored; their users may have to sign in again")
	}
	b.clientsMu.Lock()
	for orig, c := range b.clients {
		c.CloseIdleConnections()
		delete(b.clients, orig)
	}
	b.clientsMu.Unlock()
}

// EvictCachedAccessToken tells the broker that an upstream answered 401 for the
// access token of (tenant, principalID, profileID). The next AccessToken call
// refreshes it, once: a second 401 does not come from the token.
func (b *OAuthBroker) EvictCachedAccessToken(tenant, principalID, profileID string) {
	if b == nil || tenant == "" || principalID == "" || profileID == "" {
		return
	}
	b.tokens.refuse(SessionStoreKey(tenant, principalID, profileID))
}

func (b *OAuthBroker) now() time.Time {
	if b != nil && b.clock != nil {
		return b.clock().UTC()
	}
	return time.Now().UTC()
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
	tok, err := b.postTokenForm(ctx, norm.TokenEndpoint, form)
	if err != nil {
		var refused *tokenEndpointError
		if errors.As(err, &refused) && (refused.status == http.StatusBadRequest || refused.status == http.StatusUnauthorized) {
			return OAuthSessionStatus{}, fmt.Errorf("OAuth code exchange was rejected (HTTP %d)", refused.status)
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
	// The code cannot be exchanged again, so a caller that disconnects now
	// must not lose the session.
	storeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commitTimeout)
	defer cancel()
	if err := b.sessions.Put(storeCtx, tenant, storeKey, sealed); err != nil {
		if errors.Is(err, ErrSessionStoragePolicyMismatch) {
			return OAuthSessionStatus{}, ErrSessionStoragePolicyMismatch
		}
		return OAuthSessionStatus{}, storeError(err)
	}
	return OAuthSessionStatus{
		ProfileID:       norm.ID,
		Connected:       true,
		Scopes:          append([]string(nil), sess.GrantedScopes...),
		ExpiresAt:       sess.ExpiresAt,
		HasRefreshToken: sess.RefreshToken != "",
	}, nil
}

// issuedToken is the result that joined callers share.
type issuedToken struct {
	token   string
	version string
	// session is set instead when the token has to be refreshed first.
	session *grantSnapshot
}

const (
	maxAccessAttempts = 3
	refreshTimeout    = 30 * time.Second // of an exchange, and of the wait before it
	commitTimeout     = 15 * time.Second // of the write that follows the provider's answer
	signOutTimeout    = 30 * time.Second
	claimPoll         = 250 * time.Millisecond
	maxStableGrants   = 1024
)

// AccessToken returns a valid delegated access token for (tenant, principalID,
// profile), refreshing it when it is about to expire. Its errors are
// *SessionEndedError when the user has to sign in again and
// *SessionUnavailableError when the session cannot be used for now.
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
	owner := tokenOwner{tenant: tenant, principal: principalID, profile: norm}
	key := SessionStoreKey(tenant, principalID, norm.ID)
	digest := profileDigest(norm)
	if token, version, ok := b.tokens.take(key, digest, b.now(), b.cacheTTL); ok {
		current, err := b.sessions.SessionVersion(ctx, tenant, key)
		if err != nil {
			return "", storeError(err)
		}
		if current == version {
			return token, nil
		}
	}
	if err := b.paused(ctx, tenant, key, digest); err != nil {
		return "", err
	}
	for range maxAccessAttempts {
		res, err := b.load(ctx, owner, key, digest)
		if err == nil && res.session != nil {
			res, err = b.refresh(ctx, owner, *res.session, false)
		}
		if errors.Is(err, ErrSessionChanged) {
			continue
		}
		if err != nil {
			return "", err
		}
		b.tokens.touch(key)
		return res.token, nil
	}
	return "", &SessionUnavailableError{Reason: OAuthReasonStorageUnavailable}
}

// load reads the session from storage once for all callers that wait for it.
func (b *OAuthBroker) load(ctx context.Context, owner tokenOwner, key string, digest [sha256.Size]byte) (issuedToken, error) {
	return b.await(ctx, owner, key, b.share(ctx, &b.reads, key+"\x00"+string(digest[:]), 15*time.Second, func(ctx context.Context) (issuedToken, error) {
		sess, due, err := b.sessionForAccess(ctx, owner)
		switch {
		case err != nil:
			return issuedToken{}, err
		case due:
			return issuedToken{session: &sess}, nil
		}
		return issuedToken{token: sess.AccessToken, version: sess.version}, nil
	}))
}

// refresh shares one exchange, and its failure, among all callers with the
// same grant and profile revision.
func (b *OAuthBroker) refresh(ctx context.Context, owner tokenOwner, sess grantSnapshot, ahead bool) (issuedToken, error) {
	return b.await(ctx, owner, sess.key, b.share(ctx, &b.refreshes, sess.key+"\x00"+sess.version+"\x00"+string(sess.digest[:]), refreshTimeout, func(ctx context.Context) (issuedToken, error) {
		return b.exchangeGrant(ctx, owner, sess, ahead)
	}))
}

// share runs work once for all callers with the same key. The caller that
// starts it can leave early, for example after the provider rotated the grant,
// so the work has its own deadline and Close waits for it.
func (b *OAuthBroker) share(ctx context.Context, flights *singleflight.Group, key string, limit time.Duration, work func(context.Context) (issuedToken, error)) <-chan singleflight.Result {
	return flights.DoChan(key, func() (any, error) {
		if !b.begin() {
			return issuedToken{}, errBrokerClosed
		}
		defer b.running.Done()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
		defer cancel()
		return work(ctx)
	})
}

// await returns the result of a flight. A caller can join one that read the
// session before the caller arrived, so a shared result is checked again: a
// token may belong to a session that ended, a refusal to one that was replaced.
func (b *OAuthBroker) await(ctx context.Context, owner tokenOwner, key string, flight <-chan singleflight.Result) (issuedToken, error) {
	select {
	case <-ctx.Done():
		return issuedToken{}, ctx.Err()
	case r := <-flight:
		if err := ctx.Err(); err != nil {
			return issuedToken{}, err
		}
		if r.Shared && errors.Is(r.Err, ErrDelegatedOAuthRequired) {
			current, err := b.sessions.SessionVersion(ctx, owner.tenant, key)
			if err != nil {
				return issuedToken{}, storeError(err)
			}
			if current != "" {
				return issuedToken{}, ErrSessionChanged
			}
		}
		if r.Err != nil {
			return issuedToken{}, r.Err
		}
		res := r.Val.(issuedToken)
		if r.Shared && res.session == nil {
			if err := b.atVersion(ctx, owner, key, res.version); err != nil {
				return issuedToken{}, err
			}
		}
		return res, nil
	}
}

// atVersion returns ErrSessionChanged unless the session is still at version.
func (b *OAuthBroker) atVersion(ctx context.Context, owner tokenOwner, key, version string) error {
	current, err := b.sessions.SessionVersion(ctx, owner.tenant, key)
	if err == nil && current == "" {
		_, current, err = b.sessions.GetSessionVersion(ctx, owner.tenant, key)
	}
	if err != nil {
		return storeError(err)
	}
	if current != version {
		return ErrSessionChanged
	}
	return nil
}

func (b *OAuthBroker) begin() bool {
	b.runningMu.Lock()
	defer b.runningMu.Unlock()
	if b.closed {
		return false
	}
	b.running.Add(1)
	return true
}

var errBrokerClosed = &SessionUnavailableError{Reason: OAuthReasonStorageUnavailable, Err: errors.New("the broker is closed")}

func (b *OAuthBroker) isClosed() bool {
	b.runningMu.Lock()
	defer b.runningMu.Unlock()
	return b.closed
}

// renewAhead refreshes a token in use before it expires, so that no call has
// to wait for the provider. A failure keeps the current token.
func (b *OAuthBroker) renewAhead(key, version string) {
	if !b.begin() {
		return
	}
	defer b.running.Done()
	held, ok := b.tokens.due(key, version)
	if !ok {
		return
	}
	select {
	case b.renewals <- struct{}{}:
		defer func() { <-b.renewals }()
	default:
		b.tokens.later(key, version)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), refreshTimeout)
	defer cancel()
	err := b.renewSession(ctx, held)
	switch {
	case err == nil, errors.Is(err, ErrSessionChanged):
	case errors.Is(err, ErrDelegatedOAuthRequired):
		b.tokens.forget(key)
	default:
		b.tokens.later(key, version)
	}
}

func (b *OAuthBroker) renewSession(ctx context.Context, held heldToken) error {
	// The grant goes only to the endpoint that the profile names now.
	profile, err := b.currentProfile(ctx, held.tenant, held.profileID)
	if err != nil {
		return err
	}
	norm, err := b.validateInputs(held.tenant, held.principal, profile)
	if err != nil {
		return err
	}
	if profileDigest(norm) != held.digest {
		return ErrSessionChanged
	}
	owner := tokenOwner{held.tenant, held.principal, norm}
	sess, _, err := b.sessionForAccess(ctx, owner)
	if err != nil || sess.version != held.version {
		return err
	}
	_, err = b.refresh(ctx, owner, sess, true)
	return err
}

// sessionForAccess reports whether the session needs a refresh first. A token
// without a refresh token stays usable until it expires.
func (b *OAuthBroker) sessionForAccess(ctx context.Context, owner tokenOwner) (sess grantSnapshot, due bool, err error) {
	readAt := time.Now()
	if sess, err = b.loadSession(ctx, owner); err != nil {
		return grantSnapshot{}, false, err
	}
	now := b.now()
	b.tokens.adopt(owner, &sess, now, readAt)
	return sess, sess.RefreshToken != "" && !now.Add(b.refreshLead).Before(sess.ExpiresAt), nil
}

func (b *OAuthBroker) exchangeGrant(ctx context.Context, owner tokenOwner, sess grantSnapshot, ahead bool) (issuedToken, error) {
	if kept, ok := b.unstored.get(sess.key, sess.version); ok {
		// The refresh token of sess is used. The next one has to be stored first.
		if kept.usable(b.now(), kept.deadline) {
			return b.issue(ctx, owner, kept.grantSnapshot, kept.deadline, false)
		}
		return issuedToken{}, ErrNotStored
	}
	pause, _ := b.pauses.Get(sess.key)
	if err := pause.failure(); err != nil {
		return issuedToken{}, err
	}
	// A refresh may have finished between the read and this flight. Never
	// exchange a grant that was replaced.
	if err := b.sessions.PrepareRefresh(ctx, owner.tenant, sess.key, sess.version); err != nil {
		return issuedToken{}, storeError(err)
	}
	if !ahead {
		if token, version, ok := b.tokens.take(sess.key, sess.digest, b.now(), math.MaxInt64); ok && version == sess.version {
			return issuedToken{token: token, version: version}, nil
		}
	}
	if !b.stableGrants.Contains(sess.digest) {
		if b.unstored.full() {
			return issuedToken{}, &SessionUnavailableError{Reason: OAuthReasonStorageUnavailable, Err: errors.New("too many refreshed sessions are not stored yet")}
		}
		var err error
		if sess.claim, err = b.claimRefresh(ctx, owner, sess); err != nil {
			return issuedToken{}, err
		}
	}
	// The wait does not count: a request that is cut off can lose the new
	// refresh token.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshTimeout)
	defer cancel()
	tok, rejection, err := b.postRefresh(ctx, owner, sess, ahead)
	replaced := tok.refreshToken != "" && tok.refreshToken != sess.RefreshToken
	var issued issuedToken
	if err == nil {
		if replaced {
			b.stableGrants.Remove(sess.digest)
		} else if rejection == "" {
			b.stableGrants.Add(sess.digest, struct{}{})
		}
		issued, err = b.commitRefresh(ctx, owner, sess, tok, string(rejection))
	}
	// Storing another refresh token ends the claim with the version that it
	// replaces. Until then nobody may send the used one.
	if sess.claim != "" && !replaced {
		b.releaseRefresh(ctx, owner, sess, sess.claim)
	}
	return issued, err
}

// claimRefresh waits until no other replica exchanges the refresh token of sess
// and returns the name of its own claim. A provider that replaces the token on
// every use can end the whole grant when it sees a used one again (RFC 9700,
// section 4.14.2).
func (b *OAuthBroker) claimRefresh(ctx context.Context, owner tokenOwner, sess grantSnapshot) (string, error) {
	claim := rand.Text()
	err := whenUnclaimed(ctx, refreshTimeout, func(ctx context.Context) error {
		if b.isClosed() {
			return errBrokerClosed // An exchange could be cut off now.
		}
		return b.sessions.ClaimRefresh(ctx, owner.tenant, sess.key, sess.version, claim)
	})
	switch err = storeError(err); {
	case err == nil:
		return claim, nil
	case errors.Is(err, ErrRefreshClaimed):
		return "", b.refreshFailed(sess, err)
	case isUnavailable(err):
		b.releaseRefresh(ctx, owner, sess, claim) // The write may have been applied.
	}
	return "", err
}

// whenUnclaimed repeats op for up to limit while it returns ErrRefreshClaimed.
func whenUnclaimed(ctx context.Context, limit time.Duration, op func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	policy := retry.Policy{MaxAttempts: int(limit / claimPoll), Backoff: retry.Backoff{Base: claimPoll, Max: claimPoll, Jitter: retry.NoJitter}}
	return retry.Do(ctx, policy, func(ctx context.Context, _ int) error {
		err := op(ctx)
		if errors.Is(err, ErrRefreshClaimed) {
			return err
		}
		return retry.Permanent(err)
	})
}

// releaseRefresh lets another replica ask the provider at once. A claim that
// cannot be released runs out.
func (b *OAuthBroker) releaseRefresh(ctx context.Context, owner tokenOwner, sess grantSnapshot, claim string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commitTimeout)
	defer cancel()
	_ = b.sessions.ReleaseRefresh(ctx, owner.tenant, sess.key, claim)
}

// refreshPause says for how long the provider is left alone after a refresh
// failed because of cause.
type refreshPause struct {
	version string    // of the session
	until   time.Time // monotonic
	cause   error
}

const (
	defaultRefreshPause = 5 * time.Second
	maxRefreshPause     = time.Minute // even if the provider asks for more
)

// failure is nil after the pause.
func (p refreshPause) failure() error {
	left := time.Until(p.until)
	if left <= 0 {
		return nil
	}
	return &SessionUnavailableError{Reason: OAuthReasonRefreshFailed, RetryAfter: left, Err: p.cause}
}

// paused returns the failure of the last refresh, without reading the secret,
// while the pause lasts, the replica holds no token and the session is the same.
func (b *OAuthBroker) paused(ctx context.Context, tenant, key string, digest [sha256.Size]byte) error {
	pause, _ := b.pauses.Get(key)
	failure := pause.failure()
	if failure == nil {
		return nil
	}
	if _, _, held := b.tokens.take(key, digest, b.now(), math.MaxInt64); held {
		return nil
	}
	if current, err := b.sessions.SessionVersion(ctx, tenant, key); err != nil || current != pause.version {
		return storeError(err)
	}
	return failure
}

// refreshFailed starts the pause: every call for the session would ask again.
func (b *OAuthBroker) refreshFailed(sess grantSnapshot, cause error) error {
	pause := defaultRefreshPause
	var answer *tokenEndpointError
	if errors.As(cause, &answer) && answer.retryAfter > 0 {
		pause = answer.retryAfter
	}
	b.pauses.Add(sess.key, refreshPause{version: sess.version, until: time.Now().Add(pause), cause: cause})
	return &SessionUnavailableError{Reason: OAuthReasonRefreshFailed, RetryAfter: pause, Err: cause}
}

// postRefresh asks the provider for a new access token. A rejection is its
// refusal of the grant, any other failure is a *SessionUnavailableError.
func (b *OAuthBroker) postRefresh(ctx context.Context, owner tokenOwner, sess grantSnapshot, ahead bool) (tok parsedTokenResponse, rejection refreshRejection, err error) {
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {sess.RefreshToken},
		"client_id":     {owner.profile.ClientID},
	}
	if err = b.attachClientSecret(ctx, owner.tenant, owner.profile, form); err == nil {
		tok, err = b.postTokenForm(ctx, owner.profile.TokenEndpoint, form)
	}
	var answer *tokenEndpointError
	if errors.As(err, &answer) {
		rejection = answer.rejection
	}
	trigger, outcome := "call", "refreshed"
	if ahead {
		trigger = "ahead"
	}
	switch {
	case rejection != "":
		outcome, err = "refused", nil
	case err != nil:
		outcome, err = "failed", b.refreshFailed(sess, err)
	}
	telemetry.Metrics().RecordOAuthTokenRefresh(ctx, trigger, outcome)
	return tok, rejection, err
}

// commitRefresh records the provider's answer unless a sign-in, a sign-out or
// another refresh replaced the session in the meantime.
func (b *OAuthBroker) commitRefresh(ctx context.Context, owner tokenOwner, old grantSnapshot, tok parsedTokenResponse, rejection string) (issuedToken, error) {
	now := b.now()
	ttl := time.Duration(tok.expiresIn) * time.Second
	deadline := time.Now().Add(ttl)
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), commitTimeout)
	defer cancel()
	if rejection != "" {
		// Another replica may have replaced the grant, and only the store can
		// tell. The user has to sign in again once the store confirms the end.
		if err := b.sessions.EndSession(write, owner.tenant, old.key, old.version, rejection); err != nil {
			return issuedToken{}, storeError(err)
		}
		b.tokens.forget(old.key)
		return issuedToken{}, &SessionEndedError{Reason: rejection}
	}
	next := old
	next.AccessToken = tok.accessToken
	if tok.refreshToken != "" {
		next.RefreshToken = tok.refreshToken
	}
	if tok.idToken != "" {
		next.IDToken = tok.idToken
	}
	if len(tok.scopes) > 0 {
		next.GrantedScopes = tok.scopes
	}
	next.ExpiresAt, next.UpdatedAt = now.Add(ttl), now
	// OIDC providers mint a new id_token on every refresh when openid is in
	// scope. The broker never exposes it, so a refresh that changes nothing
	// else stays in memory and writes no secret version.
	if !b.shared || old.RefreshToken != next.RefreshToken || !sameScopeSet(old.GrantedScopes, next.GrantedScopes) {
		s := unstoredSession{grantSnapshot: next, owner: owner, deadline: deadline}
		stored, err := b.store(write, s)
		switch {
		case err == nil:
			next = stored
		case !errors.Is(err, ErrNotStored):
			return issuedToken{}, err
		case next.RefreshToken != old.RefreshToken:
			b.keep(s)
		}
	}
	return b.issue(ctx, owner, next, deadline, next.version != old.version)
}

// issue keeps the access token of a refresh in memory and returns it. Unless the
// refresh was stored, the session may have ended during the exchange.
func (b *OAuthBroker) issue(ctx context.Context, owner tokenOwner, sess grantSnapshot, deadline time.Time, stored bool) (issuedToken, error) {
	if !stored {
		if err := b.atVersion(ctx, owner, sess.key, sess.version); err != nil {
			return issuedToken{}, err
		}
	}
	now := b.now()
	if !sess.usable(now, deadline) {
		return issuedToken{}, b.refreshFailed(sess, errors.New("refreshed OAuth access token expired before dispatch"))
	}
	b.tokens.put(owner, sess, now, deadline)
	return issuedToken{token: sess.AccessToken, version: sess.version}, nil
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
	sess, err := b.loadSession(ctx, tokenOwner{tenant, principalID, norm})
	if errors.Is(err, ErrDelegatedOAuthRequired) {
		return OAuthSessionStatus{ProfileID: norm.ID, Reason: DelegatedOAuthReason(err)}, nil
	}
	if err != nil {
		return OAuthSessionStatus{}, err
	}
	if expires, ok := b.tokens.expiry(sess, b.now()); ok {
		sess.ExpiresAt = expires
	}
	return OAuthSessionStatus{
		ProfileID:       norm.ID,
		Connected:       true,
		Scopes:          append([]string(nil), sess.GrantedScopes...),
		ExpiresAt:       sess.ExpiresAt,
		HasRefreshToken: sess.RefreshToken != "",
	}, nil
}

// Revoke signs the user out on every replica. With a revocation endpoint (RFC
// 7009) the grant stays in the store until the provider has revoked it, and a
// repeated call continues. ErrGrantNotRevoked and ErrGrantNotRemoved mean that
// the user is signed out all the same.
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
	owner := tokenOwner{tenant, principalID, norm}
	key := SessionStoreKey(tenant, principalID, norm.ID)
	// A sign-out that began finishes, also when the caller disconnects.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), signOutTimeout)
	defer cancel()
	b.tokens.forget(key)
	if norm.RevocationEndpoint == "" {
		if err = b.sessions.Delete(ctx, tenant, key); !errors.Is(err, ErrGrantNotRemoved) {
			err = storeError(err)
		}
		return err
	}
	if err := b.sessions.SignOut(ctx, tenant, key); err != nil {
		return storeError(err)
	}
	// The result of a refresh in progress is what the provider has to revoke.
	// The wait for it leaves time to tell the provider.
	var sealed []byte
	var version string
	err = storeError(whenUnclaimed(ctx, signOutTimeout/2, func(ctx context.Context) (err error) {
		sealed, version, err = b.sessions.UnrevokedGrant(ctx, tenant, key)
		return err
	}))
	if err == nil && sealed != nil {
		err = b.revokeGrant(ctx, owner, sealed)
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrGrantNotRevoked, err)
	}
	err = b.sessions.RemoveGrant(ctx, tenant, key, version)
	if err != nil && !errors.Is(err, ErrGrantNotRevoked) {
		err = fmt.Errorf("%w: %w", ErrGrantNotRemoved, storeError(err))
	}
	return err
}

func (b *OAuthBroker) revokeGrant(ctx context.Context, owner tokenOwner, sealed []byte) error {
	sess, err := UnmarshalSealedSession(sealed)
	if err != nil {
		return err
	}
	if !owner.owns(sess) {
		return fmt.Errorf("the OAuth profile names another issuer than the grant")
	}
	token := sess.RefreshToken
	if token == "" {
		if !b.now().Before(sess.ExpiresAt) {
			return nil // Nothing is valid any more.
		}
		token = sess.AccessToken
	}
	return b.postRevocation(ctx, owner.tenant, owner.profile, token)
}

// storeError keeps the typed errors of a session store. The text of any other
// error may hold details that must not reach a caller.
func storeError(err error) error {
	var ended *SessionEndedError
	var unavailable *SessionUnavailableError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &ended):
		return ended
	case errors.As(err, &unavailable):
		return unavailable
	case errors.Is(err, ErrSessionChanged):
		return ErrSessionChanged
	case errors.Is(err, ErrRefreshClaimed):
		return ErrRefreshClaimed
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, ErrSessionNotFound), errors.Is(err, resources.ErrNotFound):
		return &SessionEndedError{Reason: OAuthReasonNoSession}
	}
	return &SessionUnavailableError{Reason: OAuthReasonStorageUnavailable}
}

func isUnavailable(err error) bool {
	return errors.As(err, new(*SessionUnavailableError))
}

// loadSession reads the session from storage. A failed read says nothing about
// the session, so a token in memory stays until storage reports the end.
func (b *OAuthBroker) loadSession(ctx context.Context, owner tokenOwner) (grantSnapshot, error) {
	key := SessionStoreKey(owner.tenant, owner.principal, owner.profile.ID)
	raw, version, err := b.sessions.GetSessionVersion(ctx, owner.tenant, key)
	if err != nil {
		err = storeError(err)
	} else {
		var sess OAuthSession
		sess, err = UnmarshalSealedSession(raw)
		if err == nil && owner.owns(sess) && (sess.RefreshToken != "" || b.now().Before(sess.ExpiresAt)) {
			return grantSnapshot{OAuthSession: sess, key: key, version: version, digest: profileDigest(owner.profile)}, nil
		}
		// For example, the profile names another issuer now, or the session has
		// expired and has no refresh token. Only a new sign-in replaces it.
		err = &SessionEndedError{Reason: OAuthReasonNoSession}
	}
	if errors.Is(err, ErrDelegatedOAuthRequired) {
		b.tokens.forget(key)
	}
	return grantSnapshot{}, err
}

func (b *OAuthBroker) attachClientSecret(ctx context.Context, tenant string, profile OAuthProfile, form url.Values) error {
	if profile.ClientSecretRef == "" {
		return nil
	}
	if b.secrets == nil {
		return fmt.Errorf("secret resolver is not configured")
	}
	secret, err := b.secrets.Resolve(ctx, tenant, profile.ClientSecretRef)
	if err != nil {
		return fmt.Errorf("delegated OAuth client secret could not be read: %w", err)
	}
	if secret == "" || strings.ContainsAny(secret, "\x00\r\n") {
		return errors.New("delegated OAuth client secret is empty or holds a line break")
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

// tokenEndpointError is an answer of the token endpoint other than HTTP 200.
type tokenEndpointError struct {
	status     int
	rejection  refreshRejection // "" unless the provider refuses the grant
	retryAfter time.Duration    // 0 when the provider does not say
}

func (e *tokenEndpointError) Error() string {
	if e.status >= 300 && e.status < 400 {
		return fmt.Sprintf("OAuth token endpoint returned redirect (HTTP %d), which is never followed", e.status)
	}
	return fmt.Sprintf("OAuth token endpoint returned HTTP %d", e.status)
}

func (b *OAuthBroker) postTokenForm(ctx context.Context, endpoint string, form url.Values) (parsedTokenResponse, error) {
	client, cleanup, err := b.clientForEndpoint(endpoint)
	if err != nil {
		return parsedTokenResponse{}, err
	}
	defer cleanup()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return parsedTokenResponse{}, fmt.Errorf("could not construct token request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return parsedTokenResponse{}, fmt.Errorf("OAuth token endpoint request failed: %s", endpointpolicy.Cause(err))
	}
	defer resp.Body.Close()

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxOAuthResponseBytes+1))
	switch {
	case readErr != nil:
		body, err = nil, fmt.Errorf("OAuth token response could not be read: %s", endpointpolicy.Cause(readErr))
	case len(body) > maxOAuthResponseBytes:
		body, err = nil, errors.New("OAuth token response exceeds its size limit")
	}
	if resp.StatusCode != http.StatusOK {
		answer := &tokenEndpointError{status: resp.StatusCode}
		answer.retryAfter, _, _ = retry.FromHeader(resp.Header, b.now(), maxRefreshPause)
		if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized {
			answer.rejection = parseRefreshRejection(body)
		}
		return parsedTokenResponse{}, answer
	}
	if err != nil {
		return parsedTokenResponse{}, err
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		mediaType, _, merr := mime.ParseMediaType(ct)
		if merr != nil || mediaType != "application/json" {
			return parsedTokenResponse{}, fmt.Errorf("OAuth token response is not JSON")
		}
	}
	return parseOAuthTokenResponse(body)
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
		return fmt.Errorf("OAuth revocation endpoint request failed: %s", endpointpolicy.Cause(err))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxOAuthResponseBytes))
	if resp.StatusCode == http.StatusBadRequest {
		// RFC 7009 answers 200 for a token that is no longer valid. Some
		// providers, Google among them, answer this instead.
		if code, _ := oauthErrorCode(body); code == "invalid_token" {
			return nil
		}
	}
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

// DelegatedOAuthReason exposes only a fixed reason for a consent challenge.
// Provider descriptions, arbitrary subtypes and storage errors stay private.
func DelegatedOAuthReason(err error) string {
	var ended *SessionEndedError
	if errors.As(err, &ended) {
		return ended.Reason
	}
	return OAuthReasonNoSession
}

// parseRefreshRejection returns "" unless the provider refused the grant.
func parseRefreshRejection(body []byte) refreshRejection {
	switch code, subtype := oauthErrorCode(body); {
	case code != OAuthReasonInvalidGrant:
		return ""
	case subtype == OAuthReasonSessionPolicy:
		return OAuthReasonSessionPolicy
	}
	return OAuthReasonInvalidGrant
}

// A malformed or ambiguous error is insufficient evidence to destroy a
// session. Read the exact OAuth fields, allowing other provider extensions.
func oauthErrorCode(body []byte) (code, subtype string) {
	if !json.Valid(body) {
		return "", ""
	}
	d := json.NewDecoder(bytes.NewReader(body))
	if first, _ := d.Token(); first != json.Delim('{') {
		return "", ""
	}
	seen := map[string]bool{}
	for d.More() {
		name, err := d.Token()
		key, ok := name.(string)
		if err != nil || !ok || seen[key] {
			return "", ""
		}
		seen[key] = true
		switch key {
		case "error":
			err = d.Decode(&code)
		case "error_subtype":
			err = d.Decode(&subtype)
		default:
			if strings.EqualFold(key, "error") || strings.EqualFold(key, "error_subtype") {
				return "", ""
			}
			err = d.Decode(new(json.RawMessage))
		}
		if err != nil {
			return "", ""
		}
	}
	return code, subtype
}
