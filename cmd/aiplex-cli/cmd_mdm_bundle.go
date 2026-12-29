package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/mdm"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// mdmBundleDefaultClients are the harnesses a bundle covers when --clients is
// not given. Ones the access point cannot serve are left out with a note.
var mdmBundleDefaultClients = []string{mdm.ClientClaudeCode, mdm.ClientCodex, mdm.ClientGeminiCLI, mdm.ClientAntigravity}

// mdmBundleOSes lists the operating systems in the order the bundle renders.
var mdmBundleOSes = []string{mdm.OSMacOS, mdm.OSWindows, mdm.OSLinux}

// mdmVisibleLimit bounds the access points listed in a resolution error.
const mdmVisibleLimit = 50

type mdmBundleOpts struct {
	accessPoint   string
	outDir        string
	baseURL       string
	contextName   string
	org           string
	clients       []string
	oses          []string
	macosTarget   string
	windowsTarget string
	linuxTarget   string
	tokenProxy    bool
}

// mdmClientProfile is what the access point says about one harness.
type mdmClientProfile struct {
	Client string   `json:"client"`
	Status string   `json:"status"`          // "ready", "not_served", "browser_policy"
	Wires  []string `json:"wires,omitempty"` // wire families the access point offers
	Models int      `json:"models"`
	Reason string   `json:"reason,omitempty"`
}

// mdmBundleOSResult is one rendered operating system directory.
type mdmBundleOSResult struct {
	OS        string   `json:"os"`
	Target    string   `json:"mdm_target"`
	Directory string   `json:"directory"`
	Files     []string `json:"files"`
	Upload    []string `json:"upload"`
}

// mdmBundleSummary is the -o json report. It never carries file contents.
type mdmBundleSummary struct {
	AccessPointID string              `json:"access_point_id"`
	AccessPointBy string              `json:"access_point_source"`
	BaseURL       string              `json:"base_url"`
	ContextName   string              `json:"context_name"`
	OutDir        string              `json:"out_dir"`
	Clients       []string            `json:"clients"`
	Profiles      []mdmClientProfile  `json:"profiles"`
	OSes          []mdmBundleOSResult `json:"oses"`
	Notes         []string            `json:"notes"`
}

func mdmBundleCmd() *cobra.Command {
	var opts mdmBundleOpts
	cmd := &cobra.Command{
		Use:   "bundle",
		Short: "Write every file an MDM administrator uploads, checked against the access point",
		Long: `Writes one directory with the payloads for macOS (.mobileconfig and install
script), Windows (Intune OMA-URI JSON and PowerShell remediation and detection)
and Linux (managed files and install script), plus README.txt with the upload
steps, the line that installs the AIPlex CLI (the token helper the harnesses
call) and the command to verify one laptop.

The access point comes from --access-point, or is the only access point the
current context can see. With neither, the command fails and lists the access
points you can see. It never assumes an access point. The access point must
exist and admit you; each harness is checked against it, and one it cannot
serve is left out (or, when named in --clients, fails the command).

No token, API key or client secret is written. Harnesses get their credential
on the laptop from 'aiplex auth print-token' after the developer signs in.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runMDMBundle(cmd, opts)
		},
	}
	f := cmd.Flags()
	f.StringVar(&opts.accessPoint, "access-point", "", "Access point ID (default: the only access point the current context can see)")
	f.StringVar(&opts.outDir, "out", "", "Directory to write (default ./aiplex-mdm-<access point>); must be empty or absent")
	f.StringVar(&opts.baseURL, "base-url", "", "Public HTTPS URL laptops use (default: the current context's API URL)")
	f.StringVar(&opts.contextName, "context-name", "enterprise", "CLI context name written to laptops")
	f.StringVar(&opts.org, "organization", "AIPlex Enterprise", "Organization name placed in MDM profiles")
	f.StringSliceVar(&opts.clients, "clients", nil, "Harnesses to include (default: claude-code,codex,gemini-cli,antigravity, keeping those the access point serves)")
	f.StringSliceVar(&opts.oses, "os", mdmBundleOSes, "Operating systems to render: macos, windows, linux")
	f.StringVar(&opts.macosTarget, "macos-target", mdm.TargetJamf, "macOS MDM: jamf, kandji, intune, fleet or files")
	f.StringVar(&opts.windowsTarget, "windows-target", mdm.TargetIntune, "Windows MDM: intune, fleet or files")
	f.StringVar(&opts.linuxTarget, "linux-target", mdm.TargetFiles, "Linux MDM: files, fleet or intune")
	f.BoolVar(&opts.tokenProxy, "token-proxy", true, "Include the loopback token-proxy service for Gemini CLI and Antigravity")
	return cmd
}

// mdmAPI returns a client for the selected context. Listing or checking access
// points needs a real API: without a context there is nothing to ask.
func mdmAPI() (*aiplex.Client, target, error) {
	t := resolveTarget()
	if t.URLSource == "default" {
		return nil, t, usageError("no context is selected, so the access points cannot be listed or checked",
			"Select one with aiplex config use-context <name> (or pass --url), then sign in with aiplex login.")
	}
	return clientForTarget(t), t, nil
}

// resolveMDMAccessPoint returns the --access-point value, or the only access
// point the current context can see. Anything else is an error that lists the
// visible access points.
func resolveMDMAccessPoint(cmd *cobra.Command, flag string) (string, error) {
	if ap := strings.TrimSpace(flag); ap != "" {
		return ap, nil
	}
	api, t, err := mdmAPI()
	if err != nil {
		return "", usageError("no access point given: pass --access-point <id>", "Select a context so the CLI can list the access points you can see.")
	}
	ap, err := pickMDMAccessPoint(cmd.Context(), api)
	if err != nil {
		return "", err
	}
	_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Using access point %s, the only one visible from %s.\n", ap, t.URLSource)
	return ap, nil
}

func pickMDMAccessPoint(ctx context.Context, api *aiplex.Client) (string, error) {
	views, more, err := visibleMDMAccessPoints(ctx, api)
	if err != nil {
		return "", err
	}
	if len(views) == 1 && !more {
		return views[0].ID, nil
	}
	if len(views) == 0 {
		return "", newCLIError(exitNotFound, "no access point given, and no access point admits you",
			"Ask an administrator to add you to one, or check your identity with aiplex whoami --server.")
	}
	return "", usageError("no access point given. Access points visible to you: "+describeMDMAccessPoints(views, more),
		"Pass --access-point <id>.")
}

func visibleMDMAccessPoints(ctx context.Context, api *aiplex.Client) ([]aiplex.AccessPointCallerView, bool, error) {
	page, err := api.ListVisibleAccessPointsPage(ctx, aiplex.ResourcePageOptions{Limit: mdmVisibleLimit})
	if err != nil {
		return nil, false, fmt.Errorf("list access points: %w", err)
	}
	for _, v := range page.Records {
		if !safeCandidate(v.ID) {
			return nil, false, fmt.Errorf("invalid access point ID in the API response")
		}
	}
	return page.Records, page.NextCursor != "", nil
}

func describeMDMAccessPoints(views []aiplex.AccessPointCallerView, more bool) string {
	if len(views) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(views))
	for _, v := range views {
		if name := strings.TrimSpace(v.DisplayName); name != "" && name != v.ID {
			parts = append(parts, fmt.Sprintf("%s (%s)", v.ID, name))
		} else {
			parts = append(parts, v.ID)
		}
	}
	s := strings.Join(parts, ", ")
	if more {
		s += fmt.Sprintf(" and more (first %d shown; see aiplex access-points list)", mdmVisibleLimit)
	}
	return s
}

// checkMDMAccessPoint fails when the access point does not exist or does not
// admit the caller, naming the ones that do.
func checkMDMAccessPoint(ctx context.Context, api *aiplex.Client, id string) (*aiplex.AccessPointCallerView, error) {
	view, err := api.GetVisibleAccessPoint(ctx, id)
	if err == nil {
		return view, nil
	}
	var apiErr *aiplex.Error
	if errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusNotFound || apiErr.StatusCode == http.StatusForbidden) {
		visible := "none"
		if views, more, lerr := visibleMDMAccessPoints(ctx, api); lerr == nil {
			visible = describeMDMAccessPoints(views, more)
		}
		return nil, newCLIError(exitNotFound, fmt.Sprintf("access point %q does not exist or does not admit you. Access points visible to you: %s", id, visible),
			"Pass one of those with --access-point, or create it with aiplex access-points create.")
	}
	return nil, fmt.Errorf("check access point %s: %w", id, err)
}

// mdmBrowserClients are browser policies, not access-point clients.
var mdmBrowserClients = []string{mdm.ClientChromeEnterprise, mdm.ClientEdgeEnterprise}

// mdmClientProfiles asks the access point how it serves each harness. A refusal
// that says the client is unknown or not served marks it not_served; any other
// failure (sign-in, outage) stops the command.
func mdmClientProfiles(ctx context.Context, api *aiplex.Client, ap string, clients []string) ([]mdmClientProfile, error) {
	out := make([]mdmClientProfile, 0, len(clients))
	for _, client := range clients {
		if slices.Contains(mdmBrowserClients, client) {
			out = append(out, mdmClientProfile{Client: client, Status: "browser_policy", Reason: "browser policy; not checked against the access point"})
			continue
		}
		conn, err := api.ConnectAccessPoint(ctx, ap, client)
		var apiErr *aiplex.Error
		switch {
		case err == nil:
			p := mdmClientProfile{Client: client, Status: "ready", Models: len(conn.Models)}
			for wire := range conn.BaseURLs {
				p.Wires = append(p.Wires, wire)
			}
			for _, e := range conn.Endpoints {
				if e.Protocol != "" && !slices.Contains(p.Wires, e.Protocol) {
					p.Wires = append(p.Wires, e.Protocol)
				}
			}
			slices.Sort(p.Wires)
			out = append(out, p)
		case errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusUnprocessableEntity || (apiErr.StatusCode == http.StatusNotFound && apiErr.Code == "UNKNOWN_CLIENT")):
			out = append(out, mdmClientProfile{Client: client, Status: "not_served", Reason: apiErr.Message})
		default:
			return nil, fmt.Errorf("check %s against access point %s: %w", client, ap, err)
		}
	}
	return out, nil
}

func mdmBundleTarget(opts mdmBundleOpts, osName string) string {
	switch osName {
	case mdm.OSMacOS:
		return opts.macosTarget
	case mdm.OSWindows:
		return opts.windowsTarget
	default:
		return opts.linuxTarget
	}
}

func runMDMBundle(cmd *cobra.Command, opts mdmBundleOpts) error {
	oses, err := mdmBundleOSList(opts.oses)
	if err != nil {
		return err
	}
	api, t, err := mdmAPI()
	if err != nil {
		return err
	}
	ctx := cmd.Context()
	source := "--access-point"
	ap := strings.TrimSpace(opts.accessPoint)
	if ap == "" {
		if ap, err = pickMDMAccessPoint(ctx, api); err != nil {
			return err
		}
		source = "the only access point visible from " + t.URLSource
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Using access point %s, the only one visible from %s.\n", ap, t.URLSource)
	}
	view, err := checkMDMAccessPoint(ctx, api, ap)
	if err != nil {
		return err
	}

	clients, notes, profiles, err := selectMDMBundleClients(ctx, api, ap, opts.clients)
	if err != nil {
		return err
	}

	baseURL := strings.TrimRight(strings.TrimSpace(opts.baseURL), "/")
	if baseURL == "" {
		baseURL = strings.TrimRight(t.URL, "/")
	}
	outDir := opts.outDir
	if outDir == "" {
		outDir = "aiplex-mdm-" + ap
	}
	if err := requireEmptyDir(outDir); err != nil {
		return err
	}

	rendered, err := renderMDMBundles(opts, oses, ap, baseURL, clients, t.Token)
	if err != nil {
		return err
	}

	summary := mdmBundleSummary{
		AccessPointID: ap, AccessPointBy: source, BaseURL: baseURL, ContextName: opts.contextName,
		OutDir: outDir, Clients: clients, Profiles: profiles, Notes: notes,
	}
	for _, osName := range oses {
		b := rendered[osName]
		dir := filepath.Join(outDir, osName)
		if err := writeMDMArtifacts(dir, b.Artifacts); err != nil {
			return err
		}
		res := mdmBundleOSResult{OS: osName, Target: b.MDMTarget, Directory: dir}
		for _, a := range b.Artifacts {
			res.Files = append(res.Files, filepath.ToSlash(filepath.Join(osName, a.Path)))
			if strings.HasPrefix(a.Path, "mdm/") {
				res.Upload = append(res.Upload, filepath.ToSlash(filepath.Join(osName, a.Path)))
			}
		}
		summary.OSes = append(summary.OSes, res)
	}
	displayName := ap
	if view != nil && strings.TrimSpace(view.DisplayName) != "" {
		displayName = view.DisplayName
	}
	readme := mdmBundleReadme(summary, displayName, rendered)
	if err := checkMDMArtifactsHoldNoSecrets([]mdm.Artifact{{Path: "README.txt", Content: readme}}, t.Token); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(outDir, "README.txt"), []byte(readme), 0o644); err != nil {
		return err
	}
	if printStructured(cmd, summary) {
		return nil
	}
	printMDMBundleSummary(cmd, summary)
	return nil
}

// selectMDMBundleClients keeps the harnesses the access point can serve. A
// harness named with --clients that it cannot serve stops the bundle; a default
// harness it cannot serve is left out with a note.
func selectMDMBundleClients(ctx context.Context, api *aiplex.Client, ap string, named []string) (clients, notes []string, profiles []mdmClientProfile, err error) {
	explicit := len(named) > 0
	candidates := named
	if !explicit {
		candidates = mdmBundleDefaultClients
	}
	profiles, err = mdmClientProfiles(ctx, api, ap, candidates)
	if err != nil {
		return nil, nil, nil, err
	}
	for _, p := range profiles {
		if p.Status == "not_served" {
			if explicit {
				return nil, nil, nil, usageError(fmt.Sprintf("access point %s cannot serve %s: %s", ap, p.Client, p.Reason),
					"Remove it from --clients, or add a model of the protocol it speaks to the access point.")
			}
			notes = append(notes, fmt.Sprintf("Left out %s: %s", p.Client, p.Reason))
			continue
		}
		clients = append(clients, p.Client)
	}
	if len(clients) == 0 {
		return nil, nil, nil, usageError(fmt.Sprintf("access point %s serves none of %s", ap, strings.Join(candidates, ", ")),
			"Add a model to the access point, or name other harnesses with --clients.")
	}
	return clients, notes, profiles, nil
}

// renderMDMBundles renders the payloads of every operating system and refuses
// any that holds the caller's token.
func renderMDMBundles(opts mdmBundleOpts, oses []string, ap, baseURL string, clients []string, token string) (map[string]mdm.Bundle, error) {
	rendered := make(map[string]mdm.Bundle, len(oses))
	for _, osName := range oses {
		b, err := mdm.Render(mdm.Request{
			AccessPointID:  ap,
			BaseURL:        baseURL,
			ContextName:    opts.contextName,
			Organization:   opts.org,
			MDMTarget:      mdmBundleTarget(opts, osName),
			OS:             osName,
			Clients:        clients,
			TokenProxyAddr: mdm.DefaultTokenProxyAddr,
			Guardrails: mdm.Guardrails{
				DisableBypassPermissions: true,
				ManagedPermissionsOnly:   true,
				ManagedHooksOnly:         true,
				ManagedMCPServersOnly:    true,
				EnableTelemetry:          true,
				IncludeTokenProxyDaemon:  opts.tokenProxy,
			},
		})
		if err != nil {
			return nil, usageError(fmt.Sprintf("%s: %v", osName, err), "Check --base-url, --context-name and --"+osName+"-target.")
		}
		if err := checkMDMArtifactsHoldNoSecrets(b.Artifacts, token); err != nil {
			return nil, fmt.Errorf("%s: %w", osName, err)
		}
		rendered[osName] = b
	}
	return rendered, nil
}

func mdmBundleOSList(raw []string) ([]string, error) {
	var out []string
	for _, v := range raw {
		v = strings.ToLower(strings.TrimSpace(v))
		if !slices.Contains(mdmBundleOSes, v) {
			return nil, usageError(fmt.Sprintf("unsupported --os %q", v), "Use macos, windows and/or linux.")
		}
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	if len(out) == 0 {
		return nil, usageError("--os needs at least one operating system", "Use macos, windows and/or linux.")
	}
	return out, nil
}

// requireEmptyDir refuses to mix a new bundle with files from an older one: an
// MDM administrator uploads the whole directory.
func requireEmptyDir(dir string) error {
	entries, err := os.ReadDir(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return os.MkdirAll(dir, 0o755)
	case err != nil:
		return fmt.Errorf("read %s: %w", dir, err)
	case len(entries) > 0:
		return usageError(fmt.Sprintf("%s is not empty", dir), "Pass --out with a new directory, or remove the old bundle first.")
	}
	return nil
}

// jwtLike matches a compact JWS, the shape of AIPlex and most IdP tokens.
var jwtLike = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`)

// checkMDMArtifactsHoldNoSecrets is a last check before files leave the CLI:
// the caller's own token, or anything shaped like a signed token, must never
// reach an MDM payload. The error names the file, never the value.
func checkMDMArtifactsHoldNoSecrets(artifacts []mdm.Artifact, callerToken string) error {
	callerToken = strings.TrimSpace(callerToken)
	for _, a := range artifacts {
		if (len(callerToken) >= 8 && strings.Contains(a.Content, callerToken)) || jwtLike.MatchString(a.Content) {
			return fmt.Errorf("refusing to write %s: it contains a credential value; nothing was written for this operating system", a.Path)
		}
	}
	return nil
}

func mdmInstallLine() string {
	v := strings.TrimSpace(version)
	pin := ""
	if v != "" && v != "dev" {
		if !strings.HasPrefix(v, "v") {
			v = "v" + v
		}
		pin = " --version " + v
	}
	return "curl -fsSL https://raw.githubusercontent.com/vamsiramakrishnan/aiplex/main/install.sh | sudo bash -s --" + pin + " --prefix /opt/aiplex"
}

func mdmBundleReadme(s mdmBundleSummary, displayName string, rendered map[string]mdm.Bundle) string {
	var b strings.Builder
	fmt.Fprintf(&b, "AIPlex MDM bundle: access point %s", s.AccessPointID)
	if displayName != s.AccessPointID {
		fmt.Fprintf(&b, " (%s)", displayName)
	}
	fmt.Fprintf(&b, "\n\nAPI URL on laptops: %s\nCLI context on laptops: %s\nAccess point chosen by: %s\n\n", s.BaseURL, s.ContextName, s.AccessPointBy)
	b.WriteString("Harnesses, as the access point reported them when this bundle was made:\n")
	for _, p := range s.Profiles {
		switch p.Status {
		case "ready":
			wires := "no wire listed"
			if len(p.Wires) > 0 {
				wires = "wires " + strings.Join(p.Wires, ", ")
			}
			fmt.Fprintf(&b, "  %-18s included (%s; %d model(s))\n", p.Client, wires, p.Models)
		case "browser_policy":
			fmt.Fprintf(&b, "  %-18s included (%s)\n", p.Client, p.Reason)
		default:
			fmt.Fprintf(&b, "  %-18s left out: %s\n", p.Client, p.Reason)
		}
	}
	b.WriteString(`
No token, API key or client secret is in these files. On each laptop the
harnesses get their credential from 'aiplex --context ` + s.ContextName + ` auth print-token'
after the developer signs in once.

1. Push to a canary group first
   Assign the profiles to a small test group (a few laptops per operating
   system and harness) before the whole fleet. A malformed managed-settings
   file can stop a harness from launching for everyone who receives it. Expand
   only after step 4 passes on the canary laptops.

2. Install the AIPlex CLI (the token helper) before the profiles
   macOS and Linux, as root (review install.sh first, or deliver the signed
   release package through your MDM instead):
     ` + mdmInstallLine() + `
   This installs /opt/aiplex/bin/aiplex, the path the install scripts check.
   Windows: deploy aiplex.exe from the signed release to
     C:\Program Files\AIPlex\bin\aiplex.exe
   Developers also need 'aiplex' on their PATH.

3. Upload
`)
	for _, res := range s.OSes {
		fmt.Fprintf(&b, "   %s (%s):\n", res.OS, res.Target)
		bundle := rendered[res.OS]
		for _, a := range bundle.Artifacts {
			if strings.HasPrefix(a.Path, "mdm/") {
				fmt.Fprintf(&b, "     %s/%s\n       %s\n", res.OS, a.Path, a.Description)
			}
		}
		if len(res.Upload) == 0 {
			fmt.Fprintf(&b, "     copy %s/managed/* to the paths listed in %s/enrollment.json\n", res.OS, res.OS)
		}
		fmt.Fprintf(&b, "     %s/README.md lists the harness-specific activation steps.\n", res.OS)
	}
	b.WriteString(`
4. Verify on one laptop
   As administrator (system files):
     sudo /opt/aiplex/bin/aiplex mdm verify --bundle enrollment.json
     Windows: "C:\Program Files\AIPlex\bin\aiplex.exe" mdm verify --bundle enrollment.json
   As the developer, in their normal shell:
     aiplex mdm verify-user --bundle enrollment.json
     aiplex --context ` + s.ContextName + ` login
     aiplex --context ` + s.ContextName + ` whoami --server
   Use the enrollment.json from that laptop's operating system directory. Then
   start each harness and make one model request; a file check alone does not
   show that the harness uses the access point.

Policy from a URL: the payloads hold the managed files themselves. AIPlex does
not serve managed harness settings at a URL yet, so no harness is pointed at
one.
`)
	if len(s.Notes) > 0 {
		b.WriteString("\nNotes:\n")
		for _, n := range s.Notes {
			fmt.Fprintf(&b, "  - %s\n", n)
		}
	}
	return b.String()
}

func printMDMBundleSummary(cmd *cobra.Command, s mdmBundleSummary) {
	out := cmd.OutOrStdout()
	_, _ = fmt.Fprintf(out, "Wrote the MDM bundle for access point %s to %s\n", s.AccessPointID, s.OutDir)
	_, _ = fmt.Fprintf(out, "Harnesses: %s\n", strings.Join(s.Clients, ", "))
	for _, res := range s.OSes {
		_, _ = fmt.Fprintf(out, "  %s (%s): %d file(s), upload %s\n", res.OS, res.Target, len(res.Files), strings.Join(res.Upload, ", "))
	}
	for _, n := range s.Notes {
		_, _ = fmt.Fprintf(out, "Note: %s\n", n)
	}
	_, _ = fmt.Fprintf(out, "\nNext: read %s, push to a canary group first, then verify one laptop.\n", filepath.Join(s.OutDir, "README.txt"))
}
