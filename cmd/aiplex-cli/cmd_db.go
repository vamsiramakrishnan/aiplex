package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/internal/registry/sqlstore"
)

func dbCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "db",
		Short: "Migrate AIPlex database state between SQLite and PostgreSQL",
		Long: `Direct database operations for moving persisted AIPlex state between
SQLite and PostgreSQL stores without losing revisions, tombstones, usage
history, or verifiable audit hash chains.`,
		Example: `  aiplex db migrate --from ./aiplex.db --to-env AIPLEX_DATABASE_URL --dry-run
  aiplex db migrate --from ./aiplex.db --to-env AIPLEX_DATABASE_URL --scope all`,
	}
	cmd.AddCommand(dbMigrateCmd())
	return cmd
}

type dbMigrateFlags struct {
	fromURI   string
	fromEnv   string
	toURI     string
	toEnv     string
	scope     string
	dryRun    bool
	overwrite bool
	yes       bool
}

func dbMigrateCmd() *cobra.Command {
	var f dbMigrateFlags
	cmd := &cobra.Command{
		Use:   "migrate",
		Short: "Copy persisted state directly between SQLite and PostgreSQL",
		Long: `Copy persisted AIPlex tables directly between SQLite and PostgreSQL.

Both databases are opened and migrated to the current schema before any rows
are copied. Ephemeral PKCE pending OAuth states, expired replay nonces and the
counters of the per-caller rate limit are left out. Revisions, deletion
tombstones, configuration_head generation, usage ledger tags/budgets, and
verifiable audit hash chains are preserved and verified by row count and
content digest after commit.

Use --from-env / --to-env instead of --from / --to when a PostgreSQL URI
contains credentials so passwords never appear in shell history or process
arguments.

By default, migration fails closed if the target database already contains
rows. Pass --overwrite (with --yes when non-interactive) to replace target
tables atomically inside a transaction.`,
		Example: `  aiplex db migrate --from sqlite:///var/lib/aiplex/aiplex.db --to-env AIPLEX_DATABASE_URL --dry-run
  aiplex db migrate --from sqlite:///var/lib/aiplex/aiplex.db --to-env AIPLEX_DATABASE_URL
  aiplex db migrate --from-env SRC_DATABASE_URL --to-env DST_DATABASE_URL --scope config --overwrite --yes`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runDBMigrate(cmd, f)
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&f.fromURI, "from", "", "Source database path or URI (sqlite://... or postgres://...)")
	fl.StringVar(&f.fromEnv, "from-env", "", "Environment variable holding the source database URI")
	fl.StringVar(&f.toURI, "to", "", "Target database path or URI (sqlite://... or postgres://...)")
	fl.StringVar(&f.toEnv, "to-env", "", "Environment variable holding the target database URI")
	fl.StringVar(&f.scope, "scope", sqlstore.MigrateScopeAll, "Tables to migrate: all or config")
	fl.BoolVar(&f.dryRun, "dry-run", false, "Inspect source and target row counts without writing")
	fl.BoolVar(&f.overwrite, "overwrite", false, "Replace existing rows in a non-empty target database")
	addYesFlag(cmd, &f.yes)
	return cmd
}

func resolveDBEndpoint(flagName, rawURI, envName string) (sqlstore.Dialect, string, error) {
	hasURI := strings.TrimSpace(rawURI) != ""
	hasEnv := strings.TrimSpace(envName) != ""
	if hasURI && hasEnv {
		return "", "", usageError(fmt.Sprintf("pass either --%s or --%s-env, not both", flagName, flagName))
	}
	if !hasURI && !hasEnv {
		return "", "", usageError(
			fmt.Sprintf("missing --%s or --%s-env", flagName, flagName),
			fmt.Sprintf("Example: --%s ./aiplex.db or --%s-env AIPLEX_DATABASE_URL", flagName, flagName),
		)
	}
	val := rawURI
	if hasEnv {
		val = strings.TrimSpace(os.Getenv(envName))
		if val == "" {
			return "", "", usageError(fmt.Sprintf("environment variable %s (from --%s-env) is empty or unset", envName, flagName))
		}
	}
	dialect, dsn, err := sqlstore.ParseDatabaseURI(val)
	if err != nil {
		return "", "", usageError(fmt.Sprintf("invalid --%s database target: %v", flagName, err))
	}
	return dialect, dsn, nil
}

func runDBMigrate(cmd *cobra.Command, f dbMigrateFlags) error {
	scope := strings.ToLower(strings.TrimSpace(f.scope))
	if scope != sqlstore.MigrateScopeAll && scope != sqlstore.MigrateScopeConfig {
		return usageError(fmt.Sprintf("--scope must be %q or %q, got %q", sqlstore.MigrateScopeAll, sqlstore.MigrateScopeConfig, f.scope))
	}
	fromDialect, fromDSN, err := resolveDBEndpoint("from", f.fromURI, f.fromEnv)
	if err != nil {
		return err
	}
	toDialect, toDSN, err := resolveDBEndpoint("to", f.toURI, f.toEnv)
	if err != nil {
		return err
	}
	if f.overwrite && !f.dryRun {
		redacted := sqlstore.RedactDSN(toDialect, toDSN)
		if err := confirm(cmd, f.yes, fmt.Sprintf("Overwrite existing data in %s (%s) for scope %s?", toDialect, redacted, scope)); err != nil {
			return err
		}
	}
	report, err := sqlstore.MigrateStore(cmd.Context(), sqlstore.MigrateOptions{
		FromDialect: fromDialect,
		FromDSN:     fromDSN,
		ToDialect:   toDialect,
		ToDSN:       toDSN,
		Scope:       scope,
		DryRun:      f.dryRun,
		Overwrite:   f.overwrite,
	})
	if err != nil {
		if errors.Is(err, sqlstore.ErrTargetNotEmpty) {
			return &cliError{
				msg:  err.Error(),
				code: exitConflict,
				err:  err,
				hints: []string{
					"Point --to / --to-env at an empty database, or pass --overwrite --yes to replace existing tables.",
				},
			}
		}
		return fmt.Errorf("db migrate: %w", err)
	}
	if spStructured(cmd, report) {
		return nil
	}
	printDBMigrateReport(cmd, report)
	return nil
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
	if r.DryRun && r.TargetNonEmpty {
		_, _ = fmt.Fprintln(out, "  Warning: target database is non-empty; execution requires --overwrite.")
	}
	t := newTable(keyCol("TABLE"), col("SOURCE"), col("SKIPPED"), col("COPIED"), col("TARGET_EXISTING"), col("VERIFIED"))
	for _, row := range r.Tables {
		verified := "no"
		if row.Verified {
			verified = "yes"
		} else if r.DryRun {
			verified = "-"
		}
		t.add(
			row.Table,
			strconv.FormatInt(row.SourceRows, 10),
			strconv.FormatInt(row.SkippedRows, 10),
			strconv.FormatInt(row.CopiedRows, 10),
			strconv.FormatInt(row.TargetExistingRows, 10),
			verified,
		)
	}
	for _, row := range r.DerivedTables {
		t.add(
			row.Table+" (derived)",
			strconv.FormatInt(row.SourceRows, 10),
			"0",
			strconv.FormatInt(row.CopiedRows, 10),
			"-",
			"yes",
		)
	}
	t.render(out)
}
