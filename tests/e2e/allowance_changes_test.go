//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
)

// TestEveryChangeOfAnAllowanceAfterEveryOther changes what one developer may spend in
// each way the product has, so that each change follows each other one, and compares
// the outcome with a model of three lines: the last limit, plus every grant once.
func TestEveryChangeOfAnAllowanceAfterEveryOther(t *testing.T) {
	e, caller := budgetEnv(t, oneProcess) // Another replica may show a change five seconds later.
	e.mustCLI("budgets", "create", "seat", "--unit", "cost", "--currency", "USD", "--amount", "10", "--window", "month", "--partition", "per_principal", "--group", "eng")
	token, who := caller("alice", "eng"), auth.CanonicalPrincipalID(e.stack.IssuerURL, devstack.DevPoolID, "alice")

	limit, grants, round := 10, map[string]int{}, 1
	money := []string{"--unit", "cost", "--currency", "USD"}
	setLimit := func(amount string) result {
		return e.cli(append([]string{"budgets", "adjustments", "set", "seat", "--scope-key", who, "--override-limit", amount}, money...)...)
	}
	grant := func(id, amount string) result {
		return e.cli(append([]string{"budgets", "top-up", "seat", "--scope-key", who, "--entry-id", id, "--amount", amount, "--expires-in", "24h"}, money...)...)
	}
	fromFile := func(key, mode, amount string, more ...string) result {
		file := filepath.Join(t.TempDir(), "rows.json")
		if err := os.WriteFile(file, fmt.Appendf(nil, `[{"principal_id":%q,"amount":%q}]`, who, amount), 0o600); err != nil {
			t.Fatal(err)
		}
		args := append([]string{"budgets", "bulk-adjust", "seat", "-f", file, "--mode", mode, "--idempotency-key", key}, money...)
		return e.cli(append(args, more...)...)
	}
	takeBack := func() result { return e.cli("budgets", "adjustments", "delete", "seat", "--scope-key", who, "--yes") }
	approve := func() result {
		r := e.asCaller(token, "me", "top-up-request", "--budget", "seat", "--amount", "4", "--justification", "release week", "-o", "json")
		var request struct{ ID string }
		if r.Code != 0 || json.Unmarshal([]byte(r.Out), &request) != nil {
			return r
		}
		return e.cli("top-ups", "approve", request.ID)
	}
	here := func(name string) string { return fmt.Sprintf("%s-%d", name, round) }

	// A grant that was taken back before the walk.
	for _, r := range []result{grant("taken-back", "5"), takeBack()} {
		if r.Code != 0 {
			t.Fatal(r)
		}
	}
	step := 0
	changes := []struct {
		name   string
		change func() result
		then   func() (code int) // what the change does to the model, and its exit code
	}{
		{"a limit of 30", func() result { return setLimit("30.00") }, func() int { limit = 30; return 0 }},
		{"a limit of 40 from a file", func() result { return fromFile(fmt.Sprint("limits-", step), "override_limit", "40.0") }, func() int { limit = 40; return 0 }},
		{"a grant of 6", func() result { return grant(here("grant"), "6.00") }, func() int { grants["grant"] = 6; return 0 }},
		{"the same grant, written differently", func() result { return grant(here("grant"), "6.0") }, func() int { grants["grant"] = 6; return 0 }},
		{"another grant of 1", func() result { return grant(here("other"), "1") }, func() int { grants["other"] = 1; return 0 }},
		{"a grant of 2 from a file", func() result { return fromFile(here("file"), "top_up", "2.00", "--expires-in-seconds", "86400") }, func() int { grants["file"] = 2; return 0 }},
		{"the same file, written differently", func() result { return fromFile(here("file"), "top_up", "2.0", "--expires-in-seconds", "86400") }, func() int { grants["file"] = 2; return 0 }},
		{"an approved request for 4", approve, func() int { grants[fmt.Sprint("request-", step)] = 4; return 0 }},
		{"a grant that was taken back", func() result { return grant("taken-back", "5") }, func() int { return 5 }},
		{"everything taken back", takeBack, func() (code int) {
			if limit == 10 && len(grants) == 0 {
				code = 4
			}
			limit, grants, round = 10, map[string]int{}, round+1
			return code
		}},
	}
	last := "nothing"
	for _, i := range everyPair(len(changes)) {
		step++
		c := changes[i]
		r := c.change()
		if code := c.then(); r.Code != code {
			t.Fatalf("%s after %s: want exit %d, got %s", c.name, last, code, r)
		}
		want := limit
		for _, amount := range grants {
			want += amount
		}
		var status struct{ Limit string }
		if r := e.do("GET", "/api/v1/budgets/seat/status?scope_key="+who, "", e.auth()...); json.Unmarshal([]byte(r.Body), &status) != nil || status.Limit != fmt.Sprintf("%d.000000", want) {
			t.Fatalf("%s after %s: a limit of %d and the grants %v make %d; the status is %d %s", c.name, last, limit, grants, want, r.Status, r.Body)
		}
		last = c.name
	}
}

// everyPair returns a walk through n steps in which each step follows each, itself included.
func everyPair(n int) []int {
	var walk []int
	for i := range n {
		walk = append(walk, i)
		for j := i + 1; j < n; j++ {
			walk = append(walk, i, j)
		}
	}
	return append(walk, 0)
}
