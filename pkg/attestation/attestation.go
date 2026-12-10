// Package attestation implements tenant-scoped, content-addressed, optionally
// Ed25519-signed workspace and sandbox posture attestations persisted via
// pkg/resources.Store.
//
// Security properties:
//   - Fail closed: malformed hashes, negative file counts, unknown sandbox enums,
//     oversized or control-character-bearing IDs/paths, missing run/request
//     correlation IDs, and invalid signatures are rejected.
//   - Unknown is never zero: omitted workspace file counts (*int) and sandbox
//     booleans (*bool) remain nil rather than coalescing to 0 or false.
//   - Pinned vs embedded key verification: VerifyRunnerSignature verifies
//     signatures against an operator-supplied pinned public key whenever
//     provided (the trust anchor in production via WithPinnedPublicKey or
//     KeyResolver), and falls back to the attestation's self-asserted
//     RunnerPublicKeyPEM only when pinnedPub is nil (which proves internal
//     cryptographic consistency with the embedded key, not runner identity).
package attestation

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// Kind is the pkg/resources.Store resource kind for workspace attestations.
	Kind = "workspace-attestation"

	// MaxFieldBytes bounds paths, URIs, and identifiers.
	MaxFieldBytes = 256

	// MaxPublicKeyPEMBytes bounds an embedded Ed25519 SPKI PEM public key.
	MaxPublicKeyPEMBytes = 4096

	// MaxSignatureBytes bounds an encoded Ed25519 signature string.
	MaxSignatureBytes = 256
)

// Signature verification statuses.
const (
	SignatureStatusVerified   = "verified"
	SignatureStatusUnverified = "unverified"
	SignatureStatusInvalid    = "invalid"
)

// SandboxPosture runtime values.
const (
	RuntimeBwrap        = "bwrap"
	RuntimeContainer    = "container"
	RuntimeMicrosandbox = "microsandbox"
	RuntimeDirect       = "direct"
	RuntimeUnknown      = "unknown"
)

// SandboxPosture isolation_level values.
const (
	IsolationKernel    = "kernel"
	IsolationContainer = "container"
	IsolationMicroVM   = "microvm"
	IsolationNone      = "none"
	IsolationUnknown   = "unknown"
)

// SandboxPosture network_policy values.
const (
	NetworkDenyAll      = "deny_all"
	NetworkAllowlist    = "allowlist"
	NetworkUnrestricted = "unrestricted"
	NetworkUnknown      = "unknown"
)

var (
	// ErrInvalid indicates a malformed or incomplete workspace attestation or query.
	ErrInvalid = errors.New("attestation: invalid workspace attestation")

	// ErrInvalidSignature indicates a malformed, unresolvable, unpinned-mismatch,
	// or cryptographically invalid runner signature.
	ErrInvalidSignature = errors.New("attestation: invalid runner signature")

	// ErrForbidden indicates caller visibility or access denial.
	ErrForbidden = errors.New("attestation: access denied")

	sha256Pattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// WorkspaceSnapshot captures content-addressed git/tree digests and optional
// file counts for a workspace execution. Omitted/unknown file counts remain nil.
type WorkspaceSnapshot struct {
	BeforeTreeHash   string `json:"before_tree_hash,omitempty"`
	AfterTreeHash    string `json:"after_tree_hash,omitempty"`
	DiffDigest       string `json:"diff_digest,omitempty"`
	SnapshotID       string `json:"snapshot_id,omitempty"`
	ParentSnapshotID string `json:"parent_snapshot_id,omitempty"`
	ChangedFiles     *int   `json:"changed_files,omitempty"`
	AddedFiles       *int   `json:"added_files,omitempty"`
	ModifiedFiles    *int   `json:"modified_files,omitempty"`
	DeletedFiles     *int   `json:"deleted_files,omitempty"`
}

// Clone returns a deep copy of WorkspaceSnapshot, preserving nil pointers.
func (s WorkspaceSnapshot) Clone() WorkspaceSnapshot {
	cp := s
	cp.ChangedFiles = cloneIntPtr(s.ChangedFiles)
	cp.AddedFiles = cloneIntPtr(s.AddedFiles)
	cp.ModifiedFiles = cloneIntPtr(s.ModifiedFiles)
	cp.DeletedFiles = cloneIntPtr(s.DeletedFiles)
	return cp
}

// Validate checks WorkspaceSnapshot hashes, IDs, and pointer counts without
// coalescing nil counts to zero.
func (s WorkspaceSnapshot) Validate() error {
	for _, h := range []struct {
		name string
		val  string
	}{
		{"before_tree_hash", s.BeforeTreeHash},
		{"after_tree_hash", s.AfterTreeHash},
		{"diff_digest", s.DiffDigest},
	} {
		if h.val != "" && !sha256Pattern.MatchString(h.val) {
			return fmt.Errorf("%w: workspace.%s must match ^sha256:[0-9a-f]{64}$", ErrInvalid, h.name)
		}
	}
	if err := validateOptionalBounded("workspace.snapshot_id", s.SnapshotID); err != nil {
		return err
	}
	if err := validateOptionalBounded("workspace.parent_snapshot_id", s.ParentSnapshotID); err != nil {
		return err
	}
	for _, c := range []struct {
		name string
		val  *int
	}{
		{"changed_files", s.ChangedFiles},
		{"added_files", s.AddedFiles},
		{"modified_files", s.ModifiedFiles},
		{"deleted_files", s.DeletedFiles},
	} {
		if c.val != nil && *c.val < 0 {
			return fmt.Errorf("%w: workspace.%s cannot be negative", ErrInvalid, c.name)
		}
	}
	return nil
}

// SandboxPosture records the sandbox isolation and network posture observed for
// a workspace execution. Omitted enum fields normalize to "unknown"; omitted
// boolean flags remain nil.
type SandboxPosture struct {
	Runtime         string `json:"runtime"`
	IsolationLevel  string `json:"isolation_level"`
	NetworkPolicy   string `json:"network_policy"`
	SeccompEnforced *bool  `json:"seccomp_enforced,omitempty"`
	ReadOnlyBase    *bool  `json:"read_only_base,omitempty"`
}

// Clone returns a deep copy of SandboxPosture, preserving nil pointers.
func (p SandboxPosture) Clone() SandboxPosture {
	cp := p
	cp.SeccompEnforced = cloneBoolPtr(p.SeccompEnforced)
	cp.ReadOnlyBase = cloneBoolPtr(p.ReadOnlyBase)
	return cp
}

// Normalize returns a copy of SandboxPosture with omitted enum fields defaulted
// to "unknown". Pointer booleans remain nil when omitted.
func (p SandboxPosture) Normalize() SandboxPosture {
	cp := p.Clone()
	if cp.Runtime == "" {
		cp.Runtime = RuntimeUnknown
	}
	if cp.IsolationLevel == "" {
		cp.IsolationLevel = IsolationUnknown
	}
	if cp.NetworkPolicy == "" {
		cp.NetworkPolicy = NetworkUnknown
	}
	return cp
}

// Validate checks SandboxPosture enum values, treating omitted strings as "unknown".
func (p SandboxPosture) Validate() error {
	norm := p.Normalize()
	switch norm.Runtime {
	case RuntimeBwrap, RuntimeContainer, RuntimeMicrosandbox, RuntimeDirect, RuntimeUnknown:
	default:
		return fmt.Errorf("%w: invalid sandbox.runtime %q", ErrInvalid, p.Runtime)
	}
	switch norm.IsolationLevel {
	case IsolationKernel, IsolationContainer, IsolationMicroVM, IsolationNone, IsolationUnknown:
	default:
		return fmt.Errorf("%w: invalid sandbox.isolation_level %q", ErrInvalid, p.IsolationLevel)
	}
	switch norm.NetworkPolicy {
	case NetworkDenyAll, NetworkAllowlist, NetworkUnrestricted, NetworkUnknown:
	default:
		return fmt.Errorf("%w: invalid sandbox.network_policy %q", ErrInvalid, p.NetworkPolicy)
	}
	return nil
}

// WorkspaceAttestation binds a workspace snapshot and sandbox posture to a
// tenant-scoped AIPlex run/request and verified identity, optionally signed
// with a runner Ed25519 key.
type WorkspaceAttestation struct {
	ID                 string            `json:"id"`
	TenantID           string            `json:"tenant_id"`
	RunID              string            `json:"run_id,omitempty"`
	RequestID          string            `json:"request_id,omitempty"`
	AccessPointID      string            `json:"access_point_id,omitempty"`
	CanonicalURI       string            `json:"canonical_uri,omitempty"`
	PrincipalID        string            `json:"principal_id,omitempty"`
	ActorID            string            `json:"actor_id,omitempty"`
	Workspace          WorkspaceSnapshot `json:"workspace"`
	Sandbox            SandboxPosture    `json:"sandbox"`
	RunnerKeyID        string            `json:"runner_key_id,omitempty"`
	RunnerPublicKeyPEM string            `json:"runner_public_key_pem,omitempty"`
	RunnerSignature    string            `json:"runner_signature,omitempty"`
	SignatureStatus    string            `json:"signature_status"`
	AttestationHash    string            `json:"attestation_hash"`
	CreatedAt          time.Time         `json:"created_at"`
	Revision           uint64            `json:"revision"`
}

// Clone returns a deep copy of WorkspaceAttestation.
func (a WorkspaceAttestation) Clone() WorkspaceAttestation {
	cp := a
	cp.Workspace = a.Workspace.Clone()
	cp.Sandbox = a.Sandbox.Clone()
	if !a.CreatedAt.IsZero() {
		cp.CreatedAt = a.CreatedAt.UTC()
	}
	return cp
}

// Normalize returns a deep copy of WorkspaceAttestation with SandboxPosture
// defaults applied ("unknown" when omitted) while preserving nil pointers.
func (a WorkspaceAttestation) Normalize() WorkspaceAttestation {
	cp := a.Clone()
	cp.Sandbox = cp.Sandbox.Normalize()
	return cp
}

func (a WorkspaceAttestation) validatePayload() error {
	if err := validateRequiredBounded("tenant_id", a.TenantID); err != nil {
		return err
	}
	if err := validateOptionalBounded("run_id", a.RunID); err != nil {
		return err
	}
	if err := validateOptionalBounded("request_id", a.RequestID); err != nil {
		return err
	}
	if a.RunID == "" && a.RequestID == "" {
		return fmt.Errorf("%w: at least one of run_id or request_id is required", ErrInvalid)
	}
	if err := validateOptionalBounded("access_point_id", a.AccessPointID); err != nil {
		return err
	}
	if err := validateOptionalBounded("canonical_uri", a.CanonicalURI); err != nil {
		return err
	}
	if err := validateOptionalBounded("principal_id", a.PrincipalID); err != nil {
		return err
	}
	if err := validateOptionalBounded("actor_id", a.ActorID); err != nil {
		return err
	}
	if err := validateOptionalBounded("runner_key_id", a.RunnerKeyID); err != nil {
		return err
	}
	if err := a.Workspace.Validate(); err != nil {
		return err
	}
	if err := a.Sandbox.Validate(); err != nil {
		return err
	}
	return nil
}

// Validate checks all attestation invariants without mutating the receiver.
func (a WorkspaceAttestation) Validate() error {
	if a.ID != "" {
		if err := validateResourceID("id", a.ID); err != nil {
			return err
		}
	}
	if err := a.validatePayload(); err != nil {
		return err
	}
	if a.RunnerPublicKeyPEM != "" {
		if _, err := ParseRunnerPublicKeyPEM(a.RunnerPublicKeyPEM); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalid, err)
		}
	}
	if a.RunnerSignature != "" {
		if err := validateOptionalBounded("runner_signature", a.RunnerSignature); err != nil {
			return err
		}
	}
	switch a.SignatureStatus {
	case "", SignatureStatusVerified, SignatureStatusUnverified, SignatureStatusInvalid:
	default:
		return fmt.Errorf("%w: invalid signature_status %q", ErrInvalid, a.SignatureStatus)
	}
	if a.AttestationHash != "" && !sha256Pattern.MatchString(a.AttestationHash) {
		return fmt.Errorf("%w: attestation_hash must match ^sha256:[0-9a-f]{64}$", ErrInvalid)
	}
	return nil
}

// NewID generates a random attestation identifier of the form att_<24-hex>.
func NewID() string {
	id, err := newAttestationID()
	if err != nil {
		panic(err)
	}
	return id
}

func newAttestationID() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("attestation: generate id: %w", err)
	}
	return "att_" + hex.EncodeToString(b[:]), nil
}

type canonicalSignEnvelope struct {
	TenantID      string            `json:"tenant_id"`
	RunID         string            `json:"run_id"`
	RequestID     string            `json:"request_id"`
	AccessPointID string            `json:"access_point_id"`
	CanonicalURI  string            `json:"canonical_uri"`
	PrincipalID   string            `json:"principal_id"`
	ActorID       string            `json:"actor_id"`
	Workspace     WorkspaceSnapshot `json:"workspace"`
	Sandbox       SandboxPosture    `json:"sandbox"`
	RunnerKeyID   string            `json:"runner_key_id"`
}

// CanonicalSignPayload returns the deterministic canonical JSON payload over
// {tenant_id, run_id, request_id, access_point_id, canonical_uri, principal_id,
// actor_id, workspace, sandbox, runner_key_id}. Omitted sandbox enums normalize
// to "unknown"; nil file counts and nil sandbox booleans stay omitted.
func CanonicalSignPayload(att WorkspaceAttestation) ([]byte, error) {
	if err := att.validatePayload(); err != nil {
		return nil, err
	}
	env := canonicalSignEnvelope{
		TenantID:      att.TenantID,
		RunID:         att.RunID,
		RequestID:     att.RequestID,
		AccessPointID: att.AccessPointID,
		CanonicalURI:  att.CanonicalURI,
		PrincipalID:   att.PrincipalID,
		ActorID:       att.ActorID,
		Workspace:     att.Workspace.Clone(),
		Sandbox:       att.Sandbox.Normalize(),
		RunnerKeyID:   att.RunnerKeyID,
	}
	return marshalNoEscapeHTML(env)
}

// ComputeAttestationHash computes "sha256:<hex>" over CanonicalSignPayload(att).
func ComputeAttestationHash(att WorkspaceAttestation) (string, error) {
	payload, err := CanonicalSignPayload(att)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(payload)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// SignAttestation normalizes sandbox posture defaults, sets RunnerKeyID (when
// keyID is non-empty) and RunnerPublicKeyPEM from priv, signs CanonicalSignPayload
// with Ed25519, and populates RunnerSignature and AttestationHash. It never
// self-certifies SignatureStatus as verified.
func SignAttestation(att *WorkspaceAttestation, keyID string, priv ed25519.PrivateKey) error {
	if att == nil {
		return fmt.Errorf("%w: attestation is nil", ErrInvalid)
	}
	if err := validateEd25519PrivateKey(priv); err != nil {
		return err
	}
	cp := att.Normalize()
	if keyID != "" {
		if err := validateRequiredBounded("runner_key_id", keyID); err != nil {
			return err
		}
		cp.RunnerKeyID = keyID
	}
	pub := priv.Public().(ed25519.PublicKey)
	pemBytes, err := encodeEd25519PublicKeyPEM(pub)
	if err != nil {
		return err
	}
	cp.RunnerPublicKeyPEM = string(pemBytes)

	payload, err := CanonicalSignPayload(cp)
	if err != nil {
		return err
	}
	sig := ed25519.Sign(priv, payload)
	cp.RunnerSignature = base64.StdEncoding.EncodeToString(sig)

	sum := sha256.Sum256(payload)
	cp.AttestationHash = "sha256:" + hex.EncodeToString(sum[:])

	if err := cp.Validate(); err != nil {
		return err
	}
	*att = cp
	return nil
}

// VerifyRunnerSignature checks att.RunnerSignature over CanonicalSignPayload(att).
//
// When att.RunnerSignature == "", it returns (false, nil) unless
// att.SignatureStatus == "invalid" (in which case it fails closed).
//
// Verification mode:
//   - Pinned verification (pinnedPub != nil): verifies strictly against
//     pinnedPub. If RunnerPublicKeyPEM is also populated, it must decode to the
//     same Ed25519 key (preventing key-mismatch metadata smuggling).
//   - Embedded verification (pinnedPub == nil): verifies against the
//     self-asserted RunnerPublicKeyPEM embedded in att. This proves internal
//     cryptographic integrity against that embedded key only, NOT trust in the
//     runner's identity; production callers should supply pinnedPub via
//     WithPinnedPublicKey or WithKeyResolver.
//
// Any malformed signature, missing/mismatched key, or verification failure
// fails closed returning (false, err) wrapping ErrInvalidSignature.
func VerifyRunnerSignature(att WorkspaceAttestation, pinnedPub ed25519.PublicKey) (bool, error) {
	if att.RunnerSignature == "" {
		if att.SignatureStatus == SignatureStatusInvalid {
			return false, fmt.Errorf("%w: attestation signature status is invalid", ErrInvalidSignature)
		}
		return false, nil
	}
	payload, err := CanonicalSignPayload(att)
	if err != nil {
		return false, fmt.Errorf("%w: %w", ErrInvalidSignature, err)
	}
	sig, err := decodeRunnerSignature(att.RunnerSignature)
	if err != nil {
		return false, fmt.Errorf("%w: %v", ErrInvalidSignature, err)
	}

	var verifyKey ed25519.PublicKey
	if pinnedPub != nil {
		if len(pinnedPub) != ed25519.PublicKeySize {
			return false, fmt.Errorf("%w: invalid pinned ed25519 public key", ErrInvalidSignature)
		}
		if att.RunnerPublicKeyPEM != "" {
			embPub, pErr := ParseRunnerPublicKeyPEM(att.RunnerPublicKeyPEM)
			if pErr != nil {
				return false, fmt.Errorf("%w: malformed embedded runner_public_key_pem: %v", ErrInvalidSignature, pErr)
			}
			if !embPub.Equal(pinnedPub) {
				return false, fmt.Errorf("%w: embedded runner_public_key_pem does not match pinned key", ErrInvalidSignature)
			}
		}
		verifyKey = pinnedPub
	} else {
		if att.RunnerPublicKeyPEM == "" {
			return false, fmt.Errorf("%w: runner_public_key_pem is required when no pinned key is supplied", ErrInvalidSignature)
		}
		embPub, pErr := ParseRunnerPublicKeyPEM(att.RunnerPublicKeyPEM)
		if pErr != nil {
			return false, fmt.Errorf("%w: %v", ErrInvalidSignature, pErr)
		}
		verifyKey = embPub
	}

	if !ed25519.Verify(verifyKey, payload, sig) {
		return false, fmt.Errorf("%w: ed25519 signature verification failed", ErrInvalidSignature)
	}
	return true, nil
}

// ParseRunnerPublicKeyPEM parses a single SPKI "PUBLIC KEY" PEM block
// containing an Ed25519 public key, rejecting trailing data or other key types.
func ParseRunnerPublicKeyPEM(pemText string) (ed25519.PublicKey, error) {
	if pemText == "" || len(pemText) > MaxPublicKeyPEMBytes || !utf8.ValidString(pemText) || strings.ContainsRune(pemText, 0) {
		return nil, errors.New("runner_public_key_pem must be valid UTF-8 PEM within size bounds")
	}
	block, rest := pem.Decode([]byte(pemText))
	if block == nil {
		return nil, errors.New("runner_public_key_pem is not valid PEM")
	}
	if len(bytes.TrimSpace(rest)) != 0 {
		return nil, errors.New("runner_public_key_pem must contain a single PEM block")
	}
	if block.Type != "PUBLIC KEY" {
		return nil, fmt.Errorf("runner_public_key_pem must have type PUBLIC KEY, got %q", block.Type)
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse runner public key: %w", err)
	}
	pub, ok := parsed.(ed25519.PublicKey)
	if !ok || len(pub) != ed25519.PublicKeySize {
		return nil, errors.New("runner_public_key_pem must be an Ed25519 public key")
	}
	return append(ed25519.PublicKey(nil), pub...), nil
}

func encodeEd25519PublicKeyPEM(pub ed25519.PublicKey) ([]byte, error) {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return nil, fmt.Errorf("%w: marshal public key: %v", ErrInvalid, err)
	}
	return pem.EncodeToMemory(&pem.Block{
		Type:  "PUBLIC KEY",
		Bytes: der,
	}), nil
}

func validateEd25519PrivateKey(priv ed25519.PrivateKey) error {
	if len(priv) != ed25519.PrivateKeySize {
		return fmt.Errorf("%w: invalid ed25519 private key length", ErrInvalid)
	}
	derived := ed25519.NewKeyFromSeed(priv.Seed())
	if subtle.ConstantTimeCompare(derived, priv) != 1 {
		return fmt.Errorf("%w: inconsistent ed25519 private key", ErrInvalid)
	}
	return nil
}

func decodeRunnerSignature(encoded string) ([]byte, error) {
	if encoded == "" || len(encoded) > MaxSignatureBytes {
		return nil, errors.New("signature length out of bounds")
	}
	if strings.ContainsAny(encoded, " \t\r\n") {
		return nil, errors.New("signature must not contain whitespace")
	}
	for _, enc := range []*base64.Encoding{
		base64.StdEncoding.Strict(),
		base64.RawStdEncoding.Strict(),
		base64.URLEncoding.Strict(),
		base64.RawURLEncoding.Strict(),
	} {
		sig, err := enc.DecodeString(encoded)
		if err == nil && len(sig) == ed25519.SignatureSize {
			return sig, nil
		}
	}
	return nil, errors.New("signature must be base64-encoded 64-byte Ed25519 signature")
}

func validateRequiredBounded(field, value string) error {
	if value == "" {
		return fmt.Errorf("%w: %s is required", ErrInvalid, field)
	}
	return validateOptionalBounded(field, value)
}

func validateOptionalBounded(field, value string) error {
	if value == "" {
		return nil
	}
	if len(value) > MaxFieldBytes || !utf8.ValidString(value) {
		return fmt.Errorf("%w: %s exceeds %d bytes or is invalid UTF-8", ErrInvalid, field, MaxFieldBytes)
	}
	if strings.TrimSpace(value) != value {
		return fmt.Errorf("%w: %s must not have leading or trailing whitespace", ErrInvalid, field)
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return fmt.Errorf("%w: %s contains control characters", ErrInvalid, field)
		}
	}
	return nil
}

func validateResourceID(field, value string) error {
	if err := validateRequiredBounded(field, value); err != nil {
		return err
	}
	if value == "." || value == ".." || strings.ContainsAny(value, "/\\") {
		return fmt.Errorf("%w: %s contains disallowed path characters", ErrInvalid, field)
	}
	for _, r := range value {
		if unicode.IsSpace(r) {
			return fmt.Errorf("%w: %s must not contain whitespace", ErrInvalid, field)
		}
	}
	return nil
}

func marshalNoEscapeHTML(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	out := buf.Bytes()
	if len(out) > 0 && out[len(out)-1] == '\n' {
		out = out[:len(out)-1]
	}
	return out, nil
}

func cloneIntPtr(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneBoolPtr(p *bool) *bool {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
