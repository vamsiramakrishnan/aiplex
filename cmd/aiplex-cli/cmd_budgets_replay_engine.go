package main

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

const budgetReplayMoneyScale = 6

type budgetReplayPolicy struct {
	tree       *budgets.Tree
	usesGroups bool
}

type budgetReplaySample struct {
	record usageledger.Record
	draws  [2][]quotaplex.BudgetDraw
	gross  int64
	tie    [2]bool
}

type budgetReplayEvent struct {
	at     time.Time
	sample int
	finish bool
}

func newBudgetReplayPolicy(specs []budgets.Budget) (*budgetReplayPolicy, error) {
	policy := &budgetReplayPolicy{}
	for _, b := range specs {
		if err := b.Validate(); err != nil {
			return nil, fmt.Errorf("budget %q: %w", b.ID, err)
		}
		if b.EffectiveUnit() != budgets.UnitRequests &&
			(b.EffectiveUnit() != budgets.UnitCost || b.EffectiveCurrency() != "USD" || b.MeteringBasis != budgets.MeteringBasisGross) {
			return nil, fmt.Errorf("budget %q: replay supports only request budgets and USD cost budgets with metering_basis gross", b.ID)
		}
		switch b.EffectivePartition() {
		case budgets.PartitionShared, budgets.PartitionPerPrincipal, quotaplex.PartitionPerPrincipalModel:
		default:
			return nil, fmt.Errorf("budget %q: replay does not support partition %q", b.ID, b.EffectivePartition())
		}
		if len(b.Members.Agents)+len(b.Members.ClientRegistrations)+len(b.Members.Projects) > 0 {
			return nil, fmt.Errorf("budget %q: replay does not support agent, client registration or project selectors", b.ID)
		}
		if b.IncludeAgentCalls || b.IncludeSkillCalls || b.IncludeToolCalls {
			return nil, fmt.Errorf("budget %q: replay supports model costs only", b.ID)
		}
		// Check that every amount fits the replay meters, even in unmatched budgets.
		for _, w := range b.EffectiveWindows() {
			scale := uint8(0)
			if w.Limit.Unit == budgets.UnitCost {
				scale = budgetReplayMoneyScale
			}
			if _, err := budgets.ParseAmount(w.Limit.Amount, scale); err != nil {
				return nil, fmt.Errorf("budget %q: %w", b.ID, err)
			}
		}
		policy.usesGroups = policy.usesGroups || len(b.Members.Groups) > 0
	}
	tree, err := budgets.NewTree(specs)
	if err != nil {
		return nil, err
	}
	policy.tree = tree
	return policy, nil
}

func budgetReplayFacts(record usageledger.Record, requireGroups bool) (budgets.Facts, string) {
	switch {
	case record.Source != usageledger.SourceManaged:
		return budgets.Facts{}, "non_managed_source"
	case record.Plane != usageledger.PlaneLLM:
		return budgets.Facts{}, "non_model_exchange"
	case record.Batch || record.Session || len(record.Attempts) > 1 || record.Requests != 1 || record.ActorID != "" ||
		record.DelegationRunID != "" || record.ParentRequestID != "":
		return budgets.Facts{}, "unsupported_exchange"
	case record.Cost.Basis == usageledger.BasisCached || (record.Cache != nil && record.Cache.Status == usageledger.CacheHit):
		return budgets.Facts{}, "response_cache_hit"
	case record.Status != usageledger.StatusOK || record.NotSent || record.UsageBound != "" ||
		record.ProviderStatus < 200 || record.ProviderStatus >= 300 || record.QuotaAttemptID == "":
		return budgets.Facts{}, "successful_dispatch_unconfirmed"
	case record.PrincipalID == "" || record.Provider == "" || record.ResourceID == "" || record.ModelID == "" || record.Operation == "":
		return budgets.Facts{}, "missing_budget_facts"
	case requireGroups && record.CallerGroups == nil:
		return budgets.Facts{}, "unknown_group_membership"
	}
	facts := budgets.Facts{
		PrincipalID: record.PrincipalID, AccessPointID: record.AccessPointID, Provider: record.Provider,
		SurfaceID: record.ResourceID, Model: record.ModelID,
		CanonicalModel: record.ModelID, ModelProvider: record.Provider,
	}
	if requireGroups {
		for _, group := range record.CallerGroups {
			if !sharing.IsSourceQualifiedGroup(group) {
				return budgets.Facts{}, "unknown_group_membership"
			}
			source, id, _ := strings.Cut(group, ":")
			facts.Groups = append(facts.Groups, quotaplex.GroupRef{Source: source, ID: id})
		}
	}
	return facts, ""
}

func replayBudgets(ctx context.Context, records []usageledger.Record, candidate, baseline *budgetReplayPolicy) (budgetReplayReport, error) {
	report := budgetReplayReport{
		Input: len(records), Excluded: make(map[string]int),
		Limitations: []string{
			"Replay starts with empty counters. The snapshot can omit usage, earlier balances and open holds.",
			"Ledger timestamps approximate admission and settlement. Observed gross USD replaces admission cost bounds.",
			"Other quota controls, adjustments, provider savings and changes in traffic are outside the simulation.",
		},
	}
	policies := [2]*budgetReplayPolicy{candidate, baseline}
	requireGroups := candidate.usesGroups || (baseline != nil && baseline.usesGroups)
	samples, events, err := collectBudgetReplaySamples(ctx, records, policies, requireGroups, &report)
	if err != nil {
		return report, err
	}
	report.Replayed = len(samples)
	slices.SortFunc(events, func(a, b budgetReplayEvent) int {
		if order := a.at.Compare(b.at); order != 0 {
			return order
		}
		if order := cmp.Compare(samples[a.sample].record.ID, samples[b.sample].record.ID); order != 0 {
			return order
		}
		if a.finish == b.finish {
			return 0
		}
		if a.finish {
			return 1
		}
		return -1
	})
	candidateResult, candidateDenied, err := runBudgetReplay(ctx, report.TenantID, samples, events, 0)
	if err != nil {
		return report, fmt.Errorf("candidate: %w", err)
	}
	report.Candidate = candidateResult
	if baseline != nil {
		result, baselineDenied, err := runBudgetReplay(ctx, report.TenantID, samples, events, 1)
		if err != nil {
			return report, fmt.Errorf("baseline: %w", err)
		}
		newlyAllowed, newlyRefused := 0, 0
		for i, denied := range candidateDenied {
			switch {
			case denied && !baselineDenied[i]:
				newlyRefused++
			case !denied && baselineDenied[i]:
				newlyAllowed++
			}
		}
		report.Baseline, report.NewlyAllowed, report.NewlyRefused = &result, &newlyAllowed, &newlyRefused
	}
	return report, nil
}

func collectBudgetReplaySamples(ctx context.Context, records []usageledger.Record, policies [2]*budgetReplayPolicy, requireGroups bool, report *budgetReplayReport) ([]budgetReplaySample, []budgetReplayEvent, error) {
	var samples []budgetReplaySample
	var events []budgetReplayEvent
	ids, attempts := make(map[string]bool), make(map[string]bool)
	for i, record := range records {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if record.ID == "" || record.TenantID == "" || record.StartedAt.IsZero() || record.FinishedAt.Before(record.StartedAt) {
			return nil, nil, fmt.Errorf("ledger record %d has missing identity or invalid timestamps", i+1)
		}
		if report.TenantID == "" {
			report.TenantID = record.TenantID
		}
		if record.TenantID != report.TenantID || ids[record.ID] {
			return nil, nil, fmt.Errorf("ledger snapshot must contain one tenant and unique record IDs")
		}
		ids[record.ID] = true
		facts, excluded := budgetReplayFacts(record, requireGroups)
		if excluded != "" {
			report.Excluded[excluded]++
			continue
		}
		if attempts[record.QuotaAttemptID] {
			return nil, nil, fmt.Errorf("ledger snapshot contains duplicate quota attempt IDs")
		}
		attempts[record.QuotaAttemptID] = true
		sample, excluded, err := planBudgetReplaySample(record, facts, policies)
		if err != nil {
			return nil, nil, fmt.Errorf("ledger record %q: %w", record.ID, err)
		}
		if excluded != "" {
			report.Excluded[excluded]++
			continue
		}
		at := record.StartedAt.UTC()
		if report.FirstStart == nil || at.Before(*report.FirstStart) {
			report.FirstStart = &at
		}
		if report.LastStart == nil || at.After(*report.LastStart) {
			report.LastStart = &at
		}
		events = append(events, budgetReplayEvent{at: at, sample: len(samples)}, budgetReplayEvent{at: record.FinishedAt.UTC(), sample: len(samples), finish: true})
		samples = append(samples, sample)
	}
	return samples, events, nil
}

func planBudgetReplaySample(record usageledger.Record, facts budgets.Facts, policies [2]*budgetReplayPolicy) (budgetReplaySample, string, error) {
	sample := budgetReplaySample{record: record}
	needsCost := false
	for i, policy := range policies {
		if policy == nil {
			continue
		}
		matches, _, err := policy.tree.ResolveStrictForPlane(facts, budgets.PlaneModels, false)
		if err != nil {
			sample.tie[i] = true
			continue
		}
		for _, match := range matches {
			scope, err := budgetReplayScope(match.Budget, facts)
			if err != nil {
				return sample, "", err
			}
			draws, err := match.Budget.Draws(budgetReplayMoneyScale, scope)
			if err != nil {
				return sample, "", err
			}
			sample.draws[i] = append(sample.draws[i], draws...)
			needsCost = needsCost || match.Budget.EffectiveUnit() == budgets.UnitCost
		}
	}
	if needsCost {
		if record.Cost.Basis != usageledger.BasisSettled || record.Cost.Currency != "USD" || record.Cost.Validate() != nil || record.GrossCostUSD == "" {
			return sample, "unknown_settled_gross_usd", nil
		}
		whole, frac, found := strings.Cut(record.GrossCostUSD, ".")
		// Exports can preserve more than six fractional places even when
		// the amount is exactly representable at microdollar precision.
		if found {
			if frac == "" {
				return sample, "unsupported_gross_usd_precision_or_amount", nil
			}
			frac = strings.TrimRight(frac, "0")
			if frac != "" {
				whole += "." + frac
			}
		}
		gross, err := budgets.ParseAmount(whole, budgetReplayMoneyScale)
		if err != nil {
			return sample, "unsupported_gross_usd_precision_or_amount", nil
		}
		sample.gross = gross
	}
	return sample, "", nil
}

func budgetReplayScope(b budgets.Budget, facts budgets.Facts) (string, error) {
	switch b.EffectivePartition() {
	case quotaplex.PartitionPerPrincipalModel:
		return quotaplex.CompoundBudgetScopeKey(quotaplex.PartitionPerPrincipalModel, facts.PrincipalID, facts.ModelProvider, facts.CanonicalModel)
	case budgets.PartitionPerPrincipal:
		if strings.HasPrefix(facts.PrincipalID, "principal:") {
			return facts.PrincipalID, nil
		}
		return "principal:" + facts.PrincipalID, nil
	default:
		return "", nil
	}
}

func runBudgetReplay(ctx context.Context, tenant string, samples []budgetReplaySample, events []budgetReplayEvent, scenario int) (budgetReplayScenario, []bool, error) {
	result := budgetReplayScenario{Refusals: []budgetReplayRefusal{}}
	if len(events) == 0 {
		return result, nil, nil
	}
	refusals := make(map[budgetReplayRefusal]int)
	denied := make([]bool, len(samples))
	claims := make([]quotaplex.DispatchClaim, len(samples))
	first := events[0].at
	now := first
	engine, err := newBudgetReplayEngine(ctx, tenant, first, func() time.Time { return now })
	if err != nil {
		return result, nil, err
	}
	for _, event := range events {
		now = event.at
		sample := samples[event.sample]
		claim := &claims[event.sample]
		if event.finish {
			if claim.AttemptID == "" {
				continue
			}
			_, err := engine.Settle(ctx, quotaplex.Settlement{
				TenantID: tenant, AttemptID: claim.AttemptID, EventID: claim.AttemptID, Claim: *claim, Usage: sample.bounds(),
			})
			if err != nil {
				return result, nil, fmt.Errorf("settle ledger record %q: %w", sample.record.ID, err)
			}
			continue
		}
		var refusal budgetReplayRefusal
		switch {
		case sample.tie[scenario]:
			refusal.Reason = "budget_ambiguous"
		case len(sample.draws[scenario]) == 0:
			result.Unmatched++
		default:
			decision, err := engine.Admit(ctx, sample.demand(scenario))
			if err != nil {
				return result, nil, fmt.Errorf("admit ledger record %q: %w", sample.record.ID, err)
			}
			if decision.Allowed {
				*claim, err = engine.ClaimDispatch(ctx, tenant, decision.AttemptID)
				if err != nil {
					return result, nil, fmt.Errorf("dispatch ledger record %q: %w", sample.record.ID, err)
				}
			} else {
				switch decision.Reason {
				case quotaplex.ReasonBudgetExhausted, quotaplex.ReasonPeriodInactive:
					refusal = budgetReplayRefusal{Budget: decision.BudgetID, Reason: decision.Reason}
				default:
					return result, nil, fmt.Errorf("replay of ledger record %q failed: %s", sample.record.ID, decision.Reason)
				}
			}
		}
		if refusal.Reason != "" {
			result.Refused++
			refusals[refusal]++
			denied[event.sample] = true
		} else {
			result.Allowed++
		}
	}
	for refusal, count := range refusals {
		refusal.Count = count
		result.Refusals = append(result.Refusals, refusal)
	}
	slices.SortFunc(result.Refusals, func(a, b budgetReplayRefusal) int {
		if order := cmp.Compare(a.Reason, b.Reason); order != 0 {
			return order
		}
		return cmp.Compare(a.Budget, b.Budget)
	})
	return result, denied, nil
}

func newBudgetReplayEngine(ctx context.Context, tenant string, first time.Time, clock func() time.Time) (*quotaplex.Engine, error) {
	policy, err := quotaplex.Compile(quotaplex.Policy{
		Version: quotaplex.Version, TenantID: tenant, ID: "budget-replay", Revision: 1, EffectiveAt: first,
		Meters: map[string]quotaplex.Meter{
			"requests": {ID: "requests", Unit: "requests"},
			// The synthetic raw meter uses a zero-capable unit. The price
			// book copies its quantity to the money meter in microdollars.
			"observed-gross": {ID: "observed-gross", Unit: "bytes", Billable: true},
			"usd":            {ID: "usd", Unit: "money", Currency: "USD", Scale: budgetReplayMoneyScale},
		},
		PriceBooks: []quotaplex.PriceBook{{ID: "observed-gross", Revision: 1, Prices: []quotaplex.UnitPrice{
			{MeterID: "observed-gross", MoneyMeterID: "usd", Numerator: 1, Denominator: 1},
		}}},
		Accounts: []quotaplex.Account{{ID: "replay", TenantWide: true}},
		// Compile requires a configured policy control. Each simulated record
		// consumes one unit and the input cap is far below this synthetic limit.
		Concurrency: []quotaplex.ConcurrencyRule{{ID: "replay", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: usageAllRecordsCap}},
	})
	if err != nil {
		return nil, err
	}
	engine, err := quotaplex.NewEngine(policy, quotaplex.NewMemoryStore(), clock)
	if err != nil {
		return nil, err
	}
	if err := engine.Activate(ctx, ""); err != nil {
		return nil, err
	}
	return engine, nil
}

func (s budgetReplaySample) bounds() quotaplex.Vector {
	return quotaplex.Vector{"requests": 1, "observed-gross": s.gross}
}

func (s budgetReplaySample) demand(scenario int) quotaplex.Demand {
	r := s.record
	ref := contracts.SnapshotRef{ID: "replay", Version: "1"}
	digest := strings.Repeat("0", 64)
	return quotaplex.Demand{
		Version: quotaplex.Version,
		Context: contracts.RequestContext{
			Version: contracts.Version, TenantID: r.TenantID, RequestID: r.ID,
			PrincipalID: r.PrincipalID, ResourceID: r.ResourceID, MembershipSnapshotRef: &ref,
		},
		Principal: quotaplex.Subject{
			ID: r.PrincipalID, Kind: "human",
			Membership: quotaplex.Membership{
				Ref: ref, TenantID: r.TenantID, SubjectID: r.PrincipalID,
				IssuedAt: r.StartedAt, ExpiresAt: r.StartedAt.Add(time.Minute),
			},
		},
		LogicalOperationID: r.ID, AttemptID: r.QuotaAttemptID, PayloadDigest: digest,
		Target: quotaplex.Target{
			Plane: r.Plane, Provider: r.Provider, ResourceID: r.ResourceID, Operation: r.Operation, ConfigurationDigest: digest,
		},
		Bounds: s.bounds(), Budgets: s.draws[scenario],
	}
}
