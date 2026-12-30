package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/internal/harness"
	"github.com/vamsiramakrishnan/aiplex/pkg/cliconfig"
	"github.com/vamsiramakrishnan/aiplex/pkg/fleet"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// Never expose the target (which includes credentials), the response's
// snippets, or the contents of a local file in a structured report.
type connectDiscovery struct {
	Clients      []harness.Detection `json:"clients"`
	AccessPoints []string            `json:"access_points"`
	More         bool                `json:"more_access_points"`
	Next         string              `json:"next"`
}

func detectedClientIDs(clients []harness.Detection) []string {
	var ids []string
	for _, c := range clients {
		if c.OnPath || c.ConfigFound {
			ids = append(ids, c.ID)
		}
	}
	return ids
}

func (d *connectDiscovery) scan(ctx context.Context, api *aiplex.Client) error {
	page, err := api.ListVisibleAccessPointsPage(ctx, aiplex.ResourcePageOptions{Limit: 20})
	if err != nil {
		return fmt.Errorf("discover access points: %w", err)
	}
	d.More = page.NextCursor != ""
	d.AccessPoints = make([]string, 0, len(page.Records))
	for _, record := range page.Records {
		if !safeCandidate(record.ID) {
			return fmt.Errorf("invalid access point ID in discovery response")
		}
		d.AccessPoints = append(d.AccessPoints, record.ID)
	}
	return nil
}

func (d connectDiscovery) oneAP() (string, error) {
	if len(d.AccessPoints) == 1 && !d.More {
		return d.AccessPoints[0], nil
	}
	if len(d.AccessPoints) == 0 && !d.More {
		return "", newCLIError(exitNotFound, "no visible access points", "Check your identity with aiplex doctor --client or ask an administrator for access.")
	}
	return "", usageError("specify an access point because discovery found multiple results or more pages", "Choose an ID with aiplex access-points list.")
}

// A dry run, check or discovery must not refresh a stored credential or
// initialize a fresh home. Use one target snapshot across both API reads.
func connectAPI(readOnly, explicitAP bool) (*aiplex.Client, target, error) {
	cfg, err := onboardingConfig()
	if err != nil {
		return nil, target{}, err
	}
	t, err := resolveConfigTarget(cfg, !readOnly)
	if err != nil {
		return nil, target{}, usageError("cannot read CLI credentials", "Run aiplex config check.")
	}
	if t.URLSource == "default" && !explicitAP {
		return nil, t, nil
	}
	return clientForTarget(t), t, nil
}

func localClients(scope string) ([]harness.Detection, error) {
	home, _, err := connectBackupRoot()
	if err != nil {
		return nil, err
	}
	cwd, _ := os.Getwd()
	return harness.Discover(home, cwd, scope, commandOnPath)
}

func discoverConnect(cmd *cobra.Command, scope string) error {
	defer cliconfig.SetReadOnly()()
	clients, err := localClients(scope)
	if err != nil {
		return err
	}
	d := connectDiscovery{Clients: clients}
	api, _, err := connectAPI(true, false)
	if err != nil {
		return err
	}
	prefix := "aiplex"
	if contextFlag != "" {
		prefix += " --context " + shellQuoteArg(contextFlag)
	}
	if apiURL != "" {
		prefix += " --url " + shellQuoteArg(apiURL)
	}
	if api == nil {
		d.Next = "aiplex dev --detach"
	} else {
		if err := d.scan(cmd.Context(), api); err != nil {
			return err
		}
		ap, err := d.oneAP()
		switch {
		case len(d.AccessPoints) == 0 && !d.More:
			d.Next = prefix + " doctor --client"
		case err != nil:
			d.Next = prefix + " access-points list"
		default:
			client := "CLIENT"
			if ids := detectedClientIDs(clients); len(ids) == 1 {
				client = ids[0]
			}
			d.Next = prefix + " connect " + ap + " --client " + client + " --dry-run"
			if scope != "" {
				d.Next += " --scope " + scope
			}
		}
	}
	out := cmd.OutOrStdout()
	if machineOutput() {
		return writeConnectReport(out, d)
	}
	t := newTable(keyCol("CLIENT"), col("COMMAND ON PATH"), col("CONFIG FOUND"), col("SCOPE"))
	for _, c := range clients {
		command, config := "-", "-"
		if c.OnPath {
			command = c.Command
		}
		if c.ConfigFound {
			config = "yes"
		}
		t.add(c.ID, command, config, c.Scope)
	}
	t.render(out)
	aps := strings.Join(d.AccessPoints, ", ")
	switch {
	case d.AccessPoints == nil:
		aps = "no API selected. Start locally or select a context."
	case d.More:
		aps += " (partial list)"
	case len(d.AccessPoints) == 0:
		aps = "none visible. Check your identity or ask for access."
	}
	if strings.Contains(d.Next, "--client CLIENT") {
		_, err = fmt.Fprintf(out, "\nAccess points: %s\nChoose a client ID from the table to replace CLIENT.\nNext: %s\n", aps, d.Next)
		return err
	}
	_, err = fmt.Fprintf(out, "\nAccess points: %s\nNext: %s\n", aps, d.Next)
	return err
}

func writeConnectReport(out io.Writer, v any) error {
	if output == "yaml" {
		return writeYAMLViaJSON(out, v)
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// Verify the exchange independently of client files. A label supplied by a
// harness cannot prove which process made the call.
func checkConnectRequest(ctx context.Context, api *aiplex.Client, ap, requestID string) (string, error) {
	identity, err := api.GetIdentity(ctx)
	if err != nil {
		return "", fmt.Errorf("verify request identity: %w", err)
	}
	principal := identity.Identity.PrincipalID
	if identity.TenantID == "" || principal == "" {
		return "", newCLIError(exitAuth, "cannot verify request without a resolved tenant and principal", "Run aiplex doctor --client.")
	}
	page, err := api.QueryUsageRecords(ctx, aiplex.UsageRecordsQuery{
		UsageFilter: aiplex.UsageFilter{RequestID: requestID, PrincipalID: principal}, Limit: 20,
	})
	if err != nil {
		return "", fmt.Errorf("verify managed request: %w", err)
	}
	v := fleet.ClassifyExchange(fleet.EvidenceInference, identity.TenantID, ap, principal, requestID, nil, page.Records)
	if v.Outcome == fleet.OutcomeVerified {
		return v.Outcome, nil
	}
	if page.NextCursor != "" || v.Reason == "" {
		return "", fmt.Errorf("cannot verify this request from an incomplete ledger result")
	}
	return v.Reason, nil
}

type connectFile struct {
	Path   string `json:"path"`
	Action string `json:"action"`
}

// connectPlanState reports the files a plan covers and whether they are current.
// A plan with no changes is "manual": nothing on disk can prove it is current.
func connectPlanState(plan *harness.Plan) (state string, files []connectFile) {
	files = make([]connectFile, 0, len(plan.Changes))
	state = "current"
	if len(plan.Changes) == 0 {
		state = "manual"
	}
	for _, change := range plan.Changes {
		files = append(files, connectFile{change.Path, connectAction(change)})
		if change.Changed() {
			state = "changes_required"
		}
	}
	return state, files
}

// Summarize the exact plan used for --write. A plan with only a printed
// fragment (e.g. no branchyard.toml) cannot prove that a file is current.
func reportConnectPlan(cmd *cobra.Command, api *aiplex.Client, ap, client string, plan *harness.Plan, flags *connectWriteFlags) error {
	state, files := connectPlanState(plan)
	report := map[string]any{"access_point": ap, "client": client, "state": state, "files": files, "manual_steps": len(plan.Remaining)}
	var request string
	if flags.requestID != "" {
		var err error
		request, err = checkConnectRequest(cmd.Context(), api, ap, flags.requestID)
		if err != nil {
			return err
		}
		report["managed_request"] = request
		report["process_identity"] = "unverified"
	}
	out := cmd.OutOrStdout()
	if machineOutput() {
		if err := writeConnectReport(out, report); err != nil {
			return err
		}
	} else {
		var s strings.Builder
		fmt.Fprintf(&s, "%s via %s · client files\n", client, ap)
		for _, f := range files {
			fmt.Fprintf(&s, "  %-10s %s\n", f.Action, f.Path)
		}
		if request != "" {
			fmt.Fprintf(&s, "Managed model request for this principal: %s\nThe ledger cannot identify which application sent it.\n", request)
		} else if state == "current" {
			s.WriteString("Files match. Add --request-id ID to check one managed model request.\n")
		}
		if _, err := io.WriteString(out, s.String()); err != nil {
			return err
		}
	}
	if flags.check && state == "manual" {
		hint := "Choose an access point that offers the requested client an endpoint."
		if client == "branchyard" {
			hint = "Choose a Branchyard project, --scope user or --file PATH."
		}
		return newCLIError(exitConflict, "no file to verify", hint)
	}
	if flags.check && state == "changes_required" {
		return newCLIError(exitConflict, "client configuration differs", "Run --dry-run with the same client settings, omitting --check and --request-id.")
	}
	if request != "" && request != fleet.OutcomeVerified {
		return newCLIError(exitConflict, "managed model request unverified: "+request, "Check the response ID, principal and access point. If the ledger is delayed, repeat the check without resending the request.")
	}
	return nil
}
