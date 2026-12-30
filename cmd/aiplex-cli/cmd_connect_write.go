package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/internal/harness"
	"github.com/vamsiramakrishnan/aiplex/pkg/cliconfig"
	"github.com/vamsiramakrishnan/aiplex/pkg/fleet"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// connectWriteFlags are the flags of `aiplex connect` that write or undo
// client configuration.
type connectWriteFlags struct {
	write, dryRun, check, yes, undo, tokenHelper, withSkills    bool
	scope, model, telemetry, telemetryProtocol, file, auth, aud string
	requestID                                                   string
	all                                                         bool
}

func (f *connectWriteFlags) bind(cmd *cobra.Command) {
	fl := cmd.Flags()
	fl.BoolVar(&f.write, "write", false, "Merge the configuration into the client's own config file (shows a diff, backs up first)")
	fl.BoolVar(&f.dryRun, "dry-run", false, "Preview the changes from --write or --undo without editing any files")
	fl.BoolVar(&f.check, "check", false, "Compare the planned client files with disk and exit 5 on drift")
	fl.BoolVar(&f.all, "all", false, "Every supported client detected on this machine; use with --dry-run, --write or --check")
	fl.StringVar(&f.requestID, "request-id", "", "With --check, verify the model request identified by X-Aiplex-Request-Id in the usage ledger")
	fl.BoolVarP(&f.yes, "yes", "y", false, "Do not ask for confirmation (required without a terminal)")
	fl.BoolVar(&f.undo, "undo", false, "Restore the most recent backup made by --write (for --client, or the latest of any)")
	fl.StringVar(&f.scope, "scope", "user", "Inspect or edit user or project files (default project for Branchyard, user otherwise)")
	fl.StringVar(&f.file, "file", "", "With --write and --client branchyard: the branchyard.toml to edit, created when missing (default: ./branchyard.toml, which must exist)")
	fl.StringVar(&f.model, "model", "", "With --write: model to select, instead of the first one the access point offers on the client's API")
	fl.BoolVar(&f.tokenHelper, "token-helper", false, "With --write: let the client fetch its token dynamically via credential helper / token-proxy (claude-code, codex, branchyard)")
	fl.StringVar(&f.auth, "auth", "", "With --client branchyard: backend auth mode ('key', 'token-proxy', or 'turn-token')")
	fl.StringVar(&f.aud, "audience", "", "With --client branchyard --auth turn-token: expected JWT audience bound in AIPlex agent federation")
	fl.BoolVar(&f.withSkills, "with-skills", false, "With --client branchyard: also configure [skills] backend pointing at the AIPlex access point")
	fl.StringVar(&f.telemetry, "with-telemetry", "", "With --write: also point the client's own OpenTelemetry export at this OTLP endpoint, or 'aiplex' for this deployment's own receiver, which records the client's usage events as reported records (prompts stay redacted; the token is never written)")
	fl.StringVar(&f.telemetryProtocol, "telemetry-protocol", "", "With --write and --with-telemetry: override OTLP protocol inference ('http' or 'grpc')")
}

// rejectWriteOnly refuses write-only flags used without --write.
func (f *connectWriteFlags) rejectWriteOnly(cmd *cobra.Command) error {
	for _, name := range []string{"model", "token-helper", "with-telemetry", "telemetry-protocol", "yes", "file", "auth", "audience", "with-skills"} {
		if cmd.Flags().Changed(name) {
			return usageError("--"+name+" only applies with --write or --undo", "Add --write, or drop the flag")
		}
	}
	return nil
}

func (f *connectWriteFlags) discoveryScope(cmd *cobra.Command) string {
	if cmd.Flags().Changed("scope") {
		return f.scope
	}
	return ""
}

func connectWriteHint(ap, client string) string {
	if _, ok := harness.FindTarget(client); client != "generic" && !ok {
		return ""
	}
	if client == "branchyard" {
		return "To merge these tables into branchyard.toml (diff first, backup, undo with --undo; ./branchyard.toml must exist, or use --scope user for ~/.config/branchyard/config.toml or --file PATH): aiplex connect " + ap + " --client branchyard --write"
	}
	if client == "generic" {
		client = "claude-code"
	}
	return fmt.Sprintf("To write this into the client's own config (diff first, backup, undo with --undo): aiplex connect %s --client %s --write", ap, client)
}

func connectBackupRoot() (string, string, error) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", "", fmt.Errorf("cannot find your home directory: %v", err)
	}
	return home, harness.BackupRoot(home), nil
}

func connectAction(c harness.Change) string {
	switch {
	case !c.Changed():
		return "unchanged"
	case c.Delete:
		return "remove"
	case !c.Existed:
		return "create"
	default:
		return "update"
	}
}

func printChanges(out *strings.Builder, changes []harness.Change) (changed int) {
	for _, c := range changes {
		d := c.Diff()
		if d == "" {
			fmt.Fprintf(out, "%s: already up to date\n", c.Path)
			continue
		}
		changed++
		fmt.Fprintf(out, "%s (%s)\n%s\n", c.Path, connectAction(c), d)
	}
	return changed
}

func (f *connectWriteFlags) validateClient(cmd *cobra.Command, client string) error {
	if cmd.Flags().Changed("file") && strings.TrimSpace(f.file) == "" {
		return usageError("--file requires a path")
	}
	if f.file != "" && client != "branchyard" {
		return usageError("--file only applies to --client branchyard")
	}
	if (f.auth != "" || f.aud != "" || f.withSkills) && client != "branchyard" {
		return usageError("--auth, --audience and --with-skills only apply to --client branchyard")
	}
	if cmd.Flags().Changed("telemetry-protocol") {
		tp := strings.ToLower(strings.TrimSpace(f.telemetryProtocol))
		if tp != "http" && tp != "grpc" {
			return usageError(fmt.Sprintf("--telemetry-protocol must be http or grpc, not %q", f.telemetryProtocol))
		}
		if !cmd.Flags().Changed("with-telemetry") || strings.TrimSpace(f.telemetry) == "" {
			return usageError("--telemetry-protocol requires --with-telemetry")
		}
		if strings.EqualFold(strings.TrimSpace(f.telemetry), harness.TelemetryAIPlex) && tp == "grpc" {
			return usageError("AIPlex's OTLP receiver speaks HTTP only (--telemetry-protocol http)")
		}
	}
	if client == "branchyard" {
		return f.validateBranchyard(cmd)
	}
	return nil
}

func (f *connectWriteFlags) validateBranchyard(cmd *cobra.Command) error {
	if cmd.Flags().Changed("scope") && f.scope == "user" && f.file != "" {
		return usageError("--scope user and --file cannot be combined for branchyard", "Drop --file to write ~/.config/branchyard/config.toml, or drop --scope user to edit the named file")
	}
	if cmd.Flags().Changed("model") {
		return usageError("--model does not apply to --client branchyard", "Its routes name every model the access point offers; drop the flag")
	}
	if cmd.Flags().Changed("with-telemetry") && !strings.EqualFold(strings.TrimSpace(f.telemetry), harness.TelemetryAIPlex) {
		return usageError(fmt.Sprintf("--with-telemetry %q does not apply to --client branchyard", f.telemetry), "Branchyard routes model-gateway telemetry through its AIPlex backend: pass --with-telemetry aiplex, or drop the flag")
	}
	authMode := strings.ToLower(strings.TrimSpace(f.auth))
	switch authMode {
	case "", "key", "token-proxy", "turn-token":
	default:
		return usageError(fmt.Sprintf("--auth must be key, token-proxy, or turn-token, not %q", f.auth))
	}
	if authMode == "turn-token" && strings.TrimSpace(f.aud) == "" {
		return usageError("--auth turn-token requires --audience", "Pass --audience matching your `aiplex agents identity bind ... --preset branchyard` binding")
	}
	if authMode != "turn-token" && strings.TrimSpace(f.aud) != "" {
		return usageError("--audience requires --auth turn-token")
	}
	if (authMode == "turn-token" || authMode == "key") && f.tokenHelper {
		return usageError(fmt.Sprintf("--auth %s cannot be combined with --token-helper", authMode))
	}
	return nil
}

func (f *connectWriteFlags) resolveTarget(cmd *cobra.Command, ap, client string) (harness.Target, error) {
	if !cmd.Flags().Changed("client") {
		clients, err := localClients(f.discoveryScope(cmd))
		if err != nil {
			return harness.Target{}, err
		}
		ids := detectedClientIDs(clients)
		if len(ids) == 0 {
			return harness.Target{}, usageError("no supported client detected", "Specify --client with one of: "+strings.Join(harness.WritableTargets(), ", "))
		}
		if len(ids) > 1 {
			return harness.Target{}, usageError("multiple clients detected: "+strings.Join(ids, ", "), "Select one with --client.")
		}
		client = ids[0]
	}
	target, supported := harness.FindTarget(client)
	if !supported {
		why := "choose one of: " + strings.Join(harness.WritableTargets(), ", ")
		if client == "antigravity-acp" {
			why = "antigravity-acp is print-only: run `aiplex connect " + ap + " --client " + client + "` and apply the fragment by hand"
		}
		return harness.Target{}, usageError(fmt.Sprintf("file configuration does not support --client %q", client), why)
	}
	return target, f.validateClient(cmd, client)
}

func runConnectWrite(cmd *cobra.Command, ap, client string, f *connectWriteFlags) error {
	readOnly := f.dryRun || f.check
	if cmd.Flags().Changed("request-id") && !fleet.ValidRequestID(f.requestID) {
		return usageError("--request-id needs the X-Aiplex-Request-Id header from a model response")
	}
	if readOnly {
		defer cliconfig.SetReadOnly()()
	} else if machineOutput() {
		return usageError("--write prints a diff", "Use --dry-run -o json to preview file actions.")
	}
	if !readOnly && f.yes && (ap == "" || !cmd.Flags().Changed("client")) {
		return usageError("--write --yes requires an explicit access point and --client", "Run aiplex connect to discover your choices.")
	}
	target, err := f.resolveTarget(cmd, ap, client)
	if err != nil {
		return err
	}
	client = target.ID
	home, root, err := connectBackupRoot()
	if err != nil {
		return err
	}
	cwd, _ := os.Getwd()
	api, selected, err := connectAPI(readOnly, ap != "")
	if err != nil {
		return err
	}
	if api == nil {
		return usageError("no API selected", "Start a local API with aiplex dev --detach or select a context.")
	}
	if ap == "" {
		var d connectDiscovery
		if err := d.scan(cmd.Context(), api); err != nil {
			return err
		}
		ap, err = d.oneAP()
		if err != nil {
			return err
		}
	}
	c, err := api.ConnectAccessPoint(cmd.Context(), ap, target.ConnectClient)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	if c.AccessPointID != ap {
		return newCLIError(exitError, "access point configuration did not match the requested ID", "Check the selected API with aiplex config check.")
	}
	opts, err := f.planOptions(cmd, c, selected, client, home, cwd)
	if err != nil {
		return err
	}
	plan, err := target.Plan(c, opts)
	if err != nil {
		return newCLIError(exitError, "plan "+client+" configuration: "+err.Error())
	}
	if f.check || machineOutput() {
		return reportConnectPlan(cmd, api, ap, client, plan, f)
	}
	return applyConnectPlan(cmd, ap, client, root, plan, f)
}

func (f *connectWriteFlags) planOptions(cmd *cobra.Command, c *aiplex.AccessPointConnect, selected target, client, home, cwd string) (harness.Options, error) {
	opts := harness.Options{
		Home:              home,
		Cwd:               cwd,
		Scope:             f.scope,
		Model:             f.model,
		TokenHelper:       f.tokenHelper,
		Telemetry:         f.telemetry,
		TelemetryProtocol: f.telemetryProtocol,
		File:              f.file,
		AuthMode:          f.auth,
		Audience:          f.aud,
		WithSkills:        f.withSkills,
	}
	if client == "branchyard" && !cmd.Flags().Changed("scope") {
		opts.Scope = "project"
	}
	if strings.EqualFold(strings.TrimSpace(f.telemetry), harness.TelemetryAIPlex) {
		opts.Telemetry, opts.TelemetryAIPlex = aiplexOTLPURL(c, selected.URL), true
	}
	useTokenHelper := f.tokenHelper || strings.EqualFold(strings.TrimSpace(f.auth), "token-proxy")
	if useTokenHelper && (client != "branchyard" || cmd.Flags().Changed("context") || os.Getenv("AIPLEX_CONTEXT") != "") {
		name, err := tokenHelperContext(selected)
		if err != nil {
			return harness.Options{}, err
		}
		opts.HelperContext = name
	}
	return opts, nil
}

func applyConnectPlan(cmd *cobra.Command, ap, client, root string, plan *harness.Plan, f *connectWriteFlags) error {
	out := cmd.OutOrStdout()
	var preview strings.Builder
	fmt.Fprintf(&preview, "Client: %s  Access point: %s\n", client, ap)
	for _, n := range plan.Preamble {
		fmt.Fprintf(&preview, "Note: %s\n", n)
	}
	changed := printChanges(&preview, plan.Changes)
	if plan.Print != "" {
		fmt.Fprintln(&preview, plan.Print)
	}
	if _, err := io.WriteString(out, preview.String()); err != nil {
		return fmt.Errorf("show client preview: %w", err)
	}
	var summary strings.Builder
	switch {
	case changed == 0 && plan.Print == "":
		fmt.Fprintln(&summary, "Nothing to change.")
	case changed > 0 && f.dryRun:
		fmt.Fprintln(&summary, "Dry run: nothing was written.")
	case changed > 0:
		q := fmt.Sprintf("Write %d file(s) for %s via %s? The originals are backed up under %s.", changed, client, ap, root)
		if err := confirmWith(cmd, f.yes, q, "this edits your client's configuration files", "cancelled; nothing was written"); err != nil {
			return err
		}
		dir, err := harness.Apply(root, client, ap, plan.Changes, time.Now())
		if err != nil {
			return fmt.Errorf("connect --write: %w", err)
		}
		if err := harness.VerifyFiles(plan.Changes); err != nil {
			return newCLIError(exitConflict, "could not verify the written files: "+err.Error(), "Review the backup in "+dir+" before retrying.")
		}
		fmt.Fprintf(&summary, "Wrote %d file(s). Verified on disk. Backup and manifest: %s\nUndo: aiplex connect --undo --client %s\n", changed, dir, client)
	}
	for _, n := range plan.Notes {
		fmt.Fprintf(&summary, "Note: %s\n", n)
	}
	if len(plan.Remaining) > 0 {
		fmt.Fprintln(&summary, "\nStill to do by hand:")
		for _, r := range plan.Remaining {
			fmt.Fprintf(&summary, "  - %s\n", r)
		}
	}
	_, err := io.WriteString(out, summary.String())
	return err
}

// tokenHelperContext names the context the credential helper must use. The
// helper runs later, from the client, so it cannot see this command's flags or
// environment: it is told the context explicitly. That only works when the
// context has a stored token.
func tokenHelperContext(t target) (string, error) {
	hint := "Create and sign in to a context first: aiplex config set-context NAME --url URL, then aiplex login --context NAME. Or drop --token-helper and export the token in the shell that starts the client."
	if t.Context == "" {
		return "", usageError("--token-helper needs a stored context, and none is selected; your credentials come only from the environment or flags", hint)
	}
	cfg, err := cliconfig.Load()
	if err != nil || !matchesContextURL(cfg.Contexts[t.Context], t.URL) {
		return "", usageError("--token-helper needs the API URL of its stored context", "Check the selected URL with: aiplex config check")
	}
	creds, err := cliconfig.LoadCredentials()
	if err != nil || creds.GetToken(t.Context) == nil || creds.GetToken(t.Context).AccessToken == "" {
		return "", usageError(fmt.Sprintf("--token-helper needs a stored token for context %q, and there is none", t.Context), hint)
	}
	return t.Context, nil
}

func runConnectUndo(cmd *cobra.Command, client string, f *connectWriteFlags) error {
	if f.write {
		return usageError("--undo and --write cannot be combined")
	}
	if machineOutput() {
		return usageError("--undo prints a diff; -o json and -o yaml are not supported with it")
	}
	for _, name := range []string{"scope", "model", "token-helper", "with-telemetry", "telemetry-protocol", "auth", "audience", "with-skills"} {
		if cmd.Flags().Changed(name) {
			return usageError("--"+name+" only applies with --write, not --undo", "Drop --"+name+", or replace --undo with --write")
		}
	}
	_, root, err := connectBackupRoot()
	if err != nil {
		return err
	}
	if !cmd.Flags().Changed("client") {
		client = ""
	}
	targetPath := ""
	if cmd.Flags().Changed("file") || f.file != "" {
		if client != "branchyard" {
			return usageError("--file only applies to --client branchyard")
		}
		if strings.TrimSpace(f.file) == "" {
			return usageError("--file requires a path")
		}
		targetPath = f.file
		if !filepath.IsAbs(targetPath) {
			if cwd, cwdErr := os.Getwd(); cwdErr == nil && cwd != "" {
				targetPath = filepath.Join(cwd, targetPath)
			}
		}
	}
	dir, m, err := harness.LatestBackupForTarget(root, client, targetPath)
	if errors.Is(err, harness.ErrInvalidBackup) {
		return newCLIError(exitError, "connect --undo: "+err.Error())
	}
	if err != nil {
		return newCLIError(exitNotFound, err.Error())
	}
	changes, err := harness.PlanUndo(dir, m)
	if err != nil {
		return newCLIError(exitError, "connect --undo: "+err.Error())
	}
	out := cmd.OutOrStdout()
	var preview strings.Builder
	fmt.Fprintf(&preview, "Restoring the backup of %s made %s (%s)\n\n", m.Client, m.CreatedAt, dir)
	changed := printChanges(&preview, changes)
	if _, err := io.WriteString(out, preview.String()); err != nil {
		return fmt.Errorf("show restore preview: %w", err)
	}
	if f.dryRun {
		_, err := fmt.Fprintln(out, "Dry run: nothing was changed.")
		return err
	}
	if changed == 0 {
		if _, err := fmt.Fprintln(out, "The files already match the backup. Marking it undone."); err != nil {
			return err
		}
	}
	if changed > 0 {
		q := fmt.Sprintf("Restore %d file(s)? Changes made to them since the backup are lost.", changed)
		if err := confirmWith(cmd, f.yes, q, "this overwrites your client's configuration files", "cancelled; nothing was restored"); err != nil {
			return err
		}
	}
	if err := harness.ApplyUndo(dir, m, changes); err != nil {
		return fmt.Errorf("connect --undo: %w", err)
	}
	_, err = fmt.Fprintf(out, "Restored %d file(s).\n", changed)
	return err
}

// aiplexOTLPURL is this deployment's OTLP receiver. The base URL comes from
// the URLs the server advertises for the access point (its public URL), and
// falls back to the URL this command is talking to.
func aiplexOTLPURL(c *aiplex.AccessPointConnect, fallback string) string {
	candidates := []string{c.MCPURL, c.SkillsURL}
	for _, u := range c.BaseURLs {
		candidates = append(candidates, u)
	}
	for _, u := range candidates {
		if i := strings.Index(u, "/ap/"+c.AccessPointID); i > 0 {
			return u[:i] + "/otlp"
		}
	}
	return strings.TrimRight(fallback, "/") + "/otlp"
}
