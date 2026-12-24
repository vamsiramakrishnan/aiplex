package api

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/elevation"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

type sinkFunc func(alerts.Event) bool

func (f sinkFunc) Enqueue(ev alerts.Event) bool { return f(ev) }

// TestEmittersMatchTheRegistry calls every emitter and compares what it sends
// with the registry that the API, the CLI, the Console and the guide show.
func TestEmittersMatchTheRegistry(t *testing.T) {
	registry := map[string]alerts.EventType{}
	for _, e := range alerts.EventCatalog().EventTypes {
		registry[e.Type] = e
	}
	seen := map[string]map[string]bool{} // type -> severities and detail keys seen
	record := func(ev alerts.Event) bool {
		e, ok := registry[ev.Type]
		if !ok {
			t.Errorf("%q is not registered", ev.Type)
			return false
		}
		if err := ev.ValidateContentFree(); err != nil {
			t.Errorf("%s: %v", ev.Type, err)
		}
		if seen[ev.Type] == nil {
			seen[ev.Type] = map[string]bool{}
		}
		seen[ev.Type][ev.Severity] = true
		if !slices.Contains(e.Severities, ev.Severity) {
			t.Errorf("%s is sent as %s, the registry lists %v", ev.Type, ev.Severity, e.Severities)
		}
		for k := range ev.Details {
			seen[ev.Type][k] = true
			if !slices.Contains(e.Details, k) {
				t.Errorf("%s carries the detail %q, which the registry does not list", ev.Type, k)
			}
		}
		return true
	}
	sink := sinkFunc(record)
	now := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)

	for _, p := range []int{50, 80, 100} {
		emitBudgetThresholdAlert(sink, quotaplex.ThresholdCrossing{TenantID: "acme",
			Draw:  quotaplex.BudgetDraw{ID: "team", Unit: quotaplex.DrawCost, Currency: "USD", Scale: 2, Limit: 1000, ScopeKey: "principal:u1", WindowID: "daily"},
			Cross: quotaplex.ThresholdCross{Percent: p, At: now, Consumed: int64(p) * 10}})
	}
	emitBudgetExhaustedAlert(sink, "acme", quotaplex.Decision{BudgetID: "team"}, budgetDraws{})
	topUp := budgets.TopUpRequest{ID: "tur_1", BudgetID: "team", PrincipalID: "u1", RequestedAmount: "5.00", ApprovedAmount: "4.00", Unit: budgets.UnitCost, Currency: "USD", AdjustmentID: "adj", AdjustmentEntryID: "e1", DecidedBy: "op"}
	emitBudgetTopUpRequestedAlert(sink, "acme", topUp)
	for _, status := range []string{budgets.TopUpStatusApproved, budgets.TopUpStatusRejected} {
		topUp.Status = status
		emitBudgetTopUpDecidedAlert(sink, "acme", topUp)
	}
	record(UnknownExposureCondition("acme", quotaplex.UnknownExposure{Attempts: 1, UndatedAttempts: 1}, time.Hour).Event)
	for _, state := range []string{"using_full_provider_limits", "quarantined"} {
		record(BindingExposureCondition("acme", ActiveBindingQuarantine{BindingID: "b", State: state, Reason: "input_limit", At: now}).Event)
	}
	for _, state := range []string{"expiring", "expired"} {
		record(ProviderLimitExpiryCondition("acme", "b", state, now).Event)
	}
	emitPolicyDenialAlert(sink, "acme", "model", "m", "denied")
	emitTrustQuarantinedAlert(sink, "acme", "skill", "s", "sha256:00", "scan")
	(&A2AGatewayHandler{deps: A2AGatewayDeps{Alerts: sink}}).emitPolicyAlert(t.Context(), "acme", alerts.EventTrustQuarantined, "agent-connection", "c", "trust_quarantined")
	emitToolSchemaDriftAlert(sink, "acme", "conn", "tool", "changed")
	step := elevation.Request{ID: "elv_1", Plane: "tool", ResourceID: "r", CanonicalURI: "tool://r", PrincipalID: "u1", PolicyID: "p", RuleID: "rule", DecidedBy: "op"}
	emitApprovalRequiredAlert(sink, "acme", step)
	for _, status := range []string{elevation.StatusApproved, elevation.StatusDenied} {
		step.Status = status
		emitApprovalDecidedAlert(sink, "acme", step)
	}

	for name, e := range registry {
		for _, want := range append(slices.Clone(e.Severities), e.Details...) {
			if !seen[name][want] {
				t.Errorf("the registry says %s can have %q, no emitter in this test sends it (seen %v)", name, want, slices.Sorted(maps.Keys(seen[name])))
			}
		}
	}
}
