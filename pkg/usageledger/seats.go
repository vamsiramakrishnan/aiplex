package usageledger

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"strings"
	"time"
)

// KindLicensedSeat is the tenant resource kind for licensed user seats used in
// FinOps seat utilization and adoption calculations.
const KindLicensedSeat = "licensed-seat"

// LicensedSeat is the specification of a licensed-seat resource.
type LicensedSeat struct {
	PrincipalID string    `json:"principal_id"`
	DisplayName string    `json:"display_name,omitempty"`
	Groups      []string  `json:"groups,omitempty"`
	LicenseTier string    `json:"license_tier,omitempty"`
	Active      bool      `json:"active"`
	UpdatedAt   time.Time `json:"updated_at,omitempty"`
}

// SeatResourceID returns the deterministic, URL-safe resource ID for principalID.
// Returns "" when principalID is empty or whitespace-only.
func SeatResourceID(principalID string) string {
	if strings.TrimSpace(principalID) == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(principalID))
	return "seat_" + hex.EncodeToString(sum[:])
}

// Validate checks a LicensedSeat specification.
func (s LicensedSeat) Validate() error {
	if s.PrincipalID == "" || !validFinOpsID(s.PrincipalID, MaxTextLength) {
		return invalid("licensed seat principal_id is required and must be bounded printable text")
	}
	if !validText(s.DisplayName, false) {
		return invalid("licensed seat display_name must be bounded printable text")
	}
	if !validFinOpsID(s.LicenseTier, MaxFinOpsIDLength) {
		return invalid("licensed seat license_tier must be bounded printable text up to %d bytes", MaxFinOpsIDLength)
	}
	if len(s.Groups) > MaxCallerGroups {
		return invalid("licensed seat groups is bounded to %d entries", MaxCallerGroups)
	}
	for _, g := range s.Groups {
		if !ValidCallerGroup(g) {
			return invalid("licensed seat groups entries must be bounded printable text")
		}
	}
	return nil
}

// DecodeLicensedSeat strictly decodes raw into a LicensedSeat, validates it,
// and verifies that id matches SeatResourceID(seat.PrincipalID).
func DecodeLicensedSeat(id string, raw []byte) (LicensedSeat, error) {
	var s LicensedSeat
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return LicensedSeat{}, invalid("licensed seat spec: %v", err)
	}
	if dec.Decode(new(any)) != io.EOF {
		return LicensedSeat{}, invalid("trailing licensed seat specification")
	}
	if err := s.Validate(); err != nil {
		return LicensedSeat{}, err
	}
	if id == "" || id != SeatResourceID(s.PrincipalID) {
		return LicensedSeat{}, invalid("licensed seat resource id %q must equal canonical SeatResourceID", id)
	}
	return s, nil
}
