package budgets

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

// KindAdjustment is the tenant resource kind of a per-principal budget adjustment.
const KindAdjustment = "budget-adjustment"

// Adjustment target kinds.
const (
	AdjustmentTargetBudget        = "budget"
	AdjustmentTargetOverrideGroup = "override_group"
)

// Adjustment entry modes.
const (
	AdjustmentModeTopUp         = "top_up"
	AdjustmentModeOverrideLimit = "override_limit"
)

// MaxAdjustmentEntries bounds entries on one principal adjustment resource so
// evaluation remains O(1) per request.
const MaxAdjustmentEntries = 64

// Adjustment holds per-principal or per-actor limit overrides and expiring
// top-ups targeting either a single budget or an override_group.
type Adjustment struct {
	ID          string            `json:"id"`
	TargetKind  string            `json:"target_kind"`
	TargetID    string            `json:"target_id"`
	ScopeKey    string            `json:"scope_key"`
	PrincipalID string            `json:"principal_id,omitempty"`
	Entries     []AdjustmentEntry `json:"entries"`
}

// AdjustmentEntry is one override_limit or top_up rule within an Adjustment.
type AdjustmentEntry struct {
	ID          string     `json:"id"`
	Mode        string     `json:"mode"`
	Unit        string     `json:"unit"`
	Currency    string     `json:"currency,omitempty"`
	Amount      string     `json:"amount"`
	WindowID    string     `json:"window_id,omitempty"`
	Model       string     `json:"model,omitempty"`
	WindowStart *time.Time `json:"window_start,omitempty"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	Reason      string     `json:"reason,omitempty"`
	GrantedBy   string     `json:"granted_by,omitempty"`
	CreatedAt   time.Time  `json:"created_at,omitempty"`
}

// AppliedWindowAdjustment describes how one BudgetDraw limit was computed.
type AppliedWindowAdjustment struct {
	DrawID         string   `json:"draw_id"`
	WindowID       string   `json:"window_id,omitempty"`
	BaseLimit      int64    `json:"base_limit"`
	EffectiveLimit int64    `json:"effective_limit"`
	Overridden     bool     `json:"overridden,omitempty"`
	TopUpDelta     int64    `json:"top_up_delta,omitempty"`
	EntryIDs       []string `json:"entry_ids,omitempty"`
}

// ScopeKeyDigest returns the canonical lowercase SHA-256 hex digest of scopeKey.
func ScopeKeyDigest(scopeKey string) string {
	sum := sha256.Sum256([]byte(scopeKey))
	return hex.EncodeToString(sum[:])
}

// AdjustmentResourceID returns the bounded (<= 144 bytes, well within 512)
// canonical resource ID for an Adjustment targeting (targetKind, targetID, scopeKey).
func AdjustmentResourceID(targetKind, targetID, scopeKey string) string {
	return fmt.Sprintf("%s:%s/%s", targetKind, targetID, ScopeKeyDigest(scopeKey))
}

// DecodeAdjustment parses a saved Adjustment strictly (unknown fields refused)
// and verifies its id matches both the resource id and canonical AdjustmentResourceID.
func DecodeAdjustment(id string, raw []byte) (Adjustment, error) {
	var a Adjustment
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return a, fmt.Errorf("invalid budget adjustment specification: %w", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return a, fmt.Errorf("invalid budget adjustment specification: trailing data")
	}
	if a.ID != id {
		return a, fieldErr("id", "id %q must equal the resource id %q", a.ID, id)
	}
	if a.TargetKind != "" && a.TargetID != "" && a.ScopeKey != "" {
		if want := AdjustmentResourceID(a.TargetKind, a.TargetID, a.ScopeKey); id != want {
			return a, fieldErr("id", "id %q must equal canonical resource id %q", id, want)
		}
	}
	return a, nil
}

func validAdjustmentScopeKey(scopeKey string) bool {
	if !text(scopeKey, 1024) {
		return false
	}
	switch {
	case strings.HasPrefix(scopeKey, "principal:"):
		return len(scopeKey) > len("principal:")
	case strings.HasPrefix(scopeKey, "actor:"):
		return len(scopeKey) > len("actor:")
	default:
		return false
	}
}

func validAdjustmentTime(t time.Time) bool {
	return !t.IsZero() && t.Year() >= 1 && t.Year() <= 9999
}

// Validate checks one Adjustment specification on its own.
func (a Adjustment) Validate() error {
	switch a.TargetKind {
	case AdjustmentTargetBudget, AdjustmentTargetOverrideGroup:
	default:
		return fieldErr("target_kind", "target_kind must be budget or override_group")
	}
	if !idPattern.MatchString(a.TargetID) {
		return fieldErr("target_id", "target_id must match [A-Za-z0-9][A-Za-z0-9._-]{0,63}")
	}
	if !validAdjustmentScopeKey(a.ScopeKey) {
		return fieldErr("scope_key", "scope_key must be bounded printable text with prefix principal: or actor:")
	}
	wantID := AdjustmentResourceID(a.TargetKind, a.TargetID, a.ScopeKey)
	if a.ID != wantID || len(a.ID) > 512 {
		return fieldErr("id", "id must equal canonical resource id %q", wantID)
	}
	if a.PrincipalID != "" && !text(a.PrincipalID, 1024) {
		return fieldErr("principal_id", "principal_id must be bounded printable text")
	}
	if len(a.Entries) > MaxAdjustmentEntries {
		return fieldErr("entries", "at most %d adjustment entries", MaxAdjustmentEntries)
	}
	seenIDs := make(map[string]bool, len(a.Entries))
	for i, e := range a.Entries {
		prefix := fmt.Sprintf("entries/%d", i)
		if !idPattern.MatchString(e.ID) || seenIDs[e.ID] {
			return fieldErr(prefix+"/id", "entry id must be unique and match [A-Za-z0-9][A-Za-z0-9._-]{0,63}")
		}
		seenIDs[e.ID] = true
		switch e.Mode {
		case AdjustmentModeTopUp, AdjustmentModeOverrideLimit:
		default:
			return fieldErr(prefix+"/mode", "entry mode must be top_up or override_limit")
		}
		if err := validateLimit(prefix, Limit{Unit: e.Unit, Currency: e.Currency, Amount: e.Amount}); err != nil {
			return err
		}
		if e.WindowID != "" && !idPattern.MatchString(e.WindowID) {
			return fieldErr(prefix+"/window_id", "window_id must match [A-Za-z0-9][A-Za-z0-9._-]{0,63}")
		}
		if e.Model != "" && !text(e.Model, 256) {
			return fieldErr(prefix+"/model", "model must be bounded printable text")
		}
		if e.WindowStart != nil && !validAdjustmentTime(*e.WindowStart) {
			return fieldErr(prefix+"/window_start", "window_start must be a valid non-zero timestamp")
		}
		if e.ExpiresAt != nil && !validAdjustmentTime(*e.ExpiresAt) {
			return fieldErr(prefix+"/expires_at", "expires_at must be a valid non-zero timestamp")
		}
		if e.Reason != "" && !text(e.Reason, 256) {
			return fieldErr(prefix+"/reason", "reason must be bounded printable text")
		}
		if e.GrantedBy != "" && !text(e.GrantedBy, 256) {
			return fieldErr(prefix+"/granted_by", "granted_by must be bounded printable text")
		}
	}
	return nil
}

// ApplyAdjustments layers active per-principal / per-actor override_group and
// budget adjustments onto draws belonging to b without altering draw or
// counter identity fields (ID, CounterID, ScopeKey, WindowID, DrawShape).
func ApplyAdjustments(draws []quotaplex.BudgetDraw, b Budget, scale uint8, model string, now time.Time, adjs ...*Adjustment) ([]quotaplex.BudgetDraw, []AppliedWindowAdjustment, error) {
	if !validAdjustmentTime(now) {
		return nil, nil, fmt.Errorf("valid adjustment evaluation time required")
	}
	nowUTC := now.UTC()

	budgetUnit := b.EffectiveUnit()
	budgetCurrency := b.EffectiveCurrency()
	entryScale := uint8(0)
	if budgetUnit == UnitCost {
		entryScale = scale
	}

	type parsedEntry struct {
		entry  AdjustmentEntry
		amount int64
	}
	var parsedAdjs [][]parsedEntry
	seenAdjIDs := map[string]bool{}
	for _, adj := range adjs {
		if adj == nil {
			continue
		}
		if err := adj.Validate(); err != nil {
			return nil, nil, err
		}
		if seenAdjIDs[adj.ID] {
			return nil, nil, fmt.Errorf("duplicate adjustment %q", adj.ID)
		}
		seenAdjIDs[adj.ID] = true

		switch adj.TargetKind {
		case AdjustmentTargetBudget:
			if adj.TargetID != b.ID {
				return nil, nil, fmt.Errorf("adjustment %q target budget %q does not match %q", adj.ID, adj.TargetID, b.ID)
			}
		case AdjustmentTargetOverrideGroup:
			if b.OverrideGroup == "" || adj.TargetID != b.OverrideGroup {
				return nil, nil, fmt.Errorf("adjustment %q target override_group %q does not match budget %q", adj.ID, adj.TargetID, b.ID)
			}
		}

		if !b.IsPartitioned() {
			return nil, nil, fmt.Errorf("adjustment %q cannot apply to non-partitioned budget %q", adj.ID, b.ID)
		}
		switch b.EffectivePartition() {
		case PartitionPerPrincipal:
			if !strings.HasPrefix(adj.ScopeKey, "principal:") {
				return nil, nil, fmt.Errorf("adjustment %q scope_key %q does not match per_principal budget %q", adj.ID, adj.ScopeKey, b.ID)
			}
		case PartitionPerActor:
			if !strings.HasPrefix(adj.ScopeKey, "actor:") {
				return nil, nil, fmt.Errorf("adjustment %q scope_key %q does not match per_actor budget %q", adj.ID, adj.ScopeKey, b.ID)
			}
		}

		entries := make([]parsedEntry, 0, len(adj.Entries))
		for _, e := range adj.Entries {
			if e.ExpiresAt != nil && !nowUTC.Before(e.ExpiresAt.UTC()) {
				continue
			}
			if e.Unit != budgetUnit || e.Currency != budgetCurrency {
				return nil, nil, fmt.Errorf("adjustment %q entry %q unit/currency (%s/%s) does not match budget %q (%s/%s)", adj.ID, e.ID, e.Unit, e.Currency, b.ID, budgetUnit, budgetCurrency)
			}
			amt, err := ParseAmount(e.Amount, entryScale)
			if err != nil {
				return nil, nil, fmt.Errorf("adjustment %q entry %q amount invalid at scale %d: %w", adj.ID, e.ID, entryScale, err)
			}
			entries = append(entries, parsedEntry{entry: e, amount: amt})
		}
		if len(draws) > 0 {
			for _, d := range draws {
				if adj.ScopeKey != d.ScopeKey {
					return nil, nil, fmt.Errorf("adjustment %q scope_key %q does not match draw scope_key %q", adj.ID, adj.ScopeKey, d.ScopeKey)
				}
			}
		}
		parsedAdjs = append(parsedAdjs, entries)
	}

	out := make([]quotaplex.BudgetDraw, len(draws))
	applied := make([]AppliedWindowAdjustment, len(draws))
	for i, d := range draws {
		if d.ID != b.ID {
			return nil, nil, fmt.Errorf("draw id %q does not match budget id %q", d.ID, b.ID)
		}
		if d.Limit < 0 {
			return nil, nil, fmt.Errorf("draw %q limit must be non-negative", d.ID)
		}
		if d.Unit != budgetUnit || d.Currency != budgetCurrency {
			return nil, nil, fmt.Errorf("draw %q unit/currency (%s/%s) does not match budget %q (%s/%s)", d.ID, d.Unit, d.Currency, b.ID, budgetUnit, budgetCurrency)
		}
		if d.Unit == UnitCost {
			if d.Scale != scale {
				return nil, nil, fmt.Errorf("adjustment scale %d does not match draw scale %d", scale, d.Scale)
			}
		} else if d.Scale != 0 {
			return nil, nil, fmt.Errorf("non-cost draw %q has non-zero scale %d", d.ID, d.Scale)
		}
		if !b.IsPartitioned() && d.ScopeKey != "" {
			return nil, nil, fmt.Errorf("non-partitioned budget %q draw cannot carry scope_key %q", b.ID, d.ScopeKey)
		}
		if b.IsPartitioned() && d.ScopeKey == "" {
			return nil, nil, fmt.Errorf("partitioned budget %q draw requires scope_key", b.ID)
		}

		var (
			winResolved bool
			win         quotaplex.Window
		)
		bestScore := -1
		bestCount := 0
		var bestOverride parsedEntry
		var topUps []parsedEntry

		for _, entries := range parsedAdjs {
			for _, pe := range entries {
				e := pe.entry
				if e.WindowID != "" && e.WindowID != d.WindowID {
					continue
				}
				if e.Model != "" && (model == "" || e.Model != model) {
					continue
				}
				if e.WindowStart != nil {
					if !winResolved {
						var err error
						win, err = d.Period.Resolve(nowUTC)
						if err != nil {
							return nil, nil, fmt.Errorf("resolve window for draw %q: %w", d.ID, err)
						}
						winResolved = true
					}
					if !win.Start.Equal(e.WindowStart.UTC()) {
						continue
					}
				}
				switch e.Mode {
				case AdjustmentModeOverrideLimit:
					score := 0
					if e.Model != "" {
						score += 2
					}
					if e.WindowID != "" {
						score++
					}
					if score > bestScore {
						bestScore = score
						bestOverride = pe
						bestCount = 1
					} else if score == bestScore {
						bestCount++
					}
				case AdjustmentModeTopUp:
					topUps = append(topUps, pe)
				}
			}
		}

		if bestCount > 1 {
			return nil, nil, fmt.Errorf("ambiguous override_limit adjustment for budget %q window %q", b.ID, d.WindowID)
		}

		baseLimit := d.Limit
		effectiveLimit := baseLimit
		overridden := false
		var topUpDelta int64
		var entryIDs []string

		if bestCount == 1 {
			effectiveLimit = bestOverride.amount
			overridden = true
			entryIDs = append(entryIDs, bestOverride.entry.ID)
		}
		for _, tu := range topUps {
			var err error
			topUpDelta, err = checkedAddInt64(topUpDelta, tu.amount)
			if err != nil {
				return nil, nil, err
			}
			effectiveLimit, err = checkedAddInt64(effectiveLimit, tu.amount)
			if err != nil {
				return nil, nil, err
			}
			entryIDs = append(entryIDs, tu.entry.ID)
		}

		dCopy := d
		if len(d.Thresholds) > 0 {
			dCopy.Thresholds = append([]int(nil), d.Thresholds...)
		}
		dCopy.Limit = effectiveLimit
		out[i] = dCopy
		applied[i] = AppliedWindowAdjustment{
			DrawID:         d.ID,
			WindowID:       d.WindowID,
			BaseLimit:      baseLimit,
			EffectiveLimit: effectiveLimit,
			Overridden:     overridden,
			TopUpDelta:     topUpDelta,
			EntryIDs:       entryIDs,
		}
	}
	return out, applied, nil
}

func checkedAddInt64(a, b int64) (int64, error) {
	if a < 0 || b < 0 {
		return 0, fmt.Errorf("nonnegative quantities required")
	}
	if a > math.MaxInt64-b {
		return 0, quotaplex.ErrQuantityOverflow
	}
	return a + b, nil
}
