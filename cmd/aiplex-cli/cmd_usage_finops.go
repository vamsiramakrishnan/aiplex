package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func usageExportCmd() *cobra.Command {
	var flags usageFilterFlags
	var format, group, bucket string
	var mergeSources, includeZeroUsageSeats bool
	var by []string
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Export usage records or grouped summaries as CSV or JSONL",
		Long: `Export matching usage records or grouped summaries from the usage ledger
as CSV or JSONL. Supports all usage filters plus FinOps grouping and
zero-usage licensed seat attribution.`,
		Example: `  aiplex usage export --format csv --since 30d
  aiplex usage export --format jsonl --by billing-tier,workflow-loop --bucket day --since 7d
  aiplex usage export --format csv --group eng --by user --include-zero-usage-seats --since 30d`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			switch strings.ToLower(strings.TrimSpace(format)) {
			case "", "csv", "jsonl":
			default:
				return usageError("--format must be csv or jsonl")
			}
			switch strings.TrimSpace(bucket) {
			case "", "hour", "day":
			default:
				return usageError("--bucket must be hour or day")
			}
			filter, err := flags.filter(time.Now())
			if err != nil {
				return err
			}
			res, err := newClient().ExportUsage(cmd.Context(), aiplex.UsageExportOptions{
				UsageFilter:           filter,
				Format:                strings.ToLower(strings.TrimSpace(format)),
				Group:                 strings.TrimSpace(group),
				GroupBy:               by,
				Bucket:                strings.TrimSpace(bucket),
				MergeSources:          mergeSources,
				IncludeZeroUsageSeats: includeZeroUsageSeats,
			})
			if err != nil {
				return spExplain("export usage", err)
			}
			if res.ExportStatus == "truncated" {
				_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "WARNING: usage export was truncated at the server scan bound; narrow --since/--until.")
			}
			if res.ZeroUsageSeatsStatus == "roster_unconfigured" {
				_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "NOTE: zero-usage seats requested, but no licensed seat roster is configured yet.")
			}
			_, err = cmd.OutOrStdout().Write(res.Data)
			return err
		},
	}
	flags.bind(cmd)
	fl := cmd.Flags()
	fl.StringVar(&format, "format", "csv", "Export format: csv or jsonl")
	fl.StringVar(&group, "group", "", "Filter exported usage to callers in this verified group")
	fl.StringSliceVar(&by, "by", nil, "Group fields for grouped export (comma separated)")
	fl.StringVar(&bucket, "bucket", "", "Time bucket for grouped export: hour or day")
	fl.BoolVar(&mergeSources, "merge-sources", false, "Merge managed and reported sources")
	fl.BoolVar(&includeZeroUsageSeats, "include-zero-usage-seats", false, "Include active licensed seats with zero usage in the window")
	return cmd
}

func usageDiscountsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "discounts",
		Aliases: []string{"discount"},
		Short:   "Manage enterprise contract discounts on model spend (admins)",
		Example: `  aiplex usage discounts list
  aiplex usage discounts get ent-anthropic-2026
  aiplex usage discounts apply ent-anthropic-2026 --provider anthropic --discount-pct 15 --effective-from 2026-01-01T00:00:00Z
  aiplex usage discounts delete ent-anthropic-2026 --yes`,
	}
	cmd.AddCommand(usageDiscountsListCmd(), usageDiscountsGetCmd(), usageDiscountsApplyCmd(), usageDiscountsDeleteCmd())
	return cmd
}

func usageDiscountsListCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Short:   "List contract discounts",
		Example: "  aiplex usage discounts list\n  aiplex usage discounts list -o json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			list, err := newClient().ListContractDiscounts(cmd.Context())
			if err != nil {
				return spExplain("list contract discounts", err)
			}
			if spStructured(cmd, list) {
				return nil
			}
			if len(list) == 0 {
				_, _ = fmt.Fprintln(cmd.OutOrStdout(), "No contract discounts configured.")
				return nil
			}
			rows := make([][]string, 0, len(list))
			for _, d := range list {
				to := "—"
				if d.Spec.EffectiveTo != nil {
					to = d.Spec.EffectiveTo.UTC().Format(time.RFC3339)
				}
				rows = append(rows, []string{
					d.ID, spDash(d.Spec.DisplayName), spDash(d.Spec.Provider),
					spDash(d.Spec.SurfaceID), spDash(d.Spec.ModelPrefix),
					d.Spec.DiscountPct + "%",
					d.Spec.EffectiveFrom.UTC().Format(time.RFC3339), to,
					fmt.Sprintf("%d", d.Spec.Priority),
					fmt.Sprintf("%d", d.Revision),
				})
			}
			spTable(cmd.OutOrStdout(), []string{"ID", "NAME", "PROVIDER", "SURFACE", "PREFIX", "DISCOUNT", "FROM", "TO", "PRIORITY", "REV"}, rows)
			return nil
		},
	}
}

func usageDiscountsGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "get <id>",
		Short:   "Show one contract discount",
		Example: "  aiplex usage discounts get ent-anthropic-2026\n  aiplex usage discounts get ent-anthropic-2026 -o yaml",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			rec, err := newClient().GetContractDiscount(cmd.Context(), args[0])
			if err != nil {
				return spExplain("get contract discount", err)
			}
			if spStructured(cmd, rec) {
				return nil
			}
			out := cmd.OutOrStdout()
			_, _ = fmt.Fprintf(out, "Contract discount %s (revision %d)\n", rec.ID, rec.Revision)
			if rec.Spec.DisplayName != "" {
				_, _ = fmt.Fprintf(out, "  Name:         %s\n", rec.Spec.DisplayName)
			}
			_, _ = fmt.Fprintf(out, "  Discount:     %s%%\n", rec.Spec.DiscountPct)
			_, _ = fmt.Fprintf(out, "  Provider:     %s\n", spDash(rec.Spec.Provider))
			_, _ = fmt.Fprintf(out, "  Surface:      %s\n", spDash(rec.Spec.SurfaceID))
			_, _ = fmt.Fprintf(out, "  Model prefix: %s\n", spDash(rec.Spec.ModelPrefix))
			_, _ = fmt.Fprintf(out, "  Effective:    %s", rec.Spec.EffectiveFrom.UTC().Format(time.RFC3339))
			if rec.Spec.EffectiveTo != nil {
				_, _ = fmt.Fprintf(out, " .. %s", rec.Spec.EffectiveTo.UTC().Format(time.RFC3339))
			}
			_, _ = fmt.Fprintf(out, "\n  Priority:     %d\n", rec.Spec.Priority)
			return nil
		},
	}
}

type discountFlags struct {
	file, displayName, provider, surface, modelPrefix, effectiveFrom, effectiveTo, discountPct string
	priority                                                                                   int
	expectedRevision                                                                           uint64
}

func usageDiscountsApplyCmd() *cobra.Command {
	var df discountFlags
	cmd := &cobra.Command{
		Use:     "apply [id]",
		Aliases: []string{"put"},
		Short:   "Create or replace a contract discount from a file or flags",
		Example: `  aiplex usage discounts apply -f discount.yaml
  aiplex usage discounts put ent-anthropic-2026 --provider anthropic --discount-pct 15 --effective-from 2026-01-01T00:00:00Z`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runDiscountsApply(cmd, args, df)
		},
	}
	fl := cmd.Flags()
	fl.StringVarP(&df.file, "file", "f", "", "Contract discount specification or record (JSON or YAML; '-' for stdin)")
	fl.Uint64Var(&df.expectedRevision, "expected-revision", 0, "Expected revision for If-Match (0 requires creating a new discount)")
	fl.StringVar(&df.displayName, "display-name", "", "Display name")
	fl.StringVar(&df.provider, "provider", "", "Provider filter (empty matches all providers)")
	fl.StringVar(&df.surface, "surface", "", "Model surface ID filter")
	fl.StringVar(&df.modelPrefix, "model-prefix", "", "Model ID prefix filter")
	fl.StringVar(&df.effectiveFrom, "effective-from", "", "Effective start time (RFC3339)")
	fl.StringVar(&df.effectiveTo, "effective-to", "", "Optional effective end time (RFC3339)")
	fl.StringVar(&df.discountPct, "discount-pct", "", "Discount percentage between 0 and 100")
	fl.IntVar(&df.priority, "priority", 0, "Tie-break priority (higher wins)")
	return cmd
}

func runDiscountsApply(cmd *cobra.Command, args []string, df discountFlags) error {
	var spec aiplex.ContractDiscount
	var fileRev *uint64
	if df.file != "" {
		raw, err := spReadSpec(df.file, cmd.InOrStdin())
		if err != nil {
			return err
		}
		rf, err := spSplitRecord(raw)
		if err != nil {
			return usageError("invalid contract discount file: " + err.Error())
		}
		dec := json.NewDecoder(bytes.NewReader(rf.spec))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&spec); err != nil {
			return usageError("invalid contract discount specification: " + err.Error())
		}
		if spec.ID == "" && rf.id != "" {
			spec.ID = rf.id
		}
		fileRev = rf.revision
	}
	if len(args) == 1 {
		if spec.ID != "" && spec.ID != args[0] {
			return usageError(fmt.Sprintf("discount id %q on command line differs from %q in file", args[0], spec.ID))
		}
		spec.ID = args[0]
	}
	if err := applyDiscountFlagOverrides(cmd, &spec, df); err != nil {
		return err
	}
	if strings.TrimSpace(spec.ID) == "" {
		return usageError("discount id is required (pass <id> or set id in -f)")
	}
	if spec.EffectiveFrom.IsZero() {
		return usageError("--effective-from is required (RFC3339)")
	}
	if strings.TrimSpace(spec.DiscountPct) == "" {
		return usageError("--discount-pct is required")
	}
	rev, err := spPinRevision(cmd, df.expectedRevision, fileRev)
	if err != nil {
		return err
	}
	c := newClient()
	if !rev.pinned {
		existing, getErr := c.GetContractDiscount(cmd.Context(), spec.ID)
		switch {
		case getErr == nil:
			rev.read(existing.Revision)
		case spIsNotFound(getErr):
			rev.read(0)
		default:
			return fmt.Errorf("read contract discount: %w", getErr)
		}
	}
	saved, err := c.PutContractDiscount(cmd.Context(), spec, rev.value)
	if err != nil {
		return spExplain("save contract discount", err)
	}
	if spStructured(cmd, saved) {
		return nil
	}
	verb := "Created"
	if rev.value > 0 {
		verb = "Replaced"
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s contract discount %s (revision %d)\n", verb, saved.ID, saved.Revision)
	rev.print(cmd.OutOrStdout())
	return nil
}

func applyDiscountFlagOverrides(cmd *cobra.Command, spec *aiplex.ContractDiscount, df discountFlags) error {
	fl := cmd.Flags()
	if fl.Changed("display-name") {
		spec.DisplayName = strings.TrimSpace(df.displayName)
	}
	if fl.Changed("provider") {
		spec.Provider = strings.TrimSpace(df.provider)
	}
	if fl.Changed("surface") {
		spec.SurfaceID = strings.TrimSpace(df.surface)
	}
	if fl.Changed("model-prefix") {
		spec.ModelPrefix = strings.TrimSpace(df.modelPrefix)
	}
	if fl.Changed("discount-pct") {
		spec.DiscountPct = strings.TrimSpace(df.discountPct)
	}
	if fl.Changed("priority") {
		spec.Priority = df.priority
	}
	if fl.Changed("effective-from") {
		t, err := time.Parse(time.RFC3339, strings.TrimSpace(df.effectiveFrom))
		if err != nil {
			return usageError(fmt.Sprintf("invalid --effective-from: %v", err))
		}
		spec.EffectiveFrom = t.UTC()
	}
	if fl.Changed("effective-to") {
		if strings.TrimSpace(df.effectiveTo) == "" {
			spec.EffectiveTo = nil
		} else {
			t, err := time.Parse(time.RFC3339, strings.TrimSpace(df.effectiveTo))
			if err != nil {
				return usageError(fmt.Sprintf("invalid --effective-to: %v", err))
			}
			utc := t.UTC()
			spec.EffectiveTo = &utc
		}
	}
	return nil
}

func usageDiscountsDeleteCmd() *cobra.Command {
	var yes bool
	var expectedRev uint64
	cmd := &cobra.Command{
		Use:     "delete <id>",
		Short:   "Delete a contract discount",
		Example: "  aiplex usage discounts delete ent-anthropic-2026 --yes\n  aiplex usage discounts delete ent-anthropic-2026 --expected-revision 2 --yes",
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
				cur, err := c.GetContractDiscount(cmd.Context(), args[0])
				if err != nil {
					return fmt.Errorf("read contract discount: %w", err)
				}
				rev = cur.Revision
			}
			if err := confirm(cmd, yes, "Delete contract discount "+args[0]+"?"); err != nil {
				return err
			}
			if err := c.DeleteContractDiscount(cmd.Context(), args[0], rev); err != nil {
				return spExplain("delete contract discount", err)
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Deleted contract discount %s\n", args[0])
			return nil
		},
	}
	addYesFlag(cmd, &yes)
	cmd.Flags().Uint64Var(&expectedRev, "expected-revision", 0, "Expected revision for If-Match")
	return cmd
}

func usageLicensedSeatsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "licensed-seats",
		Aliases: []string{"licensed-seat", "seats"},
		Short:   "Manage licensed seat roster entries for export attribution (admins)",
		Example: `  aiplex usage licensed-seats list --active=true
  aiplex usage licensed-seats get seat-alice
  aiplex usage licensed-seats put seat-alice --principal alice@example.com --license-tier enterprise --active
  aiplex usage licensed-seats sync -f seats.yaml
  aiplex usage licensed-seats delete seat-alice --yes`,
	}
	cmd.AddCommand(usageSeatsListCmd(), usageSeatsGetCmd(), usageSeatsPutCmd(), usageSeatsSyncCmd(), usageSeatsDeleteCmd())
	return cmd
}

func usageSeatsListCmd() *cobra.Command {
	var active string
	cmd := &cobra.Command{
		Use:     "list",
		Short:   "List licensed seats",
		Example: "  aiplex usage licensed-seats list\n  aiplex usage licensed-seats list --active=true",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var activePtr *bool
			switch strings.ToLower(strings.TrimSpace(active)) {
			case "":
			case "true":
				b := true
				activePtr = &b
			case "false":
				b := false
				activePtr = &b
			default:
				return usageError("--active must be true or false")
			}
			list, err := newClient().ListLicensedSeats(cmd.Context(), activePtr)
			if err != nil {
				return spExplain("list licensed seats", err)
			}
			if spStructured(cmd, list) {
				return nil
			}
			if len(list) == 0 {
				_, _ = fmt.Fprintln(cmd.OutOrStdout(), "No licensed seats found.")
				return nil
			}
			rows := make([][]string, 0, len(list))
			for _, s := range list {
				rows = append(rows, []string{
					s.ID, s.Spec.PrincipalID, spDash(s.Spec.DisplayName),
					spDash(s.Spec.LicenseTier), fmt.Sprintf("%t", s.Spec.Active),
					spDash(strings.Join(s.Spec.Groups, ",")), fmt.Sprintf("%d", s.Revision),
				})
			}
			spTable(cmd.OutOrStdout(), []string{"ID", "PRINCIPAL", "NAME", "TIER", "ACTIVE", "GROUPS", "REV"}, rows)
			return nil
		},
	}
	cmd.Flags().StringVar(&active, "active", "", "Filter by active state: true or false")
	cmd.Flags().Lookup("active").NoOptDefVal = "true"
	return cmd
}

func usageSeatsGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "get <id>",
		Short:   "Show one licensed seat",
		Example: "  aiplex usage licensed-seats get seat-alice\n  aiplex usage licensed-seats get seat-alice -o yaml",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			rec, err := newClient().GetLicensedSeat(cmd.Context(), args[0])
			if err != nil {
				return spExplain("get licensed seat", err)
			}
			if spStructured(cmd, rec) {
				return nil
			}
			out := cmd.OutOrStdout()
			_, _ = fmt.Fprintf(out, "Licensed seat %s (revision %d)\n", rec.ID, rec.Revision)
			_, _ = fmt.Fprintf(out, "  Principal: %s\n", rec.Spec.PrincipalID)
			if rec.Spec.DisplayName != "" {
				_, _ = fmt.Fprintf(out, "  Name:      %s\n", rec.Spec.DisplayName)
			}
			_, _ = fmt.Fprintf(out, "  Tier:      %s\n", spDash(rec.Spec.LicenseTier))
			_, _ = fmt.Fprintf(out, "  Active:    %t\n", rec.Spec.Active)
			if len(rec.Spec.Groups) > 0 {
				_, _ = fmt.Fprintf(out, "  Groups:    %s\n", strings.Join(rec.Spec.Groups, ", "))
			}
			return nil
		},
	}
}

type seatPutFlags struct {
	file, principal, displayName, tier string
	groups                             []string
	active                             bool
	expectedRevision                   uint64
}

func usageSeatsPutCmd() *cobra.Command {
	var sf seatPutFlags
	cmd := &cobra.Command{
		Use:     "put [id]",
		Aliases: []string{"apply"},
		Short:   "Create or update a licensed seat",
		Example: `  aiplex usage licensed-seats put seat-alice --principal alice@example.com --license-tier enterprise --active
  aiplex usage licensed-seats put -f seat.yaml`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runSeatsPut(cmd, args, sf)
		},
	}
	fl := cmd.Flags()
	fl.StringVarP(&sf.file, "file", "f", "", "Licensed seat specification or record (JSON or YAML; '-' for stdin)")
	fl.Uint64Var(&sf.expectedRevision, "expected-revision", 0, "Expected revision for If-Match")
	fl.StringVar(&sf.principal, "principal", "", "Principal ID for this licensed seat")
	fl.StringVar(&sf.displayName, "display-name", "", "Display name")
	fl.StringVar(&sf.tier, "license-tier", "", "License tier label")
	fl.StringSliceVar(&sf.groups, "group", nil, "Group memberships (comma separated or repeatable)")
	fl.BoolVar(&sf.active, "active", true, "Whether the seat is active (--active=false to deactivate)")
	return cmd
}

func runSeatsPut(cmd *cobra.Command, args []string, sf seatPutFlags) error {
	spec := aiplex.LicensedSeat{Active: true}
	var seatID string
	var fileRev *uint64
	if sf.file != "" {
		raw, err := spReadSpec(sf.file, cmd.InOrStdin())
		if err != nil {
			return err
		}
		rf, err := spSplitRecord(raw)
		if err != nil {
			return usageError("invalid licensed seat file: " + err.Error())
		}
		dec := json.NewDecoder(bytes.NewReader(rf.spec))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&spec); err != nil {
			return usageError("invalid licensed seat specification: " + err.Error())
		}
		seatID = rf.id
		fileRev = rf.revision
	}
	if len(args) == 1 {
		seatID = args[0]
	}
	fl := cmd.Flags()
	if fl.Changed("principal") {
		spec.PrincipalID = strings.TrimSpace(sf.principal)
	}
	if fl.Changed("display-name") {
		spec.DisplayName = strings.TrimSpace(sf.displayName)
	}
	if fl.Changed("license-tier") {
		spec.LicenseTier = strings.TrimSpace(sf.tier)
	}
	if fl.Changed("group") {
		spec.Groups = nonEmpty(sf.groups)
	}
	if fl.Changed("active") {
		spec.Active = sf.active
	}
	if strings.TrimSpace(spec.PrincipalID) == "" {
		return usageError("--principal is required (or set principal_id in -f)")
	}
	rev, err := spPinRevision(cmd, sf.expectedRevision, fileRev)
	if err != nil {
		return err
	}
	c := newClient()
	if !rev.pinned && seatID != "" {
		existing, getErr := c.GetLicensedSeat(cmd.Context(), seatID)
		switch {
		case getErr == nil:
			rev.read(existing.Revision)
		case spIsNotFound(getErr):
			rev.read(0)
		default:
			return fmt.Errorf("read licensed seat: %w", getErr)
		}
	}
	saved, err := c.PutLicensedSeat(cmd.Context(), seatID, spec, rev.value)
	if err != nil {
		return spExplain("save licensed seat", err)
	}
	if spStructured(cmd, saved) {
		return nil
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Saved licensed seat %s (revision %d)\n", saved.ID, saved.Revision)
	return nil
}

func usageSeatsSyncCmd() *cobra.Command {
	var file string
	cmd := &cobra.Command{
		Use:     "sync",
		Aliases: []string{"bulk-put"},
		Short:   "Bulk upsert licensed seats from a JSON or YAML file",
		Example: "  aiplex usage licensed-seats sync -f seats.yaml\n  aiplex usage licensed-seats bulk-put -f seats.json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			raw, err := spReadSpecMax(file, cmd.InOrStdin(), 8<<20)
			if err != nil {
				return usageError(err.Error())
			}
			req, err := decodeBulkSeatsPayload(raw)
			if err != nil {
				return err
			}
			resp, err := newClient().BulkPutLicensedSeats(cmd.Context(), req)
			if err != nil {
				return spExplain("bulk put licensed seats", err)
			}
			if spStructured(cmd, resp) {
				return nil
			}
			out := cmd.OutOrStdout()
			_, _ = fmt.Fprintf(out, "Synced %d seats: %d created, %d updated, %d failed\n", resp.Total, resp.Created, resp.Updated, resp.Failed)
			for _, e := range resp.Errors {
				_, _ = fmt.Fprintf(out, "  row %d (%s): %s\n", e.Index, spDash(e.SeatID), e.Error)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "JSON or YAML bulk licensed seats file ({seats: [...]} or [...], or '-' for stdin)")
	return cmd
}

func decodeBulkSeatsPayload(raw []byte) (aiplex.BulkLicensedSeatsRequest, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		var seats []aiplex.LicensedSeat
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&seats); err != nil {
			return aiplex.BulkLicensedSeatsRequest{}, usageError("invalid licensed seats list: " + err.Error())
		}
		return aiplex.BulkLicensedSeatsRequest{Seats: seats}, nil
	}
	var req aiplex.BulkLicensedSeatsRequest
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return aiplex.BulkLicensedSeatsRequest{}, usageError("invalid bulk licensed seats payload: " + err.Error())
	}
	return req, nil
}

func usageSeatsDeleteCmd() *cobra.Command {
	var yes bool
	var expectedRev uint64
	cmd := &cobra.Command{
		Use:     "delete <id>",
		Short:   "Delete a licensed seat",
		Example: "  aiplex usage licensed-seats delete seat-alice --yes\n  aiplex usage licensed-seats delete seat-alice --expected-revision 2 --yes",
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
				cur, err := c.GetLicensedSeat(cmd.Context(), args[0])
				if err != nil {
					return fmt.Errorf("read licensed seat: %w", err)
				}
				rev = cur.Revision
			}
			if err := confirm(cmd, yes, "Delete licensed seat "+args[0]+"?"); err != nil {
				return err
			}
			if err := c.DeleteLicensedSeat(cmd.Context(), args[0], rev); err != nil {
				return spExplain("delete licensed seat", err)
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Deleted licensed seat %s\n", args[0])
			return nil
		},
	}
	addYesFlag(cmd, &yes)
	cmd.Flags().Uint64Var(&expectedRev, "expected-revision", 0, "Expected revision for If-Match")
	return cmd
}
