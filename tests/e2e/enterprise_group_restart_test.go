//go:build e2e

package e2e

import (
	"encoding/json"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

type enterpriseUser struct{ token, pid, group string }

type enterpriseExchange struct {
	pid, group          string
	status              int
	recordID, attemptID string
}

// Use the signed callers of the real API and restart only the API process.
// Keeping the issuer and provider alive makes duplicate dispatch observable.
func TestEnterpriseQualificationGroupIsolationAndRestart(t *testing.T) {
	e, caller := budgetEnv(t, func(o *devstack.Options) {
		o.Env = append(o.Env, "AIPLEX_STORAGE_BACKEND=sqlite",
			"AIPLEX_SQLITE_PATH="+filepath.Join(t.TempDir(), "enterprise.db"),
			"AIPLEX_DOMAIN_TENANT_MAP=other.example=other-tenant")
	})
	member := func(sub string, groups ...string) enterpriseUser {
		u := enterpriseUser{token: caller(sub, groups...), pid: auth.CanonicalPrincipalID(e.stack.IssuerURL, devstack.DevPoolID, sub)}
		if len(groups) != 0 {
			u.group = groups[0]
		}
		return u
	}
	alice, bob, carol := member("alice", "eng"), member("bob", "eng"), member("carol", "sales")
	unknown := member("no-claims")
	// Same issuer, subject and group as Alice, but a signed domain bound to another tenant.
	foreign, err := e.stack.Issuer.Mint(map[string]any{
		"sub": "alice", "hd": "other.example", "email": "alice@other.example", "groups": []string{"eng"},
	}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	anchor := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	for _, group := range []string{"eng", "sales"} {
		e.mustCLI("budgets", "create", group, "--unit", "requests", "--amount", "2",
			"--window", "6h", "--anchor", anchor, "--group", group)
	}

	// The Go SDK must see the access point's starter budget and exactly one
	// team budget. Missing counters would represent unknown usage.
	balance := func(u enterpriseUser, spent, remaining string) {
		t.Helper()
		client := aiplex.NewClient(e.stack.APIURL, aiplex.WithToken(u.token))
		view, err := client.GetMyBudgets(t.Context())
		if err != nil || view.PrincipalID != u.pid || len(view.Budgets) != 2 || view.Budgets[0].ID != devstack.SeedBudget || view.Budgets[1].ID != u.group {
			t.Fatalf("%s team budget visibility: %v, %s", u.group, err, mustMarshalJSONString(t, view))
		}
		b := view.Budgets[1]
		if b.Counters != "available" || b.Limit == nil || *b.Limit != "2" || b.Spent == nil || *b.Spent != spent ||
			b.Held == nil || *b.Held != "0" || b.Remaining == nil || *b.Remaining != remaining ||
			b.WindowStart == nil || b.WindowStart.UTC().Format(time.RFC3339) != anchor {
			t.Fatalf("want %s spent=%s held=0 remaining=%s in original window, got %s", u.group, spent, remaining, mustMarshalJSONString(t, b))
		}
	}

	exchanges := map[string]*enterpriseExchange{}
	dispatched := 0
	call := func(u enterpriseUser, status int, code string) *enterpriseExchange {
		t.Helper()
		r := e.do("POST", "/ap/local/v1/chat/completions", `{"model":"mock-gpt","messages":[{"role":"user","content":"group trial"}]}`,
			append(bearer(u.token), "X-Aiplex-Groups", "sales", "X-Aiplex-Tenant", "other-tenant", "X-Principal-Id", carol.pid)...)
		id := r.Header.Get("X-Aiplex-Request-Id")
		if r.Status != status || r.Header.Get("X-Aiplex-Error-Code") != code || id == "" || exchanges[id] != nil ||
			(r.Status == 429 && r.Header.Get("Retry-After") == "") {
			t.Fatalf("expected unique request and %d %s, got %d %s", status, code, r.Status, r.Body)
		}
		if status == http.StatusOK {
			dispatched++
		}
		if len(e.stack.Models.Requests()) != dispatched || len(e.stack.ModelsB.Requests()) != 0 {
			t.Fatalf("want exactly %d primary calls, no fallback", dispatched)
		}
		exchanges[id] = &enterpriseExchange{pid: u.pid, group: u.group, status: status}
		return exchanges[id]
	}

	balance(alice, "0", "2")
	first := call(alice, 200, "")
	balance(bob, "1", "1")
	call(bob, 200, "")
	balance(carol, "0", "2")
	call(carol, 200, "")
	call(unknown, 503, "QUOTA_MEMBERSHIP_UNAVAILABLE")
	call(alice, 429, "QUOTA_BUDGET_EXHAUSTED")
	checkEnterpriseLedger(t, e, exchanges)
	checkEnterpriseIsolation(t, e, first.recordID, alice, bob, foreign)
	balance(alice, "2", "0")
	balance(carol, "1", "1")
	if err := e.stack.Restart(t.Context()); err != nil {
		t.Fatal(err)
	}
	checkEnterpriseLedger(t, e, exchanges)
	checkEnterpriseIsolation(t, e, first.recordID, alice, bob, foreign)
	call(bob, 429, "QUOTA_BUDGET_EXHAUSTED")
	checkEnterpriseLedger(t, e, exchanges)
	balance(alice, "2", "0")
	balance(bob, "2", "0")
	balance(carol, "1", "1")
	t.Log("SQLite restart retained three provider exchanges, shared team balance 2/2 and control 1/2. Unknown membership and both exhausted callers made no provider calls.")
}

// Retain IDs for successful calls and refusals so a restart cannot replace,
// drop or duplicate a record without failing the test.
func checkEnterpriseLedger(t *testing.T, e *env, exchanges map[string]*enterpriseExchange) {
	t.Helper()
	records := waitRecords(t, e, "local", len(exchanges))
	if len(records) != len(exchanges) {
		t.Fatalf("ledger has %d exchanges, want %d", len(records), len(exchanges))
	}
	source := auth.MembershipSource(e.stack.IssuerURL, devstack.DevPoolID)
	seen := make(map[string]bool)
	for _, rec := range records {
		want := exchanges[rec.RequestID]
		if want == nil || seen[rec.RequestID] || rec.ID == "" || rec.TenantID != devstack.DevTenant ||
			rec.PrincipalID != want.pid || rec.CallerKind != "user" || rec.Source != usageledger.SourceManaged ||
			rec.HTTPStatus != want.status {
			t.Fatalf("incorrect request attribution: %s", mustMarshalJSONString(t, rec))
		}
		seen[rec.RequestID] = true
		if want.recordID != "" && (want.recordID != rec.ID || want.attemptID != rec.QuotaAttemptID) {
			t.Fatalf("record or attempt replaced after restart: %s", rec.RequestID)
		}
		want.recordID, want.attemptID = rec.ID, rec.QuotaAttemptID
		if want.group == "" && rec.CallerGroups != nil || want.group != "" &&
			!slices.Equal(rec.CallerGroups, []string{sharing.QualifyGroup(source, want.group)}) {
			t.Fatalf("incorrect verified groups: %v", rec.CallerGroups)
		}
		if want.status != http.StatusOK {
			if rec.Usage != nil || len(rec.BudgetIDs) != 0 || rec.Cost.Basis != usageledger.BasisUnknown {
				t.Fatal("non-dispatch recorded provider usage or drew budget")
			}
			continue
		}
		if rec.Status != usageledger.StatusOK || !slices.Equal(rec.BudgetIDs, []string{devstack.SeedBudget, want.group}) || rec.QuotaAttemptID == "" ||
			rec.Cost.Basis != usageledger.BasisSettled || rec.NetCostUSD != "0.001000" {
			t.Fatalf("incorrect settlement: %s", mustMarshalJSONString(t, rec))
		}
	}
}

func checkEnterpriseIsolation(t *testing.T, e *env, id string, alice, bob enterpriseUser, foreign string) {
	t.Helper()
	verified, err := aiplex.NewClient(e.stack.APIURL, aiplex.WithToken(foreign)).GetIdentity(t.Context())
	if err != nil || !verified.Identity.IsWorkforce || verified.Identity.PrincipalID != alice.pid ||
		verified.Identity.Domain != "other.example" || verified.TenantID != "other-tenant" {
		t.Fatalf("expected the same workforce principal in other-tenant: %v, got tenant %q", err, verified.TenantID)
	}
	path := "/api/v1/usage/records/" + url.PathEscape(id)
	// Neither a peer nor the same subject in another tenant can read Alice's record.
	for _, tc := range []struct {
		token  string
		status int
	}{{alice.token, 200}, {bob.token, 404}, {foreign, 404}} {
		r := e.do("GET", path, "", append(bearer(tc.token), "X-Aiplex-Tenant", devstack.DevTenant, "X-Principal-Id", alice.pid)...)
		if r.Status != tc.status || (tc.status == 200 && r.JSON(t)["id"] != id) {
			t.Fatalf("record visibility returned %d, want %d", r.Status, tc.status)
		}
	}
	r := e.do("GET", "/api/v1/me/usage?principal_id="+url.QueryEscape(alice.pid), "", bearer(bob.token)...)
	if r.Status != http.StatusForbidden || r.JSON(t)["code"] != "ME_SCOPE_FORBIDDEN" {
		t.Fatalf("peer usage query: %d %s", r.Status, r.Body)
	}
	r = e.do("GET", "/api/v1/me/usage", "", append(bearer(foreign), "X-Tenant-Id", devstack.DevTenant)...)
	var view aiplex.MeUsageResponse
	if r.Status != http.StatusOK || json.Unmarshal([]byte(r.Body), &view) != nil || view.PrincipalID != alice.pid ||
		!view.Completeness.Complete || view.RecordsScanned != 0 {
		t.Fatalf("foreign usage: %d %s", r.Status, r.Body)
	}
}
