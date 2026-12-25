package main

import (
	"os"
	"strings"
	"testing"
)

// helpOutput runs `aiplex <args> --help` and returns what it prints.
func helpOutput(t *testing.T, args ...string) string {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	root := newTestRootCmd(t)
	var out strings.Builder
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(append(args, "--help"))
	if err := root.Execute(); err != nil {
		t.Fatalf("aiplex %s --help: %v", strings.Join(args, " "), err)
	}
	return out.String()
}

// `aiplex agents` manages OAuth agent registrations. Its help says so and
// names the commands for the other things called agents (docs/naming.md).
func TestAgentsHelpSaysOAuthRegistrationsAndNamesTheOtherAgents(t *testing.T) {
	help := helpOutput(t, "agents")
	for _, want := range []string{
		"OAuth agent registration",
		"aiplex a2a shared",
		"aiplex a2a agents",
		"aiplex a2a connections",
		"aiplex who agent",
		"aiplex list agents",
	} {
		if !strings.Contains(help, want) {
			t.Errorf("aiplex agents --help does not mention %q:\n%s", want, help)
		}
	}
	// The one-line description in `aiplex --help` qualifies it as well.
	if top := helpOutput(t); !strings.Contains(top, "Manage OAuth agent registrations") {
		t.Errorf("aiplex --help does not describe agents as OAuth agent registrations:\n%s", top)
	}
	for _, args := range [][]string{{"agents", "register"}, {"agents", "delete"}, {"list", "agents"}, {"get", "agent"}} {
		if help := helpOutput(t, args...); !strings.Contains(help, "OAuth agent registration") {
			t.Errorf("aiplex %s --help does not say it is about an OAuth agent registration:\n%s", strings.Join(args, " "), help)
		}
	}
}

// A manifest's agents are OAuth agent registrations, not deployed or shared
// agents.
func TestApplyHelpSaysManifestAgentsAreOAuthRegistrations(t *testing.T) {
	help := helpOutput(t, "apply")
	for _, want := range []string{"agents are OAuth agent registrations", "plane a2aplex", "aiplex a2a shared"} {
		if !strings.Contains(help, want) {
			t.Errorf("aiplex apply --help does not mention %q:\n%s", want, help)
		}
	}
}

// `quota balance` reads a budget counter by key; a saved budget's ID is not a
// key. Its help says where keys come from and points to `budgets get`.
func TestQuotaBalanceHelpSaysKeyIsNotASavedBudgetID(t *testing.T) {
	help := helpOutput(t, "quota", "balance")
	for _, want := range []string{"aiplex quota inventory budgets", "not a saved budget", "aiplex budgets get <id>"} {
		if !strings.Contains(help, want) {
			t.Errorf("aiplex quota balance --help does not mention %q:\n%s", want, help)
		}
	}
	if strings.Contains(help, "quota balance team-eng") {
		t.Error("aiplex quota balance --help still shows a saved-budget-like ID as the key")
	}
}

// docs/naming.md defines the identity, tenancy, funding and agent terms the
// CLI and the guides use, so removing one fails here.
func TestNamingGlossaryDefinesTenancyFundingAndAgentTerms(t *testing.T) {
	raw, err := os.ReadFile("../../docs/naming.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(raw)
	for _, term := range []string{
		"Tenant", "Home tenant", "Identity pool", "Group",
		"Funding account", "Payer", "Budget", "Policy budget",
		"OAuth agent registration", "Shared agent",
	} {
		if !strings.Contains(doc, "| **"+term+"** |") {
			t.Errorf("docs/naming.md has no glossary row for %q", term)
		}
	}
	if !strings.Contains(doc, "| `aiplex agents`, `aiplex a2a shared`, `aiplex a2a agents`, `aiplex a2a connections`, `aiplex who agent` |") {
		t.Error("docs/naming.md does not tell the agent commands apart in Names that are easy to confuse")
	}
}
