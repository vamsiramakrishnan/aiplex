package usageledger

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"math/big"
	"time"
)

// PriceKind is the tenant resource kind holding operator-configured prices.
// There is no built-in price list: without a matching price, cost is unknown.
const PriceKind = "model-price"

// Price meters. input_tokens is total input; when cache_read_tokens is also
// priced, input_tokens is charged only for the uncached remainder.
// reasoning_tokens is charged in addition to output_tokens, so configure it
// only for providers that report reasoning separately (a zero price declares
// it included). requests is one per record.
const (
	MeterInput      = "input_tokens"
	MeterOutput     = "output_tokens"
	MeterCacheRead  = "cache_read_tokens"
	MeterCacheWrite = "cache_write_tokens"
	MeterReasoning  = "reasoning_tokens"
	MeterRequests   = "requests"
	// The per-TTL cache-write meters price the parts of cache_write_tokens
	// written with that time-to-live; when one is priced, cache_write_tokens
	// is charged only for the remainder. MeterToolUsePrompt is the Gemini
	// tool-use prompt tokens (separate from input_tokens). Per-call
	// server-tool meters are named "server_tool.<kind>" (see server_tools.go).
	MeterCacheWrite5m  = CounterCacheWrite5m
	MeterCacheWrite1h  = CounterCacheWrite1h
	MeterCacheWrite30m = CounterCacheWrite30m
	MeterCacheWrite12h = CounterCacheWrite12h
	MeterToolUsePrompt = CounterToolUsePrompt
)

// Limits on tiers.
const MaxPriceTiers = 8

var priceMeters = func() map[string]bool {
	meters := map[string]bool{MeterInput: true, MeterOutput: true, MeterCacheRead: true, MeterCacheWrite: true, MeterReasoning: true, MeterRequests: true}
	// Modality token splits are subsets of input/output tokens: a priced split
	// is charged at its own rate and removed from its parent (see Estimate).
	// Unit meters (milliseconds, image counts) are independent quantities.
	for _, name := range heldCounters() {
		meters[name] = true
	}
	return meters
}()

// Rational is Numerator fixed-point money units (at the price's scale) per
// Denominator raw units, the same convention as QuotaPlex unit prices. A zero
// numerator is a declared free meter, distinct from an unpriced one.
type Rational struct {
	Numerator   int64 `json:"numerator"`
	Denominator int64 `json:"denominator"`
}

// PriceTier replaces the price's meters for a request whose input is long.
// It applies when the record's input_tokens (the ledger's total input,
// including cache reads and writes) is greater than AboveInputTokens, and then
// prices the WHOLE request at Meters, not only the tokens above the threshold.
// That is the rule of the providers whose long-context prices the catalogue
// imports (see docs/usage-ledger.md); a provider that charges only the excess
// cannot be expressed. Meters must name exactly the meters of the base price,
// so a meter never switches between priced and unpriced. When several tiers
// apply, the one with the highest threshold wins. A record whose input_tokens
// is unknown cannot select a tier, so its cost is unknown.
type PriceTier struct {
	AboveInputTokens int64               `json:"above_input_tokens"`
	Meters           map[string]Rational `json:"meters"`
}

// PriceSource records where a price came from when it was imported from a
// third-party catalogue rather than written by an operator. It is provenance
// only: it never changes how a price matches or how cost is computed.
type PriceSource struct {
	Catalog     string `json:"catalog"`
	Commit      string `json:"commit,omitempty"`
	RetrievedAt string `json:"retrieved_at,omitempty"`
	SourceURL   string `json:"source_url,omitempty"`
}

// ContractDiscount represents an effective-dated percentage discount applied
// to a tenant model price on [EffectiveFrom, EffectiveUntil).
type ContractDiscount struct {
	ID                 string     `json:"id"`
	PercentBasisPoints int64      `json:"percent_basis_points"`
	EffectiveFrom      time.Time  `json:"effective_from"`
	EffectiveUntil     *time.Time `json:"effective_until,omitempty"`
	Note               string     `json:"note,omitempty"`
}

// Price is the spec of a model-price resource.
type Price struct {
	ID             string              `json:"id"`
	ModelID        string              `json:"model_id"`
	Provider       string              `json:"provider,omitempty"`
	Currency       string              `json:"currency"`
	Scale          uint8               `json:"scale"`
	Meters         map[string]Rational `json:"meters"`
	EffectiveFrom  *time.Time          `json:"effective_from,omitempty"`
	EffectiveUntil *time.Time          `json:"effective_until,omitempty"`
	// Optional selectors. Batch true matches only batch exchanges and false
	// only non-batch ones; ImageSize and ImageQuality match the record's
	// reported image dimensions. A price without a selector matches any value;
	// among matching prices the one with the most selectors wins.
	Batch        *bool  `json:"batch,omitempty"`
	ImageSize    string `json:"image_size,omitempty"`
	ImageQuality string `json:"image_quality,omitempty"`
	// ServiceTier matches the tier the provider reported ("flex", "priority").
	// A price without it matches only standard-tier exchanges: no tier
	// reported, or default, standard or batch (see StandardServiceTier).
	ServiceTier string `json:"service_tier,omitempty"`
	// Tiers are context-length overrides of Meters (see PriceTier).
	Tiers []PriceTier `json:"tiers,omitempty"`
	// Discounts are effective-dated tenant contract discounts on this price.
	Discounts []ContractDiscount `json:"discounts,omitempty"`
	// Source is optional provenance for imported prices.
	Source *PriceSource `json:"source,omitempty"`
}

// Validate checks a price spec.
func (p Price) Validate() error {
	if err := p.validateMetadata(); err != nil {
		return err
	}
	if len(p.Meters) == 0 {
		return invalid("price needs at least one meter")
	}
	if err := validateMeters(p.Meters); err != nil {
		return err
	}
	for _, subset := range CacheSubsetCounters {
		if _, priced := p.Meters[subset]; priced {
			if _, parent := p.Meters[MeterCacheWrite]; !parent {
				return invalid("%s needs cache_write_tokens to be priced too", subset)
			}
		}
	}
	if err := p.validateTiers(); err != nil {
		return err
	}
	if p.EffectiveFrom != nil && p.EffectiveUntil != nil && !p.EffectiveUntil.After(*p.EffectiveFrom) {
		return invalid("effective_until must be after effective_from")
	}
	return validateContractDiscounts(p.Discounts)
}

func (p Price) validateMetadata() error {
	if !validText(p.ID, true) || !validText(p.ModelID, true) || !validText(p.Provider, false) || !validText(p.ImageSize, false) || !validText(p.ImageQuality, false) || !validText(p.ServiceTier, false) {
		return invalid("price id and model_id required")
	}
	if !ValidCurrency(p.Currency) || p.Scale > MaxScale {
		return invalid("price needs a three-letter uppercase currency and scale up to %d", MaxScale)
	}
	if p.Source != nil && (!validText(p.Source.Catalog, true) || !validText(p.Source.Commit, false) || !validText(p.Source.RetrievedAt, false) || !validText(p.Source.SourceURL, false)) {
		return invalid("price source needs a catalogue name and plain-text fields")
	}
	return nil
}

func (p Price) validateTiers() error {
	if len(p.Tiers) > MaxPriceTiers {
		return invalid("a price takes at most %d tiers", MaxPriceTiers)
	}
	for i, tier := range p.Tiers {
		if tier.AboveInputTokens <= 0 || (i > 0 && tier.AboveInputTokens <= p.Tiers[i-1].AboveInputTokens) {
			return invalid("price tiers need positive, strictly increasing above_input_tokens")
		}
		if err := validateMeters(tier.Meters); err != nil {
			return err
		}
		if len(tier.Meters) != len(p.Meters) {
			return invalid("a price tier must price exactly the meters of the base price")
		}
		for name := range tier.Meters {
			if _, ok := p.Meters[name]; !ok {
				return invalid("a price tier must price exactly the meters of the base price")
			}
		}
	}
	return nil
}

func validateContractDiscounts(discounts []ContractDiscount) error {
	if len(discounts) > 64 {
		return invalid("price takes at most 64 contract discounts")
	}
	seenIDs := map[string]bool{}
	for i, d := range discounts {
		if !validText(d.ID, true) || seenIDs[d.ID] {
			return invalid("contract discount id must be unique bounded printable text")
		}
		seenIDs[d.ID] = true
		if d.PercentBasisPoints < 1 || d.PercentBasisPoints > 10000 {
			return invalid("contract discount percent_basis_points must be between 1 and 10000")
		}
		if d.EffectiveFrom.IsZero() {
			return invalid("contract discount effective_from is required")
		}
		if d.EffectiveUntil != nil && !d.EffectiveUntil.After(d.EffectiveFrom) {
			return invalid("contract discount effective_until must be after effective_from")
		}
		if !validText(d.Note, false) {
			return invalid("contract discount note is not bounded printable text")
		}
		for j := 0; j < i; j++ {
			prev := discounts[j]
			overlaps := (d.EffectiveUntil == nil || prev.EffectiveFrom.Before(*d.EffectiveUntil)) &&
				(prev.EffectiveUntil == nil || d.EffectiveFrom.Before(*prev.EffectiveUntil))
			if overlaps {
				return invalid("contract discount windows %q and %q overlap", prev.ID, d.ID)
			}
		}
	}
	return nil
}

func activeContractDiscount(discounts []ContractDiscount, at time.Time) *ContractDiscount {
	if len(discounts) == 0 || at.IsZero() {
		return nil
	}
	atUTC := at.UTC()
	for _, d := range discounts {
		from := d.EffectiveFrom.UTC()
		if atUTC.Before(from) {
			continue
		}
		if d.EffectiveUntil != nil && !atUTC.Before(d.EffectiveUntil.UTC()) {
			continue
		}
		out := d
		return &out
	}
	return nil
}

func validateMeters(meters map[string]Rational) error {
	if len(meters) == 0 {
		return invalid("price needs at least one meter")
	}
	for name, rate := range meters {
		if _, tool := serverToolKindOfMeter(name); !priceMeters[name] && !tool {
			return invalid("unknown price meter %q", name)
		}
		if rate.Numerator < 0 || rate.Denominator <= 0 {
			return invalid("price meter %s needs a nonnegative numerator and positive denominator", name)
		}
	}
	return nil
}

// StandardServiceTier reports whether a reported service tier is the standard
// one a price without a service_tier selector covers.
func StandardServiceTier(tier string) bool {
	switch tier {
	case "", "default", "standard", "batch":
		return true
	}
	return false
}

// DecodePrice strictly decodes a stored or submitted spec for resource id.
func DecodePrice(id string, raw []byte) (Price, error) {
	var p Price
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&p); err != nil {
		return Price{}, invalid("price spec: %v", err)
	}
	if decoder.Decode(new(any)) != io.EOF {
		return Price{}, invalid("trailing price specification")
	}
	if p.ID != id {
		return Price{}, invalid("price id must match the resource id")
	}
	return p, p.Validate()
}

func (p Price) applies(r Record) bool {
	if p.ModelID != r.ModelID || r.ModelID == "" {
		return false
	}
	if p.Provider != "" && p.Provider != r.Provider {
		return false
	}
	if p.EffectiveFrom != nil && r.StartedAt.Before(*p.EffectiveFrom) {
		return false
	}
	if p.EffectiveUntil != nil && !r.StartedAt.Before(*p.EffectiveUntil) {
		return false
	}
	if p.Batch != nil && *p.Batch != r.Batch {
		return false
	}
	if (p.ImageSize != "" && p.ImageSize != r.ImageSize) || (p.ImageQuality != "" && p.ImageQuality != r.ImageQuality) {
		return false
	}
	if p.ServiceTier == "" && !StandardServiceTier(r.ServiceTier) {
		return false
	}
	if p.ServiceTier != "" && p.ServiceTier != r.ServiceTier {
		return false
	}
	return true
}

// specificity counts the selectors a price narrows by.
func (p Price) specificity() int {
	n := 0
	for _, set := range []bool{p.Provider != "", p.Batch != nil, p.ImageSize != "", p.ImageQuality != "", p.ServiceTier != ""} {
		if set {
			n++
		}
	}
	return n
}

// MatchPrice selects the one price for a record. The price with the most
// matching selectors (provider, batch, image dimensions) wins over a less
// specific one; any remaining ambiguity yields no match rather than a guess.
func MatchPrice(prices []Price, r Record) (Price, bool) {
	best, bestScore := []Price{}, -1
	for _, p := range prices {
		if p.Validate() != nil || !p.applies(r) {
			continue
		}
		switch score := p.specificity(); {
		case score > bestScore:
			best, bestScore = []Price{p}, score
		case score == bestScore:
			best = append(best, p)
		}
	}
	if len(best) != 1 {
		return Price{}, false
	}
	return best[0], true
}

// DiscountAdjustment describes an optional exact fractional discount applied
// before rounding at the price's scale. When Den > 0, net = gross * Num / Den.
type DiscountAdjustment struct {
	ID          string
	DiscountPct string
	Num         int64 // 0..Den (when Den > 0, net = gross * Num / Den)
	Den         int64
}

func (d *DiscountAdjustment) valid() bool {
	if d == nil {
		return true
	}
	if !validFinOpsID(d.ID, MaxFinOpsIDLength) || !validNonNegDecimal(d.DiscountPct) {
		return false
	}
	if d.Den < 0 {
		return false
	}
	if d.Den > 0 && (d.Num < 0 || d.Num > d.Den) {
		return false
	}
	return true
}

// Estimate prices a record's known usage exactly: it sums rational terms and
// rounds up once, at the price's scale (the amount is the smallest integer of
// minor units not below the exact value; when it rounded, Cost.Exact keeps the
// exact fraction so summaries can add exact values before rounding). It returns
// an unknown cost when no single price matches, when a priced meter's quantity
// is unknown, or when a known non-zero quantity has no price. Prices are never
// invented.
func Estimate(prices []Price, r Record) Cost {
	p, ok := MatchPrice(prices, r)
	if !ok {
		return UnknownCost()
	}
	return EstimateWith(p, r)
}

// EstimateWithDiscount estimates a record's cost and applies an optional
// discount using exact rational arithmetic and a single ceiling at the price's
// scale. When no single price matches or usage cannot be priced, it returns
// UnknownCost() and empty gross/net USD strings.
func EstimateWithDiscount(prices []Price, rec Record, discount *DiscountAdjustment) (Cost, string, string) {
	if !discount.valid() {
		return UnknownCost(), "", ""
	}
	p, ok := MatchPrice(prices, rec)
	if !ok {
		return UnknownCost(), "", ""
	}
	grossExact, ok := estimateExactRat(p, rec)
	if !ok {
		return UnknownCost(), "", ""
	}
	netExact := new(big.Rat).Set(grossExact)
	if discount != nil && discount.Den > 0 {
		netExact.Mul(netExact, big.NewRat(discount.Num, discount.Den))
	}
	netCost := roundedCostFromRat(p, netExact)
	var grossUSD, netUSD string
	if p.Currency == "USD" {
		grossWhole := ceilRat(grossExact)
		grossUSD, _ = DecimalString(grossWhole.String(), p.Scale)
		netUSD, _ = DecimalString(netCost.Amount, p.Scale)
	}
	return netCost, grossUSD, netUSD
}

func roundedCostFromRat(p Price, total *big.Rat) Cost {
	whole, remainder := new(big.Int), new(big.Int)
	whole.QuoRem(total.Num(), total.Denom(), remainder)
	cost := Cost{Basis: BasisEstimated, Currency: p.Currency, Scale: p.Scale, PriceID: p.ID}
	if remainder.Sign() > 0 {
		whole.Add(whole, big.NewInt(1))
		cost.Exact = total.String()
	}
	cost.Amount = whole.String()
	return cost
}

// EstimateWith prices a record with one chosen price, applying any
// effective-dated ContractDiscount configured on the price.
func EstimateWith(p Price, r Record) Cost {
	total, ok := estimateExactRat(p, r)
	if !ok {
		return UnknownCost()
	}
	if disc := activeContractDiscount(p.Discounts, r.StartedAt); disc != nil {
		return applyDiscountToRat(p, total, *disc)
	}
	return roundedCostFromRat(p, total)
}

func applyDiscountToRat(p Price, total *big.Rat, disc ContractDiscount) Cost {
	whole, remainder := new(big.Int), new(big.Int)
	whole.QuoRem(total.Num(), total.Denom(), remainder)
	cost := Cost{
		Basis:               BasisEstimated,
		Currency:            p.Currency,
		Scale:               p.Scale,
		PriceID:             p.ID,
		DiscountBasisPoints: disc.PercentBasisPoints,
		DiscountID:          disc.ID,
	}
	grossWhole := new(big.Int).Set(whole)
	if remainder.Sign() > 0 {
		grossWhole.Add(grossWhole, big.NewInt(1))
		cost.GrossExact = total.String()
	}
	cost.GrossAmount = grossWhole.String()
	factor := new(big.Rat).SetFrac(big.NewInt(10000-disc.PercentBasisPoints), big.NewInt(10000))
	netTotal := new(big.Rat).Mul(total, factor)
	whole, remainder = new(big.Int), new(big.Int)
	whole.QuoRem(netTotal.Num(), netTotal.Denom(), remainder)
	if remainder.Sign() > 0 {
		whole.Add(whole, big.NewInt(1))
		cost.Exact = netTotal.String()
	}
	cost.Amount = whole.String()
	return cost
}

func estimateExactRat(p Price, r Record) (*big.Rat, bool) {
	meters := p.Meters
	for _, tier := range p.Tiers {
		// Tiers are validated ascending: the last one passed wins. The
		// threshold counts the ledger's total input (cache reads and writes
		// included), and an unknown input cannot select a tier.
		if r.Usage == nil || r.Usage.InputTokens == nil {
			return nil, false
		}
		if *r.Usage.InputTokens > tier.AboveInputTokens {
			meters = tier.Meters
		}
	}
	quantities, ok := preparePriceQuantities(meters, r)
	if !ok {
		return nil, false
	}
	if !validateDeclaredPriceMeters(meters, quantities, r.ServerTools) {
		return nil, false
	}
	total := new(big.Rat)
	for meter, rate := range meters {
		q := quantities[meter]
		if kind, tool := serverToolKindOfMeter(meter); tool {
			n := r.ServerTools[kind]
			q = &n
		}
		if q == nil {
			if rate.Numerator == 0 {
				continue
			}
			return nil, false
		}
		term := new(big.Rat).SetFrac(new(big.Int).Mul(big.NewInt(*q), big.NewInt(rate.Numerator)), big.NewInt(rate.Denominator))
		total.Add(total, term)
	}
	return total, true
}

func preparePriceQuantities(meters map[string]Rational, r Record) (map[string]*int64, bool) {
	quantities := map[string]*int64{MeterRequests: Int64(r.Requests)}
	if r.Usage == nil {
		return quantities, true
	}
	quantities[MeterOutput] = r.Usage.OutputTokens
	quantities[MeterCacheRead] = r.Usage.CacheReadTokens
	quantities[MeterCacheWrite] = r.Usage.CacheWriteTokens
	quantities[MeterReasoning] = r.Usage.ReasoningTokens
	quantities[MeterInput] = r.Usage.InputTokens
	for _, name := range append(append([]string{}, ModalityCounters...), UnitCounters...) {
		quantities[name] = r.Usage.UnitCounter(name)
	}
	if !validateCacheSubsets(r.Usage, quantities) || !validateModalityPricing(meters, quantities) {
		return nil, false
	}
	subtract := func(parent string, subsets []string) {
		for _, subset := range subsets {
			if _, priced := meters[subset]; !priced || quantities[parent] == nil {
				continue
			}
			whole := quantities[parent]
			quantities[parent] = nil
			if value := quantities[subset]; value != nil && *value <= *whole {
				quantities[parent] = Int64(*whole - *value)
			}
		}
	}
	subtract(MeterInput, append([]string{MeterCacheRead, MeterCacheWrite}, InputModalityCounters...))
	subtract(MeterCacheWrite, CacheSubsetCounters)
	subtract(MeterOutput, OutputModalityCounters)
	return quantities, true
}

func validateCacheSubsets(u *Usage, quantities map[string]*int64) bool {
	// The per-TTL subsets never exceed cache_write_tokens, alone or
	// together; a record that says otherwise cannot be priced. A zero
	// cache-write total means every TTL bucket is zero.
	var subsetSum int64
	for _, name := range CacheSubsetCounters {
		quantities[name] = u.UnitCounter(name)
		if w := u.CacheWriteTokens; w != nil && *w == 0 && quantities[name] == nil {
			quantities[name] = Int64(0)
		}
		if q := quantities[name]; q != nil {
			if *q > math.MaxInt64-subsetSum {
				return false
			}
			subsetSum += *q
		}
	}
	// With the total unknown, positive subsets say only that it is at
	// least their sum: it cannot be priced, and leaving it out would
	// under-charge.
	if w := u.CacheWriteTokens; (w != nil && subsetSum > *w) || (w == nil && subsetSum > 0) {
		return false
	}
	return true
}

func validateModalityPricing(meters map[string]Rational, quantities map[string]*int64) bool {
	// A price that states a non-text rate for one modality of a direction
	// bills the modalities separately, so every other non-text modality
	// the record reports must be priced too. A flat price (no modality
	// meter) covers all modalities at its parent rate.
	for _, group := range [][]string{InputModalityCounters, OutputModalityCounters} {
		aware := false
		for _, name := range group {
			if _, priced := meters[name]; priced && !textModality(name) {
				aware = true
			}
		}
		if !aware {
			continue
		}
		for _, name := range group {
			if _, priced := meters[name]; priced || textModality(name) {
				continue
			}
			if q := quantities[name]; q != nil && *q > 0 {
				return false
			}
		}
	}
	// Cache subsets and input modality splits may overlap (cached audio is
	// both). Pricing both kinds is only exact when the priced cache subsets
	// are known to be zero.
	inputModalityPriced := false
	for _, name := range InputModalityCounters {
		if _, priced := meters[name]; priced {
			inputModalityPriced = true
		}
	}
	if !inputModalityPriced {
		return true
	}
	nonText := false
	for _, name := range InputModalityCounters {
		if q := quantities[name]; !textModality(name) && q != nil && *q > 0 {
			nonText = true
		}
	}
	for _, cache := range []string{MeterCacheRead, MeterCacheWrite} {
		if _, priced := meters[cache]; priced {
			if q := quantities[cache]; q == nil || (*q != 0 && nonText) {
				return false
			}
		}
	}
	return true
}

func validateDeclaredPriceMeters(meters map[string]Rational, quantities map[string]*int64, serverTools map[string]int64) bool {
	declared := append(append([]string{MeterInput, MeterOutput, MeterCacheWrite, MeterReasoning}, CacheWriteLongTTLCounters...), UnitCounters...)
	for _, meter := range declared {
		if q := quantities[meter]; q != nil && *q > 0 {
			if _, priced := meters[meter]; !priced {
				return false
			}
		}
	}
	if q := quantities[MeterCacheRead]; q != nil && *q > 0 {
		_, cachePriced := meters[MeterCacheRead]
		_, inputPriced := meters[MeterInput]
		if !cachePriced && !inputPriced {
			return false
		}
	}
	for kind, n := range serverTools {
		if n > 0 {
			if _, priced := meters[ServerToolMeter(kind)]; !priced {
				return false
			}
		}
	}
	return true
}

func textModality(name string) bool {
	return name == CounterInputTextTokens || name == CounterOutputTextTokens
}
