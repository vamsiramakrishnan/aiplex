// Package tokencheck holds the check-by-check JWT evaluation steps that the
// agent identity engine (pkg/agentfederation) and the user identity engine
// (pkg/userfederation) share: the ordered check record, the issuer,
// signature, audience, lifetime and required-claims checks, and the bounded
// echo helpers. Each engine keeps its own provider or binding selection,
// subject, proof-of-possession and final checks, and decides validity itself.
//
// Every step fails closed: a missing key resolver, an unverifiable signature
// or a missing claim records a failing check. Reasons never contain the token
// and only echo issuer, subject and audience values (clipped), never
// arbitrary claim values.
package tokencheck

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

// Status is the outcome of one check.
type Status string

const (
	StatusPass    Status = "pass"
	StatusFail    Status = "fail"
	StatusSkipped Status = "skipped"
)

// Check is one verification step. Reasons never contain the token and only
// echo issuer, subject and audience values, never arbitrary claim values.
type Check struct {
	Name   string `json:"name"`
	Status Status `json:"status"`
	Reason string `json:"reason"`
}

// SignatureVerifier verifies a JWS against pinned keys and returns its claims
// without applying issuer, audience, subject or lifetime policy.
type SignatureVerifier interface {
	VerifySignature(context.Context, string) (map[string]any, error)
}

// DefaultSkew is the clock skew tolerated for nbf and iat (not for exp) when
// an engine sets none.
const DefaultSkew = 30 * time.Second

// unverifiedSuffix marks reasons computed from claims whose signature failed.
const unverifiedSuffix = " (claims not verified: signature check failed)"

// Target is the trust tuple a token is checked against: a user identity
// provider or an agent identity binding.
type Target struct {
	// Noun names the target in reasons: "provider" or "binding".
	Noun string
	// Label identifies the target in the issuer reason ("p1" or "client/b1").
	Label          string
	Issuer         string
	Audience       string
	JWKSURL        string
	RequiredClaims map[string]string
}

// Evaluation records the ordered checks of one token.
type Evaluation struct {
	Checks []Check
	// Now and Skew are the clock the lifetime check uses.
	Now  time.Time
	Skew time.Duration
	// Claims are the claims later checks read: the parsed, unverified claims
	// until the signature verifies, then the verified ones.
	Claims map[string]any
	// Verified is non-nil only once the signature check passed.
	Verified map[string]any

	order      []string
	unverified string
}

// New starts an evaluation whose checks run in order. now nil means the wall
// clock; skew 0 means DefaultSkew.
func New(now func() time.Time, skew time.Duration, order []string) *Evaluation {
	ev := &Evaluation{Now: time.Now(), Skew: skew, order: order}
	if now != nil {
		ev.Now = now()
	}
	if ev.Skew == 0 {
		ev.Skew = DefaultSkew
	}
	return ev
}

// Add records one check.
func (ev *Evaluation) Add(name string, status Status, reason string) {
	ev.Checks = append(ev.Checks, Check{Name: name, Status: status, Reason: reason})
}

// SkipFrom records every check from position from of the order as skipped.
func (ev *Evaluation) SkipFrom(from int, reason string) {
	for _, name := range ev.order[from:] {
		ev.Add(name, StatusSkipped, reason)
	}
}

// Unverified is the suffix to append to reasons computed from claims whose
// signature did not verify, or "".
func (ev *Evaluation) Unverified() string { return ev.unverified }

// AllPassed reports whether the signature verified and every check so far passed.
func (ev *Evaluation) AllPassed() bool {
	if ev.Verified == nil {
		return false
	}
	for _, c := range ev.Checks {
		if c.Status != StatusPass {
			return false
		}
	}
	return true
}

// NoneFailed reports whether the signature verified and no check failed
// (skipped checks are allowed).
func (ev *Evaluation) NoneFailed() bool {
	if ev.Verified == nil {
		return false
	}
	for _, c := range ev.Checks {
		if c.Status == StatusFail {
			return false
		}
	}
	return true
}

// TokenShapePassed is the reason of a passing token shape check.
func TokenShapePassed(alg string) string { return "compact " + alg + " JWS with a key ID" }

// EchoAudiences returns at most 8 clipped audiences of an aud claim, for
// display only.
func EchoAudiences(raw any) []string {
	out := Audiences(raw)
	for i := range out {
		out[i] = Clip(out[i])
	}
	if len(out) > 8 {
		out = out[:8]
	}
	return out
}

// CheckIssuer records the issuer check. untrusted names what would have to
// trust the issuer ("user identity provider"); ref nil means nothing does.
func (ev *Evaluation) CheckIssuer(name, issuer, selectionProblem, untrusted string, ref *Target) {
	switch {
	case issuer == "":
		ev.Add(name, StatusFail, "token has no iss claim")
	case selectionProblem != "":
		ev.Add(name, StatusFail, selectionProblem)
	case ref == nil:
		ev.Add(name, StatusFail, fmt.Sprintf("no %s in this tenant trusts issuer %q", untrusted, Clip(issuer)))
	case ref.Issuer != issuer:
		ev.Add(name, StatusFail, fmt.Sprintf("token issuer %q does not exactly match the %s issuer %q", Clip(issuer), ref.Noun, ref.Issuer))
	default:
		ev.Add(name, StatusPass, fmt.Sprintf("issuer %q matches %s %s", ref.Issuer, ref.Noun, ref.Label))
	}
}

// FailSignature records a failing signature check; later reasons say the
// claims they read were not verified.
func (ev *Evaluation) FailSignature(name, reason string) {
	ev.Add(name, StatusFail, reason)
	ev.unverified = unverifiedSuffix
}

// CheckSignature verifies token with the keys resolve returns for ref.
// resolve nil means signing key resolution is not configured. On success the
// verified claims replace Claims.
func (ev *Evaluation) CheckSignature(ctx context.Context, name, token string, ref Target, resolve func(context.Context) (SignatureVerifier, error)) {
	if resolve == nil {
		ev.FailSignature(name, "signing key resolution is not configured")
		return
	}
	verifier, err := resolve(ctx)
	if err != nil {
		ev.FailSignature(name, "signing keys unavailable for "+ref.JWKSURL+": "+err.Error())
		return
	}
	verified, err := verifier.VerifySignature(ctx, token)
	if err != nil {
		ev.FailSignature(name, err.Error()+" (keys from "+ref.JWKSURL+")")
		return
	}
	ev.Add(name, StatusPass, "signature verified with a key from "+ref.JWKSURL)
	ev.Verified = verified
	ev.Claims = verified
}

// CheckAudience records whether the token's aud includes ref's audience.
func (ev *Evaluation) CheckAudience(name string, ref Target) {
	auds := Audiences(ev.Claims["aud"])
	switch {
	case slices.Contains(auds, ref.Audience):
		ev.Add(name, StatusPass, fmt.Sprintf("audience includes %q", ref.Audience)+ev.unverified)
	case len(auds) == 0:
		ev.Add(name, StatusFail, fmt.Sprintf("token has no aud claim; request it with audience %q", ref.Audience)+ev.unverified)
	default:
		shown := make([]string, 0, len(auds))
		for i, a := range auds {
			if i == 4 {
				break
			}
			shown = append(shown, fmt.Sprintf("%q", Clip(a)))
		}
		ev.Add(name, StatusFail, fmt.Sprintf("token audience [%s] does not include the %s audience %q", strings.Join(shown, ", "), ref.Noun, ref.Audience)+ev.unverified)
	}
}

// CheckLifetime applies LifetimeProblem, then extra (when set and the window
// holds) with the token's exp.
func (ev *Evaluation) CheckLifetime(name string, extra func(claims map[string]any, exp int64) string) {
	problem, exp := LifetimeProblem(ev.Claims, ev.Now, ev.Skew)
	if problem == "" && extra != nil {
		problem = extra(ev.Claims, exp)
	}
	if problem != "" {
		ev.Add(name, StatusFail, problem+ev.unverified)
		return
	}
	ev.Add(name, StatusPass, "token is within its validity window, expires "+time.Unix(exp, 0).UTC().Format(time.RFC3339)+ev.unverified)
}

// CheckRequiredClaims records whether every required claim of ref is present
// with exactly its value. Values are never echoed, only claim names.
func (ev *Evaluation) CheckRequiredClaims(name string, ref Target) {
	if len(ref.RequiredClaims) == 0 {
		ev.Add(name, StatusPass, ref.Noun+" requires no additional claims")
		return
	}
	names := make([]string, 0, len(ref.RequiredClaims))
	for claim := range ref.RequiredClaims {
		names = append(names, claim)
	}
	sort.Strings(names)
	var missing, mismatched []string
	for _, claim := range names {
		raw, ok := ev.Claims[claim]
		if !ok {
			missing = append(missing, claim)
			continue
		}
		value, isString := raw.(string)
		if n, isNumber := raw.(json.Number); isNumber {
			value, isString = n.String(), true
		}
		if !isString || value != ref.RequiredClaims[claim] {
			mismatched = append(mismatched, claim)
		}
	}
	if len(missing) == 0 && len(mismatched) == 0 {
		ev.Add(name, StatusPass, "required claims match: "+strings.Join(names, ", ")+ev.unverified)
		return
	}
	var parts []string
	if len(missing) > 0 {
		parts = append(parts, "missing: "+strings.Join(missing, ", "))
	}
	if len(mismatched) > 0 {
		parts = append(parts, "value differs from the "+ref.Noun+": "+strings.Join(mismatched, ", "))
	}
	ev.Add(name, StatusFail, "required claims not satisfied ("+strings.Join(parts, "; ")+")"+ev.unverified)
}

// StringClaim returns a string claim, or "".
func StringClaim(claims map[string]any, name string) string {
	s, _ := claims[name].(string)
	return s
}

// Audiences returns the string audiences of an aud claim (string or array).
func Audiences(raw any) []string {
	switch v := raw.(type) {
	case string:
		return []string{v}
	case []any:
		out := []string{}
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// Numeric reads a numeric date claim decoded as json.Number.
func Numeric(raw any) (int64, bool) {
	n, ok := raw.(json.Number)
	if !ok {
		return 0, false
	}
	if i, err := n.Int64(); err == nil {
		return i, true
	}
	f, err := n.Float64()
	if err != nil {
		return 0, false
	}
	return int64(f), true
}

// Clip bounds echoed identity values so a hostile token cannot inflate output.
func Clip(s string) string {
	if len(s) > 256 {
		return s[:256] + "…"
	}
	return s
}

// LifetimeProblem applies the exp/nbf/iat policy shared by federation engines.
// It returns a non-empty problem when the token is outside its validity window,
// otherwise the expiry.
func LifetimeProblem(claims map[string]any, now time.Time, skew time.Duration) (problem string, exp int64) {
	exp, hasExp := Numeric(claims["exp"])
	switch {
	case !hasExp:
		return "token has no numeric exp claim", 0
	case now.Unix() >= exp:
		return fmt.Sprintf("token expired %s ago (exp %s)", now.Sub(time.Unix(exp, 0)).Round(time.Second), time.Unix(exp, 0).UTC().Format(time.RFC3339)), exp
	}
	if raw, ok := claims["nbf"]; ok {
		nbf, valid := Numeric(raw)
		if !valid {
			return "nbf claim is not a number", exp
		} else if now.Add(skew).Unix() < nbf {
			return fmt.Sprintf("token is not valid until %s", time.Unix(nbf, 0).UTC().Format(time.RFC3339)), exp
		}
	}
	if raw, ok := claims["iat"]; ok {
		iat, valid := Numeric(raw)
		if !valid {
			return "iat claim is not a number", exp
		} else if now.Add(skew).Unix() < iat {
			return "token was issued in the future (check the workload's clock)", exp
		}
	}
	return "", exp
}
