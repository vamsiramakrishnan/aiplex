package receipts

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
)

// AlgorithmEd25519 is the canonical signature algorithm identifier for Ed25519 receipts.
const AlgorithmEd25519 = "Ed25519"

// TopUpDecisionReceiptDomain is the canonical domain-separation type for
// signed budget top-up decision receipts.
const TopUpDecisionReceiptDomain = "aiplex.budget.topup.decision.v1"

// Ed25519Signer signs audit export trailers and chain checkpoints with an Ed25519 keypair.
type Ed25519Signer struct {
	keyID  string
	priv   ed25519.PrivateKey
	pub    ed25519.PublicKey
	pubPEM string
}

var _ audit.ExportSigner = (*Ed25519Signer)(nil)

// Checkpoint is a signed attestation of a tenant's audit hash chain head at a point in time.
type Checkpoint struct {
	TenantID     string    `json:"tenant_id"`
	KeyID        string    `json:"key_id"`
	Algorithm    string    `json:"algorithm"`
	ChainSeq     uint64    `json:"chain_seq"`
	HeadHash     string    `json:"head_hash"`
	PublicKeyPEM string    `json:"public_key_pem"`
	EventCount   uint64    `json:"event_count"`
	GeneratedAt  time.Time `json:"generated_at"`
	Signature    string    `json:"signature"`
}

// TopUpDecisionReceipt is an Ed25519-signed receipt attesting an operator's
// decision on a self-service budget top-up request.
type TopUpDecisionReceipt struct {
	Type              string    `json:"type"`
	RequestID         string    `json:"request_id"`
	TenantID          string    `json:"tenant_id"`
	BudgetID          string    `json:"budget_id"`
	PrincipalID       string    `json:"principal_id"`
	Decision          string    `json:"decision"`
	ApprovedAmount    string    `json:"approved_amount,omitempty"`
	Currency          string    `json:"currency,omitempty"`
	Unit              string    `json:"unit"`
	WindowEnd         time.Time `json:"window_end,omitempty"`
	AdjustmentID      string    `json:"adjustment_id,omitempty"`
	AdjustmentEntryID string    `json:"adjustment_entry_id,omitempty"`
	DecidedBy         string    `json:"decided_by"`
	DecidedAt         time.Time `json:"decided_at"`
	KeyID             string    `json:"key_id"`
	PayloadSHA256     string    `json:"payload_sha256"`
	Signature         string    `json:"signature"`
}

type checkpointSigningPayload struct {
	Type         string `json:"type"`
	TenantID     string `json:"tenant_id"`
	KeyID        string `json:"key_id"`
	Algorithm    string `json:"algorithm"`
	ChainSeq     uint64 `json:"chain_seq"`
	HeadHash     string `json:"head_hash"`
	PublicKeyPEM string `json:"public_key_pem"`
	EventCount   uint64 `json:"event_count"`
	GeneratedAt  string `json:"generated_at"`
}

type topUpDecisionSigningPayload struct {
	Type              string `json:"type"`
	RequestID         string `json:"request_id"`
	TenantID          string `json:"tenant_id"`
	BudgetID          string `json:"budget_id"`
	PrincipalID       string `json:"principal_id"`
	Decision          string `json:"decision"`
	ApprovedAmount    string `json:"approved_amount,omitempty"`
	Currency          string `json:"currency,omitempty"`
	Unit              string `json:"unit"`
	WindowEnd         string `json:"window_end,omitempty"`
	AdjustmentID      string `json:"adjustment_id,omitempty"`
	AdjustmentEntryID string `json:"adjustment_entry_id,omitempty"`
	DecidedBy         string `json:"decided_by"`
	DecidedAt         string `json:"decided_at"`
	KeyID             string `json:"key_id"`
}

type exportTrailerSigningPayload struct {
	Type          string `json:"type"`
	ExportStatus  string `json:"export_status"`
	Events        int    `json:"events"`
	NextCursor    string `json:"next_cursor,omitempty"`
	Error         string `json:"error,omitempty"`
	TenantID      string `json:"tenant_id,omitempty"`
	FirstSeq      uint64 `json:"first_seq,omitempty"`
	LastSeq       uint64 `json:"last_seq,omitempty"`
	ChainHeadSeq  uint64 `json:"chain_head_seq,omitempty"`
	ChainHeadHash string `json:"chain_head_hash,omitempty"`
	KeyID         string `json:"key_id"`
	Algorithm     string `json:"algorithm"`
	PublicKeyPEM  string `json:"public_key_pem"`
}

// NewEd25519Signer constructs a signer from an explicit key ID and Ed25519 private key.
func NewEd25519Signer(keyID string, priv ed25519.PrivateKey) (*Ed25519Signer, error) {
	if strings.TrimSpace(keyID) == "" {
		return nil, errors.New("keyID is required")
	}
	if len(priv) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("invalid Ed25519 private key length %d, want %d", len(priv), ed25519.PrivateKeySize)
	}
	derived := ed25519.NewKeyFromSeed(priv.Seed())
	derivedPub := derived.Public().(ed25519.PublicKey)
	if !bytes.Equal(priv[32:], derivedPub) {
		return nil, errors.New("invalid Ed25519 private key: public portion does not match seed")
	}
	privCopy := make(ed25519.PrivateKey, ed25519.PrivateKeySize)
	copy(privCopy, priv)
	pubCopy := make(ed25519.PublicKey, ed25519.PublicKeySize)
	copy(pubCopy, derivedPub)

	pubPEM, err := MarshalPublicKeyPEM(pubCopy)
	if err != nil {
		return nil, err
	}
	return &Ed25519Signer{
		keyID:  keyID,
		priv:   privCopy,
		pub:    pubCopy,
		pubPEM: pubPEM,
	}, nil
}

// NewEphemeralEd25519Signer generates a fresh in-memory Ed25519 keypair for signing.
func NewEphemeralEd25519Signer(keyID string) (*Ed25519Signer, error) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate Ed25519 key: %w", err)
	}
	return NewEd25519Signer(keyID, priv)
}

// KeyID returns the signer's key identifier.
func (s *Ed25519Signer) KeyID() string {
	if s == nil {
		return ""
	}
	return s.keyID
}

// PublicKey returns a copy of the signer's Ed25519 public key.
func (s *Ed25519Signer) PublicKey() ed25519.PublicKey {
	if s == nil || len(s.pub) == 0 {
		return nil
	}
	out := make(ed25519.PublicKey, len(s.pub))
	copy(out, s.pub)
	return out
}

// PublicKeyPEM returns the PKIX PEM encoding of the signer's public key.
func (s *Ed25519Signer) PublicKeyPEM() string {
	if s == nil {
		return ""
	}
	return s.pubPEM
}

// MarshalPublicKeyPEM encodes an Ed25519 public key as a PKIX PEM block.
func MarshalPublicKeyPEM(pub ed25519.PublicKey) (string, error) {
	if len(pub) != ed25519.PublicKeySize {
		return "", fmt.Errorf("invalid Ed25519 public key length %d, want %d", len(pub), ed25519.PublicKeySize)
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return "", fmt.Errorf("marshal public key: %w", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})), nil
}

// MarshalPrivateKeyPEM encodes an Ed25519 private key as a PKCS#8 PEM block.
func MarshalPrivateKeyPEM(priv ed25519.PrivateKey) (string, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return "", fmt.Errorf("invalid Ed25519 private key length %d, want %d", len(priv), ed25519.PrivateKeySize)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return "", fmt.Errorf("marshal private key: %w", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), nil
}

// ParseEd25519PublicKeyPEM parses a PKIX PEM-encoded Ed25519 public key.
func ParseEd25519PublicKeyPEM(pemStr string) (ed25519.PublicKey, error) {
	block, rest := pem.Decode([]byte(pemStr))
	if block == nil || len(bytes.TrimSpace(rest)) > 0 {
		return nil, errors.New("invalid PEM public key")
	}
	if block.Type != "PUBLIC KEY" {
		return nil, fmt.Errorf("unexpected PEM block type %q, want PUBLIC KEY", block.Type)
	}
	key, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse PKIX public key: %w", err)
	}
	pub, ok := key.(ed25519.PublicKey)
	if !ok || len(pub) != ed25519.PublicKeySize {
		return nil, errors.New("PEM key is not an Ed25519 public key")
	}
	return pub, nil
}

// ParseEd25519PrivateKeyPEM parses a PKCS#8 PEM-encoded Ed25519 private key.
func ParseEd25519PrivateKeyPEM(pemStr string) (ed25519.PrivateKey, error) {
	block, rest := pem.Decode([]byte(pemStr))
	if block == nil || len(bytes.TrimSpace(rest)) > 0 {
		return nil, errors.New("invalid PEM private key")
	}
	if block.Type != "PRIVATE KEY" {
		return nil, fmt.Errorf("unexpected PEM block type %q, want PRIVATE KEY", block.Type)
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse PKCS#8 private key: %w", err)
	}
	priv, ok := key.(ed25519.PrivateKey)
	if !ok || len(priv) != ed25519.PrivateKeySize {
		return nil, errors.New("PEM key is not an Ed25519 private key")
	}
	return priv, nil
}

// SignCheckpoint signs a chain-head checkpoint with the signer's Ed25519 private key.
func (s *Ed25519Signer) SignCheckpoint(cp Checkpoint) (Checkpoint, error) {
	if s == nil {
		return Checkpoint{}, errors.New("signer is nil")
	}
	if strings.TrimSpace(cp.TenantID) == "" {
		return Checkpoint{}, errors.New("checkpoint tenant_id is required")
	}
	if cp.GeneratedAt.IsZero() {
		cp.GeneratedAt = time.Now().UTC()
	} else {
		cp.GeneratedAt = cp.GeneratedAt.UTC()
	}
	cp.KeyID = s.keyID
	cp.Algorithm = AlgorithmEd25519
	cp.PublicKeyPEM = s.pubPEM
	cp.Signature = ""

	payload, err := canonicalCheckpointPayload(cp)
	if err != nil {
		return Checkpoint{}, err
	}
	sig := ed25519.Sign(s.priv, payload)
	cp.Signature = base64.StdEncoding.EncodeToString(sig)
	return cp, nil
}

// SignChainHead constructs and signs a Checkpoint from an audit.ChainHead snapshot.
func (s *Ed25519Signer) SignChainHead(head audit.ChainHead) (Checkpoint, error) {
	return s.SignCheckpoint(Checkpoint{
		TenantID:   head.TenantID,
		ChainSeq:   head.ChainSeq,
		HeadHash:   head.HeadHash,
		EventCount: head.EventCount,
	})
}

// SignExport implements audit.ExportSigner by attaching key metadata and an Ed25519
// signature over the canonical ExportTrailer fields.
func (s *Ed25519Signer) SignExport(ctx context.Context, trailer audit.ExportTrailer) (audit.ExportTrailer, error) {
	if err := ctx.Err(); err != nil {
		return audit.ExportTrailer{}, err
	}
	if s == nil {
		return audit.ExportTrailer{}, errors.New("signer is nil")
	}
	trailer.KeyID = s.keyID
	trailer.Algorithm = AlgorithmEd25519
	trailer.PublicKeyPEM = s.pubPEM
	trailer.Signature = ""

	payload, err := canonicalExportTrailerPayload(trailer)
	if err != nil {
		return audit.ExportTrailer{}, err
	}
	sig := ed25519.Sign(s.priv, payload)
	trailer.Signature = base64.StdEncoding.EncodeToString(sig)
	return trailer, nil
}

// SignTopUpDecision computes the canonical JSON payload and SHA-256 digest for rec
// and signs it with the signer's Ed25519 private key.
func (s *Ed25519Signer) SignTopUpDecision(rec TopUpDecisionReceipt) (TopUpDecisionReceipt, error) {
	if s == nil {
		return TopUpDecisionReceipt{}, errors.New("signer is nil")
	}
	if rec.Type == "" {
		rec.Type = TopUpDecisionReceiptDomain
	} else if rec.Type != TopUpDecisionReceiptDomain {
		return TopUpDecisionReceipt{}, fmt.Errorf("unexpected receipt type %q, want %q", rec.Type, TopUpDecisionReceiptDomain)
	}
	if rec.DecidedAt.IsZero() {
		rec.DecidedAt = time.Now().UTC()
	} else {
		rec.DecidedAt = rec.DecidedAt.UTC()
	}
	if !rec.WindowEnd.IsZero() {
		rec.WindowEnd = rec.WindowEnd.UTC()
	}
	if err := validateTopUpDecisionFields(rec); err != nil {
		return TopUpDecisionReceipt{}, err
	}
	rec.KeyID = s.keyID
	rec.PayloadSHA256 = ""
	rec.Signature = ""

	payload, err := canonicalTopUpDecisionPayload(rec)
	if err != nil {
		return TopUpDecisionReceipt{}, err
	}
	sum := sha256.Sum256(payload)
	rec.PayloadSHA256 = hex.EncodeToString(sum[:])
	sig := ed25519.Sign(s.priv, payload)
	rec.Signature = base64.StdEncoding.EncodeToString(sig)
	return rec, nil
}

func validateTopUpDecisionFields(rec TopUpDecisionReceipt) error {
	required := []struct {
		name string
		val  string
	}{
		{"request_id", rec.RequestID},
		{"tenant_id", rec.TenantID},
		{"budget_id", rec.BudgetID},
		{"principal_id", rec.PrincipalID},
		{"decision", rec.Decision},
		{"unit", rec.Unit},
		{"decided_by", rec.DecidedBy},
	}
	for _, f := range required {
		if strings.TrimSpace(f.val) == "" {
			return fmt.Errorf("top-up receipt %s is required", f.name)
		}
	}
	if rec.DecidedAt.IsZero() {
		return errors.New("top-up receipt decided_at is required")
	}
	return nil
}

func canonicalTopUpDecisionPayload(rec TopUpDecisionReceipt) ([]byte, error) {
	windowEnd := ""
	if !rec.WindowEnd.IsZero() {
		windowEnd = rec.WindowEnd.UTC().Format(time.RFC3339Nano)
	}
	return CanonicalJSON(topUpDecisionSigningPayload{
		Type:              rec.Type,
		RequestID:         rec.RequestID,
		TenantID:          rec.TenantID,
		BudgetID:          rec.BudgetID,
		PrincipalID:       rec.PrincipalID,
		Decision:          rec.Decision,
		ApprovedAmount:    rec.ApprovedAmount,
		Currency:          rec.Currency,
		Unit:              rec.Unit,
		WindowEnd:         windowEnd,
		AdjustmentID:      rec.AdjustmentID,
		AdjustmentEntryID: rec.AdjustmentEntryID,
		DecidedBy:         rec.DecidedBy,
		DecidedAt:         rec.DecidedAt.UTC().Format(time.RFC3339Nano),
		KeyID:             rec.KeyID,
	})
}

func canonicalCheckpointPayload(cp Checkpoint) ([]byte, error) {
	return CanonicalJSON(checkpointSigningPayload{
		Type:         "aiplex.audit.checkpoint.v1",
		TenantID:     cp.TenantID,
		KeyID:        cp.KeyID,
		Algorithm:    cp.Algorithm,
		ChainSeq:     cp.ChainSeq,
		HeadHash:     cp.HeadHash,
		PublicKeyPEM: cp.PublicKeyPEM,
		EventCount:   cp.EventCount,
		GeneratedAt:  cp.GeneratedAt.UTC().Format(time.RFC3339Nano),
	})
}

func canonicalExportTrailerPayload(t audit.ExportTrailer) ([]byte, error) {
	return CanonicalJSON(exportTrailerSigningPayload{
		Type:          "aiplex.audit.export.v1",
		ExportStatus:  t.ExportStatus,
		Events:        t.Events,
		NextCursor:    t.NextCursor,
		Error:         t.Error,
		TenantID:      t.TenantID,
		FirstSeq:      t.FirstSeq,
		LastSeq:       t.LastSeq,
		ChainHeadSeq:  t.ChainHeadSeq,
		ChainHeadHash: t.ChainHeadHash,
		KeyID:         t.KeyID,
		Algorithm:     t.Algorithm,
		PublicKeyPEM:  t.PublicKeyPEM,
	})
}
