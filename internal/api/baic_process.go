package api

import (
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/fleet"
	"github.com/vamsiramakrishnan/aiplex/pkg/processproof"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

const (
	processAssertionType   = processproof.AssertionType
	processAssertionKind   = "baic-process-assertion"
	processAssertionTTL    = 30 * time.Second
	processDenialCode      = "APPROVED_PROCESS_REQUIRED"
	processDenialMessage   = "Business AI Code requires an approved Antigravity process assertion"
	processUnavailableCode = "PROCESS_VERIFICATION_UNAVAILABLE"
)

// BAICProcessVerifier verifies assertions issued by a separately trusted process broker.
type BAICProcessVerifier struct {
	key          *ecdsa.PublicKey
	roots        map[string]*ecdsa.PublicKey
	revoked      map[string]bool
	nonceStore   bool
	requireFleet bool
	issuer       string
	audience     string
	signer       string
	builds       map[string]bool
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
		Issuer         string            `json:"issuer"`
		Audience       string            `json:"audience"`
		PublicKey      string            `json:"public_key"`
		EnrollmentKeys map[string]string `json:"enrollment_keys"`
		RequireFleet   bool              `json:"require_fleet_enrollment"`
		Revoked        []string          `json:"revoked_devices"`
		Replay         string            `json:"replay_store"`
		Signer         string            `json:"antigravity_signer"`
		Builds         []string          `json:"antigravity_builds"`
	}
	if processproof.DecodeStrict(data, &cfg) != nil {
		return nil, errors.New("invalid BAIC process verifier configuration")
	}
	if !processproof.ValidID(cfg.Issuer) || cfg.Issuer == userIssuer || !processproof.ValidID(cfg.Audience) ||
		!processproof.ValidID(cfg.Signer) || len(cfg.Builds) == 0 {
		return nil, errors.New("BAIC process verifier requires a dedicated broker issuer, audience, Antigravity signer, and build digests")
	}
	v := &BAICProcessVerifier{requireFleet: cfg.RequireFleet, issuer: cfg.Issuer, audience: cfg.Audience, signer: cfg.Signer, builds: make(map[string]bool), revoked: make(map[string]bool)}
	switch cfg.Replay {
	case "", "shards":
	case "nonce":
		v.nonceStore = true
	default:
		return nil, errors.New("BAIC replay_store must be shards or nonce")
	}
	if cfg.EnrollmentKeys != nil {
		if cfg.PublicKey != "" {
			return nil, errors.New("choose enrollment_keys or public_key, never both")
		}
		v.roots, err = processproof.Roots(cfg.EnrollmentKeys)
		if err != nil {
			return nil, err
		}
		for _, id := range cfg.Revoked {
			if !processproof.ValidID(id) {
				return nil, errors.New("invalid revoked device ID")
			}
			v.revoked[id] = true
		}
	} else {
		if len(cfg.Revoked) > 0 || cfg.RequireFleet {
			return nil, errors.New("revoked_devices and require_fleet_enrollment need enrollment_keys")
		}
		v.key, err = processproof.ParsePublicKey(cfg.PublicKey)
		if err != nil {
			return nil, errors.New("BAIC process verifier public_key must be a base64 DER P-256 public key")
		}
	}
	for _, build := range cfg.Builds {
		if !processproof.ValidDigest(build) {
			return nil, errors.New("BAIC Antigravity build digests must be lowercase SHA-256 hex")
		}
		v.builds[build] = true
	}
	return v, nil
}

type processRoute = processproof.Route
type processClaims = processproof.Claims

// CheckStore rejects unsupported replay storage before opening a listener.
// Never switch replay histories automatically during an upgrade.
func (v *BAICProcessVerifier) CheckStore(store resources.Store) error {
	if v != nil && v.nonceStore {
		if _, ok := store.(resources.NonceStore); !ok {
			return errors.New("BAIC replay_store nonce needs Firestore, PostgreSQL or SQLite with nonce support")
		}
	}
	return nil
}

func (v *BAICProcessVerifier) verificationKey(c *processClaims, now time.Time, device *processproof.Enrollment) (*ecdsa.PublicKey, error) {
	if v.key != nil && c.Enrollment == "" {
		return v.key, nil
	}
	e, err := processproof.VerifyEnrollment(c.Enrollment, v.roots, v.issuer, v.audience, now)
	if err != nil || v.revoked[e.DeviceID] || e.Tenant != c.Tenant || e.Principal != c.Subject || e.Actor != c.Actor {
		return nil, errors.New("device enrollment required")
	}
	*device = e
	return processproof.ParsePublicKey(e.PublicKey)
}

func (v *BAICProcessVerifier) admit(ctx context.Context, store resources.Store, now time.Time, assertion, tenant, principal, actor string, route processRoute) *execution.StatusError {
	denied := &execution.StatusError{Status: http.StatusForbidden, Code: processDenialCode, Message: processDenialMessage}
	if assertion == "" || len(assertion) > egresscallout.MaxProcessAssertionBytes || tenant == "" || principal == "" {
		return denied
	}
	var claims processClaims
	var device processproof.Enrollment
	_, err := jwt.ParseWithClaims(assertion, &claims, func(token *jwt.Token) (any, error) {
		if token.Header["typ"] != processAssertionType {
			return nil, errors.New("unexpected assertion type")
		}
		return v.verificationKey(&claims, now, &device)
	}, jwt.WithValidMethods([]string{"ES256"}), jwt.WithIssuer(v.issuer), jwt.WithAudience(v.audience),
		jwt.WithExpirationRequired(), jwt.WithIssuedAt(), jwt.WithTimeFunc(func() time.Time { return now }),
		jwt.WithStrictDecoding())
	nonce, nonceErr := base64.RawURLEncoding.Strict().DecodeString(claims.ID)
	if err != nil || nonceErr != nil || len(nonce) != 16 || claims.IssuedAt == nil ||
		len(claims.Audience) != 1 || claims.ExpiresAt == nil || !claims.ExpiresAt.After(claims.IssuedAt.Time) || claims.ExpiresAt.Sub(claims.IssuedAt.Time) > processAssertionTTL ||
		claims.Subject != principal || claims.Tenant != tenant || claims.Actor != actor ||
		claims.App != "antigravity" || claims.Signer != v.signer || !v.builds[claims.Build] || claims.Route != route {
		return denied
	}
	if v.requireFleet || device.FleetEnrollmentID != "" {
		active, err := activeProcessDevice(ctx, store, tenant, device)
		if err != nil {
			return &execution.StatusError{Status: http.StatusServiceUnavailable, Code: processUnavailableCode, Message: "fleet enrollment check unavailable"}
		}
		if !active {
			return denied
		}
	}
	err = v.claim(ctx, store, tenant, nonce, now, claims.ExpiresAt.Time)
	switch {
	case errors.Is(err, errProcessReplay):
		return denied
	case err != nil:
		return &execution.StatusError{Status: http.StatusServiceUnavailable, Code: processUnavailableCode, Message: "process assertion replay check unavailable"}
	default:
		return nil
	}
}

// Perform the live read only after verifying both signatures and the human
// identity. Fleet identifies the device principal, distinct from the human.
func activeProcessDevice(ctx context.Context, store resources.Store, tenant string, e processproof.Enrollment) (bool, error) {
	if e.FleetEnrollmentID == "" || !fleet.ValidDeviceID(e.DeviceID) {
		return false, nil
	}
	if store == nil {
		return false, errors.New("fleet store unavailable")
	}
	rec, err := store.Get(ctx, tenant, fleet.KindDevice, e.DeviceID)
	if errors.Is(err, resources.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	dev, err := fleetDecodeDevice(rec)
	if err != nil || dev.PrincipalID == "" || fleet.DeviceID(tenant, dev.PrincipalID) != e.DeviceID {
		return false, errors.New("invalid fleet record")
	}
	return fleetEnrolled(dev) && dev.EnrollmentID == e.FleetEnrollmentID, nil
}

var errProcessReplay = errors.New("process assertion already used")

func (v *BAICProcessVerifier) claim(ctx context.Context, store resources.Store, tenant string, nonce []byte, now, expires time.Time) error {
	if !v.nonceStore {
		return claimProcessAssertion(ctx, store, tenant, nonce, now, expires)
	}
	native, ok := store.(resources.NonceStore)
	if !ok {
		return errors.New("process assertion nonce storage unavailable")
	}
	claimed, err := native.ClaimOnce(ctx, tenant, processAssertionKind, base64.RawURLEncoding.EncodeToString(nonce), expires.Add(time.Minute))
	if err != nil {
		return err
	}
	if !claimed {
		return errProcessReplay
	}
	return nil
}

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
	body      processEvidenceBody
	once      sync.Once
	result    *execution.StatusError
}

func (h *ConnectedHandler) captureManagedProcess(r *http.Request) *http.Request {
	values := r.Header.Values(egresscallout.ProcessAssertionHeader)
	r.Header.Del(egresscallout.ProcessAssertionHeader)
	if h.BAICProcess == nil || r.Context().Value(processEvidenceKey{}) != nil {
		return r
	}
	if len(values) != 1 || values[0] == "" || len(values[0]) > egresscallout.MaxProcessAssertionBytes {
		return r
	}
	proof := &managedProcessEvidence{
		assertion: values[0],
		route: processRoute{
			Channel: "managed",
			Method:  r.Method,
			Target:  r.URL.RequestURI(),
		},
		body: processEvidenceBody{ReadCloser: r.Body, digest: sha256.New(), length: r.ContentLength},
	}
	if r.Body == nil || r.Body == http.NoBody {
		proof.body.terminal = io.EOF
	} else {
		r.Body = &proof.body
	}
	return r.WithContext(context.WithValue(r.Context(), processEvidenceKey{}, proof))
}

// Track the original HTTP stream even when a gateway replaces the request
// body. An outer limit or decoder may stop before this stream reaches EOF.
type processEvidenceBody struct {
	io.ReadCloser
	digest       hash.Hash
	length, read int64
	terminal     error
}

func (b *processEvidenceBody) Read(p []byte) (int, error) {
	if b.terminal != nil {
		return 0, b.terminal
	}
	n, err := b.ReadCloser.Read(p)
	_, _ = b.digest.Write(p[:n])
	b.read += int64(n)
	b.terminal = err
	return n, err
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
		if proof.body.terminal != io.EOF || (proof.body.length >= 0 && proof.body.read != proof.body.length) {
			proof.result = &execution.StatusError{Status: http.StatusForbidden, Code: processDenialCode, Message: processDenialMessage}
			return
		}
		route := proof.route
		route.BodySHA256 = hex.EncodeToString(proof.body.digest.Sum(nil))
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
			if len(values) != 1 || !processproof.ValidDigest(values[0]) {
				assertion = ""
			} else {
				queryDigest = values[0]
			}
		}
	}
	if assertion == "" || len(assertion) > egresscallout.MaxProcessAssertionBytes {
		return &execution.StatusError{Status: http.StatusForbidden, Code: processDenialCode, Message: processDenialMessage}
	}
	route, err := processproof.EgressRoute(req.Method, req.DestinationHost, req.DestinationPath, queryDigest, apID, req.ProxyID, req.Body)
	if err != nil {
		return &execution.StatusError{Status: http.StatusForbidden, Code: processDenialCode, Message: processDenialMessage}
	}
	return h.BAICProcess.admit(ctx, h.Store, time.Now(), assertion, id.TenantID, id.PrincipalID, id.ActorID, route)
}
