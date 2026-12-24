package main

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/internal/registry/sqlstore"
)

func dbCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "db",
		Short: "Copy an AIPlex database between SQLite and PostgreSQL",
		Long: `Work on an AIPlex database directly, without the API. Stop every AIPlex
process that uses the databases first.`,
		Example: `  aiplex db migrate --from ./aiplex.db --to-env AIPLEX_DATABASE_URL --dry-run
  aiplex db migrate --from ./aiplex.db --to-env AIPLEX_DATABASE_URL --scope all`,
	}
	cmd.AddCommand(dbMigrateCmd())
	return cmd
}

type dbMigrateFlags struct {
	fromURI    string
	fromEnv    string
	toURI      string
	toEnv      string
	scope      string
	dryRun     bool
	overwrite  bool
	escapeText bool
	yes        bool
}

func dbMigrateCmd() *cobra.Command {
	var f dbMigrateFlags
	cmd := &cobra.Command{
		Use:   "migrate",
		Short: "Copy one AIPlex database into another",
		Long: `Copy the tables of one AIPlex database into another, in any direction between
SQLite and PostgreSQL. Stop every AIPlex process that uses either database
first and keep them stopped until the command ends.

The source is opened for reading only. It has to exist, hold rows, and have the
schema of this version of AIPlex. The command reads it as of one moment, reads
it again before it commits, and stops if it changed.

The target is written in one transaction. If anything fails, it keeps what it
held. An empty target is created or upgraded when needed. A target that already
holds rows is refused without --overwrite, which replaces all copied tables.
Rows are compared by content before the commit.

--dry-run writes nothing. It prints the plan and, if the copy would be refused,
ends with the same error.

PostgreSQL cannot store a zero byte in text, or bytes that are not UTF-8.
SQLite can. A copy to PostgreSQL is refused if the source has such rows, and
--dry-run lists them. With --escape-text each such byte is copied as \x and two
hex digits. An audit event with escaped text no longer verifies in the copy, so
keep the source database as the proof.

--scope config copies the configuration: the stored resources, the registry,
and the active quota policies with their allocations. It leaves usage, quota
counters, runs and audit events behind. The report lists what is not copied.

An address is a file path, sqlite:<path>, postgres://user@host:5432/database or
"host=... dbname=...". Use --from-env and --to-env for an address that holds a
password, to keep it out of the shell history and the process list.`,
		Example: `  aiplex db migrate --from sqlite:///var/lib/aiplex/aiplex.db --to-env AIPLEX_DATABASE_URL --dry-run
  aiplex db migrate --from sqlite:///var/lib/aiplex/aiplex.db --to-env AIPLEX_DATABASE_URL
  aiplex db migrate --from-env SRC_DATABASE_URL --to-env DST_DATABASE_URL --scope config --overwrite --yes`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runDBMigrate(cmd, f)
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&f.fromURI, "from", "", "Source database: file path, sqlite:<path> or postgres://...")
	fl.StringVar(&f.fromEnv, "from-env", "", "Environment variable that holds the source address")
	fl.StringVar(&f.toURI, "to", "", "Target database: file path, sqlite:<path> or postgres://...")
	fl.StringVar(&f.toEnv, "to-env", "", "Environment variable that holds the target address")
	fl.StringVar(&f.scope, "scope", sqlstore.MigrateScopeAll, "What to copy: all, or config for the configuration without usage, quota counters, runs and audit events")
	fl.BoolVar(&f.dryRun, "dry-run", false, "Check both databases and count rows without creating or writing anything")
	fl.BoolVar(&f.overwrite, "overwrite", false, "Replace existing rows in a non-empty target database")
	fl.BoolVar(&f.escapeText, "escape-text", false, `Copy rows with text that PostgreSQL cannot store, with each such byte written as \x and two hex digits`)
	addYesFlag(cmd, &f.yes)
	return cmd
}

func resolveDBEndpoint(flagName, rawURI, envName string) (sqlstore.Address, error) {
	hasURI := strings.TrimSpace(rawURI) != ""
	hasEnv := strings.TrimSpace(envName) != ""
	if hasURI && hasEnv {
		return sqlstore.Address{}, usageError(fmt.Sprintf("pass either --%s or --%s-env, not both", flagName, flagName))
	}
	if !hasURI && !hasEnv {
		return sqlstore.Address{}, usageError(
			fmt.Sprintf("missing --%s or --%s-env", flagName, flagName),
			fmt.Sprintf("Example: --%s ./aiplex.db or --%s-env AIPLEX_DATABASE_URL", flagName, flagName),
		)
	}
	val, given := rawURI, "--"+flagName
	if hasEnv {
		given = "--" + flagName + "-env " + envName
		if val = strings.TrimSpace(os.Getenv(envName)); val == "" {
			return sqlstore.Address{}, usageError(fmt.Sprintf("environment variable %s (from --%s-env) is empty or unset", envName, flagName))
		}
	}
	addr, err := sqlstore.ParseAddress(val)
	if err != nil {
		return sqlstore.Address{}, usageError(given + ": " + err.Error())
	}
	return addr, nil
}

func runDBMigrate(cmd *cobra.Command, f dbMigrateFlags) error {
	scope := strings.ToLower(strings.TrimSpace(f.scope))
	if scope != sqlstore.MigrateScopeAll && scope != sqlstore.MigrateScopeConfig {
		return usageError(fmt.Sprintf("--scope must be %q or %q, got %q", sqlstore.MigrateScopeAll, sqlstore.MigrateScopeConfig, f.scope))
	}
	from, err := resolveDBEndpoint("from", f.fromURI, f.fromEnv)
	if err != nil {
		return err
	}
	to, err := resolveDBEndpoint("to", f.toURI, f.toEnv)
	if err != nil {
		return err
	}
	report, err := sqlstore.MigrateStore(cmd.Context(), sqlstore.MigrateOptions{
		From: from, To: to, Scope: scope, DryRun: f.dryRun, Overwrite: f.overwrite, EscapeText: f.escapeText,
		Confirm: func(r sqlstore.MigrateReport) error {
			var have, get int64
			for _, t := range r.Tables {
				have += t.TargetExistingRows
				get += t.SourceRows
			}
			return confirm(cmd, f.yes, fmt.Sprintf("Replace the %d rows in %s with %d rows from %s (scope %s)?", have, to, get, from, scope))
		},
		Progress: func(line string) { _, _ = fmt.Fprintln(cmd.ErrOrStderr(), line) },
	})
	if err != nil {
		return explainDBMigrate(report, err)
	}
	if !spStructured(cmd, report) {
		printDBMigrateReport(cmd, report)
	}
	if report.Refusal != nil {
		return explainDBMigrate(report, report.Refusal)
	}
	return nil
}

const escapedAuditEvent = "An audit event with escaped text no longer verifies in the copy. Keep the source database as the proof."

// explainDBMigrate maps a refusal to an exit code and the next step.
func explainDBMigrate(r sqlstore.MigrateReport, err error) error {
	const kept = "The target still holds what it held before."
	code, hints := exitError, []string{kept}
	var declined *cliError
	switch {
	case errors.As(err, &declined):
		return err
	case errors.Is(err, sqlstore.ErrStoreMissing):
		code, hints = exitNotFound, []string{"Nothing was created. Check the path."}
	case errors.Is(err, sqlstore.ErrStoreUnknown), errors.Is(err, sqlstore.ErrStoreVersion), errors.Is(err, sqlstore.ErrSourceEmpty),
		errors.Is(err, sqlstore.ErrSameDatabase), errors.Is(err, sqlstore.ErrTargetNotWritable):
		code = exitUsage
	case errors.Is(err, sqlstore.ErrUnstorableText):
		code, hints = exitUsage, []string{`Add --escape-text to copy these rows with each such byte written as \x and two hex digits.`}
		if !r.DryRun { // its plan has named the rows
			hints = slices.Concat(unstorableLines(r), []string{kept}, hints, []string{escapedAuditEvent})
		}
	case errors.Is(err, sqlstore.ErrTargetNotEmpty):
		code, hints = exitConflict, []string{"Point --to / --to-env at an empty database, or pass --overwrite --yes to replace existing tables."}
	case errors.Is(err, sqlstore.ErrSourceChanged):
		code, hints = exitConflict, []string{kept, "Stop every AIPlex process that uses the source, then run the command again."}
	case errors.Is(err, sqlstore.ErrStoreBusy):
		code, hints = exitConflict, []string{kept, "Stop every AIPlex process that uses the target, then run the command again."}
	case errors.Is(err, sqlstore.ErrCommitUnconfirmed):
		hints = []string{"The copy may or may not be in place. Run the same command with --dry-run to see what the target holds."}
	}
	return &cliError{msg: "db migrate: " + err.Error(), code: code, err: err, hints: hints}
}

// unstorableLines names the source rows with text that PostgreSQL cannot store.
func unstorableLines(r sqlstore.MigrateReport) []string {
	var lines []string
	for _, row := range r.Unstorable {
		where := row.Table
		if row.TenantID != "" {
			where += ", tenant " + row.TenantID
		}
		lines = append(lines, fmt.Sprintf("%s, %s: %s", where, row.Key, strings.Join(row.Columns, ", ")))
	}
	if rest := r.UnstorableRows - int64(len(r.Unstorable)); rest > 0 {
		lines = append(lines, fmt.Sprintf("and %d more", rest))
	}
	return lines
}

func printDBMigrateReport(cmd *cobra.Command, r sqlstore.MigrateReport) {
	out := cmd.OutOrStdout()
	mode := "Migrated"
	if r.DryRun {
		mode = "Dry-run migration plan"
	}
	_, _ = fmt.Fprintf(out, "%s (%s -> %s, scope=%s)\n", mode, r.FromDialect, r.ToDialect, r.Scope)
	_, _ = fmt.Fprintf(out, "  From: %s\n", r.From)
	_, _ = fmt.Fprintf(out, "  To:   %s\n", r.To)
	t := newTable(keyCol("TABLE"), col("SOURCE"), col("SKIPPED"), col("COPIED"), col("TARGET_EXISTING"), col("VERIFIED"))
	verified := func(ok bool, copied int64) string {
		switch {
		case r.DryRun:
			return "-"
		case !ok:
			return "no"
		case copied == 0:
			return "empty" // Two empty tables prove nothing.
		}
		return "yes"
	}
	for _, row := range r.Tables {
		t.add(
			row.Table,
			strconv.FormatInt(row.SourceRows, 10),
			strconv.FormatInt(row.SkippedRows, 10),
			strconv.FormatInt(row.CopiedRows, 10),
			strconv.FormatInt(row.TargetExistingRows, 10),
			verified(row.Verified, row.CopiedRows),
		)
	}
	for _, row := range r.DerivedTables {
		t.add(
			row.Table+" (derived)",
			strconv.FormatInt(row.SourceRows, 10),
			"0",
			strconv.FormatInt(row.CopiedRows, 10),
			"-",
			verified(row.Verified, row.CopiedRows),
		)
	}
	t.render(out)
	if r.UnstorableRows > 0 {
		what := "Copied with escaped text"
		switch {
		case !r.EscapeText:
			what = "With text that PostgreSQL cannot store (needs --escape-text)"
		case r.DryRun:
			what = "To be copied with escaped text"
		}
		_, _ = fmt.Fprintf(out, "%s, %d row(s):\n", what, r.UnstorableRows)
		for _, line := range unstorableLines(r) {
			_, _ = fmt.Fprintln(out, "  "+line)
		}
		_, _ = fmt.Fprintln(out, escapedAuditEvent)
	}
	_, _ = fmt.Fprintln(out, "Not copied:")
	for _, x := range r.NotCopied {
		_, _ = fmt.Fprintf(out, "  %s: %s\n", x.What, x.Reason)
	}
}
