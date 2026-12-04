package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/internal/cliconfig"
	"github.com/vamsiramakrishnan/aiplex/pkg/fleet"
	"github.com/vamsiramakrishnan/aiplex/pkg/mdm"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// The local fleet file ties a device's last device receipt to the developer
// receipts sent from it. It sits next to the system CLI configuration, is owned
// by the account that wrote it (root or SYSTEM under MDM), is readable by the
// device's assigned OS user or by one configured group and by nobody else, and
// is written atomically. The presence code in it shows that the authenticated
// developer presented the code the device's last report wrote. It is a bearer
// code: a copy can be presented from elsewhere, so it does not show physical
// presence, device ownership or where a model call came from.
const (
	fleetFileName    = "fleet-device.json"
	fleetFileVersion = "fleet-device-v1"
	maxFleetFileSize = 64 << 10
)

type fleetDeviceFile struct {
	Version      string     `json:"version"`
	DeviceID     string     `json:"device_id"`
	PresenceCode string     `json:"presence_code"`
	ExpiresAt    *time.Time `json:"expires_at,omitempty"`
}

func fleetFilePath() string {
	return filepath.Join(filepath.Dir(cliconfig.EnterpriseConfigPath()), fleetFileName)
}

// writeFleetFile replaces the fleet file with a temporary file in the same
// directory that has its final owner, mode and access list before any content
// is written, so a reader never sees a partial file or a wider one. Only the
// reader can read it afterward. A file that fails the check is removed.
func writeFleetFile(path string, f fleetDeviceFile, reader mdm.FileReader) error {
	raw, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := mdm.WriteReadableFile(path, append(raw, '\n'), reader); err != nil {
		return err
	}
	if err := mdm.CheckReadableFile(path, reader); err != nil {
		_ = os.Remove(path)
		return err
	}
	return nil
}

// presenceReader resolves --presence-user and --presence-group before anything
// is sent, so a misconfigured MDM step records nothing.
func presenceReader(user, group string) (mdm.FileReader, error) {
	switch {
	case user == "" && group == "":
		return mdm.FileReader{}, usageError("name who may read the fleet file: --presence-user <the device's assigned OS user>, or --presence-group <group> on a shared workstation",
			"The file holds the presence code, so it is readable by that one user or group and nobody else.",
			"Nothing was sent.")
	case user != "" && group != "":
		return mdm.FileReader{}, usageError("give --presence-user or --presence-group, not both", "Nothing was sent.")
	}
	r := mdm.FileReader{User: user, Group: group}
	if err := mdm.ValidateFileReader(r); err != nil {
		return mdm.FileReader{}, usageError("the fleet file reader cannot be used: "+err.Error(), "Nothing was sent.")
	}
	return r, nil
}

func addPresenceFlags(cmd *cobra.Command, user, group *string) {
	cmd.Flags().StringVar(user, "presence-user", "", "OS user who may read "+fleetFileName+": the device's assigned user (one of --presence-user and --presence-group is required)")
	cmd.Flags().StringVar(group, "presence-group", "", "OS group that may read "+fleetFileName+", for shared workstations: a group of exactly the users to allow")
}

const presenceMeaning = "The presence code in that file shows that the authenticated developer presented\n" +
	"the code the device's last report wrote. It is a bearer code, so a copy can be\n" +
	"presented elsewhere. It does not show physical presence, device ownership or\n" +
	"where a model call came from."

// readFleetFile reads the file a device report wrote. A missing, unreadable or
// invalid file is a usage-class error that says what to do.
func readFleetFile() (fleetDeviceFile, error) {
	path := fleetFilePath()
	notReported := func(why string) error {
		return usageError("this device has not reported yet: "+why,
			"The fleet file is "+path,
			"An administrator's MDM must run, on the device with the device credential: aiplex fleet report files --bundle <enrollment.json> --token-file <device token>")
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fleetDeviceFile{}, notReported("there is no fleet file")
		}
		if errors.Is(err, fs.ErrPermission) {
			return fleetDeviceFile{}, usageError("this account cannot read the device's fleet file",
				"The fleet file is "+path+"; only the device's assigned user (or the group an administrator configured) can read it.",
				"Run this as the developer the device is assigned to. If that is you, ask an administrator to run the device report with --presence-user for your account.")
		}
		return fleetDeviceFile{}, notReported("the fleet file cannot be read")
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxFleetFileSize+1))
	if err != nil || len(raw) > maxFleetFileSize {
		return fleetDeviceFile{}, notReported("the fleet file cannot be read")
	}
	var out fleetDeviceFile
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil || out.Version != fleetFileVersion || out.DeviceID == "" || out.PresenceCode == "" {
		return fleetDeviceFile{}, notReported("the fleet file is not valid")
	}
	if out.ExpiresAt != nil && out.ExpiresAt.Before(time.Now()) {
		return fleetDeviceFile{}, notReported("the presence code in the fleet file has expired")
	}
	return out, nil
}

func newFleetReceiptID(now time.Time) (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "rcpt-" + strconv.FormatInt(now.Unix(), 10) + "-" + hex.EncodeToString(b[:]), nil
}

// fleetClient returns the client for a report. A device report may carry the
// device credential from --token-file; otherwise the normal target resolution
// applies.
func fleetClient(cmd *cobra.Command, tokenFile string) (*aiplex.Client, error) {
	if tokenFile == "" {
		return newClient(), nil
	}
	tok, err := readIdentityToken(tokenFile, cmd.InOrStdin())
	if err != nil {
		return nil, usageError(err.Error())
	}
	c := newClient()
	c.SetToken(tok)
	return c, nil
}

func fleetLocalOS() string {
	switch runtime.GOOS {
	case "darwin":
		return fleet.OSMacOS
	case "linux":
		return fleet.OSLinux
	case "windows":
		return fleet.OSWindows
	}
	return ""
}

func fleetReportCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "report",
		Short: "Send device receipts: file checks, network probes, sign-in and model turns",
		Long: `A device receipt is one observation sent to AIPlex. The device sends two kinds,
with the device credential, in the system management context:

  aiplex fleet report files --bundle enrollment.json --presence-user alice --token-file /path/to/device-token
  aiplex fleet report network --provider openai --presence-user alice --token-file /path/to/device-token

The first writes fleet-device.json, next to the system CLI configuration, with the
device ID and a presence code, readable only by the device's assigned OS user
(--presence-user) or by one configured group (--presence-group). The developer sends the other kinds from that
device, as themselves, after aiplex login:

  aiplex fleet report sign-in --bundle enrollment.json
  aiplex fleet report inference --request-id <X-Aiplex-Request-Id> --harness claude-code
  aiplex fleet report content-policy --request-id <X-Aiplex-Request-Id>

AIPlex checks sign-in against the developer's verified credential, and inference
and content-policy against its own usage ledger. File and network results are
what the device says about itself.

` + presenceMeaning,
		Example: "  aiplex fleet report files --bundle enrollment.json --presence-user alice --token-file /path/to/device-token\n  aiplex fleet report sign-in --bundle enrollment.json",
	}
	cmd.AddCommand(fleetReportFilesCmd(), fleetReportNetworkCmd(), fleetReportSignInCmd(),
		fleetReportExchangeCmd(fleet.EvidenceInference, "inference", "Report a managed model turn for this device",
			"Reports the request ID of a managed model turn (the X-Aiplex-Request-Id the access point returned). AIPlex checks it against its usage ledger: it must be a completed managed model exchange at the rollout's access point, by you."),
		fleetReportExchangeCmd(fleet.EvidenceContentPolicy, "content-policy", "Report a content-policy rehearsal for this device",
			"Reports the request ID of a rehearsal turn that a request hook denied at the rollout's access point. AIPlex checks it against its usage ledger."))
	return cmd
}

// ---- receipt output ---------------------------------------------------------

// fleetReceiptView is what a report prints: the result without the presence
// code, which goes to the fleet file and not to MDM logs.
func fleetReceiptView(r *fleet.ReceiptResult) fleet.ReceiptResult {
	v := *r
	v.PresenceCode = ""
	return v
}

func fleetPrintReceipt(cmd *cobra.Command, r *fleet.ReceiptResult, extra ...string) {
	out := cmd.OutOrStdout()
	state := "recorded"
	switch {
	case r.Replayed:
		state = "a replay of an earlier receipt, so nothing changed"
	case !r.Applied:
		state = "recorded, but older than the current observation, so it was not applied"
	}
	fmt.Fprintf(out, "Receipt for %s evidence on device %s: %s\n", r.Kind, r.DeviceID, state)
	fmt.Fprintf(out, "  Outcome: %s\n", spDash(r.Outcome))
	if r.Reason != "" {
		fmt.Fprintf(out, "  Reason:  %s\n", r.Reason)
		if text := fleetReasonText(r.Reason); text != "" {
			fmt.Fprintf(out, "           %s\n", text)
		}
	}
	if r.Kind == fleet.EvidenceContentPolicy && r.Outcome == fleet.OutcomeEnforced {
		switch r.Claim {
		case fleet.ClaimRuleMatched:
			fmt.Fprintf(out, "  Claim:   the rollout's named content-policy rule matched (hook %s). The rule, phase and policy revision are shown by: aiplex fleet devices get %s\n", spDash(r.Hook), r.DeviceID)
		case fleet.ClaimHookDenied:
			fmt.Fprintf(out, "  Claim:   %s (hook %s); it does not say which policy, rule or reason\n", fleetHookDeniedText, spDash(r.Hook))
		default:
			// A server that does not return the claim: devices get shows it.
			fmt.Fprintf(out, "  Claim:   %s. Whether the rollout's named rule matched is shown by: aiplex fleet devices get %s\n", fleetHookDeniedText, r.DeviceID)
		}
	}
	for _, l := range extra {
		fmt.Fprintln(out, "  "+l)
	}
}

// fleetNotEnrolled explains a device receipt from a principal that is not
// enrolled, naming the command an administrator runs.
func fleetNotEnrolled(apiErr *aiplex.Error, osName string) *cliError {
	principal, _ := apiErr.Details["principal_id"].(string)
	if osName == "" {
		osName = "<os>"
	}
	hints := []string{
		"Ask an administrator to enroll this device: aiplex fleet devices enroll --agent <agent> --binding <binding> --ring <ring> --os " + osName,
		"The device must report with the credential of the agent identity binding it is enrolled with.",
	}
	if principal != "" {
		hints = append(hints, "This credential's principal is "+principal+".")
	}
	return &cliError{
		msg:   "this device is not enrolled",
		code:  exitAuth,
		err:   apiErr,
		hints: append(hints, "Nothing was recorded."),
	}
}

// sendDeviceReceipt posts a device receipt, writes the fleet file from the
// result and prints the outcome. The presence code is never printed.
func sendDeviceReceipt(cmd *cobra.Command, c *aiplex.Client, r fleet.Receipt, osName string, reader mdm.FileReader) error {
	res, err := c.SubmitFleetReceipt(cmd.Context(), r)
	if err != nil {
		var apiErr *aiplex.Error
		if errors.As(err, &apiErr) && apiErr.Code == "FLEET_DEVICE_NOT_ENROLLED" {
			ce := fleetNotEnrolled(apiErr, osName)
			ce.msg += " (" + apiErr.Code + ")"
			return ce
		}
		return fmt.Errorf("send %s receipt: %w", r.Kind, err)
	}
	path := fleetFilePath()
	var extra []string
	var writeErr error
	switch {
	case res.PresenceCode == "":
		extra = append(extra, "The server issued no presence code, so the fleet file was not changed.")
	default:
		writeErr = writeFleetFile(path, fleetDeviceFile{Version: fleetFileVersion, DeviceID: res.DeviceID, PresenceCode: res.PresenceCode, ExpiresAt: res.PresenceExpiresAt}, reader)
		if writeErr == nil {
			extra = append(extra, "Fleet file written: "+path)
		}
	}
	if !spStructured(cmd, fleetReceiptView(res)) {
		fleetPrintReceipt(cmd, res, extra...)
	}
	if writeErr != nil {
		return newCLIError(exitError, "The receipt was recorded, but the fleet file could not be written: "+path,
			"Developers cannot report sign-in or model turns from this device until it exists.",
			"Fix the cause (for example the directory's permissions or an unknown reader), then run the device report again. The cause: "+fleetPathErrorText(writeErr))
	}
	return nil
}

// fleetPathErrorText describes a file error without anything but the OS error.
func fleetPathErrorText(err error) string {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Op + ": " + pe.Err.Error()
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		return le.Op + ": " + le.Err.Error()
	}
	var errno syscall.Errno
	if errors.Is(err, mdm.ErrFileReader) || errors.Is(err, mdm.ErrFileAccess) || errors.As(err, &errno) {
		return err.Error()
	}
	return "write failed"
}

// ---- report files -----------------------------------------------------------

// fleetFilesReason maps a check failure to a bounded reason code. Error text
// is never sent.
func fleetFilesReason(err error) string {
	switch {
	case errors.Is(err, mdm.ErrWrongOS):
		return fleet.ReasonOSMismatch
	case errors.Is(err, mdm.ErrUntrustedPath):
		return fleet.ReasonUntrustedPath
	case errors.Is(err, mdm.ErrRetiredDestination):
		return fleet.ReasonBundleInvalid
	}
	return fleet.ReasonCheckFailed
}

func fleetReportFilesCmd() *cobra.Command {
	var bundle, previous, tokenFile, presenceUser, presenceGroup string
	cmd := &cobra.Command{
		Use:   "files --bundle FILE|-",
		Short: "Report whether this device's system files match the approved bundle",
		Long: `Runs the check 'aiplex mdm verify' runs, without changing any managed file, and
sends the digest and the per-path actions to AIPlex as a device receipt. If the
check itself fails, the receipt carries a bounded reason code (OS_MISMATCH,
UNTRUSTED_PATH, BUNDLE_INVALID or CHECK_FAILED), never the error text.

Run it in the device's system management context with the device credential.
It then writes ` + fleetFileName + ` next to the system CLI configuration with the
device ID and a presence code; the code is not printed. The file is owned by the
account that runs the command and readable only by the device's assigned OS user
(--presence-user) or, on a shared workstation, by one configured group
(--presence-group). One of the two is required, and a reader that does not exist
is refused before anything is sent. Every device report replaces the file, so a
re-enrolled device's new code overwrites the old one.

` + presenceMeaning + `

The token comes from --token-file (or - for stdin); it is never a flag value.`,
		Example: "  aiplex fleet report files --bundle enrollment.json --presence-user alice --token-file /path/to/device-token\n  aiplex fleet report files --bundle enrollment.json --previous previous.json --presence-group dev-workstation --token-file /path/to/device-token",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if bundle == "" || (bundle == "-" && (previous == "-" || tokenFile == "-")) {
				return usageError("give --bundle a file or stdin; only one of the bundle and the token can use stdin")
			}
			if previous == "-" && tokenFile == "-" {
				return usageError("only one of --previous and --token-file can use stdin")
			}
			reader, err := presenceReader(presenceUser, presenceGroup)
			if err != nil {
				return err
			}
			c, err := fleetClient(cmd, tokenFile)
			if err != nil {
				return err
			}
			desired, baseline, err := readEnrollment(cmd, bundle)
			var report fleet.FilesReport
			osName := fleetLocalOS()
			switch {
			case err != nil && isFleetReadFailure(err):
				return err
			case err != nil:
				report = fleet.FilesReport{Stage: fleet.StageVerify, Decisions: []fleet.FileDecision{}, Reason: fleet.ReasonBundleInvalid}
			default:
				osName = desired.OS
				if previous != "" {
					if baseline != nil {
						return usageError("the transition already includes its approved previous enrollment")
					}
					v, prior, perr := readEnrollment(cmd, previous)
					if perr != nil {
						return perr
					}
					if prior != nil {
						return usageError("--previous needs one enrollment, not a transition")
					}
					baseline = &v
				}
				report = fleetFilesReport(cmd.Context(), desired, baseline)
			}
			now := time.Now().UTC()
			id, err := newFleetReceiptID(now)
			if err != nil {
				return fmt.Errorf("create receipt ID: %w", err)
			}
			return sendDeviceReceipt(cmd, c, fleet.Receipt{ReceiptID: id, Kind: fleet.EvidenceFiles, ObservedAt: now, Files: &report}, osName, reader)
		},
	}
	cmd.Flags().StringVar(&bundle, "bundle", "", "Enrollment JSON from mdm export, or - for stdin")
	cmd.Flags().StringVar(&previous, "previous", "", "Previously approved enrollment JSON, when the bundle is not a transition")
	cmd.Flags().StringVar(&tokenFile, "token-file", "", "File containing the device token, or - for stdin (default: the normal credentials)")
	addPresenceFlags(cmd, &presenceUser, &presenceGroup)
	_ = cmd.MarkFlagRequired("bundle")
	return cmd
}

// isFleetReadFailure reports whether a bundle could not be read at all (as
// opposed to read and found invalid). Nothing can be reported about it.
func isFleetReadFailure(err error) bool {
	var pe *os.PathError
	return errors.As(err, &pe)
}

// fleetFilesReport runs the verify check and builds the report. It never
// applies anything.
func fleetFilesReport(ctx context.Context, desired mdm.Enrollment, previous *mdm.Enrollment) fleet.FilesReport {
	report := fleet.FilesReport{Stage: fleet.StageVerify, Digest: mdm.Digest(desired), Decisions: []fleet.FileDecision{}}
	if previous != nil {
		report.PreviousDigest = mdm.Digest(*previous)
	}
	if err := desired.CheckWorkstationOS(); err != nil {
		report.Reason = fleetFilesReason(err)
		return report
	}
	plan, err := mdm.Reconcile(ctx, desired, previous, false)
	if err != nil {
		report.Reason = fleetFilesReason(err)
		return report
	}
	for _, f := range plan.Files {
		report.Decisions = append(report.Decisions, fleet.FileDecision{Path: f.Path, Action: f.Action})
	}
	return report
}

// ---- report network ---------------------------------------------------------

var fleetProviderHosts = map[string]string{
	fleet.ProviderOpenAI:    "api.openai.com:443",
	fleet.ProviderAnthropic: "api.anthropic.com:443",
	fleet.ProviderGoogle:    "generativelanguage.googleapis.com:443",
}

// fleetProbeTimeout bounds the dial and the handshake together.
const fleetProbeTimeout = 5 * time.Second

// fleetProbe tries a direct TLS connection to a provider's public API host and
// returns the outcome and a reason code. Tests replace it.
var fleetProbe = probeProviderEgress

// probeProviderEgress dials the host directly, so the HTTP proxy environment
// does not apply, and completes a TLS handshake against the system roots. A
// completed handshake is reachable; a DNS, dial or handshake failure is
// blocked; a failure before dialing is failed with PROBE_FAILED. A connection
// through a TLS-inspecting proxy that the device trusts also completes.
func probeProviderEgress(ctx context.Context, provider string) (string, string) {
	addr, ok := fleetProviderHosts[provider]
	if !ok {
		return fleet.NetworkFailed, fleet.ReasonProbeFailed
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fleet.NetworkFailed, fleet.ReasonProbeFailed
	}
	ctx, cancel := context.WithTimeout(ctx, fleetProbeTimeout)
	defer cancel()
	dialer := &net.Dialer{Timeout: fleetProbeTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return fleet.NetworkBlocked, ""
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	tc := tls.Client(conn, &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12})
	if err := tc.HandshakeContext(ctx); err != nil {
		return fleet.NetworkBlocked, ""
	}
	return fleet.NetworkReachable, ""
}

func fleetReportNetworkCmd() *cobra.Command {
	var provider, tokenFile, presenceUser, presenceGroup string
	cmd := &cobra.Command{
		Use:   "network --provider openai|anthropic|google",
		Short: "Report whether this device can reach a model provider directly",
		Long: `Tries a direct TLS connection to the provider's public API host
(api.openai.com, api.anthropic.com or generativelanguage.googleapis.com on port
443), without the HTTP proxy settings, and reports one of:

  blocked    the connection did not complete
  reachable  the connection completed
  failed     the probe could not run (reason PROBE_FAILED)

A completed connection through a TLS-inspecting proxy that the device trusts is
reported as reachable: the probe cannot see where the proxy sends the traffic.
Run it in the device's system management context with the device credential.
Like the files report it rewrites ` + fleetFileName + `, so it takes the same
--presence-user or --presence-group, and one of them is required.

` + presenceMeaning,
		Example: "  aiplex fleet report network --provider openai --presence-user alice --token-file /path/to/device-token",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if _, ok := fleetProviderHosts[provider]; !ok {
				return usageError(fmt.Sprintf("--provider %q is not one of openai, anthropic or google", provider))
			}
			reader, err := presenceReader(presenceUser, presenceGroup)
			if err != nil {
				return err
			}
			c, err := fleetClient(cmd, tokenFile)
			if err != nil {
				return err
			}
			outcome, reason := fleetProbe(cmd.Context(), provider)
			now := time.Now().UTC()
			id, err := newFleetReceiptID(now)
			if err != nil {
				return fmt.Errorf("create receipt ID: %w", err)
			}
			return sendDeviceReceipt(cmd, c, fleet.Receipt{ReceiptID: id, Kind: fleet.EvidenceNetwork, ObservedAt: now,
				Network: &fleet.NetworkReport{Provider: provider, Outcome: outcome, Reason: reason}}, fleetLocalOS(), reader)
		},
	}
	cmd.Flags().StringVar(&provider, "provider", "", "Provider to probe: openai, anthropic or google")
	cmd.Flags().StringVar(&tokenFile, "token-file", "", "File containing the device token, or - for stdin (default: the normal credentials)")
	addPresenceFlags(cmd, &presenceUser, &presenceGroup)
	_ = cmd.MarkFlagRequired("provider")
	return cmd
}

// ---- developer reports -------------------------------------------------------

// sendDeveloperReceipt posts a receipt made as the developer and prints it.
func sendDeveloperReceipt(cmd *cobra.Command, c *aiplex.Client, r fleet.Receipt, extra ...string) error {
	res, err := c.SubmitFleetReceipt(cmd.Context(), r)
	if err != nil {
		return fmt.Errorf("send %s receipt: %w", r.Kind, err)
	}
	if !spStructured(cmd, fleetReceiptView(res)) {
		fleetPrintReceipt(cmd, res, extra...)
	}
	return nil
}

func fleetReportSignInCmd() *cobra.Command {
	var bundle string
	cmd := &cobra.Command{
		Use:   "sign-in --bundle FILE|-",
		Short: "Report this developer's sign-in on this device",
		Long: `Runs the check 'aiplex mdm verify-user' runs and reports its results: whether the
device's named enterprise context and the developer's active context match the
bundle, and where the effective URL came from (context, --url, AIPLEX_URL or
default), without the context's name. AIPlex checks the report against your
verified credential. Run it as yourself after aiplex login, on a device whose
device receipt has been sent.`,
		Example: "  aiplex fleet report sign-in --bundle enrollment.json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if bundle == "" {
				return usageError("--bundle is required")
			}
			file, err := readFleetFile()
			if err != nil {
				return err
			}
			spec, _, err := readEnrollment(cmd, bundle)
			if err != nil {
				return err
			}
			check, err := checkUserContext(spec)
			if err != nil {
				return err
			}
			source := check.Source
			if strings.HasPrefix(source, "context ") {
				source = fleet.URLSourceContext
			}
			now := time.Now().UTC()
			id, err := newFleetReceiptID(now)
			if err != nil {
				return fmt.Errorf("create receipt ID: %w", err)
			}
			return sendDeveloperReceipt(cmd, newClient(), fleet.Receipt{
				ReceiptID: id, Kind: fleet.EvidenceSignIn, ObservedAt: now, DeviceID: file.DeviceID, PresenceCode: file.PresenceCode,
				SignIn: &fleet.SignInReport{NamedContextMatches: check.Named, ActiveContextMatches: check.Active, URLSource: source},
			})
		},
	}
	cmd.Flags().StringVar(&bundle, "bundle", "", "Enrollment JSON from mdm export, or - for stdin")
	_ = cmd.MarkFlagRequired("bundle")
	return cmd
}

// How long a developer report waits for the request to show in the usage
// ledger, and how often it looks. Tests shorten them.
var (
	fleetExplainInterval = 500 * time.Millisecond
	fleetExplainTimeout  = 10 * time.Second
)

// waitForExchange polls the request's explanation until any exchange is
// visible or the timeout passes. A request that is not there yet answers 404 or
// an empty list; any other failure ends the wait with that error.
func waitForExchange(ctx context.Context, c *aiplex.Client, requestID string) (bool, error) {
	deadline := time.Now().Add(fleetExplainTimeout)
	for {
		exp, err := c.ExplainRequest(ctx, requestID)
		switch {
		case err == nil && exp != nil && len(exp.Exchanges) > 0:
			return true, nil
		case err != nil && !spIsNotFound(err):
			return false, err
		}
		if !time.Now().Add(fleetExplainInterval).Before(deadline) {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(fleetExplainInterval):
		}
	}
}

func fleetReportExchangeCmd(kind fleet.EvidenceKind, name, short, long string) *cobra.Command {
	var requestID, harness string
	cmd := &cobra.Command{
		Use:   name + " --request-id ID",
		Short: short,
		Long: long + `

First waits up to ten seconds for the request to appear in 'aiplex requests explain'
for you, then sends the receipt either way: the server records a request it cannot
find yet as pending, and running the command again later is fine. --harness names
what sent the request (claude-code, codex, gemini-cli, antigravity, branchyard or
other); it is a label, and AIPlex verifies the exchange, not the program.`,
		Example: "  aiplex fleet report " + name + " --request-id req-0123456789abcdef --harness claude-code",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if requestID == "" {
				return usageError("--request-id is required", "It is the X-Aiplex-Request-Id header the access point returned.")
			}
			file, err := readFleetFile()
			if err != nil {
				return err
			}
			c := newClient()
			seen, err := waitForExchange(cmd.Context(), c, requestID)
			if err != nil {
				return fmt.Errorf("look up request: %w", err)
			}
			if !seen {
				fmt.Fprintf(cmd.ErrOrStderr(), "The request is not visible in the usage ledger yet; the ledger write may be delayed. Sending the receipt anyway: if AIPlex cannot find it, it is recorded as pending, and you can run this command again later.\n")
			}
			now := time.Now().UTC()
			id, err := newFleetReceiptID(now)
			if err != nil {
				return fmt.Errorf("create receipt ID: %w", err)
			}
			r := fleet.Receipt{ReceiptID: id, Kind: kind, ObservedAt: now, DeviceID: file.DeviceID, PresenceCode: file.PresenceCode}
			ex := &fleet.ExchangeReport{RequestID: requestID, Harness: harness}
			if kind == fleet.EvidenceInference {
				r.Inference = ex
			} else {
				r.ContentPolicy = ex
			}
			return sendDeveloperReceipt(cmd, c, r)
		},
	}
	cmd.Flags().StringVar(&requestID, "request-id", "", "The X-Aiplex-Request-Id the access point returned")
	cmd.Flags().StringVar(&harness, "harness", "", "What sent the request: claude-code, codex, gemini-cli, antigravity, branchyard or other")
	_ = cmd.MarkFlagRequired("request-id")
	return cmd
}
