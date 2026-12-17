package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func listCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List resources",
	}

	cmd.AddCommand(listInstancesCmd(), listAgentsCmd(), listDelegationsCmd(), listDenialsCmd())
	return cmd
}

// listSnapshots owns the polling and output contract for all non-cursor
// lists. Use one YAML encoder to delimit successive documents. Machine output
// and redirected tables must never contain screen controls or progress text.
func listSnapshots[T any](cmd *cobra.Command, watch bool, fetch func(*aiplex.Client) ([]T, error), table func(io.Writer, []T)) (result error) {
	ctx, out := cmd.Context(), cmd.OutOrStdout()
	file, ok := out.(*os.File)
	interactive := watch && !machineOutput() && ok && term.IsTerminal(file.Fd()) && os.Getenv("TERM") != "dumb"
	var encode func(any) error
	switch output {
	case "json":
		encode = newJSONEncoder(out).Encode
	case "yaml":
		stream := newYAMLEncoder(out)
		defer func() {
			if err := stream.Close(); result == nil {
				result = err
			}
		}()
		encode = stream.Encode
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		items, err := fetch(newClient())
		if err != nil {
			return err
		}
		if encode != nil {
			if err := encode(items); err != nil {
				return err
			}
		} else {
			// Table renderers issue many small writes. Flush once per
			// snapshot and stop polling if the output is no longer open.
			w := bufio.NewWriter(out)
			table(w, items)
			if err := w.Flush(); err != nil {
				return err
			}
		}
		if !watch {
			return nil
		}
		if interactive {
			if _, err := fmt.Fprintln(out, "\n--- refreshing in 5s (ctrl-c to stop) ---"); err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
		if interactive {
			if _, err := fmt.Fprint(out, "\033[H\033[2J"); err != nil {
				return err
			}
		}
	}
}

func listInstancesCmd() *cobra.Command {
	var plane string
	var sortBy string
	var watch bool

	cmd := &cobra.Command{
		Use:     "instances",
		Aliases: []string{"inst", "i"},
		Short:   "List deployed instances",
		RunE: func(cmd *cobra.Command, args []string) error {
			return listSnapshots(cmd, watch, func(c *aiplex.Client) ([]aiplex.Instance, error) {
				list, err := c.ListInstances(cmd.Context(), &aiplex.ListInstancesOpts{Plane: plane})
				if err != nil {
					return nil, fmt.Errorf("list instances: %w", err)
				}
				if sortBy != "" {
					sortInstances(list, sortBy)
				}
				return list, nil
			}, func(out io.Writer, list []aiplex.Instance) {
				t := newTable(keyCol("ID"), col("PLANE"), col("TEMPLATE"), col("STATUS"), col("OWNER"))
				for _, inst := range list {
					t.add(inst.ID, inst.Plane, inst.TemplateID, inst.Status, inst.Owner)
				}
				t.render(out)
				_, _ = fmt.Fprintf(out, "\n%d instance(s)\n", len(list))
			})
		},
	}
	cmd.Flags().StringVarP(&plane, "plane", "p", "", "Filter by plane")
	cmd.Flags().StringVar(&sortBy, "sort-by", "", "Sort results by field (id, plane, status, owner)")
	cmd.Flags().BoolVarP(&watch, "watch", "w", false, "Watch for changes (refresh every 5s)")
	return cmd
}

func sortInstances(list []aiplex.Instance, field string) {
	field = strings.ToLower(field)
	sort.Slice(list, func(i, j int) bool {
		switch field {
		case "plane":
			return list[i].Plane < list[j].Plane
		case "status":
			return list[i].Status < list[j].Status
		case "owner":
			return list[i].Owner < list[j].Owner
		default: // "id" or unknown
			return list[i].ID < list[j].ID
		}
	})
}

func listAgentsCmd() *cobra.Command {
	var sortBy string
	var watch bool

	cmd := &cobra.Command{
		Use:     "agents",
		Aliases: []string{"agent", "a"},
		Short:   "List OAuth agent registrations",
		RunE: func(cmd *cobra.Command, args []string) error {
			return listSnapshots(cmd, watch, func(c *aiplex.Client) ([]aiplex.Agent, error) {
				list, err := c.ListAgents(cmd.Context())
				if err != nil {
					return nil, fmt.Errorf("list agents: %w", err)
				}
				if sortBy != "" {
					sortAgents(list, sortBy)
				}
				return list, nil
			}, func(out io.Writer, list []aiplex.Agent) {
				t := newTable(keyCol("CLIENT_ID"), col("NAME"), col("AUTH"), col("STATUS"), col("SCOPES"))
				for _, a := range list {
					t.add(a.ClientID, a.DisplayName, a.AuthMethod, a.Status, strings.Join(a.AllowedScopes, ", "))
				}
				t.render(out)
				_, _ = fmt.Fprintf(out, "\n%d agent(s)\n", len(list))
			})
		},
	}
	cmd.Flags().StringVar(&sortBy, "sort-by", "", "Sort results by field (client_id, name, status)")
	cmd.Flags().BoolVarP(&watch, "watch", "w", false, "Watch for changes (refresh every 5s)")
	return cmd
}

func sortAgents(list []aiplex.Agent, field string) {
	field = strings.ToLower(field)
	sort.Slice(list, func(i, j int) bool {
		switch field {
		case "name":
			return list[i].DisplayName < list[j].DisplayName
		case "status":
			return list[i].Status < list[j].Status
		default: // "client_id" or unknown
			return list[i].ClientID < list[j].ClientID
		}
	})
}

func listDelegationsCmd() *cobra.Command {
	var sortBy, agent, cursor string
	var watch bool
	var limit int

	cmd := &cobra.Command{
		Use:     "delegations",
		Aliases: []string{"del", "d"},
		Short:   "List recent A2A delegations (same as: aiplex a2a delegations list)",
		RunE: func(cmd *cobra.Command, args []string) error {
			opts := aiplex.ListDelegationsOptions{AgentID: agent, Cursor: cursor}
			if cmd.Flags().Changed("limit") {
				if limit < 1 || limit > 1000 {
					return usageError("--limit must be between 1 and 1000")
				}
				opts.Limit = limit
			}
			if cmd.Flags().Changed("cursor") {
				if watch {
					return usageError("--watch cannot be combined with --cursor")
				}
				return runListDelegationsPage(cmd, opts, sortBy)
			}
			return listSnapshots(cmd, watch, func(c *aiplex.Client) ([]aiplex.Delegation, error) {
				list, err := c.ListDelegationsWithOptions(cmd.Context(), opts)
				if err != nil {
					return nil, a2aErr("list delegations", err)
				}
				if sortBy != "" {
					sortDelegations(list, sortBy)
				}
				return list, nil
			}, func(out io.Writer, list []aiplex.Delegation) {
				delegationTable(list).render(out)
				writeDelegationFooter(out, len(list), opts.Limit)
			})
		},
	}
	cmd.Flags().StringVar(&sortBy, "sort-by", "", "Sort results by field (id, caller, callee, status, task)")
	cmd.Flags().BoolVarP(&watch, "watch", "w", false, "Watch for changes (refresh every 5s)")
	cmd.Flags().StringVar(&agent, "agent", "", "Only delegations where this agent is the caller or callee")
	cmd.Flags().IntVar(&limit, "limit", 0, "How many of the most recent to list (1-1000; the API's default is 50)")
	cmd.Flags().StringVar(&cursor, "cursor", "", "Continue from the next_cursor of a previous page (pass --cursor '' for page 1 with a cursor)")
	return cmd
}

func runListDelegationsPage(cmd *cobra.Command, opts aiplex.ListDelegationsOptions, sortBy string) error {
	page, err := newClient().ListDelegationsPage(cmd.Context(), opts)
	if err != nil {
		return a2aErr("list delegations", err)
	}
	if sortBy != "" {
		sortDelegations(page.Delegations, sortBy)
	}
	if spStructured(cmd, page) {
		return nil
	}
	out := cmd.OutOrStdout()
	delegationTable(page.Delegations).render(out)
	_, _ = fmt.Fprintf(out, "\n%d delegation(s)\n", len(page.Delegations))
	if page.NextCursor != "" {
		_, _ = fmt.Fprintf(out, "Continue with: %s\n", listContinueCommand("aiplex list delegations", cmd, []string{"agent", "limit", "sort-by"}, page.NextCursor))
	}
	_, _ = fmt.Fprintln(out, delegationCaveat)
	return nil
}

func sortDelegations(list []aiplex.Delegation, field string) {
	field = strings.ToLower(field)
	sort.Slice(list, func(i, j int) bool {
		switch field {
		case "caller":
			return list[i].CallerAgentID < list[j].CallerAgentID
		case "callee":
			return list[i].CalleeAgentID < list[j].CalleeAgentID
		case "status":
			return list[i].Status < list[j].Status
		case "task":
			return list[i].TaskType < list[j].TaskType
		default: // "id" or unknown
			return list[i].ID < list[j].ID
		}
	})
}

func listDenialsCmd() *cobra.Command {
	var sortBy, cursor string
	var watch bool
	var limit int

	cmd := &cobra.Command{
		Use:     "denials",
		Aliases: []string{"deny"},
		Short:   "List policy denials",
		Long: `List recent authorization denials: those the gateway's authz sidecar reports
(when it is deployed and configured) and those the API records itself. Each row
has the trace id of the refused request when the caller sent a traceparent.
Denials are deployment-wide and need the admin role. Pass --cursor '' to start
cursor pagination and receive next_cursor for older pages.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts := aiplex.ListPolicyDenialsOptions{Cursor: cursor}
			if cmd.Flags().Changed("limit") {
				if limit < 1 || limit > 1000 {
					return usageError("--limit must be between 1 and 1000")
				}
				opts.Limit = limit
			}
			if cmd.Flags().Changed("cursor") {
				if watch {
					return usageError("--watch cannot be combined with --cursor")
				}
				return runListDenialsPage(cmd, opts, sortBy)
			}
			return listSnapshots(cmd, watch, func(c *aiplex.Client) ([]aiplex.PolicyDenial, error) {
				list, err := c.ListPolicyDenialsWithOptions(cmd.Context(), opts)
				if err != nil {
					return nil, fmt.Errorf("list denials: %w", err)
				}
				if sortBy != "" {
					sortDenials(list, sortBy)
				}
				return list, nil
			}, func(out io.Writer, list []aiplex.PolicyDenial) {
				renderDenialsTable(out, list)
				writePageNote(out, len(list), opts.Limit, "denial")
			})
		},
	}
	cmd.Flags().StringVar(&sortBy, "sort-by", "", "Sort results by field (id, plane, agent, action, time)")
	cmd.Flags().BoolVarP(&watch, "watch", "w", false, "Watch for changes (refresh every 5s)")
	cmd.Flags().IntVar(&limit, "limit", 0, "How many of the most recent to list (1-1000; the API's default is 50)")
	cmd.Flags().StringVar(&cursor, "cursor", "", "Continue from the next_cursor of a previous page (pass --cursor '' for page 1 with a cursor)")
	return cmd
}

func runListDenialsPage(cmd *cobra.Command, opts aiplex.ListPolicyDenialsOptions, sortBy string) error {
	page, err := newClient().ListPolicyDenialsPage(cmd.Context(), opts)
	if err != nil {
		return fmt.Errorf("list denials: %w", err)
	}
	if sortBy != "" {
		sortDenials(page.Denials, sortBy)
	}
	if spStructured(cmd, page) {
		return nil
	}
	out := cmd.OutOrStdout()
	renderDenialsTable(out, page.Denials)
	_, _ = fmt.Fprintf(out, "\n%d denial(s)\n", len(page.Denials))
	if page.NextCursor != "" {
		_, _ = fmt.Fprintf(out, "Continue with: %s\n", listContinueCommand("aiplex list denials", cmd, []string{"limit", "sort-by"}, page.NextCursor))
	}
	return nil
}

func renderDenialsTable(out io.Writer, list []aiplex.PolicyDenial) {
	headers := []string{"ID", "PLANE", "AGENT", "ACTION", "REASON", "TIME", "TRACE"}
	rows := make([][]string, 0, len(list))
	for _, d := range list {
		ts := d.Timestamp.Format("15:04:05")
		trace := d.TraceID
		if trace == "" {
			trace = "-"
		}
		rows = append(rows, []string{
			d.ID, d.Plane, d.AgentID, d.Action, d.Reason, ts, trace,
		})
	}
	spTable(out, headers, rows)
}

func listContinueCommand(prefix string, cmd *cobra.Command, flags []string, next string) string {
	parts := []string{prefix}
	for _, name := range flags {
		if f := cmd.Flags().Lookup(name); f != nil && f.Changed {
			parts = append(parts, "--"+name, shellQuoteArg(f.Value.String()))
		}
	}
	parts = append(parts, "--cursor", shellQuoteArg(next))
	return strings.Join(parts, " ")
}

func sortDenials(list []aiplex.PolicyDenial, field string) {
	field = strings.ToLower(field)
	sort.Slice(list, func(i, j int) bool {
		switch field {
		case "plane":
			return list[i].Plane < list[j].Plane
		case "agent":
			return list[i].AgentID < list[j].AgentID
		case "action":
			return list[i].Action < list[j].Action
		case "time":
			return list[i].Timestamp.Before(list[j].Timestamp)
		default: // "id" or unknown
			return list[i].ID < list[j].ID
		}
	})
}
