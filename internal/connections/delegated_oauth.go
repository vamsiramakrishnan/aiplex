package connections

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/rs/zerolog/log"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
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
			Reason:          identityplex.OAuthReasonNoPrincipal,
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
		var unavailable *identityplex.SessionUnavailableError
		if errors.As(err, &unavailable) && unavailable.Reason == identityplex.OAuthReasonRefreshFailed {
			refreshErrorLog.Do(func() {
				log.Warn().Err(err).Str("event", "oauth_token_refresh_failed").Str("tenant_id", tenant).Str("oauth_profile_ref", profile.ID).
					Msg("a delegated OAuth access token could not be renewed; the session is kept")
			})
		}
		return "", fmt.Errorf("delegated OAuth token acquisition failed: %w", err)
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
