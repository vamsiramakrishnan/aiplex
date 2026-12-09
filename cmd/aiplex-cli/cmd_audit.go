package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

type auditFilterFlags struct {
	resourceKind string
	resourceID   string
	action       string
	principalID  string
	query        string
	cursor       string
	since        string
	until        string
	statusCode   int
}

func addAuditFilterFlags(cmd *cobra.Command, f *auditFilterFlags) {
	fl := cmd.Flags()
	fl.StringVar(&f.resourceKind, "resource-kind", "", "Filter by resource kind (e.g. access-point, budget, role-binding)")
	fl.StringVar(&f.resourceID, "resource-id", "", "Filter by resource ID")
	fl.StringVar(&f.action, "action", "", "Filter by audit action")
	fl.StringVar(&f.principalID, "principal", "", "Filter by canonical principal ID")
	fl.StringVar(&f.query, "query", "", "Substring search across action, resource, path, principal, request ID and summary")
	fl.IntVar(&f.statusCode, "status-code", 0, "Filter by HTTP status code (1-599)")
	fl.StringVar(&f.since, "since", "", "Start of window: duration like 24h, 7d, or an RFC3339 time")
	fl.StringVar(&f.until, "until", "", "End of window: duration ago like 1h, or an RFC3339 time")
	fl.StringVar(&f.cursor, "cursor", "", "Continue from the next_cursor of a previous page or export")
}

func buildAuditListOptions(cmd *cobra.Command, f auditFilterFlags, limit int, forExport bool) (*aiplex.AuditListOptions, error) {
	if cmd.Flags().Changed("status-code") && (f.statusCode < 1 || f.statusCode > 599) {
		return nil, usageError("--status-code must be between 1 and 599")
	}
	if !forExport && cmd.Flags().Changed("limit") && (limit < 1 || limit > audit.MaxLimit) {
		return nil, usageError(fmt.Sprintf("--limit must be between 1 and %d", audit.MaxLimit))
	}
	if !forExport && limit < 0 {
		return nil, usageError(fmt.Sprintf("--limit must be between 1 and %d", audit.MaxLimit))
	}
	now := time.Now()
	sinceT, err := parseUsageTime(f.since, now)
	if err != nil {
		return nil, usageError("--since: " + err.Error())
	}
	untilT, err := parseUsageTime(f.until, now)
	if err != nil {
		return nil, usageError("--until: " + err.Error())
	}
	if !sinceT.IsZero() && !untilT.IsZero() && untilT.Before(sinceT) {
		return nil, usageError("--until must not precede --since")
	}
	return &aiplex.AuditListOptions{
		ResourceKind: strings.TrimSpace(f.resourceKind),
		ResourceID:   strings.TrimSpace(f.resourceID),
		Action:       strings.TrimSpace(f.action),
		PrincipalID:  strings.TrimSpace(f.principalID),
		Query:        strings.TrimSpace(f.query),
		StatusCode:   f.statusCode,
		Since:        sinceT,
		Until:        untilT,
		Limit:        limit,
		Cursor:       strings.TrimSpace(f.cursor),
	}, nil
}

func auditCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "audit",
		Short: "Inspect and export tenant audit logs",
		Long: `Browse and export the content-free, tenant-scoped audit log of configuration
mutations. Audit entries store canonical identifiers and routing metadata;
prompts, tokens and secret values are never recorded.

When the API has no audit store configured, audit commands fail closed with
503 AUDIT_UNAVAILABLE rather than reporting an empty log.`,
		Example: `  aiplex audit list --limit 20
  aiplex audit list --resource-kind budget --since 24h
  aiplex audit export --since 7d -o json`,
	}
	cmd.AddCommand(auditListCmd(), auditExportCmd())
	return cmd
}

func auditContinueCommand(subcmd string, cmd *cobra.Command, next string) string {
	flags := []string{"resource-kind", "resource-id", "action", "principal", "query", "status-code", "since", "until"}
	if subcmd == "list" {
		flags = append(flags, "limit")
	}
	return listContinueCommand("aiplex audit "+subcmd, cmd, flags, next)
}

func auditListCmd() *cobra.Command {
	var f auditFilterFlags
	var limit int
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List tenant audit log events, newest first",
		Long: `List cursor-paginated audit events for the current tenant, newest first.
Pass --cursor with the previous page's next_cursor to fetch older events.`,
		Example: `  aiplex audit list
  aiplex audit list --resource-kind access-point --since 24h --limit 50
  aiplex audit list --cursor TOKEN -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts, err := buildAuditListOptions(cmd, f, limit, false)
			if err != nil {
				return err
			}
			page, err := newClient().ListAuditEvents(cmd.Context(), opts)
			if err != nil {
				return fmt.Errorf("list audit events: %w", err)
			}
			if spStructured(cmd, page) {
				return nil
			}
			renderAuditListPage(cmd, page)
			return nil
		},
	}
	addAuditFilterFlags(cmd, &f)
	cmd.Flags().IntVar(&limit, "limit", 0, fmt.Sprintf("Page size, 1 to %d (default %d)", audit.MaxLimit, audit.DefaultLimit))
	return cmd
}

func renderAuditListPage(cmd *cobra.Command, page *aiplex.AuditPage) {
	out := cmd.OutOrStdout()
	if len(page.Events) == 0 && page.NextCursor != "" {
		_, _ = fmt.Fprintln(out, "No matching audit events on this page; more pages are available.")
		_, _ = fmt.Fprintf(out, "Continue with: %s\n", auditContinueCommand("list", cmd, page.NextCursor))
		return
	}
	if len(page.Events) == 0 {
		_, _ = fmt.Fprintln(out, "No audit events match.")
		return
	}
	t := newTable(
		col("TIMESTAMP"),
		col("ACTION"),
		col("KIND"),
		idCol("RESOURCE"),
		idCol("PRINCIPAL"),
		col("STATUS"),
		wideCol("ACTOR"),
		wideCol("METHOD"),
		wideCol("PATH"),
		wideCol("DURATION"),
		wideCol("REQUEST ID"),
		wideCol("TRACE"),
		wideCol("SUMMARY"),
	)
	for _, ev := range page.Events {
		status := spUnknown
		if ev.StatusCode > 0 {
			status = strconv.Itoa(ev.StatusCode)
		}
		dur := spUnknown
		if ev.DurationMS >= 0 {
			dur = strconv.FormatInt(ev.DurationMS, 10) + "ms"
		}
		t.add(
			runsTime(ev.Timestamp),
			orUnknown(ev.Action),
			orUnknown(ev.ResourceKind),
			spDash(ev.ResourceID),
			orUnknown(ev.PrincipalID),
			status,
			spDash(ev.ActorID),
			spDash(ev.Method),
			spDash(ev.Path),
			dur,
			spDash(ev.RequestID),
			spDash(ev.TraceID),
			spDash(ev.Summary),
		)
	}
	t.render(out)
	_, _ = fmt.Fprintf(out, "\n%d audit event(s)\n", len(page.Events))
	if page.NextCursor != "" {
		_, _ = fmt.Fprintf(out, "Continue with: %s\n", auditContinueCommand("list", cmd, page.NextCursor))
	}
}

type auditExportStructured struct {
	Events     []aiplex.AuditEvent       `json:"events"`
	Trailer    aiplex.AuditExportTrailer `json:"trailer"`
	NextCursor string                    `json:"next_cursor,omitempty"`
	Truncated  bool                      `json:"truncated"`
}

func auditExportCmd() *cobra.Command {
	var f auditFilterFlags
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Export tenant audit events as NDJSON and verify the export trailer",
		Long: `Streams tenant audit events from GET /api/v1/audit/export and verifies the
terminating export trailer.

In default output mode, each event and the final trailer are written as NDJSON
lines to stdout, with status and any resume cursor written to stderr. With
-o json or -o yaml, one structured object {events, trailer, truncated, next_cursor}
is written to stdout.

Fail-closed exit status:
  - export_status "complete"  -> exits 0
  - export_status "truncated" -> writes received events and resume cursor, exits 1
  - export_status "error", missing trailer, or unknown status -> exits 1`,
		Example: `  aiplex audit export --since 24h
  aiplex audit export --resource-kind access-point --since 7d -o json
  aiplex audit export --cursor TOKEN`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts, err := buildAuditListOptions(cmd, f, 0, true)
			if err != nil {
				return err
			}
			if machineOutput() {
				return runAuditExportStructured(cmd, opts)
			}
			return runAuditExportNDJSON(cmd, opts)
		},
	}
	addAuditFilterFlags(cmd, &f)
	return cmd
}

func runAuditExportStructured(cmd *cobra.Command, opts *aiplex.AuditListOptions) error {
	res, err := newClient().ExportAuditEvents(cmd.Context(), opts)
	if res != nil {
		events := res.Events
		if events == nil {
			events = []aiplex.AuditEvent{}
		}
		spStructured(cmd, auditExportStructured{
			Events:     events,
			Trailer:    res.Trailer,
			NextCursor: res.NextCursor,
			Truncated:  res.Truncated,
		})
	}
	if err != nil {
		return explainAuditExportError(cmd, res, err)
	}
	return checkAuditExportTrailer(cmd, &res.Trailer)
}

func runAuditExportNDJSON(cmd *cobra.Command, opts *aiplex.AuditListOptions) error {
	out := cmd.OutOrStdout()
	enc := json.NewEncoder(out)
	var written int
	trailer, err := newClient().StreamAuditExport(cmd.Context(), opts, func(ev aiplex.AuditEvent) error {
		if encErr := enc.Encode(ev); encErr != nil {
			return fmt.Errorf("write audit event: %w", encErr)
		}
		written++
		return nil
	})
	if trailer != nil {
		if encErr := enc.Encode(trailer); encErr != nil {
			return fmt.Errorf("write audit export trailer: %w", encErr)
		}
	}
	if err != nil {
		var partial *aiplex.AuditExportResult
		if trailer != nil {
			partial = &aiplex.AuditExportResult{
				Trailer:    *trailer,
				NextCursor: trailer.NextCursor,
				Truncated:  trailer.ExportStatus == audit.ExportStatusTruncated,
			}
		}
		return explainAuditExportError(cmd, partial, err)
	}
	if err := checkAuditExportTrailer(cmd, trailer); err != nil {
		return err
	}
	writeAuditExportCompleteNote(cmd.ErrOrStderr(), written)
	return nil
}

func writeAuditExportCompleteNote(w io.Writer, count int) {
	_, _ = fmt.Fprintf(w, "Exported %d audit event(s) (export_status: complete).\n", count)
}

func explainAuditExportError(cmd *cobra.Command, partial *aiplex.AuditExportResult, err error) error {
	if partial != nil && partial.Trailer.ExportStatus == audit.ExportStatusError {
		msg := partial.Trailer.Error
		if msg == "" {
			msg = "the server reported export_status=error"
		}
		hints := []string{fmt.Sprintf("Received %d event(s) before the export failed.", partial.Trailer.Events)}
		if partial.NextCursor != "" {
			hints = append(hints, "Resume with: "+auditContinueCommand("export", cmd, partial.NextCursor))
		}
		return &cliError{code: exitError, msg: "audit export failed: " + msg, hints: hints, err: err}
	}
	return fmt.Errorf("export audit events: %w", err)
}

func checkAuditExportTrailer(cmd *cobra.Command, trailer *aiplex.AuditExportTrailer) error {
	if trailer == nil {
		return newCLIError(exitError, "audit export ended without an export trailer; the export cannot be verified as complete")
	}
	switch trailer.ExportStatus {
	case audit.ExportStatusComplete:
		return nil
	case audit.ExportStatusTruncated:
		hints := []string{"The export hit the server's row limit and is NOT complete."}
		if trailer.NextCursor != "" {
			hints = append(hints, "Resume with: "+auditContinueCommand("export", cmd, trailer.NextCursor))
		}
		return newCLIError(exitError, fmt.Sprintf("audit export truncated after %d event(s)", trailer.Events), hints...)
	case audit.ExportStatusError:
		msg := trailer.Error
		if msg == "" {
			msg = "the server reported an export error"
		}
		hints := []string{}
		if trailer.NextCursor != "" {
			hints = append(hints, "Resume with: "+auditContinueCommand("export", cmd, trailer.NextCursor))
		}
		return newCLIError(exitError, "audit export failed: "+msg, hints...)
	default:
		return newCLIError(exitError, fmt.Sprintf("audit export returned unrecognized export_status %q; treating export as incomplete", trailer.ExportStatus))
	}
}
