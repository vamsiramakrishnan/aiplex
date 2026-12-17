package analyzers

import (
	"reflect"

	"golang.org/x/tools/go/analysis"
)

// Findings runs the shared traversal once per package. It reports nothing
// itself; the rule analyzers below require it and report their own rule.
var Findings = &analysis.Analyzer{
	Name:       "plexlintfindings",
	Doc:        "evaluate every plexlint rule in one source-order traversal",
	Run:        func(pass *analysis.Pass) (any, error) { return Check(pass.Fset, pass.TypesInfo, pass.Files), nil },
	ResultType: reflect.TypeFor[[]Finding](),
}

// Rule describes one plexlint rule for text, vet and SARIF output.
type Rule struct {
	ID       string
	Analyzer *analysis.Analyzer
	Help     string
}

func ruleAnalyzer(id, name, doc string) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name:     name,
		Doc:      doc,
		URL:      "https://github.com/vamsiramakrishnan/aiplex/blob/main/CONTRIBUTING.md#find-a-regression",
		Requires: []*analysis.Analyzer{Findings},
		Run: func(pass *analysis.Pass) (any, error) {
			for _, f := range pass.ResultOf[Findings].([]Finding) {
				if f.Rule != id {
					continue
				}
				d := analysis.Diagnostic{Pos: f.Pos, Category: f.Rule, Message: f.Message}
				if f.Fix != nil {
					d.SuggestedFixes = []analysis.SuggestedFix{*f.Fix}
				}
				pass.Report(d)
			}
			return nil, nil
		},
	}
}

var (
	Tenant001 = ruleAnalyzer("TENANT001", "tenant001",
		"TENANT001: derive the tenant from verified identity, never from HTTP input\n\n"+
			"Reports a header, query, form or path value assigned to a tenant variable, field or parameter, "+
			"including through single-use local aliases and strings.TrimSpace/ToLower/ToUpper.")
	Quota002 = ruleAnalyzer("QUOTA002", "quota002",
		"QUOTA002: handle the error from a quota lifecycle call\n\n"+
			"Reports discarded errors from admission, dispatch, settlement and abort methods of the accounting, "+
			"execution, enforcement, quotaplex and egress callout packages.")
	Store001 = ruleAnalyzer("STORE001", "store001",
		"STORE001: handle durable write errors\n\n"+
			"Reports discarded errors from selected registry, usage ledger, audit and quota store writes, "+
			"and from task ownership binding.")
	Sandbox001 = ruleAnalyzer("SANDBOX001", "sandbox001",
		"SANDBOX001: handle the error from a sandbox admission or transition\n\n"+
			"Reports discarded errors from sandbox admission, reservation, policy and lease transition calls.")
	Sandbox002 = ruleAnalyzer("SANDBOX002", "sandbox002",
		"SANDBOX002: pass the lease ID and generation to a sandbox transition\n\n"+
			"Reports keyed transition request literals that omit the lease ID or a positive generation.")
)

// Rules lists every rule in report order.
var Rules = []Rule{
	{"TENANT001", Tenant001, "Use the authenticated tenant at this boundary, including through local aliases."},
	{"STORE001", Store001, "Propagate persistence failures before returning success."},
	{"QUOTA002", Quota002, "Handle the accounting result before continuing or retrying."},
	{"SANDBOX001", Sandbox001, "Check the admission or state change result before scheduling work."},
	{"SANDBOX002", Sandbox002, "Read both fields from the same durable lease."},
}

// All returns the rule analyzers.
func All() []*analysis.Analyzer {
	out := make([]*analysis.Analyzer, len(Rules))
	for i, r := range Rules {
		out[i] = r.Analyzer
	}
	return out
}
