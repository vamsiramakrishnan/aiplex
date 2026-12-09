package trust

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	now := s.now().UTC()
	q := QuarantineRecord{
		Plane:      plane,
		ResourceID: resourceID,
		Digest:     digest,
		Active:     true,
		Auto:       true,
		Reason:     reason,
		UpdatedBy:  "system:auto-quarantine",
		UpdatedAt:  now,
	}
	raw, err := json.Marshal(q)
	if err != nil {
		return err
	}
	_, err = s.resources.Put(ctx, resources.Record{
		TenantID: tenantID,
		Kind:     KindTrustQuarantine,
		ID:       RecordKey(plane, resourceID, digest),
		Spec:     raw,
	}, expectedRev)
	return err
}

// Quarantine places (plane, resourceID, digest) into explicit operator quarantine.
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
	raw, err := json.Marshal(q)
	if err != nil {
		return QuarantineRecord{}, err
	}
	id := RecordKey(plane, resourceID, digest)
	for attempt := 0; attempt < 8; attempt++ {
		var expected uint64
		if existing, gErr := s.resources.Get(ctx, caller.TenantID, KindTrustQuarantine, id); gErr == nil {
			expected = existing.Revision
		} else if !errors.Is(gErr, resources.ErrNotFound) {
			return QuarantineRecord{}, gErr
		}
		saved, pErr := s.resources.Put(ctx, resources.Record{
			TenantID: caller.TenantID,
			Kind:     KindTrustQuarantine,
			ID:       id,
			Spec:     raw,
		}, expected)
		if errors.Is(pErr, resources.ErrConflict) {
			continue
		}
		if pErr != nil {
			return QuarantineRecord{}, pErr
		}
		q.Revision = saved.Revision
		return q, nil
	}
	return QuarantineRecord{}, resources.ErrConflict
}

// ClearQuarantine clears manual or automatic quarantine at a newer revision,
// recording current denial and negative-feedback watermarks so historical
// events prior to the clear do not immediately re-trigger auto-quarantine.
func (s *Service) ClearQuarantine(ctx context.Context, caller sharing.Caller, plane, resourceID, digest, reason string) (QuarantineRecord, error) {
	if err := requireOperator(caller); err != nil {
		return QuarantineRecord{}, err
	}
	if s.resources == nil {
		return QuarantineRecord{}, fmt.Errorf("%w: resource store unavailable", ErrInvalid)
	}
	if err := validateTargetCoords(plane, resourceID, digest, false); err != nil {
		return QuarantineRecord{}, err
	}

	records, _, err := s.scanResourceRecords(ctx, caller.TenantID, plane, resourceID)
	if err != nil {
		return QuarantineRecord{}, err
	}

	watermarkForDigest := func(targetDigest string) (int64, int64, error) {
		if targetDigest == "" {
			return 0, 0, nil
		}
		var matchingIDs []string
		deniedPrincipals := make(map[string]bool)
		for _, r := range records {
			if r.Source == usageledger.SourceManaged && r.ResourceDigest == targetDigest {
				if r.Status != usageledger.StatusDenied && !isClientRequestError(r) {
					matchingIDs = append(matchingIDs, r.ID)
				}
				if r.Status == usageledger.StatusDenied && !isCallerEligibilityDenial(r) {
					deniedPrincipals[denialPrincipalKey(r)] = true
				}
			}
		}
		_, negFB, fbErr := s.countFeedbackByPrincipal(ctx, caller.TenantID, matchingIDs)
		if fbErr != nil {
			return 0, 0, fbErr
		}
		return int64(len(deniedPrincipals)), negFB, nil
	}

	curDenied, curNegFB, err := watermarkForDigest(digest)
	if err != nil {
		return QuarantineRecord{}, err
	}

	now := s.now().UTC()
	by := caller.PrincipalID
	if by == "" {
		by = "operator"
	}

	writeClear := func(targetDigest string, cDenied, cNegFB int64) (QuarantineRecord, error) {
		q := QuarantineRecord{
			Plane:                     plane,
			ResourceID:                resourceID,
			Digest:                    targetDigest,
			Active:                    false,
			UpdatedBy:                 by,
			UpdatedAt:                 now,
			ClearedAt:                 &now,
			ClearedBy:                 by,
			ClearReason:               strings.TrimSpace(reason),
			ClearedNegativePrincipals: cNegFB,
			ClearedPolicyDenials:      cDenied,
		}
		raw, mErr := json.Marshal(q)
		if mErr != nil {
			return QuarantineRecord{}, mErr
		}
		recID := RecordKey(plane, resourceID, targetDigest)
		for attempt := 0; attempt < 8; attempt++ {
			var expected uint64
			if existing, gErr := s.resources.Get(ctx, caller.TenantID, KindTrustQuarantine, recID); gErr == nil {
				expected = existing.Revision
			} else if !errors.Is(gErr, resources.ErrNotFound) {
				return QuarantineRecord{}, gErr
			}
			saved, pErr := s.resources.Put(ctx, resources.Record{
				TenantID: caller.TenantID,
				Kind:     KindTrustQuarantine,
				ID:       recID,
				Spec:     raw,
			}, expected)
			if errors.Is(pErr, resources.ErrConflict) {
				continue
			}
			if pErr != nil {
				return QuarantineRecord{}, pErr
			}
			q.Revision = saved.Revision
			return q, nil
		}
		return QuarantineRecord{}, resources.ErrConflict
	}

	q, err := writeClear(digest, curDenied, curNegFB)
	if err != nil {
		return QuarantineRecord{}, err
	}
	if digest == "" {
		if cErr := s.clearPerDigestQuarantines(ctx, caller.TenantID, plane, resourceID, watermarkForDigest, writeClear); cErr != nil {
			return QuarantineRecord{}, cErr
		}
	}
	return q, nil
}

func (s *Service) clearPerDigestQuarantines(
	ctx context.Context,
	tenantID, plane, resourceID string,
	watermarkForDigest func(string) (int64, int64, error),
	writeClear func(string, int64, int64) (QuarantineRecord, error),
) error {
	allQ, lErr := s.resources.List(ctx, tenantID, KindTrustQuarantine)
	if lErr != nil {
		return lErr
	}
	for _, rec := range allQ {
		var existing QuarantineRecord
		if json.Unmarshal(rec.Spec, &existing) != nil ||
			existing.Plane != plane ||
			existing.ResourceID != resourceID ||
			existing.Digest == "" ||
			!existing.Active {
			continue
		}
		dDen, dNeg, wErr := watermarkForDigest(existing.Digest)
		if wErr != nil {
			return wErr
		}
		if _, wErr := writeClear(existing.Digest, dDen, dNeg); wErr != nil {
			return wErr
		}
	}
	return nil
}
