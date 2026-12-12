package routing

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSimulationValidatesEvidenceAndOutcome(t *testing.T) {
	good := SimulationCandidate{
		SurfaceRef: "east", NativeModel: "native", Operation: "chat", Decision: SimulationEligible,
		Reason: ReasonPriority, Explanation: "Checks passed.", Breaker: StateClosed, BudgetIDs: []string{},
		BudgetKnown: true, PriceKnown: true, PriceAmount: "0.000000000000000001", PriceCurrency: "USD",
	}
	s := Simulation{AccessPointID: "dev", Model: "model", Strategy: StrategyPriority, Notes: []string{"Static checks"}, Candidates: []SimulationCandidate{good}, Outcome: SimulationEligible}
	if err := s.Validate("dev", "model"); err != nil {
		t.Fatal(err)
	}
	for _, alter := range []func(*SimulationCandidate){
		func(c *SimulationCandidate) { c.PriceAmount = "0.0000000000000000001" },
		func(c *SimulationCandidate) { c.PriceAmount = "-1" },
		func(c *SimulationCandidate) { c.PriceCurrency = "" },
		func(c *SimulationCandidate) { c.PriceKnown = false },
		func(c *SimulationCandidate) { c.BudgetIDs = nil },
		func(c *SimulationCandidate) { c.BudgetKnown = false },
		func(c *SimulationCandidate) { c.Breaker = StateOpen },
		func(c *SimulationCandidate) { c.Breaker = StateHalfOpen },
		func(c *SimulationCandidate) { c.Operation = "" },
		func(c *SimulationCandidate) { c.Reason = ReasonExcludedNoCost },
		func(c *SimulationCandidate) { c.Decision = SimulationBlocked },
	} {
		s.Candidates[0] = good
		alter(&s.Candidates[0])
		if s.Validate("dev", "model") == nil {
			t.Errorf("accepted incomplete or inconsistent evidence %+v", s)
		}
	}
	s.Candidates = []SimulationCandidate{good, {Decision: SimulationUncertain}}
	if s.Result() != SimulationUncertain {
		t.Error("declared eligibility with incomplete evidence")
	}
	s.Candidates = []SimulationCandidate{}
	s.Outcome = SimulationBlocked
	if err := s.Validate("dev", "model"); err != nil {
		t.Fatalf("access point refusal: %v", err)
	}
}

func TestSimulationRequiresExplicitEvidence(t *testing.T) {
	row := map[string]any{
		"surface_ref": "east", "native_model": "n", "reason": "priority", "breaker": "open",
		"decision": "blocked", "explanation": "Breaker open", "budget_ids": []string{},
		"price_known": false, "budget_known": false, "operation": "",
	}
	decode := func() error {
		b, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		return json.Unmarshal(b, &SimulationCandidate{})
	}
	if err := decode(); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"operation", "price_known", "budget_known", "price_amount", "price_currency", "policy_id", "rule_id", "budget_ids"} {
		before, required := row[key]
		row[key] = nil
		if decode() == nil {
			t.Errorf("accepted null %s", key)
		}
		delete(row, key)
		if required {
			if decode() == nil {
				t.Errorf("accepted missing %s", key)
			}
			row[key] = before
		}
	}
	row["budget_known"], row["budget_ids"] = true, []any{nil}
	if decode() == nil {
		t.Error("accepted null budget ID")
	}
}

// A CI assertion must never pass after a partial read, a rounded price or an
// uncertain backend. Exercise every aggregate, including mixtures in both orders.
func FuzzSimulationEvidence(f *testing.F) {
	f.Add([]byte{0, 1, 2}, "0.000000000000000001", "USD", true)
	f.Add([]byte{0, 1}, "0", "USD", true)
	f.Add([]byte{0}, "0.0000000000000000001", "EUR", true)
	f.Add([]byte{2, 0}, "1e9", "usd", true)
	f.Add([]byte{1, 2}, "", "", false)
	f.Add([]byte{}, "", "", false)
	f.Fuzz(func(t *testing.T, sequence []byte, amount, currency string, priced bool) {
		if len(sequence) > MaxBackends+1 || len(amount) > 128 || len(currency) > 16 {
			return
		}
		s := Simulation{AccessPointID: "test", Model: "m", Strategy: StrategyPriority, Candidates: []SimulationCandidate{}, Notes: []string{"Preview"}}
		eligible, uncertain, valid := false, false, len(sequence) <= MaxBackends
		for _, state := range sequence {
			c := SimulationCandidate{
				SurfaceRef: "backend", NativeModel: "m", Operation: "chat", Reason: ReasonPriority, Breaker: StateClosed,
				Explanation: "Check", Decision: SimulationEligible, BudgetKnown: true, BudgetIDs: []string{},
				PriceKnown: priced, PriceAmount: amount, PriceCurrency: currency,
			}
			switch state % 6 {
			case 0:
				eligible = true
			case 1:
				c.Decision = SimulationBlocked
			case 2:
				uncertain, c.Decision = true, SimulationUncertain
			case 3:
				valid, c.BudgetKnown = false, false
			case 4:
				valid, c.BudgetIDs = false, nil
			case 5:
				valid, c.Breaker = false, StateOpen
			}
			s.Candidates = append(s.Candidates, c)
		}
		want := SimulationBlocked
		if uncertain {
			want = SimulationUncertain
		} else if eligible {
			want = SimulationEligible
		}
		if valid && s.Result() != want {
			t.Fatalf("expected %s from %v", want, sequence)
		}
		if len(sequence) > 0 {
			if priced {
				whole, frac, dot := strings.Cut(amount, ".")
				valid = valid && len(currency) == 3 && strings.Trim(currency, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") == "" &&
					whole != "" && (len(whole) == 1 || whole[0] != '0') && (!dot || len(frac) > 0 && len(frac) <= 18) &&
					strings.Trim(whole+frac, "0123456789") == ""
			} else {
				valid = valid && amount == "" && currency == ""
			}
		}
		for _, outcome := range []string{SimulationEligible, SimulationBlocked, SimulationUncertain} {
			s.Outcome = outcome
			if accepted := s.Validate("test", "m") == nil; accepted != (valid && want == outcome) {
				t.Fatalf("outcome=%s accepted=%t valid=%t want=%s", outcome, accepted, valid, want)
			}
		}
	})
}
