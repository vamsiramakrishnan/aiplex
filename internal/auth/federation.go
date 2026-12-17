package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"

	lru "github.com/hashicorp/golang-lru/v2"

	"github.com/vamsiramakrishnan/aiplex/pkg/agentfederation"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentidentity"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// agentFederationEvidenceClaim carries verified workload federation provenance
// from AgentFederation.VerifyFederated to WIFValidator.ExtractIdentity. Its
// value is an unexported Go type that no JSON-decoded token can forge.
const agentFederationEvidenceClaim = "\x00aiplex.agent_federation"

type agentFederationEvidence struct {
	Tenant          string
	BindingID       string
	Preset          string
	ClientID        string
	TrustedTags     map[string]string
	ReservedTagKeys []string
}

// ErrNoFederatedBinding means no agent identity binding claims the token; the
// validator then reports the ordinary "no trusted identity source" failure.
var ErrNoFederatedBinding = errors.New("no agent identity binding matches token")

// FederatedVerifier is consulted by WIFValidator only when no statically
// configured identity source matches a token. It returns verified, normalised
// claims and the identity pool they belong to.
type FederatedVerifier interface {
	VerifyFederated(r *http.Request, token string) (claims map[string]any, poolID string, err error)
}

// WithFederation enables binding-based workload federation as a fallback
// identity source. Static sources always take precedence. Configure before
// serving; it is not safe to call concurrently with ExtractIdentity.
func (v *WIFValidator) WithFederation(f FederatedVerifier) *WIFValidator {
	if chain, ok := v.federation.(*FederationChain); ok {
		if agent, isAgent := f.(*AgentFederation); isAgent {
			v.federation = &FederationChain{Agent: agent, User: chain.User}
			return v
		}
	}
	v.federation = f
	return v
}

// FederationPoolID is the identity pool for workloads authenticated through
// agent identity bindings of one tenant. It keeps their canonical principal IDs
// distinct from any statically configured source and from other tenants.
func FederationPoolID(tenant string) string { return "agent-federation/" + tenant }

// JWKSKeyResolver resolves binding JWKS endpoints through an outbound
// endpoint policy pinned to exactly the binding's JWKS origin. DNS answers are
// validated at dial time (no metadata, link-local or unapproved private
// addresses) and redirects are never followed.
type JWKSKeyResolver struct {
	network endpointpolicy.Config
	mu      sync.Mutex // held while a verifier is built, so each trust gets one
	cache   *lru.Cache[string, *JWKSVerifier]
}

// maxResolvedVerifiers bounds the verifiers a resolver keeps; the least
// recently used one is dropped first, with its cached key set.
const maxResolvedVerifiers = 256

// NewJWKSKeyResolver takes the operator's outbound network settings
// (private CIDRs, loopback opt-in, TLS roots); AllowedOrigins is replaced by
// each binding's JWKS origin.
func NewJWKSKeyResolver(network endpointpolicy.Config) *JWKSKeyResolver {
	network.AllowedOrigins = nil
	cache, err := lru.New[string, *JWKSVerifier](maxResolvedVerifiers)
	if err != nil {
		panic(err) // only for a size below one
	}
	return &JWKSKeyResolver{network: network, cache: cache}
}

// ForBinding resolves the verifier for an agent binding. It accepts only the
// algorithms of the binding's preset (EdDSA for branchyard; RS256, ES256 and
// ES384 for the others), and nothing for a binding whose preset is unknown.
func (k *JWKSKeyResolver) ForBinding(_ context.Context, b agentfederation.Binding) (agentfederation.SignatureVerifier, error) {
	algorithms, ok := agentfederation.PresetAlgorithms(b.Preset)
	if !ok {
		return nil, fmt.Errorf("unknown identity preset")
	}
	return k.forTrust(b.Issuer, b.Audience, b.JWKSURL, algorithms)
}

// ForTrust resolves the signature verifier for one issuer, audience and JWKS
// URL, accepting RS256, ES256 and ES384. User identity providers use it.
func (k *JWKSKeyResolver) ForTrust(issuer, audience, jwksURL string) (agentfederation.SignatureVerifier, error) {
	return k.forTrust(issuer, audience, jwksURL, nil)
}

// forTrust caches one verifier per issuer, audience, JWKS URL and algorithm
// list, so a binding never shares a verifier with one that accepts more.
func (k *JWKSKeyResolver) forTrust(issuer, audience, jwksURL string, algorithms []string) (agentfederation.SignatureVerifier, error) {
	cacheKey := issuer + "\x00" + audience + "\x00" + jwksURL + "\x00" + strings.Join(algorithms, ",")
	k.mu.Lock()
	defer k.mu.Unlock()
	if v, ok := k.cache.Get(cacheKey); ok {
		return v, nil
	}
	u, err := url.Parse(jwksURL)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("invalid JWKS URL")
	}
	policy := k.network
	policy.AllowedOrigins = []string{u.Scheme + "://" + u.Host}
	client, err := endpointpolicy.NewClient(policy)
	if err != nil {
		return nil, fmt.Errorf("JWKS origin rejected by endpoint policy: %w", err)
	}
	verifier, err := NewJWKSVerifier(JWKSConfig{Issuer: issuer, Audience: audience, JWKSURL: jwksURL, HTTPClient: client, Algorithms: algorithms})
	if err != nil {
		return nil, err
	}
	k.cache.Add(cacheKey, verifier)
	return verifier, nil
}

// AgentFederation authenticates workload tokens that match an agent identity
// binding in one tenant (Tenant) or across registered active tenants (Tenants,
// for multi-tenant deployments). The resulting identity is:
//
//	iss = external issuer, sub = bound external subject  -> PrincipalID
//	azp = agent client ID, act.sub = AgentActorSubject   -> ActorID
//
// and is resolved through the ordinary role-binding and manual-grant path;
// a binding grants no scopes by itself.
type AgentFederation struct {
	Tenant   string
	Tenants  func(ctx context.Context) ([]string, error)
	Bindings *agentfederation.Store
	Engine   *agentfederation.Engine
}

type verifiedClaims map[string]any

func (c verifiedClaims) Verify(context.Context, string) (map[string]any, error) {
	return map[string]any(c), nil
}

func (f *AgentFederation) VerifyFederated(r *http.Request, token string) (map[string]any, string, error) {
	if f == nil || (f.Tenant == "" && f.Tenants == nil) || f.Bindings == nil || f.Engine == nil {
		return nil, "", ErrNoFederatedBinding
	}
	candidate, matchedTenant, err := f.candidate(r.Context(), token)
	if err != nil {
		return nil, "", err
	}
	if candidate == nil {
		return nil, "", ErrNoFederatedBinding
	}
	return f.verifyCandidate(r, token, candidate, matchedTenant)
}

func (f *AgentFederation) verifyCandidate(r *http.Request, token string, candidate *agentfederation.Binding, matchedTenant string) (map[string]any, string, error) {
	result := f.Engine.Evaluate(r.Context(), agentfederation.Input{Token: token, Pinned: candidate, Tenant: matchedTenant, Live: true})
	claims, binding := result.VerifiedClaims(), result.MatchedBinding()
	if claims == nil || binding == nil {
		failed := "verification"
		if check := result.Failed(); check != nil {
			failed = check.Name
		}
		return nil, "", fmt.Errorf("agent identity binding rejected token at %s check", failed)
	}
	if _, bound := claims["cnf"]; bound {
		if binding.Preset != agentfederation.PresetGCPAgentIdentity {
			return nil, "", fmt.Errorf("certificate-bound token cannot be verified for this binding")
		}
		cfg, err := agentIdentityConfig(*binding)
		if err != nil {
			return nil, "", err
		}
		native, err := agentidentity.New(cfg, verifiedClaims(claims))
		if err != nil {
			return nil, "", err
		}
		if _, err = native.VerifyRequest(r, token); err != nil {
			return nil, "", fmt.Errorf("agent identity certificate binding rejected: %w", err)
		}
	}
	// External groups, domain (hd), email and delegation claims are deliberately
	// dropped so an external token cannot acquire AIPlex roles or tenancy by
	// claim name. Because a bound workload agent has no user-directory group
	// membership in AIPlex, its authoritative group view is empty ([]string{}).
	normalized := map[string]any{
		"iss":    binding.Issuer,
		"sub":    binding.Subject,
		"aud":    claims["aud"],
		"azp":    binding.ClientID,
		"act":    map[string]any{"sub": result.ActorSubject},
		"groups": []string{},
	}
	for _, name := range []string{"exp", "iat", "nbf"} {
		if value, ok := claims[name]; ok {
			normalized[name] = value
		}
	}
	ev := agentFederationEvidence{
		Tenant:    matchedTenant,
		BindingID: binding.ID,
		Preset:    binding.Preset,
		ClientID:  binding.ClientID,
	}
	if binding.Preset == agentfederation.PresetBranchyard && claims["by_purpose"] == "aiplex" {
		ev.TrustedTags = branchyardTrustedTags(claims)
		ev.ReservedTagKeys = []string{"by_branch", "by_turn", "by_tenant"}
	}
	normalized[agentFederationEvidenceClaim] = ev
	return normalized, FederationPoolID(matchedTenant), nil
}

// branchyardTrustedTags extracts cryptographically verified Branchyard turn
// attribution claims, keeping only values that satisfy usage-ledger tag rules.
// A valid by_branch longer than 64 bytes is deterministically shortened to
// "<prefix>-<sha256[:8]>" (matching Branchyard's own shortening) so long
// branch names remain attributed rather than silently dropped.
func branchyardTrustedTags(claims map[string]any) map[string]string {
	var tags map[string]string
	set := func(key, val string) {
		if tags == nil {
			tags = map[string]string{}
		}
		tags[key] = val
	}
	if rawBranch, ok := claims["by_branch"].(string); ok {
		if fitted, valid := fitBranchyardBranchTag(rawBranch); valid {
			set("by_branch", fitted)
		}
	}
	for _, key := range []string{"by_turn", "by_tenant"} {
		val, ok := claims[key].(string)
		if !ok || !usageledger.ValidTagValue(val) || val == usageledger.TagOverflowValue {
			continue
		}
		set(key, val)
	}
	return tags
}

// fitBranchyardBranchTag keeps a valid <=64-byte branch name as-is and
// deterministically shortens a >64-byte valid branch name to
// "<prefix>-<8-char lowercase sha256 hex>" (at most 64 bytes), matching
// Branchyard's gateway tag shortening.
func fitBranchyardBranchTag(val string) (string, bool) {
	if len(val) == 0 || strings.TrimSpace(val) != val || val == usageledger.TagOverflowValue {
		return "", false
	}
	if usageledger.ValidTagValue(val) {
		return val, true
	}
	if len(val) <= usageledger.MaxTagValueLength {
		return "", false
	}
	for i := 0; i < len(val); i++ {
		if !isBranchyardTagByte(val[i]) {
			return "", false
		}
	}
	sum := sha256.Sum256([]byte(val))
	suffix := hex.EncodeToString(sum[:])[:8]
	prefix := strings.TrimRight(val[:usageledger.MaxTagValueLength-9], " ")
	short := prefix + "-" + suffix
	if !usageledger.ValidTagValue(short) || short == usageledger.TagOverflowValue {
		return "", false
	}
	return short, true
}

func isBranchyardTagByte(b byte) bool {
	if (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') {
		return true
	}
	switch b {
	case '_', '.', ':', '/', '@', '+', '(', ')', '-', ' ':
		return true
	}
	return false
}

func (f *AgentFederation) tenantList(ctx context.Context) ([]string, error) {
	if f.Tenant != "" {
		return []string{f.Tenant}, nil
	}
	if f.Tenants == nil {
		return nil, nil
	}
	raw, err := f.Tenants(ctx)
	if err != nil {
		return nil, fmt.Errorf("agent identity bindings unavailable")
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

// candidate selects, from unverified routing claims only, the binding that
// claims the token (nil when none) and the tenant that owns it. More than one
// match across any configured tenant is a fail-closed error.
func (f *AgentFederation) candidate(ctx context.Context, token string) (*agentfederation.Binding, string, error) {
	if f == nil || (f.Tenant == "" && f.Tenants == nil) || f.Bindings == nil || f.Engine == nil {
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
	var candidate *agentfederation.Binding
	var matchedTenant string
	for _, tenantID := range tenantsToCheck {
		for _, claim := range []string{"sub", "oid"} {
			subject, _ := routing[claim].(string)
			if subject == "" {
				continue
			}
			b, err := f.Bindings.FindBySubject(ctx, tenantID, issuer, claim, subject)
			if errors.Is(err, agentfederation.ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, "", fmt.Errorf("agent identity bindings unavailable")
			}
			if candidate != nil {
				return nil, "", fmt.Errorf("token matches more than one agent identity binding")
			}
			bound := b
			candidate = &bound
			matchedTenant = tenantID
		}
	}
	return candidate, matchedTenant, nil
}

func agentIdentityConfig(b agentfederation.Binding) (agentidentity.Config, error) {
	u, err := url.Parse(b.Subject)
	if err != nil {
		return agentidentity.Config{}, err
	}
	cfg := agentidentity.Config{Issuer: b.Issuer, Audience: b.Audience, TrustDomain: u.Host, AllowedSubjects: []string{b.Subject}, BindingMode: agentidentity.UnboundAllowed}
	if !strings.HasSuffix(b.Issuer, "/"+u.Host) {
		return agentidentity.Config{}, fmt.Errorf("agent identity binding issuer and trust domain disagree")
	}
	return cfg, cfg.Validate()
}
