package sqlstore

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

// Every kind of quota record is a decision, which scope config copies, or
// state that it leaves behind. A new kind fails here until someone decides.
func TestEveryQuotaKindIsADecisionOrLeftBehind(t *testing.T) {
	leftBehind := []string{
		"administration", "attempt", "attempt-audit", "attempt-open", "attempt-recovery", "budget", "concurrency", "ledger",
		"loan", "loan-index", "loan-ledger", "loan-rule-index", "mcp-task-v1", "rate", "reconciliation-plan", "reconciliation-receipt", "replica",
		"scheduler-attempt-owner", "scheduler-head", "scheduler-job", "scheduler-pool", "scheduler-queue", "scheduler-selection",
		"terminal-attempt", "terminal-evidence", "terminal-pending", "terminal-work", "usage",
	}
	var kinds int
	for _, pattern := range []string{"../../../pkg/quotaplex/*.go", "../../api/quota_*.go", "../../api/mcp_task_store.go"} {
		files, err := filepath.Glob(pattern)
		if err != nil || len(files) == 0 {
			t.Fatalf("%s: %d files, %v", pattern, len(files), err)
		}
		for _, name := range files {
			file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(file, func(n ast.Node) bool {
				spec, ok := n.(*ast.ValueSpec)
				if !ok || strings.HasSuffix(name, "_test.go") {
					return true
				}
				for i, constant := range spec.Names {
					if !strings.HasSuffix(constant.Name, "Kind") || i >= len(spec.Values) {
						continue
					}
					literal, ok := spec.Values[i].(*ast.BasicLit)
					if !ok {
						continue
					}
					kind, _ := strconv.Unquote(literal.Value)
					decision := strings.Contains(quotaDecisions, "'"+kind+"'")
					if decision == slices.Contains(leftBehind, kind) {
						t.Errorf("%s in %s: a decision: %v, left behind: %v", kind, name, decision, !decision)
					}
					kinds++
				}
				return true
			})
		}
	}
	if kinds < 35 {
		t.Fatalf("only %d kinds found", kinds)
	}
}

// Scope config carries what administrators decided about quotas, unless the
// target runs on a quota file of its own. Its counters stay in every case.
func TestMigrateStoreConfigScopeCarriesQuotaDecisions(t *testing.T) {
	configScopeCarriesQuotaDecisions(t, DialectSQLite)
}

func TestPostgresMigrateStoreConfigScopeCarriesQuotaDecisions(t *testing.T) {
	configScopeCarriesQuotaDecisions(t, DialectPostgres)
}

func configScopeCarriesQuotaDecisions(t *testing.T, target Dialect) {
	t.Helper()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	start := now.Add(-time.Hour)
	policy := func(id string, revision uint64) *quotaplex.CompiledPolicy {
		p := sqliteLinPolicy(now)
		p.ID, p.Revision = id, revision
		p.Organization = &quotaplex.OrganizationPolicy{ID: "org", Unit: quotaplex.DrawRequests, Limit: 10, Period: quotaplex.Period{Kind: "fixed", Start: start, End: now.Add(time.Hour)}}
		compiled, err := quotaplex.Compile(p)
		if err != nil {
			t.Fatal(err)
		}
		return compiled
	}
	engine := func(t *testing.T, addr Address, p *quotaplex.CompiledPolicy) *quotaplex.Engine {
		t.Helper()
		s, err := Open(t.Context(), addr.Dialect, addr.dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		e, err := quotaplex.NewEngine(p, s.QuotaStore(), func() time.Time { return now })
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	// deploy activates revisions one after the other, gives the tenant its
	// allocation and admits one call.
	deploy := func(t *testing.T, addr Address, allocation int64, handover time.Duration, revisions ...*quotaplex.CompiledPolicy) {
		t.Helper()
		var e *quotaplex.Engine
		previous := ""
		for _, p := range revisions {
			e = engine(t, addr, p)
			e.SetHandover(handover)
			if err := e.Activate(t.Context(), previous); err != nil {
				t.Fatal(err)
			}
			previous = p.Reference().Digest
		}
		if _, err := e.SetOrganizationAllocation(t.Context(), start, 0, allocation, "ops"); err != nil {
			t.Fatal(err)
		}
		if decision, err := e.Admit(t.Context(), sqliteLinDemand(now, "call", "lender", 1)); err != nil || !decision.Allowed {
			t.Fatalf("%+v, %v", decision, err)
		}
	}

	first, second, other := policy("policy", 1), policy("policy", 2), policy("other", 1)
	const ofSource, ofTarget = 3, 7
	for _, tc := range []struct {
		name       string
		target     []*quotaplex.CompiledPolicy
		handover   time.Duration             // of the policies of the target
		starts     *quotaplex.CompiledPolicy // the target serves this policy afterwards
		allocation int64
		consumed   int64
	}{
		{"new target", nil, 0, second, ofSource, 0},
		{"same policy", []*quotaplex.CompiledPolicy{first, second}, 0, second, ofSource, 1},
		{"same policy after a handover", []*quotaplex.CompiledPolicy{first, second}, time.Minute, second, ofSource, 1},
		{"earlier revision", []*quotaplex.CompiledPolicy{first}, 0, first, ofTarget, 1},
		{"another policy", []*quotaplex.CompiledPolicy{other}, 0, other, ofTarget, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			from, to := freshAddress(t, DialectSQLite), freshAddress(t, target)
			seedStore(t, from, "new", 1)
			deploy(t, from, ofSource, 0, first, second)
			if tc.target != nil {
				deploy(t, to, ofTarget, tc.handover, tc.target...)
			}
			report, err := MigrateStore(t.Context(), MigrateOptions{From: from, To: to, Scope: MigrateScopeConfig, Overwrite: true})
			if err != nil || !report.Verified {
				t.Fatalf("%+v, %v", report, err)
			}
			kept := slices.Contains(report.NotCopied, targetQuotaKept)
			copied := slices.ContainsFunc(report.Tables, func(r MigrateTableReport) bool { return r.Table == quotaTable })
			if kept != (tc.allocation == ofTarget) || copied == kept {
				t.Errorf("the report says kept: %v, copied: %v", kept, copied)
			}
			e := engine(t, to, tc.starts)
			if err := e.Ready(t.Context()); err != nil {
				t.Fatal("the target does not start: ", err)
			}
			allocation, err := e.GetOrganizationAllocation(t.Context(), start)
			if err != nil || allocation.Grant.Amount != tc.allocation || allocation.Allocated != tc.allocation {
				t.Errorf("allocation %+v, %v, want %d", allocation, err, tc.allocation)
			}
			var attempts int64
			s, err := openReadOnly(t.Context(), to)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			if err := s.db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM quota_records WHERE kind = 'attempt'`).Scan(&attempts); err != nil || attempts != tc.consumed {
				t.Errorf("the target holds %d attempts, %v, want %d", attempts, err, tc.consumed)
			}
			if decision, err := e.Admit(t.Context(), sqliteLinDemand(now, "after the copy", "lender", 1)); err != nil || !decision.Allowed {
				t.Errorf("a call on the target: %+v, %v", decision, err)
			}
		})
	}
}
