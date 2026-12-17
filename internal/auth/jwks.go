package auth

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/sync/singleflight"

	"github.com/vamsiramakrishnan/aiplex/pkg/agentfederation"
)

// TokenVerifier is the authentication boundary. Implementations must verify the
// signature, issuer, audience and lifetime before returning any identity facts.
// Opaque Google OAuth access tokens require an appropriate adapter; they are not JWTs.
type TokenVerifier interface {
	Verify(context.Context, string) (map[string]any, error)
}

// JWKSConfig pins the issuer, resource audience and signing-key endpoint. The
// endpoint is configuration, never a URL taken from an unverified token.
type JWKSConfig struct {
	Issuer     string
	Audience   string
	JWKSURL    string
	HTTPClient *http.Client
	CacheTTL   time.Duration
	// Algorithms are the JWS algorithms this verifier accepts, each one of
	// jwsAlgorithms. Empty means RS256, ES256 and ES384 (EdDSA is accepted
	// only by a verifier that names it).
	Algorithms []string
}

const (
	maxJWTBytes  = 64 << 10
	maxJWKSBytes = 1 << 20
	// unknownKeyInterval is how old a still-valid key set must be before a
	// token naming a kid it lacks may fetch it again, and failedRefreshBackoff
	// how long a failed fetch blocks the next one.
	unknownKeyInterval   = time.Minute
	failedRefreshBackoff = time.Minute
	minRSAKeyBits        = 2048
	maxRSAKeyBits        = 4096
)

var (
	errInvalidSignature = errors.New("invalid JWT signature")
	errUnknownKey       = errors.New("unknown JWT signing key")
)

// JWKSVerifier verifies RS256, ES256, ES384 and EdDSA JWTs with cached public
// keys. golang-jwt checks the signature and the registered claims; go-jose
// decodes the published keys. Each algorithm is bound to one key type: RS256
// to RSA, ES256 to P-256, ES384 to P-384 and EdDSA to Ed25519. A verifier
// accepts only the algorithms its configuration names. Other signature
// algorithms can be supplied through TokenVerifier without changing WIF logic.
type JWKSVerifier struct {
	cfg        JWKSConfig
	algorithms []string
	accepted   string         // the algorithms, as named in errors
	parser     *jwt.Parser    // signature only
	validator  *jwt.Validator // issuer, audience, expiry and not-before
	refresh    singleflight.Group

	mu            sync.Mutex
	keys          map[string]signingKey // replaced whole, never modified
	refreshed     time.Time
	lastAttempt   time.Time
	refreshFailed bool
}

// signingKey is a published key and the one algorithm it may verify.
type signingKey struct {
	alg string
	key crypto.PublicKey
}

func NewJWKSVerifier(cfg JWKSConfig) (*JWKSVerifier, error) {
	if cfg.Issuer == "" || cfg.Audience == "" {
		return nil, fmt.Errorf("JWT issuer and audience are required")
	}
	endpoint, err := url.Parse(cfg.JWKSURL)
	if err != nil || endpoint.Host == "" || (endpoint.Scheme != "https" && !(endpoint.Scheme == "http" && (endpoint.Hostname() == "localhost" || endpoint.Hostname() == "127.0.0.1" || endpoint.Hostname() == "::1"))) {
		return nil, fmt.Errorf("JWKS endpoint must use HTTPS (HTTP permitted only on loopback)")
	}
	if endpoint.User != nil || endpoint.Fragment != "" {
		return nil, fmt.Errorf("invalid JWKS endpoint")
	}
	if cfg.CacheTTL == 0 {
		cfg.CacheTTL = time.Hour
	}
	if cfg.CacheTTL < time.Second || cfg.CacheTTL > 24*time.Hour {
		return nil, fmt.Errorf("JWKS cache TTL must be between one second and 24 hours")
	}
	algorithms := defaultJWSAlgorithms
	if len(cfg.Algorithms) > 0 {
		algorithms = nil
		for _, alg := range cfg.Algorithms {
			if !slices.Contains(jwsAlgorithms, alg) || slices.Contains(algorithms, alg) {
				return nil, fmt.Errorf("JWT algorithm %q is not supported or is listed twice", alg)
			}
			algorithms = append(algorithms, alg)
		}
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 5 * time.Second}
	}
	// Never follow redirects to an unpinned key service.
	client := *cfg.HTTPClient
	if client.Timeout == 0 || client.Timeout > 10*time.Second {
		client.Timeout = 5 * time.Second
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	cfg.HTTPClient = &client
	return &JWKSVerifier{
		cfg:        cfg,
		algorithms: algorithms,
		accepted:   agentfederation.AlgorithmList(algorithms),
		parser:     jwt.NewParser(jwt.WithValidMethods(algorithms), jwt.WithJSONNumber(), jwt.WithStrictDecoding(), jwt.WithoutClaimsValidation()),
		validator:  jwt.NewValidator(jwt.WithIssuer(cfg.Issuer), jwt.WithAudience(cfg.Audience), jwt.WithExpirationRequired(), jwt.WithLeeway(0)),
	}, nil
}

func (v *JWKSVerifier) Verify(ctx context.Context, token string) (map[string]any, error) {
	claims, err := v.VerifySignature(ctx, token)
	if err != nil {
		return nil, err
	}
	if err := v.checkClaims(claims); err != nil {
		return nil, err
	}
	return claims, nil
}

// checkClaims applies golang-jwt's issuer, audience, expiry and not-before
// checks (no leeway; iat is not checked) and two rules of this verifier: the
// subject is not blank, and exp and nbf are integers. It reports the first
// failure in the order issuer, audience, subject, expiry, not-before.
func (v *JWKSVerifier) checkClaims(claims map[string]any) error {
	err := v.validator.Validate(jwt.MapClaims(claims))
	if _, isString := claims["iss"].(string); !isString || errors.Is(err, jwt.ErrTokenInvalidIssuer) {
		return fmt.Errorf("untrusted JWT issuer")
	}
	if claims["aud"] == nil || errors.Is(err, jwt.ErrTokenInvalidAudience) {
		return fmt.Errorf("invalid JWT audience")
	}
	if subject, _ := claims["sub"].(string); strings.TrimSpace(subject) == "" {
		return fmt.Errorf("JWT subject is required")
	}
	if !integerDate(claims, "exp", true) || errors.Is(err, jwt.ErrTokenExpired) {
		return fmt.Errorf("JWT is expired or has no valid expiry")
	}
	if !integerDate(claims, "nbf", false) || errors.Is(err, jwt.ErrTokenNotValidYet) {
		return fmt.Errorf("JWT is not yet valid")
	}
	if err != nil {
		// An empty or mistyped iss or aud. golang-jwt names the claim, never its value.
		return fmt.Errorf("invalid JWT claims: %w", err)
	}
	return nil
}

// integerDate reports whether claims[name] is an integer NumericDate, or is
// absent and not required. golang-jwt also accepts fractions and exponents,
// and converts out-of-range values to times differently on different
// platforms; this verifier has always refused them.
func integerDate(claims map[string]any, name string, required bool) bool {
	raw, present := claims[name]
	if !present {
		return !required
	}
	n, ok := raw.(json.Number)
	if !ok {
		return false
	}
	_, err := n.Int64()
	return err == nil
}

// VerifySignature checks only the JOSE header, the signature against the
// pinned key set and the payload encoding. It performs no issuer, audience,
// subject or lifetime checks; callers that use it directly (for example the
// agent federation verification engine, which reports each check separately)
// must apply those checks themselves before trusting any claim.
//
// The header is checked before any key is looked up: alg must be one of the
// verifier's algorithms, spelled exactly, and kid must be a non-empty string,
// even when the key set holds one key. Numbers in the claims are json.Number.
func (v *JWKSVerifier) VerifySignature(ctx context.Context, token string) (map[string]any, error) {
	if len(token) > maxJWTBytes {
		return nil, fmt.Errorf("JWT exceeds size limit")
	}
	var keyErr error
	claims := jwt.MapClaims{}
	parsed, err := v.parser.ParseWithClaims(token, claims, func(t *jwt.Token) (any, error) {
		key, err := v.verificationKey(ctx, t)
		keyErr = err
		return key, err
	})
	switch {
	case err == nil:
		// golang-jwt decodes the first JSON value of the payload and ignores
		// anything after it. The payload must be exactly one object.
		_, rest, _ := strings.Cut(token, ".")
		payload, _, _ := strings.Cut(rest, ".")
		if decoded, err := v.parser.DecodeSegment(payload); err != nil || !json.Valid(decoded) {
			return nil, fmt.Errorf("invalid trailing JWT payload")
		}
		return claims, nil
	case parsed == nil:
		return nil, fmt.Errorf("invalid JWT format")
	case !v.headerAccepted(parsed.Header):
		return nil, v.headerError()
	case keyErr != nil:
		return nil, keyErr
	case errors.Is(err, jwt.ErrTokenSignatureInvalid):
		return nil, errInvalidSignature
	default:
		return nil, fmt.Errorf("invalid JWT payload or signature encoding")
	}
}

func (v *JWKSVerifier) headerAccepted(header map[string]any) bool {
	alg, _ := header["alg"].(string)
	kid, _ := header["kid"].(string)
	return slices.Contains(v.algorithms, alg) && kid != ""
}

func (v *JWKSVerifier) headerError() error {
	return fmt.Errorf("JWT requires %s and a key ID", v.accepted)
}

// verificationKey is the golang-jwt key function. golang-jwt has already
// checked alg against the verifier's algorithms. The key the kid names is
// returned only when its type and curve allow exactly that algorithm, so a
// token can never pick the algorithm a key is checked under.
func (v *JWKSVerifier) verificationKey(ctx context.Context, t *jwt.Token) (crypto.PublicKey, error) {
	if !v.headerAccepted(t.Header) {
		return nil, v.headerError()
	}
	k, err := v.key(ctx, t.Header["kid"].(string))
	if err != nil {
		return nil, err
	}
	if t.Method == nil || k.alg != t.Method.Alg() {
		return nil, errInvalidSignature
	}
	return k.key, nil
}

// jwsAlgorithms are every JWS algorithm the verifier knows. Each is bound to
// exactly one key type (keyAlgorithm), and a token is checked only against
// the key its kid names, under the one algorithm that key's type allows.
var jwsAlgorithms = []string{"RS256", "ES256", "ES384", "EdDSA"}

// defaultJWSAlgorithms are what a verifier accepts when its configuration
// names none: every algorithm except EdDSA, which a caller asks for.
var defaultJWSAlgorithms = []string{"RS256", "ES256", "ES384"}

// keyAlgorithm is the one JWS algorithm a public key verifies, or "" for a
// key this verifier does not load:
//
//	RS256  RSA, 2048 to 4096 bits, odd exponent from 3 to 2^31-1
//	ES256  EC on P-256
//	ES384  EC on P-384
//	EdDSA  OKP on Ed25519
func keyAlgorithm(key crypto.PublicKey) string {
	switch k := key.(type) {
	case *rsa.PublicKey:
		if bits := k.N.BitLen(); bits >= minRSAKeyBits && bits <= maxRSAKeyBits && k.E >= 3 && k.E <= 1<<31-1 && k.E%2 == 1 {
			return "RS256"
		}
	case *ecdsa.PublicKey:
		switch k.Curve {
		case elliptic.P256():
			return "ES256"
		case elliptic.P384():
			return "ES384"
		}
	case ed25519.PublicKey:
		return "EdDSA"
	}
	return ""
}

// parseJWKS loads the signing keys of a JWK set. go-jose decodes each key and
// checks its encoding: unpadded base64url members, EC coordinates of full
// length on the named curve, Ed25519 keys of 32 bytes that are not low-order
// points, and an x5c chain that matches the key. A key that fails, or that
// loadSigningKey refuses, is skipped (RFC 7517 section 5). Two loaded keys
// with one kid make the whole set unusable.
func parseJWKS(data []byte) (map[string]signingKey, error) {
	var set struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if json.Unmarshal(data, &set) != nil {
		return nil, fmt.Errorf("invalid JWKS document")
	}
	keys := make(map[string]signingKey)
	for _, raw := range set.Keys {
		kid, key, ok := loadSigningKey(raw)
		if !ok {
			continue
		}
		if _, duplicate := keys[kid]; duplicate {
			return nil, fmt.Errorf("duplicate JWKS key ID")
		}
		keys[kid] = key
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("JWKS contains no supported signing keys")
	}
	return keys, nil
}

// loadSigningKey accepts a JWK only with a kid, a use that is absent or sig,
// no private or symmetric material, a key type keyAlgorithm binds to an
// algorithm, and an alg that is absent or exactly that algorithm. An OKP key
// must not carry y.
func loadSigningKey(raw json.RawMessage) (string, signingKey, bool) {
	var jwk jose.JSONWebKey
	var extra struct {
		Y json.RawMessage `json:"y"`
	}
	if jwk.UnmarshalJSON(raw) != nil || json.Unmarshal(raw, &extra) != nil {
		return "", signingKey{}, false
	}
	if jwk.KeyID == "" || (jwk.Use != "" && jwk.Use != "sig") || !jwk.IsPublic() {
		return "", signingKey{}, false
	}
	if _, okp := jwk.Key.(ed25519.PublicKey); okp && extra.Y != nil {
		return "", signingKey{}, false
	}
	alg := keyAlgorithm(jwk.Key)
	if alg == "" || (jwk.Algorithm != "" && jwk.Algorithm != alg) {
		return "", signingKey{}, false
	}
	return jwk.KeyID, signingKey{alg: alg, key: jwk.Key}, true
}

func (v *JWKSVerifier) cachedKey(kid string) (signingKey, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if time.Since(v.refreshed) >= v.cfg.CacheTTL {
		return signingKey{}, false
	}
	key, ok := v.keys[kid]
	return key, ok
}

// key returns the key a kid names. A key is served from the cache only while
// the key set is younger than CacheTTL; expired keys are never used, even when
// a refresh fails. Otherwise one refresh runs for all concurrent callers
// (singleflight). It runs without the first caller's cancellation, bounded by
// the HTTP client's timeout, so one caller giving up does not fail the others;
// each caller still stops waiting at its own deadline.
func (v *JWKSVerifier) key(ctx context.Context, kid string) (signingKey, error) {
	if key, ok := v.cachedKey(kid); ok {
		return key, nil
	}
	detached := context.WithoutCancel(ctx)
	result := v.refresh.DoChan("", func() (any, error) { return v.refreshKeys(detached) })
	select {
	case <-ctx.Done():
		return signingKey{}, ctx.Err()
	case r := <-result:
		if r.Err != nil {
			return signingKey{}, r.Err
		}
		if key, ok := r.Val.(map[string]signingKey)[kid]; ok {
			return key, nil
		}
		return signingKey{}, errUnknownKey
	}
}

// refreshKeys fetches the key set unless the rate limits say otherwise. A
// key set that is still valid and under unknownKeyInterval old is returned
// as it is, so unknown kids cannot make the verifier refetch. Attempts are
// spaced by the smaller of a minute and CacheTTL, and by a full
// failedRefreshBackoff after a failed one.
func (v *JWKSVerifier) refreshKeys(ctx context.Context) (map[string]signingKey, error) {
	v.mu.Lock()
	now := time.Now()
	if v.keys != nil && now.Sub(v.refreshed) < min(v.cfg.CacheTTL, unknownKeyInterval) {
		keys := v.keys
		v.mu.Unlock()
		return keys, nil
	}
	cooldown := min(unknownKeyInterval, v.cfg.CacheTTL)
	if v.refreshFailed {
		cooldown = failedRefreshBackoff
	}
	if !v.lastAttempt.IsZero() && now.Sub(v.lastAttempt) < cooldown {
		v.mu.Unlock()
		return nil, fmt.Errorf("JWKS refresh is cooling down")
	}
	v.lastAttempt = now
	v.refreshFailed = true // cleared only after a complete valid key set is read
	v.mu.Unlock()

	keys, err := v.fetchKeys(ctx)
	if err != nil {
		return nil, err
	}
	v.mu.Lock()
	v.keys, v.refreshed, v.refreshFailed = keys, time.Now(), false
	v.mu.Unlock()
	return keys, nil
}

func (v *JWKSVerifier) fetchKeys(ctx context.Context) (map[string]signingKey, error) {
	// #nosec G704 -- HTTPS (or loopback) endpoint checked by NewJWKSVerifier; federated issuers also go through the endpoint policy client
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.cfg.JWKSURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create JWKS request: %w", err)
	}
	// #nosec G704 -- HTTPS (or loopback) endpoint checked by NewJWKSVerifier; federated issuers also go through the endpoint policy client
	response, err := v.cfg.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch JWKS: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("JWKS returned HTTP %d", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxJWKSBytes+1))
	if err != nil || len(data) > maxJWKSBytes {
		return nil, fmt.Errorf("invalid JWKS response size")
	}
	return parseJWKS(data)
}

// hasAudience reports whether an aud claim (a string or a list) contains
// want. WIF source routing and STS introspection use it.
func hasAudience(raw any, want string) bool {
	if s, ok := raw.(string); ok {
		return s == want
	}
	if values, ok := raw.([]any); ok {
		for _, value := range values {
			if s, ok := value.(string); ok && s == want {
				return true
			}
		}
	}
	return false
}
