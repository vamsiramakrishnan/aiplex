package connections

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/hashicorp/golang-lru/v2/simplelru"
)

const (
	defaultGCPScope          = "https://www.googleapis.com/auth/cloud-platform"
	defaultAzureScope        = "https://ai.azure.com/.default"
	defaultGCPSTSURL         = "https://sts.googleapis.com/v1/token"
	defaultIAMCredentialsURL = "https://iamcredentials.googleapis.com"
	defaultSubjectTokenType  = "urn:ietf:params:oauth:token-type:jwt"
	grantTypeTokenExchange   = "urn:ietf:params:oauth:grant-type:token-exchange"
	requestedAccessTokenType = "urn:ietf:params:oauth:token-type:access_token"
	clientAssertionTypeJWT   = "urn:ietf:params:oauth:client-assertion-type:jwt-bearer"

	maxTokenResponseBytes = 64 * 1024
	maxTokenCacheEntries  = 1024
	tokenRefreshLead      = 60 * time.Second
)

type subjectTokenContextKey struct{}

// SubjectToken carries a verified caller subject token across outbound
// credential adapters without logging or serializing the token value.
type SubjectToken struct {
	PrincipalID string
	Token       string `json:"-"`
	ExpiresAt   time.Time
}

// String redacts the raw token to prevent accidental formatting leaks.
func (st SubjectToken) String() string {
	return fmt.Sprintf("SubjectToken{PrincipalID:%q, Token:[redacted], ExpiresAt:%s}", st.PrincipalID, st.ExpiresAt.Format(time.RFC3339))
}

// GoString redacts the raw token to prevent accidental %#v leaks.
func (st SubjectToken) GoString() string {
	return st.String()
}

// WithSubjectToken attaches a verified caller subject token to ctx.
func WithSubjectToken(ctx context.Context, st SubjectToken) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, subjectTokenContextKey{}, st)
}

// SubjectTokenFromContext extracts the verified caller subject token from ctx.
func SubjectTokenFromContext(ctx context.Context) (SubjectToken, bool) {
	if ctx == nil {
		return SubjectToken{}, false
	}
	st, ok := ctx.Value(subjectTokenContextKey{}).(SubjectToken)
	return st, ok
}

type cachedTokenEntry[V any] struct {
	value             V
	expiresAt         time.Time
	upstreamExpiresAt time.Time
}

// boundedTokenCache keeps tokens until their own expiry (minus the refresh
// lead for upstream expiry). Beyond maxSize, expired entries go first, then
// the least recently used.
type boundedTokenCache[V any] struct {
	mu          sync.Mutex
	maxSize     int
	refreshLead time.Duration
	entries     *simplelru.LRU[string, cachedTokenEntry[V]]
}

func newBoundedTokenCache[V any](maxSize int) *boundedTokenCache[V] {
	return newBoundedTokenCacheWithLead[V](maxSize, 0)
}

func newBoundedTokenCacheWithLead[V any](maxSize int, refreshLead time.Duration) *boundedTokenCache[V] {
	if maxSize <= 0 {
		maxSize = maxTokenCacheEntries
	}
	if refreshLead <= 0 {
		refreshLead = tokenRefreshLead
	}
	entries, err := simplelru.NewLRU[string, cachedTokenEntry[V]](maxSize, nil)
	if err != nil {
		panic(err) // maxSize is positive
	}
	return &boundedTokenCache[V]{
		maxSize:     maxSize,
		refreshLead: refreshLead,
		entries:     entries,
	}
}

func (c *boundedTokenCache[V]) isValid(e cachedTokenEntry[V], now time.Time) bool {
	if !e.expiresAt.IsZero() && !now.Before(e.expiresAt) {
		return false
	}
	lead := c.refreshLead
	if lead <= 0 {
		lead = tokenRefreshLead
	}
	if !e.upstreamExpiresAt.IsZero() && !now.Add(lead).Before(e.upstreamExpiresAt) {
		return false
	}
	return true
}

func (c *boundedTokenCache[V]) get(key string, now time.Time) (V, bool) {
	var zero V
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries.Get(key)
	if !ok {
		return zero, false
	}
	if !c.isValid(e, now) {
		c.entries.Remove(key)
		return zero, false
	}
	return e.value, true
}

func (c *boundedTokenCache[V]) put(key string, value V, expiresAt, upstreamExpiresAt, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.entries.Contains(key) && c.entries.Len() >= c.maxSize {
		for _, k := range c.entries.Keys() {
			if e, ok := c.entries.Peek(k); ok && !c.isValid(e, now) {
				c.entries.Remove(k)
			}
		}
	}
	c.entries.Add(key, cachedTokenEntry[V]{
		value:             value,
		expiresAt:         expiresAt,
		upstreamExpiresAt: upstreamExpiresAt,
	})
}

func (c *boundedTokenCache[V]) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.entries.Len()
}

func tokenCacheKey(parts ...string) string {
	b, _ := json.Marshal(parts)
	return string(b)
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// IsCompactSignedJWT reports whether raw is a syntactically valid three-part
// base64url-encoded JWS compact serialization (header.payload.signature) with a
// non-empty signing algorithm other than "none". Opaque tokens (AIPlex keys,
// Hydra opaque access tokens, etc.) return false so they are never sent to
// external cloud STS endpoints.
func IsCompactSignedJWT(raw string) bool {
	return isCompactSignedJWT(raw)
}

func isCompactSignedJWT(raw string) bool {
	if raw == "" || len(raw) > 64*1024 || strings.TrimSpace(raw) != raw {
		return false
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return false
	}
	hdrBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil || len(hdrBytes) == 0 {
		return false
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || len(payloadBytes) == 0 {
		return false
	}
	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sigBytes) == 0 {
		return false
	}
	var hdr map[string]any
	if err := json.Unmarshal(hdrBytes, &hdr); err != nil || hdr == nil {
		return false
	}
	alg, ok := hdr["alg"].(string)
	alg = strings.TrimSpace(alg)
	if !ok || alg == "" || strings.EqualFold(alg, "none") {
		return false
	}
	var payload map[string]any
	if err := json.Unmarshal(payloadBytes, &payload); err != nil || payload == nil {
		return false
	}
	return true
}

func resolveSubjectToken(ctx context.Context, id Identity, now time.Time) (principalID, token string, expiresAt time.Time, err error) {
	switch id.SubjectTokenSource {
	case "inbound_jwt":
		st, ok := SubjectTokenFromContext(ctx)
		if !ok || st.PrincipalID == "" || st.Token == "" {
			return "", "", time.Time{}, fmt.Errorf("verified caller subject token required")
		}
		if !isCompactSignedJWT(st.Token) {
			return "", "", time.Time{}, fmt.Errorf("inbound subject token must be a compact signed JWT")
		}
		if st.ExpiresAt.IsZero() {
			return "", "", time.Time{}, fmt.Errorf("inbound subject token requires a verified expiry")
		}
		if !st.ExpiresAt.After(now) {
			return "", "", time.Time{}, fmt.Errorf("caller subject token expired")
		}
		return st.PrincipalID, st.Token, st.ExpiresAt, nil
	case "token_env":
		if id.TokenEnv == "" {
			return "", "", time.Time{}, fmt.Errorf("subject token environment reference required")
		}
		val := os.Getenv(id.TokenEnv)
		if val == "" {
			return "", "", time.Time{}, fmt.Errorf("subject token environment credential unavailable")
		}
		return "env:" + id.TokenEnv, val, time.Time{}, nil
	case "token_file":
		if id.SubjectTokenFile == "" {
			return "", "", time.Time{}, fmt.Errorf("subject_token_file path required")
		}
		data, rerr := os.ReadFile(id.SubjectTokenFile)
		if rerr != nil {
			return "", "", time.Time{}, fmt.Errorf("read subject_token_file: %w", rerr)
		}
		val := strings.TrimSpace(string(data))
		if !isCompactSignedJWT(val) {
			return "", "", time.Time{}, fmt.Errorf("subject_token_file must contain a compact signed JWT")
		}
		return "file:" + id.SubjectTokenFile, val, time.Time{}, nil
	case "gcp_metadata_id_token":
		aud := strings.TrimSpace(id.MetadataAudience)
		if aud == "" {
			aud = strings.TrimSpace(id.Audience)
		}
		if aud == "" {
			return "", "", time.Time{}, fmt.Errorf("metadata_audience required for gcp_metadata_id_token")
		}
		metaURL := "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/identity?format=full&audience=" + url.QueryEscape(aud)
		if override := strings.TrimSpace(os.Getenv("AIPLEX_GCP_METADATA_URL")); override != "" {
			metaURL = strings.TrimRight(override, "/") + "/computeMetadata/v1/instance/service-accounts/default/identity?format=full&audience=" + url.QueryEscape(aud)
		}
		// #nosec G704 -- fixed GCE metadata URL or the operator's AIPLEX_GCP_METADATA_URL; the audience is query-escaped
		req, rerr := http.NewRequestWithContext(ctx, http.MethodGet, metaURL, nil)
		if rerr != nil {
			return "", "", time.Time{}, fmt.Errorf("invalid gcp metadata request")
		}
		req.Header.Set("Metadata-Flavor", "Google")
		httpClient := &http.Client{Timeout: 5 * time.Second}
		// #nosec G704 -- fixed GCE metadata URL or the operator's AIPLEX_GCP_METADATA_URL; the audience is query-escaped
		resp, rerr := httpClient.Do(req)
		if rerr != nil {
			// Do returns a url.Error, which prints the URL and the audience in it.
			return "", "", time.Time{}, fmt.Errorf("fetch gcp metadata id token: %w", errors.Unwrap(rerr))
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return "", "", time.Time{}, fmt.Errorf("gcp metadata id token returned HTTP %d", resp.StatusCode)
		}
		body, rerr := io.ReadAll(io.LimitReader(resp.Body, 64*1024+1))
		if rerr != nil {
			return "", "", time.Time{}, rerr
		}
		val := strings.TrimSpace(string(body))
		if !isCompactSignedJWT(val) {
			return "", "", time.Time{}, fmt.Errorf("gcp metadata response is not a compact signed JWT")
		}
		return "gcp-metadata:" + aud, val, time.Time{}, nil
	default:
		return "", "", time.Time{}, fmt.Errorf("unsupported subject_token_source %q", id.SubjectTokenSource)
	}
}

func clampExpiry(upstream, caller time.Time) time.Time {
	if !caller.IsZero() && caller.Before(upstream) {
		return caller
	}
	return upstream
}

func (r *Runtime) gcpWIFSTSToken(ctx context.Context, tenant, ref string, id Identity) (string, error) {
	now := r.now()
	principalID, subjectToken, callerExp, err := resolveSubjectToken(ctx, id, now)
	if err != nil {
		return "", err
	}
	scopes := append([]string(nil), id.Scopes...)
	if len(scopes) == 0 {
		scopes = []string{defaultGCPScope}
	}
	lifetime := id.TokenLifetime
	if lifetime == "" {
		lifetime = defaultIAMTokenLifetime
	}
	keyParts := append([]string{tenant, ref, principalID, lifetime, sha256Hex(subjectToken)}, scopes...)
	if len(id.BaseScopes) > 0 {
		keyParts = append(keyParts, "|base|")
		keyParts = append(keyParts, id.BaseScopes...)
	}
	key := tokenCacheKey(keyParts...)
	if r.stsTokens != nil {
		if tok, ok := r.stsTokens.get(key, now); ok {
			return tok, nil
		}
	}

	tokenURL := id.TokenURL
	if tokenURL == "" {
		tokenURL = defaultGCPSTSURL
	}
	subjectTokenType := id.SubjectTokenType
	if subjectTokenType == "" {
		subjectTokenType = defaultSubjectTokenType
	}
	stsScopes := scopes
	if id.ServiceAccountEmail != "" {
		if len(id.BaseScopes) > 0 {
			stsScopes = append([]string(nil), id.BaseScopes...)
		} else {
			stsScopes = []string{defaultGCPScope}
		}
	}

	maxResp := r.maxTokenResponseBytes()
	client := r.httpClient()
	stsToken, stsExp, err := r.exchangeGCPSTS(ctx, client, tokenURL, id.Audience, subjectToken, subjectTokenType, stsScopes, maxResp)
	if err != nil {
		return "", err
	}

	finalToken := stsToken
	upstreamExp := stsExp
	if id.ServiceAccountEmail != "" {
		iamURL := id.IAMCredentialsURL
		if iamURL == "" {
			iamURL = defaultIAMCredentialsURL
		}
		saToken, saExp, err := generateIAMAccessToken(ctx, client, iamURL, stsToken, id.ServiceAccountEmail, id.Delegates, scopes, lifetime, maxResp)
		if err != nil {
			return "", err
		}
		finalToken = saToken
		if saExp.Before(upstreamExp) {
			upstreamExp = saExp
		}
	}

	clampedExp := clampExpiry(upstreamExp, callerExp)
	if !clampedExp.After(r.now()) {
		return "", fmt.Errorf("exchanged token is already expired")
	}
	if r.stsTokens != nil {
		r.stsTokens.put(key, finalToken, clampedExp, upstreamExp, now)
	}
	return finalToken, nil
}

func (r *Runtime) exchangeGCPSTS(ctx context.Context, client *http.Client, tokenURL, audience, subjectToken, subjectTokenType string, scopes []string, maxRespBytes int64) (string, time.Time, error) {
	if maxRespBytes <= 0 {
		maxRespBytes = maxTokenResponseBytes
	}
	form := url.Values{
		"grant_type":           {grantTypeTokenExchange},
		"audience":             {audience},
		"scope":                {strings.Join(scopes, " ")},
		"requested_token_type": {requestedAccessTokenType},
		"subject_token_type":   {subjectTokenType},
		"subject_token":        {subjectToken},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", time.Time{}, fmt.Errorf("invalid GCP STS request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("GCP STS token exchange request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", time.Time{}, fmt.Errorf("GCP STS token exchange returned HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxRespBytes+1))
	if err != nil || int64(len(body)) > maxRespBytes {
		return "", time.Time{}, fmt.Errorf("GCP STS response invalid or too large")
	}
	var doc struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   any    `json:"expires_in"`
	}
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return "", time.Time{}, fmt.Errorf("invalid GCP STS token response")
	}
	expSec, ok := parsePositiveInt64(doc.ExpiresIn)
	if doc.AccessToken == "" || !ok {
		return "", time.Time{}, fmt.Errorf("GCP STS response missing token or expiry")
	}
	return doc.AccessToken, r.now().Add(time.Duration(expSec) * time.Second), nil
}

func (r *Runtime) azureWIFToken(ctx context.Context, tenant, ref string, id Identity) (string, error) {
	now := r.now()
	principalID, subjectToken, callerExp, err := resolveSubjectToken(ctx, id, now)
	if err != nil {
		return "", err
	}
	scopes := append([]string(nil), id.Scopes...)
	if len(scopes) == 0 {
		scopes = []string{defaultAzureScope}
	}
	key := tokenCacheKey(append([]string{tenant, ref, principalID, sha256Hex(subjectToken)}, scopes...)...)
	if r.azureWIFTokens != nil {
		if tok, ok := r.azureWIFTokens.get(key, now); ok {
			return tok, nil
		}
	}

	tokenURL := id.TokenURL
	if tokenURL == "" {
		tokenURL = "https://login.microsoftonline.com/" + url.PathEscape(id.AzureTenantID) + "/oauth2/v2.0/token"
	}
	form := url.Values{
		"grant_type":            {"client_credentials"},
		"client_id":             {id.AzureClientID},
		"scope":                 {strings.Join(scopes, " ")},
		"client_assertion_type": {clientAssertionTypeJWT},
		"client_assertion":      {subjectToken},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("invalid Azure WIF request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := r.httpClient().Do(req)
	if err != nil {
		return "", fmt.Errorf("Azure WIF token exchange request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("Azure WIF token exchange returned HTTP %d", resp.StatusCode)
	}
	maxResp := r.maxTokenResponseBytes()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResp+1))
	if err != nil || int64(len(body)) > maxResp {
		return "", fmt.Errorf("Azure WIF response invalid or too large")
	}
	var doc struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   any    `json:"expires_in"`
	}
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return "", fmt.Errorf("invalid Azure WIF token response")
	}
	expSec, ok := parsePositiveInt64(doc.ExpiresIn)
	if doc.AccessToken == "" || !ok {
		return "", fmt.Errorf("Azure WIF response missing token or expiry")
	}
	upstreamExp := r.now().Add(time.Duration(expSec) * time.Second)
	clampedExp := clampExpiry(upstreamExp, callerExp)
	if !clampedExp.After(r.now()) {
		return "", fmt.Errorf("Azure WIF token is already expired")
	}
	if r.azureWIFTokens != nil {
		r.azureWIFTokens.put(key, doc.AccessToken, clampedExp, upstreamExp, now)
	}
	return doc.AccessToken, nil
}

// AWSCredentials returns scoped AWS credentials and region for "aws-default" or
// "aws-sts-web-identity" identity profiles.
func (r *Runtime) AWSCredentials(ctx context.Context, tenant, ref string) (aws.Credentials, string, error) {
	id, err := r.Identity(tenant, ref)
	if err != nil {
		return aws.Credentials{}, "", err
	}
	switch id.Type {
	case "aws-default":
		var opts []func(*awsconfig.LoadOptions) error
		if id.AWSRegion != "" {
			opts = append(opts, awsconfig.WithRegion(id.AWSRegion))
		}
		cfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
		if err != nil {
			return aws.Credentials{}, "", fmt.Errorf("AWS default credential chain unavailable")
		}
		creds, err := cfg.Credentials.Retrieve(ctx)
		if err != nil {
			return aws.Credentials{}, "", fmt.Errorf("AWS credentials unavailable")
		}
		return creds, cfg.Region, nil
	case "aws-sts-web-identity":
		return r.awsSTSWebIdentity(ctx, tenant, ref, id)
	default:
		return aws.Credentials{}, "", fmt.Errorf("profile is not an AWS credential adapter")
	}
}

type awsSTSCredentialsXML struct {
	AccessKeyID     string `xml:"AccessKeyId"`
	SecretAccessKey string `xml:"SecretAccessKey"`
	SessionToken    string `xml:"SessionToken"`
	Expiration      string `xml:"Expiration"`
}

type awsAssumeRoleWithWebIdentityResponse struct {
	Result struct {
		Credentials awsSTSCredentialsXML `xml:"Credentials"`
	} `xml:"AssumeRoleWithWebIdentityResult"`
	DirectCredentials awsSTSCredentialsXML `xml:"Credentials"`
}

func (r *Runtime) awsSTSWebIdentity(ctx context.Context, tenant, ref string, id Identity) (aws.Credentials, string, error) {
	now := r.now()
	principalID, subjectToken, callerExp, err := resolveSubjectToken(ctx, id, now)
	if err != nil {
		return aws.Credentials{}, "", err
	}
	key := tokenCacheKey(tenant, ref, principalID, id.TokenLifetime, sha256Hex(subjectToken))
	if r.awsSTSCreds != nil {
		if creds, ok := r.awsSTSCreds.get(key, now); ok {
			return creds, id.AWSRegion, nil
		}
	}

	tokenURL := id.TokenURL
	if tokenURL == "" {
		tokenURL = "https://sts." + id.AWSRegion + ".amazonaws.com/"
	}
	form := url.Values{
		"Action":           {"AssumeRoleWithWebIdentity"},
		"Version":          {"2011-06-15"},
		"RoleArn":          {id.AWSRoleARN},
		"RoleSessionName":  {sanitizeAWSRoleSessionName(principalID)},
		"WebIdentityToken": {subjectToken},
	}
	if id.TokenLifetime != "" {
		sec, lerr := validateTokenLifetime(id.TokenLifetime)
		if lerr != nil {
			return aws.Credentials{}, "", lerr
		}
		form.Set("DurationSeconds", strconv.FormatInt(sec, 10))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return aws.Credentials{}, "", fmt.Errorf("invalid AWS STS request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/xml")

	resp, err := r.httpClient().Do(req)
	if err != nil {
		return aws.Credentials{}, "", fmt.Errorf("AWS STS web identity exchange failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return aws.Credentials{}, "", fmt.Errorf("AWS STS returned HTTP %d", resp.StatusCode)
	}
	maxResp := r.maxTokenResponseBytes()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResp+1))
	if err != nil || int64(len(body)) > maxResp {
		return aws.Credentials{}, "", fmt.Errorf("AWS STS response invalid or too large")
	}
	var parsed awsAssumeRoleWithWebIdentityResponse
	if err := xml.Unmarshal(body, &parsed); err != nil {
		return aws.Credentials{}, "", fmt.Errorf("invalid AWS STS XML response")
	}
	rawCreds := parsed.Result.Credentials
	if rawCreds.AccessKeyID == "" {
		rawCreds = parsed.DirectCredentials
	}
	if rawCreds.AccessKeyID == "" || rawCreds.SecretAccessKey == "" || rawCreds.SessionToken == "" || rawCreds.Expiration == "" {
		return aws.Credentials{}, "", fmt.Errorf("AWS STS response missing credentials")
	}
	upstreamExp, err := time.Parse(time.RFC3339Nano, rawCreds.Expiration)
	if err != nil {
		return aws.Credentials{}, "", fmt.Errorf("invalid AWS STS credential expiration")
	}
	upstreamExp = upstreamExp.UTC()
	if !upstreamExp.After(r.now()) {
		return aws.Credentials{}, "", fmt.Errorf("AWS STS credentials are already expired")
	}
	clampedExp := clampExpiry(upstreamExp, callerExp)
	if !clampedExp.After(r.now()) {
		return aws.Credentials{}, "", fmt.Errorf("AWS STS credentials outlive caller session")
	}
	creds := aws.Credentials{
		AccessKeyID:     rawCreds.AccessKeyID,
		SecretAccessKey: rawCreds.SecretAccessKey,
		SessionToken:    rawCreds.SessionToken,
		Source:          "aws-sts-web-identity",
		CanExpire:       true,
		Expires:         clampedExp,
	}
	if r.awsSTSCreds != nil {
		r.awsSTSCreds.put(key, creds, clampedExp, upstreamExp, now)
	}
	return creds, id.AWSRegion, nil
}

func sanitizeAWSRoleSessionName(principalID string) string {
	var b strings.Builder
	for i := 0; i < len(principalID) && b.Len() < 64; i++ {
		c := principalID[i]
		isValid := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '+' || c == '=' || c == ',' || c == '.' || c == '@' || c == '-' || c == '_'
		if isValid {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() < 2 {
		return "aiplex-session"
	}
	return b.String()
}

const maxSTSExpiresInSeconds int64 = 31557600

func parsePositiveInt64(raw any) (int64, bool) {
	switch v := raw.(type) {
	case json.Number:
		n, err := v.Int64()
		return n, err == nil && n > 0 && n <= maxSTSExpiresInSeconds
	case float64:
		if !(v > 0 && v <= float64(maxSTSExpiresInSeconds)) {
			return 0, false
		}
		n := int64(v)
		return n, float64(n) == v && n > 0 && n <= maxSTSExpiresInSeconds
	case int64:
		return v, v > 0 && v <= maxSTSExpiresInSeconds
	case int:
		n := int64(v)
		return n, n > 0 && n <= maxSTSExpiresInSeconds
	case string:
		n, err := strconv.ParseInt(v, 10, 64)
		return n, err == nil && n > 0 && n <= maxSTSExpiresInSeconds
	default:
		return 0, false
	}
}
