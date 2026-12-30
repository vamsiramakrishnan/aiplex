package main

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/vamsiramakrishnan/aiplex/pkg/providerlimits"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// usageAllRecordsCap bounds `usage records --all` so a runaway ledger cannot
// exhaust memory; the command warns when it stops early.
const usageAllRecordsCap = 100000

// usageUnknown is the explicit marker for usage or cost the platform could
// not establish. It is never rendered as zero.
const usageUnknown = "unknown"

type usageFilterFlags struct {
	plane, provider, model, tool, agent, user, client, status, source string
	skill, resourceID, operation, digest, parentRequestID             string
	accessPoint, callerKind, budget                                   string
	since, until                                                      string
	errorClass, policyID, policyRule, bound, batch                    string
	harness, billingTier, workflowLoop, actorOrigin                   string
	tags                                                              []string
	hookDecision, costBasis                                           string
	requestID, clientRequestID, traceID                               string
	cmd                                                               *cobra.Command
}

// usageExactScanPages bounds how many pages `aiplex usage records` follows when
// the person asked for one call by request id, client request id or trace id.
const usageExactScanPages = 50

// exact reports whether one of the exact correlation filters is set.
func (f *usageFilterFlags) exact() bool {
	return f.requestID != "" || f.clientRequestID != "" || f.traceID != "" || f.parentRequestID != ""
}

func (f *usageFilterFlags) bind(cmd *cobra.Command) {
	f.cmd = cmd
	fl := cmd.Flags()
	fl.StringVar(&f.plane, "plane", "", "Plane: llmplex, mcplex, a2aplex or skillsplex")
	fl.StringVar(&f.provider, "provider", "", "Provider")
	fl.StringVar(&f.model, "model", "", "Model ID (model_id)")
	fl.StringVar(&f.tool, "tool", "", "Tool name (tool_name)")
	fl.StringVar(&f.skill, "skill", "", "Skill ID or name (skill_name)")
	fl.StringVar(&f.resourceID, "resource-id", "", "Resource ID (resource_id)")
	fl.StringVar(&f.operation, "operation", "", "Operation (for example skills/bundle, tools/call or invoke)")
	fl.StringVar(&f.digest, "digest", "", "Resource content digest (resource_digest, sha256:...)")
	fl.StringVar(&f.agent, "agent", "", "Delegated actor ID (actor_id): an agent acting for a principal. A workload calling as itself is a principal: use --user")
	fl.StringVar(&f.user, "user", "", "Principal ID (principal_id): the person or workload the token verified")
	fl.StringVar(&f.client, "client", "", "OAuth client ID, the token's authorized party (client_id)")
	fl.StringVar(&f.accessPoint, "access-point", "", "Access point ID (access_point_id)")
	fl.StringVar(&f.callerKind, "caller-kind", "", "Caller kind: agent, user or client (caller_kind)")
	fl.StringVar(&f.budget, "budget", "", "Tenant budget ID: exchanges that drew from that budget")
	fl.StringVar(&f.status, "status", "", "Status: ok, error, denied or unknown")
	fl.StringVar(&f.source, "source", "", "Source: managed, reported or egress_callout")
	fl.StringVar(&f.errorClass, "error-class", "", "Error class (error_class)")
	fl.StringVar(&f.policyID, "policy-id", "", "Access policy ID that decided or audited the call (policy_id)")
	fl.StringVar(&f.policyRule, "policy-rule", "", "Access policy rule ID (policy_rule)")
	fl.StringVar(&f.harness, "harness", "", "Reported records from one harness: claude-code, codex or gemini-cli")
	fl.StringVar(&f.billingTier, "billing-tier", "", "Billing tier (billing_tier)")
	fl.StringVar(&f.workflowLoop, "workflow-loop", "", "Workflow loop (workflow_loop)")
	fl.StringVar(&f.actorOrigin, "actor-origin", "", "Actor origin (actor_origin)")
	fl.StringArrayVar(&f.tags, "tag", nil, "Records carrying a tag, key=value (repeatable)")
	fl.StringVar(&f.bound, "bound", "", "Usage bound: lower_bound, ambiguous, partial or none (usage_bound)")
	fl.StringVar(&f.hookDecision, "hook-decision", "", "Request-hook decision: allow, deny, transform, error, skipped or none (hook_decision)")
	fl.StringVar(&f.costBasis, "cost-basis", "", "Cost basis: settled, estimated, reported, cached or unknown (cost_basis)")
	fl.StringVar(&f.requestID, "request-id", "", "The record of one call, by AIPlex's request id (the X-Aiplex-Request-Id response header)")
	fl.StringVar(&f.parentRequestID, "parent-request-id", "", "Child records triggered by one parent exchange (parent_request_id)")
	fl.StringVar(&f.clientRequestID, "client-request-id", "", "The record of one call, by the caller's X-Client-Request-Id")
	fl.StringVar(&f.traceID, "trace-id", "", "Records of one trace, by W3C trace id (32 hexadecimal characters)")
	fl.StringVar(&f.batch, "batch", "", "Provider batch records only (true) or excluding them (false)")
	fl.Lookup("batch").NoOptDefVal = "true"
	fl.StringVar(&f.since, "since", "", "Start of window: duration like 24h, 7d, or an RFC3339 time")
	fl.StringVar(&f.until, "until", "", "End of window (exclusive): duration ago like 1h, or an RFC3339 time")
}

func (f *usageFilterFlags) filter(now time.Time) (aiplex.UsageFilter, error) {
	out := aiplex.UsageFilter{
		Plane: f.plane, Provider: f.provider, ModelID: f.model, ToolName: f.tool,
		SkillName: f.skill, ResourceID: f.resourceID, Operation: f.operation, ResourceDigest: f.digest,
		ActorID: f.agent, PrincipalID: f.user, ClientID: f.client, AccessPointID: f.accessPoint,
		CallerKind: f.callerKind, BudgetID: f.budget, Status: f.status, Source: f.source,
	}
	out.ErrorClass, out.PolicyID, out.PolicyRule = f.errorClass, f.policyID, f.policyRule
	out.UsageBound, out.HookDecision, out.CostBasis = f.bound, f.hookDecision, f.costBasis
	switch f.source {
	case "", usageledger.SourceManaged, usageledger.SourceReported, usageledger.SourceEgressCallout:
	default:
		return out, fmt.Errorf("--source must be managed, reported or egress_callout")
	}
	switch f.costBasis {
	case "", usageledger.BasisSettled, usageledger.BasisEstimated, usageledger.BasisReported, usageledger.BasisCached, usageledger.BasisUnknown:
	default:
		return out, fmt.Errorf("--cost-basis must be settled, estimated, reported, cached or unknown")
	}
	out.Harness = f.harness
	out.BillingTier, out.WorkflowLoop, out.ActorOrigin = f.billingTier, f.workflowLoop, f.actorOrigin
	out.RequestID, out.ParentRequestID, out.ClientRequestID, out.TraceID = f.requestID, f.parentRequestID, f.clientRequestID, f.traceID
	if f.cmd != nil {
		for flag, value := range map[string]string{"request-id": f.requestID, "parent-request-id": f.parentRequestID, "client-request-id": f.clientRequestID, "trace-id": f.traceID} {
			if f.cmd.Flags().Changed(flag) && value == "" {
				return out, usageError("--"+flag+" is empty", "An empty id would match no call in particular; nothing was sent. Check the variable that holds it.")
			}
		}
	}
	for _, pair := range f.tags {
		key, value, ok := strings.Cut(pair, "=")
		if !ok || !usageledger.ValidTagKey(key) || !usageledger.ValidTagValue(value) {
			return out, fmt.Errorf("--tag must be key=value with a lowercase key, got %q", pair)
		}
		if out.Tags == nil {
			out.Tags = map[string]string{}
		}
		out.Tags[key] = value
	}
	if f.hookDecision != "" && !usageledger.ValidHookDecision(f.hookDecision) {
		return out, fmt.Errorf("--hook-decision must be allow, deny, transform, error, skipped or none")
	}
	switch f.bound {
	case "", usageledger.UsageLowerBound, usageledger.UsageAmbiguous, usageledger.UsagePartial, usageledger.UsageBoundNone:
	default:
		return out, fmt.Errorf("--bound must be lower_bound, ambiguous, partial or none")
	}
	switch f.batch {
	case "":
	case "true", "false":
		b := f.batch == "true"
		out.Batch = &b
	default:
		return out, fmt.Errorf("--batch must be true or false (use --batch=false to exclude batch records)")
	}
	var err error
	if out.Since, err = parseUsageTime(f.since, now); err != nil {
		return out, fmt.Errorf("--since: %w", err)
	}
	if out.Until, err = parseUsageTime(f.until, now); err != nil {
		return out, fmt.Errorf("--until: %w", err)
	}
	return out, nil
}

// parseUsageTime accepts "" (unset), a relative duration meaning that long
// before now (30m, 24h, 7d, 2w, or any Go duration), or an RFC3339 timestamp.
func parseUsageTime(value string, now time.Time) (time.Time, error) {
	return usageledger.ParseSince(value, now, usageledger.ParseSinceOptions{
		AllowEmpty:    true,
		AllowAllUnits: true,
		RFC3339Layout: time.RFC3339Nano,
		UTC:           true,
	})
}

func usageCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "usage",
		Short: "Usage ledger — what each request cost in requests, tokens and dollars",
		Long: `Query the usage ledger: one record per managed request on any plane, by any
client or agent. Unknown usage or cost is shown as "unknown", never as zero,
and cost always carries its basis (settled, estimated or reported). Non-administrators
see only their own records.

Records have a source. "managed" records are requests that went through an
access point. "egress_callout" records are authoritative managed records settled
through egress callout (forward-proxy or managed browser companions). "reported"
records come from a harness's own telemetry (Claude Code, Codex, Gemini CLI)
sent to AIPlex over OTLP; their cost, when the harness reported one, has the
basis "reported". Reported records can describe the same request as a managed or
egress_callout record, so a summary keeps sources apart and never adds reported
totals silently.`,
	}
	cmd.AddCommand(usageRecordsCmd(), usageGetCmd(), usageSummaryCmd(), usageExportCmd(), usageFeedbackCmd(), usagePricesCmd(), usageDiscountsCmd(), usageLicensedSeatsCmd(), usageConfigCmd(), usageReconcileCmd())
	return cmd
}

// usageConfigCmd shows the usage settings the deployment serves: the trace link
// template, whether feedback and feedback comments are accepted, and the tag
// keys a caller may set.
func usageConfigCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "config",
		Short: "Show the deployment's usage settings",
		Long: `Show the usage settings the deployment serves: the trace link template,
whether feedback and feedback comments are accepted, and the tag keys a caller
may set. A template that is not configured is shown as "not set".`,
		Example: "  aiplex usage config\n  aiplex usage config -o json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := newClient().GetUsageConfig(cmd.Context())
			if err != nil {
				return fmt.Errorf("usage config: %w", err)
			}
			if spStructured(cmd, cfg) {
				return nil
			}

			spTable(cmd.OutOrStdout(), []string{"SETTING", "VALUE"}, [][]string{
				{"Trace URL template", usageTraceCell(cfg.TraceURLTemplate)},
				{"Feedback", usageYesNo(cfg.Feedback)},
				{"Feedback comments", usageYesNo(cfg.FeedbackComments)},
				{"Tag keys allowed", usageKeysCell(cfg.TagKeysAllowed)},
			})
			return nil
		},
	}
}

// usageTraceCell shows a template the API did not send as unknown, an explicit
// empty template as not set.
func usageTraceCell(v *string) string {
	switch {
	case v == nil:
		return spUnknown
	case *v == "":
		return "not set"
	}
	return *v
}

func usageYesNo(v *bool) string {
	switch {
	case v == nil:
		return spUnknown
	case *v:
		return "yes"
	}
	return "no"
}

// usageKeysCell shows a key list the API did not send as unknown, an explicit
// empty list as none.
func usageKeysCell(keys []string) string {
	switch {
	case keys == nil:
		return spUnknown
	case len(keys) == 0:
		return "none"
	}
	return strings.Join(keys, ", ")
}

func usagePrint(v any) {
	if output == "yaml" {
		printYAML(v)
	} else {
		printJSON(v)
	}
}

func usageMachineOutput() bool { return output == "json" || output == "yaml" }

func usageRecordsCmd() *cobra.Command {
	var flags usageFilterFlags
	var limit int
	var cursor string
	var all bool
	cmd := &cobra.Command{
		Use:   "records",
		Short: "List usage records, newest first",
		Example: `  aiplex usage records --since 24h --model gemini-2.5-flash
  aiplex usage records --agent tutor-agent --status error --limit 50
  aiplex usage records --access-point ide-team --caller-kind agent --since 24h
  aiplex usage records --tag by_dag=run-1 --tag by_branch=worker-a --since 24h
  aiplex usage records --since 7d --all -o json
  aiplex usage records --client-request-id by-123   # exit 0 means the answer is complete; exit 1 means the scan stopped early`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			filter, err := flags.filter(time.Now())
			if err != nil {
				return err
			}
			if all && cursor != "" {
				return fmt.Errorf("--all cannot be combined with --cursor")
			}
			query := aiplex.UsageRecordsQuery{UsageFilter: filter, Limit: limit, Cursor: cursor}
			client := newClient()
			var records []usageledger.Record
			next := ""
			capped := false
			var stopErr error
			if all {
				if query.Limit == 0 {
					query.Limit = aiplex.UsageMaxPageSize
				}
				records, capped, err = client.CollectUsageRecords(cmd.Context(), query, usageAllRecordsCap)
				if err != nil {
					return fmt.Errorf("list usage records: %w", err)
				}
			} else {
				page, err := client.QueryUsageRecords(cmd.Context(), query)
				if err != nil {
					return fmt.Errorf("list usage records: %w", err)
				}
				records, next = page.Records, page.NextCursor
				// One call was asked for: an empty page that has a cursor is the
				// scan stopping early, not "no match". Follow it, within a bound.
				for pages := 1; flags.exact() && len(records) == 0 && next != "" && pages < usageExactScanPages; pages++ {
					query.Cursor = next
					if page, err = client.QueryUsageRecords(cmd.Context(), query); err != nil {
						return fmt.Errorf("list usage records: %w", err)
					}
					records, next = page.Records, page.NextCursor
				}
				if flags.exact() && len(records) == 0 && next != "" {
					// The question was not answered: exit 1, after the output below.
					hints := []string{"Continue with --cursor " + next + ", or narrow the search with --since."}
					if p, derr := usageledger.DecodeCursor(next); derr == nil {
						hints = append([]string{"The oldest time scanned is " + p.StartedAt.UTC().Format(time.RFC3339) + "."}, hints...)
					}
					stopErr = newCLIError(exitError, fmt.Sprintf("Scan stopped after %d pages without finding the record; this is not a no-match.", usageExactScanPages), hints...)
				}
			}
			if records == nil {
				records = []usageledger.Record{}
			}
			if usageMachineOutput() {
				if all {
					usagePrint(map[string]any{"records": records, "truncated": capped})
				} else {
					usagePrint(usageledger.Page{Records: records, NextCursor: next})
				}
			} else {
				if len(records) == 0 && next != "" {
					fmt.Println("No records in the part of the ledger scanned so far; the scan stopped early, it did not reach the end.")
				} else if len(records) == 0 {
					fmt.Println("No usage records match.")
				} else {
					usageRecordTable(records).render(os.Stdout)
					if !wideOutput() {
						fmt.Println("\nRecord IDs and every counter: -o wide. One record in full: aiplex usage get <id>.")
					}
					var unpriced []catalogHintTarget
					for _, r := range records {
						if r.Cost.Basis == usageledger.BasisUnknown && r.ModelID != "" {
							unpriced = append(unpriced, catalogHintTarget{provider: r.Provider, model: r.ModelID})
						}
					}
					usageCatalogHint(cmd.Context(), unpriced)
				}
				if next != "" {
					fmt.Printf("\nMore records available: --cursor %s\n", next)
				}
			}
			if capped {
				fmt.Fprintf(os.Stderr, "WARNING: stopped after %d records; narrow the window with --since/--until\n", usageAllRecordsCap)
			}
			return stopErr
		},
	}
	flags.bind(cmd)
	cmd.Flags().IntVar(&limit, "limit", 0, "Page size, 1 to 1000 (default 100)")
	cmd.Flags().StringVar(&cursor, "cursor", "", "Continue from a next_cursor value")
	cmd.Flags().BoolVar(&all, "all", false, "Follow every page")
	return cmd
}

func usageGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "get <id>",
		Short:   "Show every field of one usage record",
		Example: "  aiplex usage get ul_0123456789abcdef",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			detail, err := newClient().GetUsageRecordDetail(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("get usage record: %w", err)
			}
			if usageMachineOutput() {
				usagePrint(detail)
				return nil
			}
			rows := usageRecordDetail(detail.UsageLedgerRecord)
			rows = append(rows, usageFeedbackRow(detail.Feedback))
			for _, row := range rows {
				fmt.Printf("%-20s %s\n", row[0]+":", row[1])
			}
			return nil
		},
	}
}

func usageSummaryCmd() *cobra.Command {
	var flags usageFilterFlags
	var by []string
	var bucket string
	var merge bool
	cmd := &cobra.Command{
		Use:   "summary",
		Short: "Totals of requests, tokens and cost, optionally grouped",
		Long: `Aggregate usage. --by takes plane, provider, resource-id, operation, model, tool,
skill, digest, agent, user, client, access-point, caller-kind, budget, status,
source, error-class, policy-id, policy-rule, bound (usage_bound), hook-decision (hook_decision),
harness, batch, billing-tier, workflow-loop, actor-origin or tag:<key> (a record tag, for example tag:by_dag or
tag:experiment) (aliases: model=model_id, agent=actor_id, user=principal_id,
client=client_id, tool=tool_name, resource-id=resource_id, digest=resource_digest,
access-point=access_point_id, caller-kind=caller_kind, policy=policy_id, policy-rule=policy_rule, hook-decision=hook_decision).
Records whose usage is bounded (lower_bound, ambiguous or partial) are included
in the sums and counted in the BOUNDED column; their totals are not final. Costs
are never summed across currencies or bases. When the scan limit is reached the
totals cover only the newest records and the command says so.

Records with different sources (managed, egress_callout, reported) are separate
rows (a SOURCE column) unless you filter with --source or group by budget.
Reported records that share a trace, client request id or request id with a
managed or egress_callout record are left out, because they describe the same
request; the command says how many. --merge-sources adds them together and says
that it cannot rule out double counting. With -o wide the FEEDBACK column
shows the average score of records that have feedback and how many do not.`,
		Example: `  aiplex usage summary --by model,agent --since 7d
  aiplex usage summary --by access-point,caller-kind --since 7d
  aiplex usage summary --by budget --since 7d
  aiplex usage summary --by policy-id,policy-rule --since 7d
  aiplex usage summary --plane skillsplex --by skill,digest --since 7d -o wide
  aiplex usage summary --by tag:by_dag --since 7d -o wide
  aiplex usage summary --by model --bucket day --since 30d -o json
  aiplex usage summary --by tag:experiment --since 7d -o wide
  aiplex usage summary --source egress_callout --by model --since 7d
  aiplex usage summary --source reported --by harness,model --since 7d`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			filter, err := flags.filter(time.Now())
			if err != nil {
				return err
			}
			summary, err := newClient().SummarizeUsage(cmd.Context(), aiplex.UsageSummaryQuery{UsageFilter: filter, GroupBy: by, Bucket: bucket, MergeSources: merge, Feedback: wideOutput() && !usageMachineOutput()})
			if err != nil {
				return fmt.Errorf("usage summary: %w", err)
			}
			if usageMachineOutput() {
				usagePrint(summary)
				return nil
			}
			if len(summary.Groups) == 0 {
				fmt.Println("No usage records match.")
			} else {
				usageSummaryTable(summary).render(os.Stdout)
				var unpriced []catalogHintTarget
				for _, g := range summary.Groups {
					if g.UnknownCostRecords > 0 && g.Key["model_id"] != "" {
						unpriced = append(unpriced, catalogHintTarget{provider: g.Key["provider"], model: g.Key["model_id"]})
					}
				}
				defer usageCatalogHint(cmd.Context(), unpriced)
			}
			fmt.Printf("\n%d records scanned.\n", summary.RecordsScanned)
			if summary.ExcludedCorrelatedReported > 0 {
				fmt.Printf("%d reported records were left out because they describe a request that has a managed record.\n", summary.ExcludedCorrelatedReported)
			}
			for _, note := range summary.Notes {
				fmt.Println("NOTE: " + note)
			}
			for _, g := range summary.Groups {
				if g.BoundedUsageRecords > 0 {
					fmt.Println("NOTE: some totals include bounded usage (lower_bound, ambiguous or partial); those counters are not final. See the BOUNDED column.")
					break
				}
			}
			if summary.Truncated {
				fmt.Println("WARNING: truncated - totals cover only the newest records scanned. Narrow the window with --since/--until.")
			}
			return nil
		},
	}
	flags.bind(cmd)
	cmd.Flags().StringSliceVar(&by, "by", nil, "Group by (comma separated): plane,provider,resource-id,operation,model,tool,skill,digest,agent,user,client,access-point,caller-kind,budget,status,source,error-class,policy-id,policy-rule,bound,hook-decision,batch,harness,billing-tier,workflow-loop,actor-origin,tag:<key>")
	cmd.Flags().StringVar(&bucket, "bucket", "", "Time bucket: hour or day")
	cmd.Flags().BoolVar(&merge, "merge-sources", false, "Add managed and reported records together (may count a request twice)")
	return cmd
}

// usageFeedbackCmd adds or shows feedback on a record.
func usageFeedbackCmd() *cobra.Command {
	var score float64
	var label, comment string
	var history bool
	cmd := &cobra.Command{
		Use:   "feedback <record-id>",
		Short: "Rate a usage record (append-only), or show its feedback history",
		Long: `Add feedback to a usage record you can see: your own, or any record if you are
an operator. --score is a number from -1 (worst) to 1 (best). Feedback is
append-only: the newest entry is the record's current feedback and earlier ones
stay in the history (--history). Free-text --comment is stored only when the
operator enabled comments (AIPLEX_FEEDBACK_COMMENTS); otherwise it is refused.
Summaries show feedback with -o wide.`,
		Example: `  aiplex usage feedback ul_0123456789abcdef --score 1 --label helpful
  aiplex usage feedback ul_0123456789abcdef --score -1
  aiplex usage feedback ul_0123456789abcdef --history`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client := newClient()
			if history {
				entries, err := client.ListUsageFeedback(cmd.Context(), args[0])
				if err != nil {
					return fmt.Errorf("usage feedback: %w", err)
				}
				if usageMachineOutput() {
					usagePrint(map[string]any{"record_id": args[0], "feedback": entries})
					return nil
				}
				if len(entries) == 0 {
					fmt.Println("No feedback on this record.")
					return nil
				}
				t := newTable(col("TIME"), col("SCORE"), col("LABEL"), col("BY").trunc(truncMiddle), wideCol("ID").trunc(truncNever), wideCol("COMMENT"))
				for _, f := range entries {
					t.add(relTime(f.CreatedAt), strconv.FormatFloat(f.Score, 'f', -1, 64), usageDash(f.Label), usageDash(f.By), f.ID, usageDash(f.Comment))
				}
				t.render(os.Stdout)
				return nil
			}
			if !cmd.Flags().Changed("score") {
				return fmt.Errorf("--score is required (a number from -1 to 1)")
			}
			saved, err := client.AddUsageFeedback(cmd.Context(), args[0], aiplex.UsageFeedbackInput{Score: score, Label: label, Comment: comment})
			if err != nil {
				return fmt.Errorf("usage feedback: %w", err)
			}
			if usageMachineOutput() {
				usagePrint(saved)
				return nil
			}
			fmt.Printf("Recorded feedback %s on %s: score %s\n", saved.ID, saved.RecordID, strconv.FormatFloat(saved.Score, 'f', -1, 64))
			return nil
		},
	}
	cmd.Flags().Float64Var(&score, "score", 0, "Score from -1 (worst) to 1 (best)")
	cmd.Flags().StringVar(&label, "label", "", "Short label, lowercase (for example helpful)")
	cmd.Flags().StringVar(&comment, "comment", "", "Free-text comment (only if the operator enabled comments)")
	cmd.Flags().BoolVar(&history, "history", false, "Show the feedback history instead of adding feedback")
	return cmd
}

// usageFeedbackRow renders a record's latest feedback.
func usageFeedbackRow(f *aiplex.UsageFeedback) [2]string {
	if f == nil {
		return [2]string{"feedback", "none"}
	}
	text := strconv.FormatFloat(f.Score, 'f', -1, 64)
	if f.Label != "" {
		text += " (" + f.Label + ")"
	}
	return [2]string{"feedback", text + " by " + f.By + " " + relTime(f.CreatedAt)}
}

// usageFeedbackCell renders a group's feedback totals: the average of the
// records that have feedback, and how many do not. No feedback is not a score.
func usageFeedbackCell(g usageledger.SummaryGroup) string {
	f := g.Feedback
	if f == nil {
		return "—"
	}
	if f.Records == 0 || f.AverageScore == nil {
		return fmt.Sprintf("none (%d without)", f.Without)
	}
	return fmt.Sprintf("avg %+.2f (n=%d; +%d =%d -%d; %d without)", *f.AverageScore, f.Records, f.Positive, f.Neutral, f.Negative, f.Without)
}

// ---- rendering ----------------------------------------------------------

func usageDash(v string) string {
	if v == "" {
		return "—"
	}
	return v
}

func usageCounter(u *usageledger.Usage, name string) string {
	v := u.Counter(name)
	if v == nil {
		return usageUnknown
	}
	return strconv.FormatInt(*v, 10)
}

// usageRecordCounter renders a record's counter. A bounded record's counters
// are never shown bare: the bound travels with the number.
func usageRecordCounter(r usageledger.Record, name string) string {
	v := usageCounter(r.Usage, name)
	if r.UsageBound != "" && v != usageUnknown {
		return v + " (" + r.UsageBound + ")"
	}
	return v
}

func usageSessionCell(r usageledger.Record) string {
	if r.Session {
		return "session"
	}
	return "—"
}

func usageCost(c usageledger.Cost) string {
	return aiplex.FormatCost(c)
}

// usageTarget is what the request was for: the model, the tool called, or for
// a tool exchange that is not a call (discovery) the connection with what was
// done, such as "local-tools (list)". Nothing is shown under a model or tool
// name that the request did not name.
func usageTarget(r usageledger.Record) string {
	switch {
	case r.ModelID != "":
		return r.ModelID
	case r.ToolName != "":
		return r.ToolName
	case r.SkillName != "":
		return r.SkillName
	case r.ResourceID != "":
		if what := usageExchangeLabel(r.Operation); what != "" {
			return r.ResourceID + " (" + what + ")"
		}
		return r.ResourceID
	}
	return "—"
}

// usageExchangeLabel names a non-call tool exchange.
func usageExchangeLabel(operation string) string {
	switch operation {
	case "tools/list":
		return "list"
	case "initialize":
		return "initialize"
	case "", "tools/call":
		return ""
	}
	return operation
}

// usageRecordTable renders records under the table policy: by default the
// columns needed to answer "who used what, did it work, what did it cost";
// -o wide adds identifiers and every counter.
func usageRecordTable(records []usageledger.Record) *outTable {
	// A SOURCE column appears when any record is not a plain access-point
	// managed record (reported or egress_callout).
	showSource := false
	for _, r := range records {
		showSource = showSource || r.Source == usageledger.SourceReported || r.Source == usageledger.SourceEgressCallout
	}
	columns := []column{
		wideCol("ID").trunc(truncNever), col("TIME"), wideCol("PLANE"), col("MODEL/TOOL"), col("CALLER").trunc(truncMiddle),
		wideCol("AGENT"), wideCol("USER").trunc(truncNever), wideCol("PRINCIPAL ID").trunc(truncNever), wideCol("CLIENT"), col("ACCESS POINT"), wideCol("SESSION"), wideCol("BATCH"), wideCol("TAGS"), wideCol("BUDGETS"),
		col("STATUS"), wideCol("HOOKS"), wideCol("ATTEMPTS"), wideCol("BACKEND"), wideCol("CACHE"), col("IN"), col("OUT"), wideCol("CACHE-R"), wideCol("CACHE-W"), wideCol("MODALITY"), wideCol("UNITS"), col("COST").trunc(truncNever), wideCol("LATENCY"),
	}
	if showSource {
		columns = append(columns[:4], append([]column{col("SOURCE")}, columns[4:]...)...)
	}
	t := newTable(columns...)
	for _, r := range records {
		cost := usageCost(r.Cost)
		latency := humanDuration(r.LatencyMS)
		if wideOutput() {
			latency = fmt.Sprintf("%dms", r.LatencyMS)
		} else {
			cost = shortMoney(r.Cost.Currency, r.Cost.Amount, r.Cost.Scale, r.Cost.Basis)
		}
		row := []string{r.ID, relTime(r.StartedAt), r.Plane, usageTarget(r), usageCaller(r), usageDash(usageAgentLabel(r)), usageDash(r.PrincipalDisplay), usageDash(r.PrincipalID), usageDash(r.ClientID),
			usageDash(usageAccessPointCell(r)), usageSessionCell(r), usageBatchCell(r), usageTagsCell(r.Tags), usageDash(strings.Join(r.BudgetIDs, ",")), usageStatusCell(r), usageHooksCell(r),
			usageAttemptsCell(r), usageBackendCell(r), usageCacheCell(r),
			usageRecordCounter(r, usageledger.CounterInput), usageRecordCounter(r, usageledger.CounterOutput), usageRecordCounter(r, usageledger.CounterCacheRead), usageCacheWriteCell(r),
			usageModalityCell(r), usageUnitsCell(r), cost, latency}
		if showSource {
			row = append(row[:4], append([]string{usageSourceCell(r)}, row[4:]...)...)
		}
		t.add(row...)
	}
	return t
}

// usageSourceCell is the record's source; a reported record names its harness.
func usageSourceCell(r usageledger.Record) string {
	if r.Source == usageledger.SourceReported && r.Harness != "" {
		return r.Source + " (" + r.Harness + ")"
	}
	return r.Source
}

// usageAccessPointCell is the access point of a managed exchange. A reported
// record never entered through one.
func usageAccessPointCell(r usageledger.Record) string {
	if r.Source == usageledger.SourceReported && r.AccessPointID == "" {
		return "n/a"
	}
	return r.AccessPointID
}

func usageTagsCell(tags map[string]string) string {
	if len(tags) == 0 {
		return "—"
	}
	parts := make([]string, 0, len(tags))
	for _, k := range usageledger.SortedKeys(tags) {
		parts = append(parts, k+"="+tags[k])
	}
	return strings.Join(parts, " ")
}

// usageAttemptsCell lists a routed exchange's attempt outcomes in order,
// e.g. "2: unavailable,ok"; "—" for an exchange that was not routed.
func usageAttemptsCell(r usageledger.Record) string {
	if len(r.Attempts) == 0 {
		return "—"
	}
	outcomes := make([]string, 0, len(r.Attempts))
	for _, a := range r.Attempts {
		outcomes = append(outcomes, a.Outcome)
	}
	return fmt.Sprintf("%d: %s", len(r.Attempts), strings.Join(outcomes, ","))
}

// usageBackendCell is the backend that served a routed exchange.
func usageBackendCell(r usageledger.Record) string {
	if r.Backend == nil {
		return "—"
	}
	if r.Backend.NativeModel == "" || r.Backend.NativeModel == "-" {
		return r.Backend.SurfaceRef
	}
	return r.Backend.SurfaceRef + "/" + r.Backend.NativeModel
}

// usageCacheCell is the response-cache outcome (hit, miss or bypass and why).
func usageCacheCell(r usageledger.Record) string {
	if r.Cache == nil {
		return "—"
	}
	if r.Cache.Reason != "" {
		return r.Cache.Status + " (" + r.Cache.Reason + ")"
	}
	return r.Cache.Status
}

// usageHooksCell summarizes request-hook decisions: the overall decision,
// the denying or matching rule identifiers with counts, and fail-open use.
// Records never hold matched text.
func usageHooksCell(r usageledger.Record) string {
	if r.Hooks == nil || r.Hooks.Decision == "" {
		return "—"
	}
	cell := r.Hooks.Decision
	var rules []string
	for _, result := range r.Hooks.Results {
		if result.Shadow {
			continue
		}
		for _, rule := range result.Rules {
			rules = append(rules, fmt.Sprintf("%s×%d", rule.ID, rule.Count))
		}
	}
	if len(rules) > 0 {
		cell += " (" + strings.Join(rules, ",") + ")"
	}
	if r.Hooks.FailOpenUsed {
		cell += " fail-open"
	}
	return cell
}

// usageCaller is the human label of who made the request: the user's
// display label (email) when the server recorded one, else a short form of
// the principal ID; an agent is shown with the user it acts for.
func usageCaller(r usageledger.Record) string {
	user := r.PrincipalDisplay
	if user == "" && r.PrincipalID != "" {
		user = shortPrincipal(r.PrincipalID)
	}
	agent := usageAgentLabel(r)
	switch {
	case user != "" && agent != "":
		return agent + " (" + user + ")"
	case user != "":
		return user
	case agent != "":
		return agent
	}
	return "—"
}

func usageAgentLabel(r usageledger.Record) string {
	if r.ActorDisplay != "" {
		return r.ActorDisplay
	}
	return r.ActorID
}

func usageBatchCell(r usageledger.Record) string {
	if r.Batch {
		return "batch"
	}
	return "—"
}

// usageStatusCell appends the error class on denied or failed exchanges so a
// table scan distinguishes quota, policy, capacity and upstream failures.
func usageStatusCell(r usageledger.Record) string {
	if r.ErrorClass != "" && (r.Status == usageledger.StatusDenied || r.Status == usageledger.StatusError || r.ErrorClass == "capacity_cooldown" || r.ErrorClass == "capacity_shed") {
		return r.Status + " (" + r.ErrorClass + ")"
	}
	return r.Status
}

// usageDuration renders a millisecond unit as a duration, keeping the exact
// milliseconds when they are not a whole second.
func usageDuration(ms int64) string {
	d := time.Duration(ms) * time.Millisecond
	if ms%1000 == 0 {
		return d.String()
	}
	return fmt.Sprintf("%s (%dms)", d.String(), ms)
}

// usageUnitLabel names a unit counter for tables. Units are never tokens.
var usageUnitLabel = map[string]string{
	usageledger.CounterAudioInputMilliseconds:   "audio-in",
	usageledger.CounterVoiceSessionMilliseconds: "voice-session",
	usageledger.CounterVideoOutputMilliseconds:  "video-out",
	usageledger.CounterGeneratedImages:          "images",
	usageledger.CounterToolUsePrompt:            "tool-use-prompt",
	usageledger.CounterToolResponseBytes:        "tool-response",
	usageledger.CounterToolDurationMilliseconds: "tool-time",
}

// usageUnitValue renders one reported unit quantity: milliseconds as a
// duration, images as a count with the record's size and quality when known.
func usageUnitValue(name string, v int64, size, quality string) string {
	if name == usageledger.CounterGeneratedImages {
		cell := fmt.Sprintf("%d images", v)
		if v == 1 {
			cell = "1 image"
		}
		if dims := strings.TrimSpace(size + " " + quality); dims != "" {
			cell += " (" + dims + ")"
		}
		return cell
	}
	switch name {
	case usageledger.CounterToolResponseBytes:
		return fmt.Sprintf("%d bytes", v)
	case usageledger.CounterToolUsePrompt:
		return fmt.Sprintf("%d tokens", v)
	}
	return usageDuration(v)
}

// usageUnitsCell lists only the units the record reported. A unit that is not
// listed is unknown, never zero; a reported zero is shown as zero.
func usageUnitsCell(r usageledger.Record) string {
	parts := []string{}
	for _, name := range usageledger.UnitCounters {
		if v := r.Usage.UnitCounter(name); v != nil {
			value := usageUnitValue(name, *v, r.ImageSize, r.ImageQuality)
			if name != usageledger.CounterGeneratedImages {
				value = usageUnitLabel[name] + " " + value
			}
			parts = append(parts, value)
		}
	}
	if len(parts) == 0 {
		return "—"
	}
	return strings.Join(parts, ", ")
}

var usageModalityShort = strings.NewReplacer("input_", "", "output_", "", "_tokens", "")

func usageModalityParts(counters []string, get func(string) (int64, bool)) string {
	parts := []string{}
	for _, name := range counters {
		if v, ok := get(name); ok {
			parts = append(parts, usageModalityShort.Replace(name)+"="+strconv.FormatInt(v, 10))
		}
	}
	return strings.Join(parts, " ")
}

// usageModalityText renders modality token splits (subsets of IN / OUT):
// "in text=7 audio=0 | out image=4". Splits the provider did not report are
// omitted, never shown as zero.
func usageModalityText(get func(string) (int64, bool)) string {
	in := usageModalityParts(usageledger.InputModalityCounters, get)
	out := usageModalityParts(usageledger.OutputModalityCounters, get)
	switch {
	case in != "" && out != "":
		return "in " + in + " | out " + out
	case in != "":
		return "in " + in
	case out != "":
		return "out " + out
	}
	return "—"
}

func usageModalityCell(r usageledger.Record) string {
	return usageModalityText(func(name string) (int64, bool) {
		v := r.Usage.UnitCounter(name)
		if v == nil {
			return 0, false
		}
		return *v, true
	})
}

var usageCacheTTLShort = strings.NewReplacer("cache_write_", "", "_tokens", "")

// usageCacheWriteText appends the reported per-TTL cache writes, subsets of
// the total, to a cache-write cell: "30 (5m=10 1h=20)". TTLs that were not
// reported are omitted, never shown as zero.
func usageCacheWriteText(total string, get func(string) (int64, bool)) string {
	parts := []string{}
	for _, name := range usageledger.CacheSubsetCounters {
		if v, ok := get(name); ok {
			parts = append(parts, usageCacheTTLShort.Replace(name)+"="+strconv.FormatInt(v, 10))
		}
	}
	if len(parts) == 0 {
		return total
	}
	return total + " (" + strings.Join(parts, " ") + ")"
}

func usageCacheWriteCell(r usageledger.Record) string {
	return usageCacheWriteText(usageRecordCounter(r, usageledger.CounterCacheWrite), func(name string) (int64, bool) {
		v := r.Usage.UnitCounter(name)
		if v == nil {
			return 0, false
		}
		return *v, true
	})
}

func usageGroupCacheWrite(g usageledger.SummaryGroup) string {
	return usageCacheWriteText(usageTokens(g, usageledger.CounterCacheWrite), func(name string) (int64, bool) { v, ok := g.ModalityTokens[name]; return v, ok })
}

func usageRecordDetail(r usageledger.Record) [][2]string {
	httpStatus := "—"
	if r.HTTPStatus != 0 {
		httpStatus = strconv.Itoa(r.HTTPStatus)
	}
	rows := [][2]string{
		{"id", r.ID}, {"started_at", r.StartedAt.UTC().Format(time.RFC3339Nano)}, {"finished_at", r.FinishedAt.UTC().Format(time.RFC3339Nano)},
		{"latency", fmt.Sprintf("%dms", r.LatencyMS)}, {"plane", r.Plane}, {"provider", usageDash(r.Provider)}, {"resource_id", usageDash(r.ResourceID)},
		{"resource_version", usageDash(r.ResourceVersion)}, {"resource_digest", usageDash(r.ResourceDigest)},
		{"operation", usageDash(r.Operation)}, {"model_id", usageDash(r.ModelID)}, {"model_version", usageDash(r.ModelVersion)}, {"tool_name", usageDash(r.ToolName)}, {"skill_name", usageDash(r.SkillName)},
		{"principal_id", usageDash(r.PrincipalID)}, {"principal_display", usageDash(r.PrincipalDisplay)}, {"actor_id", usageDash(r.ActorID)}, {"actor_display", usageDash(r.ActorDisplay)}, {"client_id", usageDash(r.ClientID)}, {"request_id", usageDash(r.RequestID)}, {"parent_request_id", usageDash(r.ParentRequestID)},
		{"access_point_id", usageDash(r.AccessPointID)}, {"caller_kind", usageDash(r.CallerKind)}, {"budget_ids", usageDash(strings.Join(r.BudgetIDs, ", "))},
		{"trace_id", usageDash(r.TraceID)}, {"span_id", usageDash(r.SpanID)}, {"quota_attempt_id", usageDash(r.QuotaAttemptID)}, {"streaming", strconv.FormatBool(r.Streaming)}, {"session", strconv.FormatBool(r.Session)},
		{"usage_bound", usageDash(r.UsageBound)},
		{"status", r.Status}, {"http_status", httpStatus}, {"error_class", usageDash(r.ErrorClass)}, {"tool_policy_rule", usageDash(r.ToolPolicyRule)}, {"policy_id", usageDash(r.PolicyID)}, {"policy_rule", usageDash(r.PolicyRule)}, {"audit_policy_rules", usageDash(strings.Join(r.AuditPolicyRules, ", "))}, {"source", r.Source},
		{"requests", strconv.FormatInt(r.Requests, 10)},
		{"harness", usageDash(r.Harness)}, {"harness_version", usageDash(r.HarnessVersion)}, {"session_id", usageDash(r.SessionID)},
		{"client_request_id", usageDash(r.ClientRequestID)}, {"caller_span_id", usageDash(r.CallerSpanID)},
		{"tags", usageTagsCell(r.Tags)}, {"reported_attributes", usageTagsCell(r.ReportedAttributes)},
	}
	rows = append(rows, [2]string{"batch", strconv.FormatBool(r.Batch)}, [2]string{"image_size", usageDash(r.ImageSize)}, [2]string{"image_quality", usageDash(r.ImageQuality)}, [2]string{"service_tier", usageDash(r.ServiceTier)}, [2]string{"server_tools", usageServerTools(r.ServerTools)})
	for _, name := range usageledger.TokenCounters {
		rows = append(rows, [2]string{name, usageRecordCounter(r, name)})
	}
	// Modality splits are subsets of input_tokens / output_tokens, and the
	// per-TTL cache writes subsets of cache_write_tokens.
	for _, name := range append(append([]string{}, usageledger.ModalityCounters...), usageledger.CacheSubsetCounters...) {
		rows = append(rows, [2]string{name + " (subset)", usageUnitCounter(r, name)})
	}
	// Units are other quantities and are never added to tokens.
	for _, name := range usageledger.UnitCounters {
		rows = append(rows, [2]string{name + " (unit)", usageUnitCounter(r, name)})
	}
	rows = append(rows, [2]string{"cost", usageCost(r.Cost)})
	if r.Cost.PriceID != "" {
		rows = append(rows, [2]string{"  price_id", r.Cost.PriceID})
	}
	if r.Cost.BackfilledAt != nil {
		rows = append(rows, [2]string{"  backfilled_at", r.Cost.BackfilledAt.UTC().Format(time.RFC3339) + " (cost was unknown when the record was written)"})
	}
	rows = append(rows, usageRoutingRows(r)...)
	rows = append(rows, usageHookRows(r.Hooks)...)
	return append(rows, usageLimitRows(r.ProviderLimits)...)
}

// usageRoutingRows describes a routed exchange: strategy, backend, cache
// and each attempt in order.
func usageRoutingRows(r usageledger.Record) [][2]string {
	if len(r.Attempts) == 0 && r.Cache == nil {
		return nil
	}
	rows := [][2]string{{"routing_strategy", usageDash(r.RoutingStrategy)}, {"backend", usageBackendCell(r)}, {"cache", usageCacheCell(r)}}
	if r.CachedResponseUsage != nil {
		u := usageledger.Record{Usage: r.CachedResponseUsage}
		rows = append(rows, [2]string{"cached_response_usage", fmt.Sprintf("in %s out %s (not provider usage of this exchange)", usageRecordCounter(u, usageledger.CounterInput), usageRecordCounter(u, usageledger.CounterOutput))})
	}
	for i, a := range r.Attempts {
		cell := fmt.Sprintf("%s %dms", a.Outcome, a.DurationMS)
		if a.UpstreamStatus != 0 {
			cell += fmt.Sprintf(" status %d", a.UpstreamStatus)
		}
		if a.RetryAfterMS != nil {
			cell += fmt.Sprintf(" retry-after %dms", *a.RetryAfterMS)
		}
		if a.BreakerState != "" {
			cell += " breaker " + a.BreakerState
		}
		if a.Reason != "" {
			cell += " (" + a.Reason + ")"
		}
		backend := a.SurfaceRef
		if a.NativeModel != "" {
			backend += "/" + a.NativeModel
		}
		rows = append(rows, [2]string{fmt.Sprintf("  attempt %d %s", i+1, backend), cell})
	}
	return rows
}

func usageHookRows(s *usageledger.HookSummary) [][2]string {
	if s == nil {
		return [][2]string{{"hooks", "—"}}
	}
	rows := [][2]string{{"hooks", s.Decision}, {"  uninspected_parts", strconv.Itoa(s.UninspectedParts)}}
	if s.FailOpenUsed {
		rows = append(rows, [2]string{"  fail_open_used", "true"})
	}
	for _, result := range s.Results {
		var rules []string
		for _, rule := range result.Rules {
			rules = append(rules, fmt.Sprintf("%s×%d", rule.ID, rule.Count))
		}
		cell := fmt.Sprintf("%s %s %dms", result.Phase, result.Decision, result.DurationMS)
		if len(rules) > 0 {
			cell += " rules " + strings.Join(rules, ",")
		}
		if result.FailOpenUsed {
			cell += " fail-open"
		}
		rows = append(rows, [2]string{"  " + result.ID + " (" + result.Type + ")", cell})
	}
	return rows
}

// usageUnitCounter renders a modality split or unit; unreported is "unknown".
func usageUnitCounter(r usageledger.Record, name string) string {
	v := r.Usage.UnitCounter(name)
	if v == nil {
		return usageUnknown
	}
	cell := strconv.FormatInt(*v, 10)
	switch name {
	case usageledger.CounterGeneratedImages:
		if r.ImageSize != "" || r.ImageQuality != "" {
			cell += " (" + strings.TrimSpace(r.ImageSize+" "+r.ImageQuality) + ")"
		}
	case usageledger.CounterAudioInputMilliseconds, usageledger.CounterVoiceSessionMilliseconds, usageledger.CounterVideoOutputMilliseconds, usageledger.CounterToolDurationMilliseconds:
		cell += " ms (" + usageDuration(*v) + ")"
	case usageledger.CounterToolResponseBytes:
		cell += " bytes"
	}
	if r.UsageBound != "" {
		cell += " (" + r.UsageBound + ")"
	}
	return cell
}

func usageLimitInt(v *int64) string {
	if v == nil {
		return usageUnknown
	}
	return strconv.FormatInt(*v, 10)
}

func usageLimitWindow(w *providerlimits.Window) string {
	if w == nil {
		return "not reported"
	}
	cell := "remaining " + usageLimitInt(w.Remaining) + " of " + usageLimitInt(w.Limit)
	if w.ResetAt != nil {
		cell += ", resets " + w.ResetAt.UTC().Format(time.RFC3339)
	}
	return cell
}

// usageLimitRows renders the provider rate-limit metadata observed on the
// exchange. Fields the provider did not report are "unknown", never zero.
func usageLimitRows(l *providerlimits.Limits) [][2]string {
	if l == nil {
		return [][2]string{{"provider_limits", "none observed"}}
	}
	rows := [][2]string{{"provider_limits", l.Provider + " observed " + l.ObservedAt.UTC().Format(time.RFC3339)}}
	if l.HTTPStatus != 0 {
		rows = append(rows, [2]string{"  http_status", strconv.Itoa(l.HTTPStatus)})
	}
	rows = append(rows, [2]string{"  classification", usageDash(l.Classification)})
	retry := usageUnknown
	if l.RetryAfterMS != nil {
		retry = (time.Duration(*l.RetryAfterMS) * time.Millisecond).String()
	}
	rows = append(rows, [2]string{"  retry_after", retry},
		[2]string{"  requests", usageLimitWindow(l.Requests)}, [2]string{"  tokens", usageLimitWindow(l.Tokens)},
		[2]string{"  input_tokens", usageLimitWindow(l.InputTokens)}, [2]string{"  output_tokens", usageLimitWindow(l.OutputTokens)})
	return rows
}

var usageGroupHeader = map[string]string{
	"plane": "PLANE", "provider": "PROVIDER", "resource_id": "RESOURCE", "operation": "OPERATION",
	"model_id": "MODEL", "tool_name": "TOOL", "skill": "SKILL", "resource_digest": "DIGEST", "actor_id": "AGENT",
	"principal_id": "USER", "client_id": "CLIENT", "access_point_id": "ACCESS POINT", "caller_kind": "CALLER KIND", "status": "STATUS",
	"source": "SOURCE", "error_class": "ERROR CLASS", "policy_id": "POLICY", "policy_rule": "POLICY RULE", "usage_bound": "BOUND", "batch": "BATCH", "harness": "HARNESS", "hook_decision": "HOOKS",
	"billing_tier": "BILLING TIER", "workflow_loop": "WORKFLOW LOOP", "actor_origin": "ACTOR ORIGIN",
}

// usageTokens renders one summed token counter. A counter no record reported
// is "unknown"; a partially reported counter shows how many records lacked it.
func usageTokens(g usageledger.SummaryGroup, name string) string {
	sum, reported := g.Tokens[name]
	missing := g.TokensUnknown[name]
	cell := strconv.FormatInt(sum, 10)
	switch {
	case !reported:
		return usageUnknown
	case missing > 0:
		cell = fmt.Sprintf("%d (+%d unknown)", sum, missing)
	}
	if g.BoundedUsageRecords > 0 {
		// The sum includes counters that are not final.
		cell += fmt.Sprintf(" [incl. %d bounded]", g.BoundedUsageRecords)
	}
	return cell
}

func usageBoundedCounts(g usageledger.SummaryGroup) string {
	if g.BoundedUsageRecords == 0 {
		return "—"
	}
	parts := []string{}
	for _, p := range [][2]any{{usageledger.UsageLowerBound, g.LowerBoundRecords}, {usageledger.UsageAmbiguous, g.AmbiguousUsageRecords}, {usageledger.UsagePartial, g.PartialUsageRecords}} {
		if n := p[1].(int64); n > 0 {
			parts = append(parts, fmt.Sprintf("%s:%d", p[0], n))
		}
	}
	return fmt.Sprintf("%d (%s)", g.BoundedUsageRecords, strings.Join(parts, " "))
}

func usageCostTotals(g usageledger.SummaryGroup) string {
	if len(g.Cost) == 0 {
		return usageUnknown
	}
	parts := make([]string, 0, len(g.Cost))
	for _, c := range g.Cost {
		if wideOutput() {
			parts = append(parts, aiplex.FormatCostTotal(c))
		} else {
			parts = append(parts, shortMoney(c.Currency, c.Amount, c.Scale, c.Basis))
		}
	}
	return strings.Join(parts, "; ")
}

func usageUnknownCounts(g usageledger.SummaryGroup) string {
	if g.UnknownUsageRecords == 0 && g.UnknownCostRecords == 0 {
		return "—"
	}
	return fmt.Sprintf("usage:%d cost:%d", g.UnknownUsageRecords, g.UnknownCostRecords)
}

func usageGroupModality(g usageledger.SummaryGroup) string {
	return usageModalityText(func(name string) (int64, bool) { v, ok := g.ModalityTokens[name]; return v, ok })
}

// usageGroupUnits lists the units some record reported, with how many records
// reported each. Units no record reported are absent (unknown), never zero.
func usageGroupUnits(g usageledger.SummaryGroup) string {
	parts := []string{}
	for _, name := range usageledger.UnitCounters {
		v, ok := g.Units[name]
		if !ok {
			continue
		}
		value := usageUnitValue(name, v, "", "")
		if name != usageledger.CounterGeneratedImages {
			value = usageUnitLabel[name] + " " + value
		}
		parts = append(parts, fmt.Sprintf("%s (%d rec)", value, g.UnitRecords[name]))
	}
	if len(parts) == 0 {
		return "—"
	}
	return strings.Join(parts, ", ")
}

func usageGroupBatch(g usageledger.SummaryGroup) string {
	if g.BatchRecords == 0 {
		return "—"
	}
	return strconv.FormatInt(g.BatchRecords, 10)
}

func usageCacheHitRatio(g usageledger.SummaryGroup) string {
	if g.CacheHitRatio == nil {
		return usageUnknown
	}
	return fmt.Sprintf("%.1f%%", *g.CacheHitRatio*100)
}

func usageUncachedInput(g usageledger.SummaryGroup) string {
	if g.UncachedInputTokens == nil {
		return usageUnknown
	}
	return strconv.FormatInt(*g.UncachedInputTokens, 10)
}

func usageSuccessRate(g usageledger.SummaryGroup) string {
	if g.SuccessRate == nil {
		return usageUnknown
	}
	return fmt.Sprintf("%.1f%%", *g.SuccessRate*100)
}

// usageSummaryTable renders summary groups: requests, errors, tokens, cache hit
// ratio and cost by default; -o wide adds distinct principals, success rate,
// cache reads/writes, uncached input, modalities, units, batch and the
// unknown/bounded counts.
func usageSummaryTable(s *usageledger.Summary) *outTable {
	var cols []column
	for _, field := range s.GroupBy {
		name := usageGroupHeader[field]
		if tag, ok := strings.CutPrefix(field, usageledger.TagGroupPrefix); ok {
			name = "TAG " + strings.ToUpper(tag)
		}
		if name == "" {
			name = strings.ToUpper(field)
		}
		c := col(name)
		if field == "principal_id" || field == "actor_id" || field == "resource_digest" {
			c = c.trunc(truncMiddle)
		}
		cols = append(cols, c)
	}
	if s.Bucket != "" {
		cols = append(cols, col("BUCKET"))
	}
	cols = append(cols, col("REQUESTS"), col("ERRORS"), col("DENIED"), col("IN"), col("OUT"), wideCol("CACHE-R"), wideCol("CACHE-W"), col("CACHE HIT"), wideCol("UNCACHED IN"), wideCol("MODALITY"), wideCol("UNITS"), wideCol("BATCH"), col("COST"), wideCol("UNKNOWN"), wideCol("BOUNDED"), wideCol("DISTINCT PRINCIPALS"), wideCol("SUCCESS RATE"))
	withFeedback := false
	for _, g := range s.Groups {
		withFeedback = withFeedback || g.Feedback != nil
	}
	if withFeedback {
		cols = append(cols, wideCol("FEEDBACK"))
	}
	t := newTable(cols...)
	for _, g := range s.Groups {
		var row []string
		for _, field := range s.GroupBy {
			v := g.Key[field]
			if label := g.Labels[field]; label != "" && !wideOutput() {
				v = label
			} else if field == "principal_id" && !wideOutput() {
				v = shortPrincipal(v)
			}
			if v == "" {
				// A request that names no model (a tool call) or no tool (a
				// model call) falls in the empty group; say so plainly.
				switch field {
				case "model_id":
					v = "(no model)"
				case "tool_name":
					v = "(no tool)"
				case "skill":
					v = "(no skill)"
				case "resource_digest":
					v = "(no digest)"
				}
			}
			row = append(row, usageDash(v))
		}
		if s.Bucket != "" {
			start := "—"
			if g.BucketStart != nil {
				start = g.BucketStart.UTC().Format("2006-01-02T15:04Z")
			}
			row = append(row, start)
		}
		row = append(row, strconv.FormatInt(g.Requests, 10), strconv.FormatInt(g.Errors, 10), strconv.FormatInt(g.Denied, 10),
			usageTokens(g, usageledger.CounterInput), usageTokens(g, usageledger.CounterOutput),
			usageTokens(g, usageledger.CounterCacheRead), usageGroupCacheWrite(g), usageCacheHitRatio(g), usageUncachedInput(g),
			usageGroupModality(g), usageGroupUnits(g), usageGroupBatch(g), usageCostTotals(g), usageUnknownCounts(g), usageBoundedCounts(g),
			strconv.Itoa(g.DistinctPrincipals), usageSuccessRate(g))
		if withFeedback {
			row = append(row, usageFeedbackCell(g))
		}
		t.add(row...)
	}
	return t
}

// ---- prices --------------------------------------------------------------

func usagePricesCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "prices",
		Short: "Manage model prices used to estimate cost (writes need the admin role)",
		Long: `Without a configured price a record's cost is unknown unless quota settles it.
Prices are revisioned resources: replacing or deleting one needs its current
revision, so concurrent edits are never silently overwritten.`,
	}
	cmd.AddCommand(usagePricesListCmd(), usagePricesGetCmd(), usagePricesSetCmd(), usagePricesDeleteCmd(), usagePricesCatalogCmd(), usagePricesBackfillCmd(), usagePricesSyncCmd())
	return cmd
}

func usagePriceMeters(p usageledger.Price) string {
	names := slices.Sorted(maps.Keys(p.Meters))
	parts := make([]string, 0, len(names))
	for _, name := range names {
		rate := p.Meters[name]
		parts = append(parts, fmt.Sprintf("%s=%d/%d", name, rate.Numerator, rate.Denominator))
	}
	return strings.Join(parts, " ")
}

// usagePriceSelectors lists the selectors that narrow a price.
func usagePriceSelectors(p usageledger.Price) string {
	parts := []string{}
	if p.Batch != nil {
		parts = append(parts, "batch="+strconv.FormatBool(*p.Batch))
	}
	if p.ImageSize != "" {
		parts = append(parts, "image_size="+p.ImageSize)
	}
	if p.ImageQuality != "" {
		parts = append(parts, "image_quality="+p.ImageQuality)
	}
	if p.ServiceTier != "" {
		parts = append(parts, "service_tier="+p.ServiceTier)
	}
	for _, tier := range p.Tiers {
		parts = append(parts, fmt.Sprintf("tier>%d", tier.AboveInputTokens))
	}
	if len(parts) == 0 {
		return "—"
	}
	return strings.Join(parts, " ")
}

func usageEffective(p usageledger.Price) string {
	if p.EffectiveFrom == nil && p.EffectiveUntil == nil {
		return "always"
	}
	from, until := "…", "…"
	if p.EffectiveFrom != nil {
		from = p.EffectiveFrom.UTC().Format("2006-01-02")
	}
	if p.EffectiveUntil != nil {
		until = p.EffectiveUntil.UTC().Format("2006-01-02")
	}
	return from + " → " + until
}

func usagePricesListCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Short:   "List configured model prices",
		Example: "  aiplex usage prices list\n  aiplex usage prices list -o wide",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			prices, err := newClient().ListModelPrices(cmd.Context())
			if err != nil {
				return fmt.Errorf("list prices: %w", err)
			}
			if prices == nil {
				prices = []aiplex.ModelPriceResource{}
			}
			if usageMachineOutput() {
				usagePrint(prices)
				return nil
			}
			if len(prices) == 0 {
				fmt.Println("No prices configured. Cost is unknown until a price is set or quota settles it.")
				fmt.Println("Set one with: aiplex usage prices set <model> --input-per-mtok 3 --output-per-mtok 15")
				return nil
			}
			t := newTable(keyCol("ID"), col("MODEL"), wideCol("PROVIDER"), col("PRICE"), wideCol("CURRENCY"), wideCol("SCALE"), wideCol("METERS (money per denominator)"), col("SELECTORS"), col("EFFECTIVE"), wideCol("REVISION"))
			for _, p := range prices {
				t.add(p.ID, p.Price.ModelID, usageDash(p.Price.Provider), humanPriceMeters(p.Price), p.Price.Currency, strconv.Itoa(int(p.Price.Scale)), usagePriceMeters(p.Price), usagePriceSelectors(p.Price), usageEffective(p.Price), strconv.FormatUint(p.Revision, 10))
			}
			t.render(os.Stdout)
			return nil
		},
	}
}

func usagePricesGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "get <id>",
		Short:   "Show one price and its current revision",
		Example: "  aiplex usage prices get mock-gpt\n  aiplex usage prices get mock-gpt -o json",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			price, err := newClient().GetModelPrice(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("get price: %w", err)
			}
			if usageMachineOutput() {
				usagePrint(price)
				return nil
			}
			p := price.Price
			fmt.Printf("Price %s (revision %d)\n", price.ID, price.Revision)
			fmt.Printf("  Model:      %s\n", p.ModelID)
			if p.Provider != "" {
				fmt.Printf("  Provider:   %s\n", p.Provider)
			}
			fmt.Printf("  Rates:      %s\n", humanPriceMeters(p))
			fmt.Printf("  Stored as:  %s %s, scale %d\n", p.Currency, usagePriceMeters(p), p.Scale)
			fmt.Printf("  Selectors:  %s\n", usagePriceSelectors(p))
			fmt.Printf("  Effective:  %s\n", usageEffective(p))
			return nil
		},
	}
}

type priceFlags struct {
	file, currency, provider                             string
	input, output, cacheRead, cacheWrite, reasoning, req string
	scale                                                uint8
	revision                                             uint64
}

var priceMeterFlags = []struct{ flag, meter string }{
	{"input-per-mtok", usageledger.MeterInput}, {"output-per-mtok", usageledger.MeterOutput},
	{"cache-read-per-mtok", usageledger.MeterCacheRead}, {"cache-write-per-mtok", usageledger.MeterCacheWrite},
	{"reasoning-per-mtok", usageledger.MeterReasoning}, {"per-request", usageledger.MeterRequests},
}

func usagePricesSetCmd() *cobra.Command {
	var f priceFlags
	cmd := &cobra.Command{
		Use:   "set <model> --input-per-mtok <price> --output-per-mtok <price> [--currency USD]",
		Short: "Set a model's price per million tokens (or -f for a full spec)",
		Long: `Sets the price used to estimate cost for one model. Prices are given per
million tokens (or per request) as decimals and converted to the exact rational
form the API stores: no floating point, no rounding. With aiplex dev the mock
model already has a placeholder price.

When the price exists, only the rates you pass change (the revision is read for
you; a concurrent change fails with a conflict). Changing --scale or
--currency of an existing price needs every rate it should keep.

-f reads a full specification (id, model_id, currency, scale, meters, ...),
creating it or replacing the existing one. --revision pins the revision you
expect instead of reading it.`,
		Example: `  aiplex usage prices set gpt-4o-mini --input-per-mtok 0.15 --output-per-mtok 0.60
  aiplex usage prices set claude-sonnet-4 --input-per-mtok 3 --output-per-mtok 15 --cache-read-per-mtok 0.30 --currency USD
  aiplex usage prices set gpt-4o-mini --output-per-mtok 0.50
  aiplex usage prices set -f gemini-flash.json`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c := newClient()
			ctx := cmd.Context()
			if f.file != "" {
				if len(args) > 0 {
					return usageError("give either <model> with rate flags or -f <file>, not both")
				}
				var price aiplex.ModelPrice
				rf, err := readSpecEnvelope(f.file, cmd.InOrStdin(), &price, "price", "spec")
				if err != nil {
					return fmt.Errorf("read price: %w", err)
				}
				if rf.record && rf.id != "" {
					if price.ID == "" {
						price.ID = rf.id
					} else if price.ID != rf.id {
						return usageError(fmt.Sprintf("record id %q differs from price id %q", rf.id, price.ID))
					}
				}
				revision := f.revision
				if !cmd.Flags().Changed("revision") {
					if current, err := c.GetModelPrice(ctx, price.ID); err == nil {
						revision = current.Revision
					} else if !spIsNotFound(err) {
						return fmt.Errorf("read price: %w", err)
					}
				}
				saved, err := c.PutModelPrice(ctx, price, revision)
				if err != nil {
					return usagePriceError(cmd, "set price", price.ID, err)
				}
				return printSavedPrice(saved, revision > 0)
			}
			if len(args) == 0 {
				return usageError("missing <model>", "Example: aiplex usage prices set gpt-4o-mini --input-per-mtok 0.15 --output-per-mtok 0.60", "Or a full specification: aiplex usage prices set -f price.json")
			}
			model := args[0]
			given := false
			for _, m := range priceMeterFlags {
				given = given || cmd.Flags().Changed(m.flag)
			}
			if !given {
				return usageError("give at least one rate, e.g. --input-per-mtok 3 --output-per-mtok 15", "Rates: --input-per-mtok --output-per-mtok --cache-read-per-mtok --cache-write-per-mtok --reasoning-per-mtok --per-request")
			}
			var price aiplex.ModelPrice
			var revision uint64
			current, err := c.GetModelPrice(ctx, model)
			switch {
			case err == nil:
				price, revision = current.Price, current.Revision
				if (cmd.Flags().Changed("scale") && f.scale != price.Scale) || (cmd.Flags().Changed("currency") && f.currency != price.Currency) {
					for _, m := range priceMeterFlags {
						if _, kept := price.Meters[m.meter]; kept && !cmd.Flags().Changed(m.flag) {
							return usageError(fmt.Sprintf("changing --scale or --currency of price %s needs every rate it should keep; --%s is missing", model, m.flag))
						}
					}
					price.Meters = map[string]usageledger.Rational{}
				}
			case spIsNotFound(err):
				price = aiplex.ModelPrice{ID: model, ModelID: model, Currency: "USD", Scale: 6, Meters: map[string]usageledger.Rational{}}
			default:
				return fmt.Errorf("read price: %w", err)
			}
			if cmd.Flags().Changed("currency") {
				price.Currency = strings.ToUpper(f.currency)
			}
			if cmd.Flags().Changed("scale") {
				price.Scale = f.scale
			}
			if cmd.Flags().Changed("provider") {
				price.Provider = f.provider
			}
			if cmd.Flags().Changed("revision") {
				revision = f.revision
			}
			values := map[string]string{"input-per-mtok": f.input, "output-per-mtok": f.output, "cache-read-per-mtok": f.cacheRead, "cache-write-per-mtok": f.cacheWrite, "reasoning-per-mtok": f.reasoning, "per-request": f.req}
			if price.Meters == nil {
				price.Meters = map[string]usageledger.Rational{}
			}
			for _, m := range priceMeterFlags {
				if !cmd.Flags().Changed(m.flag) {
					continue
				}
				var rate usageledger.Rational
				var e error
				if m.meter == usageledger.MeterRequests {
					rate, e = perUnitRate(values[m.flag], price.Scale)
				} else {
					rate, e = perMillionRate(values[m.flag], price.Scale)
				}
				if e != nil {
					return usageError("--" + m.flag + ": " + e.Error())
				}
				price.Meters[m.meter] = rate
			}
			saved, err := c.PutModelPrice(ctx, price, revision)
			if err != nil {
				return usagePriceError(cmd, "set price", model, err)
			}
			return printSavedPrice(saved, revision > 0)
		},
	}
	fl := cmd.Flags()
	fl.StringVarP(&f.file, "file", "f", "", "Full price specification (JSON or YAML)")
	fl.StringVar(&f.input, "input-per-mtok", "", "Price per million input tokens, e.g. 3 or 0.075")
	fl.StringVar(&f.output, "output-per-mtok", "", "Price per million output tokens")
	fl.StringVar(&f.cacheRead, "cache-read-per-mtok", "", "Price per million cached input tokens read")
	fl.StringVar(&f.cacheWrite, "cache-write-per-mtok", "", "Price per million cache-write tokens")
	fl.StringVar(&f.reasoning, "reasoning-per-mtok", "", "Price per million reasoning tokens, charged on top of output (only for providers that report them separately)")
	fl.StringVar(&f.req, "per-request", "", "Price per request")
	fl.StringVar(&f.currency, "currency", "USD", "Three-letter currency code")
	fl.Uint8Var(&f.scale, "scale", 6, "Decimal places costs are computed to (6 = millionths)")
	fl.StringVar(&f.provider, "provider", "", "Only apply to records from this provider")
	fl.Uint64Var(&f.revision, "revision", 0, "Expected current revision (default: read it for you)")
	return cmd
}

func printSavedPrice(saved *aiplex.ModelPriceResource, updated bool) error {
	if usageMachineOutput() {
		usagePrint(saved)
		return nil
	}
	verb := "Created"
	if updated {
		verb = "Updated"
	}
	fmt.Printf("%s price %s (revision %d): %s\n", verb, saved.ID, saved.Revision, humanPriceMeters(saved.Price))
	return nil
}

func usagePricesDeleteCmd() *cobra.Command {
	var revision uint64
	var yes bool
	cmd := &cobra.Command{
		Use:     "delete <id>",
		Short:   "Delete a price (uses the current revision unless --revision is given)",
		Example: "  aiplex usage prices delete gemini-flash --yes",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client := newClient()
			if revision == 0 {
				current, err := client.GetModelPrice(cmd.Context(), args[0])
				if err != nil {
					return fmt.Errorf("delete price: %w", err)
				}
				revision = current.Revision
			}
			if err := confirm(cmd, yes, "Delete price "+args[0]+"? Cost of new records for its model becomes unknown."); err != nil {
				return err
			}
			if err := client.DeleteModelPrice(cmd.Context(), args[0], revision); err != nil {
				return usagePriceError(cmd, "delete price", args[0], err)
			}
			fmt.Printf("Deleted price %s (revision %d).\n", args[0], revision)
			return nil
		},
	}
	cmd.Flags().Uint64Var(&revision, "revision", 0, "Expected revision")
	addYesFlag(cmd, &yes)
	return cmd
}

func usagePriceError(cmd *cobra.Command, action, id string, err error) error {
	if aiplex.IsRevisionConflict(err) {
		return &cliError{msg: fmt.Sprintf("%s: price %q was changed by someone else since it was read", action, id), code: exitConflict, err: err,
			hints: []string{"Nothing was changed.", "See the current price with: aiplex usage prices get " + id, rerunHint(cmd)}}
	}
	return fmt.Errorf("%s: %w", action, err)
}
