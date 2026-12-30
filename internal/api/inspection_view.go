package api

import (
	"net/http"
	"slices"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// InspectionViewHeader selects a response representation, never a policy.
const InspectionViewHeader = "X-AIPlex-Inspection-View"

func enforcingView(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Add("Vary", InspectionViewHeader)
	values := r.Header.Values(InspectionViewHeader)
	return len(values) == 1 && values[0] == "enforcing"
}

// Hide the whole observation. Dropping just the flag would turn a simulated
// denial into evidence of a real one. Preserve summary facts even when some
// enforcing results did not fit in the ledger's bounded detail.
func enforcingHooks(s *usageledger.HookSummary) *usageledger.HookSummary {
	shadow := func(r usageledger.HookResult) bool { return r.Shadow }
	if s == nil || !slices.ContainsFunc(s.Results, shadow) {
		return s
	}
	out := *s
	out.Results = slices.DeleteFunc(slices.Clone(s.Results), shadow)
	if len(out.Results) == 0 && out.Decision == "" && !out.FailOpenUsed && !out.Withheld() && out.UninspectedParts == 0 {
		return nil
	}
	return &out
}
