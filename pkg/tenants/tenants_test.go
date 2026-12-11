package tenants

import (
	"strings"
	"testing"
)

func TestSpecValidate(t *testing.T) {
	spec := Spec{
		ID:                  "acme-corp",
		DisplayName:         "Acme Corporation",
		AllowedDomains:      []string{"ACME.COM", "acme.com", "eng.acme.com"},
		DefaultBudgetUSD:    "2500.50",
		ContactEmail:        "platform@acme.com",
		SelfServiceTopUpURL: "https://finops.acme.com/budgets/topup?source=aiplex",
		Tags:                map[string]string{"tier": "enterprise"},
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

	for _, okURL := range []string{
		"",
		"http://localhost:3000/topup",
		"https://billing.acme.com:8443/request",
	} {
		s := spec
		s.SelfServiceTopUpURL = okURL
		if err := s.Validate(); err != nil {
			t.Errorf("valid SelfServiceTopUpURL %q rejected: %v", okURL, err)
		}
	}

	badCases := []Spec{
		{ID: "__platform__"},
		{ID: "BAD_UPPER"},
		{ID: "ok", Status: "deleted"},
		{ID: "ok", IsolationTier: "magic"},
		{ID: "ok", AllowedDomains: []string{"not a domain"}},
		{ID: "ok", DefaultBudgetUSD: "-5"},
		{ID: "ok", ContactEmail: "no-at-sign"},
		{ID: "ok", SelfServiceTopUpURL: "javascript:alert(1)"},
		{ID: "ok", SelfServiceTopUpURL: "data:text/html,hi"},
		{ID: "ok", SelfServiceTopUpURL: "https://user:pass@acme.com/topup"},
		{ID: "ok", SelfServiceTopUpURL: "https://user@acme.com/topup"},
		{ID: "ok", SelfServiceTopUpURL: "/relative/topup"},
		{ID: "ok", SelfServiceTopUpURL: "//acme.com/topup"},
		{ID: "ok", SelfServiceTopUpURL: "https:///missing-host"},
		{ID: "ok", SelfServiceTopUpURL: "https://:8080/empty-hostname"},
		{ID: "ok", SelfServiceTopUpURL: "https://acme.com/top up"},
		{ID: "ok", SelfServiceTopUpURL: "https://acme.com/\ntopup"},
		{ID: "ok", SelfServiceTopUpURL: "   "},
		{ID: "ok", SelfServiceTopUpURL: "https://acme.com/" + strings.Repeat("a", 500)},
	}
	for i, bad := range badCases {
		if err := bad.Validate(); err == nil {
			t.Errorf("case %d (%+v): expected validation error", i, bad)
		}
	}
}
