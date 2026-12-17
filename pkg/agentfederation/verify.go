package agentfederation

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/internal/tokencheck"
)

// Check names, in evaluation order. They are part of the API contract.
const (
	CheckTokenShape        = "token_shape"
	CheckIssuer            = "issuer"
	CheckSignature         = "signature"
	CheckAudience          = "audience"
	CheckLifetime          = "lifetime"
	CheckSubject           = "subject"
	CheckRequiredClaims    = "required_claims"
	CheckProofOfPossession = "proof_of_possession"
	CheckBinding           = "binding"
)

// CheckStatus is the outcome of one check.
type CheckStatus = tokencheck.Status

const (
	StatusPass    = tokencheck.StatusPass
	StatusFail    = tokencheck.StatusFail
	StatusSkipped = tokencheck.StatusSkipped
)

// Check is one verification step. Reasons never contain the token and only
// echo issuer, subject and audience values, never arbitrary claim values.
type Check = tokencheck.Check

// BindingRef identifies the binding a token was evaluated against.
type BindingRef struct {
	ClientID string `json:"client_id"`
	ID       string `json:"id"`
	Preset   string `json:"preset"`
}

// Result is the ordered outcome of a verification. Claims is never serialised.
type Result struct {
	Valid    bool        `json:"valid"`
	Checks   []Check     `json:"checks"`
	Issuer   string      `json:"issuer,omitempty"`
	Subject  string      `json:"subject,omitempty"`
	Audience []string    `json:"audience,omitempty"`
	Binding  *BindingRef `json:"binding,omitempty"`
	// ActorSubject is the agent actor subject the token authenticates as.
	ActorSubject string `json:"actor_subject,omitempty"`

	claims  map[string]any
	binding *Binding
}

// VerifiedClaims returns signature-verified claims only when every check passed.
func (r *Result) VerifiedClaims() map[string]any {
	if r == nil || !r.Valid {
		return nil
	}
	return r.claims
}

// MatchedBinding returns the binding a valid result matched.
func (r *Result) MatchedBinding() *Binding {
	if r == nil || !r.Valid {
		return nil
	}
	return r.binding
}

// Failed returns the first failing check, if any.
func (r *Result) Failed() *Check {
	for i := range r.Checks {
		if r.Checks[i].Status != StatusPass {
			return &r.Checks[i]
		}
	}
	return nil
}

// SignatureVerifier verifies a JWS against pinned keys and returns its claims
// without applying issuer, audience, subject or lifetime policy.
type SignatureVerifier = tokencheck.SignatureVerifier

// KeyResolver returns the signature verifier for a binding's JWKS. It must
// honour the operator's outbound endpoint policy.
type KeyResolver interface {
	ForBinding(context.Context, Binding) (SignatureVerifier, error)
}

// BindingFinder locates bindings within one tenant.
type BindingFinder interface {
	FindBySubject(ctx context.Context, issuer, claim, subject string) (Binding, error)
	ByIssuer(ctx context.Context, issuer string) ([]Binding, error)
}

// Agent is the registry view the engine needs.
type Agent struct {
	ClientID     string
	Active       bool
	ActorSubject string
}

type tenantContextKey struct{}

// WithTenant binds the target tenant ID to ctx for tenant-scoped AgentLookup checks.
func WithTenant(ctx context.Context, tenant string) context.Context {
	if tenant == "" {
		return ctx
	}
	return context.WithValue(ctx, tenantContextKey{}, tenant)
}

// TenantFromContext extracts a tenant ID bound via WithTenant.
func TenantFromContext(ctx context.Context) (string, bool) {
	if ctx == nil {
		return "", false
	}
	t, ok := ctx.Value(tenantContextKey{}).(string)
	return t, ok && t != ""
}

// AgentLookup returns the registered agent or ErrNotFound.
type AgentLookup func(context.Context, string) (Agent, error)

// Engine evaluates presented tokens against bindings.
type Engine struct {
	Keys   KeyResolver
	Agents AgentLookup
	Now    func() time.Time
	// Skew tolerated for nbf and iat (not for exp). Defaults to 30s.
	Skew time.Duration
}

// Input selects the binding: Pinned evaluates against one specific binding;
// otherwise Finder looks the binding up from the token's issuer and subject.
type Input struct {
	Token  string
	Pinned *Binding
	Finder BindingFinder
	// Tenant identifies the tenant being authenticated or verified so AgentLookup
	// can enforce tenant ownership consistently across dry-run and live paths.
	Tenant string
	// Live is set on the authentication path: a certificate-bound token must
	// then be checked by the caller against the request's mTLS certificate.
	Live bool
}

const maxTokenBytes = 64 << 10

var subjectClaims = []string{"sub", "oid"}

type parsedToken struct {
	alg, typ string
	claims   map[string]any
}

// presetLifetimeProblem applies a preset's maximum lifetime, read from the
// preset now (nothing is stored with the binding): iat must be present and
// numeric, and exp - iat at most the limit. Both values are the token's, so
// no clock skew applies. Presets without a limit return "".
func presetLifetimeProblem(presetID string, claims map[string]any, exp int64) string {
	preset, ok := Lookup(presetID)
	if !ok || preset.maxLifetime <= 0 {
		return ""
	}
	limit := int64(preset.maxLifetime / time.Second)
	iat, ok := tokencheck.Numeric(claims["iat"])
	if _, present := claims["iat"]; !present || !ok {
		return fmt.Sprintf("token has no numeric iat claim; preset %s requires one and allows a lifetime (exp - iat) of at most %d seconds", presetID, limit)
	}
	// Compared as iat < exp - limit: exp has passed the expiry check, so this
	// cannot overflow, where exp - iat could for a very negative iat.
	if iat < exp-limit {
		return fmt.Sprintf("token lifetime (exp - iat) is more than %d seconds; preset %s allows at most %d seconds", limit, presetID, limit)
	}
	return ""
}

// unsupportedAlgorithm is the token shape problem for an alg outside
// algorithms, naming the ones that would be accepted.
func unsupportedAlgorithm(alg string, algorithms []string) string {
	if len(alg) > 16 {
		alg = alg[:16]
	}
	return fmt.Sprintf("JWT algorithm %q is not supported; request an %s token", alg, AlgorithmList(algorithms))
}

// parseToken checks the compact JWS shape and that its alg is one of
// algorithms (compared exactly). With algorithms nil the alg is not checked
// here: the caller checks it once it knows which binding the token is for.
func parseToken(token string, algorithms []string) (parsedToken, string) {
	if token == "" {
		return parsedToken{}, "no token was supplied"
	}
	if len(token) > maxTokenBytes {
		return parsedToken{}, "token exceeds the 64 KiB limit"
	}
	if strings.ContainsAny(token, " \t\r\n\x00") {
		return parsedToken{}, "token contains whitespace; supply the compact JWT only (without a Bearer prefix)"
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		if len(parts) == 5 {
			return parsedToken{}, "token is a JWE (5 segments); AIPlex requires a signed JWT (JWS) with 3 segments"
		}
		return parsedToken{}, fmt.Sprintf("token has %d dot-separated segments; a signed JWT has 3", len(parts))
	}
	rawHeader, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return parsedToken{}, "JWT header is not base64url (unpadded)"
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
		Typ string `json:"typ"`
	}
	if json.Unmarshal(rawHeader, &header) != nil {
		return parsedToken{}, "JWT header is not a JSON object"
	}
	if algorithms != nil && !slices.Contains(algorithms, header.Alg) {
		return parsedToken{}, unsupportedAlgorithm(header.Alg, algorithms)
	}
	if header.Kid == "" {
		return parsedToken{}, "JWT header has no key ID (kid)"
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return parsedToken{}, "JWT payload is not base64url (unpadded)"
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.UseNumber()
	var claims map[string]any
	if decoder.Decode(&claims) != nil || claims == nil {
		return parsedToken{}, "JWT payload is not a JSON object"
	}
	if decoder.Decode(new(any)) != io.EOF {
		return parsedToken{}, "JWT payload has trailing data"
	}
	if _, err := base64.RawURLEncoding.DecodeString(parts[2]); err != nil || parts[2] == "" {
		return parsedToken{}, "JWT signature segment is empty or not base64url"
	}
	return parsedToken{alg: header.Alg, typ: header.Typ, claims: claims}, ""
}

// target is the binding as the shared checks see it.
func (b *Binding) target() tokencheck.Target {
	return tokencheck.Target{Noun: "binding", Label: b.ClientID + "/" + b.ID, Issuer: b.Issuer, Audience: b.Audience, JWKSURL: b.JWKSURL, RequiredClaims: b.RequiredClaims}
}

// checkOrder is the evaluation order of the checks.
var checkOrder = []string{CheckTokenShape, CheckIssuer, CheckSignature, CheckAudience, CheckLifetime, CheckSubject, CheckRequiredClaims, CheckProofOfPossession, CheckBinding}

// Evaluate runs every check in order and never returns or logs the token.
func (e *Engine) Evaluate(ctx context.Context, in Input) *Result {
	ev := tokencheck.New(e.Now, e.Skew, checkOrder)
	res := &Result{}
	defer func() { res.Checks = ev.Checks }()

	// 1. Token shape.
	// The alg is checked below, once the binding is known, so that the hint
	// names the algorithms that binding's preset accepts.
	parsed, problem := parseToken(in.Token, nil)
	if problem != "" {
		ev.Add(CheckTokenShape, StatusFail, problem)
		ev.SkipFrom(1, "token could not be parsed")
		return res
	}
	ev.Claims = parsed.claims
	issuer := tokencheck.StringClaim(ev.Claims, "iss")
	res.Issuer, res.Audience = tokencheck.Clip(issuer), tokencheck.EchoAudiences(ev.Claims["aud"])

	candidate, reference, selectionProblem := selectBinding(ctx, in, issuer, ev.Claims)
	// 1 (continued). An alg no preset accepts fails the token shape check. The
	// hint names what the binding's preset accepts; with no binding, the
	// list every preset but branchyard accepts, so no binding that cannot
	// use EdDSA is told to request it.
	if !slices.Contains(tokenAlgorithms, parsed.alg) {
		accepted := supportedAlgorithms
		if reference != nil {
			if algorithms, ok := PresetAlgorithms(reference.Preset); ok {
				accepted = algorithms
			}
		}
		ev.Add(CheckTokenShape, StatusFail, unsupportedAlgorithm(parsed.alg, accepted))
		ev.SkipFrom(1, "token could not be parsed")
		res.Issuer, res.Audience = "", nil
		return res
	}
	ev.Add(CheckTokenShape, StatusPass, tokencheck.TokenShapePassed(parsed.alg))
	if candidate != nil {
		res.Binding = &BindingRef{ClientID: candidate.ClientID, ID: candidate.ID, Preset: candidate.Preset}
	}
	subjectClaim := "sub"
	if reference != nil {
		subjectClaim = reference.SubjectClaim
	}
	res.Subject = tokencheck.Clip(tokencheck.StringClaim(ev.Claims, subjectClaim))

	// 2. Issuer.
	var target *tokencheck.Target
	if reference != nil {
		t := reference.target()
		target = &t
	}
	ev.CheckIssuer(CheckIssuer, issuer, selectionProblem, "agent identity binding", target)
	if reference == nil {
		ev.SkipFrom(2, "no binding to evaluate against")
		return res
	}

	// 3. Signature. The preset's algorithms are also the verifier's
	// allow-list (the key resolver builds it from the same preset); a
	// mismatch is reported here first.
	algorithms, knownPreset := PresetAlgorithms(reference.Preset)
	switch {
	case !knownPreset:
		ev.FailSignature(CheckSignature, fmt.Sprintf("binding preset %q is unknown, so no algorithm is accepted", tokencheck.Clip(reference.Preset)))
	case !slices.Contains(algorithms, parsed.alg):
		ev.FailSignature(CheckSignature, fmt.Sprintf("token is signed %s; preset %s accepts %s only", parsed.alg, reference.Preset, AlgorithmList(algorithms)))
	default:
		var resolve func(context.Context) (SignatureVerifier, error)
		if e.Keys != nil {
			resolve = func(ctx context.Context) (SignatureVerifier, error) { return e.Keys.ForBinding(ctx, *reference) }
		}
		ev.CheckSignature(ctx, CheckSignature, in.Token, *target, resolve)
	}

	// 4. Audience and 5. lifetime, with the preset's maximum lifetime.
	ev.CheckAudience(CheckAudience, *target)
	ev.CheckLifetime(CheckLifetime, func(claims map[string]any, exp int64) string {
		return presetLifetimeProblem(reference.Preset, claims, exp)
	})

	// 6. Subject.
	unverified := ev.Unverified()
	subject := tokencheck.StringClaim(ev.Claims, reference.SubjectClaim)
	switch {
	case subject == "":
		ev.Add(CheckSubject, StatusFail, fmt.Sprintf("token has no %s claim", reference.SubjectClaim)+unverified)
	case candidate == nil:
		ev.Add(CheckSubject, StatusFail, fmt.Sprintf("no binding for issuer %q pins %s %q (closest binding: %s/%s expects %q)", tokencheck.Clip(issuer), reference.SubjectClaim, tokencheck.Clip(subject), reference.ClientID, reference.ID, reference.Subject)+unverified)
	case subject != reference.Subject:
		ev.Add(CheckSubject, StatusFail, fmt.Sprintf("token %s %q does not exactly match the binding subject %q", reference.SubjectClaim, tokencheck.Clip(subject), reference.Subject)+unverified)
	default:
		ev.Add(CheckSubject, StatusPass, fmt.Sprintf("%s %q matches", reference.SubjectClaim, reference.Subject)+unverified)
	}

	// 7. Required claims. Values are never echoed.
	ev.CheckRequiredClaims(CheckRequiredClaims, *target)

	// 8. Proof of possession.
	if _, bound := ev.Claims["cnf"]; !bound {
		ev.Add(CheckProofOfPossession, StatusPass, "bearer token (no cnf confirmation claim)")
	} else if reference.Preset == PresetGCPAgentIdentity {
		if in.Live {
			ev.Add(CheckProofOfPossession, StatusPass, "certificate-bound token; the caller verifies the mTLS certificate binding")
		} else {
			ev.Add(CheckProofOfPossession, StatusPass, "certificate-bound token; live requests must present the bound client certificate over mTLS")
		}
	} else {
		ev.Add(CheckProofOfPossession, StatusFail, "token carries a cnf confirmation claim, which this preset cannot verify; request a bearer token")
	}

	// 9. Binding and agent.
	status, reason, actor := e.checkAgent(ctx, in, candidate)
	ev.Add(CheckBinding, status, reason)
	res.ActorSubject = actor

	res.Valid = ev.AllPassed()
	if res.Valid {
		res.claims = ev.Verified
		res.binding = candidate
	}
	return res
}

// selectBinding selects the binding: pinned, or by (issuer, subject claim).
// candidate is the exact match; reference is the binding used to explain a
// failure (the candidate, or another binding of the same issuer). A store
// failure or more than one match is reported through problem so callers
// fail closed.
func selectBinding(ctx context.Context, in Input, issuer string, claims map[string]any) (candidate, reference *Binding, problem string) {
	if in.Pinned != nil {
		candidate = in.Pinned
	} else if in.Finder != nil && issuer != "" {
		var matches []Binding
		for _, claim := range subjectClaims {
			value := tokencheck.StringClaim(claims, claim)
			if value == "" {
				continue
			}
			b, err := in.Finder.FindBySubject(ctx, issuer, claim, value)
			if err == nil {
				matches = append(matches, b)
			} else if !errors.Is(err, ErrNotFound) {
				problem = "binding store unavailable"
			}
		}
		if len(matches) > 1 {
			problem = fmt.Sprintf("token matches %d bindings (%s/%s and %s/%s); remove one so the subject is unambiguous", len(matches), matches[0].ClientID, matches[0].ID, matches[1].ClientID, matches[1].ID)
		} else if len(matches) == 1 {
			candidate = &matches[0]
		}
	}
	reference = candidate
	if reference == nil && in.Finder != nil && issuer != "" && problem == "" {
		if same, err := in.Finder.ByIssuer(ctx, issuer); err == nil && len(same) > 0 {
			reference = &same[0]
		}
	}
	return candidate, reference, problem
}

// checkAgent is the binding check: the candidate binding must be enabled and
// name a registered, active agent. actor is the agent's actor subject when
// the check passes.
func (e *Engine) checkAgent(ctx context.Context, in Input, candidate *Binding) (status CheckStatus, reason, actor string) {
	switch {
	case candidate == nil:
		return StatusFail, "no agent identity binding matches this issuer and subject", ""
	case candidate.Disabled:
		return StatusFail, fmt.Sprintf("binding %s/%s is disabled", candidate.ClientID, candidate.ID), ""
	case e.Agents == nil:
		return StatusFail, "agent registry is not configured", ""
	}
	agentCtx := ctx
	if in.Tenant != "" {
		agentCtx = WithTenant(ctx, in.Tenant)
	}
	agent, err := e.Agents(agentCtx, candidate.ClientID)
	switch {
	case errors.Is(err, ErrNotFound):
		return StatusFail, fmt.Sprintf("binding %s/%s references agent %q, which is not registered", candidate.ClientID, candidate.ID, candidate.ClientID), ""
	case err != nil:
		return StatusFail, "agent registry unavailable", ""
	case !agent.Active || agent.ActorSubject == "":
		return StatusFail, fmt.Sprintf("agent %q is not active", candidate.ClientID), ""
	}
	return StatusPass, fmt.Sprintf("authenticates as agent %q via binding %s", candidate.ClientID, candidate.ID), agent.ActorSubject
}
