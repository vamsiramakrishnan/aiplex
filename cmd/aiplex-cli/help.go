package main

import "github.com/spf13/cobra"

// shortDescriptions are the one-line descriptions `aiplex --help` shows for
// top-level commands. Each says the outcome, not the mechanism.
var shortDescriptions = map[string]string{
	"dev":        "Start a local stack with a mock agent, models and MCP tools",
	"join":       "Connect Claude Code and Codex on this machine with the link you were sent",
	"login":      "Sign in to an AIPlex API and store the token for the current context",
	"logout":     "Forget the stored token for the current context",
	"whoami":     "Show which API and identity the CLI is using, and your roles",
	"config":     "Manage named contexts (API URL and credentials per environment)",
	"ctx":        "Switch to another context, or show the current one",
	"doctor":     "Diagnose your setup and say what to fix",
	"health":     "Check that the API and its components answer",
	"init":       "Set up AIPlex on a Google Cloud project (guided)",
	"quickstart": "Deploy AIPlex and an example workload to Google Cloud",
	"version":    "Show the CLI version, commit and whether the Console is built in",

	"access-points": "Create and manage access points: one URL with identity, access and quota",
	"approvals":     "Inspect and decide just-in-time step-up approval requests",
	"connect":       "Print an access point configuration for your coding harness or SDK",
	"clients":       "Register a coding harness or IDE and review its connection plan",
	"who":           "See every caller: how it signs in, what it can reach and its usage",

	"llm": "Connect model providers (surfaces), and inspect routes, batches and capacity",

	"mcp":       "Connect MCP servers, list their tools and call them through the gateway",
	"tools":     "Set a tool connection's credential type and which tools it allows",
	"tool-auth": "Authorize a downstream tool for yourself (OAuth sign-in to the tool)",
	"skills":    "Inspect skill servers and skill invocations",

	"agents":   "Manage OAuth agent registrations (not shared, deployed or connected agents)",
	"a2a":      "Invoke connected agents, discover A2A agents and inspect delegations",
	"identity": "Let people sign in with your corporate identity provider",
	"iam":      "Map identity-provider groups to roles (admin, deployer, viewer) with role bindings",

	"sandboxes": "Check sandbox capacity, set limits and reconcile outstanding leases",
	"usage":     "See what each request cost: records, totals and model prices",
	"quota":     "Inspect quota policy, balances, loans and admission decisions",

	"platform":     "Deploy, inspect or destroy the AIPlex platform on Google Cloud",
	"upgrade":      "Upgrade a deployed AIPlex platform",
	"infra":        "Review, execute and inspect saved infrastructure plans",
	"native":       "Read and apply native cloud governance plans",
	"resources":    "Low-level access to any resource kind (prefer the guided commands)",
	"modules":      "List the modules this API has enabled",
	"apply":        "Apply a declarative AIPlex configuration file",
	"export":       "Export tenant configuration as declarative JSON or YAML",
	"import":       "Restore a declarative tenant configuration bundle in dependency order",
	"db":           "Migrate AIPlex database state between SQLite and PostgreSQL",
	"validate":     "Check an AIPlex configuration file without applying it",
	"deploy":       "Deploy an instance from a catalog template",
	"undeploy":     "Remove a deployed instance",
	"list":         "List instances, agents, delegations or policy denials",
	"get":          "Show one instance, agent or delegation",
	"catalog":      "Browse templates you can deploy",
	"memory":       "Manage governed MemPlex namespaces, entries and search",
	"attestations": "Record, inspect and offline-verify workspace snapshot attestations",
	"logs":         "Stream logs from a deployed instance",
	"runs":         "Inspect and operate agent runs",
	"audit":        "Inspect, export and cryptographically verify tenant audit logs",
	"alerts":       "Manage alert webhooks and inspect supported alert event types",
	"egress":       "Evaluate and settle outbound proxy egress callouts",
	"status":       "Show a dashboard summary of the platform",
	"tui":          "Open an interactive terminal dashboard",
	"console":      "Serve the Console locally against the current context",
	"me":           "Inspect your personal budgets, usage and top-up requests",
	"top-ups":      "Review and decide self-service budget top-up requests",
}

func applyShortDescriptions(root *cobra.Command) {
	for _, c := range root.Commands() {
		if s, ok := shortDescriptions[c.Name()]; ok {
			c.Short = s
		}
	}
}
