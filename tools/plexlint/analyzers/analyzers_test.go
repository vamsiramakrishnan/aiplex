package analyzers_test

import (
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/vamsiramakrishnan/aiplex/tools/plexlint/analyzers"
)

// probe holds the calling packages; the guarded packages sit at their real
// import paths beside them so the rules see the same callee paths.
const probe = analyzers.Module + "probe/"

func TestRules(t *testing.T) {
	dir := analysistest.TestData()
	for _, tc := range []struct {
		analyzer *analysis.Analyzer
		pkg      string
		fixes    bool
	}{
		{analyzers.Tenant001, probe + "tenant", false},
		{analyzers.Quota002, probe + "quota", true},
		{analyzers.Store001, probe + "store", true},
		{analyzers.Sandbox001, probe + "sandbox", true},
		{analyzers.Sandbox002, probe + "lease", false},
	} {
		t.Run(tc.analyzer.Name, func(t *testing.T) {
			if tc.fixes {
				analysistest.RunWithSuggestedFixes(t, dir, tc.analyzer, tc.pkg)
			} else {
				analysistest.Run(t, dir, tc.analyzer, tc.pkg)
			}
			// Same method names in an unrelated package stay silent.
			analysistest.Run(t, dir, tc.analyzer, probe+"unrelated")
		})
	}
}

func TestEveryRuleHasAnAnalyzer(t *testing.T) {
	if err := analysis.Validate(analyzers.All()); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, r := range analyzers.Rules {
		if seen[r.ID] || r.Analyzer == nil || r.Help == "" {
			t.Errorf("rule %q is duplicated or incomplete", r.ID)
		}
		seen[r.ID] = true
	}
	if len(seen) != 5 {
		t.Errorf("expected five rules, got %d", len(seen))
	}
}
