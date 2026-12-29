package pricesync

import (
	"fmt"
	"math/big"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/pricecatalog"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// SourceCatalog is the PriceSource.Catalog of synced prices.
const SourceCatalog = "google-pricing-api"

// Scale is the fixed-point scale of synced prices (millionths of a currency
// unit), the same as catalogue imports. The stored rate is exact at any scale.
const Scale = pricecatalog.Scale

// DisagreementPercent is how far (in percent of the catalogue value) a synced
// rate may differ from the bundled catalogue before the plan warns. Contract
// prices legitimately differ, so it is a warning, never a refusal.
const DisagreementPercent = 50

// AllowedMeters are the ledger meters a SKU may map to: token meters only.
var AllowedMeters = []string{
	usageledger.MeterInput, usageledger.MeterOutput, usageledger.MeterCacheRead, usageledger.MeterCacheWrite,
	usageledger.CounterInputAudioTokens, usageledger.CounterInputImageTokens, usageledger.CounterInputVideoTokens,
	usageledger.CounterOutputAudioTokens, usageledger.CounterOutputImageTokens,
}

// RequiredMeters must all be priced for a model to be priced at all.
var RequiredMeters = []string{usageledger.MeterInput, usageledger.MeterOutput}

var modelIDRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@/-]{0,127}$`)

// AllowedProviders are the provider ids a usage record can carry for a
// catalogued provider (pricecatalog.Providers).
func AllowedProviders() []string {
	seen := map[string]bool{}
	var out []string
	for _, name := range pricecatalog.ProviderNames() {
		if p := pricecatalog.LedgerProvider(name); p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

func allowedMeter(m string) bool {
	for _, a := range AllowedMeters {
		if a == m {
			return true
		}
	}
	return false
}

func allowedProvider(p string) bool {
	for _, a := range AllowedProviders() {
		if a == p {
			return true
		}
	}
	return false
}

// Input is everything one sync works from.
type Input struct {
	BillingAccount string
	FetchedAt      time.Time
	SKUs           []SKU
	Prices         map[string]SKUPrice
	// PriceErrors are SKUs whose price could not be read.
	PriceErrors map[string]string
	Mapping     Mapping
	// Catalog, when set, is used to cross-check synced rates.
	Catalog *pricecatalog.Catalog
}

// MeterRate is one meter of a planned price and where it came from.
type MeterRate struct {
	Meter   string               `json:"meter"`
	SKU     string               `json:"sku_id"`
	PerMtok string               `json:"per_mtok"` // exact decimal per million tokens
	Rate    usageledger.Rational `json:"rate"`
	Basis   string               `json:"basis"` // "contract" or "list"
}

// PlannedPrice is one model-price the sync would write.
type PlannedPrice struct {
	Price  usageledger.Price `json:"price"`
	Meters []MeterRate       `json:"meters"`
}

// Unpriced is a SKU or model the sync leaves without a price, and why.
type Unpriced struct {
	SKU         string `json:"sku_id,omitempty"`
	Description string `json:"description,omitempty"`
	Model       string `json:"model,omitempty"`
	Status      string `json:"status"` // unmapped, proposed, ignored, rejected, invalid, incomplete, conflict
	Reason      string `json:"reason"`
}

// Plan is what a sync would write and what it leaves unpriced.
type Plan struct {
	Prices   []PlannedPrice `json:"prices"`
	Unpriced []Unpriced     `json:"unpriced"`
	Warnings []string       `json:"warnings"`
}

type mappedRate struct {
	entry Entry
	sku   SKU
	rate  usageledger.Rational
	exact *big.Rat // currency units per token
	cur   string
	basis string
}

type groupKey struct {
	provider, model string
	batch           bool
}

// Build checks the mapping against what the API returned and converts every
// accepted, valid entry. Nothing is guessed: whatever fails a check is listed
// in Unpriced with the reason, and a model is priced only when all of its
// required meters are, from distinct SKUs, in one currency.
func Build(in Input) Plan {
	plan := Plan{Prices: []PlannedPrice{}, Unpriced: []Unpriced{}, Warnings: []string{}}
	entries, dupes := indexEntries(in.Mapping)
	groups := map[groupKey][]mappedRate{}
	seenSKU := map[string]bool{}
	for _, sku := range in.SKUs {
		if seenSKU[sku.ID] {
			continue
		}
		seenSKU[sku.ID] = true
		un := func(status, reason string) {
			plan.Unpriced = append(plan.Unpriced, Unpriced{SKU: sku.ID, Description: sku.Description, Status: status, Reason: reason})
		}
		if dupes[sku.ID] {
			un("invalid", "the mapping names this SKU more than once")
			continue
		}
		e, ok := entries[sku.ID]
		switch {
		case !ok:
			un("unmapped", "no mapping entry")
			continue
		case e.Status == StatusProposed:
			un("proposed", "proposed mapping, not accepted ("+e.Model+" "+e.Meter+")")
			continue
		case e.Status == StatusIgnored:
			un("ignored", "ignored in the mapping")
			continue
		case e.Status == StatusRejected:
			un("rejected", "rejected in the mapping")
			continue
		}
		mr, err := convertEntry(e, sku, in)
		if err != nil {
			un("invalid", err.Error())
			continue
		}
		k := groupKey{e.Provider, e.Model, e.Batch}
		groups[k] = append(groups[k], mr)
	}
	for _, e := range in.Mapping.Entries {
		if e.Status == StatusAccepted && !seenSKU[e.SKUID] {
			plan.Warnings = append(plan.Warnings, fmt.Sprintf("accepted SKU %s (%s) was not returned by the Pricing API for this service; it may have been retired", e.SKUID, e.Model))
		}
	}
	plan.buildGroups(groups, in)
	sort.Slice(plan.Unpriced, func(i, j int) bool {
		a, b := plan.Unpriced[i], plan.Unpriced[j]
		if a.Status != b.Status {
			return a.Status < b.Status
		}
		return a.SKU+a.Model < b.SKU+b.Model
	})
	return plan
}

func indexEntries(m Mapping) (map[string]Entry, map[string]bool) {
	entries, dupes := map[string]Entry{}, map[string]bool{}
	for _, e := range m.Entries {
		if _, ok := entries[e.SKUID]; ok {
			dupes[e.SKUID] = true
		}
		entries[e.SKUID] = e
	}
	return entries, dupes
}

func (plan *Plan) buildGroups(groups map[groupKey][]mappedRate, in Input) {
	keys := make([]groupKey, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		return fmt.Sprint(a.provider, a.model, a.batch) < fmt.Sprint(b.provider, b.model, b.batch)
	})
	ids := map[string]groupKey{}
	for _, k := range keys {
		rates := groups[k]
		pp, reason, status := buildPrice(k, rates, in)
		if reason == "" {
			if other, clash := ids[pp.Price.ID]; clash {
				reason, status = fmt.Sprintf("its price id %s is also the id of %s/%s", pp.Price.ID, other.provider, other.model), "conflict"
			}
		}
		if reason != "" {
			label := k.model
			if k.batch {
				label += " (batch)"
			}
			skus := make([]string, 0, len(rates))
			for _, r := range rates {
				skus = append(skus, r.sku.ID)
			}
			plan.Unpriced = append(plan.Unpriced, Unpriced{Model: label, SKU: strings.Join(skus, ","), Status: status, Reason: reason})
			continue
		}
		ids[pp.Price.ID] = k
		plan.Prices = append(plan.Prices, pp)
		plan.Warnings = append(plan.Warnings, crossCheck(pp, in.Catalog)...)
	}
}

func buildPrice(k groupKey, rates []mappedRate, in Input) (PlannedPrice, string, string) {
	byMeter := map[string]mappedRate{}
	currency := ""
	for _, r := range rates {
		if prev, dup := byMeter[r.entry.Meter]; dup {
			return PlannedPrice{}, fmt.Sprintf("SKUs %s and %s both map to %s; tiered or regional prices are not guessed, ignore one of them", prev.sku.ID, r.sku.ID, r.entry.Meter), "conflict"
		}
		byMeter[r.entry.Meter] = r
		if currency != "" && r.cur != currency {
			return PlannedPrice{}, fmt.Sprintf("its SKUs are priced in more than one currency (%s, %s)", currency, r.cur), "invalid"
		}
		currency = r.cur
	}
	var missing []string
	for _, m := range RequiredMeters {
		if _, ok := byMeter[m]; !ok {
			missing = append(missing, m)
		}
	}
	if len(missing) > 0 {
		return PlannedPrice{}, "no accepted SKU for " + strings.Join(missing, ", ") + "; a model is priced only when all of input_tokens and output_tokens are", "incomplete"
	}
	meters := make([]string, 0, len(byMeter))
	for m := range byMeter {
		meters = append(meters, m)
	}
	sort.Strings(meters)
	p := usageledger.Price{
		ID:       priceID(k),
		ModelID:  k.model,
		Provider: k.provider,
		Currency: currency,
		Scale:    Scale,
		Meters:   map[string]usageledger.Rational{},
	}
	if k.batch {
		t := true
		p.Batch = &t
	}
	pp := PlannedPrice{}
	var skus []string
	for _, m := range meters {
		r := byMeter[m]
		p.Meters[m] = r.rate
		skus = append(skus, r.sku.ID)
		pp.Meters = append(pp.Meters, MeterRate{Meter: m, SKU: r.sku.ID, PerMtok: perMtok(r.exact), Rate: r.rate, Basis: r.basis})
	}
	p.Source = &usageledger.PriceSource{
		Catalog:     SourceCatalog,
		Commit:      bounded("skus:"+strings.Join(skus, ","), usageledger.MaxTextLength),
		RetrievedAt: in.FetchedAt.UTC().Format(time.RFC3339),
		SourceURL:   DefaultEndpoint + "/v1beta/billingAccounts/" + in.BillingAccount + "/skus",
	}
	if err := p.Validate(); err != nil {
		return PlannedPrice{}, "the converted price is not valid: " + err.Error(), "invalid"
	}
	pp.Price = p
	return pp, "", ""
}

func bounded(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// priceID is "gcp-<provider>-<model>[-batch]" with every character outside
// [a-z0-9._-] replaced by a dash.
func priceID(k groupKey) string {
	var b strings.Builder
	for _, c := range strings.ToLower("gcp-" + k.provider + "-" + k.model) {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '.', c == '-', c == '_':
			b.WriteRune(c)
		default:
			b.WriteByte('-')
		}
	}
	if k.batch {
		b.WriteString("-batch")
	}
	return b.String()
}

// convertEntry checks one accepted entry against its SKU and price and
// converts the price to the ledger's exact rational.
func convertEntry(e Entry, sku SKU, in Input) (mappedRate, error) {
	if !modelIDRE.MatchString(e.Model) {
		return mappedRate{}, fmt.Errorf("accepted entry needs a model id")
	}
	if !allowedProvider(e.Provider) {
		return mappedRate{}, fmt.Errorf("provider %q is not one of %s", e.Provider, strings.Join(AllowedProviders(), ", "))
	}
	if !allowedMeter(e.Meter) {
		return mappedRate{}, fmt.Errorf("meter %q is not one of %s", e.Meter, strings.Join(AllowedMeters, ", "))
	}
	if e.SKUDescription != "" && strings.TrimSpace(e.SKUDescription) != sku.Description {
		return mappedRate{}, fmt.Errorf("the SKU text changed since it was reviewed (now %q); review the entry and update sku_description", sku.Description)
	}
	if why, bad := in.PriceErrors[sku.ID]; bad {
		return mappedRate{}, fmt.Errorf("its price could not be read: %s", why)
	}
	price, ok := in.Prices[sku.ID]
	if !ok {
		return mappedRate{}, fmt.Errorf("the Pricing API returned no price for this SKU")
	}
	exact, cur, basis, err := PerUnit(price, sku.Description)
	if err != nil {
		return mappedRate{}, err
	}
	rate, err := ToRational(exact, Scale)
	if err != nil {
		return mappedRate{}, err
	}
	return mappedRate{entry: e, sku: sku, rate: rate, exact: exact, cur: cur, basis: basis}, nil
}

var (
	tokenUnits     = map[string]bool{"token": true, "tokens": true, "{token}": true, "{tokens}": true}
	genericUnits   = map[string]bool{"count": true, "1": true, "{count}": true}
	characterUnits = map[string]bool{"char": true, "chars": true, "character": true, "characters": true, "{char}": true, "{character}": true, "{characters}": true}
)

// PerUnit returns the exact price of one token (currency units per token),
// its currency and whether it is the contract or the list price. The unit must
// be a token unit; a generic count unit is accepted only when the SKU text
// says tokens. Character prices are recognised and refused: the ledger counts
// tokens, and characters do not convert to tokens exactly.
func PerUnit(p SKUPrice, description string) (*big.Rat, string, string, error) {
	if p.ValueType != "" && p.ValueType != "rate" {
		return nil, "", "", fmt.Errorf("price value type %q is not a rate", p.ValueType)
	}
	unit := strings.ToLower(strings.TrimSpace(p.Unit))
	text := strings.ToLower(description + " " + p.UnitDesc)
	switch {
	case characterUnits[unit], genericUnits[unit] && strings.Contains(text, "character"):
		return nil, "", "", fmt.Errorf("priced per character; ledger meters count tokens, and characters do not convert exactly")
	case tokenUnits[unit]:
	case genericUnits[unit] && strings.Contains(text, "token"):
	case unit == "":
		return nil, "", "", fmt.Errorf("the price states no unit")
	default:
		return nil, "", "", fmt.Errorf("unit %q (%s) is not a token unit", p.Unit, p.UnitDesc)
	}
	qty, ok := new(big.Rat).SetString(p.UnitQuantity)
	if !ok || p.UnitQuantity == "" || qty.Sign() <= 0 || !qty.IsInt() {
		return nil, "", "", fmt.Errorf("unit quantity %q is not a positive whole number", p.UnitQuantity)
	}
	if len(p.Tiers) == 0 {
		return nil, "", "", fmt.Errorf("the price has no rate")
	}
	if len(p.Tiers) > 1 {
		return nil, "", "", fmt.Errorf("the price has %d usage tiers; tiered prices are not converted", len(p.Tiers))
	}
	t := p.Tiers[0]
	if start, ok := new(big.Rat).SetString(t.Start); !ok || start.Sign() != 0 {
		return nil, "", "", fmt.Errorf("the only tier starts at %q, not 0", t.Start)
	}
	m, basis := t.ContractPrice, "contract"
	if m == nil {
		m, basis = t.ListPrice, "list"
	}
	if m == nil {
		return nil, "", "", fmt.Errorf("the price states neither a contract nor a list price")
	}
	cur := m.CurrencyCode
	if cur == "" {
		cur = p.CurrencyCode
	}
	if p.CurrencyCode != "" && cur != p.CurrencyCode {
		return nil, "", "", fmt.Errorf("the tier currency %s differs from the price currency %s", cur, p.CurrencyCode)
	}
	if !usageledger.ValidCurrency(cur) {
		return nil, "", "", fmt.Errorf("currency %q is not a three-letter code", cur)
	}
	amount, err := MoneyRat(*m)
	if err != nil {
		return nil, "", "", err
	}
	return amount.Quo(amount, qty), cur, basis, nil
}

// MoneyRat is units + nanos/10^9 exactly. Units and nanos must not have
// opposite signs, and nanos must be within (-10^9, 10^9).
func MoneyRat(m Money) (*big.Rat, error) {
	units, ok := new(big.Int).SetString(m.Units, 10)
	if !ok {
		return nil, fmt.Errorf("money units %q are not an integer", m.Units)
	}
	if m.Nanos <= -1_000_000_000 || m.Nanos >= 1_000_000_000 || (units.Sign() > 0 && m.Nanos < 0) || (units.Sign() < 0 && m.Nanos > 0) {
		return nil, fmt.Errorf("money nanos %d are out of range", m.Nanos)
	}
	r := new(big.Rat).SetInt(units)
	r.Add(r, big.NewRat(m.Nanos, 1_000_000_000))
	if r.Sign() < 0 {
		return nil, fmt.Errorf("the price is negative")
	}
	return r, nil
}

// ToRational converts currency units per token into the ledger's stored form:
// Numerator fixed-point units at scale per Denominator tokens, reduced. It
// fails rather than round when the value does not fit.
func ToRational(perToken *big.Rat, scale uint8) (usageledger.Rational, error) {
	r := new(big.Rat).Mul(perToken, new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(scale)), nil)))
	if !r.Num().IsInt64() || !r.Denom().IsInt64() {
		return usageledger.Rational{}, fmt.Errorf("the price does not fit the stored form exactly")
	}
	return usageledger.Rational{Numerator: r.Num().Int64(), Denominator: r.Denom().Int64()}, nil
}

// perMtok renders currency units per million tokens exactly when the decimal
// terminates, else to 9 places with a "~".
func perMtok(perToken *big.Rat) string {
	r := new(big.Rat).Mul(perToken, big.NewRat(1_000_000, 1))
	for digits := 0; digits <= 18; digits++ {
		s := r.FloatString(digits)
		if back, ok := new(big.Rat).SetString(s); ok && back.Cmp(r) == 0 {
			return s
		}
	}
	return "~" + r.FloatString(9)
}

// crossCheck compares a planned price with the bundled catalogue's list price
// for the same provider and model, and warns on a large difference.
func crossCheck(pp PlannedPrice, c *pricecatalog.Catalog) []string {
	if c == nil {
		return nil
	}
	p := pp.Price
	var entry *pricecatalog.Entry
	for i := range c.Entries {
		e := c.Entries[i]
		if e.Model == p.ModelID && pricecatalog.LedgerProvider(e.Provider) == p.Provider {
			entry = &e
			break
		}
	}
	if entry == nil {
		return []string{fmt.Sprintf("%s: the bundled catalogue does not list %s/%s, so its rates were not cross-checked", p.ID, p.Provider, p.ModelID)}
	}
	if p.Currency != pricecatalog.Currency {
		return []string{fmt.Sprintf("%s: priced in %s; the catalogue is %s only, so its rates were not cross-checked", p.ID, p.Currency, pricecatalog.Currency)}
	}
	rates := entry.Rates
	if p.Batch != nil && *p.Batch {
		if entry.Batch == nil {
			return nil
		}
		rates = *entry.Batch
	}
	listed := map[string]string{
		usageledger.MeterInput: rates.Input, usageledger.MeterOutput: rates.Output,
		usageledger.MeterCacheRead: rates.CacheRead, usageledger.MeterCacheWrite: rates.CacheWrite,
		usageledger.CounterInputAudioTokens: rates.InputAudio, usageledger.CounterInputImageTokens: rates.InputImage,
		usageledger.CounterInputVideoTokens: rates.InputVideo, usageledger.CounterOutputAudioTokens: rates.OutputAudio,
		usageledger.CounterOutputImageTokens: rates.OutputImage,
	}
	var out []string
	for _, m := range pp.Meters {
		want, ok := new(big.Rat).SetString(listed[m.Meter])
		got, ok2 := new(big.Rat).SetString(strings.TrimPrefix(m.PerMtok, "~"))
		if !ok || !ok2 || listed[m.Meter] == "" {
			continue
		}
		if want.Sign() == 0 {
			if got.Sign() != 0 {
				out = append(out, fmt.Sprintf("%s %s: synced %s per 1M tokens, the catalogue lists 0", p.ID, m.Meter, m.PerMtok))
			}
			continue
		}
		diff := new(big.Rat).Sub(got, want)
		diff.Abs(diff)
		diff.Quo(diff, want)
		if diff.Cmp(big.NewRat(DisagreementPercent, 100)) > 0 {
			out = append(out, fmt.Sprintf("%s %s: synced %s per 1M tokens differs by more than %d%% from the catalogue list price %s (contract prices can differ; check the mapping)", p.ID, m.Meter, m.PerMtok, DisagreementPercent, listed[m.Meter]))
		}
	}
	return out
}
