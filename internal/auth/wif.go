package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
)

type rawBearerContextKey struct{}

type rawBearerCredential struct {
	token     string
	expiresAt time.Time
}

// RawBearerFromContext returns the verified raw bearer assertion and its
// expiration time if ExtractIdentity / WIFAuthMode populated the context after
// successful cryptographic/introspection verification.
func RawBearerFromContext(ctx context.Context) (token string, expiresAt time.Time, ok bool) {
	if ctx == nil {
		return "", time.Time{}, false
	}
	cred, ok := ctx.Value(rawBearerContextKey{}).(rawBearerCredential)
	if !ok || cred.token == "" {
		return "", time.Time{}, false
	}
	return cred.token, cred.expiresAt, true
}

// withRawBearer attaches a verified raw bearer credential to ctx. Never call
// this prior to token verification or on unauthenticated/development bypasses.
func withRawBearer(ctx context.Context, token string, claims map[string]any) context.Context {
	if token == "" {
		return ctx
	}
	var expiresAt time.Time
	if exp, ok := evidenceNumericDate(claims["exp"]); ok {
		expiresAt = time.Unix(exp, 0).UTC()
	}
	return context.WithValue(ctx, rawBearerContextKey{}, rawBearerCredential{
		token:     token,
		expiresAt: expiresAt,
	})
}

// WIFValidator validates Workload Identity Federation and Workforce Identity
// Federation tokens, extracts identity claims, and resolves AIPlex roles
// from group memberships.
type WIFValidator struct {
	store                   IdentityStore
	workforcePoolID         string
	workloadPoolID          string
	trustedIssuers          map[string]bool
	verifier                TokenVerifier
	isWorkforce             bool
	sources                 []IdentitySource
	configErr               error
	federation              FederatedVerifier
	acceptIAPHeader         bool
	requiredIAPAccessLevels []string
	requiredIAPAudience     string
	homeTenant              string
	now                     func() time.Time
}

// IdentityStore is the persistence surface required by identity resolution.
// Stored user scopes are manual grants only, keyed by canonical principal ID.
type IdentityStore interface {
	ListRoleBindings(context.Context) ([]models.RoleBinding, error)
	GetUserScopes(context.Context, string) ([]string, error)
}

// IdentitySource pins one verified identity domain. Tokens may select a source
// by issuer/audience for dispatch, but only verified claims establish identity.
type IdentitySource struct {
	Issuer      string
	Audience    string
	Verifier    TokenVerifier
	PoolID      string
	IsWorkforce bool
}

// WIFConfig configures the WIF validator.
type WIFConfig struct {
	WorkforcePoolID         string
	WorkloadPoolID          string
	TrustedIssuers          []string
	Verifier                TokenVerifier
	IsWorkforce             bool
	Sources                 []IdentitySource
	AcceptIAPHeader         bool
	RequiredIAPAccessLevels []string
	// RequiredIAPAudience makes a verified IAP header mandatory. The audience
	// must identify an explicitly configured IAP source; other bearer sources
	// and federation fallback cannot satisfy this edge requirement.
	RequiredIAPAudience string
	// HomeTenant identifies the deployment's home tenant so legacy empty-TenantID
	// agent registrations remain visible only in static/single-tenant pools for that tenant.
	HomeTenant string
	// Now supplies the clock for authorization evidence freshness. It defaults
	// to time.Now; injected federation/directory clocks should use the same time.
	Now func() time.Time
}

// NewWIFValidator creates a WIF validator.
func NewWIFValidator(store IdentityStore, cfg WIFConfig) *WIFValidator {
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	issuers := make(map[string]bool, len(cfg.TrustedIssuers))
	for _, iss := range cfg.TrustedIssuers {
		issuers[iss] = true
	}
	acceptIAP := cfg.AcceptIAPHeader
	if !acceptIAP {
		for _, src := range cfg.Sources {
			if src.Issuer == "https://cloud.google.com/iap" {
				acceptIAP = true
				break
			}
		}
		// Keep legacy single-verifier test/direct configurations compatible.
		if len(cfg.Sources) == 0 && cfg.Verifier != nil {
			acceptIAP = true
		}
	}
	v := &WIFValidator{
		store:                   store,
		workforcePoolID:         cfg.WorkforcePoolID,
		workloadPoolID:          cfg.WorkloadPoolID,
		trustedIssuers:          issuers,
		verifier:                cfg.Verifier,
		isWorkforce:             cfg.IsWorkforce,
		sources:                 append([]IdentitySource(nil), cfg.Sources...),
		acceptIAPHeader:         acceptIAP,
		requiredIAPAccessLevels: append([]string(nil), cfg.RequiredIAPAccessLevels...),
		requiredIAPAudience:     cfg.RequiredIAPAudience,
		homeTenant:              cfg.HomeTenant,
		now:                     now,
	}
	v.configErr = validateSources(v.sources)
	if v.configErr == nil && cfg.RequiredIAPAudience != "" {
		v.configErr = v.validateRequiredIAPSource()
	}
	return v
}

func NewWIFValidatorFromSources(store IdentityStore, sources []IdentitySource) (*WIFValidator, error) {
	if len(sources) == 0 {
		return nil, fmt.Errorf("at least one identity source is required")
	}
	if err := validateSources(sources); err != nil {
		return nil, err
	}
	return NewWIFValidator(store, WIFConfig{Sources: sources}), nil
}

// SetRequiredIAPAccessLevels configures BeyondCorp access levels required on
// verified Google Cloud IAP assertions (e.g., accessPolicies/123/accessLevels/corp).
func (v *WIFValidator) SetRequiredIAPAccessLevels(levels []string) {
	v.requiredIAPAccessLevels = append([]string(nil), levels...)
}

// SetHomeTenant sets the deployment home tenant used to scope legacy
// empty-TenantID agent registrations.
func (v *WIFValidator) SetHomeTenant(homeTenant string) {
	if v != nil {
		v.homeTenant = homeTenant
	}
}

// StaticSources returns a shallow copy of the statically configured identity
// sources (in dispatch order).
func (v *WIFValidator) StaticSources() []IdentitySource {
	if v == nil || len(v.sources) == 0 {
		return nil
	}
	return append([]IdentitySource(nil), v.sources...)
}

func validateSources(sources []IdentitySource) error {
	for i, source := range sources {
		if source.Issuer == "" || source.PoolID == "" || source.Verifier == nil {
			return fmt.Errorf("identity source requires issuer, pool and verifier")
		}
		for _, previous := range sources[:i] {
			if previous.Issuer == source.Issuer && (previous.Audience == source.Audience || previous.Audience == "" || source.Audience == "") {
				return fmt.Errorf("ambiguous identity sources for issuer %q", source.Issuer)
			}
		}
	}
	return nil
}

// OpaqueTokenVerifier is an optional capability interface implemented by
// TokenVerifier adapters (such as RFC 7662 introspection) that can verify
// opaque non-JWT bearer tokens.
type OpaqueTokenVerifier interface {
	TokenVerifier
	SupportsOpaqueTokens() bool
}

// ExtractIdentity accepts identity facts only after cryptographic verification.
// A proxy assertion header does not by itself establish a trusted boundary.
func (v *WIFValidator) ExtractIdentity(r *http.Request) (*models.WIFIdentity, error) {
	identity, _, err := v.ExtractIdentityWithContext(r)
	return identity, err
}

func (v *WIFValidator) extractRequestToken(r *http.Request) (token string, usedIAP bool, err error) {
	assertions := r.Header.Values("X-Goog-Iap-Jwt-Assertion")
	if v.RequiresIAPAssertion() {
		if len(assertions) != 1 || strings.TrimSpace(assertions[0]) == "" || assertions[0] != strings.TrimSpace(assertions[0]) {
			return "", false, fmt.Errorf("verified IAP edge assertion required")
		}
		return assertions[0], true, nil
	}
	if v.acceptIAPHeader && len(assertions) > 0 {
		if len(assertions) > 1 {
			return "", false, fmt.Errorf("multiple IAP assertion headers")
		}
		if iapTok := assertions[0]; iapTok != "" {
			if iapTok != strings.TrimSpace(iapTok) || strings.TrimSpace(iapTok) == "" {
				return "", false, fmt.Errorf("malformed IAP assertion header")
			}
			for _, authHdr := range r.Header.Values("Authorization") {
				if strings.TrimSpace(authHdr) != "" {
					return "", false, fmt.Errorf("ambiguous authorization and IAP assertion headers")
				}
			}
			return iapTok, true, nil
		}
	}
	authValues := r.Header.Values("Authorization")
	if len(authValues) > 1 {
		return "", false, fmt.Errorf("multiple authorization headers")
	}
	auth := ""
	if len(authValues) == 1 {
		auth = authValues[0]
	}
	if !strings.HasPrefix(auth, "Bearer ") {
		return "", false, fmt.Errorf("no authentication token found")
	}
	return strings.TrimPrefix(auth, "Bearer "), false, nil
}

// ExtractIdentityWithContext verifies the request token and returns a derived
// context carrying the verified raw bearer assertion and expiry (never populated
// when verification fails or no token is present).
func (v *WIFValidator) ExtractIdentityWithContext(r *http.Request) (*models.WIFIdentity, context.Context, error) {
	if v.configErr != nil {
		return nil, r.Context(), v.configErr
	}
	token, usedIAP, err := v.extractRequestToken(r)
	if err != nil {
		return nil, r.Context(), err
	}
	verifier := v.verifier
	poolID, isWorkforce := v.workloadPoolID, v.isWorkforce
	if isWorkforce {
		poolID = v.workforcePoolID
	}
	var selected *IdentitySource
	federated := false
	var claims map[string]any
	var claimsVerified bool
	var requestBound bool
	if len(v.sources) > 0 {
		if len(token) > 64*1024 {
			return nil, r.Context(), fmt.Errorf("identity token exceeds size limit")
		}
		var routing map[string]any
		var routingErr error
		if strings.Count(token, ".") == 2 {
			routing, routingErr = routingClaims(token)
		} else {
			routingErr = fmt.Errorf("identity source requires JWT token")
		}
		if routingErr == nil {
			for i := range v.sources {
				source := &v.sources[i]
				if usedIAP && source.Issuer != googleIAPIssuer {
					continue
				}
				if routing["iss"] == source.Issuer && (source.Audience == "" || hasAudience(routing["aud"], source.Audience)) {
					if selected != nil {
						return nil, r.Context(), fmt.Errorf("ambiguous identity token source")
					}
					selected = source
				}
			}
			if usedIAP && selected == nil {
				return nil, r.Context(), fmt.Errorf("IAP assertion does not match a configured IAP identity source")
			}
			if selected == nil && v.federation == nil {
				return nil, r.Context(), fmt.Errorf("no trusted identity source matches token")
			}
			if selected != nil {
				verifier, poolID, isWorkforce = selected.Verifier, selected.PoolID, selected.IsWorkforce
			} else {
				federated = true
			}
		} else {
			if usedIAP {
				return nil, r.Context(), routingErr
			}
			var opaqueSources []*IdentitySource
			for i := range v.sources {
				if ov, ok := v.sources[i].Verifier.(OpaqueTokenVerifier); ok && ov.SupportsOpaqueTokens() {
					opaqueSources = append(opaqueSources, &v.sources[i])
				}
			}
			if len(opaqueSources) == 0 {
				return nil, r.Context(), routingErr
			}
			var matchedSource *IdentitySource
			var matchedClaims map[string]any
			var matchedRequestBound bool
			for _, source := range opaqueSources {
				var c map[string]any
				var verr error
				var reqBound bool
				if rv, ok := source.Verifier.(RequestTokenVerifier); ok {
					reqBound = true
					c, verr = rv.VerifyRequest(r, token)
				} else {
					c, verr = source.Verifier.Verify(r.Context(), token)
				}
				if verr != nil {
					continue
				}
				if matchedSource != nil {
					return nil, r.Context(), fmt.Errorf("ambiguous opaque token match")
				}
				matchedSource = source
				matchedClaims = c
				matchedRequestBound = reqBound
			}
			if matchedSource == nil {
				return nil, r.Context(), fmt.Errorf("verify identity token: opaque token rejected")
			}
			selected = matchedSource
			verifier, poolID, isWorkforce = selected.Verifier, selected.PoolID, selected.IsWorkforce
			claims = matchedClaims
			claimsVerified = true
			requestBound = matchedRequestBound
		}
	} else if !usedIAP && verifier == nil && v.federation != nil {
		federated = true
	}
	if v.RequiresIAPAssertion() && (selected == nil || selected.Issuer != googleIAPIssuer || selected.Audience != v.requiredIAPAudience || federated || claimsVerified) {
		return nil, r.Context(), fmt.Errorf("IAP assertion must match the configured edge issuer and audience")
	}
	if usedIAP && len(v.sources) > 0 && (selected == nil || selected.Issuer != googleIAPIssuer || federated || claimsVerified) {
		return nil, r.Context(), fmt.Errorf("IAP assertion must match a configured IAP identity source")
	}
	if verifier == nil && !federated {
		return nil, r.Context(), fmt.Errorf("identity token verifier is not configured")
	}
	if !claimsVerified {
		var err error
		var requestVerifier RequestTokenVerifier
		requestVerifier, requestBound = verifier.(RequestTokenVerifier)
		switch {
		case federated:
			// Agent identity bindings: static sources did not claim the token.
			requestBound = false
			if wf, ok := v.federation.(WorkforceFederatedVerifier); ok {
				claims, poolID, isWorkforce, err = wf.VerifyFederatedIdentity(r, token)
			} else {
				claims, poolID, err = v.federation.VerifyFederated(r, token)
				isWorkforce = false
			}
			if errors.Is(err, ErrNoFederatedBinding) {
				return nil, r.Context(), fmt.Errorf("no trusted identity source matches token")
			}
		case requestBound:
			claims, err = requestVerifier.VerifyRequest(r, token)
		default:
			claims, err = verifier.Verify(r.Context(), token)
		}
		if err != nil {
			return nil, r.Context(), fmt.Errorf("verify identity token: %w", err)
		}
	}
	if selected != nil && (claims["iss"] != selected.Issuer || (selected.Audience != "" && !hasAudience(claims["aud"], selected.Audience))) {
		return nil, r.Context(), fmt.Errorf("verified identity source does not match configuration")
	}

	identity := &models.WIFIdentity{}

	// Standard claims
	if sub, ok := claims["sub"].(string); ok {
		identity.Subject = sub
	}
	if email, ok := claims["email"].(string); ok {
		identity.Email = email
	}
	if name, ok := claims["name"].(string); ok {
		identity.DisplayName = name
	}

	// Google WIF & IAP-specific claims
	groupsMalformed := false
	if gcip, ok := claims["google"].(map[string]any); ok {
		if sign, ok := gcip["sign_in_attributes"].(map[string]any); ok {
			if rawGroups, exists := sign["groups"]; exists && rawGroups != nil {
				if parsed, valid := extractStringGroups(rawGroups); valid {
					identity.Groups = parsed
				} else {
					groupsMalformed = true
					identity.Groups = nil
				}
			}
		}
		if rawLevels, exists := gcip["access_levels"]; exists && rawLevels != nil {
			if parsed, valid := extractStringGroups(rawLevels); valid {
				identity.AccessLevels = mergeScopes(nil, parsed)
			}
		}
	}

	// Direct group claims (Azure AD, Okta)
	if !groupsMalformed && len(identity.Groups) == 0 {
		if rawGroups, exists := claims["groups"]; exists && rawGroups != nil {
			if parsed, valid := extractStringGroups(rawGroups); valid {
				identity.Groups = parsed
			} else {
				groupsMalformed = true
				identity.Groups = nil
			}
		}
	}

	// Google Workspace domain (hd claim)
	if hd, ok := claims["hd"].(string); ok {
		identity.Domain = hd
	}

	// Provider type is trusted deployment configuration, never guessed from
	// substrings in an issuer supplied by the request.
	issuer, _ := claims["iss"].(string)
	if issuer == "" || (len(v.trustedIssuers) > 0 && !v.trustedIssuers[issuer]) {
		return nil, r.Context(), fmt.Errorf("untrusted identity issuer")
	}
	if usedIAP && issuer != googleIAPIssuer {
		return nil, r.Context(), fmt.Errorf("IAP assertion must match Google Cloud IAP issuer")
	}
	if issuer == "https://cloud.google.com/iap" && len(v.requiredIAPAccessLevels) > 0 {
		matchedLevel := false
		for _, want := range v.requiredIAPAccessLevels {
			for _, got := range identity.AccessLevels {
				if got == want {
					matchedLevel = true
					break
				}
			}
			if matchedLevel {
				break
			}
		}
		if !matchedLevel {
			return nil, r.Context(), fmt.Errorf("IAP token missing required BeyondCorp access level")
		}
	}
	identity.Provider = issuer
	identity.IsWorkforce = isWorkforce
	identity.PoolID = poolID
	if identity.Subject == "" {
		return nil, r.Context(), fmt.Errorf("token contains no immutable subject")
	}
	identity.PrincipalID = CanonicalPrincipalID(identity.Provider, identity.PoolID, identity.Subject)
	if groupsMalformed {
		identity.Groups = nil
	} else {
		identity.Groups = mergeScopes(nil, identity.Groups)
	}
	if _, carried := claims["groups"]; federated && isWorkforce && !carried {
		// Federated users without a verified group claim have no group view at
		// all (never an empty one).
		identity.Groups = nil
	}
	if rawAzp, exists := claims["azp"]; exists && rawAzp != nil {
		azp, ok := rawAzp.(string)
		if !ok || strings.TrimSpace(azp) == "" {
			return nil, r.Context(), fmt.Errorf("invalid authorized party claim")
		}
		identity.AuthorizedParty = strings.TrimSpace(azp)
	}
	if rawAct, exists := claims["act"]; exists && rawAct != nil {
		actor, ok := rawAct.(map[string]any)
		if !ok {
			return nil, r.Context(), fmt.Errorf("invalid delegated actor claim")
		}
		identity.ActorSubject, _ = actor["sub"].(string)
		identity.ActorSubject = strings.TrimSpace(identity.ActorSubject)
		if identity.ActorSubject == "" {
			return nil, r.Context(), fmt.Errorf("delegated actor requires immutable subject")
		}
		identity.ActorID = CanonicalPrincipalID(identity.Provider, identity.PoolID, identity.ActorSubject)
	}
	if federated {
		if ev, ok := claims[agentFederationEvidenceClaim].(agentFederationEvidence); ok {
			identity.FederatedTenantID = ev.Tenant
			if len(ev.TrustedTags) > 0 {
				identity.TrustedTags = maps.Clone(ev.TrustedTags)
			}
			if len(ev.ReservedTagKeys) > 0 {
				identity.ReservedTagKeys = append([]string(nil), ev.ReservedTagKeys...)
			}
		}
		if fedTenant, ok := claims[userFederationEvidenceClaim].(string); ok && fedTenant != "" {
			identity.FederatedTenantID = fedTenant
		}
	}
	identity.VerifiedEvidence = verifiedIdentityEvidence(claims, identity)
	if requestBound {
		constrainRequestEvidence(r, identity.VerifiedEvidence)
	}
	identity.GroupsKnown = identity.VerifiedEvidence != nil && identity.VerifiedEvidence.GroupsPresent && identity.VerifiedEvidence.GroupsValid
	if !identity.GroupsKnown {
		identity.Groups = nil
	}

	if usedIAP || v.RequiresIAPAssertion() {
		// The edge assertion is audience-bound to this backend, not a workforce
		// subject token. A second Authorization header has not been verified or
		// bound to the IAP identity either; neither may become an outbound JWT.
		return identity, context.WithValue(r.Context(), rawBearerContextKey{}, rawBearerCredential{}), nil
	}
	return identity, withRawBearer(r.Context(), token, claims), nil
}

// routingClaims decodes only enough unverified data to select a configured
// verifier. These claims must never be used as identity facts.
func routingClaims(token string) (map[string]any, error) {
	if len(token) > 64*1024 {
		return nil, fmt.Errorf("identity token exceeds size limit")
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("identity source requires JWT token")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("invalid identity token encoding")
	}
	var claims map[string]any
	if json.Unmarshal(payload, &claims) != nil {
		return nil, fmt.Errorf("invalid identity token payload")
	}
	return claims, nil
}

// ResolveAccess takes a WIF identity, looks up role bindings for the
// identity's groups, and returns the merged roles and Dimension B scopes.
func (v *WIFValidator) ResolveAccess(ctx context.Context, identity *models.WIFIdentity) (*models.ResolvedAccess, error) {
	if identity == nil || identity.Subject == "" || identity.Provider == "" {
		return nil, fmt.Errorf("verified identity is required")
	}
	if v.store == nil {
		return nil, fmt.Errorf("identity store is not configured")
	}
	bindings, err := v.store.ListRoleBindings(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to list role bindings: %w", err)
	}

	access := v.resolveBindings(identity, bindings)
	if identity.ActorID != "" {
		access.Roles = nil
	}
	return access, nil
}
func (v *WIFValidator) resolveBindings(identity *models.WIFIdentity, bindings []models.RoleBinding) *models.ResolvedAccess {
	access := &models.ResolvedAccess{Identity: *identity}
	groups, known := VerifiedIdentityGroups(identity, v.now())
	if !known {
		access.Identity.Groups = nil
		return access
	}
	access.Identity.Groups = groups.IDs
	groupSet := make(map[string]bool, len(groups.IDs))
	for _, g := range groups.IDs {
		groupSet[g] = true
	}

	roleSet := make(map[models.IAMRole]bool)
	scopeSet := make(map[string]bool)

	pinsRequired := v.RoleBindingPinsRequired()
	for _, binding := range bindings {
		// Bare group labels are not globally unique. Federation can add identity
		// domains at runtime even with zero or one static source, so its enabled
		// fallback requires the same issuer/pool pins as multiple static sources.
		if pinsRequired && (binding.Provider == "" || binding.PoolID == "") {
			continue
		}
		if !groupSet[binding.Group] || (binding.Provider != "" && binding.Provider != identity.Provider) || (binding.PoolID != "" && binding.PoolID != identity.PoolID) {
			continue
		}
		if binding.Role == models.RoleBudgetAdjuster {
			if identity.ActorID != "" || ValidateBudgetAdjuster(binding) != nil {
				continue
			}
			access.BudgetAdjustmentScopes = append(access.BudgetAdjustmentScopes, binding.Scopes...)
		}
		roleSet[binding.Role] = true
		access.MatchedBindings = append(access.MatchedBindings, binding.ID)

		// Use binding-specific scopes if provided, otherwise use role defaults
		scopes := binding.Scopes
		if scopes == nil {
			scopes = models.DefaultRoleScopes[binding.Role]
		}
		for _, s := range scopes {
			scopeSet[s] = true
		}
	}

	if identity.ActorID == "" {
		for role := range roleSet {
			access.Roles = append(access.Roles, role)
		}
	}
	for scope := range scopeSet {
		access.Scopes = append(access.Scopes, scope)
	}

	sort.Slice(access.Roles, func(i, j int) bool { return access.Roles[i] < access.Roles[j] })
	sort.Strings(access.Scopes)
	sort.Strings(access.MatchedBindings)
	return access
}

func delegatedAgentVisible(ag *models.Agent, identity *models.WIFIdentity, homeTenant string) bool {
	if ag == nil || identity == nil {
		return false
	}
	if fedTenant, ok := strings.CutPrefix(identity.PoolID, "agent-federation/"); ok {
		if fedTenant == "" {
			return false
		}
		return ag.VisibleToTenant(fedTenant, homeTenant)
	}
	if fedTenant, ok := strings.CutPrefix(identity.PoolID, "user-federation/"); ok {
		if fedTenant == "" {
			return false
		}
		return ag.VisibleToTenant(fedTenant, homeTenant)
	}
	if identity.FederatedTenantID != "" {
		return ag.VisibleToTenant(identity.FederatedTenantID, homeTenant)
	}
	return true
}

func delegatedAgentMatches(ag *models.Agent, identity *models.WIFIdentity, homeTenant string) bool {
	if !delegatedAgentVisible(ag, identity, homeTenant) {
		return false
	}
	return ag.ClientID == identity.ActorID ||
		(identity.ActorSubject != "" && AgentActorSubject(ag) == identity.ActorSubject) ||
		CanonicalPrincipalID(identity.Provider, identity.PoolID, AgentActorSubject(ag)) == identity.ActorID
}

// LookupDelegatedAgent resolves a registered models.Agent matching a verified
// delegated actor (by direct ClientID, ActorSubject, or canonical ActorID).
// Federated pools require explicit TenantID ownership unless LookupDelegatedAgentForHome
// supplies a non-empty homeTenant.
func LookupDelegatedAgent(ctx context.Context, store any, identity *models.WIFIdentity) (*models.Agent, error) {
	return LookupDelegatedAgentForHome(ctx, store, identity, "")
}

// LookupDelegatedAgentForHome resolves a registered models.Agent matching a
// verified delegated actor while enforcing tenant ownership for federated pools
// and restricting legacy empty-TenantID registrations to homeTenant.
// Non-ErrNotFound store errors are returned rather than treated as absent.
func LookupDelegatedAgentForHome(ctx context.Context, store any, identity *models.WIFIdentity, homeTenant string) (*models.Agent, error) {
	if identity == nil || identity.ActorID == "" || store == nil {
		return nil, nil
	}
	getter, hasGetter := store.(interface {
		GetAgent(context.Context, string) (*models.Agent, error)
	})
	if hasGetter {
		ag, err := getter.GetAgent(ctx, identity.ActorID)
		if err == nil && ag != nil {
			if delegatedAgentVisible(ag, identity, homeTenant) {
				return ag, nil
			}
			return nil, nil
		}
		if err != nil && !errors.Is(err, registry.ErrNotFound) {
			return nil, fmt.Errorf("lookup delegated agent: %w", err)
		}
		if identity.ActorSubject != "" {
			ag, err = getter.GetAgent(ctx, identity.ActorSubject)
			if err == nil && ag != nil {
				if (CanonicalPrincipalID(identity.Provider, identity.PoolID, AgentActorSubject(ag)) == identity.ActorID || ag.ClientID == identity.ActorSubject) && delegatedAgentVisible(ag, identity, homeTenant) {
					return ag, nil
				}
				return nil, nil
			} else if err != nil && !errors.Is(err, registry.ErrNotFound) {
				return nil, fmt.Errorf("lookup delegated agent: %w", err)
			}
		}
	}
	lister, hasLister := store.(interface {
		ListAgents(context.Context) ([]models.Agent, error)
	})
	if hasLister {
		agents, err := lister.ListAgents(ctx)
		if err != nil {
			return nil, fmt.Errorf("list delegated agents: %w", err)
		}
		for i := range agents {
			ag := &agents[i]
			if delegatedAgentMatches(ag, identity, homeTenant) {
				cp := *ag
				return &cp, nil
			}
		}
	}
	return nil, nil
}

// SyncUserScopes computes fresh effective scopes without persisting derived
// grants. Historical versions mixed group grants into manual scopes; those
// records require an explicit migration because their provenance was lost.
// When identity carries a delegated ActorID, operator roles are cleared and
// effective Scopes are intersected with the registered Agent's Dimension A
// ceiling (failing closed for suspended, zero-scope, or unregistered delegated
// actors).
func (v *WIFValidator) SyncUserScopes(ctx context.Context, identity *models.WIFIdentity) (*models.ResolvedAccess, error) {
	if identity == nil || identity.Subject == "" || identity.Provider == "" || v.store == nil {
		return nil, fmt.Errorf("verified identity and policy store required")
	}
	principalID := CanonicalPrincipalID(identity.Provider, identity.PoolID, identity.Subject)
	var access *models.ResolvedAccess
	var manual []string
	if snapshot, ok := v.store.(interface {
		ReadIdentityAccess(context.Context, string) ([]models.RoleBinding, []string, int64, error)
	}); ok {
		bindings, grants, revision, err := snapshot.ReadIdentityAccess(ctx, principalID)
		if err != nil {
			return nil, fmt.Errorf("resolve coherent identity policy: %w", err)
		}
		access = v.resolveBindings(identity, bindings)
		manual = grants
		access.ConfigurationRevision = revision
	} else {
		// Compatibility for custom read-only adapters. Production bundled stores
		// implement the coherent snapshot capability.
		var err error
		access, err = v.ResolveAccess(ctx, identity)
		if err != nil {
			return nil, err
		}
		manual, err = v.store.GetUserScopes(ctx, principalID)
		if err != nil {
			return nil, fmt.Errorf("resolve manual scopes: %w", err)
		}
	}
	access.Identity.PrincipalID = principalID
	access.GroupScopes = append([]string(nil), access.Scopes...)
	access.ManualScopes = mergeScopes(nil, manual)
	access.Scopes = mergeScopes(manual, access.GroupScopes)
	if identity.ActorID != "" {
		access.Roles = nil
		ag, err := LookupDelegatedAgentForHome(ctx, v.store, identity, v.homeTenant)
		if err != nil {
			return nil, err
		}
		if ag == nil {
			access.Scopes = IntersectScopePatterns(access.Scopes, nil)
		} else if ag.Status != "" && ag.Status != models.AgentStatusActive {
			access.Scopes = IntersectScopePatterns(access.Scopes, nil)
		} else {
			access.Scopes = IntersectScopePatterns(access.Scopes, ag.AllowedScopes)
		}
	}
	return access, nil
}

// CanonicalPrincipalID is stable across email changes, scoped by issuer and
// pool, and safe as a document key. Cross-provider linking must be explicit.
func CanonicalPrincipalID(issuer, pool, subject string) string {
	sum := sha256.Sum256([]byte(issuer + "\x00" + pool + "\x00" + subject))
	return "principal-" + hex.EncodeToString(sum[:])
}

// ValidateWIFPrincipal checks that a WIF principal string is well-formed.
// Valid formats:
//   - principal://iam.googleapis.com/projects/{project}/locations/global/workloadIdentityPools/{pool}/subject/{sub}
//   - principalSet://iam.googleapis.com/projects/{project}/locations/global/workloadIdentityPools/{pool}/group/{group}
//   - principalSet://iam.googleapis.com/projects/{project}/locations/global/workloadIdentityPools/{pool}/attribute.{attr}/{value}
func ValidateWIFPrincipal(principal string) error {
	if principal == "" {
		return nil
	}
	uri, err := url.Parse(principal)
	if err != nil || (uri.Scheme != "principal" && uri.Scheme != "principalset") || uri.Host != "iam.googleapis.com" || uri.User != nil || uri.RawQuery != "" || uri.Fragment != "" || strings.ContainsAny(principal, " \t\r\n") {
		return fmt.Errorf("invalid WIF principal URI")
	}
	parts := strings.Split(strings.TrimPrefix(uri.Path, "/"), "/")
	var tail []string
	switch {
	case len(parts) >= 7 && parts[0] == "projects" && parts[2] == "locations" && parts[3] == "global" && parts[4] == "workloadIdentityPools" && parts[5] != "":
		if _, err := strconv.ParseUint(parts[1], 10, 64); err != nil {
			return fmt.Errorf("WIF workload principal requires numeric project number")
		}
		tail = parts[6:]
	case len(parts) >= 5 && parts[0] == "locations" && parts[1] == "global" && parts[2] == "workforcePools" && parts[3] != "":
		tail = parts[4:]
	default:
		return fmt.Errorf("WIF principal requires a complete workforce or workload pool resource")
	}
	if len(tail) == 1 && tail[0] == "*" && uri.Scheme == "principalset" {
		return nil
	}
	if len(tail) < 2 || strings.Join(tail[1:], "/") == "" {
		return fmt.Errorf("WIF principal selector requires a value")
	}
	if uri.Scheme == "principal" && tail[0] == "subject" {
		return nil
	}
	if uri.Scheme == "principalset" && (tail[0] == "group" || (strings.HasPrefix(tail[0], "attribute.") && len(tail[0]) > len("attribute."))) {
		return nil
	}
	return fmt.Errorf("WIF principal scheme and selector do not match")
}

func extractStringGroups(raw any) ([]string, bool) {
	switch values := raw.(type) {
	case []string:
		if values == nil {
			return nil, false
		}
		out := make([]string, len(values))
		copy(out, values)
		return out, true
	case []any:
		if values == nil {
			return nil, false
		}
		out := make([]string, 0, len(values))
		for _, g := range values {
			gs, ok := g.(string)
			if !ok {
				return nil, false
			}
			out = append(out, gs)
		}
		return out, true
	default:
		return nil, false
	}
}

// mergeScopes combines two scope lists, deduplicating entries.
// Wildcard scopes (e.g. mcp:tools:*) subsume specific scopes in the same
// namespace, but we keep both for explicit auditability.
func mergeScopes(existing, additional []string) []string {
	set := make(map[string]bool, len(existing)+len(additional))
	for _, s := range existing {
		if strings.TrimSpace(s) != "" {
			set[s] = true
		}
	}
	for _, s := range additional {
		if strings.TrimSpace(s) != "" {
			set[s] = true
		}
	}
	merged := make([]string, 0, len(set))
	for s := range set {
		merged = append(merged, s)
	}
	sort.Strings(merged)
	return merged
}

// RoleBindingPinsRequired reports whether a group role binding must name both a
// provider (issuer) and a pool ID to match. Bare group labels are not globally
// unique once several identity sources exist, and federation can add identity
// domains at runtime. A binding missing either pin is ignored while this is true.
// Evaluate at call time: federation is attached after construction.
func (v *WIFValidator) RoleBindingPinsRequired() bool {
	return v != nil && (len(v.sources) > 1 || v.federation != nil)
}

// FederationEnabled reports whether agent or user identity federation is
// attached, so identity domains beyond the static sources can be added at
// runtime. Evaluate at call time: federation is attached after construction.
func (v *WIFValidator) FederationEnabled() bool {
	return v != nil && v.federation != nil
}
