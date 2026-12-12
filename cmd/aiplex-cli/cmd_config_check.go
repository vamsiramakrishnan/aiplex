package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/internal/cliconfig"
)

// Keep the printable report separate from target, which contains the bearer.
type configCheck struct {
	OK             bool     `json:"ok"`
	Context        string   `json:"context"`
	ContextSource  string   `json:"context_source"`
	Managed        bool     `json:"managed"`
	URL            string   `json:"url"`
	URLSource      string   `json:"url_source"`
	TokenSource    string   `json:"token_source"`
	RecordedExpiry string   `json:"recorded_expiry,omitempty"`
	Problems       []string `json:"problems"`
	Next           string   `json:"next"`
}

const checksContextAnnotation = "aiplex.checksContext"

func configCheckCmd() *cobra.Command {
	return &cobra.Command{
		Use:         "check",
		Annotations: map[string]string{checksContextAnnotation: "true"},
		Short:       "Check the effective API URL and token source offline",
		Long: `Explain which context, API URL and token source a command would use.
Reads local and managed settings without contacting the API, refreshing
credentials, printing tokens or writing files. Use whoami to verify access.`,
		Example: "  aiplex config check\n  aiplex --context prod config check -o json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			restore := cliconfig.SetReadOnly()
			defer restore()
			report := inspectConfig()
			if err := report.write(cmd.OutOrStdout()); err != nil {
				return err
			}
			if !report.OK {
				return usageError("configuration check failed")
			}
			return nil
		},
	}
}

// Reject ambiguous targets without quoting the input. URL parse errors can
// contain the full input, including pasted credentials or signed query strings.
func validAPIBase(raw string) bool {
	u, err := validateProxyTargetURL(raw)
	if err != nil || strings.ContainsAny(raw, "?#") || strings.IndexFunc(raw, unicode.IsSpace) != -1 || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if p := u.Port(); p != "" {
		port, err := strconv.ParseUint(p, 10, 16)
		if err != nil || port == 0 {
			return false
		}
	}
	return true
}

const apiBaseHint = "Use an HTTPS base URL or loopback HTTP, without credentials, a query or a fragment."

func inspectConfig() configCheck {
	r := configCheck{Problems: []string{}, Next: "aiplex doctor --client"}
	cfg, err := cliconfig.Load()
	if err != nil {
		r.Problems = append(r.Problems, "Cannot read the CLI configuration.")
		r.Next = "Check ~/.aiplex/config.json for invalid JSON or missing context settings."
		return r
	}
	t, credErr := resolveConfigTarget(cfg, false)
	r.Context, r.URLSource, r.TokenSource = t.Context, t.URLSource, t.TokenSource
	r.Managed = cfg.IsInherited(t.Context)
	switch {
	case contextFlag != "":
		r.ContextSource = "--context"
	case cliconfig.ContextOverride() != "":
		r.ContextSource = "AIPLEX_CONTEXT"
	case t.Context != "":
		r.ContextSource = "current_context"
	}
	if validAPIBase(t.URL) {
		r.URL = t.URL
	} else {
		r.Problems = append(r.Problems, "Invalid API URL from "+t.URLSource+". "+apiBaseHint)
	}
	ctx, _ := cfg.Current()
	switch {
	case t.Context != "" && ctx == nil:
		r.Problems = append(r.Problems, "Selected context is missing. Select an existing context with aiplex ctx <name>.")
		r.Next = "aiplex config show"
		if r.ContextSource == "AIPLEX_CONTEXT" {
			r.Next = "unset AIPLEX_CONTEXT && aiplex config show"
		}
	case t.URLSource == "default":
		r.Problems = append(r.Problems, "No API URL configured. Start a local API or set a remote context with aiplex config set-context <name> --url <url>.")
		r.Next = "aiplex dev --detach"
	case r.URL == "":
		r.Next = "Correct the API URL and rerun aiplex config check."
	case ctx != nil && !matchesContextURL(ctx, t.URL) && t.TokenSource == "":
		r.Problems = append(r.Problems, t.URLSource+" overrides the context URL. Stored credentials will be skipped.")
		r.Next = "Remove --url or unset AIPLEX_URL, or provide credentials for the selected API."
	case credErr != nil:
		r.Problems = append(r.Problems, "Cannot read credentials for the selected context.")
		r.Next = "Check ~/.aiplex/credentials.json and its file permissions."
	case t.TokenSource == "" && t.Context != "":
		r.Next = "aiplex login --context " + shellQuoteArg(t.Context)
		if isLoopbackURL(t.URL) {
			r.Next = "aiplex dev --detach"
		}
	}
	if r.Next == "aiplex doctor --client" && contextFlag != "" {
		r.Next = "aiplex --context " + shellQuoteArg(t.Context) + " doctor --client"
	}
	if !t.ExpiresAt.IsZero() {
		r.RecordedExpiry = t.ExpiresAt.UTC().Format(time.RFC3339)
	}
	r.OK = len(r.Problems) == 0
	return r
}

func (r configCheck) write(w io.Writer) error {
	switch output {
	case "json":
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(r)
	case "yaml":
		return writeYAMLViaJSON(w, r)
	}
	lines := []string{"Context:  none"}
	if r.Context != "" {
		managed := ""
		if r.Managed {
			managed = ", managed settings"
		}
		lines[0] = fmt.Sprintf("Context:  %s (%s%s)", r.Context, r.ContextSource, managed)
	}
	if r.URL != "" {
		lines = append(lines, fmt.Sprintf("API:      %s (from %s)", r.URL, r.URLSource))
	}
	lines = append(lines, "Token:    "+firstNonEmpty(r.TokenSource, "none"))
	if r.RecordedExpiry != "" {
		lines = append(lines, "Recorded expiry: "+r.RecordedExpiry)
	}
	for _, problem := range r.Problems {
		lines = append(lines, "[FAIL] "+problem)
	}
	lines = append(lines, "Next:     "+r.Next)
	_, err := io.WriteString(w, strings.Join(lines, "\n")+"\n")
	return err
}
