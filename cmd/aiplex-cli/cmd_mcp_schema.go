package main

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/mcpregistry"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func mcpConnSchemaCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "schema <id>",
		Short: "Show the tools quarantined because their schema drifted",
		Long: `With schema_pin in enforce mode, a tools/list that sees a changed tool schema
quarantines the tool: its calls are refused until an administrator accepts a
digest with accept-schema.`,
		Example: "  aiplex mcp connections schema docs\n  aiplex mcp connections schema docs -o json",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			q, err := newClient().GetToolSchemaQuarantine(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("read tool schema quarantine: %w", err)
			}
			if spStructured(cmd, q) {
				return nil
			}
			printSchemaQuarantine(cmd.OutOrStdout(), args[0], q)
			return nil
		},
	}
}

func mcpConnAcceptSchemaCmd() *cobra.Command {
	var yes bool
	var digest string
	cmd := &cobra.Command{
		Use:     "accept-schema <id> <tool> --digest sha256:<hex>",
		Short:   "Accept a schema digest for a quarantined tool (administrator)",
		Example: "  aiplex mcp connections accept-schema docs search --digest sha256:<hex> --yes",
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, tool := args[0], args[1]
			question := fmt.Sprintf("Pin %s for tool %s of tool connection %s and allow its calls again?",
				mcpregistry.Safe(digest, 80), mcpregistry.Safe(tool, 1024), id)
			if err := confirmWith(cmd, yes, question, "this allows calls to a changed tool", "cancelled; nothing was accepted"); err != nil {
				return err
			}
			q, err := newClient().AcceptToolSchema(cmd.Context(), id, tool, digest)
			if err != nil {
				return fmt.Errorf("accept tool schema: %w", err)
			}
			if spStructured(cmd, q) {
				return nil
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Accepted the digest for tool %s.\n", mcpregistry.Safe(tool, 1024))
			printSchemaQuarantine(cmd.OutOrStdout(), id, q)
			return nil
		},
	}
	cmd.Flags().StringVar(&digest, "digest", "", "Digest to pin: the observed one, or the current pin to keep it (required)")
	_ = cmd.MarkFlagRequired("digest")
	addYesFlag(cmd, &yes)
	return cmd
}

// printSchemaQuarantine prints one block per tool, so that digests are never
// cut to fit a table. Tool names come from the tool server.
func printSchemaQuarantine(w io.Writer, id string, q *aiplex.ToolSchemaQuarantine) {
	out := &strings.Builder{}
	defer func() { _, _ = io.WriteString(w, out.String()) }()
	if len(q.Tools) == 0 && !q.All {
		fmt.Fprintf(out, "No quarantined tools on tool connection %s.\n", id)
		return
	}
	if q.All {
		fmt.Fprintf(out, "All: every tool of tool connection %s is quarantined (too many tools drifted).\n", id)
	}
	for _, name := range slices.Sorted(maps.Keys(q.Tools)) {
		entry := q.Tools[name]
		fmt.Fprintf(out, "%s\n", mcpregistry.Safe(name, 1024))
		fmt.Fprintf(out, "  Kind:     %s\n", spDash(mcpregistry.Safe(entry.Kind, 40)))
		fmt.Fprintf(out, "  Expected: %s\n", spDash(mcpregistry.Safe(entry.ExpectedDigest, 80)))
		fmt.Fprintf(out, "  Actual:   %s\n", spDash(mcpregistry.Safe(entry.ActualDigest, 80)))
	}
	if len(q.Tools) > 0 {
		fmt.Fprintf(out, "Accept one with: aiplex mcp connections accept-schema %s <tool> --digest <sha256:...>\n", id)
	}
}
