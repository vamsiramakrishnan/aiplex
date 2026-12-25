package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func a2aCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "a2a",
		Short: "A2APlex — invoke agents, manage connections and read delegation history",
		Long: `A2APlex reaches agents two ways. Deployed A2A agents are listed with 'agents'
and 'card'. Cloud agents (Google, AWS, Foundry, Copilot Studio) are reached
through an agent connection, which pins the agent's endpoint and the identity
reference used to call it:

  aiplex resources apply agent-connection bedrock -f connection.yaml
  aiplex a2a connections list
  aiplex a2a invoke bedrock --operation invoke --payload '{"input":"hello"}'

Delegations are reported history: a record says that someone reported one agent
handing a task to another. The caller, callee and user it names are as reported
and not verified, and it does not show that the call happened or was authorized.
Only the reporter (reported_by) comes from a verified credential.`,
		Example: `  aiplex a2a agents
  aiplex a2a connections list
  aiplex a2a delegations list --agent research-agent`,
	}

	cmd.AddCommand(a2aAgentsCmd(), a2aDelegateCmd(), a2aCardCmd(), a2aInvokeCmd(), a2aDelegationsCmd(), a2aConnectionsCmd(), a2aSharedCmd())
	return cmd
}

func a2aAgentsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "agents",
		Short: "List running A2A agents",
		RunE: func(cmd *cobra.Command, args []string) error {
			c := newClient()
			cards, err := c.ListAgentCards(cmd.Context())
			if err != nil {
				return fmt.Errorf("list a2a agents: %w", err)
			}

			if spStructured(cmd, cards) {
				return nil
			}

			headers := []string{"INSTANCE", "NAME", "URL", "STATUS"}
			var rows [][]string
			for _, card := range cards {
				name := fmt.Sprintf("%v", card["name"])
				url := fmt.Sprintf("%v", card["url"])
				status := fmt.Sprintf("%v", card["status"])
				instID := fmt.Sprintf("%v", card["instance_id"])
				rows = append(rows, []string{instID, name, url, status})
			}
			printTable(headers, rows)
			fmt.Printf("\n%d A2A agent(s)\n", len(cards))
			if len(cards) == 0 {
				emptyInstancesHint(cmd.ErrOrStderr())
			}
			return nil
		},
	}
}

// a2aDelegateCmd preserves the historical spelling. "delegate" reads as if it
// hands work to the callee, so it is hidden from help and says, on stderr,
// that it only records reported history (docs/naming.md, Record).
func a2aDelegateCmd() *cobra.Command {
	cmd := a2aRecordDelegationCmd()
	cmd.Use = "delegate"
	cmd.Short = "Record delegation history (older spelling of delegations record)"
	cmd.Example = "  aiplex a2a delegations record --caller orchestrator --callee researcher --task research"
	cmd.Hidden = true
	record := cmd.RunE
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		legacyNote(cmd, `"aiplex a2a delegate"`, `"aiplex a2a delegations record"`,
			"It records reported delegation history; it does not invoke the callee.")
		return record(cmd, args)
	}
	return cmd
}

func a2aRecordDelegationCmd() *cobra.Command {
	var (
		caller   string
		callee   string
		taskType string
		userID   string
	)

	cmd := &cobra.Command{
		Use:     "record",
		Short:   "Record reported delegation history; does not invoke an agent",
		Example: "  aiplex a2a delegations record --caller orchestrator --callee researcher --task research",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c := newClient()

			d, err := c.RecordDelegation(cmd.Context(), &aiplex.RecordDelegationRequest{
				CallerAgentID: caller,
				CalleeAgentID: callee,
				TaskType:      taskType,
				UserID:        userID,
			})
			if err != nil {
				return fmt.Errorf("record delegation: %w", err)
			}

			if spStructured(cmd, d) {
				return nil
			}

			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Recorded delegation %s. No agent was invoked.\n", d.ID)
			fmt.Fprintf(out, "  Reported caller: %s\n", spDash(d.CallerAgentID))
			fmt.Fprintf(out, "  Reported callee: %s\n", spDash(d.CalleeAgentID))
			fmt.Fprintf(out, "  Task:            %s\n", spDash(d.TaskType))
			fmt.Fprintf(out, "  Status:          %s\n", spDash(d.Status))
			fmt.Fprintf(out, "  Reported by:     %s\n", delegationReporter(d.ReportedBy))
			return nil
		},
	}

	// The API checks these values for shape only; it does not verify that the
	// named agents or user exist, or that they took part.
	cmd.Flags().StringVar(&caller, "caller", "", "Caller agent ID as reported; not verified (required)")
	cmd.Flags().StringVar(&callee, "callee", "", "Callee agent ID as reported; not verified (required)")
	cmd.Flags().StringVarP(&taskType, "task", "t", "", "Task type as reported (required)")
	cmd.Flags().StringVarP(&userID, "user", "u", "", "User ID as reported; not verified")
	cmd.MarkFlagRequired("caller")
	cmd.MarkFlagRequired("callee")
	cmd.MarkFlagRequired("task")

	return cmd
}

func a2aCardCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "card <instance-id>",
		Short: "Get the Agent Card for a deployed A2A agent",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c := newClient()
			card, err := c.GetAgentCard(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("get agent card: %w", err)
			}

			if spStructured(cmd, card) {
				return nil
			}

			fmt.Printf("Agent Card: %s\n", card.Name)
			fmt.Printf("  URL:     %s\n", card.URL)
			fmt.Printf("  Version: %s\n", card.Version)
			fmt.Println("  Task Types:")
			for _, tt := range card.TaskTypes {
				fmt.Printf("    - %s: %s\n", tt.Type, tt.Description)
			}
			if len(card.AuthSchemes) > 0 {
				fmt.Println("  Auth Schemes:")
				for _, as := range card.AuthSchemes {
					fmt.Printf("    - %s\n", as.Scheme)
				}
			}
			return nil
		},
	}
}

const delegationCaveat = "Delegations are reported history, not proof: the caller, callee and user are as reported and not verified, and a record does not show that the call happened or was authorized. Reported by is the verified principal of the request that recorded it."

// delegationReporter shows reported_by, the one identity on a delegation that
// the API takes from a verified credential (the identity that created the
// record). The API leaves it empty when the record was made without one, as
// by the anonymous developer in development mode; that is unknown, not a
// reporter.
func delegationReporter(reportedBy string) string {
	if reportedBy == "" {
		return "unknown (no verified reporter on the record)"
	}
	return reportedBy + " (verified)"
}

// a2aErr turns a refusal the SDK made before sending (a malformed ID, a value
// out of range) into a usage error, and wraps everything else with the action.
func a2aErr(action string, err error) error {
	var in *aiplex.InputError
	if errors.As(err, &in) {
		return usageError(in.Message)
	}
	return fmt.Errorf("%s: %w", action, err)
}

const maxInvokeBytes = 1 << 20

// a2aPayload reads the invocation payload from --payload or --payload-file.
// The content is never put in an error message.
func a2aPayload(cmd *cobra.Command, inline, file string) (json.RawMessage, error) {
	inlineSet, fileSet := cmd.Flags().Changed("payload"), cmd.Flags().Changed("payload-file")
	switch {
	case inlineSet && fileSet:
		return nil, usageError("give the payload with --payload or --payload-file, not both")
	case !inlineSet && !fileSet:
		return nil, nil
	}
	var raw []byte
	if inlineSet {
		raw = []byte(inline)
	} else {
		var err error
		if file == "-" {
			raw, err = io.ReadAll(io.LimitReader(cmd.InOrStdin(), maxInvokeBytes+1))
		} else {
			var f *os.File
			if f, err = os.Open(file); err == nil {
				raw, err = io.ReadAll(io.LimitReader(f, maxInvokeBytes+1))
				_ = f.Close()
			}
		}
		if err != nil {
			return nil, usageError("cannot read the payload from " + file + ": " + shortIOError(err))
		}
	}
	if len(raw) > maxInvokeBytes {
		return nil, usageError("the payload is larger than the 1 MiB the API accepts")
	}
	if strings.TrimSpace(string(raw)) == "" {
		return nil, usageError("the payload is empty", "Leave --payload out to send no payload, or give a JSON value")
	}
	if !json.Valid(raw) {
		return nil, usageError("the payload is not valid JSON")
	}
	return json.RawMessage(raw), nil
}

func shortIOError(err error) string {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

func a2aInvokeCmd() *cobra.Command {
	var f struct {
		operation, session, payload, payloadFile, contentType, accept, qualifier, watermark, tags, accessPoint string
	}
	cmd := &cobra.Command{
		Use:   "invoke <connection> --operation <operation> [--access-point <ap>] [--payload '<json>' | --payload-file <file>|-]",
		Short: "Invoke the cloud agent behind an agent connection",
		Long: `Sends one invocation through the gateway to the agent an agent connection
points at, with the connection's identity reference. The reply is the provider's
own and is written to stdout as it arrives, so a streamed (server-sent events)
reply appears incrementally. The payload is sent as given and is not logged.

The operation is the provider's: 'invoke' for Google Agent Runtime and AWS
AgentCore Runtime, 'agent-responses' for Foundry agents, 'start-conversation'
and others for Copilot Studio. The caller needs the grant
a2a:agent:<connection>:<operation> (or an authorized share grant on the
connection when invoked through --access-point); without it the call is refused
(exit 3).

With -o json (or yaml) the whole reply is read first and printed as one object
with the HTTP status, content type, request id, upstream request id (when
present) and body.`,
		Example: `  aiplex a2a invoke bedrock --operation invoke --payload '{"input":"hello"}'
  aiplex a2a invoke bedrock --access-point local --operation invoke --payload '{"input":"hello"}'
  aiplex a2a invoke vertex --operation invoke --session s-1 --payload-file request.json
  echo '{"input":"hi"}' | aiplex a2a invoke bedrock --operation invoke --payload-file - -o json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if f.operation == "" {
				return usageError("--operation is required", "The operation depends on the provider; see: aiplex a2a invoke --help")
			}
			payload, err := a2aPayload(cmd, f.payload, f.payloadFile)
			if err != nil {
				return err
			}
			req := aiplex.InvokeAgentRequest{
				Operation: f.operation, SessionID: f.session, Payload: payload, ContentType: f.contentType,
				Accept: f.accept, Qualifier: f.qualifier, Watermark: f.watermark, Tags: f.tags,
			}
			var resp *aiplex.AgentResponse
			if f.accessPoint != "" {
				resp, err = newClient().InvokeAccessPointAgent(cmd.Context(), f.accessPoint, args[0], req)
			} else {
				resp, err = newClient().InvokeAgent(cmd.Context(), args[0], req)
			}
			if err != nil {
				return a2aErr("invoke agent "+args[0], err)
			}
			defer resp.Body.Close()
			out := cmd.OutOrStdout()
			if !machineOutput() {
				if _, err = io.Copy(out, resp.Body); err != nil {
					return fmt.Errorf("the reply from %s was cut off: %w", args[0], err)
				}
				return nil
			}
			const maxBuffered = 32 << 20
			body, err := io.ReadAll(io.LimitReader(resp.Body, maxBuffered+1))
			if err != nil {
				return fmt.Errorf("the reply from %s was cut off: %w", args[0], err)
			}
			if len(body) > maxBuffered {
				return fmt.Errorf("the reply from %s is larger than 32 MiB; read it without -o json to stream it", args[0])
			}
			requestID := strings.TrimSpace(resp.Header.Get("X-Aiplex-Request-Id"))
			if requestID == "" {
				requestID = strings.TrimSpace(resp.Header.Get("X-Request-Id"))
			}
			upstreamRequestID := strings.TrimSpace(resp.Header.Get("X-Upstream-Request-Id"))
			reply := struct {
				Status            int    `json:"status"`
				ContentType       string `json:"content_type,omitempty"`
				RequestID         string `json:"request_id,omitempty"`
				UpstreamRequestID string `json:"upstream_request_id,omitempty"`
				Body              any    `json:"body"`
			}{resp.StatusCode, resp.Header.Get("Content-Type"), requestID, upstreamRequestID, string(body)}
			if json.Valid(body) {
				reply.Body = json.RawMessage(body)
			}
			spStructured(cmd, reply)
			return nil
		},
	}
	cmd.Flags().StringVar(&f.operation, "operation", "", "The provider's operation, such as invoke (required)")
	cmd.Flags().StringVar(&f.accessPoint, "access-point", "", "Invoke through an access point (/ap/<id>/agents/<agent>/invoke)")
	cmd.Flags().StringVar(&f.session, "session", "", "Provider session ID to continue")
	cmd.Flags().StringVar(&f.payload, "payload", "", "JSON payload, sent as given")
	cmd.Flags().StringVar(&f.payloadFile, "payload-file", "", "Read the JSON payload from a file, or - for stdin")
	cmd.Flags().StringVar(&f.contentType, "content-type", "", "Content type of the payload, when the provider needs one")
	cmd.Flags().StringVar(&f.accept, "accept", "", "Reply type to ask the provider for")
	cmd.Flags().StringVar(&f.qualifier, "qualifier", "", "Provider qualifier, such as an AgentCore runtime version")
	cmd.Flags().StringVar(&f.watermark, "watermark", "", "Provider watermark to resume a conversation from")
	cmd.Flags().StringVar(&f.tags, "tags", "", "Comma-separated correlation tags sent in X-AIPlex-Tags (key=value,...)")
	return cmd
}

func a2aDelegationsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:         "delegations",
		Aliases:     []string{"delegation", "del"},
		Short:       "List, read and update the delegation history",
		Annotations: map[string]string{"kind": "delegation"},
		Long:        delegationCaveat,
		Example: `  aiplex a2a delegations list --agent research-agent --limit 20
  aiplex a2a delegations chain d-1`,
	}
	cmd.AddCommand(a2aRecordDelegationCmd(), a2aDelegationsListCmd(), a2aDelegationsGetCmd(), a2aDelegationsChainCmd(), a2aDelegationsUpdateCmd())
	return cmd
}

func delegationDuration(d aiplex.Delegation) string {
	if d.CompletedAt == nil {
		return "unknown" // not finished: the duration is not known yet
	}
	return fmt.Sprintf("%dms", d.DurationMs)
}

func delegationUpdater(updatedBy string, updatedAt *time.Time) string {
	hasTime := updatedAt != nil && !updatedAt.IsZero()
	switch {
	case updatedBy != "" && hasTime:
		return fmt.Sprintf("%s (verified) at %s", updatedBy, updatedAt.UTC().Format("2006-01-02 15:04:05Z"))
	case updatedBy != "":
		return updatedBy + " (verified)"
	case hasTime:
		return fmt.Sprintf("unknown at %s", updatedAt.UTC().Format("2006-01-02 15:04:05Z"))
	default:
		return "unknown"
	}
}

// apiDefaultPage is how many rows the API returns from a recent-first list
// (delegations, denials) when no limit is sent.
const apiDefaultPage = 50

// writePageNote ends a recent-first list that has no cursor: the count, and,
// when the list is as long as the limit, that older rows may exist beyond it.
func writePageNote(out io.Writer, n, limit int, noun string) {
	fmt.Fprintf(out, "\n%d %s(s)", n, noun)
	if limit == 0 {
		limit = apiDefaultPage
	}
	if n >= limit {
		_, _ = fmt.Fprintf(out, "; this is the most recent page, raise --limit (up to 1000) or pass --cursor '' to page further")
	}
	fmt.Fprintln(out)
}

// writeDelegationFooter ends a delegation list: the page note, and that
// delegations are reported history.
func writeDelegationFooter(out io.Writer, n, limit int) {
	writePageNote(out, n, limit, "delegation")
	fmt.Fprintln(out, delegationCaveat)
}

func a2aDelegationsListCmd() *cobra.Command {
	var agent, cursor string
	var limit int
	cmd := &cobra.Command{
		Use:     "list [--agent <id>] [--limit N] [--cursor <token>]",
		Short:   "List recent delegations, optionally for one agent",
		Example: "  aiplex a2a delegations list\n  aiplex a2a delegations list --agent research-agent --limit 20 -o json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts := aiplex.ListDelegationsOptions{AgentID: agent, Cursor: cursor}
			if cmd.Flags().Changed("limit") {
				if limit < 1 || limit > 1000 {
					return usageError("--limit must be between 1 and 1000")
				}
				opts.Limit = limit
			}
			if cmd.Flags().Changed("cursor") {
				return runA2ADelegationsPage(cmd, opts)
			}
			list, err := newClient().ListDelegationsWithOptions(cmd.Context(), opts)
			if err != nil {
				return a2aErr("list delegations", err)
			}
			if list == nil {
				list = []aiplex.Delegation{}
			}
			if spStructured(cmd, list) {
				return nil
			}
			out := cmd.OutOrStdout()
			if len(list) == 0 {
				if agent != "" {
					fmt.Fprintf(out, "No delegations for agent %s.\n", agent)
				} else {
					fmt.Fprintln(out, "No delegations.")
				}
				return nil
			}
			delegationTable(list).render(out)
			writeDelegationFooter(out, len(list), opts.Limit)
			return nil
		},
	}
	cmd.Flags().StringVar(&agent, "agent", "", "Only delegations where this agent is the caller or callee")
	cmd.Flags().IntVar(&limit, "limit", 0, "How many to list (1-1000; the API's default is 50)")
	cmd.Flags().StringVar(&cursor, "cursor", "", "Continue from the next_cursor of a previous page (pass --cursor '' for page 1 with a cursor)")
	return cmd
}

func runA2ADelegationsPage(cmd *cobra.Command, opts aiplex.ListDelegationsOptions) error {
	page, err := newClient().ListDelegationsPage(cmd.Context(), opts)
	if err != nil {
		return a2aErr("list delegations", err)
	}
	if spStructured(cmd, page) {
		return nil
	}
	out := cmd.OutOrStdout()
	if len(page.Delegations) == 0 && page.NextCursor != "" {
		_, _ = fmt.Fprintln(out, "No delegations on this page; more pages are available.")
		_, _ = fmt.Fprintf(out, "Continue with: %s\n", listContinueCommand("aiplex a2a delegations list", cmd, []string{"agent", "limit"}, page.NextCursor))
		return nil
	}
	if len(page.Delegations) == 0 {
		if opts.AgentID != "" {
			_, _ = fmt.Fprintf(out, "No delegations for agent %s.\n", opts.AgentID)
		} else {
			_, _ = fmt.Fprintln(out, "No delegations.")
		}
		return nil
	}
	delegationTable(page.Delegations).render(out)
	_, _ = fmt.Fprintf(out, "\n%d delegation(s)\n", len(page.Delegations))
	if page.NextCursor != "" {
		_, _ = fmt.Fprintf(out, "Continue with: %s\n", listContinueCommand("aiplex a2a delegations list", cmd, []string{"agent", "limit"}, page.NextCursor))
	}
	_, _ = fmt.Fprintln(out, delegationCaveat)
	return nil
}

// delegationTable lays out a delegation list. CALLER and CALLEE are as
// reported (the footer says so); REPORTED BY is the verified identity that
// recorded the row, so it is shown by default, not only with -o wide.
func delegationTable(list []aiplex.Delegation) *outTable {
	t := newTable(keyCol("ID"), idCol("CALLER"), idCol("CALLEE"), col("TASK"), col("STATUS"), col("DURATION"), idCol("REPORTED BY"), wideCol("UPDATED BY"), wideCol("UPDATED AT"), wideCol("STARTED"))
	for _, d := range list {
		reporter := d.ReportedBy
		if reporter == "" {
			reporter = "unknown"
		}
		updatedBy := d.UpdatedBy
		if updatedBy == "" {
			updatedBy = "unknown"
		}
		updatedAt := "unknown"
		if d.UpdatedAt != nil && !d.UpdatedAt.IsZero() {
			updatedAt = d.UpdatedAt.UTC().Format("2006-01-02 15:04:05Z")
		}
		t.add(d.ID, d.CallerAgentID, d.CalleeAgentID, d.TaskType, d.Status, delegationDuration(d), reporter, updatedBy, updatedAt, d.StartedAt.Format("2006-01-02 15:04:05"))
	}
	return t
}

// writeDelegation prints one delegation. A value the API did not return is
// shown as "-", never as zero.
//
// Caller, callee and user are labeled as reported: the API checks them for
// shape only. The reporter is the identity the API took from the verified
// credential that created the record; a later status update does not change it.
func writeDelegation(w io.Writer, d *aiplex.Delegation) {
	fmt.Fprintf(w, "Delegation: %s\n", d.ID)
	fmt.Fprintf(w, "  Reported caller: %s\n", spDash(d.CallerAgentID))
	fmt.Fprintf(w, "  Reported callee: %s\n", spDash(d.CalleeAgentID))
	fmt.Fprintf(w, "  Task:            %s\n", spDash(d.TaskType))
	fmt.Fprintf(w, "  Status:          %s\n", spDash(d.Status))
	fmt.Fprintf(w, "  Reported user:   %s\n", spDash(d.UserID))
	fmt.Fprintf(w, "  Started:         %s\n", d.StartedAt.Format("2006-01-02 15:04:05"))
	if d.CompletedAt != nil {
		fmt.Fprintf(w, "  Ended:           %s\n", d.CompletedAt.Format("2006-01-02 15:04:05"))
	}
	fmt.Fprintf(w, "  Duration:        %s\n", delegationDuration(*d))
	if d.Error != "" {
		fmt.Fprintf(w, "  Error:           %s\n", d.Error)
	}
	fmt.Fprintf(w, "  Reported by:     %s\n", delegationReporter(d.ReportedBy))
	if d.UpdatedBy != "" || (d.UpdatedAt != nil && !d.UpdatedAt.IsZero()) {
		_, _ = fmt.Fprintf(w, "  Last updated by: %s\n", delegationUpdater(d.UpdatedBy, d.UpdatedAt))
	}
	if d.TraceID != "" {
		fmt.Fprintf(w, "  Trace:           %s\n", d.TraceID)
	}
	fmt.Fprintf(w, "%s\n", delegationCaveat)
}

func writeDelegationChain(w io.Writer, ch *aiplex.DelegationChain, depth int) {
	indent := strings.Repeat("  ", depth)
	root := ch.RootDelegation
	fmt.Fprintf(w, "%s%s -> %s [%s] (%s)\n", indent, root.CallerAgentID, root.CalleeAgentID, root.TaskType, root.Status)
	for _, child := range ch.Children {
		fmt.Fprintf(w, "%s  \\_ %s -> %s [%s] (%s)\n", indent, child.CallerAgentID, child.CalleeAgentID, child.TaskType, child.Status)
	}
	fmt.Fprintf(w, "%sDepth: %d; %s\n", indent, ch.Depth, chainSpanTime(ch))
	fmt.Fprintf(w, "%s%s\n", indent, delegationCaveat)
}

func a2aDelegationsGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "get <id>",
		Short:   "Show one delegation",
		Example: "  aiplex a2a delegations get d-1\n  aiplex a2a delegations get d-1 -o yaml",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			d, err := newClient().GetDelegation(cmd.Context(), args[0])
			if err != nil {
				return a2aErr("get delegation", err)
			}
			if spStructured(cmd, d) {
				return nil
			}
			writeDelegation(cmd.OutOrStdout(), d)
			fmt.Fprintf(cmd.OutOrStdout(), "Chain: aiplex a2a delegations chain %s\n", args[0])
			return nil
		},
	}
}

func a2aDelegationsChainCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "chain <id>",
		Short: "Show a delegation and every delegation made under it",
		Long: `Shows the delegation and all its descendants, parents before children. The
API refuses a chain it cannot return whole (more than 10,000 spans, or a loop)
instead of returning part of it. ` + delegationCaveat,
		Example: "  aiplex a2a delegations chain d-1 -o json",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ch, err := newClient().GetDelegationChain(cmd.Context(), args[0])
			if err != nil {
				return a2aErr("get delegation chain", err)
			}
			if spStructured(cmd, ch) {
				return nil
			}
			writeDelegationChain(cmd.OutOrStdout(), ch, 0)
			return nil
		},
	}
}

func a2aDelegationsUpdateCmd() *cobra.Command {
	var status, errText string
	var clearError bool
	cmd := &cobra.Command{
		Use:   "update <id> --status <pending|running|completed|failed> [--error <text> | --clear-error]",
		Short: "Move a reported delegation to a new status",
		Long: `Sets the status of a delegation record. Pending or running records may move to
a later state; a completed or failed record is final (exit 5 if you try to change
it). Completing or failing a record also stamps its end time and duration.

The update replaces the record's error text. A record that already has one is
therefore refused until you say what to do with it: --error <text> to set new
text, or --clear-error to remove it. ` + delegationCaveat,
		Example: "  aiplex a2a delegations update d-1 --status completed\n  aiplex a2a delegations update d-2 --status failed --error 'upstream timeout'",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if status == "" {
				return usageError("--status is required", "One of: pending, running, completed, failed")
			}
			if cmd.Flags().Changed("error") && clearError {
				return usageError("use --error to set the error text or --clear-error to remove it, not both")
			}
			req := &aiplex.UpdateDelegationRequest{Status: status, Error: errText}
			if err := req.Validate(); err != nil {
				return a2aErr("update delegation", err)
			}
			c := newClient()
			current, err := c.GetDelegation(cmd.Context(), args[0])
			if err != nil {
				return a2aErr("read delegation", err)
			}
			if current.Error != "" && !cmd.Flags().Changed("error") && !clearError {
				return usageError("delegation "+args[0]+" has an error text ("+truncateRule(current.Error, 80)+") that this update would remove",
					"Replace it with: aiplex a2a delegations update "+args[0]+" --status "+status+" --error TEXT",
					"Remove it with: aiplex a2a delegations update "+args[0]+" --status "+status+" --clear-error")
			}
			updated, err := c.UpdateDelegation(cmd.Context(), args[0], req)
			if err != nil {
				return a2aErr("update delegation", err)
			}
			if spStructured(cmd, updated) {
				return nil
			}
			out := cmd.OutOrStdout()
			_, _ = fmt.Fprintf(out, "Updated delegation %s: %s -> %s\n", args[0], spDash(current.Status), spDash(updated.Status))
			if updated.UpdatedBy != "" || (updated.UpdatedAt != nil && !updated.UpdatedAt.IsZero()) {
				_, _ = fmt.Fprintf(out, "  Last updated by: %s\n", delegationUpdater(updated.UpdatedBy, updated.UpdatedAt))
			}
			if updated.Error != "" {
				_, _ = fmt.Fprintf(out, "  Error: %s\n", updated.Error)
			}
			_, _ = fmt.Fprintf(out, "Show it with: aiplex a2a delegations get %s\n", args[0])
			return nil
		},
	}
	cmd.Flags().StringVar(&status, "status", "", "New status: pending, running, completed or failed (required)")
	cmd.Flags().StringVar(&errText, "error", "", "Error text to store with the record")
	cmd.Flags().BoolVar(&clearError, "clear-error", false, "Remove the stored error text")
	return cmd
}

// agentConnView is the part of an agent-connection spec the guided commands
// show. It holds references only, never credentials.
type agentConnView struct {
	Provider             string `json:"provider"`
	Endpoint             string `json:"endpoint"`
	ResourceID           string `json:"resource_id"`
	IdentityRef          string `json:"identity_ref"`
	NetworkProfileRef    string `json:"network_profile_ref"`
	GovernanceBindingRef string `json:"governance_binding_ref"`
	GovernanceMode       string `json:"governance_mode"`
	Region               string `json:"region"`
	Project              string `json:"project"`
	AgentID              string `json:"agent_id"`
	AliasID              string `json:"alias_id"`
}

func decodeAgentConnView(r resources.Record) agentConnView {
	var v agentConnView
	_ = json.Unmarshal(r.Spec, &v)
	return v
}

func unknownIfEmpty(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

func a2aConnectionsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:         "connections",
		Aliases:     []string{"connection", "conn"},
		Short:       "List, inspect and delete agent connections",
		Annotations: map[string]string{"kind": "agent connection"},
		Long: `An agent connection pins a cloud agent's endpoint and the identity reference
used to call it. Create or replace one with the generic resource command, then
invoke it with 'aiplex a2a invoke':

  aiplex resources apply agent-connection bedrock -f connection.yaml`,
		Example: "  aiplex a2a connections list\n  aiplex a2a connections get bedrock",
	}
	cmd.AddCommand(a2aConnListCmd(), a2aConnGetCmd(), a2aConnDeleteCmd(), a2aConnShareCmd(), a2aConnTrustCmd(),
		quarantineCmd("agent connection", "a2a connections", "bedrock", false, (*aiplex.Client).QuarantineAgentConnection, (*aiplex.Client).ClearAgentConnectionQuarantine))
	registerLister("a2a connections", func(ctx context.Context, c *aiplex.Client) ([]string, error) {
		return resourceIDs(ctx, c, aiplex.AgentConnections)
	})
	return cmd
}

func a2aConnListCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Short:   "List agent connections",
		Example: "  aiplex a2a connections list\n  aiplex a2a connections list -o json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			list, err := newClient().ListResources(cmd.Context(), aiplex.AgentConnections)
			if err != nil {
				return a2aErr("list agent connections", err)
			}
			if list == nil {
				list = []resources.Record{}
			}
			if spStructured(cmd, list) {
				return nil
			}
			if len(list) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No agent connections. Create one with: aiplex resources apply agent-connection ID -f connection.yaml")
				return nil
			}
			t := newTable(keyCol("ID"), col("PROVIDER"), idCol("ENDPOINT"), col("IDENTITY"), wideCol("MODE"), wideCol("REVISION"))
			for _, r := range list {
				v := decodeAgentConnView(r)
				t.add(r.ID, unknownIfEmpty(v.Provider), unknownIfEmpty(v.Endpoint), unknownIfEmpty(v.IdentityRef), unknownIfEmpty(v.GovernanceMode), fmt.Sprint(r.Revision))
			}
			t.render(cmd.OutOrStdout())
			return nil
		},
	}
}

func a2aConnGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "get <id>",
		Short:   "Show one agent connection",
		Example: "  aiplex a2a connections get bedrock\n  aiplex a2a connections get bedrock -o yaml",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			r, err := newClient().GetResource(cmd.Context(), aiplex.AgentConnections, args[0])
			if err != nil {
				return a2aErr("get agent connection", err)
			}
			if spStructured(cmd, r) {
				return nil
			}
			v := decodeAgentConnView(*r)
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Agent connection %s (revision %d)\n", r.ID, r.Revision)
			fmt.Fprintf(out, "  Provider: %s\n  Endpoint: %s\n  Resource: %s\n  Identity: %s (a reference; the credential is not stored here)\n",
				unknownIfEmpty(v.Provider), unknownIfEmpty(v.Endpoint), unknownIfEmpty(v.ResourceID), unknownIfEmpty(v.IdentityRef))
			for _, kv := range [][2]string{{"Region", v.Region}, {"Project", v.Project}, {"Agent", v.AgentID}, {"Alias", v.AliasID},
				{"Network", v.NetworkProfileRef}, {"Governance", v.GovernanceBindingRef}, {"Mode", v.GovernanceMode}} {
				if kv[1] != "" {
					fmt.Fprintf(out, "  %-9s %s\n", kv[0]+":", kv[1])
				}
			}
			return nil
		},
	}
}

func a2aConnDeleteCmd() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:     "delete <id>",
		Short:   "Delete an agent connection",
		Example: "  aiplex a2a connections delete bedrock --yes",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c := newClient()
			current, err := c.GetResource(cmd.Context(), aiplex.AgentConnections, args[0])
			if err != nil {
				return a2aErr("read agent connection", err)
			}
			if err = confirm(cmd, yes, fmt.Sprintf("Delete agent connection %s? Invocations through it stop working; delegation history is kept.", args[0])); err != nil {
				return err
			}
			if err = c.DeleteResource(cmd.Context(), aiplex.AgentConnections, args[0], current.Revision); err != nil {
				return a2aErr("delete agent connection", err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Deleted agent connection %s.\n", args[0])
			return nil
		},
	}
	addYesFlag(cmd, &yes)
	return cmd
}

// chainSpanTime describes the time recorded across a chain. The API's own
// total adds only the durations it holds, and an unfinished span holds none,
// so a total of 0 can mean "nothing finished". The figure is rebuilt from the
// spans, and the spans it leaves out are counted.
func chainSpanTime(ch *aiplex.DelegationChain) string {
	spans := append([]aiplex.Delegation{ch.RootDelegation}, ch.Children...)
	var total int64
	known := 0
	for _, d := range spans {
		if d.CompletedAt != nil {
			known++
			total += d.DurationMs
		}
	}
	missing := len(spans) - known
	const note = "nested spans are summed, so it is not elapsed time"
	switch {
	case missing == 0:
		return fmt.Sprintf("recorded span time %dms (%s)", total, note)
	case known == 0:
		return fmt.Sprintf("recorded span time unknown (%d of %d spans unfinished or without a duration)", missing, len(spans))
	}
	return fmt.Sprintf("recorded span time %dms for %d of %d spans (%d unfinished or without a duration are not counted; %s)", total, known, len(spans), missing, note)
}
