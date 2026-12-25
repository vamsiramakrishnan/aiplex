package trust

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// Attestation records an operator's cryptographic digest-pinned endorsement of a resource version.
type Attestation struct {
	Plane      string    `json:"plane"`
	ResourceID string    `json:"resource_id"`
	Digest     string    `json:"digest"`
	AttestedBy string    `json:"attested_by"`
	AttestedAt time.Time `json:"attested_at"`
	Notes      string    `json:"notes,omitempty"`
	Revision   uint64    `json:"revision,omitempty"`
}

// QuarantineRecord records active or operator-cleared quarantine state for a resource digest.
type QuarantineRecord struct {
	Plane                     string     `json:"plane"`
	ResourceID                string     `json:"resource_id"`
	Digest                    string     `json:"digest"`
	Active                    bool       `json:"active"`
	Auto                      bool       `json:"auto,omitempty"`
	Reason                    string     `json:"reason,omitempty"`
	UpdatedBy                 string     `json:"updated_by,omitempty"`
	UpdatedAt                 time.Time  `json:"updated_at"`
	ClearedAt                 *time.Time `json:"cleared_at,omitempty"`
	ClearedBy                 string     `json:"cleared_by,omitempty"`
	ClearReason               string     `json:"clear_reason,omitempty"`
	ClearedNegativePrincipals int64      `json:"cleared_negative_principals,omitempty"`
	ClearedPolicyDenials      int64      `json:"cleared_policy_denials,omitempty"`
	Revision                  uint64     `json:"revision,omitempty"`
}

// Holds reports whether q locks its version. 2.2.0 also stored an automatic quarantine
// for errors in a row and for refused callers. Those do not hold.
func (q *QuarantineRecord) Holds() bool {
	return q != nil && q.Active && (!q.Auto || strings.Contains(q.Reason, "negative feedback"))
}

func requireOperator(caller sharing.Caller) error {
	if strings.TrimSpace(caller.TenantID) == "" || !caller.IsAdmin || caller.CallerKind == sharing.CallerAgent {
		return ErrUnauthorized
	}
	return nil
}

func validateTargetCoords(plane, resourceID, digest string, requireDigest bool) error {
	if strings.TrimSpace(plane) == "" || strings.TrimSpace(resourceID) == "" {
		return fmt.Errorf("%w: plane and resource_id are required", ErrInvalid)
	}
	if requireDigest && !sharing.ValidDigest(digest) {
		return fmt.Errorf("%w: valid sha256 digest required", ErrInvalid)
	}
	if !requireDigest && digest != "" && !sharing.ValidDigest(digest) {
		return fmt.Errorf("%w: invalid sha256 digest", ErrInvalid)
	}
	return nil
}

// Attest records an operator attestation for (plane, resourceID, digest) in caller.TenantID.
func (s *Service) Attest(ctx context.Context, caller sharing.Caller, plane, resourceID, digest, notes string) (Attestation, error) {
	if err := requireOperator(caller); err != nil {
		return Attestation{}, err
	}
	if s.resources == nil {
		return Attestation{}, fmt.Errorf("%w: resource store unavailable", ErrInvalid)
	}
	if err := validateTargetCoords(plane, resourceID, digest, true); err != nil {
		return Attestation{}, err
	}
	now := s.now().UTC()
	by := caller.PrincipalID
	if by == "" {
		by = "operator"
	}
	att := Attestation{
		Plane:      plane,
		ResourceID: resourceID,
		Digest:     digest,
		AttestedBy: by,
		AttestedAt: now,
		Notes:      strings.TrimSpace(notes),
	}
	raw, err := json.Marshal(att)
	if err != nil {
		return Attestation{}, err
	}
	id := RecordKey(plane, resourceID, digest)
	for attempt := 0; attempt < 8; attempt++ {
		var expected uint64
		if existing, gErr := s.resources.Get(ctx, caller.TenantID, KindTrustAttestation, id); gErr == nil {
			expected = existing.Revision
		} else if !errors.Is(gErr, resources.ErrNotFound) {
			return Attestation{}, gErr
		}
		saved, pErr := s.resources.Put(ctx, resources.Record{
			TenantID: caller.TenantID,
			Kind:     KindTrustAttestation,
			ID:       id,
			Spec:     raw,
		}, expected)
		if errors.Is(pErr, resources.ErrConflict) {
			continue
		}
		if pErr != nil {
			return Attestation{}, pErr
		}
		att.Revision = saved.Revision
		return att, nil
	}
	return Attestation{}, resources.ErrConflict
}

// RevokeAttestation deletes an existing attestation for (plane, resourceID, digest).
func (s *Service) RevokeAttestation(ctx context.Context, caller sharing.Caller, plane, resourceID, digest string) error {
	if err := requireOperator(caller); err != nil {
		return err
	}
	if s.resources == nil {
		return ErrNotFound
	}
	if err := validateTargetCoords(plane, resourceID, digest, true); err != nil {
		return err
	}
	id := RecordKey(plane, resourceID, digest)
	existing, err := s.resources.Get(ctx, caller.TenantID, KindTrustAttestation, id)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return ErrNotFound
		}
		return err
	}
	if err := s.resources.Delete(ctx, caller.TenantID, KindTrustAttestation, id, existing.Revision); err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return ErrNotFound
		}
		return err
	}
	return nil
}

// GetAttestation retrieves an active attestation if present.
func (s *Service) GetAttestation(ctx context.Context, tenantID, plane, resourceID, digest string) (*Attestation, error) {
	if s.resources == nil || tenantID == "" || plane == "" || resourceID == "" || digest == "" {
		return nil, ErrNotFound
	}
	id := RecordKey(plane, resourceID, digest)
	rec, err := s.resources.Get(ctx, tenantID, KindTrustAttestation, id)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	var att Attestation
	if err := json.Unmarshal(rec.Spec, &att); err != nil {
		return nil, err
	}
	if att.Plane != plane || att.ResourceID != resourceID || att.Digest != digest {
		return nil, fmt.Errorf("%w: attestation coordinate mismatch", ErrInvalid)
	}
	att.Revision = rec.Revision
	return &att, nil
}

func (s *Service) getQuarantineState(ctx context.Context, tenantID, plane, resourceID, digest string) (*QuarantineRecord, uint64, error) {
	if s.resources == nil || tenantID == "" || plane == "" || resourceID == "" {
		return nil, 0, ErrNotFound
	}
	id := RecordKey(plane, resourceID, digest)
	rec, err := s.resources.Get(ctx, tenantID, KindTrustQuarantine, id)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return nil, 0, ErrNotFound
		}
		return nil, 0, err
	}
	var q QuarantineRecord
	if err := json.Unmarshal(rec.Spec, &q); err != nil {
		return nil, 0, err
	}
	if q.Plane != plane || q.ResourceID != resourceID || q.Digest != digest {
		return nil, 0, fmt.Errorf("%w: quarantine coordinate mismatch", ErrInvalid)
	}
	q.Revision = rec.Revision
	return &q, rec.Revision, nil
}

func (s *Service) persistAutoQuarantine(ctx context.Context, tenantID, plane, resourceID, digest, reason string, expectedRev uint64) error {
	if s.resources == nil {
		return nil
	}
	_, err := s.putQuarantine(ctx, tenantID, QuarantineRecord{
		Plane:      plane,
		ResourceID: resourceID,
		Digest:     digest,
		Active:     true,
		Auto:       true,
		Reason:     reason,
		UpdatedBy:  "system:auto-quarantine",
		UpdatedAt:  s.now().UTC(),
	}, expectedRev)
	return err
}

// quarantineRevision returns the revision of the record of a version, or 0 without one.
func (s *Service) quarantineRevision(ctx context.Context, tenant, plane, resourceID, digest string) (uint64, error) {
	stored, err := s.resources.Get(ctx, tenant, KindTrustQuarantine, RecordKey(plane, resourceID, digest))
	if errors.Is(err, resources.ErrNotFound) {
		return 0, nil
	}
	return stored.Revision, err
}

// putQuarantine stores q in place of the record with this revision.
func (s *Service) putQuarantine(ctx context.Context, tenant string, q QuarantineRecord, revision uint64) (QuarantineRecord, error) {
	raw, err := json.Marshal(q)
	if err != nil {
		return QuarantineRecord{}, err
	}
	saved, err := s.resources.Put(ctx, resources.Record{
		TenantID: tenant, Kind: KindTrustQuarantine, ID: RecordKey(q.Plane, q.ResourceID, q.Digest), Spec: raw,
	}, revision)
	if err != nil {
		return QuarantineRecord{}, err
	}
	q.Revision = saved.Revision
	return q, nil
}

// Quarantine places (plane, resourceID, digest) into explicit operator quarantine, in place
// of whatever is stored or is being stored at the same moment.
func (s *Service) Quarantine(ctx context.Context, caller sharing.Caller, plane, resourceID, digest, reason string) (QuarantineRecord, error) {
	if err := requireOperator(caller); err != nil {
		return QuarantineRecord{}, err
	}
	if s.resources == nil {
		return QuarantineRecord{}, fmt.Errorf("%w: resource store unavailable", ErrInvalid)
	}
	if err := validateTargetCoords(plane, resourceID, digest, false); err != nil {
		return QuarantineRecord{}, err
	}
	now := s.now().UTC()
	by := caller.PrincipalID
	if by == "" {
		by = "operator"
	}
	if strings.TrimSpace(reason) == "" {
		reason = "quarantined by operator"
	}
	q := QuarantineRecord{
		Plane:      plane,
		ResourceID: resourceID,
		Digest:     digest,
		Active:     true,
		Auto:       false,
		Reason:     strings.TrimSpace(reason),
		UpdatedBy:  by,
		UpdatedAt:  now,
	}
	for range 8 {
		revision, err := s.quarantineRevision(ctx, caller.TenantID, plane, resourceID, digest)
		if err != nil {
			return QuarantineRecord{}, err
		}
		saved, err := s.putQuarantine(ctx, caller.TenantID, q, revision)
		if !errors.Is(err, resources.ErrConflict) {
			return saved, err
		}
	}
	return QuarantineRecord{}, resources.ErrConflict
}

// ClearQuarantine ends the quarantine of a version. With an empty digest it ends the one of
// all versions and those of the single versions, whose digests the caller names in versions.
// Only newer feedback can quarantine a version again. If somebody else stores a decision
// about one of them meanwhile, that one holds and the clear returns ErrQuarantineChanged
// with its reason.
//
// A replica of 2.2.0 does not go by the time. It compares how many callers were refused and
// how many people judged the version negatively with the numbers in the version's own
// record. So each version gets a record, quarantined or not, with numbers that are no lower
// than those that 2.2.0 counts.
func (s *Service) ClearQuarantine(ctx context.Context, caller sharing.Caller, plane, resourceID, digest, reason string, versions ...string) (QuarantineRecord, error) {
	if err := requireOperator(caller); err != nil {
		return QuarantineRecord{}, err
	}
	if s.resources == nil {
		return QuarantineRecord{}, fmt.Errorf("%w: resource store unavailable", ErrInvalid)
	}
	if err := validateTargetCoords(plane, resourceID, digest, false); err != nil {
		return QuarantineRecord{}, err
	}
	if digest != "" {
		versions = nil
	} else if len(versions) == 0 {
		return QuarantineRecord{}, fmt.Errorf("%w: a clear of all versions needs their digests", ErrInvalid)
	}

	// Versions with the same content have one digest, and so one record. The quarantine of all
	// versions ends last, so that a failure leaves it in place.
	versions = append(slices.Compact(slices.Sorted(slices.Values(versions))), digest)
	revisions := make([]uint64, len(versions))
	for i, version := range versions {
		var err error
		if revisions[i], err = s.quarantineRevision(ctx, caller.TenantID, plane, resourceID, version); err != nil {
			return QuarantineRecord{}, err
		}
	}
	now := s.now().UTC()
	by := caller.PrincipalID
	if by == "" {
		by = "operator"
	}
	records, _, err := s.scanResourceRecords(ctx, caller.TenantID, plane, resourceID)
	if err != nil {
		return QuarantineRecord{}, err
	}
	refused, judged := map[string]int64{}, map[string][]string{}
	for _, r := range records {
		switch {
		case r.ResourceDigest == "": // names no version
		case r.Status == usageledger.StatusDenied:
			refused[r.ResourceDigest]++
		case r.HTTPStatus < 400 || r.HTTPStatus >= 500: // 2.2.0 leaves out judgements of the caller's own mistakes.
			judged[r.ResourceDigest] = append(judged[r.ResourceDigest], r.ID)
		}
	}

	var q QuarantineRecord
	for i, version := range versions {
		people := newTally()
		if err := s.addFeedback(ctx, caller.TenantID, judged[version], people); err != nil {
			return QuarantineRecord{}, err
		}
		q, err = s.putQuarantine(ctx, caller.TenantID, QuarantineRecord{
			Plane: plane, ResourceID: resourceID, Digest: version,
			UpdatedBy: by, UpdatedAt: now, ClearedAt: &now, ClearedBy: by, ClearReason: strings.TrimSpace(reason),
			ClearedNegativePrincipals: people.negativeSince(time.Time{}), ClearedPolicyDenials: refused[version],
		}, revisions[i])
		if errors.Is(err, resources.ErrConflict) {
			err = ErrQuarantineChanged
			if newer, _, readErr := s.getQuarantineState(ctx, caller.TenantID, plane, resourceID, version); readErr == nil {
				err = fmt.Errorf("%w: %s", err, cmp.Or(newer.Reason, newer.ClearReason, "no reason given"))
			}
		}
		if err != nil {
			return QuarantineRecord{}, err
		}
	}
	return q, nil
}
