package fleet

import (
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func rec(id string, mod func(*usageledger.Record)) usageledger.Record {
	r := usageledger.Record{ID: id, TenantID: "t", StartedAt: t0, Plane: usageledger.PlaneLLM, Source: usageledger.SourceManaged,
		PrincipalID: "p", RequestID: "req", AccessPointID: "eng", Status: usageledger.StatusOK}
	if mod != nil {
		mod(&r)
	}
	return r
}

func TestClassifyExchange(t *testing.T) {
	deny := &usageledger.HookSummary{Decision: usageledger.HookDeny}
	cases := []struct {
		name    string
		kind    EvidenceKind
		records []usageledger.Record
		outcome string
		reason  string
		id      string
	}{
		{"none", EvidenceInference, nil, OutcomeUnverified, ReasonExchangeNotFound, ""},
		{"inference ok", EvidenceInference, []usageledger.Record{rec("a", nil)}, OutcomeVerified, "", "a"},
		{"first match wins", EvidenceInference, []usageledger.Record{rec("a", nil), rec("b", nil)}, OutcomeVerified, "", "a"},
		{"ok after failed", EvidenceInference, []usageledger.Record{rec("a", func(r *usageledger.Record) { r.Status = usageledger.StatusError }), rec("b", nil)}, OutcomeVerified, "", "b"},
		{"inference denied", EvidenceInference, []usageledger.Record{rec("a", func(r *usageledger.Record) { r.Status = usageledger.StatusDenied })}, OutcomeUnverified, ReasonExchangeNotCompleted, "a"},
		{"reported only", EvidenceInference, []usageledger.Record{rec("a", func(r *usageledger.Record) { r.Source = usageledger.SourceReported })}, OutcomeUnverified, ReasonExchangeNotManaged, "a"},
		{"mcp plane", EvidenceInference, []usageledger.Record{rec("a", func(r *usageledger.Record) { r.Plane = usageledger.PlaneMCP })}, OutcomeUnverified, ReasonWrongPlane, "a"},
		{"other access point", EvidenceInference, []usageledger.Record{rec("a", func(r *usageledger.Record) { r.AccessPointID = "other" })}, OutcomeUnverified, ReasonWrongAccessPoint, "a"},
		{"managed beats reported", EvidenceInference, []usageledger.Record{rec("r", func(r *usageledger.Record) { r.Source = usageledger.SourceReported }), rec("a", nil)}, OutcomeVerified, "", "a"},
		{"wrong ap beats wrong plane", EvidenceInference, []usageledger.Record{rec("m", func(r *usageledger.Record) { r.Plane = usageledger.PlaneMCP }), rec("o", func(r *usageledger.Record) { r.AccessPointID = "x" })}, OutcomeUnverified, ReasonWrongAccessPoint, "o"},
		{"other principal ignored", EvidenceInference, []usageledger.Record{rec("a", func(r *usageledger.Record) { r.PrincipalID = "q" })}, OutcomeUnverified, ReasonExchangeNotFound, ""},
		{"other tenant ignored", EvidenceInference, []usageledger.Record{rec("a", func(r *usageledger.Record) { r.TenantID = "u" })}, OutcomeUnverified, ReasonExchangeNotFound, ""},
		{"other request ignored", EvidenceInference, []usageledger.Record{rec("a", func(r *usageledger.Record) { r.RequestID = "zzz" })}, OutcomeUnverified, ReasonExchangeNotFound, ""},
		{"policy enforced", EvidenceContentPolicy, []usageledger.Record{rec("a", func(r *usageledger.Record) { r.Hooks = deny; r.Status = usageledger.StatusDenied })}, OutcomeEnforced, "", "a"},
		{"policy ok not enforced", EvidenceContentPolicy, []usageledger.Record{rec("a", nil)}, OutcomeNotEnforced, ReasonPolicyNotEnforced, "a"},
		{"policy error", EvidenceContentPolicy, []usageledger.Record{rec("a", func(r *usageledger.Record) { r.Status = usageledger.StatusError })}, OutcomeUnverified, ReasonExchangeNotCompleted, "a"},
		{"policy other ap with deny", EvidenceContentPolicy, []usageledger.Record{rec("a", func(r *usageledger.Record) { r.Hooks = deny; r.AccessPointID = "x" })}, OutcomeUnverified, ReasonWrongAccessPoint, "a"},
		{"policy mcp", EvidenceContentPolicy, []usageledger.Record{rec("a", func(r *usageledger.Record) { r.Plane = usageledger.PlaneMCP })}, OutcomeUnverified, ReasonWrongPlane, "a"},
		{"policy reported", EvidenceContentPolicy, []usageledger.Record{rec("a", func(r *usageledger.Record) { r.Source = usageledger.SourceReported })}, OutcomeUnverified, ReasonExchangeNotManaged, "a"},
		{"policy none", EvidenceContentPolicy, nil, OutcomeUnverified, ReasonExchangeNotFound, ""},
		{"bad kind", EvidenceFiles, []usageledger.Record{rec("a", nil)}, OutcomeUnverified, ReasonExchangeNotFound, ""},
	}
	for _, c := range cases {
		v := ClassifyExchange(c.kind, "t", "eng", "p", "req", c.records)
		if v.Outcome != c.outcome || v.Reason != c.reason || v.RecordID != c.id {
			t.Errorf("%s: %+v", c.name, v)
		}
		if c.id != "" && !v.StartedAt.Equal(t0) {
			t.Errorf("%s: StartedAt %v", c.name, v.StartedAt)
		}
		if c.id == "" && !v.StartedAt.IsZero() {
			t.Errorf("%s: StartedAt must be zero", c.name)
		}
	}
	if v := ClassifyExchange(EvidenceInference, "t", "eng", "p", "req", []usageledger.Record{rec("a", nil)}); v.AccessPoint != "eng" {
		t.Errorf("access point %q", v.AccessPoint)
	}
}
