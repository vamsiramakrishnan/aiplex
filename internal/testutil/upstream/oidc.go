package upstream

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// OIDC fakes an OAuth 2.0 authorization server and OpenID provider:
//
//	GET  /.well-known/openid-configuration   discovery (and /.well-known/oauth-authorization-server)
//	GET  {JWKSPath}                           the public signing key set
//	POST /token                               client_credentials, token exchange and refresh grants
//
// The issuer is the request's own origin unless Issuer is set, so the fake
// needs no address before it is started. FailNext and FailAlways on the
// embedded Fake inject failures into any endpoint; TokenError makes only the
// token endpoint answer an OAuth error.
type OIDC struct {
	*Fake
	// Issuer overrides the iss claim and discovery issuer.
	Issuer string
	// Audience is the default aud claim of minted tokens.
	Audience string
	// JWKSPath is where the key set is served (default /jwks.json).
	JWKSPath string
	// Discovery adds or overrides discovery document fields.
	Discovery map[string]any
	// Claims returns extra claims for a token endpoint grant.
	Claims func(form url.Values) map[string]any
	// Now is the clock for iat and exp (default time.Now).
	Now func() time.Time
	// TTL is the lifetime of minted tokens (default one hour).
	TTL time.Duration

	alg    string
	kid    string
	signer crypto.Signer

	mu         sync.Mutex
	tokenError *OAuthError
}

// OAuthError is an RFC 6749 error response from the token endpoint.
type OAuthError struct {
	Status      int    `json:"-"`
	Code        string `json:"error"`
	Description string `json:"error_description,omitempty"`
}

// NewOIDC returns a provider that signs with a fresh key: alg is "RS256"
// (the default when empty) or "ES256".
func NewOIDC(alg string) *OIDC {
	if alg == "" {
		alg = "RS256"
	}
	var signer crypto.Signer
	var err error
	switch alg {
	case "RS256":
		signer, err = rsa.GenerateKey(rand.Reader, 2048)
	case "ES256":
		signer, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	default:
		panic("upstream: unsupported OIDC algorithm " + alg)
	}
	if err != nil {
		panic(err)
	}
	o := &OIDC{Fake: &Fake{}, alg: alg, kid: "fake-" + alg, signer: signer, JWKSPath: "/jwks.json"}
	o.ErrorBody = func(status int) []byte {
		b, _ := json.Marshal(OAuthError{Code: "temporarily_unavailable", Description: fmt.Sprintf("injected fault %d", status)})
		return b
	}
	discovery := func(r *http.Request, _ []byte) Reply { return o.discovery(r) }
	o.Handle("GET /.well-known/openid-configuration", discovery)
	o.Handle("GET /.well-known/oauth-authorization-server", discovery)
	o.Handle("GET /", func(r *http.Request, _ []byte) Reply {
		if r.URL.Path == o.JWKSPath {
			return Reply{Header: http.Header{"Content-Type": {"application/json"}}, Body: o.JWKS()}
		}
		return Reply{Status: http.StatusNotFound, Body: []byte(`{"error":"not_found"}`)}
	})
	o.Handle("POST /token", o.token)
	return o
}

// KeyID is the kid of the signing key.
func (o *OIDC) KeyID() string { return o.kid }

// PublicKey is the verification key.
func (o *OIDC) PublicKey() crypto.PublicKey { return o.signer.Public() }

// TokenError makes the token endpoint answer err until cleared with nil.
func (o *OIDC) TokenError(err *OAuthError) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.tokenError = err
}

func (o *OIDC) issuer(r *http.Request) string {
	if o.Issuer != "" {
		return o.Issuer
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func (o *OIDC) discovery(r *http.Request) Reply {
	iss := o.issuer(r)
	doc := map[string]any{
		"issuer":                                iss,
		"jwks_uri":                              iss + o.JWKSPath,
		"token_endpoint":                        iss + "/token",
		"grant_types_supported":                 []string{"client_credentials", "urn:ietf:params:oauth:grant-type:token-exchange", "refresh_token"},
		"id_token_signing_alg_values_supported": []string{o.alg},
		"response_types_supported":              []string{"code"},
		"subject_types_supported":               []string{"public"},
	}
	for k, v := range o.Discovery {
		doc[k] = v
	}
	b, _ := json.Marshal(doc)
	return Reply{Header: http.Header{"Content-Type": {"application/json"}}, Body: b}
}

// JWKS returns the public key set document.
func (o *OIDC) JWKS() []byte {
	key := map[string]string{"kid": o.kid, "alg": o.alg, "use": "sig"}
	switch pub := o.signer.Public().(type) {
	case *rsa.PublicKey:
		key["kty"] = "RSA"
		key["n"] = base64.RawURLEncoding.EncodeToString(pub.N.Bytes())
		key["e"] = base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes())
	case *ecdsa.PublicKey:
		ecdh, err := pub.ECDH()
		if err != nil {
			panic(err)
		}
		raw := ecdh.Bytes() // 0x04 || X || Y
		key["kty"], key["crv"] = "EC", "P-256"
		key["x"] = base64.RawURLEncoding.EncodeToString(raw[1:33])
		key["y"] = base64.RawURLEncoding.EncodeToString(raw[33:])
	}
	b, _ := json.Marshal(map[string]any{"keys": []map[string]string{key}})
	return b
}

// Sign returns a compact JWT of claims signed with the provider's key. It
// adds nothing: set iss, aud and times explicitly, or use Mint.
func (o *OIDC) Sign(claims map[string]any) string {
	method := jwt.GetSigningMethod(o.alg)
	t := jwt.NewWithClaims(method, jwt.MapClaims(claims))
	t.Header["kid"] = o.kid
	s, err := t.SignedString(o.signer)
	if err != nil {
		panic(err)
	}
	return s
}

// Mint signs claims after filling iss (the given issuer, or o.Issuer), aud,
// iat and exp when they are absent.
func (o *OIDC) Mint(issuer string, claims map[string]any) string {
	now := time.Now
	if o.Now != nil {
		now = o.Now
	}
	ttl := o.TTL
	if ttl == 0 {
		ttl = time.Hour
	}
	if issuer == "" {
		issuer = o.Issuer
	}
	out := map[string]any{"iss": issuer, "iat": now().Unix(), "exp": now().Add(ttl).Unix()}
	if o.Audience != "" {
		out["aud"] = o.Audience
	}
	for k, v := range claims {
		out[k] = v
	}
	return o.Sign(out)
}

func (o *OIDC) token(r *http.Request, body []byte) Reply {
	o.mu.Lock()
	failure := o.tokenError
	o.mu.Unlock()
	if failure != nil {
		status := failure.Status
		if status == 0 {
			status = http.StatusBadRequest
		}
		b, _ := json.Marshal(failure)
		return Reply{Status: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: b}
	}
	form, err := url.ParseQuery(string(body))
	if err != nil {
		b, _ := json.Marshal(OAuthError{Code: "invalid_request", Description: "malformed form body"})
		return Reply{Status: http.StatusBadRequest, Body: b}
	}
	subject := form.Get("client_id")
	if subject == "" {
		if user, _, ok := r.BasicAuth(); ok {
			subject = user
		}
	}
	if subject == "" {
		subject = "fake-client"
	}
	claims := map[string]any{"sub": subject}
	if scope := form.Get("scope"); scope != "" {
		claims["scope"] = scope
	}
	if aud := form.Get("audience"); aud != "" {
		claims["aud"] = aud
	}
	if o.Claims != nil {
		for k, v := range o.Claims(form) {
			claims[k] = v
		}
	}
	ttl := o.TTL
	if ttl == 0 {
		ttl = time.Hour
	}
	res := map[string]any{"access_token": o.Mint(o.issuer(r), claims), "token_type": "Bearer", "expires_in": int(ttl.Seconds())}
	if form.Get("grant_type") == "urn:ietf:params:oauth:grant-type:token-exchange" {
		res["issued_token_type"] = "urn:ietf:params:oauth:token-type:access_token"
	}
	if scope := form.Get("scope"); scope != "" {
		res["scope"] = scope
	}
	b, _ := json.Marshal(res)
	return Reply{Header: http.Header{"Content-Type": {"application/json"}, "Cache-Control": {"no-store"}}, Body: b}
}
