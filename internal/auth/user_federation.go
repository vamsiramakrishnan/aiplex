package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/userfederation"
)

// ErrAmbiguousFederation is returned when a token matches both an agent
// identity binding and a user identity provider. It is deliberately not
// ErrNoFederatedBinding: the request is rejected rather than guessed.
var ErrAmbiguousFederation = errors.New("token matches both an agent identity binding and a user identity provider")

// WorkforceFederatedVerifier is the richer form of FederatedVerifier for
// fallbacks that can authenticate human users. isWorkforce becomes the
// identity's workforce flag.
type WorkforceFederatedVerifier interface {
	VerifyFederatedIdentity(r *http.Request, token string) (claims map[string]any, poolID string, isWorkforce bool, err error)
}

// UserFederationPoolID is the identity pool for users authenticated through
// user identity providers of one tenant. It is distinct from every static
// source, from agent federation and from other tenants.
func UserFederationPoolID(tenant string) string { return "user-federation/" + tenant }

// EffectiveUserFederationPoolID returns the provider's configured PoolID when
// set, or the tenant's default UserFederationPoolID otherwise.
func EffectiveUserFederationPoolID(tenant string, p userfederation.Provider) string {
	if p.PoolID != "" {
		return p.PoolID
	}
	return UserFederationPoolID(tenant)
}

// UserKeyResolver resolves provider JWKS endpoints through the same pinned
// outbound policy as agent bindings.
type UserKeyResolver struct{ Keys *JWKSKeyResolver }

func (k UserKeyResolver) ForProvider(_ context.Context, p userfederation.Provider) (userfederation.SignatureVerifier, error) {
	return k.Keys.ForTrust(p.Issuer, p.Audience, p.JWKSURL)
}

// UserFederation authenticates human users whose tokens match a user identity
// provider of one tenant. The resulting identity is
//
//	iss = provider issuer, sub = verified subject (sub or oid) -> PrincipalID
//
// with the workforce flag set, no actor, and groups only when verified from the
// provider's pinned claim. It grants no scopes by itself.
type UserFederation struct {
	Tenant    string
	Tenants   func(ctx context.Context) ([]string, error)
	Providers *userfederation.Store
	Engine    *userfederation.Engine
}

// directoryGroupsClaim carries directory provenance from verify to identity
// extraction inside the normalized claim map. Its value is a Go type that no
// JSON-decoded token can produce, so an external token cannot forge it.
const (
	directoryGroupsClaim        = "\x00aiplex.directory_groups"
	userFederationEvidenceClaim = "\x00aiplex.user_federation"
)

type directoryGroups struct {
	Source     string
	ObservedAt time.Time
	ExpiresAt  time.Time
}

func (f *UserFederation) tenantList(ctx context.Context) ([]string, error) {
	if f.Tenant != "" {
		return []string{f.Tenant}, nil
	}
	if f.Tenants == nil {
		return nil, nil
	}
	raw, err := f.Tenants(ctx)
	if err != nil {
		return nil, fmt.Errorf("user identity providers unavailable")
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, id := range raw {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out, nil
}

// candidate selects the provider that claims the token from unverified routing
// claims (issuer and audience) and the tenant that owns it. nil means no
// provider claims it. Matches across multiple tenants fail closed.
func (f *UserFederation) candidate(ctx context.Context, token string) (*userfederation.Provider, string, error) {
	if f == nil || (f.Tenant == "" && f.Tenants == nil) || f.Providers == nil || f.Engine == nil {
		return nil, "", nil
	}
	routing, err := routingClaims(token)
	if err != nil {
		return nil, "", nil
	}
	issuer, _ := routing["iss"].(string)
	if issuer == "" {
		return nil, "", nil
	}
	tenantsToCheck, err := f.tenantList(ctx)
	if err != nil {
		return nil, "", err
	}
	var matched *userfederation.Provider
	var matchedTenant string
	for _, tenantID := range tenantsToCheck {
		providers, err := f.Providers.ByIssuer(ctx, tenantID, issuer)
		if err != nil {
			return nil, "", fmt.Errorf("user identity providers unavailable")
		}
		candidate, _, problem := userfederation.SelectProvider(providers, issuer, routing["aud"])
		if problem != "" {
			return nil, "", fmt.Errorf("%s", problem)
		}
		if candidate == nil {
			continue
		}
		if matched != nil {
			return nil, "", fmt.Errorf("token matches more than one user identity provider")
		}
		matched = candidate
		matchedTenant = tenantID
	}
	return matched, matchedTenant, nil
}

func (f *UserFederation) verify(r *http.Request, token string, candidate *userfederation.Provider, matchedTenant string) (map[string]any, string, error) {
	result := f.Engine.Evaluate(r.Context(), userfederation.Input{Token: token, Pinned: candidate, Live: true, Tenant: matchedTenant})
	claims, provider := result.VerifiedClaims(), result.MatchedProvider()
	if claims == nil || provider == nil {
		failed := "verification"
		if check := result.Failed(); check != nil {
			failed = check.Name
		}
		return nil, "", fmt.Errorf("user identity provider rejected token at %s check", failed)
	}
	// Claims are rebuilt from scratch: act, azp, roles and every other
	// unverified external claim are dropped so an IdP cannot inject them.
	normalized := map[string]any{
		"iss": provider.Issuer,
		"sub": result.VerifiedSubject(),
		"aud": provider.Audience,
	}
	for _, name := range []string{"exp", "iat", "nbf"} {
		if value, ok := claims[name]; ok {
			normalized[name] = value
		}
	}
	// Email and display name are carried ONLY when email_verified == true was
	// explicitly proven; unverified email or name claims never leak.
	if email := result.VerifiedEmail(); email != "" {
		normalized["email"] = email
		if name := result.VerifiedDisplayName(); name != "" {
			normalized["name"] = name
		}
	}
	// Hosted domain is carried ONLY for Google Workspace providers where hd was
	// explicitly verified against the provider's pinned domain.
	if provider.Preset == userfederation.PresetGoogleWorkspace {
		if hd := result.VerifiedHostedDomain(); hd != "" {
			normalized["hd"] = hd
		}
	}
	// Groups are carried only when read from the pinned claim of the verified
	// token or resolved through the provider's directory after full
	// verification; unavailable groups leave the claim absent, never empty.
	if groups := result.VerifiedGroups(); groups.Available {
		list := make([]any, len(groups.List))
		for i, g := range groups.List {
			list[i] = g
		}
		normalized["groups"] = list
		if groups.Source != userfederation.GroupSourceToken {
			normalized[directoryGroupsClaim] = directoryGroups{Source: groups.Source, ObservedAt: groups.ObservedAt.UTC(), ExpiresAt: groups.ExpiresAt.UTC()}
		}
	}
	// The client application is carried only from the provider's configured
	// client_claim of the fully verified token (never from an unverified or
	// unconfigured azp). It becomes identity.AuthorizedParty.
	if client := result.VerifiedClient(); client != "" {
		normalized["azp"] = client
	}
	normalized[userFederationEvidenceClaim] = matchedTenant
	poolID := EffectiveUserFederationPoolID(matchedTenant, *provider)
	return normalized, poolID, nil
}

// VerifyFederatedIdentity implements WorkforceFederatedVerifier.
func (f *UserFederation) VerifyFederatedIdentity(r *http.Request, token string) (map[string]any, string, bool, error) {
	candidate, matchedTenant, err := f.candidate(r.Context(), token)
	if err != nil {
		return nil, "", false, err
	}
	if candidate == nil {
		return nil, "", false, ErrNoFederatedBinding
	}
	claims, pool, err := f.verify(r, token, candidate, matchedTenant)
	return claims, pool, true, err
}

// VerifyFederated implements FederatedVerifier.
func (f *UserFederation) VerifyFederated(r *http.Request, token string) (map[string]any, string, error) {
	claims, pool, _, err := f.VerifyFederatedIdentity(r, token)
	return claims, pool, err
}

// FederationChain combines agent identity bindings and user identity providers
// as the fallback identity source. Precedence, after statically configured
// sources (which always win): a token claimed by exactly one of the two is
// verified by it; a token claimed by both is rejected (fail closed); a token
// claimed by neither falls through to the ordinary "no trusted identity source".
type FederationChain struct {
	Agent *AgentFederation
	User  *UserFederation
}

func (c *FederationChain) VerifyFederatedIdentity(r *http.Request, token string) (map[string]any, string, bool, error) {
	agent, agentTenant, err := c.Agent.candidate(r.Context(), token)
	if err != nil {
		return nil, "", false, err
	}
	user, userTenant, err := c.User.candidate(r.Context(), token)
	if err != nil {
		return nil, "", false, err
	}
	switch {
	case agent != nil && user != nil:
		return nil, "", false, ErrAmbiguousFederation
	case agent != nil:
		claims, pool, err := c.Agent.verifyCandidate(r, token, agent, agentTenant)
		return claims, pool, false, err
	case user != nil:
		claims, pool, err := c.User.verify(r, token, user, userTenant)
		return claims, pool, true, err
	}
	return nil, "", false, ErrNoFederatedBinding
}

func (c *FederationChain) VerifyFederated(r *http.Request, token string) (map[string]any, string, error) {
	claims, pool, _, err := c.VerifyFederatedIdentity(r, token)
	return claims, pool, err
}

// WithUserFederation enables user identity providers as a fallback identity
// source alongside any agent federation already configured. Static sources
// keep precedence. Configure before serving.
func (v *WIFValidator) WithUserFederation(u *UserFederation) *WIFValidator {
	switch current := v.federation.(type) {
	case nil:
		v.federation = &FederationChain{User: u}
	case *AgentFederation:
		v.federation = &FederationChain{Agent: current, User: u}
	case *FederationChain:
		v.federation = &FederationChain{Agent: current.Agent, User: u}
	default:
		v.federation = &FederationChain{User: u}
	}
	return v
}
