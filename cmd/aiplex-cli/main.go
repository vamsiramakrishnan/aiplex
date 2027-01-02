package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/cliconfig"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func init() {
	// Add mise shims to PATH so exec.Command finds mise-managed tools
	// (terraform, helm, kubectl, etc.) without requiring `eval "$(mise activate bash)"`
	home, _ := os.UserHomeDir()
	if home != "" {
		shims := filepath.Join(home, ".local", "share", "mise", "shims")
		if _, err := os.Stat(shims); err == nil {
			os.Setenv("PATH", shims+":"+os.Getenv("PATH"))
		}
	}
}

var (
	apiURL string
	token  string
	output string
)

// newClient builds an SDK client for the resolved target (see target.go).
func newClient() *aiplex.Client {
	return clientForTarget(resolveTarget())
}

// Multi-step commands use one target even if the saved context changes.
func clientForTarget(t target) *aiplex.Client {
	debugf("API %s (from %s), token from %s", t.URL, t.URLSource, orNone(t.TokenSource))
	c := aiplex.NewClient(t.URL)
	if t.Token != "" {
		c.SetToken(t.Token)
	}
	if isLoopbackURL(t.URL) && c.HTTPClient != nil {
		base := c.HTTPClient.Transport
		if base == nil {
			base = http.DefaultTransport
		}
		c.HTTPClient.Transport = &writeRecorder{base: base, url: t.URL}
	}
	return c
}

func orNone(s string) string {
	if s == "" {
		return "nowhere"
	}
	return s
}

// Command groups for `aiplex --help`, by what a person is trying to do.
var commandGroups = []*cobra.Group{
	{ID: "agents", Title: "Agents:"},
	{ID: "models", Title: "Models:"},
	{ID: "tools", Title: "Tools:"},
	{ID: "harnesses", Title: "Harnesses:"},
	{ID: "start", Title: "Get started:"},
	{ID: "access", Title: "Access and identity:"},
	{ID: "usage", Title: "Usage and quota:"},
	{ID: "operate", Title: "Operate:"},
}

// groupOf assigns each top-level command to a help group.
var groupOf = map[string]string{
	"dev": "start", "join": "start", "login": "start", "auth": "start", "logout": "start", "whoami": "start", "config": "start", "ctx": "start",
	"doctor": "start", "health": "start", "init": "start", "quickstart": "start", "version": "start",
	"access-points": "access", "policies": "access", "approvals": "access", "connect": "harnesses", "clients": "harnesses", "mdm": "harnesses", "fleet": "harnesses", "who": "access",
	"llm": "models", "voice": "models",
	"mcp": "tools", "tools": "tools", "tool-auth": "tools", "skills": "tools",
	"agents": "agents", "a2a": "agents", "identity": "access", "iam": "access", "tenants": "access", "org": "operate",
	"sandboxes": "usage", "requests": "usage", "inspection": "operate", "usage": "usage", "quota": "usage", "hooks": "usage", "budgets": "usage", "me": "usage", "top-ups": "usage",
	"platform": "operate", "upgrade": "operate", "infra": "operate", "native": "operate", "resources": "operate",
	"modules": "operate", "apply": "operate", "export": "operate", "import": "operate", "db": "operate", "envoylite": "operate", "validate": "operate", "deploy": "operate", "undeploy": "operate",
	"list": "operate", "get": "operate", "catalog": "operate", "marketplace": "operate", "memory": "operate", "attestations": "operate", "logs": "operate", "runs": "operate",
	"audit": "operate", "alerts": "operate", "egress": "operate",
	"status": "operate", "serve": "operate", "tui": "operate", "console": "operate",
}

// newRootCmd builds the whole command tree. Building it never contacts the
// server, so --help and completion of command names work offline.
func newRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:   "aiplex",
		Short: "Set AI quotas once. Use them across providers.",
		Long: `Set AI quotas once. Use them across providers.

Use one control plane for managed and self-hosted AI. Route calls to
models, MCP tools and agents. Keep provider keys on the server and
trace usage to each caller.

Give a team $500 a month, a developer 100 requests an hour and a CI agent
10 calls a minute. Limits apply to calls routed through AIPlex.

Try a one-request limit locally with mock services. The second call should
fail with QUOTA_BUDGET_EXHAUSTED while the team still has quota.

  aiplex dev --detach --quota --no-default-origins
  aiplex budgets create personal --user developer@localhost --unit requests --amount 1 --window rolling --hours 1
  aiplex dev try
  aiplex dev try
  aiplex budgets status personal
  aiplex budgets status dev-team-daily
  aiplex dev stop`,
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			switch output {
			case "table", "wide", "json", "yaml":
			case "":
				output = "table"
			default:
				return usageError(fmt.Sprintf("--output %q is not a format", output), "Use one of: table, wide, json, yaml")
			}
			applyColorPolicy()
			// Each invocation starts from the saved selection, including
			// successive commands in a process that embeds the CLI.
			cliconfig.SetContextOverride("")
			// The Hub report must also work on an unenrolled device with a
			// stale AIPlex context. It has no AIPlex target to resolve.
			if cmd.Name() == "doctor" {
				if voice, _ := cmd.Flags().GetBool("voice"); voice {
					return nil
				}
			}
			name := contextFlag
			if name == "" && cmd.Flags().Lookup("context") == cmd.Root().PersistentFlags().Lookup("context") {
				name = os.Getenv("AIPLEX_CONTEXT")
			}
			if name != "" && cmd.Flags().Lookup("context") == cmd.Root().PersistentFlags().Lookup("context") {
				// The offline checker reports stale selections in its own
				// structured output. Other commands must reject them here.
				if cmd.Annotations[checksContextAnnotation] == "true" {
					cliconfig.SetContextOverride(name)
					return nil
				}
				// Selecting a context can precede a read-only command on a fresh laptop.
				restore := cliconfig.SetReadOnly()
				cfg, err := cliconfig.Load()
				restore()
				if err != nil {
					return err
				}
				if _, ok := cfg.Contexts[name]; !ok {
					names := contextNames(cfg)
					hints := []string{"List contexts with: aiplex config show"}
					if contextFlag == "" {
						hints = []string{"Unset AIPLEX_CONTEXT, then list contexts with: aiplex config show"}
					}
					if near := nearest(name, names); len(near) > 0 {
						hints = append([]string{"Did you mean: " + strings.Join(near, ", ")}, hints...)
					}
					return newCLIError(exitUsage, fmt.Sprintf("context %q does not exist", name), hints...)
				}
				cliconfig.SetContextOverride(name)
			}
			return nil
		},
	}
	root.SetHelpTemplate(root.HelpTemplate() + "\n" + exitCodesHelp + "\n")
	root.CompletionOptions.HiddenDefaultCmd = true

	pf := root.PersistentFlags()
	pf.StringVar(&apiURL, "url", "", "AIPlex API URL (env: AIPLEX_URL)")
	pf.StringVar(&token, "token", "", "Bearer token (env: AIPLEX_TOKEN)")
	pf.StringVar(&contextFlag, "context", "", "Use this CLI context for one command (env: AIPLEX_CONTEXT)")
	pf.StringVarP(&output, "output", "o", "table", "Output format: table, wide (every column, untruncated), json or yaml")
	pf.BoolVar(&noColorFlag, "no-color", false, "Disable colour (also: NO_COLOR=1)")
	pf.BoolVar(&debug, "debug", false, "Show debug output, including raw API errors")
	root.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		return &cliError{msg: err.Error(), hints: usageHints(c), code: exitUsage, err: err}
	})

	root.AddGroup(commandGroups...)
	// Listed in this order within each help group (sorting is off).
	cobra.EnableCommandSorting = false
	root.AddCommand(
		devCmd(), joinCmd(), loginCmd(), logoutCmd(), authCmd(), whoamiCmd(), configCmd(), ctxCmd(), doctorCmd(), healthCmd(),
		versionCmd(), initCmd(), quickstartCmd(), voiceCmd(),
		accessPointsCmd(), policiesCmd(), approvalsCmd(), connectCmd(), mdmCmd(), fleetCmd(), whoCmd(),
		mcpCmd(), toolsCmd(), toolAuthCmd(),
		agentsCmd(), identityCmd(), iamCmd(), tenantsCmd(), orgCmd(),
		usageCmd(), requestsCmd(), quotaCmd(), budgetsCmd(), sandboxesCmd(), hooksCmd(), meCmd(), topUpsCmd(),
		statusCmd(), resourcesCmd(), applyCmd(), exportCmd(), importCmd(), dbCmd(), envoyliteCmd(), validateCmd(), modulesCmd(), platformCmd(), upgradeCmd(),
		infrastructureCmd(), nativeCmd(), catalogCmd(), marketplaceCmd(), memoryCmd(), attestationsCmd(), deployCmd(), undeployCmd(), listCmd(), getCmd(),
		logsCmd(), runsCmd(), auditCmd(), alertsCmd(), egressCmd(), serveCmd(), consoleCmd(), tuiCmd(),
		completionCmd(),
	)
	registerModuleCommands(root)
	for _, c := range root.Commands() {
		if g, ok := groupOf[c.Name()]; ok {
			c.GroupID = g
		}
	}
	applyShortDescriptions(root)
	applyVerbAliases(root)
	applyExamples(root)
	registerCompletions(root)
	confirmDestructive(root)
	rejectUnknownSubcommands(root)
	return root
}

func main() {
	root := newRootCmd()
	cmd, err := root.ExecuteC()
	if err != nil {
		var args []string
		if cmd != nil {
			args = cmd.Flags().Args()
		}
		os.Exit(reportError(os.Stderr, cmd, args, err))
	}
}
