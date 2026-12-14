package api

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

const (
	processAssertionType   = "aiplex-process+jwt"
	processAssertionKind   = "baic-process-assertion"
	processAssertionTTL    = 30 * time.Second
	processDenialCode      = "APPROVED_PROCESS_REQUIRED"
	processDenialMessage   = "Business AI Code requires an approved Antigravity process assertion"
	processUnavailableCode = "PROCESS_VERIFICATION_UNAVAILABLE"
)

// BAICProcessVerifier verifies assertions issued by a separately trusted process broker.
type BAICProcessVerifier struct {
	key      *ecdsa.PublicKey
	issuer   string
	audience string
	signer   string
	builds   map[string]bool
}

// LoadBAICProcessVerifier loads deployment pins. An empty path disables enforcement.
func LoadBAICProcessVerifier(path, userIssuer string) (*BAICProcessVerifier, error) {
	if path == "" {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open BAIC process verifier configuration: %w", err)
	}
	data, err := io.ReadAll(io.LimitReader(f, (64<<10)+1))
	if closeErr := f.Close(); err != nil || closeErr != nil || len(data) > 64<<10 {
		return nil, errors.New("unreadable or oversized BAIC process verifier configuration")
	}
	var cfg struct {
		Issuer    string   `json:"issuer"`
		Audience  string   `json:"audience"`
		PublicKey string   `json:"public_key"`
		Signer    string   `json:"antigravity_signer"`
		Builds    []string `json:"antigravity_builds"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil || dec.Decode(new(any)) != io.EOF {
		return nil, errors.New("invalid BAIC process verifier configuration")
	}
	if !validProcessPin(cfg.Issuer) || cfg.Issuer == userIssuer || !validProcessPin(cfg.Audience) ||
		!validProcessPin(cfg.Signer) || len(cfg.Builds) == 0 {
		return nil, errors.New("BAIC process verifier requires a dedicated broker issuer, audience, Antigravity signer, and build digests")
	}
	der, err := base64.StdEncoding.Strict().DecodeString(cfg.PublicKey)
	if err != nil {
		return nil, errors.New("BAIC process verifier public_key must be a base64 DER P-256 public key")
	}
	parsedKey, err := x509.ParsePKIXPublicKey(der)
	key, ok := parsedKey.(*ecdsa.PublicKey)
	if err != nil || !ok || key.Curve != elliptic.P256() {
		return nil, errors.New("BAIC process verifier public_key must be a base64 DER P-256 public key")
	}
	builds := make(map[string]bool, len(cfg.Builds))
	for _, build := range cfg.Builds {
		decoded, err := hex.DecodeString(build)
		if err != nil || len(decoded) != sha256.Size || build != strings.ToLower(build) {
			return nil, errors.New("BAIC Antigravity build digests must be lowercase SHA-256 hex")
		}
		builds[build] = true
	}
	return &BAICProcessVerifier{key: key, issuer: cfg.Issuer, audience: cfg.Audience, signer: cfg.Signer, builds: builds}, nil
}

func validProcessPin(value string) bool {
	return value != "" && len(value) <= 512 && value == strings.TrimSpace(value) && !strings.ContainsAny(value, "\r\n\t\x00")
}

type processRoute struct {
	Channel     string `json:"channel"`
	Method      string `json:"method"`
	Target      string `json:"target"`
	AccessPoint string `json:"access_point,omitempty"`
	Proxy       string `json:"proxy,omitempty"`
	QuerySHA256 string `json:"query_sha256,omitempty"`
	BodySHA256  string `json:"body_sha256"`
}

type processClaims struct {
	jwt.RegisteredClaims
	Tenant string       `json:"tenant_id"`
	Actor  string       `json:"actor_id,omitempty"`
	App    string       `json:"app"`
	Signer string       `json:"signer"`
	Build  string       `json:"build_sha256"`
	Route  processRoute `json:"route"`
}

func (v *BAICProcessVerifier) admit(ctx context.Context, store resources.Store, now time.Time, assertion, tenant, principal, actor string, route processRoute) *execution.StatusError {
	denied := &execution.StatusError{Status: http.StatusForbidden, Code: processDenialCode, Message: processDenialMessage}
	if assertion == "" || len(assertion) > egresscallout.MaxProcessAssertionBytes || tenant == "" || principal == "" {
		return denied
	}
	var claims processClaims
	_, err := jwt.ParseWithClaims(assertion, &claims, func(token *jwt.Token) (any, error) {
		if token.Header["typ"] != processAssertionType {
			return nil, errors.New("unexpected assertion type")
		}
		return v.key, nil
	}, jwt.WithValidMethods([]string{"ES256"}), jwt.WithIssuer(v.issuer), jwt.WithAudience(v.audience),
		jwt.WithExpirationRequired(), jwt.WithIssuedAt(), jwt.WithTimeFunc(func() time.Time { return now }),
		jwt.WithStrictDecoding())
	nonce, nonceErr := base64.RawURLEncoding.Strict().DecodeString(claims.ID)
	if err != nil || nonceErr != nil || len(nonce) != 16 || claims.IssuedAt == nil ||
		len(claims.Audience) != 1 || claims.ExpiresAt.Sub(claims.IssuedAt.Time) > processAssertionTTL ||
		claims.Subject != principal || claims.Tenant != tenant || claims.Actor != actor ||
		claims.App != "antigravity" || claims.Signer != v.signer || !v.builds[claims.Build] || claims.Route != route {
		return denied
	}
	err = claimProcessAssertion(ctx, store, tenant, nonce, now, claims.ExpiresAt.Time)
	switch {
	case errors.Is(err, errProcessReplay):
		return denied
	case err != nil:
		return &execution.StatusError{Status: http.StatusServiceUnavailable, Code: processUnavailableCode, Message: "process assertion replay check unavailable"}
	default:
		return nil
	}
}

var errProcessReplay = errors.New("process assertion already used")

// Each shard holds only recent nonces. Pruning needs no worker or extra store.
func claimProcessAssertion(ctx context.Context, store resources.Store, tenant string, nonce []byte, now, expires time.Time) error {
	if store == nil {
		return errors.New("process assertion store unavailable")
	}
	shard := sha256.Sum256(nonce)
	id := hex.EncodeToString(shard[:1])
	nonceKey := base64.RawURLEncoding.EncodeToString(nonce)
	for range 8 {
		rec, err := store.Get(ctx, tenant, processAssertionKind, id)
		used := make(map[string]int64)
		switch {
		case errors.Is(err, resources.ErrNotFound):
			rec = resources.Record{TenantID: tenant, Kind: processAssertionKind, ID: id}
		case err != nil:
			return err
		default:
			if err := json.Unmarshal(rec.Spec, &used); err != nil || used == nil {
				return errors.New("invalid process assertion replay state")
			}
		}
		// Retain expired nonces through clock skew between server replicas.
		for key, deadline := range used {
			if deadline <= now.Add(-time.Minute).Unix() {
				delete(used, key)
			}
		}
		if _, exists := used[nonceKey]; exists {
			return errProcessReplay
		}
		if len(used) >= 1024 {
			return errors.New("process assertion shard capacity exceeded")
		}
		used[nonceKey] = expires.Unix()
		rec.Spec, err = json.Marshal(used)
		if err != nil {
			return err
		}
		if _, err := store.Put(ctx, rec, rec.Revision); !errors.Is(err, resources.ErrConflict) {
			return err
		}
	}
	return errors.New("process assertion replay check contended")
}

type processEvidenceKey struct{}

type managedProcessEvidence struct {
	assertion string
	route     processRoute
	body      hash.Hash
	once      sync.Once
	result    *execution.StatusError
}

func (h *ConnectedHandler) captureManagedProcess(r *http.Request) *http.Request {
	if h.BAICProcess == nil || r.Context().Value(processEvidenceKey{}) != nil {
		return r
	}
	values := r.Header.Values(egresscallout.ProcessAssertionHeader)
	if len(values) != 1 || len(values[0]) > egresscallout.MaxProcessAssertionBytes {
		return r
	}
	proof := &managedProcessEvidence{
		assertion: values[0],
		route: processRoute{
			Channel: "managed",
			Method:  r.Method,
			Target:  r.URL.RequestURI(),
		},
		body: sha256.New(),
	}
	if r.Body != nil {
		r.Body = processEvidenceBody{Reader: io.TeeReader(r.Body, proof.body), Closer: r.Body}
	}
	r.Header.Del(egresscallout.ProcessAssertionHeader)
	return r.WithContext(context.WithValue(r.Context(), processEvidenceKey{}, proof))
}

type processEvidenceBody struct {
	io.Reader
	io.Closer
}

func (h *ConnectedHandler) admitManagedProcess(r *http.Request, tenant string) *execution.StatusError {
	if h.BAICProcess == nil {
		return nil
	}
	proof, _ := r.Context().Value(processEvidenceKey{}).(*managedProcessEvidence)
	identity := GetWIFIdentity(r.Context())
	if proof == nil || identity == nil {
		return &execution.StatusError{Status: http.StatusForbidden, Code: processDenialCode, Message: processDenialMessage}
	}
	// One HTTP exchange may invoke multiple internal routing attempts.
	proof.once.Do(func() {
		route := proof.route
		route.BodySHA256 = hex.EncodeToString(proof.body.Sum(nil))
		proof.result = h.BAICProcess.admit(r.Context(), h.Store, time.Now(), proof.assertion,
			tenant, identity.PrincipalID, identity.ActorID, route)
	})
	return proof.result
}

func (h *ConnectedHandler) admitEgressProcess(ctx context.Context, id egresscallout.Identity, req egresscallout.EvaluateRequest, apID string, state *egressExchangeState) *execution.StatusError {
	var assertion, queryDigest string
	if state != nil {
		values := state.r.Header.Values(egresscallout.ProcessAssertionHeader)
		if len(values) == 1 {
			assertion = values[0]
		}
		values = state.r.Header.Values(egresscallout.ProcessQueryDigestHeader)
		if len(values) > 0 {
			digest, err := hex.DecodeString(values[0])
			if len(values) != 1 || err != nil || len(digest) != sha256.Size || values[0] != strings.ToLower(values[0]) {
				assertion = ""
			} else {
				queryDigest = values[0]
			}
		}
	}
	if assertion == "" || len(assertion) > egresscallout.MaxProcessAssertionBytes || strings.Contains(req.DestinationPath, "?") {
		return &execution.StatusError{Status: http.StatusForbidden, Code: processDenialCode, Message: processDenialMessage}
	}
	var body bytes.Buffer
	if len(req.Body) != 0 {
		// JSON envelopes can reformat the embedded JSON for transport.
		if err := json.Compact(&body, req.Body); err != nil {
			return &execution.StatusError{Status: http.StatusForbidden, Code: processDenialCode, Message: processDenialMessage}
		}
	}
	digest := sha256.Sum256(body.Bytes())
	route := processRoute{
		Channel:     "egress",
		Method:      req.Method,
		Target:      "https://" + req.DestinationHost + req.DestinationPath,
		AccessPoint: apID,
		Proxy:       req.ProxyID,
		QuerySHA256: queryDigest,
		BodySHA256:  hex.EncodeToString(digest[:]),
	}
	return h.BAICProcess.admit(ctx, h.Store, time.Now(), assertion, id.TenantID, id.PrincipalID, id.ActorID, route)
}
