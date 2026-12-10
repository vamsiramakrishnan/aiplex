package attestation

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

const (
	// DefaultLimit is the default page size returned by Store.List when Filter.Limit is 0.
	DefaultLimit = 100

	// MaxLimit is the maximum Filter.Limit accepted by Store.List.
	MaxLimit = 1000
)

var (
	// ErrNotFound indicates no matching workspace attestation exists in the tenant.
	ErrNotFound = resources.ErrNotFound

	// ErrConflict indicates an attestation with the same ID already exists in the tenant.
	ErrConflict = resources.ErrConflict
)

// KeyResolver looks up a pinned Ed25519 runner public key for (tenant, keyID).
// Returning a non-nil error or a nil/wrong-length key fails signature verification closed.
type KeyResolver func(ctx context.Context, tenant, keyID string) (ed25519.PublicKey, error)

// Option configures a Store.
type Option func(*Store)

// WithClock overrides the store clock used to stamp CreatedAt when zero.
func WithClock(now func() time.Time) Option {
	return func(s *Store) {
		if now != nil {
			s.now = now
		}
	}
}

// WithPinnedPublicKey pins a single Ed25519 runner public key for signature
// verification on Create. When configured, embedded RunnerPublicKeyPEM keys are
// never trusted on their own and must match the pinned key if present.
func WithPinnedPublicKey(pub ed25519.PublicKey) Option {
	return func(s *Store) {
		if pub == nil {
			return
		}
		s.hasPinnedPub = true
		s.pinnedPub = append(ed25519.PublicKey(nil), pub...)
	}
}

// WithKeyResolver configures dynamic per-(tenant, keyID) Ed25519 public key
// lookup for Create. When configured, embedded RunnerPublicKeyPEM keys are
// never trusted on their own and must match the resolved key if present.
func WithKeyResolver(resolver KeyResolver) Option {
	return func(s *Store) {
		if resolver != nil {
			s.keyResolver = resolver
		}
	}
}

// WithRequirePinnedKey configures whether Create refuses signed attestations
// when neither WithPinnedPublicKey nor WithKeyResolver is configured.
// Unsigned attestations remain allowed and are saved as SignatureStatusUnverified.
func WithRequirePinnedKey(require bool) Option {
	return func(s *Store) {
		s.requirePinnedKey = require
	}
}

// Filter narrows workspace attestations returned by Store.List within one tenant.
//
// VisiblePrincipals enforces non-admin principal visibility:
//   - nil: unrestricted tenant-wide view (operator/admin).
//   - non-nil empty slice: fails closed and matches no attestations.
//   - non-empty slice: matches attestations whose PrincipalID or ActorID appears
//     in VisiblePrincipals (ignoring empty strings).
type Filter struct {
	RunID             string
	RequestID         string
	ActorID           string
	PrincipalID       string
	VisiblePrincipals []string
	Limit             int
}

// Validate checks Filter bounds and control characters.
func (f Filter) Validate() error {
	if err := validateOptionalBounded("filter.run_id", f.RunID); err != nil {
		return err
	}
	if err := validateOptionalBounded("filter.request_id", f.RequestID); err != nil {
		return err
	}
	if err := validateOptionalBounded("filter.actor_id", f.ActorID); err != nil {
		return err
	}
	if err := validateOptionalBounded("filter.principal_id", f.PrincipalID); err != nil {
		return err
	}
	for _, p := range f.VisiblePrincipals {
		if err := validateOptionalBounded("filter.visible_principals", p); err != nil {
			return err
		}
	}
	if f.Limit < 0 || f.Limit > MaxLimit {
		return fmt.Errorf("%w: filter.limit must be between 0 and %d", ErrInvalid, MaxLimit)
	}
	return nil
}

// VisibleTo reports whether att is visible to a caller with visiblePrincipals.
// A nil slice permits tenant-wide visibility (admin); a non-nil empty slice
// permits nothing; a non-empty slice matches PrincipalID or ActorID.
func VisibleTo(att WorkspaceAttestation, visiblePrincipals []string) bool {
	if visiblePrincipals == nil {
		return true
	}
	if len(visiblePrincipals) == 0 {
		return false
	}
	for _, p := range visiblePrincipals {
		if p != "" && (att.PrincipalID == p || att.ActorID == p) {
			return true
		}
	}
	return false
}

// Matches reports whether att satisfies all constraints in f.
func (f Filter) Matches(att WorkspaceAttestation) bool {
	if f.RunID != "" && att.RunID != f.RunID {
		return false
	}
	if f.RequestID != "" && att.RequestID != f.RequestID {
		return false
	}
	if f.ActorID != "" && att.ActorID != f.ActorID {
		return false
	}
	if f.PrincipalID != "" && att.PrincipalID != f.PrincipalID {
		return false
	}
	return VisibleTo(att, f.VisiblePrincipals)
}

// Store persists tenant-scoped WorkspaceAttestation records in pkg/resources.Store.
type Store struct {
	res              resources.Store
	now              func() time.Time
	hasPinnedPub     bool
	pinnedPub        ed25519.PublicKey
	keyResolver      KeyResolver
	requirePinnedKey bool
}

// NewStore constructs an attestation Store backed by res.
func NewStore(res resources.Store, opts ...Option) *Store {
	s := &Store{
		res: res,
		now: time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

// Create validates att, normalizes sandbox defaults (while leaving nil counts
// nil), computes AttestationHash, verifies RunnerSignature when present
// (refusing invalid signatures fail-closed with ErrInvalidSignature), and
// persists the record via Put(rec, 0).
func (s *Store) Create(ctx context.Context, att WorkspaceAttestation) (WorkspaceAttestation, error) {
	if s == nil || s.res == nil {
		return WorkspaceAttestation{}, fmt.Errorf("%w: attestation store unavailable", ErrInvalid)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return WorkspaceAttestation{}, err
	}

	cp := att.Normalize()
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = s.now().UTC()
	} else {
		cp.CreatedAt = cp.CreatedAt.UTC()
	}
	if cp.ID == "" {
		id, err := newAttestationID()
		if err != nil {
			return WorkspaceAttestation{}, err
		}
		cp.ID = id
	}

	if err := validateResourceID("id", cp.ID); err != nil {
		return WorkspaceAttestation{}, err
	}
	if err := cp.validatePayload(); err != nil {
		return WorkspaceAttestation{}, err
	}
	switch cp.SignatureStatus {
	case "", SignatureStatusVerified, SignatureStatusUnverified:
	case SignatureStatusInvalid:
		return WorkspaceAttestation{}, fmt.Errorf("%w: attestation signature status is invalid", ErrInvalidSignature)
	default:
		return WorkspaceAttestation{}, fmt.Errorf("%w: invalid signature_status %q", ErrInvalid, cp.SignatureStatus)
	}

	if cp.RunnerSignature == "" {
		if cp.RunnerPublicKeyPEM != "" {
			if _, err := ParseRunnerPublicKeyPEM(cp.RunnerPublicKeyPEM); err != nil {
				return WorkspaceAttestation{}, fmt.Errorf("%w: %v", ErrInvalid, err)
			}
		}
		cp.SignatureStatus = SignatureStatusUnverified
	} else {
		if err := s.verifySignedAttestation(ctx, cp); err != nil {
			cp.SignatureStatus = SignatureStatusInvalid
			return WorkspaceAttestation{}, err
		}
		cp.SignatureStatus = SignatureStatusVerified
	}

	if cp.AttestationHash != "" && !sha256Pattern.MatchString(cp.AttestationHash) {
		return WorkspaceAttestation{}, fmt.Errorf("%w: attestation_hash must match ^sha256:[0-9a-f]{64}$", ErrInvalid)
	}
	if err := cp.Validate(); err != nil {
		return WorkspaceAttestation{}, err
	}

	hash, err := ComputeAttestationHash(cp)
	if err != nil {
		return WorkspaceAttestation{}, err
	}
	cp.AttestationHash = hash
	cp.Revision = 0

	spec, err := marshalNoEscapeHTML(cp)
	if err != nil {
		return WorkspaceAttestation{}, fmt.Errorf("attestation: encode record: %w", err)
	}
	saved, err := s.res.Put(ctx, resources.Record{
		TenantID: cp.TenantID,
		Kind:     Kind,
		ID:       cp.ID,
		Spec:     spec,
	}, 0)
	if err != nil {
		if errors.Is(err, resources.ErrConflict) {
			return WorkspaceAttestation{}, fmt.Errorf("%w: attestation %q already exists", ErrConflict, cp.ID)
		}
		return WorkspaceAttestation{}, err
	}
	cp.Revision = saved.Revision
	return cp.Clone(), nil
}

func (s *Store) verifySignedAttestation(ctx context.Context, att WorkspaceAttestation) error {
	var pinned ed25519.PublicKey
	switch {
	case s.keyResolver != nil:
		resolved, err := s.keyResolver(ctx, att.TenantID, att.RunnerKeyID)
		if err != nil {
			return fmt.Errorf("%w: resolve runner key %q: %w", ErrInvalidSignature, att.RunnerKeyID, err)
		}
		if len(resolved) != ed25519.PublicKeySize {
			return fmt.Errorf("%w: resolved runner key %q is missing or invalid", ErrInvalidSignature, att.RunnerKeyID)
		}
		pinned = resolved
	case s.hasPinnedPub:
		if len(s.pinnedPub) != ed25519.PublicKeySize {
			return fmt.Errorf("%w: configured pinned public key is invalid", ErrInvalidSignature)
		}
		pinned = s.pinnedPub
	case s.requirePinnedKey:
		return fmt.Errorf("%w: pinned runner public key is required", ErrInvalidSignature)
	}

	ok, err := VerifyRunnerSignature(att, pinned)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: signature verification returned false", ErrInvalidSignature)
	}
	return nil
}

// Get retrieves one workspace attestation strictly scoped to tenant and id.
func (s *Store) Get(ctx context.Context, tenant, id string) (WorkspaceAttestation, error) {
	if s == nil || s.res == nil {
		return WorkspaceAttestation{}, fmt.Errorf("%w: attestation store unavailable", ErrInvalid)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return WorkspaceAttestation{}, err
	}
	if err := validateRequiredBounded("tenant_id", tenant); err != nil {
		return WorkspaceAttestation{}, err
	}
	if err := validateResourceID("id", id); err != nil {
		return WorkspaceAttestation{}, err
	}

	rec, err := s.res.Get(ctx, tenant, Kind, id)
	if err != nil {
		return WorkspaceAttestation{}, err
	}
	return decodeRecord(rec, tenant, id)
}

// List returns matching workspace attestations strictly within tenant, sorted
// newest-first by (CreatedAt, ID), enforcing non-admin VisiblePrincipals and Limit.
func (s *Store) List(ctx context.Context, tenant string, filter Filter) ([]WorkspaceAttestation, error) {
	if s == nil || s.res == nil {
		return nil, fmt.Errorf("%w: attestation store unavailable", ErrInvalid)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateRequiredBounded("tenant_id", tenant); err != nil {
		return nil, err
	}
	if err := filter.Validate(); err != nil {
		return nil, err
	}
	limit := filter.Limit
	if limit == 0 {
		limit = DefaultLimit
	}

	out := []WorkspaceAttestation{}
	cursor := ""
	seenCursors := map[string]struct{}{}
	for {
		page, err := resources.ListPage(ctx, s.res, tenant, Kind, resources.Query{
			Limit:  resources.MaxLimit,
			Cursor: cursor,
		})
		if err != nil {
			return nil, err
		}
		for _, rec := range page.Records {
			att, err := decodeRecord(rec, tenant, "")
			if err != nil {
				return nil, err
			}
			if filter.Matches(att) {
				out = append(out, att)
			}
		}
		if page.NextCursor == "" {
			break
		}
		if _, dup := seenCursors[page.NextCursor]; dup {
			return nil, fmt.Errorf("%w: attestation pagination cursor repeated", ErrInvalid)
		}
		seenCursors[page.NextCursor] = struct{}{}
		cursor = page.NextCursor
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID > out[j].ID
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func decodeRecord(rec resources.Record, expectedTenant, expectedID string) (WorkspaceAttestation, error) {
	if rec.TenantID != expectedTenant || rec.Kind != Kind {
		return WorkspaceAttestation{}, fmt.Errorf("%w: attestation namespace mismatch", ErrInvalid)
	}
	if expectedID != "" && rec.ID != expectedID {
		return WorkspaceAttestation{}, fmt.Errorf("%w: attestation identity mismatch", ErrInvalid)
	}
	var att WorkspaceAttestation
	if err := json.Unmarshal(rec.Spec, &att); err != nil {
		return WorkspaceAttestation{}, fmt.Errorf("%w: malformed attestation record: %v", ErrInvalid, err)
	}
	if att.TenantID != expectedTenant || att.ID != rec.ID {
		return WorkspaceAttestation{}, fmt.Errorf("%w: stored attestation identity mismatch", ErrInvalid)
	}
	if att.SignatureStatus == SignatureStatusInvalid {
		return WorkspaceAttestation{}, fmt.Errorf("%w: stored attestation has invalid signature status", ErrInvalidSignature)
	}
	if err := att.Validate(); err != nil {
		return WorkspaceAttestation{}, err
	}
	att = att.Normalize()
	att.Revision = rec.Revision
	return att, nil
}
