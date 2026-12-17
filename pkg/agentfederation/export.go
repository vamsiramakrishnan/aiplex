package agentfederation

import (
	"slices"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/internal/tokencheck"
)

// The helpers below expose the token parsing and strict-value rules of the
// agent identity engine so sibling federation packages (user identity
// providers) apply exactly the same rules instead of re-implementing them.

// ParseCompactJWT parses an unverified compact JWS (RS256/ES256/ES384 with a key ID)
// and returns its payload claims with numbers as json.Number. problem is
// non-empty, and safe to show, when the token is not acceptable.
func ParseCompactJWT(token string) (claims map[string]any, alg, problem string) {
	parsed, problem := parseToken(token, supportedAlgorithms)
	return parsed.claims, parsed.alg, problem
}

// Audiences returns the string audiences of an aud claim (string or array).
func Audiences(raw any) []string { return tokencheck.Audiences(raw) }

// NumericDate reads a numeric date claim.
func NumericDate(raw any) (int64, bool) { return tokencheck.Numeric(raw) }

// Clip bounds echoed identity values.
func Clip(s string) string { return tokencheck.Clip(s) }

// Contains reports whether values includes v.
func Contains(values []string, v string) bool { return slices.Contains(values, v) }

// ExactValue rejects empty, padded, over-long or wildcard values.
func ExactValue(label, value string) error { return exactValue(label, value) }

// ValidAudience requires an explicit, wildcard-free audience.
func ValidAudience(aud string) error { return validAudience(aud) }

// ValidHTTPSURL requires an exact https URL without credentials, query or fragment.
func ValidHTTPSURL(raw, label string, issuer bool) error { return validHTTPSURL(raw, label, issuer) }

// ValidClaimName reports whether name is an acceptable, non-reserved claim name.
func ValidClaimName(name string) bool { return claimName.MatchString(name) && !reservedClaims[name] }

// ValidBranchyardTenant reports whether the branchyard preset accepts tenant.
func ValidBranchyardTenant(tenant string) bool { return branchyardTenant.MatchString(tenant) }

// ShellQuote single-quotes a value for POSIX shells.
func ShellQuote(s string) string { return shellQuote(s) }

// JSONString quotes a value for embedding in rendered JSON or YAML.
func JSONString(s string) string { return jsonString(s) }

// LifetimeProblem applies the exp/nbf/iat policy shared by federation engines.
// It returns a non-empty problem when the token is outside its validity window,
// otherwise the expiry.
func LifetimeProblem(claims map[string]any, now time.Time, skew time.Duration) (problem string, exp int64) {
	return tokencheck.LifetimeProblem(claims, now, skew)
}
