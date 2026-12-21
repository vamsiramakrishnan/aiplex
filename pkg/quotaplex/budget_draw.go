package quotaplex

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/big"
	"math/bits"
	"sort"
	"time"
)

// Budget units a BudgetDraw may use.
const (
	DrawRequests = "requests"
	DrawTokens   = "tokens"
	DrawCost     = "cost"
)

// Metering bases for cost budget draws.
const (
	MeteringBasisNet   = "net"
	MeteringBasisGross = "gross"
)

// On-unknown-cost behaviours of a cost draw.
const (
	UnknownCostDeny         = "deny"
	UnknownCostAllowAndFlag = "allow_and_flag"
)

const (
	// MaxDrawsPerDemand bounds the budget draws on one Demand so up to 32
	// simultaneous 8-window budgets admit atomically alongside policy buckets
	// within MaxTransactionRecords (and Cloud Firestore's 500-write limit).
	MaxDrawsPerDemand   = 256
	maxDrawsPerDemand   = MaxDrawsPerDemand
	maxDrawThresholds   = 8
	maxCrossedThreshold = 8
)

// BudgetDraw is one tenant budget a request draws from. The host builds draws
// from verified facts (token groups, principal, actor, registered client,
// access point) and trusted configuration; a caller cannot supply or remove
// one. Draws travel in the Demand, so they are part of the attempt's replay
// identity, and they are resolved by the same transaction as every policy
// control: one admission decision.
//
// Limit is an integer quantity of the unit: requests, the sum of the token
// meters the binding maps, or, for cost, minor units at Scale of the policy's
// money meters in Currency. The counter is keyed by CounterID (or ID when
// CounterID is empty), the draw's shape (unit, currency, scale, period,
// partition) and the window, so editing the amount keeps the counter and
// editing the unit or window starts a new one.
type BudgetDraw struct {
	ID            string `json:"id"`
	CounterID     string `json:"counter_id,omitempty"`
	ScopeKey      string `json:"scope_key,omitempty"`
	Partition     string `json:"partition,omitempty"`
	WindowID      string `json:"window_id,omitempty"`
	Unit          string `json:"unit"`
	Currency      string `json:"currency,omitempty"`
	Scale         uint8  `json:"scale,omitempty"`
	Limit         int64  `json:"limit"`
	Period        Period `json:"period"`
	OnUnknownCost string `json:"on_unknown_cost,omitempty"`
	// RequirePositiveCost rejects zero-priced exposure on a mandatory spend cap.
	RequirePositiveCost bool   `json:"require_positive_cost,omitempty"`
	MeteringBasis       string `json:"metering_basis,omitempty"`
	Thresholds          []int  `json:"thresholds,omitempty"`
}

// EffectiveMeteringBasis returns the normalized metering basis for cost draws
// ("net" by default or "gross") and "" for non-cost draws.
func (d BudgetDraw) EffectiveMeteringBasis() string {
	if d.Unit != DrawCost {
		return ""
	}
	if d.MeteringBasis == MeteringBasisGross {
		return MeteringBasisGross
	}
	return MeteringBasisNet
}

// ThresholdCross records that consumption reached Percent of the limit.
type ThresholdCross struct {
	Percent  int       `json:"percent"`
	At       time.Time `json:"at"`
	Consumed int64     `json:"consumed"`
}

// DrawShape is the digest of the draw's structural fields.
func DrawShape(d BudgetDraw) string {
	partition := d.Partition
	if partition == "shared" {
		partition = ""
	}
	basis := d.MeteringBasis
	if basis == MeteringBasisNet {
		basis = ""
	}
	if basis != "" {
		return policyDigest(struct {
			Unit, Currency string
			Scale          uint8
			Period         Period
			Partition      string
			MeteringBasis  string
		}{d.Unit, d.Currency, d.Scale, d.Period, partition, basis})
	}
	if partition != "" {
		return policyDigest(struct {
			Unit, Currency string
			Scale          uint8
			Period         Period
			Partition      string
		}{d.Unit, d.Currency, d.Scale, d.Period, partition})
	}
	return policyDigest(struct {
		Unit, Currency string
		Scale          uint8
		Period         Period
	}{d.Unit, d.Currency, d.Scale, d.Period})
}

func drawLineage(policyID string, d BudgetDraw, shape string) string {
	id := d.CounterID
	if id == "" {
		id = d.ID
	}
	return policyLineage(policyID, "tenant-budget", id+"\x00"+shape)
}

func (d BudgetDraw) lineage(policyID string) string {
	return drawLineage(policyID, d, DrawShape(d))
}

func drawKeyWithLineage(lineage string, d BudgetDraw, w Window) string {
	var parts [6]string
	n := 0
	parts[n] = lineage
	n++
	parts[n] = "budget"
	n++
	if d.Period.Kind == "rolling" {
		parts[n] = "rolling"
		n++
	} else {
		parts[n] = w.Start.UTC().Format(time.RFC3339Nano)
		n++
		parts[n] = w.End.UTC().Format(time.RFC3339Nano)
		n++
	}
	if d.ScopeKey != "" || d.WindowID != "" {
		parts[n] = d.ScopeKey
		n++
		parts[n] = d.WindowID
		n++
	}
	return policyKey(parts[:n]...)
}

// DrawKey is the counter key of a draw in a resolved window under a policy.
func DrawKey(policyID string, d BudgetDraw, w Window) string {
	return drawKeyWithLineage(d.lineage(policyID), d, w)
}

// ValidateDraw checks one draw's shape without a policy.
func ValidateDraw(d BudgetDraw) error {
	if policyText(d.ID, false) != nil || policyText(d.CounterID, true) != nil || policyText(d.ScopeKey, true) != nil || policyText(d.WindowID, true) != nil || d.Limit < 0 {
		return fmt.Errorf("budget draw needs a bounded id and a nonnegative limit")
	}
	switch d.Partition {
	case "", "shared":
		if d.ScopeKey != "" {
			return fmt.Errorf("shared budget draw cannot set scope_key")
		}
	case "per_principal", "per_actor":
		if d.ScopeKey == "" {
			return fmt.Errorf("partitioned budget draw requires scope_key")
		}
	case PartitionPerPrincipalModel, PartitionPerPrincipalProject:
		if _, err := ParseCompoundBudgetScopeKey(d.Partition, d.ScopeKey); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unsupported budget draw partition %q", d.Partition)
	}
	if err := validateDrawUnit(d); err != nil {
		return err
	}
	if len(d.Thresholds) > maxDrawThresholds {
		return fmt.Errorf("at most %d thresholds", maxDrawThresholds)
	}
	seenThresholds := map[int]bool{}
	for _, t := range d.Thresholds {
		if t < 1 || t > 100 {
			return fmt.Errorf("thresholds are percentages from 1 to 100")
		}
		if seenThresholds[t] {
			return fmt.Errorf("duplicate threshold %d", t)
		}
		seenThresholds[t] = true
	}
	return d.Period.Validate()
}

func validateDrawUnit(d BudgetDraw) error {
	switch d.Unit {
	case DrawRequests, DrawTokens:
		if d.Currency != "" || d.Scale != 0 || d.OnUnknownCost != "" || d.MeteringBasis != "" || d.RequirePositiveCost {
			return fmt.Errorf("currency, on_unknown_cost and metering_basis apply only to cost draws")
		}
	case DrawCost:
		if !validDrawCurrency(d.Currency) || d.Scale > 18 {
			return fmt.Errorf("cost draw needs a three-letter currency and a scale up to 18")
		}
		if d.RequirePositiveCost && d.OnUnknownCost == UnknownCostAllowAndFlag {
			return fmt.Errorf("a positive cost reservation cannot allow unknown cost")
		}
		switch d.OnUnknownCost {
		case "", UnknownCostDeny, UnknownCostAllowAndFlag:
		default:
			return fmt.Errorf("on_unknown_cost must be deny or allow_and_flag")
		}
		switch d.MeteringBasis {
		case "", MeteringBasisNet, MeteringBasisGross:
		default:
			return fmt.Errorf("metering_basis must be net or gross")
		}
	default:
		return fmt.Errorf("budget draw unit must be requests, tokens or cost")
	}
	return nil
}

func validDrawCurrency(c string) bool {
	if len(c) != 3 {
		return false
	}
	for _, r := range c {
		if r < 'A' || r > 'Z' {
			return false
		}
	}
	return true
}

// drawsPriceTolerance reports whether every cost draw tolerates an unpriced
// request (allow_and_flag) and there is at least one; otherwise pricing
// failures deny. firstDeny is the first deny-mode cost draw, if any.
func drawsPriceTolerance(draws []BudgetDraw) (tolerant bool, firstDeny string) {
	cost := 0
	for _, d := range draws {
		if d.Unit != DrawCost {
			continue
		}
		cost++
		if d.OnUnknownCost != UnknownCostAllowAndFlag && firstDeny == "" {
			firstDeny = d.ID
		}
	}
	return cost > 0 && firstDeny == "", firstDeny
}

func validateDraws(draws []BudgetDraw) error {
	if len(draws) > maxDrawsPerDemand {
		return fmt.Errorf("a demand draws from at most %d budgets", maxDrawsPerDemand)
	}
	type drawIdentity struct {
		id, scopeKey, windowID string
	}
	seen := map[drawIdentity]bool{}
	seenCounter := map[drawIdentity]bool{}
	for _, d := range draws {
		ident := drawIdentity{id: d.ID, scopeKey: d.ScopeKey, windowID: d.WindowID}
		if seen[ident] {
			return fmt.Errorf("duplicate budget draw")
		}
		seen[ident] = true
		counterID := d.CounterID
		if counterID == "" {
			counterID = d.ID
		}
		counterIdent := drawIdentity{id: counterID, scopeKey: d.ScopeKey, windowID: d.WindowID}
		if seenCounter[counterIdent] {
			return fmt.Errorf("duplicate budget draw counter %q", counterID)
		}
		seenCounter[counterIdent] = true
		if err := ValidateDraw(d); err != nil {
			return err
		}
	}
	return nil
}

func budgetMeters(l BudgetLimit) []string {
	if l.UnknownCost {
		return nil
	}
	if len(l.MeterIDs) > 0 {
		return l.MeterIDs
	}
	if l.MeterID == "" {
		return nil
	}
	return []string{l.MeterID}
}

// crossThresholds appends thresholds consumption has newly reached. The list
// is bounded by the (bounded) threshold set of the draw.
func crossThresholds(state budgetRecord, limit BudgetLimit, now time.Time) []ThresholdCross {
	out := state.Crossed
	if len(limit.Thresholds) == 0 || limit.Limit <= 0 {
		return out
	}
	have := map[int]bool{}
	for _, c := range out {
		have[c.Percent] = true
	}
	for _, t := range limit.Thresholds {
		if have[t] || len(out) >= maxCrossedThreshold {
			continue
		}
		lhs := new(big.Int).Mul(big.NewInt(state.Consumed), big.NewInt(100))
		rhs := new(big.Int).Mul(big.NewInt(limit.Limit), big.NewInt(int64(t)))
		if lhs.Cmp(rhs) >= 0 {
			out = append(out, ThresholdCross{Percent: t, At: now.UTC(), Consumed: state.Consumed})
			have[t] = true
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Percent < out[j].Percent })
	return out
}

// drawMeters selects the policy meters a draw sums, among those the demand
// carries (raw bounds, plus priced money meters).
func drawMeters(d BudgetDraw, meters map[string]Meter, bounds Vector) []string {
	var ids []string
	for id := range bounds {
		m, ok := meters[id]
		if !ok {
			continue
		}
		switch d.Unit {
		case DrawRequests:
			if m.Unit == "requests" {
				ids = append(ids, id)
			}
		case DrawTokens:
			if m.Unit == "tokens" {
				ids = append(ids, id)
			}
		case DrawCost:
			if m.Unit == "money" && m.Currency == d.Currency && m.Scale == d.Scale {
				ids = append(ids, id)
			}
		}
	}
	sort.Strings(ids)
	return ids
}

// drawCostPriced reports whether the selected price book prices every billable
// bounded meter into the money meter, so the draw's cost is computable.
func drawCostPriced(selected *PriceBook, money string, bounds Vector, meters map[string]Meter) bool {
	if selected == nil {
		return false
	}
	covered := map[string]bool{}
	for _, price := range selected.Prices {
		if price.MoneyMeterID == money {
			covered[price.MeterID] = true
		}
	}
	if len(covered) == 0 {
		return false
	}
	for raw := range bounds {
		if meters[raw].Billable && !covered[raw] {
			return false
		}
	}
	return true
}

func drawDenied(code, message, budget string) error {
	return &ResolveError{Code: code, Message: message, BudgetID: budget}
}

func priceUsageGrossAndNet(usage Vector, prices []UnitPrice, meters map[string]Meter, discountNum, discountDen int64, groups map[string]string) (net, gross Vector, err error) {
	if discountDen == 0 && discountNum != 0 {
		return nil, nil, fmt.Errorf("discount multiplier denominator must be positive")
	}
	if discountDen < 0 || discountNum < 0 || discountNum > discountDen {
		return nil, nil, fmt.Errorf("discount multiplier must satisfy 0 <= num <= den and den > 0")
	}
	if len(prices) == 1 {
		if n, g, ok, err := tryPriceSingleFast(usage, prices[0], meters, discountNum, discountDen); ok {
			return n, g, err
		}
	}
	totals, err := priceUsageRats(usage, prices, meters, groups)
	if err != nil {
		return nil, nil, err
	}
	gross, err = roundMoney(totals, nil)
	if err != nil {
		return nil, nil, err
	}
	if discountDen == 0 {
		return gross, gross, nil
	}
	net, err = roundMoney(totals, new(big.Rat).SetFrac64(discountNum, discountDen))
	if err != nil {
		return nil, nil, err
	}
	return net, gross, nil
}

func tryPriceSingleFast(usage Vector, p UnitPrice, meters map[string]Meter, discountNum, discountDen int64) (net, gross Vector, handled bool, err error) {
	if err := ValidateVector(usage); err != nil {
		return nil, nil, true, err
	}
	raw, rawOK := meters[p.MeterID]
	money, moneyOK := meters[p.MoneyMeterID]
	if !rawOK || raw.Unit == "money" || !moneyOK || money.Unit != "money" || p.Numerator < 0 || p.Denominator <= 0 {
		return nil, nil, false, nil
	}
	for id, q := range usage {
		m, ok := meters[id]
		if !ok || m.Unit == "money" {
			return nil, nil, true, fmt.Errorf("raw usage contains unknown or monetary meter %q", id)
		}
		if q > 0 && m.Billable && id != p.MeterID {
			return nil, nil, true, fmt.Errorf("meter %s into %s: %w", id, p.MoneyMeterID, ErrUnknownPrice)
		}
	}
	q := uint64(usage[p.MeterID])
	hi, lo := bits.Mul64(q, uint64(p.Numerator))
	den := uint64(p.Denominator)
	gVal, ok := divCeil128ToInt64(hi, lo, den)
	if !ok {
		return nil, nil, false, nil
	}
	if discountDen == 0 {
		v := Vector{p.MoneyMeterID: gVal}
		return v, v, true, nil
	}
	if discountNum == 0 {
		return Vector{p.MoneyMeterID: 0}, Vector{p.MoneyMeterID: gVal}, true, nil
	}
	if hi != 0 {
		return nil, nil, false, nil
	}
	dHi, dLo := bits.Mul64(den, uint64(discountDen))
	nHi, nLo := bits.Mul64(lo, uint64(discountNum))
	if dHi != 0 {
		return nil, nil, false, nil
	}
	nVal, ok := divCeil128ToInt64(nHi, nLo, dLo)
	if !ok {
		return nil, nil, false, nil
	}
	return Vector{p.MoneyMeterID: nVal}, Vector{p.MoneyMeterID: gVal}, true, nil
}

func divCeil128ToInt64(hi, lo, den uint64) (int64, bool) {
	if den == 0 || hi >= den {
		return 0, false
	}
	quot, rem := bits.Div64(hi, lo, den)
	if rem > 0 {
		if quot >= math.MaxInt64 {
			return 0, false
		}
		quot++
	}
	if quot > math.MaxInt64 {
		return 0, false
	}
	return int64(quot), true
}

// resolveDraws turns the demand's budget draws into budget limits.
func (c *CompiledPolicy) resolveDraws(demand Demand, plan *Plan, selected *PriceBook, grossMoney Vector, now time.Time) error {
	for _, d := range demand.Budgets {
		if err := c.resolveSingleDraw(d, demand, plan, selected, grossMoney, now); err != nil {
			return err
		}
	}
	return nil
}

func (c *CompiledPolicy) resolveSingleDraw(d BudgetDraw, demand Demand, plan *Plan, selected *PriceBook, grossMoney Vector, now time.Time) error {
	policy := c.policy
	window, err := d.Period.Resolve(now)
	if err != nil {
		return drawDenied(ReasonPeriodInactive, err.Error(), d.ID)
	}
	shape := DrawShape(d)
	lineage := drawLineage(policy.ID, d, shape)
	var rollingPeriod *Period
	if d.Period.Kind == "rolling" {
		p := d.Period
		rollingPeriod = &p
	}
	limit := BudgetLimit{
		Key:           drawKeyWithLineage(lineage, d, window),
		LineageKey:    lineage,
		Shape:         shape,
		RuleID:        "budget:" + d.ID,
		Window:        window,
		Period:        rollingPeriod,
		Limit:         d.Limit,
		BudgetID:      d.ID,
		WindowID:      d.WindowID,
		MeteringBasis: d.MeteringBasis,
		Thresholds:    append([]int(nil), d.Thresholds...),
	}
	ids := drawMeters(d, policy.Meters, plan.Bounds)
	if d.Unit == DrawCost {
		identity := c.moneyMeterIdentity(d.Currency, d.Scale)
		if identity == "" {
			return drawDenied(ReasonUnsupportedMeter, "the quota policy has no money meter for this currency and scale", d.ID)
		}
		limit.MeterID = identity
		if !allCostMetersPriced(selected, ids, demand.Bounds, policy.Meters) {
			if d.OnUnknownCost == UnknownCostAllowAndFlag {
				limit.UnknownCost = true
				plan.Budgets = append(plan.Budgets, limit)
				return nil
			}
			return drawDenied(ReasonBudgetCostUnknown, "the request cannot be priced under a cost budget", d.ID)
		}
	}
	if len(ids) == 0 {
		return drawDenied(ReasonUnsupportedMeter, "the budget's unit has no bounded meter on this operation", d.ID)
	}
	sourceBounds := plan.Bounds
	if d.Unit == DrawCost && d.EffectiveMeteringBasis() == MeteringBasisGross && grossMoney != nil {
		sourceBounds = grossMoney
	}
	var demandSum int64
	counted := make(map[string]bool)
	for _, id := range ids {
		// A token draw holds each shared ceiling once. Preserve all IDs so
		// settlement still charges every actual subset.
		if group, shared := demand.TokenBoundGroups[id]; shared {
			if counted[group] {
				continue
			}
			counted[group] = true
		}
		if demandSum, err = checkedAdd(demandSum, sourceBounds[id]); err != nil {
			return drawDenied(ReasonQuantityOverflow, "budget exposure overflows", d.ID)
		}
	}
	if d.RequirePositiveCost && demandSum <= 0 {
		return drawDenied(ReasonBudgetCostUnknown, "a positive cost reservation is required", d.ID)
	}
	if d.Unit == DrawRequests && demandSum == 0 {
		return drawDenied(ReasonUnsupportedMeter, "requests require a positive attempt bound", d.ID)
	}
	if limit.MeterID == "" {
		limit.MeterID = ids[0]
	}
	limit.MeterIDs, limit.Demand = ids, demandSum
	plan.Budgets = append(plan.Budgets, limit)
	return nil
}

func (c *CompiledPolicy) moneyMeterIdentity(currency string, scale uint8) string {
	if c.moneyIdentity != nil {
		return c.moneyIdentity[currencyScaleKey{currency: currency, scale: scale}]
	}
	identity := ""
	for id, m := range c.policy.Meters {
		if m.Unit == "money" && m.Currency == currency && m.Scale == scale && (identity == "" || id < identity) {
			identity = id
		}
	}
	return identity
}

func allCostMetersPriced(selected *PriceBook, ids []string, rawBounds Vector, meters map[string]Meter) bool {
	if len(ids) == 0 {
		return false
	}
	for _, money := range ids {
		if !drawCostPriced(selected, money, rawBounds, meters) {
			return false
		}
	}
	return true
}

// DrawBalance is the committed state of a draw's counter in the window that
// contains at. A counter that no request has touched reads as zero.
type DrawBalance struct {
	Key         string           `json:"key"`
	Window      Window           `json:"window"`
	Limit       int64            `json:"limit"`
	Held        int64            `json:"held"`
	Consumed    int64            `json:"consumed"`
	Available   int64            `json:"available"`
	UnknownCost int64            `json:"unknown_cost"`
	Crossed     []ThresholdCross `json:"crossed,omitempty"`
}

// DrawBalance reads one draw's counter without mutating anything.
func (e *Engine) DrawBalance(ctx context.Context, tenant string, d BudgetDraw, at time.Time) (DrawBalance, error) {
	if err := e.checkTenant(tenant); err != nil {
		return DrawBalance{}, err
	}
	if err := ValidateDraw(d); err != nil {
		return DrawBalance{}, err
	}
	window, err := d.Period.Resolve(at)
	if err != nil {
		return DrawBalance{}, err
	}
	key := DrawKey(e.policy.policy.ID, d, window)
	var record budgetRecord
	err = e.store.View(ctx, tenant, func(tx Tx) error {
		record = budgetRecord{}
		err := tx.Get(budgetKind, key, &record)
		if err != nil && !isNotFound(err) {
			return err
		}
		return nil
	})
	if err != nil {
		return DrawBalance{}, err
	}
	if d.Period.Kind == "rolling" && record.Key != "" {
		p := d.Period
		limit := BudgetLimit{Key: key, Window: window, Period: &p, Limit: d.Limit, BudgetID: d.ID, Thresholds: d.Thresholds}
		if err := pruneRolling(&record, limit, at.UTC()); err != nil {
			return DrawBalance{}, err
		}
	}
	available, err := budgetAvailable(record, d.Limit)
	if err != nil {
		return DrawBalance{}, err
	}
	out := DrawBalance{Key: key, Window: window, Limit: d.Limit, Held: record.Held, Consumed: record.Consumed, Available: available, UnknownCost: record.UnknownCost, Crossed: record.Crossed}
	return out, nil
}

// DrawBalances reads multiple draw counters in one read-only transaction with
// key prefetching, preserving the order of draws.
func (e *Engine) DrawBalances(ctx context.Context, tenant string, draws []BudgetDraw, at time.Time) ([]DrawBalance, error) {
	if err := e.checkTenant(tenant); err != nil {
		return nil, err
	}
	if len(draws) == 0 {
		return nil, nil
	}
	windows := make([]Window, len(draws))
	keys := make([]string, len(draws))
	prefetch := make([]Key, 0, len(draws))
	seen := make(map[string]struct{}, len(draws))
	for i, d := range draws {
		if err := ValidateDraw(d); err != nil {
			return nil, err
		}
		w, err := d.Period.Resolve(at)
		if err != nil {
			return nil, err
		}
		k := DrawKey(e.policy.policy.ID, d, w)
		windows[i], keys[i] = w, k
		if _, dup := seen[k]; !dup {
			seen[k] = struct{}{}
			prefetch = append(prefetch, Key{Kind: budgetKind, ID: k})
		}
	}
	records := make([]budgetRecord, len(draws))
	err := e.store.View(ctx, tenant, func(tx Tx) error {
		if err := tx.Prefetch(prefetch); err != nil {
			return err
		}
		for i, k := range keys {
			var rec budgetRecord
			if err := tx.Get(budgetKind, k, &rec); err != nil && !isNotFound(err) {
				return err
			}
			records[i] = rec
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]DrawBalance, len(draws))
	for i, d := range draws {
		rec := records[i]
		if d.Period.Kind == "rolling" && rec.Key != "" {
			p := d.Period
			limit := BudgetLimit{Key: keys[i], Window: windows[i], Period: &p, Limit: d.Limit, BudgetID: d.ID, Thresholds: d.Thresholds}
			if err := pruneRolling(&rec, limit, at.UTC()); err != nil {
				return nil, err
			}
		}
		available, err := budgetAvailable(rec, d.Limit)
		if err != nil {
			return nil, err
		}
		out[i] = DrawBalance{Key: keys[i], Window: windows[i], Limit: d.Limit, Held: rec.Held, Consumed: rec.Consumed, Available: available, UnknownCost: rec.UnknownCost, Crossed: rec.Crossed}
	}
	return out, nil
}

// GetAttempts reads multiple attempts in a single read-only transaction with
// key prefetching, returning found attempts keyed by ID.
func (e *Engine) GetAttempts(ctx context.Context, tenant string, ids []string) (map[string]AttemptInfo, error) {
	if err := e.checkTenant(tenant); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, nil
	}
	keys := make([]Key, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		keys = append(keys, Key{Kind: attemptKind, ID: id})
	}
	if len(keys) == 0 {
		return nil, nil
	}
	out := make(map[string]AttemptInfo, len(keys))
	err := e.store.View(ctx, tenant, func(tx Tx) error {
		if err := tx.Prefetch(keys); err != nil {
			return err
		}
		for _, k := range keys {
			var record attemptRecord
			if err := tx.Get(attemptKind, k.ID, &record); err != nil {
				if isNotFound(err) {
					continue
				}
				return err
			}
			out[k.ID] = AttemptInfo{
				Demand:                record.Demand,
				Plan:                  record.Plan,
				Decision:              record.Decision,
				AdmittedAt:            record.AdmittedAt,
				Claim:                 record.DispatchClaim,
				DispatchAt:            record.DispatchAt,
				UnknownAt:             record.UnknownAt,
				UnknownReason:         record.UnknownReason,
				ObservedUsage:         CloneVector(record.ObservedUsage),
				Unpriced:              record.Unpriced,
				Actual:                record.Actual,
				GrossActual:           CloneVector(record.GrossActual),
				ProviderResource:      record.ProviderResource,
				ConcurrencyReferences: record.ConcurrencyReferences,
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// PolicyID is the identity of the engine's compiled policy.
func (e *Engine) PolicyID() string { return e.policy.policy.ID }

// PolicyMeters returns a copy of the compiled policy's meters.
func (e *Engine) PolicyMeters() map[string]Meter { return maps.Clone(e.policy.policy.Meters) }

func isNotFound(err error) bool { return errors.Is(err, ErrNotFound) }
