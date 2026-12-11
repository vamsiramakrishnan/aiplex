package roster

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"context"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

const (
	// KindSeat is the tenant-scoped resource kind for imported licensed seats.
	KindSeat = "licensed-seat"

	// DefaultRosterID is used when callers omit roster_id.
	DefaultRosterID = "default"

	// MaxRosterSyncSeats bounds one licensed-roster:sync request.
	MaxRosterSyncSeats = 25000

	// StatusActive and StatusInactive are the valid seat lifecycle states.
	StatusActive   = "active"
	StatusInactive = "inactive"
)

var rosterIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// Seat represents one licensed user/principal row in a tenant's imported seat roster.
type Seat struct {
	RosterID       string     `json:"roster_id"`
	PrincipalID    string     `json:"principal_id"`
	DisplayName    string     `json:"display_name,omitempty"`
	Email          string     `json:"email,omitempty"`
	Department     string     `json:"department,omitempty"`
	Tier           string     `json:"tier,omitempty"`
	Status         string     `json:"status,omitempty"`
	EffectiveFrom  *time.Time `json:"effective_from,omitempty"`
	EffectiveUntil *time.Time `json:"effective_until,omitempty"`
	UpdatedAt      time.Time  `json:"updated_at,omitempty"`
}

// ValidRosterID reports whether id matches [A-Za-z0-9][A-Za-z0-9._-]{0,63}.
func ValidRosterID(id string) bool {
	return rosterIDPattern.MatchString(id)
}

// SeatResourcePrefix returns the storage ID prefix for a given roster.
func SeatResourcePrefix(rosterID string) string {
	return rosterID + "/"
}

// SeatResourceID derives the canonical resource ID for a (rosterID, principalID) seat.
func SeatResourceID(rosterID, principalID string) string {
	sum := sha256.Sum256([]byte(principalID))
	return SeatResourcePrefix(rosterID) + hex.EncodeToString(sum[:])
}

func boundedPrintable(s string, maxBytes int) bool {
	if s == "" || len(s) > maxBytes || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func validRosterTime(t time.Time) bool {
	return !t.IsZero() && t.Year() >= 1 && t.Year() <= 9999
}

// Validate checks a Seat record for canonical IDs, bounded printable metadata,
// valid lifecycle status, and coherent UTC validity windows.
func (s Seat) Validate() error {
	if !ValidRosterID(s.RosterID) {
		return fmt.Errorf("roster_id must match [A-Za-z0-9][A-Za-z0-9._-]{0,63}")
	}
	if strings.TrimSpace(s.PrincipalID) != s.PrincipalID || !boundedPrintable(s.PrincipalID, 1024) {
		return fmt.Errorf("principal_id must be non-empty trimmed bounded printable text")
	}
	if s.DisplayName != "" && !boundedPrintable(s.DisplayName, 256) {
		return fmt.Errorf("display_name must be bounded printable text")
	}
	if s.Email != "" && !boundedPrintable(s.Email, 320) {
		return fmt.Errorf("email must be bounded printable text")
	}
	if s.Department != "" && !boundedPrintable(s.Department, 128) {
		return fmt.Errorf("department must be bounded printable text")
	}
	if s.Tier != "" && !boundedPrintable(s.Tier, 64) {
		return fmt.Errorf("tier must be bounded printable text")
	}
	switch s.Status {
	case "", StatusActive, StatusInactive:
	default:
		return fmt.Errorf("status must be %q or %q", StatusActive, StatusInactive)
	}
	if s.EffectiveFrom != nil && !validRosterTime(*s.EffectiveFrom) {
		return fmt.Errorf("effective_from must be a valid non-zero timestamp")
	}
	if s.EffectiveUntil != nil && !validRosterTime(*s.EffectiveUntil) {
		return fmt.Errorf("effective_until must be a valid non-zero timestamp")
	}
	if s.EffectiveFrom != nil && s.EffectiveUntil != nil && s.EffectiveUntil.Before(*s.EffectiveFrom) {
		return fmt.Errorf("effective_until must not be before effective_from")
	}
	return nil
}

// EffectiveStatus returns the seat's normalized lifecycle status ("active" by default).
func (s Seat) EffectiveStatus() string {
	if s.Status == "" {
		return StatusActive
	}
	return s.Status
}

// ActiveAt reports whether the seat is active at instant at using half-open
// [EffectiveFrom, EffectiveUntil) bounds.
func (s Seat) ActiveAt(at time.Time) bool {
	if s.EffectiveStatus() != StatusActive {
		return false
	}
	nowUTC := at.UTC()
	if s.EffectiveFrom != nil && nowUTC.Before(s.EffectiveFrom.UTC()) {
		return false
	}
	if s.EffectiveUntil != nil && !nowUTC.Before(s.EffectiveUntil.UTC()) {
		return false
	}
	return true
}

// DecodeSeat unmarshals and validates a stored licensed-seat resource against its ID.
func DecodeSeat(id string, raw []byte) (Seat, error) {
	var s Seat
	if err := json.Unmarshal(raw, &s); err != nil {
		return Seat{}, err
	}
	if err := s.Validate(); err != nil {
		return Seat{}, err
	}
	wantID := SeatResourceID(s.RosterID, s.PrincipalID)
	if id != wantID {
		return Seat{}, fmt.Errorf("seat resource id %q does not match canonical id %q", id, wantID)
	}
	return s, nil
}

// ListSeatsPage returns one prefix-scoped page of seats belonging to rosterID.
func ListSeatsPage(ctx context.Context, store resources.Store, tenant, rosterID string, q resources.Query) (resources.Page, []Seat, error) {
	if !ValidRosterID(rosterID) {
		return resources.Page{}, nil, fmt.Errorf("invalid roster_id %q", rosterID)
	}
	q.Prefix = SeatResourcePrefix(rosterID)
	page, err := resources.ListPage(ctx, store, tenant, KindSeat, q)
	if err != nil {
		return resources.Page{}, nil, err
	}
	if page.Records == nil {
		page.Records = []resources.Record{}
	}
	seats := make([]Seat, 0, len(page.Records))
	for _, rec := range page.Records {
		seat, derr := DecodeSeat(rec.ID, rec.Spec)
		if derr != nil {
			return resources.Page{}, nil, fmt.Errorf("stored seat %q is invalid: %w", rec.ID, derr)
		}
		if seat.RosterID != rosterID {
			return resources.Page{}, nil, fmt.Errorf("stored seat %q belongs to roster %q, want %q", rec.ID, seat.RosterID, rosterID)
		}
		seats = append(seats, seat)
	}
	return page, seats, nil
}

// LoadActiveSeats loads all active seats at timestamp now for one roster using
// prefix-indexed pagination, sorted deterministically by PrincipalID.
func LoadActiveSeats(ctx context.Context, store resources.Store, tenant, rosterID string, now time.Time) ([]Seat, error) {
	if store == nil {
		return nil, fmt.Errorf("roster store unavailable")
	}
	if !ValidRosterID(rosterID) {
		return nil, fmt.Errorf("invalid roster_id %q", rosterID)
	}
	prefix := SeatResourcePrefix(rosterID)
	var out []Seat
	cursor := ""
	for {
		page, err := resources.ListPage(ctx, store, tenant, KindSeat, resources.Query{
			Prefix: prefix,
			Limit:  resources.MaxLimit,
			Cursor: cursor,
		})
		if err != nil {
			return nil, err
		}
		for _, rec := range page.Records {
			seat, derr := DecodeSeat(rec.ID, rec.Spec)
			if derr != nil {
				return nil, fmt.Errorf("stored seat %q is invalid: %w", rec.ID, derr)
			}
			if seat.RosterID != rosterID {
				return nil, fmt.Errorf("stored seat %q belongs to roster %q, want %q", rec.ID, seat.RosterID, rosterID)
			}
			if seat.ActiveAt(now) {
				out = append(out, seat)
			}
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].PrincipalID < out[j].PrincipalID
	})
	return out, nil
}
