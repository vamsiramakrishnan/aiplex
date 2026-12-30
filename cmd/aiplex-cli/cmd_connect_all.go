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
)

// clientPlan is the plan for one detected client under `connect --all`.
type clientPlan struct {
	ID   string
	Plan *harness.Plan
}

// refuseAll rejects every argument and flag that `connect --all` cannot honor
// for all detected clients, before anything is read.
func refuseAll(cmd *cobra.Command, args []string, group string, f *connectWriteFlags) error {
	actions := 0
	for _, on := range []bool{f.write, f.dryRun, f.check} {
		if on {
			actions++
		}
	}
	if actions != 1 {
		return usageError("--all needs exactly one of --dry-run, --write or --check")
	}
	if f.undo {
		return usageError("--all cannot be combined with --undo", "Undo one client at a time: aiplex connect --undo --client <client>")
	}
	if group != "" {
		return usageError("--group cannot be combined with --all")
	}
	for _, name := range []string{"client", "model", "file", "auth", "audience", "with-skills", "request-id"} {
		if cmd.Flags().Changed(name) {
			return usageError("--"+name+" cannot be combined with --all", "Configure one client at a time with --client.")
		}
	}
	if len(args) == 1 && args[0] == "" {
		return usageError("access point ID cannot be empty")
	}
	if f.yes && len(args) == 0 {
		return usageError("--all --yes requires an explicit access point", "Run aiplex connect to discover your choices.")
	}
	return nil
}

func runConnectAll(cmd *cobra.Command, args []string, group string, f *connectWriteFlags) error {
	if err := refuseAll(cmd, args, group, f); err != nil {
		return err
	}
	if f.write && machineOutput() {
		return usageError("--write prints a diff", "Use --dry-run -o json to preview file actions.")
	}
	ap := ""
	if len(args) == 1 {
		ap = args[0]
	}
	readOnly := !f.write
	if readOnly {
		defer cliconfig.SetReadOnly()()
	}
	ap, root, plans, err := planAll(cmd, ap, f, readOnly)
	if err != nil {
		return err
	}
	if f.write {
		return writeAll(cmd, ap, root, plans, f.yes)
	}
	if f.check || machineOutput() {
		return reportAll(cmd, ap, plans, f.check)
	}
	return previewAll(cmd.OutOrStdout(), ap, plans)
}

// planAll plans every detected client and returns the access point, the backup
// root and the plans. Any failure returns no plans: a client is never skipped.
// When readOnly is set the caller must also defer cliconfig.SetReadOnly()().
func planAll(cmd *cobra.Command, ap string, f *connectWriteFlags, readOnly bool) (string, string, []clientPlan, error) {
	clients, err := localClients(f.discoveryScope(cmd))
	if err != nil {
		return "", "", nil, err
	}
	ids := detectedClientIDs(clients)
	if len(ids) == 0 {
		return "", "", nil, usageError("no supported client detected", "Supported clients: "+strings.Join(harness.WritableTargets(), ", "))
	}
	home, root, err := connectBackupRoot()
	if err != nil {
		return "", "", nil, err
	}
	cwd, _ := os.Getwd()
	api, selected, err := connectAPI(readOnly, ap != "")
	if err != nil {
		return "", "", nil, err
	}
	if api == nil {
		return "", "", nil, usageError("no API selected", "Start a local API with aiplex dev --detach or select a context.")
	}
	if ap == "" {
		var d connectDiscovery
		if err := d.scan(cmd.Context(), api); err != nil {
			return "", "", nil, err
		}
		if ap, err = d.oneAP(); err != nil {
			return "", "", nil, err
		}
	}
	planOne := func(id string) (*harness.Plan, error) {
		target, ok := harness.FindTarget(id)
		if !ok {
			return nil, fmt.Errorf("no file writer for this client")
		}
		if err := f.validateClient(cmd, id); err != nil {
			return nil, err
		}
		c, err := api.ConnectAccessPoint(cmd.Context(), ap, target.ConnectClient)
		if err != nil {
			return nil, fmt.Errorf("connect: %w", err)
		}
		if c.AccessPointID != ap {
			return nil, newCLIError(exitError, "access point configuration did not match the requested ID", "Check the selected API with aiplex config check.")
		}
		opts, err := f.planOptions(cmd, c, selected, id, home, cwd)
		if err != nil {
			return nil, err
		}
		return target.Plan(c, opts)
	}
	plans := make([]clientPlan, 0, len(ids))
	for _, id := range ids {
		plan, err := planOne(id)
		if err != nil {
			return "", "", nil, clientError(id, err)
		}
		plans = append(plans, clientPlan{ID: id, Plan: plan})
	}
	if err := refuseSharedFiles(plans); err != nil {
		return "", "", nil, err
	}
	return ap, root, plans, nil
}

// clientError names the client in an error. A cliError is copied because it is
// reported by its own message, which would drop a wrapping prefix.
func clientError(id string, err error) error {
	var ce *cliError
	if errors.As(err, &ce) {
		named := *ce
		named.msg = id + ": " + ce.msg
		return &named
	}
	return fmt.Errorf("%s: %w", id, err)
}

// refuseSharedFiles stops when two plans touch one file, including through a
// symbolic link: each plan was made without the other's changes.
func refuseSharedFiles(plans []clientPlan) error {
	owner := map[string]string{}
	for _, p := range plans {
		for _, c := range p.Plan.Changes {
			path := filepath.Clean(c.Path)
			if real, err := filepath.EvalSymlinks(path); err == nil {
				path = real
			}
			if other, ok := owner[path]; ok {
				return newCLIError(exitConflict, fmt.Sprintf("%s and %s both change %s", other, p.ID, c.Path), "Configure them one at a time with --client.")
			}
			owner[path] = p.ID
		}
	}
	return nil
}

// clientPreview writes what one client's plan would change and returns the
// number of files it would change.
func clientPreview(s *strings.Builder, ap string, p clientPlan) int {
	fmt.Fprintf(s, "Client: %s  Access point: %s\n", p.ID, ap)
	for _, n := range p.Plan.Preamble {
		fmt.Fprintf(s, "Note: %s\n", n)
	}
	changed := printChanges(s, p.Plan.Changes)
	if p.Plan.Print != "" {
		fmt.Fprintln(s, p.Plan.Print)
	}
	return changed
}

// clientNotes writes a plan's notes and the steps left to the person.
func clientNotes(s *strings.Builder, plan *harness.Plan) {
	for _, n := range plan.Notes {
		fmt.Fprintf(s, "Note: %s\n", n)
	}
	if len(plan.Remaining) > 0 {
		fmt.Fprintln(s, "\nStill to do by hand:")
		for _, r := range plan.Remaining {
			fmt.Fprintf(s, "  - %s\n", r)
		}
	}
}

func previewAll(out io.Writer, ap string, plans []clientPlan) error {
	var s strings.Builder
	for _, p := range plans {
		clientPreview(&s, ap, p)
		clientNotes(&s, p.Plan)
		s.WriteString("\n")
	}
	s.WriteString("Dry run: nothing was written.\n")
	if _, err := io.WriteString(out, s.String()); err != nil {
		return fmt.Errorf("show client previews: %w", err)
	}
	return nil
}

// writtenClient is a client whose files were written and verified.
type writtenClient struct {
	id, dir string
	files   int
}

// writeAll shows every client's preview, asks once, then applies each plan with
// its own backup. It is not atomic across clients.
func writeAll(cmd *cobra.Command, ap, root string, plans []clientPlan, yes bool) error {
	out := cmd.OutOrStdout()
	var preview strings.Builder
	total := 0
	var changing []string
	for _, p := range plans {
		if n := clientPreview(&preview, ap, p); n > 0 {
			total += n
			changing = append(changing, p.ID)
		}
		preview.WriteString("\n")
	}
	if _, err := io.WriteString(out, preview.String()); err != nil {
		return fmt.Errorf("show client previews: %w", err)
	}
	var written []writtenClient
	if total > 0 {
		q := fmt.Sprintf("Write %d file(s) for %s via %s? The originals are backed up under %s.", total, strings.Join(changing, ", "), ap, root)
		if err := confirmWith(cmd, yes, q, "this edits your client's configuration files", "cancelled; nothing was written"); err != nil {
			return err
		}
		var err error
		if written, err = applyAll(root, ap, plans); err != nil {
			return err
		}
	}
	return summarizeAll(out, plans, written)
}

// applyAll writes and verifies each changed plan in order and stops at the
// first failure.
func applyAll(root, ap string, plans []clientPlan) ([]writtenClient, error) {
	var written []writtenClient
	for _, p := range plans {
		n := 0
		for _, c := range p.Plan.Changes {
			if c.Changed() {
				n++
			}
		}
		if n == 0 {
			continue
		}
		dir, err := harness.Apply(root, p.ID, ap, p.Plan.Changes, time.Now())
		if err != nil {
			return nil, writeAllError(exitError, p.ID, err, dir, root, written)
		}
		if err := harness.VerifyFiles(p.Plan.Changes); err != nil {
			return nil, writeAllError(exitConflict, p.ID, fmt.Errorf("could not verify the written files: %w", err), dir, root, written)
		}
		written = append(written, writtenClient{p.ID, dir, n})
	}
	return written, nil
}

// writeAllError names the failed client, how to undo each client already
// written and where the failed client's originals are.
func writeAllError(code int, id string, err error, dir, root string, written []writtenClient) error {
	hints := make([]string, 0, len(written)+3)
	for _, w := range written {
		hints = append(hints, "Already written: "+w.id+". Undo: aiplex connect --undo --client "+w.id)
	}
	if len(written) == 0 {
		hints = append(hints, "No other client was written.")
	}
	backup := dir
	if dir == "" {
		dir = root
	}
	hints = append(hints, "Review "+id+" and the backups in "+dir+" before retrying.")
	// Offer undo only with a manifest: without one, undo would restore an
	// older backup of this client.
	if backup != "" {
		if _, serr := os.Stat(filepath.Join(backup, "manifest.json")); serr == nil {
			hints = append(hints, id+" may be partly written. Undo: aiplex connect --undo --client "+id)
		}
	}
	return newCLIError(code, id+": "+err.Error(), hints...)
}

func summarizeAll(out io.Writer, plans []clientPlan, written []writtenClient) error {
	var s strings.Builder
	if len(written) == 0 {
		s.WriteString("Nothing to change.\n")
	}
	for _, w := range written {
		fmt.Fprintf(&s, "%s: Wrote %d file(s). Verified on disk. Backup and manifest: %s\nUndo: aiplex connect --undo --client %s\n", w.id, w.files, w.dir, w.id)
	}
	for _, p := range plans {
		if len(p.Plan.Notes)+len(p.Plan.Remaining) == 0 {
			continue
		}
		fmt.Fprintf(&s, "\n%s:\n", p.ID)
		clientNotes(&s, p.Plan)
	}
	if _, err := io.WriteString(out, s.String()); err != nil {
		return fmt.Errorf("show client results: %w", err)
	}
	return nil
}

type clientReport struct {
	Client      string        `json:"client"`
	State       string        `json:"state"`
	Files       []connectFile `json:"files"`
	ManualSteps int           `json:"manual_steps"`
}

// reportAll reports each client's state and files, never file contents or the
// connect response. Under check, any client not proven current is a conflict.
func reportAll(cmd *cobra.Command, ap string, plans []clientPlan, check bool) error {
	clients := make([]clientReport, 0, len(plans))
	var differing []string
	for _, p := range plans {
		state, files := connectPlanState(p.Plan)
		clients = append(clients, clientReport{p.ID, state, files, len(p.Plan.Remaining)})
		if state != "current" {
			differing = append(differing, p.ID)
		}
	}
	out := cmd.OutOrStdout()
	if machineOutput() {
		if err := writeConnectReport(out, map[string]any{"access_point": ap, "clients": clients}); err != nil {
			return err
		}
	} else {
		var s strings.Builder
		for _, c := range clients {
			fmt.Fprintf(&s, "%s via %s · client files\n", c.Client, ap)
			for _, f := range c.Files {
				fmt.Fprintf(&s, "  %-10s %s\n", f.Action, f.Path)
			}
			fmt.Fprintf(&s, "  state: %s\n", c.State)
		}
		if _, err := io.WriteString(out, s.String()); err != nil {
			return fmt.Errorf("show client states: %w", err)
		}
	}
	if check && len(differing) > 0 {
		return newCLIError(exitConflict, "client configuration differs or cannot be verified: "+strings.Join(differing, ", "),
			"Run aiplex connect "+ap+" --all --dry-run with the same flags.")
	}
	return nil
}
