package userfederation

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/vamsiramakrishnan/aiplex/pkg/agentfederation"
	"github.com/vamsiramakrishnan/aiplex/pkg/directory"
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
	CheckClient            = "client"
	CheckGroups            = "groups"
	CheckProvider          = "provider"
)

// Check statuses are shared with agent identity verification.
type CheckStatus = agentfederation.CheckStatus

const (
	StatusPass    = agentfederation.StatusPass
	StatusFail    = agentfederation.StatusFail
	StatusSkipped = agentfederation.StatusSkipped
)

// Check is one verification step. Reasons never contain the token and only
// echo issuer, subject and audience values, never arbitrary claim values.
type Check = agentfederation.Check

// SignatureVerifier verifies a JWS against pinned keys without applying policy.
type SignatureVerifier = agentfederation.SignatureVerifier

// KeyResolver returns the signature verifier for a provider's JWKS. It must
// honour the operator's outbound endpoint policy.
type KeyResolver interface {
	ForProvider(context.Context, Provider) (SignatureVerifier, error)
}

// DirectoryLookup carries the verified facts a directory lookup may use.
type DirectoryLookup struct {
	// Subject is the verified immutable subject (sub or oid).
	Subject string
	// Email is the verified email (email claim with email_verified true), or "".
	Email string
}

// DirectoryResolver resolves a verified user's groups through the provider's
// directory. It returns an Available view, or an error whose message is safe
// to show to an operator (no directory bodies, no credentials).
type DirectoryResolver interface {
	ResolveGroups(ctx context.Context, tenant string, p Provider, lookup DirectoryLookup, now time.Time) (Groups, error)
}

// ProviderFinder locates providers within one tenant.
type ProviderFinder interface {
	ByIssuer(ctx context.Context, issuer string) ([]Provider, error)
}

// ProviderRef identifies the provider a token was evaluated against.
type ProviderRef struct {
	ID     string `json:"id"`
	Preset string `json:"preset"`
}

// Result is the ordered outcome of a verification. Claims are never serialised.
type Result struct {
	Valid    bool         `json:"valid"`
	Checks   []Check      `json:"checks"`
	Issuer   string       `json:"issuer,omitempty"`
	Subject  string       `json:"subject,omitempty"`
	Audience []string     `json:"audience,omitempty"`
	Provider *ProviderRef `json:"provider,omitempty"`
	// GroupsAvailable is true only for a valid token whose pinned claim carried a
	// well-formed list. Groups is then the verified list (possibly empty);
	// otherwise Groups is omitted and GroupsNote says why. Unavailable is not empty.
	GroupsAvailable bool      `json:"groups_available"`
	Groups          *[]string `json:"groups,omitempty"`
	GroupsNote      string    `json:"groups_note,omitempty"`
	// GroupsSource says where the groups came from: "token",
	// "directory:<kind>" or "unavailable".
	GroupsSource string `json:"groups_source,omitempty"`
	// ClientID is the verified client application the token was issued to
	// (from the provider's client_claim); empty when not configured or absent.
	ClientID string `json:"client_id,omitempty"`
	// Email is the verified email claim, preserved ONLY when email_verified == true.
	Email string `json:"email,omitempty"`
	// DisplayName is the bounded printable verified name claim (<= 256 bytes).
	DisplayName string `json:"display_name,omitempty"`
	// HostedDomain is the verified hd claim when present and well-formed.
	HostedDomain string `json:"hosted_domain,omitempty"`

	claims   map[string]any
	provider *Provider
	subject  string
	groups   Groups
	client   string
}

// VerifiedClaims returns signature-verified claims only when every check passed.
func (r *Result) VerifiedClaims() map[string]any {
	if r == nil || !r.Valid {
		return nil
	}
	return r.claims
}

// MatchedProvider returns the provider a valid result matched.
func (r *Result) MatchedProvider() *Provider {
	if r == nil || !r.Valid {
		return nil
	}
	return r.provider
}

// VerifiedSubject returns the immutable subject of a valid result.
func (r *Result) VerifiedSubject() string {
	if r == nil || !r.Valid {
		return ""
	}
	return r.subject
}

// VerifiedGroups returns the group view of a valid result.
func (r *Result) VerifiedGroups() Groups {
	if r == nil || !r.Valid {
		return Groups{}
	}
	return r.groups
}

// VerifiedClient returns the verified client application of a valid result.
func (r *Result) VerifiedClient() string {
	if r == nil || !r.Valid {
		return ""
	}
	return r.client
}

// VerifiedEmail returns the verified email address of a valid result when
// email_verified == true was explicitly proven in the verified claims.
func (r *Result) VerifiedEmail() string {
	if r == nil || !r.Valid {
		return ""
	}
	return r.Email
}

// VerifiedDisplayName returns the bounded printable name claim of a valid result.
func (r *Result) VerifiedDisplayName() string {
	if r == nil || !r.Valid {
		return ""
	}
	return r.DisplayName
}

// VerifiedHostedDomain returns the verified hd claim of a valid result.
func (r *Result) VerifiedHostedDomain() string {
	if r == nil || !r.Valid {
		return ""
	}
	return r.HostedDomain
}

// Failed returns the first failing check, if any.
func (r *Result) Failed() *Check {
	for i := range r.Checks {
		if r.Checks[i].Status == StatusFail {
			return &r.Checks[i]
		}
	}
	return nil
}

// Engine evaluates presented tokens against providers.
type Engine struct {
	Keys KeyResolver
	// Directory resolves groups for providers with a directory block. Without
	// it such providers report groups as unavailable.
	Directory DirectoryResolver
	Now       func() time.Time
	// Skew tolerated for nbf and iat (not for exp). Defaults to 30s.
	Skew time.Duration
}

// Input selects the provider: Pinned evaluates against one provider; otherwise
// Finder selects it from the token's issuer and audience.
type Input struct {
	Token  string
	Pinned *Provider
	Finder ProviderFinder
	Live   bool
	// Tenant is the AIPlex tenant the provider belongs to (directory lookups).
	Tenant string
}

// SelectProvider picks, among the providers of an issuer, the one whose audience
// the (unverified) token names. candidate is the exact match; reference is the
// provider used to explain a failure. More than one audience match is ambiguous
// and reported through problem so callers fail closed.
func SelectProvider(providers []Provider, issuer string, aud any) (candidate, reference *Provider, problem string) {
	auds := agentfederation.Audiences(aud)
	var matches []int
	for i := range providers {
		if providers[i].Issuer == issuer && agentfederation.Contains(auds, providers[i].Audience) {
			matches = append(matches, i)
		}
	}
	switch {
	case len(matches) > 1:
		return nil, nil, fmt.Sprintf("token matches %d user identity providers (%s and %s); remove one so the audience is unambiguous", len(matches), providers[matches[0]].ID, providers[matches[1]].ID)
	case len(matches) == 1:
		p := providers[matches[0]]
		return &p, &p, ""
	}
	for i := range providers {
		if providers[i].Issuer == issuer {
			p := providers[i]
			return nil, &p, ""
		}
	}
	return nil, nil, ""
}

// target is the provider as the shared checks see it.
func (p *Provider) target() tokencheck.Target {
	return tokencheck.Target{Noun: "provider", Label: p.ID, Issuer: p.Issuer, Audience: p.Audience, JWKSURL: p.JWKSURL, RequiredClaims: p.RequiredClaims}
}

// checkOrder is the evaluation order of the checks.
var checkOrder = []string{CheckTokenShape, CheckIssuer, CheckSignature, CheckAudience, CheckLifetime, CheckSubject, CheckRequiredClaims, CheckProofOfPossession, CheckClient, CheckGroups, CheckProvider}

// Evaluate runs every check in order and never returns or logs the token.
func (e *Engine) Evaluate(ctx context.Context, in Input) *Result {
	ev := tokencheck.New(e.Now, e.Skew, checkOrder)
	res := &Result{}
	defer func() { res.Checks = ev.Checks }()

	// 1. Token shape.
	claims, alg, problem := agentfederation.ParseCompactJWT(in.Token)
	if problem != "" {
		ev.Add(CheckTokenShape, StatusFail, problem)
		ev.SkipFrom(1, "token could not be parsed")
		return res
	}
	ev.Add(CheckTokenShape, StatusPass, tokencheck.TokenShapePassed(alg))
	ev.Claims = claims
	issuer := tokencheck.StringClaim(claims, "iss")
	res.Issuer, res.Audience = tokencheck.Clip(issuer), tokencheck.EchoAudiences(claims["aud"])

	var candidate, reference *Provider
	var selectionProblem string
	if in.Pinned != nil {
		candidate, reference = in.Pinned, in.Pinned
	} else if in.Finder != nil && issuer != "" {
		providers, err := in.Finder.ByIssuer(ctx, issuer)
		if err != nil {
			selectionProblem = "user identity provider store unavailable"
		} else {
			candidate, reference, selectionProblem = SelectProvider(providers, issuer, claims["aud"])
		}
	}
	if candidate != nil {
		res.Provider = &ProviderRef{ID: candidate.ID, Preset: candidate.Preset}
	}
	subjectClaim := "sub"
	if reference != nil {
		subjectClaim = reference.SubjectClaim
	}
	res.Subject = tokencheck.Clip(tokencheck.StringClaim(claims, subjectClaim))

	// 2. Issuer.
	var target *tokencheck.Target
	if reference != nil {
		t := reference.target()
		target = &t
	}
	ev.CheckIssuer(CheckIssuer, issuer, selectionProblem, "user identity provider", target)
	if reference == nil || selectionProblem != "" || reference.Issuer != issuer {
		ev.SkipFrom(2, "no provider to evaluate against")
		return res
	}

	// 3. Signature, 4. audience and 5. lifetime.
	var resolve func(context.Context) (SignatureVerifier, error)
	if e.Keys != nil {
		resolve = func(ctx context.Context) (SignatureVerifier, error) { return e.Keys.ForProvider(ctx, *reference) }
	}
	ev.CheckSignature(ctx, CheckSignature, in.Token, *target, resolve)
	ev.CheckAudience(CheckAudience, *target)
	ev.CheckLifetime(CheckLifetime, nil)

	// 6. Subject: any user of the issuer, identified by the immutable claim.
	unverified := ev.Unverified()
	subject := tokencheck.StringClaim(ev.Claims, reference.SubjectClaim)
	switch {
	case subject == "":
		ev.Add(CheckSubject, StatusFail, fmt.Sprintf("token has no %s claim", reference.SubjectClaim)+unverified)
	case agentfederation.ExactValue("subject", subject) != nil:
		ev.Add(CheckSubject, StatusFail, fmt.Sprintf("token %s claim is not a bounded identifier", reference.SubjectClaim)+unverified)
	default:
		ev.Add(CheckSubject, StatusPass, fmt.Sprintf("%s %q identifies the user", reference.SubjectClaim, tokencheck.Clip(subject))+unverified)
	}

	// 7. Required claims (tenant pinning such as hd or tid). Values are never echoed.
	ev.CheckRequiredClaims(CheckRequiredClaims, *target)

	// 8. Proof of possession: user tokens are bearer tokens.
	if _, bound := ev.Claims["cnf"]; bound {
		ev.Add(CheckProofOfPossession, StatusFail, "token carries a cnf confirmation claim, which user identity providers cannot verify; request a bearer token")
	} else {
		ev.Add(CheckProofOfPossession, StatusPass, "bearer token (no cnf confirmation claim)")
	}

	// 9. Client application. Only the verified claim is ever carried.
	client := checkClient(ev, reference)

	// 10. Groups. Everything so far must hold before groups are read from
	// claims. Unavailable groups do not fail authentication: they are simply
	// absent, so every group-based rule fails closed.
	var groups Groups
	if !ev.AllPassed() {
		ev.Add(CheckGroups, StatusSkipped, "groups are read only from a fully verified token")
	} else {
		groups = e.groups(ctx, in.Tenant, reference, candidate, ev.Claims, subject)
		switch {
		case groups.Available && groups.Source == GroupSourceToken:
			ev.Add(CheckGroups, StatusPass, fmt.Sprintf("source token: %d group(s) read from verified claim %q", len(groups.List), reference.GroupClaim))
		case groups.Available:
			ev.Add(CheckGroups, StatusPass, fmt.Sprintf("source %s: %d group(s) resolved transitively, observed %s, valid until %s", groups.Source, len(groups.List), groups.ObservedAt.UTC().Format(time.RFC3339), groups.ExpiresAt.UTC().Format(time.RFC3339)))
		default:
			ev.Add(CheckGroups, StatusSkipped, "source unavailable: "+groups.Reason)
		}
	}

	// 11. Provider.
	switch {
	case candidate == nil:
		ev.Add(CheckProvider, StatusFail, "no user identity provider matches this issuer and audience")
	case candidate.Disabled:
		ev.Add(CheckProvider, StatusFail, fmt.Sprintf("provider %s is disabled", candidate.ID))
	default:
		ev.Add(CheckProvider, StatusPass, fmt.Sprintf("authenticates as a workforce user via provider %s", candidate.ID))
	}

	res.Valid = ev.NoneFailed()
	if res.Valid {
		verified := ev.Verified
		res.claims, res.provider, res.subject, res.groups, res.client = verified, candidate, subject, groups, client
		res.ClientID = client
		res.GroupsSource = groups.Source
		res.Email = verifiedEmailClaim(verified)
		res.DisplayName = verifiedDisplayNameClaim(verified)
		res.HostedDomain = verifiedHostedDomainClaim(verified)
		if groups.Available {
			list := append([]string{}, groups.List...)
			res.GroupsAvailable, res.Groups = true, &list
		} else {
			res.GroupsNote = groups.Reason
		}
	}
	return res
}

// checkClient records the client application check and returns the verified
// client claim, or "".
func checkClient(ev *tokencheck.Evaluation, reference *Provider) string {
	if reference.ClientClaim == "" {
		ev.Add(CheckClient, StatusPass, "provider has no client_claim; requests are not attributed to a client application")
		return ""
	}
	unverified := ev.Unverified()
	raw, present := ev.Claims[reference.ClientClaim]
	value, isString := raw.(string)
	valid := present && isString && agentfederation.ExactValue("client", value) == nil
	switch {
	case len(reference.ClientIDs) > 0 && !valid:
		ev.Add(CheckClient, StatusFail, fmt.Sprintf("token has no usable %s claim, and provider %s accepts only its listed client_ids", reference.ClientClaim, reference.ID)+unverified)
	case len(reference.ClientIDs) > 0 && !slices.Contains(reference.ClientIDs, value):
		ev.Add(CheckClient, StatusFail, fmt.Sprintf("client application %q (claim %s) is not in the provider's client_ids", tokencheck.Clip(value), reference.ClientClaim)+unverified)
	case !valid:
		ev.Add(CheckClient, StatusPass, fmt.Sprintf("token has no usable %s claim; the request is not attributed to a client application", reference.ClientClaim)+unverified)
	default:
		ev.Add(CheckClient, StatusPass, fmt.Sprintf("issued to client application %q (claim %s)", tokencheck.Clip(value), reference.ClientClaim)+unverified)
	}
	if !valid {
		return ""
	}
	return value
}

func verifiedEmailClaim(claims map[string]any) string {
	verified, ok := claims["email_verified"].(bool)
	if !ok || !verified {
		return ""
	}
	email, ok := claims["email"].(string)
	if !ok || len(email) < 3 || len(email) > 254 || !utf8.ValidString(email) || strings.TrimSpace(email) != email {
		return ""
	}
	if strings.Count(email, "@") != 1 || strings.HasPrefix(email, "@") || strings.HasSuffix(email, "@") {
		return ""
	}
	for _, r := range email {
		if r <= 0x20 || r == 0x7f || unicode.IsControl(r) || unicode.IsSpace(r) {
			return ""
		}
	}
	return email
}

func verifiedDisplayNameClaim(claims map[string]any) string {
	raw, ok := claims["name"].(string)
	if !ok || !utf8.ValidString(raw) {
		return ""
	}
	name := strings.TrimSpace(raw)
	if name == "" || len(name) > 256 {
		return ""
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			return ""
		}
	}
	return name
}

func verifiedHostedDomainClaim(claims map[string]any) string {
	hd, ok := claims["hd"].(string)
	if !ok || hd == "" || !dnsDomain.MatchString(hd) {
		return ""
	}
	return hd
}

// groups computes the group view of a fully verified token: token groups, or
// the provider's directory when token groups are unavailable (mode fallback)
// or always (mode always). A directory failure leaves groups unavailable; it
// never falls back to an empty list, and in mode always never to token groups.
// Directory lookups use the engine clock, so dry-runs and live requests share
// one cache timeline.
func (e *Engine) groups(ctx context.Context, tenant string, reference, candidate *Provider, claims map[string]any, subject string) Groups {
	groups := ExtractGroups(claims, reference.Trust)
	if groups.Available {
		groups.Source = GroupSourceToken
	} else {
		groups.Source = GroupSourceUnavailable
	}
	dir := reference.Directory
	if dir == nil || (dir.Mode != directory.ModeAlways && groups.Available) {
		return groups
	}
	unavailable := func(reason string) Groups {
		return Groups{Source: GroupSourceUnavailable, Reason: reason}
	}
	source := GroupSourceDirectory(dir.Kind)
	switch {
	case candidate == nil || candidate.Disabled:
		return unavailable(source + " not consulted: no enabled provider matches this token")
	case e.Directory == nil:
		return unavailable(source + " lookups are not configured on this server")
	case tenant == "":
		return unavailable(source + " not consulted: tenant unknown")
	}
	lookup := DirectoryLookup{Subject: subject}
	if email := verifiedEmailClaim(claims); email != "" {
		lookup.Email = email
	}
	now := time.Now()
	if e.Now != nil {
		now = e.Now()
	}
	resolved, err := e.Directory.ResolveGroups(ctx, tenant, *candidate, lookup, now)
	if err != nil {
		return unavailable(source + " lookup failed: " + err.Error())
	}
	if !resolved.Available || resolved.List == nil {
		return unavailable(source + " returned no complete view")
	}
	resolved.Source = source
	return resolved
}
