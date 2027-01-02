package main

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/cliconfig"
)

func configCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Manage CLI configuration and contexts",
		Long: `Manage named contexts for different AIPlex environments.

Each context stores a URL, GCP project, region, and domain.
Credentials are stored separately in ~/.aiplex/credentials.json.

Examples:
  aiplex config set-context dev --url http://localhost:8080
  aiplex config set-context prod --url https://aiplex.example.com --project my-gcp-project
  aiplex config use-context prod
  aiplex config show
  aiplex config check`,
	}

	cmd.AddCommand(
		configShowCmd(),
		configCheckCmd(),
		configSetContextCmd(),
		configUseContextCmd(),
		configDeleteContextCmd(),
		configCurrentCmd(),
	)
	return cmd
}

func configShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show",
		Short: "Show current configuration",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := cliconfig.Load()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}

			names := contextNames(cfg)
			for _, name := range names {
				ctx := cfg.Contexts[name]
				if ctx.URL != "" && !validAPIBase(ctx.URL) {
					// A hand-edited URL might contain credentials.
					ctx.URL = "[invalid URL]"
				}
			}
			if output == "yaml" {
				return writeYAMLViaJSON(cmd.OutOrStdout(), cfg)
			}
			if printStructured(cmd, cfg) {
				return nil
			}

			if len(cfg.Contexts) == 0 {
				fmt.Println("No contexts configured.")
				fmt.Println()
				fmt.Println("Get started:")
				fmt.Println("  aiplex init                                    # guided setup")
				fmt.Println("  aiplex config set-context dev --url http://localhost:8080  # manual")
				return nil
			}

			dir, _ := cliconfig.Dir()
			fmt.Printf("Config: %s/config.json\n", dir)
			fmt.Printf("Active: %s\n", cfg.CurrentContext)
			fmt.Println()

			headers := []string{"CONTEXT", "URL", "PROJECT", "REGION", "ACTIVE"}
			var rows [][]string
			for _, name := range names {
				ctx := cfg.Contexts[name]
				active := ""
				if name == cfg.CurrentContext {
					active = "*"
				}
				rows = append(rows, []string{
					name, ctx.URL, ctx.Project, ctx.Region, active,
				})
			}
			printTable(headers, rows)

			creds, err := cliconfig.LoadCredentials()
			if err != nil {
				fmt.Println("Cannot read stored credentials. Run aiplex config check for details.")
			} else {
				fmt.Println()
				for _, name := range names {
					if t := creds.GetToken(name); t != nil && t.AccessToken != "" {
						fmt.Printf("  %s: token stored (unverified)\n", name)
					} else {
						fmt.Printf("  %s: no credentials\n", name)
					}
				}
			}
			return nil
		},
	}
}

func configSetContextCmd() *cobra.Command {
	var (
		url     string
		project string
		region  string
		domain  string
		ap      string
	)

	cmd := &cobra.Command{
		Use:   "set-context <name>",
		Short: "Create or update a named context",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			cfg, err := cliconfig.Load()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}

			if name == "" || strings.TrimSpace(name) != name || strings.IndexFunc(name, unicode.IsControl) >= 0 {
				return usageError("context name cannot be empty or contain control characters or surrounding whitespace")
			}

			// Merge with existing if updating
			if existing, ok := cfg.Contexts[name]; ok {
				if !cmd.Flags().Changed("url") {
					url = existing.URL
				}
				if !cmd.Flags().Changed("project") {
					project = existing.Project
				}
				if !cmd.Flags().Changed("region") {
					region = existing.Region
				}
				if !cmd.Flags().Changed("domain") {
					domain = existing.Domain
				}
				if !cmd.Flags().Changed("access-point") {
					ap = existing.AccessPoint
				}
			}
			if ap != "" && !anvilAccessPoint.MatchString(ap) {
				return usageError("invalid --access-point", "Use the access point ID, for example: --access-point engineering")
			}

			if !validAPIBase(url) {
				return usageError("missing or invalid --url", apiBaseHint, "Example: aiplex config set-context prod --url https://aiplex.example.com")
			}
			url = strings.TrimRight(url, "/")
			if err := checkContextChange(cfg, name, url); err != nil {
				return err
			}
			cfg.SetContext(name, url, project, region, domain)
			cfg.Contexts[name].AccessPoint = ap
			if err := cfg.Save(); err != nil {
				return fmt.Errorf("save config: %w", err)
			}

			fmt.Printf("Context %q set and activated.\n", name)
			fmt.Printf("  URL:     %s\n", url)
			if project != "" {
				fmt.Printf("  Project: %s\n", project)
			}
			if region != "" {
				fmt.Printf("  Region:  %s\n", region)
			}
			if domain != "" {
				fmt.Printf("  Domain:  %s\n", domain)
			}
			if ap != "" {
				fmt.Printf("  Access point: %s\n", ap)
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&url, "url", "", "API base URL (required for a new context, HTTPS or loopback HTTP)")
	cmd.Flags().StringVar(&project, "project", "", "GCP project ID")
	cmd.Flags().StringVar(&region, "region", "", "GCP region")
	cmd.Flags().StringVar(&domain, "domain", "", "Custom domain")
	cmd.Flags().StringVar(&ap, "access-point", "", "Default access point ID for commands that need one (envoylite render); \"\" clears it")
	return cmd
}

func configUseContextCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "use-context <name>",
		Short: "Switch to a different context",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			cfg, err := cliconfig.Load()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}
			if _, ok := cfg.Contexts[name]; !ok {
				return fmt.Errorf("context %q not found — available: %v", name, contextNames(cfg))
			}
			cfg.UseContext(name)
			if err := cfg.Save(); err != nil {
				return fmt.Errorf("save config: %w", err)
			}
			fmt.Printf("Switched to context %q.\n", name)
			return nil
		},
	}
}

func configDeleteContextCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "delete-context <name>",
		Short: "Delete a named context",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			cfg, err := cliconfig.Load()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}
			if _, ok := cfg.Contexts[name]; !ok {
				return fmt.Errorf("context %q not found", name)
			}
			if cfg.IsInherited(name) {
				return usageError("this context is managed by your organization", "Remove its local credentials with: aiplex --context "+shellQuoteArg(name)+" logout")
			}
			// Never leave credentials behind for a future context with this name.
			creds, err := cliconfig.LoadCredentials()
			if err != nil {
				return fmt.Errorf("load credentials: %w", err)
			}
			if _, ok := creds.Tokens[name]; ok {
				if err := updateCredentials(func(c *cliconfig.Credentials) { delete(c.Tokens, name) }); err != nil {
					return fmt.Errorf("save credentials: %w", err)
				}
			}
			cfg.DeleteContext(name)
			if err := cfg.Save(); err != nil {
				return fmt.Errorf("save config: %w", err)
			}

			fmt.Printf("Deleted context %q.\n", name)
			return nil
		},
	}
}

func configCurrentCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "current-context",
		Short: "Show the active context name",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := cliconfig.Load()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}
			if cfg.CurrentContext == "" {
				fmt.Println(noContextMessage())
				return nil
			}
			fmt.Println(cfg.CurrentContext)
			return nil
		},
	}
}

func contextNames(cfg *cliconfig.Config) []string {
	names := make([]string, 0, len(cfg.Contexts))
	for n := range cfg.Contexts {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// Keep stored credentials associated with their deployment. A URL change
// needs a new context or an explicit logout before reusing the same name.
func checkContextChange(cfg *cliconfig.Config, name, url string) error {
	if matchesContextURL(cfg.Contexts[name], url) {
		return nil
	}
	creds, err := cliconfig.LoadCredentials()
	if err != nil {
		return fmt.Errorf("cannot check stored credentials before changing the API URL: %w", err)
	}
	if entry := creds.GetToken(name); entry != nil && (entry.AccessToken != "" || entry.RefreshToken != "") {
		return newCLIError(exitConflict, "cannot change the API URL while this context has stored credentials",
			"Choose a different context name or sign out first: aiplex --context "+shellQuoteArg(name)+" logout")
	}
	return nil
}

func ctxCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "ctx [name]",
		Short: "Switch context (shorthand for config use-context)",
		Long: `Switch to a named context. Without arguments, shows the current context.

Examples:
  aiplex ctx              # show current context
  aiplex ctx production   # switch to production`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := cliconfig.Load()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}

			if len(args) == 0 {
				if cfg.CurrentContext == "" {
					fmt.Println(noContextMessage())
				} else {
					fmt.Println(cfg.CurrentContext)
				}
				return nil
			}

			name := args[0]
			if _, ok := cfg.Contexts[name]; !ok {
				available := contextNames(cfg)
				hints := []string{"Available: " + spDash(strings.Join(available, ", "))}
				if near := nearest(name, available); len(near) > 0 {
					hints = append([]string{"Did you mean: " + strings.Join(near, ", ")}, hints...)
				}
				return newCLIError(exitUsage, fmt.Sprintf("context %q does not exist", name), hints...)
			}

			cfg.UseContext(name)
			if err := cfg.Save(); err != nil {
				return fmt.Errorf("save config: %w", err)
			}
			fmt.Printf("Switched to context %q\n", name)
			return nil
		},
	}
}

// noContextMessage explains what the CLI uses when no context is selected.
func noContextMessage() string {
	t := resolveTarget()
	return fmt.Sprintf("No context selected; the CLI uses %s (from %s).\nCreate one with: aiplex config set-context <name> --url <api-url>   (aiplex dev creates \"local\")", t.URL, t.URLSource)
}
