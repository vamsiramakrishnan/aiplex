package pricecatalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// KindContractDiscount is the tenant resource kind for effective-dated
// enterprise contract discounts.
const KindContractDiscount = "contract-discount"

// ErrAmbiguousDiscount indicates that multiple active contract discounts tied
// in ranking with differing discount percentages.
var ErrAmbiguousDiscount = errors.New("ambiguous contract discount")

var (
	discountIDPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	discountPctPattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,2})(\.[0-9]{1,6})?$`)
)

// ContractDiscount defines an effective-dated percentage discount scoped by
// optional provider, surface, and model prefix selectors.
type ContractDiscount struct {
	ID            string     `json:"id"`
	DisplayName   string     `json:"display_name,omitempty"`
	Provider      string     `json:"provider,omitempty"`
	SurfaceID     string     `json:"surface_id,omitempty"`
	ModelPrefix   string     `json:"model_prefix,omitempty"`
	EffectiveFrom time.Time  `json:"effective_from"`
	EffectiveTo   *time.Time `json:"effective_to,omitempty"`
	DiscountPct   string     `json:"discount_pct"` // exact decimal string in [0, 100], up to 6 decimals
	Priority      int        `json:"priority,omitempty"`
}

// DecodeContractDiscount strictly decodes a contract discount resource and
// verifies that its ID matches id and all fields pass validation.
func DecodeContractDiscount(id string, raw []byte) (ContractDiscount, error) {
	var d ContractDiscount
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return ContractDiscount{}, fmt.Errorf("invalid contract discount: %w", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return ContractDiscount{}, fmt.Errorf("invalid contract discount: trailing data")
	}
	if id == "" || d.ID != id {
		return ContractDiscount{}, fmt.Errorf("contract discount id %q must equal resource id %q", d.ID, id)
	}
	if err := d.Validate(); err != nil {
		return ContractDiscount{}, err
	}
	return d, nil
}

// Validate checks a contract discount specification.
func (d ContractDiscount) Validate() error {
	if !discountIDPattern.MatchString(d.ID) {
		return fmt.Errorf("contract discount id must match [A-Za-z0-9][A-Za-z0-9._-]{0,63}")
	}
	if d.DisplayName != "" && !validDiscountDisplayName(d.DisplayName) {
		return fmt.Errorf("contract discount display_name must be bounded printable text")
	}
	if err := validateDiscountSelectors(d); err != nil {
		return err
	}
	if !validDiscountTime(d.EffectiveFrom) {
		return fmt.Errorf("contract discount requires valid non-zero effective_from")
	}
	if d.EffectiveTo != nil {
		if !validDiscountTime(*d.EffectiveTo) || !d.EffectiveTo.After(d.EffectiveFrom) {
			return fmt.Errorf("contract discount effective_to must be after effective_from")
		}
	}
	if _, err := parseDiscountPct(d.DiscountPct); err != nil {
		return err
	}
	if d.Priority < -10000 || d.Priority > 10000 {
		return fmt.Errorf("contract discount priority must be between -10000 and 10000")
	}
	return nil
}

func validateDiscountSelectors(d ContractDiscount) error {
	if d.Provider != "" && !validDiscountASCII(d.Provider, false) {
		return fmt.Errorf("contract discount provider must be bounded printable ASCII without wildcards")
	}
	if d.SurfaceID != "" && !validDiscountASCII(d.SurfaceID, false) {
		return fmt.Errorf("contract discount surface_id must be bounded printable ASCII without wildcards")
	}
	if d.ModelPrefix != "" && !validDiscountASCII(d.ModelPrefix, true) {
		return fmt.Errorf("contract discount model_prefix must be bounded printable ASCII without wildcards")
	}
	return nil
}

func validDiscountDisplayName(s string) bool {
	if len(s) > 128 || !utf8.ValidString(s) || strings.TrimSpace(s) != s {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func validDiscountASCII(s string, rejectRegexMeta bool) bool {
	if len(s) == 0 || len(s) > 128 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x21 || c > 0x7e {
			return false
		}
		if c == '*' || c == '?' {
			return false
		}
		if rejectRegexMeta {
			switch c {
			case '[', ']', '(', ')', '{', '}', '^', '$', '\\', '|', '+':
				return false
			}
		}
	}
	return true
}

func validDiscountTime(t time.Time) bool {
	return !t.IsZero() && t.Year() >= 1 && t.Year() <= 9999
}

func parseDiscountPct(raw string) (*big.Rat, error) {
	if !discountPctPattern.MatchString(raw) {
		return nil, fmt.Errorf("discount_pct %q must be an exact decimal in [0, 100] with at most 6 decimal places", raw)
	}
	pct, ok := new(big.Rat).SetString(raw)
	if !ok || pct.Sign() < 0 || pct.Cmp(big.NewRat(100, 1)) > 0 {
		return nil, fmt.Errorf("discount_pct %q must be between 0 and 100", raw)
	}
	return pct, nil
}

func (d ContractDiscount) activeAt(at time.Time) bool {
	if at.Before(d.EffectiveFrom) {
		return false
	}
	return d.EffectiveTo == nil || at.Before(*d.EffectiveTo)
}

func (d ContractDiscount) matches(provider, surfaceID, modelID string) bool {
	if d.Provider != "" && !strings.EqualFold(d.Provider, provider) {
		return false
	}
	if d.SurfaceID != "" && d.SurfaceID != surfaceID {
		return false
	}
	if d.ModelPrefix != "" && !strings.HasPrefix(modelID, d.ModelPrefix) {
		return false
	}
	return true
}

func (d ContractDiscount) specificity() int {
	score := 0
	if d.SurfaceID != "" {
		score += 4
	}
	if d.Provider != "" {
		score += 2
	}
	if d.ModelPrefix != "" {
		score += 1
	}
	return score
}

func compareDiscountRank(a, b ContractDiscount) int {
	if a.Priority != b.Priority {
		if a.Priority > b.Priority {
			return 1
		}
		return -1
	}
	sa, sb := a.specificity(), b.specificity()
	if sa != sb {
		if sa > sb {
			return 1
		}
		return -1
	}
	if len(a.ModelPrefix) != len(b.ModelPrefix) {
		if len(a.ModelPrefix) > len(b.ModelPrefix) {
			return 1
		}
		return -1
	}
	return 0
}

// ResolveContractDiscount selects the single highest-ranked active contract
// discount for (provider, surfaceID, modelID) at time at. Returns (nil, nil)
// when no discount matches, and fails closed with ErrAmbiguousDiscount on
// equal-rank ties with differing discount percentages.
func ResolveContractDiscount(discounts []ContractDiscount, provider, surfaceID, modelID string, at time.Time) (*ContractDiscount, error) {
	if !validDiscountTime(at) {
		return nil, fmt.Errorf("discount evaluation time must be valid and non-zero")
	}
	var winners []ContractDiscount
	for _, d := range discounts {
		if err := d.Validate(); err != nil {
			return nil, fmt.Errorf("invalid contract discount %q: %w", d.ID, err)
		}
		if !d.activeAt(at) || !d.matches(provider, surfaceID, modelID) {
			continue
		}
		if len(winners) == 0 {
			winners = append(winners, d)
			continue
		}
		cmp := compareDiscountRank(d, winners[0])
		if cmp > 0 {
			winners = append(winners[:0], d)
		} else if cmp == 0 {
			winners = append(winners, d)
		}
	}
	if len(winners) == 0 {
		return nil, nil
	}
	chosen, err := resolveDiscountTies(winners)
	if err != nil {
		return nil, err
	}
	if chosen.EffectiveTo != nil {
		t := *chosen.EffectiveTo
		chosen.EffectiveTo = &t
	}
	return &chosen, nil
}

func resolveDiscountTies(winners []ContractDiscount) (ContractDiscount, error) {
	if len(winners) == 1 {
		return winners[0], nil
	}
	basePct, err := parseDiscountPct(winners[0].DiscountPct)
	if err != nil {
		return ContractDiscount{}, err
	}
	chosen := winners[0]
	for _, w := range winners[1:] {
		pct, err := parseDiscountPct(w.DiscountPct)
		if err != nil {
			return ContractDiscount{}, err
		}
		if pct.Cmp(basePct) != 0 {
			return ContractDiscount{}, fmt.Errorf("%w: %q (%s%%) and %q (%s%%) tie at priority %d",
				ErrAmbiguousDiscount, chosen.ID, chosen.DiscountPct, w.ID, w.DiscountPct, chosen.Priority)
		}
		if w.ID < chosen.ID {
			chosen = w
		}
	}
	return chosen, nil
}

// DiscountMultiplier computes the exact reduced rational multiplier
// (100 - discount_pct) / 100 as num / den.
func DiscountMultiplier(d ContractDiscount) (num, den int64, err error) {
	pct, err := parseDiscountPct(d.DiscountPct)
	if err != nil {
		return 0, 0, err
	}
	hundred := big.NewRat(100, 1)
	mult := new(big.Rat).Sub(hundred, pct)
	mult.Quo(mult, hundred)
	if !mult.Num().IsInt64() || !mult.Denom().IsInt64() || mult.Denom().Sign() <= 0 || mult.Num().Sign() < 0 {
		return 0, 0, fmt.Errorf("discount multiplier does not fit int64")
	}
	return mult.Num().Int64(), mult.Denom().Int64(), nil
}

// ApplyDiscountRat multiplies a non-negative exact gross amount by the
// contract discount multiplier without floating-point rounding.
func ApplyDiscountRat(gross *big.Rat, d ContractDiscount) (*big.Rat, error) {
	if gross == nil || gross.Sign() < 0 {
		return nil, fmt.Errorf("gross amount must be non-nil and non-negative")
	}
	num, den, err := DiscountMultiplier(d)
	if err != nil {
		return nil, err
	}
	return new(big.Rat).Mul(gross, new(big.Rat).SetFrac64(num, den)), nil
}
