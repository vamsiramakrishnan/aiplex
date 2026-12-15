package api

import (
	"fmt"
	"math"
	"math/big"
	"slices"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// BAICNativeTariff binds an exact native experience to a local price selector.
// ModelVersion is not a claim about the upstream model. Operators must verify
// the bounds externally, including a full input bound when cache use is unknown.
type BAICNativeTariff struct {
	Model        string           `json:"model"`
	ModelVersion string           `json:"model_version"`
	Bounds       quotaplex.Vector `json:"bounds"`
}

func (p BAICSpendPolicy) clone() BAICSpendPolicy {
	p.NativeTariffs = slices.Clone(p.NativeTariffs)
	for i, tariff := range p.NativeTariffs {
		p.NativeTariffs[i].Bounds = quotaplex.CloneVector(tariff.Bounds)
	}
	return p
}

func (p BAICSpendPolicy) nativeTariff(model string) (BAICNativeTariff, bool) {
	for _, tariff := range p.NativeTariffs {
		if tariff.Model == model {
			tariff.Bounds = quotaplex.CloneVector(tariff.Bounds)
			return tariff, true
		}
	}
	return BAICNativeTariff{}, false
}

func (p BAICSpendPolicy) validateNativeTariffs(policy quotaplex.Policy) error {
	if len(p.NativeTariffs) == 0 {
		return nil
	}
	requests, ok, _ := meterOfUnit(policy.Meters, "requests", "requests")
	if !ok {
		return fmt.Errorf("business_ai_code native_tariffs requires an unambiguous requests meter")
	}
	if _, found, err := moneyScale(policy.Meters, "USD"); !found || err != nil {
		return fmt.Errorf("business_ai_code native_tariffs requires USD money meters with a single scale")
	}
	seen := map[string]bool{}
	for i, tariff := range p.NativeTariffs {
		if !quotaText(tariff.Model, true) || !quotaText(tariff.ModelVersion, true) ||
			strings.ContainsAny(tariff.Model, "* ") || strings.ContainsAny(tariff.ModelVersion, "* ") || seen[tariff.Model] {
			return fmt.Errorf("business_ai_code native_tariffs[%d] requires a unique exact model and exact model_version", i)
		}
		seen[tariff.Model] = true
		if err := tariff.validate(policy, requests); err != nil {
			return fmt.Errorf("business_ai_code native_tariffs[%d]: %w", i, err)
		}
	}
	return nil
}

func (t BAICNativeTariff) validate(policy quotaplex.Policy, requests string) error {
	counters := quotaProfileCounters(quotaProfileGemini)
	if len(t.Bounds) != len(counters) {
		return fmt.Errorf("bounds must specify exactly %s", strings.Join(counters, ", "))
	}
	var total int64
	for _, id := range counters {
		meter := policy.Meters[id]
		if meter.Unit != "tokens" || !meter.Billable || t.Bounds[id] <= 0 || t.Bounds[id] > math.MaxInt64-total {
			return fmt.Errorf("%s requires a billable token meter and a positive bound within the total token range", id)
		}
		total += t.Bounds[id]
	}
	if t.Bounds["uncached_input_tokens"] < t.Bounds["cached_tokens"] {
		return fmt.Errorf("uncached_input_tokens must cover the full input including cached_tokens")
	}
	usage := quotaplex.CloneVector(t.Bounds)
	usage[requests] = 1
	found := false
	for _, book := range policy.PriceBooks {
		if !t.matchesNativeBook(book.Match) {
			continue
		}
		if book.Match.Provider == "" || book.Match.ModelVersion == "" {
			return fmt.Errorf("price book %q must select the exact provider and model_version", book.ID)
		}
		if err := validateNativePrices(policy.Meters, usage, requests, book.Prices); err != nil {
			return fmt.Errorf("price book %q: %w", book.ID, err)
		}
		found = true
	}
	if !found {
		return fmt.Errorf("no Business AI Code generation price book for model_version %q", t.ModelVersion)
	}
	return nil
}

// Check every book that could apply. Admission still requires exactly one
// match against the real access point, caller, client, resource and operation.
func (t BAICNativeTariff) matchesNativeBook(m quotaplex.Match) bool {
	target := quotaplex.Target{
		Plane: usageledger.PlaneLLM, Provider: modelapi.ProviderBusinessAICode,
		ModelVersion: t.ModelVersion, ResourceID: m.ResourceID, AccessPointID: m.AccessPointID,
		CallerKind: m.CallerKind, ClientID: m.ClientID,
	}
	if target.AccessPointID != "" {
		target.ResourceID = target.AccessPointID
	}
	for _, operation := range []string{modelapi.BusinessAICodeGenerateOperation, modelapi.BusinessAICodeStreamGenerateOperation} {
		target.Operation = operation
		if quotaplex.MatchesTarget(m, target) {
			return true
		}
	}
	return false
}

func validateNativePrices(meters map[string]quotaplex.Meter, usage quotaplex.Vector, requests string, prices []quotaplex.UnitPrice) error {
	// PriceUsage checks complete coverage of all billable meters, including
	// requests when billable, and overflow at maximum exposure.
	cost, err := quotaplex.PriceUsage(usage, prices, meters)
	if err != nil {
		return err
	}
	if len(cost) != 1 {
		return fmt.Errorf("expected one USD money meter")
	}
	var full, cached big.Rat
	for _, price := range prices {
		if meters[price.MoneyMeterID].Currency != "USD" || usage[price.MeterID] == 0 {
			return fmt.Errorf("expected a USD price for a bounded meter, got %q", price.MeterID)
		}
		if price.MeterID == requests {
			if price.Numerator != 0 {
				return fmt.Errorf("native token tariffs cannot add a request charge")
			}
			continue
		}
		if price.Numerator == 0 {
			return fmt.Errorf("%s requires a positive USD token price", price.MeterID)
		}
		switch price.MeterID {
		case "uncached_input_tokens":
			full.SetFrac64(price.Numerator, price.Denominator)
		case "cached_tokens":
			cached.SetFrac64(price.Numerator, price.Denominator)
		}
	}
	if full.Cmp(&cached) < 0 {
		return fmt.Errorf("uncached_input_tokens price must cover the cached_tokens price")
	}
	return nil
}
