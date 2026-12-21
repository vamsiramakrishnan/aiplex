package connections

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog/log"
	"github.com/vamsiramakrishnan/aiplex/internal/secrets"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ErrDelegatedOAuthRequired indicates that delegated OAuth authorization for the
// verified caller principal is missing, expired without refresh, or revoked.
// It aliases identityplex.ErrDelegatedOAuthRequired so errors.Is matches both.
var ErrDelegatedOAuthRequired = identityplex.ErrDelegatedOAuthRequired

var oauthProfileRefRe = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9._-]{0,126}[a-z0-9])?$`)

func validateOAuthProfileRef(ref string) error {
	if !oauthProfileRefRe.MatchString(ref) || strings.Contains(ref, "..") {
		return fmt.Errorf("delegated-oauth requires a clean lower-case oauth_profile_ref")
	}
	return nil
}

type delegatedPrincipalContextKey struct{}

type delegatedPrincipal struct {
	tenant      string
	principalID string
}

// String formats the principal context marker without sensitive fields.
func (d delegatedPrincipal) String() string {
	return fmt.Sprintf("DelegatedPrincipal{TenantID:%q, PrincipalID:%q}", d.tenant, d.principalID)
}

func validDelegatedPrincipalPart(v string) bool {
	if v == "" || len(v) > 512 || strings.TrimSpace(v) != v || !utf8.ValidString(v) {
		return false
	}
	for _, r := range v {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// WithDelegatedPrincipal attaches a verified caller tenant and canonical
// principal ID to ctx for downstream delegated-oauth credential resolution.
// Callers must invoke this only after authenticating the request identity (for
// example via WIF or IAP verification); it works without a raw inbound bearer
// token. Invalid or empty arguments clear any prior delegated principal.
func WithDelegatedPrincipal(ctx context.Context, tenant, principalID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if !validDelegatedPrincipalPart(tenant) || !validDelegatedPrincipalPart(principalID) {
		return context.WithValue(ctx, delegatedPrincipalContextKey{}, delegatedPrincipal{})
	}
	return context.WithValue(ctx, delegatedPrincipalContextKey{}, delegatedPrincipal{
		tenant:      tenant,
		principalID: principalID,
	})
}

// DelegatedPrincipalFromContext extracts the verified caller tenant and
// canonical principal ID attached by WithDelegatedPrincipal.
func DelegatedPrincipalFromContext(ctx context.Context) (tenant, principalID string, ok bool) {
	if ctx == nil {
		return "", "", false
	}
	dp, ok := ctx.Value(delegatedPrincipalContextKey{}).(delegatedPrincipal)
	if !ok || !validDelegatedPrincipalPart(dp.tenant) || !validDelegatedPrincipalPart(dp.principalID) {
		return "", "", false
	}
	return dp.tenant, dp.principalID, true
}

// DelegatedOAuthRequiredError is a fail-closed typed error returned when a
// delegated-oauth identity requires the user to authorize or re-authorize a
// delegated OAuth session. It carries strictly public discovery metadata and
// never carries tokens or secret material.
type DelegatedOAuthRequiredError struct {
	TenantID              string                            `json:"tenant_id,omitempty"`
	IdentityRef           string                            `json:"identity_ref,omitempty"`
	OAuthProfileRef       string                            `json:"oauth_profile_ref"`
	Preset                string                            `json:"preset,omitempty"`
	DisplayName           string                            `json:"display_name,omitempty"`
	Issuer                string                            `json:"issuer,omitempty"`
	AuthorizationEndpoint string                            `json:"authorization_endpoint,omitempty"`
	TokenEndpoint         string                            `json:"token_endpoint,omitempty"`
	ClientID              string                            `json:"client_id,omitempty"`
	Scopes                []string                          `json:"scopes,omitempty"`
	RedirectURIs          []string                          `json:"redirect_uris,omitempty"`
	PKCERequired          bool                              `json:"pkce_required,omitempty"`
	HostedDomain          string                            `json:"hosted_domain,omitempty"`
	LoginMethod           *identityplex.LoginProviderMethod `json:"login_method,omitempty"`
	Reason                string                            `json:"reason,omitempty"`
}

// Error returns a sanitized error string naming only the public profile ref.
func (e *DelegatedOAuthRequiredError) Error() string {
	if e == nil {
		return ErrDelegatedOAuthRequired.Error()
	}
	if e.OAuthProfileRef != "" {
		return fmt.Sprintf("%s (oauth_profile_ref=%s)", ErrDelegatedOAuthRequired.Error(), e.OAuthProfileRef)
	}
	return ErrDelegatedOAuthRequired.Error()
}

// Unwrap allows errors.Is matching against ErrDelegatedOAuthRequired and
// identityplex.ErrDelegatedOAuthRequired.
func (e *DelegatedOAuthRequiredError) Unwrap() error {
	return ErrDelegatedOAuthRequired
}

// String formats only public discovery fields and never exposes secrets.
func (e *DelegatedOAuthRequiredError) String() string {
	if e == nil {
		return "DelegatedOAuthRequiredError(nil)"
	}
	return fmt.Sprintf("DelegatedOAuthRequiredError{tenant=%q identity_ref=%q oauth_profile_ref=%q issuer=%q}",
		e.TenantID, e.IdentityRef, e.OAuthProfileRef, e.Issuer)
}

// GoString formats only public discovery fields and never exposes secrets.
func (e *DelegatedOAuthRequiredError) GoString() string {
	return e.String()
}

func newDelegatedOAuthRequiredError(tenant, identityRef string, profile identityplex.OAuthProfile, reason string) *DelegatedOAuthRequiredError {
	preset := profile.Preset
	if preset == "" {
		preset = identityplex.OAuthPresetOIDC
	}
	scopes := append([]string(nil), profile.Scopes...)
	redirects := append([]string(nil), profile.RedirectURIs...)
	method := &identityplex.LoginProviderMethod{
		ProviderID:            profile.ID,
		DisplayName:           profile.DisplayName,
		Preset:                preset,
		Shape:                 identityplex.ShapeDelegatedOAuth,
		Issuer:                profile.Issuer,
		AuthorizationEndpoint: profile.AuthorizationEndpoint,
		TokenEndpoint:         profile.TokenEndpoint,
		ClientID:              profile.ClientID,
		Scopes:                append([]string(nil), scopes...),
		TokenUse:              "access_token",
		PKCERequired:          profile.PKCERequired,
		HostedDomain:          profile.HostedDomain,
	}
	return &DelegatedOAuthRequiredError{
		TenantID:              tenant,
		IdentityRef:           identityRef,
		OAuthProfileRef:       profile.ID,
		Preset:                profile.Preset,
		DisplayName:           profile.DisplayName,
		Issuer:                profile.Issuer,
		AuthorizationEndpoint: profile.AuthorizationEndpoint,
		TokenEndpoint:         profile.TokenEndpoint,
		ClientID:              profile.ClientID,
		Scopes:                scopes,
		RedirectURIs:          redirects,
		PKCERequired:          profile.PKCERequired,
		HostedDomain:          profile.HostedDomain,
		LoginMethod:           method,
		Reason:                reason,
	}
}

func (r *Runtime) delegatedOAuthToken(ctx context.Context, tenant, ref string, id Identity) (string, error) {
	if r == nil {
		return "", fmt.Errorf("connections runtime is unavailable")
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return "", err
		}
	}
	if err := validateOAuthProfileRef(id.OAuthProfileRef); err != nil {
		return "", err
	}
	if r.OAuthBroker == nil {
		return "", fmt.Errorf("delegated OAuth broker is not configured")
	}
	if r.OAuthProfiles == nil {
		return "", fmt.Errorf("delegated OAuth profile resolver is not configured")
	}
	ctxTenant, principalID, ok := DelegatedPrincipalFromContext(ctx)
	if !ok {
		return "", &DelegatedOAuthRequiredError{
			TenantID:        tenant,
			IdentityRef:     ref,
			OAuthProfileRef: id.OAuthProfileRef,
			Reason:          "verified delegated principal required",
		}
	}
	if ctxTenant != tenant {
		return "", fmt.Errorf("delegated principal tenant mismatch")
	}

	profile, err := r.OAuthProfiles(ctx, tenant, id.OAuthProfileRef)
	if err != nil {
		return "", fmt.Errorf("delegated OAuth profile %q unavailable: %w", id.OAuthProfileRef, err)
	}
	if profile.ID == "" {
		profile.ID = id.OAuthProfileRef
	} else if profile.ID != id.OAuthProfileRef {
		return "", fmt.Errorf("delegated OAuth profile mismatch")
	}

	token, err := r.OAuthBroker.AccessToken(ctx, tenant, principalID, profile)
	if err != nil {
		if errors.Is(err, identityplex.ErrDelegatedOAuthRequired) {
			return "", newDelegatedOAuthRequiredError(tenant, ref, profile, identityplex.DelegatedOAuthReason(err))
		}
		return "", fmt.Errorf("delegated OAuth token acquisition failed: %w", err)
	}
	if token == "" {
		return "", newDelegatedOAuthRequiredError(tenant, ref, profile, "delegated OAuth access token unavailable")
	}
	return token, nil
}

// EvictDelegatedOAuthToken evicts any short-lived per-replica cached delegated
// access token for the principal in ctx and the named identity reference.
func (r *Runtime) EvictDelegatedOAuthToken(ctx context.Context, tenant, ref string) {
	if r == nil || r.OAuthBroker == nil || tenant == "" || ref == "" {
		return
	}
	ctxTenant, principalID, ok := DelegatedPrincipalFromContext(ctx)
	if !ok || ctxTenant != tenant {
		return
	}
	if profRef, direct := strings.CutPrefix(ref, "delegated-oauth:"); direct && profRef != "" {
		r.OAuthBroker.EvictCachedAccessToken(tenant, principalID, profRef)
		return
	}
	for _, id := range r.Config.Identities {
		if id.ID == ref && (id.TenantID == "" || id.TenantID == tenant) && id.Type == "delegated-oauth" && id.OAuthProfileRef != "" {
			r.OAuthBroker.EvictCachedAccessToken(tenant, principalID, id.OAuthProfileRef)
			return
		}
	}
}

const maxDelegatedOAuthSessionBytes = 1 << 20 // 1 MiB

type delegatedOAuthSessionEnvelope struct {
	Version  string `json:"version"`
	TenantID string `json:"tenant_id"`
	Key      string `json:"key"`
	Deleted  bool   `json:"deleted,omitempty"`
	Sealed   []byte `json:"sealed,omitempty"`
}

// String redacts sealed OAuth token bytes from formatting.
func (delegatedOAuthSessionEnvelope) String() string {
	return "delegatedOAuthSessionEnvelope(redacted)"
}

// GoString redacts sealed OAuth token bytes from %#v formatting.
func (delegatedOAuthSessionEnvelope) GoString() string {
	return "delegatedOAuthSessionEnvelope(redacted)"
}

type sessionVersionStore interface {
	SecretVersionStore
	DestroyVersion(context.Context, string) error
}

type sessionPredecessorRepairer interface {
	EnsurePredecessorRetired(ctx context.Context, secretID, committed string) error
}

var _ sessionPredecessorRepairer = (*secrets.Manager)(nil)
var _ identityplex.VersionedSessionSecretStore = (*SecretManagerSessionStore)(nil)

// SecretManagerSessionStore adapts SecretVersionStore (typically *secrets.Manager)
// to identityplex.SessionSecretStore using tenant-scoped secret IDs prefixed
// with SecretIDPrefix and explicit tenant+key binding verification.
type SecretManagerSessionStore struct {
	Manager sessionVersionStore
}

// String redacts store internals.
func (SecretManagerSessionStore) String() string { return "SecretManagerSessionStore(redacted)" }

// GoString redacts store internals.
func (SecretManagerSessionStore) GoString() string { return "SecretManagerSessionStore(redacted)" }

// NewDelegatedOAuthSessionStore returns a SecretManagerSessionStore when sm is
// configured, or an in-memory store ONLY when allowMemoryDev is true.
func NewDelegatedOAuthSessionStore(sm *secrets.Manager, allowMemoryDev bool) (identityplex.SessionSecretStore, error) {
	if sm != nil {
		return &SecretManagerSessionStore{Manager: sm}, nil
	}
	if allowMemoryDev {
		return identityplex.NewMemorySessionSecretStore(), nil
	}
	return nil, fmt.Errorf("delegated OAuth session store requires Secret Manager outside development mode")
}

func isNilSecretVersionStore(m SecretVersionStore) bool {
	if m == nil {
		return true
	}
	v := reflect.ValueOf(m)
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
		return v.IsNil()
	default:
		return false
	}
}

func delegatedOAuthSecretID(tenant, key string) string {
	b, _ := json.Marshal([2]string{tenant, key})
	sum := sha256.Sum256(b)
	return secrets.SessionPrefix + hex.EncodeToString(sum[:])
}

func decodeDelegatedSessionEnvelope(raw []byte, tenant, key string) (delegatedOAuthSessionEnvelope, error) {
	if len(raw) == 0 || len(raw) > maxDelegatedOAuthSessionBytes {
		return delegatedOAuthSessionEnvelope{}, fmt.Errorf("invalid delegated OAuth session envelope size")
	}
	var env delegatedOAuthSessionEnvelope
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&env); err != nil {
		return delegatedOAuthSessionEnvelope{}, fmt.Errorf("invalid delegated OAuth session envelope")
	}
	if dec.Decode(new(any)) != io.EOF {
		return delegatedOAuthSessionEnvelope{}, fmt.Errorf("trailing delegated OAuth session envelope")
	}
	if env.Version != "v1" || env.TenantID != tenant || env.Key != key {
		return delegatedOAuthSessionEnvelope{}, fmt.Errorf("delegated OAuth session namespace mismatch")
	}
	return env, nil
}

// Get loads sealed session bytes for (tenant, key), failing closed on backend
// errors and returning identityplex.ErrSessionNotFound on absence or deletion.
func (s SecretManagerSessionStore) Get(ctx context.Context, tenant, key string) ([]byte, error) {
	sealed, _, err := s.GetSessionVersion(ctx, tenant, key, false)
	return sealed, err
}

// GetForRefresh repairs only the predecessor of the version just read.
// Ordinary token use and post-exchange persistence never wait on this check.
func (s SecretManagerSessionStore) GetForRefresh(ctx context.Context, tenant, key string) ([]byte, error) {
	sealed, _, err := s.GetSessionVersion(ctx, tenant, key, true)
	return sealed, err
}

// GetSessionVersion binds short-lived access tokens to the same immutable
// generation as the authoritative grant, even after identical re-consent.
func (s SecretManagerSessionStore) GetSessionVersion(ctx context.Context, tenant, key string, forRefresh bool) ([]byte, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	if isNilSecretVersionStore(s.Manager) {
		return nil, "", fmt.Errorf("delegated OAuth session storage is not configured")
	}
	if !validDelegatedPrincipalPart(tenant) || !validDelegatedPrincipalPart(key) {
		return nil, "", fmt.Errorf("tenant and session key are required")
	}
	secretID := delegatedOAuthSecretID(tenant, key)
	raw, version, err := s.Manager.GetLatestVersion(ctx, secretID)
	if err != nil {
		if status.Code(err) == codes.NotFound || errors.Is(err, identityplex.ErrSessionNotFound) {
			return nil, "", identityplex.ErrSessionNotFound
		}
		var mismatch *secrets.VersionPolicyMismatchError
		if errors.As(err, &mismatch) {
			log.Warn().
				Str("event", "oauth_session_policy_mismatch").
				Str("phase", "read").
				Str("tenant_id", tenant).
				Str("secret_id", mismatch.SecretID).
				Str("expected_location", mismatch.ExpectedLocation).
				Str("expected_kms_key", mismatch.ExpectedKMSKey).
				Str("actual_replication", mismatch.ActualSummary).
				Msg("delegated OAuth session secret rejected by replication/KMS policy; delete the old secret and re-authorize")
			return nil, "", identityplex.ErrSessionStoragePolicyMismatch
		}
		return nil, "", fmt.Errorf("delegated OAuth session storage unavailable")
	}
	env, err := decodeDelegatedSessionEnvelope(raw, tenant, key)
	if err != nil {
		return nil, "", err
	}
	if env.Deleted || len(env.Sealed) == 0 {
		return nil, "", identityplex.ErrSessionNotFound
	}
	if repair, ok := s.Manager.(sessionPredecessorRepairer); forRefresh && ok {
		if err := repair.EnsurePredecessorRetired(ctx, secretID, version); err != nil {
			log.Error().Str("event", "oauth_session_cleanup_failed").Str("phase", "before_refresh").
				Msg("delegated OAuth refresh paused until previous version cleanup succeeds")
			return nil, "", identityplex.ErrSessionRefreshUnavailable
		}
	}
	return env.Sealed, version, nil
}

// Put stores sealed session bytes for (tenant, key) as a tenant-bound version.
func (s SecretManagerSessionStore) Put(ctx context.Context, tenant, key string, value []byte) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if isNilSecretVersionStore(s.Manager) {
		return fmt.Errorf("delegated OAuth session storage is not configured")
	}
	if !validDelegatedPrincipalPart(tenant) || !validDelegatedPrincipalPart(key) || len(value) == 0 || len(value) > maxDelegatedOAuthSessionBytes {
		return fmt.Errorf("tenant, session key, and bounded sealed payload are required")
	}
	payload, err := json.Marshal(delegatedOAuthSessionEnvelope{
		Version:  "v1",
		TenantID: tenant,
		Key:      key,
		Sealed:   append([]byte(nil), value...),
	})
	if err != nil {
		return fmt.Errorf("encode delegated OAuth session envelope")
	}
	return s.replace(ctx, delegatedOAuthSecretID(tenant, key), payload)
}

// Derive the predecessor only after the append commits. Two replicas writing
// N and N+1 each retire exactly one older version, even if they finish in
// reverse order. No caller can select a different secret or a mutable alias.
func (s SecretManagerSessionStore) replace(ctx context.Context, secretID string, payload []byte) error {
	committed, err := s.Manager.PutVersion(ctx, secretID, payload)
	if err != nil {
		var mismatch *secrets.VersionPolicyMismatchError
		if errors.As(err, &mismatch) {
			log.Warn().
				Str("event", "oauth_session_policy_mismatch").
				Str("phase", "write").
				Str("secret_id", mismatch.SecretID).
				Str("expected_location", mismatch.ExpectedLocation).
				Str("expected_kms_key", mismatch.ExpectedKMSKey).
				Str("actual_replication", mismatch.ActualSummary).
				Msg("delegated OAuth session write rejected by replication/KMS policy; delete the old secret before re-authorizing")
			return identityplex.ErrSessionStoragePolicyMismatch
		}
		return fmt.Errorf("delegated OAuth session write failed")
	}
	return s.retirePrevious(ctx, secretID, committed)
}

func (s SecretManagerSessionStore) retirePrevious(ctx context.Context, secretID, committed string) error {
	previous, err := secrets.PreviousVersion(secretID, committed)
	if err != nil {
		return fmt.Errorf("invalid delegated OAuth session version")
	}
	if previous == "" {
		return nil
	}
	// A client disconnect after the write cannot cancel cleanup. Surface
	// permission failures and unconfirmed FailedPrecondition responses.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.Manager.DestroyVersion(cleanup, previous); err != nil && status.Code(err) != codes.NotFound {
		log.Error().Str("event", "oauth_session_cleanup_failed").Str("grpc_code", status.Code(err).String()).
			Msg("delegated OAuth session committed but previous version cleanup failed")
		return fmt.Errorf("delegated OAuth session committed but previous version cleanup failed")
	}
	return nil
}

// A previous sign-out may already have scheduled delayed destruction.
// Reconcile it from metadata before issuing another destroy request.
func (s SecretManagerSessionStore) retryTombstoneCleanup(ctx context.Context, secretID, committed string) error {
	repair, ok := s.Manager.(sessionPredecessorRepairer)
	if !ok {
		return s.retirePrevious(ctx, secretID, committed)
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := repair.EnsurePredecessorRetired(cleanup, secretID, committed); err != nil {
		log.Error().Str("event", "oauth_session_cleanup_failed").Str("phase", "retry_sign_out").
			Msg("delegated OAuth session revoked but previous version cleanup failed")
		return fmt.Errorf("delegated OAuth session revoked but previous version cleanup failed")
	}
	return nil
}

// Delete writes a tombstone version for (tenant, key) so latest never resolves
// to prior credentials. Repeated deletion retries cleanup without a new write.
func (s SecretManagerSessionStore) Delete(ctx context.Context, tenant, key string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if isNilSecretVersionStore(s.Manager) {
		return fmt.Errorf("delegated OAuth session storage is not configured")
	}
	if !validDelegatedPrincipalPart(tenant) || !validDelegatedPrincipalPart(key) {
		return fmt.Errorf("tenant and session key are required")
	}
	secretID := delegatedOAuthSecretID(tenant, key)
	raw, versionName, err := s.Manager.GetLatestVersion(ctx, secretID)
	if err != nil {
		if status.Code(err) == codes.NotFound || errors.Is(err, identityplex.ErrSessionNotFound) {
			return nil
		}
		var mismatch *secrets.VersionPolicyMismatchError
		if errors.As(err, &mismatch) {
			log.Warn().
				Str("event", "oauth_session_policy_mismatch").
				Str("phase", "delete").
				Str("tenant_id", tenant).
				Str("secret_id", mismatch.SecretID).
				Str("expected_location", mismatch.ExpectedLocation).
				Str("expected_kms_key", mismatch.ExpectedKMSKey).
				Str("actual_replication", mismatch.ActualSummary).
				Msg("delegated OAuth session secret rejected by replication/KMS policy during delete; delete the secret directly in Secret Manager")
			return identityplex.ErrSessionStoragePolicyMismatch
		}
		return fmt.Errorf("delegated OAuth session storage unavailable")
	}
	env, decodeErr := decodeDelegatedSessionEnvelope(raw, tenant, key)
	if decodeErr != nil {
		return decodeErr
	}
	if env.Deleted {
		return s.retryTombstoneCleanup(ctx, secretID, versionName)
	}
	tombstone, err := json.Marshal(delegatedOAuthSessionEnvelope{
		Version:  "v1",
		TenantID: tenant,
		Key:      key,
		Deleted:  true,
	})
	if err != nil {
		return fmt.Errorf("encode delegated OAuth session tombstone")
	}
	return s.replace(ctx, secretID, tombstone)
}
