package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func alertsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:         "alerts",
		Aliases:     []string{"alert"},
		Short:       "Manage alert webhooks and inspect supported alert event types",
		Annotations: map[string]string{"kind": "alert webhook"},
		Long: `Manage the webhooks that receive a tenant's alerts. 'aiplex alerts events'
lists every alert and what it means.

Signing credentials are secret references (signing_secret_ref), never secret
values. Writes and deletes use If-Match revision checking so stale edits are
refused (exit 5).`,
		Example: `  aiplex alerts events
  aiplex alerts list
  aiplex alerts apply -f webhook.yaml
  aiplex alerts test ops-slack`,
	}
	cmd.AddCommand(
		alertsEventsCmd(),
		alertsListCmd(),
		alertsGetCmd(),
		alertsApplyCmd(),
		alertsDeleteCmd(),
		alertsTestCmd(),
	)
	registerLister("alerts", func(ctx context.Context, c *aiplex.Client) ([]string, error) {
		list, err := c.ListAlertWebhooks(ctx)
		if err != nil {
			return nil, err
		}
		ids := make([]string, 0, len(list))
		for _, w := range list {
			ids = append(ids, w.ID)
		}
		return ids, nil
	})
	return cmd
}

func alertsEventsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "events",
		Short:   "List supported alert event types and payload formats",
		Example: "  aiplex alerts events\n  aiplex alerts events -o json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			catalog, err := newClient().ListAlertEventTypes(cmd.Context())
			if err != nil {
				return fmt.Errorf("list alert event types: %w", err)
			}
			if spStructured(cmd, catalog) {
				return nil
			}
			out := cmd.OutOrStdout()
			t := newTable(keyCol("EVENT"), col("SEVERITY"), col("MEANING"))
			for _, e := range catalog.EventTypes {
				t.add(e.Type, strings.Join(e.Severities, ", "), e.Description)
			}
			if len(catalog.EventTypes) == 0 { // the server is release 2.2 or earlier
				for _, name := range catalog.Events {
					t.add(name, spUnknown, spUnknown)
				}
			}
			t.render(out)
			_, _ = fmt.Fprintf(out, "\nFormats: %s\n", strings.Join(catalog.Formats, ", "))
			return nil
		},
	}
}

func alertsListCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Short:   "List alert webhooks",
		Example: "  aiplex alerts list\n  aiplex alerts list -o wide",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			list, err := newClient().ListAlertWebhooks(cmd.Context())
			if err != nil {
				return fmt.Errorf("list alert webhooks: %w", err)
			}
			if spStructured(cmd, list) {
				return nil
			}
			out := cmd.OutOrStdout()
			if len(list) == 0 {
				_, _ = fmt.Fprintln(out, "No alert webhooks configured. Create one with: aiplex alerts apply -f webhook.yaml")
				return nil
			}
			t := newTable(
				keyCol("ID"),
				col("ENABLED"),
				col("FORMAT"),
				idCol("URL"),
				col("EVENTS"),
				col("REV"),
				wideCol("DISPLAY NAME"),
				wideCol("SECRET REF"),
				wideCol("BUDGETS"),
				wideCol("TIMEOUT"),
			)
			for _, rec := range list {
				s := rec.Spec
				timeout := spUnknown
				if s.TimeoutMS > 0 {
					timeout = strconv.Itoa(s.TimeoutMS) + "ms"
				}
				t.add(
					rec.ID,
					strconv.FormatBool(s.Enabled),
					orUnknown(s.Format),
					orUnknown(s.URL),
					spJoin(s.Events),
					strconv.FormatUint(rec.Revision, 10),
					spDash(s.DisplayName),
					spDash(s.SigningSecretRef),
					spJoin(s.BudgetIDs),
					timeout,
				)
			}
			t.render(out)
			return nil
		},
	}
}

func alertsGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "get <id>",
		Short:   "Show one alert webhook",
		Example: "  aiplex alerts get ops-slack\n  aiplex alerts get ops-slack -o yaml > webhook.yaml",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			rec, err := newClient().GetAlertWebhook(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("get alert webhook: %w", err)
			}
			if spStructured(cmd, rec) {
				return nil
			}
			out := cmd.OutOrStdout()
			s := rec.Spec
			_, _ = fmt.Fprintf(out, "Alert webhook %s (revision %d)\n", rec.ID, rec.Revision)
			_, _ = fmt.Fprintf(out, "  Display name: %s\n", spDash(s.DisplayName))
			_, _ = fmt.Fprintf(out, "  Enabled:      %t\n", s.Enabled)
			_, _ = fmt.Fprintf(out, "  Format:       %s\n", orUnknown(s.Format))
			_, _ = fmt.Fprintf(out, "  URL:          %s\n", orUnknown(s.URL))
			_, _ = fmt.Fprintf(out, "  Events:       %s\n", spJoin(s.Events))
			if len(s.BudgetIDs) > 0 {
				_, _ = fmt.Fprintf(out, "  Budgets:      %s\n", spJoin(s.BudgetIDs))
			}
			if s.SigningSecretRef != "" {
				_, _ = fmt.Fprintf(out, "  Secret ref:   %s (reference only)\n", s.SigningSecretRef)
			}
			if s.TimeoutMS > 0 {
				_, _ = fmt.Fprintf(out, "  Timeout:      %dms\n", s.TimeoutMS)
			}
			_, _ = fmt.Fprintf(out, "Next: aiplex alerts test %s\n", rec.ID)
			return nil
		},
	}
}

func decodeAlertWebhookFile(raw []byte, argID string) (aiplex.AlertWebhookSpec, *uint64, error) {
	rf, err := spSplitRecord(raw)
	if err != nil {
		return aiplex.AlertWebhookSpec{}, nil, usageError("invalid alert webhook file: " + err.Error())
	}
	spec := aiplex.AlertWebhookSpec{Enabled: true} // unless the file says otherwise
	dec := json.NewDecoder(bytes.NewReader(rf.spec))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&spec); err != nil {
		return aiplex.AlertWebhookSpec{}, nil, usageError("invalid alert webhook specification: " + err.Error())
	}
	if spec.ID == "" && rf.id != "" {
		spec.ID = rf.id
	}
	if argID != "" {
		if spec.ID != "" && spec.ID != argID {
			return aiplex.AlertWebhookSpec{}, nil, usageError(fmt.Sprintf("webhook id %q on the command line differs from %q in the file", argID, spec.ID))
		}
		spec.ID = argID
	}
	if strings.TrimSpace(spec.ID) == "" {
		return aiplex.AlertWebhookSpec{}, nil, usageError("webhook id is required (pass it as an argument or set id in the file)")
	}
	if err := spec.Validate(isLoopbackURL(resolveAPIURL())); err != nil {
		return aiplex.AlertWebhookSpec{}, nil, usageError("invalid alert webhook specification: " + err.Error())
	}
	return spec, rf.revision, nil
}

func alertsApplyCmd() *cobra.Command {
	var file string
	var expectedRev uint64
	cmd := &cobra.Command{
		Use:     "apply [id] -f <file>",
		Aliases: []string{"put"},
		Short:   "Create or replace an alert webhook from a JSON or YAML file",
		Long: `Creates or replaces one alert webhook specification from a JSON or YAML file
(use '-f -' for stdin). Accepts either a bare webhook specification or the
record envelope printed by 'aiplex alerts get <id> -o yaml'.

When the file carries a revision or --expected-revision is set, that revision is
pinned and sent in If-Match (0 requires that no webhook with that ID exists).
Otherwise the current revision is read just before writing.`,
		Example: `  aiplex alerts apply -f webhook.yaml
  aiplex alerts apply ops-slack -f webhook.yaml --expected-revision 2
  aiplex alerts get ops-slack -o yaml | aiplex alerts apply -f -`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if file == "" {
				return usageError("-f <file> is required (use - for stdin)")
			}
			raw, err := spReadSpec(file, cmd.InOrStdin())
			if err != nil {
				return err
			}
			argID := ""
			if len(args) == 1 {
				argID = args[0]
			}
			spec, fileRev, err := decodeAlertWebhookFile(raw, argID)
			if err != nil {
				return err
			}
			rev, err := spPinRevision(cmd, expectedRev, fileRev)
			if err != nil {
				return err
			}
			c := newClient()
			if !rev.pinned {
				existing, getErr := c.GetAlertWebhook(cmd.Context(), spec.ID)
				switch {
				case getErr == nil:
					rev.read(existing.Revision)
				case spIsNotFound(getErr):
					rev.read(0)
				default:
					return fmt.Errorf("read alert webhook: %w", getErr)
				}
			}
			saved, err := c.PutAlertWebhook(cmd.Context(), spec, rev.value)
			if err != nil {
				return spExplain("apply alert webhook", err)
			}
			if spStructured(cmd, saved) {
				return nil
			}
			verb := "Created"
			if rev.value > 0 {
				verb = "Replaced"
			}
			out := cmd.OutOrStdout()
			_, _ = fmt.Fprintf(out, "%s alert webhook %s (revision %d)\n", verb, saved.ID, saved.Revision)
			state := "true"
			if !saved.Spec.Enabled {
				state = "false (it receives no alerts)"
			}
			_, _ = fmt.Fprintf(out, "  Enabled: %s\n", state)
			rev.print(out)
			return nil
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "Alert webhook specification or record (JSON or YAML; '-' for stdin)")
	cmd.Flags().Uint64Var(&expectedRev, "expected-revision", 0, "Pin the expected revision for If-Match (0 requires creating a new webhook)")
	return cmd
}

func alertsDeleteCmd() *cobra.Command {
	var yes bool
	var expectedRev uint64
	cmd := &cobra.Command{
		Use:     "delete <id>",
		Short:   "Delete an alert webhook",
		Example: "  aiplex alerts delete ops-slack --yes\n  aiplex alerts delete ops-slack --expected-revision 3 --yes",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c := newClient()
			rev := expectedRev
			if cmd.Flags().Changed("expected-revision") {
				if rev == 0 {
					return usageError("--expected-revision must be greater than 0 for delete")
				}
				markRevisionPinned(cmd)
			} else {
				current, err := c.GetAlertWebhook(cmd.Context(), args[0])
				if err != nil {
					return fmt.Errorf("read alert webhook: %w", err)
				}
				rev = current.Revision
			}
			if err := confirm(cmd, yes, fmt.Sprintf("Delete alert webhook %s (revision %d)?", args[0], rev)); err != nil {
				return err
			}
			if err := c.DeleteAlertWebhook(cmd.Context(), args[0], rev); err != nil {
				return spExplain("delete alert webhook", err)
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Deleted alert webhook %s.\n", args[0])
			return nil
		},
	}
	addYesFlag(cmd, &yes)
	cmd.Flags().Uint64Var(&expectedRev, "expected-revision", 0, "Pin the expected revision for If-Match")
	return cmd
}

func alertsTestCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "test <id>",
		Short:   "Send a synthetic test event to an alert webhook",
		Example: "  aiplex alerts test ops-slack\n  aiplex alerts test ops-slack -o json",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			res, err := newClient().TestAlertWebhook(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("test alert webhook: %w", err)
			}
			if !spStructured(cmd, res) {
				out := cmd.OutOrStdout()
				status := spUnknown
				if res.StatusCode > 0 {
					status = strconv.Itoa(res.StatusCode)
				}
				dur := spUnknown
				if res.DurationMS >= 0 {
					dur = strconv.FormatInt(res.DurationMS, 10) + "ms"
				}
				_, _ = fmt.Fprintf(out, "Alert webhook test: %s\n", orUnknown(res.WebhookID))
				_, _ = fmt.Fprintf(out, "  Delivered:  %t\n", res.Delivered)
				_, _ = fmt.Fprintf(out, "  Event ID:   %s\n", spDash(res.EventID))
				_, _ = fmt.Fprintf(out, "  Status:     %s\n", status)
				_, _ = fmt.Fprintf(out, "  Duration:   %s\n", dur)
				if res.Error != "" {
					_, _ = fmt.Fprintf(out, "  Error:      %s\n", res.Error)
				}
			}
			if !res.Delivered {
				return newCLIError(exitError, fmt.Sprintf("test delivery to alert webhook %s failed: %s", args[0], orUnknown(res.Error)))
			}
			return nil
		},
	}
}
