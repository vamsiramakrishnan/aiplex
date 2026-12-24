package routing

import (
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
)

// Simulation outcomes apply only to the static checks performed.
const (
	SimulationEligible  = "eligible"
	SimulationBlocked   = "blocked"
	SimulationUncertain = "uncertain"
)

// SimulationRequest describes a stateless model call under the signed-in
// caller's grants. Candidate replaces a policy of the same ID for this check.
type SimulationRequest struct {
	Model               string               `json:"model"`
	Candidate           *accesspolicy.Policy `json:"candidate,omitempty"`
	ExpectedBAICVersion string               `json:"expected_baic_version,omitempty"`
}

// Simulation describes static eligibility. It never authorizes a request or
// reserves a quota permit. Notes identify checks deferred to dispatch.
type Simulation struct {
	AccessPointID string                `json:"access_point_id"`
	Model         string                `json:"model"`
	Strategy      string                `json:"strategy"`
	Outcome       string                `json:"outcome"`
	Candidates    []SimulationCandidate `json:"candidates"`
	Notes         []string              `json:"notes"`
}

// SimulationCandidate reports the checks on one backend. A known price means
// a routing comparison is available, never a quote for a specific prompt.
// BudgetIDs are complete only when BudgetKnown is true. Code is the
// X-Aiplex-Error-Code a call would get from this backend; it is empty when no
// single refusal decided.
type SimulationCandidate struct {
	SurfaceRef          string   `json:"surface_ref"`
	NativeModel         string   `json:"native_model"`
	Operation           string   `json:"operation"`
	Reason              string   `json:"reason"`
	Breaker             string   `json:"breaker"`
	Decision            string   `json:"decision"`
	Explanation         string   `json:"explanation"`
	Code                string   `json:"code,omitempty"`
	PolicyID            string   `json:"policy_id,omitempty"`
	RuleID              string   `json:"rule_id,omitempty"`
	BudgetIDs           []string `json:"budget_ids"`
	BudgetKnown         bool     `json:"budget_known"`
	PriceKnown          bool     `json:"price_known"`
	PriceAmount         string   `json:"price_amount,omitempty"`
	PriceCurrency       string   `json:"price_currency,omitempty"`
	VerifiedBAICVersion string   `json:"verified_baic_version,omitempty"`
}

// UnmarshalJSON distinguishes explicit false and an empty operation (valid
// for skipped backends) from missing evidence. JSON null must never silently
// turn into a zero value used by an automated check.
func (c *SimulationCandidate) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	for _, key := range []string{"operation", "budget_known", "price_known", "price_amount", "price_currency", "verified_baic_version", "code", "policy_id", "rule_id"} {
		if string(fields[key]) == "null" {
			return errors.New("null simulation evidence")
		}
	}
	if fields["operation"] == nil || fields["budget_known"] == nil || fields["price_known"] == nil {
		return errors.New("missing simulation evidence")
	}
	type wire SimulationCandidate
	var decoded wire
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	if !decoded.PriceKnown && (fields["price_amount"] != nil || fields["price_currency"] != nil) {
		return errors.New("unexpected simulation comparison price")
	}
	if err := SimulationCandidate(decoded).validate(); err != nil {
		return err
	}
	*c = SimulationCandidate(decoded)
	return nil
}

// Result computes the aggregate decision. An incomplete evaluation cannot
// produce a positive conclusion even if another backend passed its checks.
func (s Simulation) Result() string {
	outcome := SimulationBlocked
	for _, c := range s.Candidates {
		switch c.Decision {
		case SimulationEligible:
			outcome = SimulationEligible
		case SimulationBlocked:
		default:
			return SimulationUncertain
		}
	}
	return outcome
}

var (
	simulationPrice    = regexp.MustCompile(`^(0|[1-9][0-9]*)(\.[0-9]{1,18})?$`)
	simulationCurrency = regexp.MustCompile(`^[A-Z]{3}$`)
)

// Validate rejects incomplete responses or responses for another request.
func (s Simulation) Validate(id, model string) error {
	if id == "" || model == "" || s.AccessPointID != id || s.Model != model ||
		s.Candidates == nil || len(s.Candidates) > MaxBackends || len(s.Notes) == 0 || slices.Contains(s.Notes, "") || s.Outcome != s.Result() {
		return errors.New("invalid or incomplete simulation result")
	}
	switch s.Strategy {
	case StrategyPriority, StrategyWeighted, StrategyLowestCost:
	default:
		return errors.New("invalid simulation strategy")
	}
	for _, c := range s.Candidates {
		if err := c.validate(); err != nil {
			return err
		}
	}
	return nil
}

func (c SimulationCandidate) validate() error {
	if strings.TrimSpace(c.SurfaceRef) == "" || strings.TrimSpace(c.NativeModel) == "" ||
		strings.TrimSpace(c.Reason) == "" || strings.TrimSpace(c.Explanation) == "" ||
		c.BudgetIDs == nil || slices.Contains(c.BudgetIDs, "") || (!c.BudgetKnown && len(c.BudgetIDs) != 0) {
		return errors.New("incomplete simulation candidate")
	}
	if c.PriceKnown {
		if !simulationPrice.MatchString(c.PriceAmount) || !simulationCurrency.MatchString(c.PriceCurrency) {
			return errors.New("invalid simulation comparison price")
		}
	} else if c.PriceAmount != "" || c.PriceCurrency != "" {
		return errors.New("unknown simulation price must omit amount and currency")
	}
	switch c.Breaker {
	case StateClosed, StateOpen, StateHalfOpen, "disabled":
	default:
		return errors.New("invalid simulation breaker state")
	}
	switch c.Decision {
	case SimulationEligible:
		if c.Operation == "" || !c.BudgetKnown || c.Breaker == StateOpen || c.Breaker == StateHalfOpen || c.Reason == ReasonExcludedNoCost {
			return errors.New("inconsistent eligible simulation candidate")
		}
	case SimulationBlocked, SimulationUncertain:
	default:
		return errors.New("invalid simulation candidate decision")
	}
	return nil
}
