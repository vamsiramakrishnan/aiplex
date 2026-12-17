package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
)

const (
	maxSTSIntrospectResponseBytes = 64 * 1024
	maxSTSIntrospectCacheEntries  = 1024
	defaultSTSIntrospectCacheTTL  = 60 * time.Second
	stsIntrospectClockSkew        = 30 * time.Second
)

// STSIntrospectConfig configures an RFC 7662 opaque token introspection
// verifier implementing TokenVerifier.
type STSIntrospectConfig struct {
	EndpointURL      string
	Audience         string
	Issuer           string
	PoolID           string
	ClientAuthHeader string
	HTTPClient       *http.Client
	CacheTTL         time.Duration
	AllowLoopback    bool
	Now              func() time.Time
}

type stsIntrospectCacheEntry struct {
	claims    map[string]any
	expiresAt time.Time
	seq       uint64
}

// STSIntrospectVerifier verifies opaque tokens against an OAuth 2.0 / STS
// token introspection endpoint (RFC 7662) and synthesizes normalized claims.
type STSIntrospectVerifier struct {
	cfg     STSIntrospectConfig
	client  *http.Client
	now     func() time.Time
	mu      sync.Mutex
	seq     uint64
	entries map[string]stsIntrospectCacheEntry
}

// SupportsOpaqueTokens marks STSIntrospectVerifier as capable of verifying
// non-JWT RFC 7662 opaque bearer tokens via WIFValidator.
func (v *STSIntrospectVerifier) SupportsOpaqueTokens() bool {
	return v != nil
}

// NewSTSIntrospectVerifier validates the introspection configuration and
// constructs a fail-closed verifier with redirects disabled.
func NewSTSIntrospectVerifier(cfg STSIntrospectConfig) (*STSIntrospectVerifier, error) {
	if strings.TrimSpace(cfg.Issuer) == "" || strings.TrimSpace(cfg.Audience) == "" {
		return nil, fmt.Errorf("STS introspection requires non-empty issuer and audience")
	}
	u, host, err := validateSTSIntrospectEndpoint(cfg.EndpointURL, cfg.AllowLoopback)
	if err != nil {
		return nil, err
	}
	if cfg.CacheTTL < 0 {
		return nil, fmt.Errorf("STS introspection cache TTL cannot be negative")
	}
	if cfg.CacheTTL == 0 {
		cfg.CacheTTL = defaultSTSIntrospectCacheTTL
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	clientCopy, err := newSTSIntrospectHTTPClient(cfg, u, host)
	if err != nil {
		return nil, err
	}
	return &STSIntrospectVerifier{
		cfg:     cfg,
		client:  clientCopy,
		now:     nowFn,
		entries: make(map[string]stsIntrospectCacheEntry),
	}, nil
}

func validateSTSIntrospectEndpoint(rawURL string, allowLoopback bool) (*url.URL, string, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || strings.ContainsAny(rawURL, "\r\n\\") || strings.Contains(u.Host, "%") {
		return nil, "", fmt.Errorf("invalid STS introspection endpoint URL")
	}
	host := u.Hostname()
	ip, ipErr := netip.ParseAddr(host)
	if ipErr == nil {
		unmapped := ip.Unmap()
		if unmapped.IsLinkLocalUnicast() || unmapped.IsLinkLocalMulticast() || unmapped.IsMulticast() || unmapped.IsUnspecified() {
			return nil, "", fmt.Errorf("STS introspection endpoint IP address is not allowed")
		}
	}
	if u.Scheme != "https" {
		isLoopback := host == "localhost" || (ipErr == nil && ip.Unmap().IsLoopback())
		if u.Scheme != "http" || !allowLoopback || !isLoopback {
			return nil, "", fmt.Errorf("STS introspection endpoint requires HTTPS (loopback HTTP requires AllowLoopback)")
		}
	}
	return u, host, nil
}

func newSTSIntrospectHTTPClient(cfg STSIntrospectConfig, u *url.URL, host string) (*http.Client, error) {
	var clientCopy http.Client
	if cfg.HTTPClient != nil {
		clientCopy = *cfg.HTTPClient
	} else {
		port := u.Port()
		if port == "" {
			if u.Scheme == "https" {
				port = "443"
			} else {
				port = "80"
			}
		}
		origin := u.Scheme + "://" + net.JoinHostPort(strings.ToLower(host), port)
		policy, pErr := endpointpolicy.New(endpointpolicy.Config{
			AllowedOrigins: []string{origin},
			AllowLoopback:  cfg.AllowLoopback,
			Timeout:        5 * time.Second,
		})
		if pErr != nil {
			return nil, fmt.Errorf("invalid STS introspection endpoint policy: %w", pErr)
		}
		clientCopy = *policy.Client()
	}
	if clientCopy.Timeout == 0 || clientCopy.Timeout > 10*time.Second {
		clientCopy.Timeout = 5 * time.Second
	}
	clientCopy.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &clientCopy, nil
}

// Verify introspects tokenString, enforces active/sub/exp/nbf/iat/iss/aud checks, and
// returns normalized claims. It never includes tokenString in error messages.
func (v *STSIntrospectVerifier) Verify(ctx context.Context, tokenString string) (map[string]any, error) {
	if tokenString == "" || len(tokenString) > 64*1024 {
		return nil, fmt.Errorf("invalid bearer token")
	}
	now := v.now().UTC()
	cacheKey := introspectCacheKey(tokenString)
	if cached, ok := v.getCached(cacheKey, now); ok {
		return cached, nil
	}

	raw, err := v.introspectToken(ctx, tokenString)
	if err != nil {
		return nil, err
	}

	active, _ := raw["active"].(bool)
	if !active {
		return nil, fmt.Errorf("introspected token is not active")
	}

	sub, _ := raw["sub"].(string)
	if strings.TrimSpace(sub) == "" {
		return nil, fmt.Errorf("introspected token missing immutable sub")
	}

	exp, iat, nbf, hasNbf, err := validateIntrospectedTimestamps(raw, now)
	if err != nil {
		return nil, err
	}

	iss, _ := raw["iss"].(string)
	if iss != v.cfg.Issuer {
		return nil, fmt.Errorf("introspected token issuer mismatch")
	}

	if !hasAudience(raw["aud"], v.cfg.Audience) {
		return nil, fmt.Errorf("introspected token audience mismatch")
	}

	normalized, err := normalizeIntrospectedClaims(raw, sub, iss, exp, iat, nbf, hasNbf)
	if err != nil {
		return nil, err
	}

	expTime := time.Unix(exp, 0).UTC()
	ttl := v.cfg.CacheTTL
	if ttl > defaultSTSIntrospectCacheTTL {
		ttl = defaultSTSIntrospectCacheTTL
	}
	remaining := expTime.Sub(now)
	if remaining < ttl {
		ttl = remaining
	}
	if ttl > 0 {
		v.putCached(cacheKey, normalized, now.Add(ttl), now)
	}
	return cloneClaimsMap(normalized), nil
}

func (v *STSIntrospectVerifier) introspectToken(ctx context.Context, tokenString string) (map[string]any, error) {
	form := url.Values{"token": {tokenString}}
	// #nosec G704 -- endpoint checked by validateSTSIntrospectEndpoint when the verifier is built
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, v.cfg.EndpointURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("create STS introspection request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if v.cfg.ClientAuthHeader != "" {
		req.Header.Set("Authorization", v.cfg.ClientAuthHeader)
	}

	// #nosec G704 -- endpoint checked by validateSTSIntrospectEndpoint when the verifier is built
	resp, err := v.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("STS introspection request failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("STS introspection returned HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSTSIntrospectResponseBytes+1))
	if err != nil || len(body) > maxSTSIntrospectResponseBytes {
		return nil, fmt.Errorf("STS introspection response invalid or too large")
	}

	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.UseNumber()
	var raw map[string]any
	if err := dec.Decode(&raw); err != nil || raw == nil {
		return nil, fmt.Errorf("invalid STS introspection payload")
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("invalid trailing STS introspection payload")
	}
	return raw, nil
}

func validateIntrospectedTimestamps(raw map[string]any, now time.Time) (exp, iat, nbf int64, hasNbf bool, err error) {
	exp, ok := evidenceNumericDate(raw["exp"])
	if !ok || now.Unix() >= exp {
		return 0, 0, 0, false, fmt.Errorf("introspected token is expired or missing exp")
	}

	if rawNbf, exists := raw["nbf"]; exists && rawNbf != nil {
		nbfVal, nbfOK := evidenceNumericDate(rawNbf)
		if !nbfOK || now.Add(stsIntrospectClockSkew).Unix() < nbfVal {
			return 0, 0, 0, false, fmt.Errorf("introspected token is not yet valid")
		}
		hasNbf = true
		nbf = nbfVal
	}

	if rawIat, exists := raw["iat"]; exists && rawIat != nil {
		if num, ok := rawIat.(json.Number); ok && num.String() == "0" {
			rawIat = nil
		} else if f, ok := rawIat.(float64); ok && f == 0 {
			rawIat = nil
		}
		if rawIat != nil {
			iatVal, iatOK := evidenceNumericDate(rawIat)
			if !iatOK || iatVal > now.Add(stsIntrospectClockSkew).Unix() || exp <= iatVal {
				return 0, 0, 0, false, fmt.Errorf("introspected token has invalid iat")
			}
			iat = iatVal
		}
	}
	if iat == 0 {
		verifiedAt := now.Unix()
		if exp <= verifiedAt {
			return 0, 0, 0, false, fmt.Errorf("introspected token is expired")
		}
		iat = verifiedAt
	}
	return exp, iat, nbf, hasNbf, nil
}

func normalizeIntrospectedClaims(raw map[string]any, sub, iss string, exp, iat, nbf int64, hasNbf bool) (map[string]any, error) {
	normalized := map[string]any{
		"sub": sub,
		"iss": iss,
		"aud": cloneClaimValue(raw["aud"]),
		"exp": json.Number(fmt.Sprintf("%d", exp)),
		"iat": float64(iat),
	}
	if hasNbf {
		normalized["nbf"] = json.Number(fmt.Sprintf("%d", nbf))
	}
	if scope, ok := raw["scope"].(string); ok && strings.TrimSpace(scope) != "" {
		normalized["scope"] = scope
	}
	for _, key := range []string{"email", "name", "hd"} {
		if val, ok := raw[key].(string); ok && strings.TrimSpace(val) != "" {
			normalized[key] = val
		}
	}
	if rawAzp, exists := raw["azp"]; exists && rawAzp != nil {
		azp, ok := rawAzp.(string)
		if !ok || strings.TrimSpace(azp) == "" {
			return nil, fmt.Errorf("introspected token has invalid azp")
		}
		normalized["azp"] = strings.TrimSpace(azp)
	}
	if rawAct, exists := raw["act"]; exists && rawAct != nil {
		normAct, err := normalizeActorClaim(rawAct)
		if err != nil {
			return nil, err
		}
		normalized["act"] = normAct
	}
	if hasGroups, exists := raw["hasgroups"]; exists {
		normalized["hasgroups"] = cloneClaimValue(hasGroups)
	}
	if claimNames, exists := raw["_claim_names"]; exists {
		normalized["_claim_names"] = cloneClaimValue(claimNames)
	}
	if groups, ok := raw["groups"]; ok {
		normalized["groups"] = cloneClaimValue(groups)
	}
	if googleRaw, ok := raw["google"].(map[string]any); ok {
		if signIn, ok := googleRaw["sign_in_attributes"].(map[string]any); ok {
			if gGroups, ok := signIn["groups"]; ok {
				normalized["google"] = map[string]any{
					"sign_in_attributes": map[string]any{
						"groups": cloneClaimValue(gGroups),
					},
				}
			}
		}
	}
	return normalized, nil
}

func introspectCacheKey(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (v *STSIntrospectVerifier) getCached(key string, now time.Time) (map[string]any, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	e, ok := v.entries[key]
	if !ok {
		return nil, false
	}
	if !e.expiresAt.After(now) {
		delete(v.entries, key)
		return nil, false
	}
	return cloneClaimsMap(e.claims), true
}

func (v *STSIntrospectVerifier) putCached(key string, claims map[string]any, expiresAt, now time.Time) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if _, exists := v.entries[key]; !exists && len(v.entries) >= maxSTSIntrospectCacheEntries {
		for k, e := range v.entries {
			if !e.expiresAt.After(now) {
				delete(v.entries, k)
			}
		}
		for len(v.entries) >= maxSTSIntrospectCacheEntries {
			var oldestKey string
			var oldestSeq uint64
			first := true
			for k, e := range v.entries {
				if first || e.seq < oldestSeq {
					oldestKey = k
					oldestSeq = e.seq
					first = false
				}
			}
			if oldestKey == "" {
				break
			}
			delete(v.entries, oldestKey)
		}
	}
	v.seq++
	v.entries[key] = stsIntrospectCacheEntry{
		claims:    cloneClaimsMap(claims),
		expiresAt: expiresAt,
		seq:       v.seq,
	}
}

func cloneClaimsMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = cloneClaimValue(v)
	}
	return out
}

func cloneClaimValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		return cloneClaimsMap(val)
	case []any:
		cp := make([]any, len(val))
		for i, elem := range val {
			cp[i] = cloneClaimValue(elem)
		}
		return cp
	case []string:
		cp := make([]string, len(val))
		copy(cp, val)
		return cp
	default:
		return val
	}
}

func normalizeActorClaim(raw any) (map[string]any, error) {
	return normalizeActorClaimDepth(raw, 0)
}

func normalizeActorClaimDepth(raw any, depth int) (map[string]any, error) {
	if depth > 8 {
		return nil, fmt.Errorf("introspected token actor chain exceeds maximum depth")
	}
	actMap, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("introspected token has invalid act claim")
	}
	sub, ok := actMap["sub"].(string)
	sub = strings.TrimSpace(sub)
	if !ok || sub == "" {
		return nil, fmt.Errorf("introspected delegated actor missing immutable sub")
	}
	out := map[string]any{"sub": sub}
	if nested, exists := actMap["act"]; exists && nested != nil {
		normNested, err := normalizeActorClaimDepth(nested, depth+1)
		if err != nil {
			return nil, err
		}
		out["act"] = normNested
	}
	return out, nil
}
