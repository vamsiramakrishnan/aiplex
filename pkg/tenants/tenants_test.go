package tenants

import "testing"

func TestSpecValidate(t *testing.T) {
	spec := Spec{
		ID:               "acme-corp",
		DisplayName:      "Acme Corporation",
		AllowedDomains:   []string{"ACME.COM", "acme.com", "eng.acme.com"},
		DefaultBudgetUSD: "2500.50",
		ContactEmail:     "platform@acme.com",
		Tags:             map[string]string{"tier": "enterprise"},
	}
	if err := spec.Validate(); err != nil {
		t.Fatalf("expected valid spec, got: %v", err)
	}
	if spec.Status != StatusActive || spec.IsolationTier != IsolationShared {
		t.Fatalf("defaults not set: %+v", spec)
	}
	if len(spec.AllowedDomains) != 2 || spec.AllowedDomains[0] != "acme.com" {
		t.Fatalf("domains not normalized/deduped: %v", spec.AllowedDomains)
	}

	badCases := []Spec{
		{ID: "__platform__"},
		{ID: "BAD_UPPER"},
		{ID: "ok", Status: "deleted"},
		{ID: "ok", IsolationTier: "magic"},
		{ID: "ok", AllowedDomains: []string{"not a domain"}},
		{ID: "ok", DefaultBudgetUSD: "-5"},
		{ID: "ok", ContactEmail: "no-at-sign"},
	}
	for i, bad := range badCases {
		if err := bad.Validate(); err == nil {
			t.Errorf("case %d (%+v): expected validation error", i, bad)
		}
	}
}
