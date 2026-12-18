package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/fleet"
	"github.com/vamsiramakrishnan/aiplex/pkg/mdm"
)

const testPresenceCode = "fpc_SECRETCODE0123456789"

// testPresenceUser is the account the tests name as the device's assigned user:
// the current user, or on Linux as root an unused numeric ID (the reader cannot
// be root).
func testPresenceUser(t *testing.T) string {
	t.Helper()
	u, err := user.Current()
	if err != nil {
		t.Skip("no current user: " + err.Error())
	}
	if u.Uid == "0" {
		if runtime.GOOS == "linux" {
			return "61001"
		}
		t.Skip("running as root; the reader of the fleet file cannot be root")
	}
	return u.Username
}

// fleetDeviceEnv points the system CLI configuration, and so the fleet file,
// at a temporary directory and keeps the developer's own profile out of it.
func fleetDeviceEnv(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	t.Setenv("AIPLEX_URL", "")
	t.Setenv("AIPLEX_CONTEXT", "")
	t.Setenv("AIPLEX_TOKEN", "")
	t.Setenv("AIPLEX_ENTERPRISE_CONFIG", filepath.Join(dir, "enterprise.json"))
	return dir
}

// localEnrollment is an enrollment for this host's OS whose one managed path
// does not exist, so verifying it plans an install.
func localEnrollment(content string) (mdm.Enrollment, string) {
	osName, path := mdm.OSLinux, "/etc/aiplex/config.json"
	switch runtime.GOOS {
	case "windows":
		osName, path = mdm.OSWindows, `C:\ProgramData\aiplex\config.json`
	case "darwin":
		osName, path = mdm.OSMacOS, "/Library/Application Support/aiplex/config.json"
	}
	return mdm.Enrollment{Version: "v1", OS: osName, Files: []mdm.ManagedFile{{Path: path, Content: content}}}, path
}

func writeBundle(t *testing.T, dir, name string, e mdm.Enrollment) string {
	t.Helper()
	p := filepath.Join(dir, name)
	raw, _ := json.Marshal(e)
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func receiptServer(t *testing.T, outcome string) *fleetServer {
	exp := time.Now().Add(7 * 24 * time.Hour).UTC()
	return newFleetServer(t, map[string]string{"POST /api/v1/fleet/receipts": mustJSON(t, fleet.ReceiptResult{
		DeviceID: "dev-aaa", Kind: fleet.EvidenceFiles, Applied: true, Outcome: outcome, PresenceCode: testPresenceCode, PresenceExpiresAt: &exp})})
}

func lastReceipt(t *testing.T, srv *fleetServer) (fleet.Receipt, fleetCall) {
	t.Helper()
	calls := srv.callsTo("POST", "/api/v1/fleet/receipts")
	if len(calls) == 0 {
		t.Fatal("no receipt was sent")
	}
	c := calls[len(calls)-1]
	var r fleet.Receipt
	if err := json.Unmarshal([]byte(c.body), &r); err != nil {
		t.Fatal(err)
	}
	return r, c
}

var receiptIDPattern = regexp.MustCompile(`^rcpt-[0-9]+-[0-9a-f]{16}$`)

func TestFleetReportFilesSendsThePlanAndWritesTheFleetFile(t *testing.T) {
	dir := fleetDeviceEnv(t)
	enrollment, path := localEnrollment("{}")
	if _, err := os.Stat(path); err == nil {
		t.Skip("the managed path exists on this machine")
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
	// Compare the receipt to the read-only MDM plan, as the fleet E2E does.
	// A rootless container can expose /etc with a remapped owner. The device
	// must report that refusal without proposing an installation.
	outcome, reason := fleet.OutcomePending, ""
	if _, err := mdm.Reconcile(t.Context(), enrollment, nil, false); err != nil {
		if !errors.Is(err, mdm.ErrUntrustedPath) {
			t.Fatal(err)
		}
		outcome, reason = fleet.OutcomeFailed, fleet.ReasonUntrustedPath
		t.Log("managed directory is untrusted, expecting refusal and no file decisions")
	}
	bundle := writeBundle(t, dir, "bundle.json", enrollment)
	tokenFile := filepath.Join(dir, "device-token")
	if err := os.WriteFile(tokenFile, []byte("device.token.value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := receiptServer(t, outcome)
	before := time.Now().Add(-time.Second)
	out, code := runFleet(t, "", "--url", srv.URL, "fleet", "report", "files", "--presence-user", testPresenceUser(t), "--bundle", bundle, "--token-file", tokenFile)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if strings.Contains(out, testPresenceCode) {
		t.Fatalf("the presence code was printed:\n%s", out)
	}
	for _, want := range []string{"Receipt for files evidence on device dev-aaa: recorded", "Outcome: " + outcome, "Fleet file written: " + filepath.Join(dir, "fleet-device.json")} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q:\n%s", want, out)
		}
	}
	r, call := lastReceipt(t, srv)
	if call.auth != "Bearer device.token.value" {
		t.Fatalf("the device token from --token-file was not used: %q", call.auth)
	}
	if !receiptIDPattern.MatchString(r.ReceiptID) || r.Kind != fleet.EvidenceFiles || r.ObservedAt.Before(before) || r.ObservedAt.After(time.Now().Add(time.Second)) || r.ObservedAt.Location() != time.UTC {
		t.Fatalf("receipt envelope: %+v", r)
	}
	if r.Files == nil || r.Files.Stage != fleet.StageVerify || r.Files.Digest != mdm.Digest(enrollment) || r.Files.Reason != reason || r.Files.PreviousDigest != "" {
		t.Fatalf("files report: %+v", r.Files)
	}
	if reason == fleet.ReasonUntrustedPath {
		if len(r.Files.Decisions) != 0 {
			t.Fatalf("untrusted path produced decisions: %+v", r.Files.Decisions)
		}
	} else if len(r.Files.Decisions) != 1 || r.Files.Decisions[0].Path != path || r.Files.Decisions[0].Action != fleet.FileInstall {
		t.Fatalf("decisions: %+v", r.Files.Decisions)
	}
	if r.PresenceCode != "" || r.DeviceID != "" {
		t.Fatalf("a device receipt carries neither presence code nor device ID: %+v", r)
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("the report changed a managed file")
	}
	file := filepath.Join(dir, "fleet-device.json")
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var f fleetDeviceFile
	if err := json.Unmarshal(raw, &f); err != nil || f.Version != "fleet-device-v1" || f.DeviceID != "dev-aaa" || f.PresenceCode != testPresenceCode || f.ExpiresAt == nil {
		t.Fatalf("fleet file %s: %v", raw, err)
	}
	if err := mdm.CheckReadableFile(file, mdm.FileReader{User: testPresenceUser(t)}); err != nil {
		t.Fatalf("the fleet file is not limited to the reader: %v", err)
	}
	if runtime.GOOS != "windows" {
		// The mode is never the old world-readable 0644: the group bits are
		// the access-list mask (Linux user mode) or absent (macOS).
		if info, err := os.Stat(file); err != nil || info.Mode().Perm()&0o007 != 0 || info.Mode().Perm() == 0o644 {
			t.Fatalf("fleet file mode %v %v", info, err)
		}
	}
	if entries, _ := filepath.Glob(filepath.Join(dir, ".fleet-device-*.tmp")); len(entries) != 0 {
		t.Fatalf("temporary files left behind: %v", entries)
	}
	// -o json is the result without the presence code.
	out, code = runFleet(t, "", "-o", "json", "--url", srv.URL, "fleet", "report", "files", "--presence-user", testPresenceUser(t), "--bundle", bundle, "--token-file", tokenFile)
	if code != 0 || strings.Contains(out, testPresenceCode) || strings.Contains(out, "presence_code") || !strings.Contains(out, `"outcome": "`+outcome+`"`) {
		t.Fatalf("json %d:\n%s", code, out)
	}
}

func TestFleetReportFilesWithPreviousSendsBothDigestsAndRefusesATransitionWithPrevious(t *testing.T) {
	dir := fleetDeviceEnv(t)
	enrollment, _ := localEnrollment("{\"v\":2}")
	previous, _ := localEnrollment("{\"v\":1}")
	bundle := writeBundle(t, dir, "bundle.json", enrollment)
	prev := writeBundle(t, dir, "previous.json", previous)
	srv := receiptServer(t, "pending")
	out, code := runFleet(t, "", "--url", srv.URL, "--token", "admin", "fleet", "report", "files", "--presence-user", testPresenceUser(t), "--bundle", bundle, "--previous", prev)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	r, call := lastReceipt(t, srv)
	if r.Files.Digest != mdm.Digest(enrollment) || r.Files.PreviousDigest != mdm.Digest(previous) || call.auth != "Bearer admin" {
		t.Fatalf("%+v %s", r.Files, call.auth)
	}
	// A transition already names its previous enrollment.
	transition := filepath.Join(dir, "transition.json")
	raw, _ := json.Marshal(map[string]any{"version": "transition-v1", "desired": enrollment, "previous": previous})
	_ = os.WriteFile(transition, raw, 0o600)
	srv2 := receiptServer(t, "pending")
	out, code = runFleet(t, "", "--url", srv2.URL, "fleet", "report", "files", "--presence-user", testPresenceUser(t), "--bundle", transition, "--previous", prev)
	if code != 2 || srv2.sent("POST") {
		t.Fatalf("a transition with --previous: exit %d, calls %v:\n%s", code, srv2.calls, out)
	}
	// A transition alone carries both digests.
	if out, code = runFleet(t, "", "--url", srv2.URL, "fleet", "report", "files", "--presence-user", testPresenceUser(t), "--bundle", transition); code != 0 {
		t.Fatalf("transition %d:\n%s", code, out)
	}
	if r, _ = lastReceipt(t, srv2); r.Files.Digest != mdm.Digest(enrollment) || r.Files.PreviousDigest != mdm.Digest(previous) {
		t.Fatalf("%+v", r.Files)
	}
}

func TestFleetReportFilesMapsFailuresToReasonCodesWithoutErrorText(t *testing.T) {
	dir := fleetDeviceEnv(t)
	other := mdm.OSWindows
	if runtime.GOOS == "windows" {
		other = mdm.OSLinux
	}
	wrongOS := mdm.Enrollment{Version: "v1", OS: other, Files: []mdm.ManagedFile{{Path: "/etc/aiplex/config.json", Content: "{}"}}}
	if other == mdm.OSWindows {
		wrongOS.Files[0].Path = `C:\ProgramData\aiplex\config.json`
	}
	bundle := writeBundle(t, dir, "wrong-os.json", wrongOS)
	srv := receiptServer(t, "failed")
	out, code := runFleet(t, "", "--url", srv.URL, "fleet", "report", "files", "--presence-user", testPresenceUser(t), "--bundle", bundle)
	if code != 0 {
		t.Fatalf("a failed check is still a recorded receipt: %d\n%s", code, out)
	}
	r, call := lastReceipt(t, srv)
	if r.Files.Reason != fleet.ReasonOSMismatch || len(r.Files.Decisions) != 0 || r.Files.Digest != mdm.Digest(wrongOS) {
		t.Fatalf("%+v", r.Files)
	}
	if strings.Contains(call.body, "does not match") || strings.Contains(call.body, "workstation") {
		t.Fatalf("error text reached the body: %s", call.body)
	}
	if !strings.Contains(call.body, `"decisions":[]`) {
		t.Fatalf("decisions must be an empty list: %s", call.body)
	}
	// A bundle that decodes badly is BUNDLE_INVALID, without any text.
	bad := filepath.Join(dir, "bad.json")
	_ = os.WriteFile(bad, []byte(`{"version":"v9","os":"linux","files":[]}`), 0o600)
	srv2 := receiptServer(t, "failed")
	if out, code = runFleet(t, "", "--url", srv2.URL, "fleet", "report", "files", "--presence-user", testPresenceUser(t), "--bundle", bad); code != 0 {
		t.Fatalf("bad bundle %d:\n%s", code, out)
	}
	r, call = lastReceipt(t, srv2)
	if r.Files.Reason != fleet.ReasonBundleInvalid || strings.Contains(call.body, "invalid enrollment") {
		t.Fatalf("%s", call.body)
	}
	// A bundle that cannot be read at all sends nothing.
	srv3 := receiptServer(t, "failed")
	if out, code = runFleet(t, "", "--url", srv3.URL, "fleet", "report", "files", "--presence-user", testPresenceUser(t), "--bundle", filepath.Join(dir, "missing.json")); code == 0 || srv3.sent("POST") {
		t.Fatalf("missing bundle %d:\n%s", code, out)
	}
}

func TestFleetFilesReasonMapping(t *testing.T) {
	cases := map[error]string{
		mdm.ErrWrongOS:            fleet.ReasonOSMismatch,
		mdm.ErrUntrustedPath:      fleet.ReasonUntrustedPath,
		mdm.ErrRetiredDestination: fleet.ReasonBundleInvalid,
		os.ErrPermission:          fleet.ReasonCheckFailed,
	}
	for err, want := range cases {
		if got := fleetFilesReason(err); got != want {
			t.Errorf("%v: %s, want %s", err, got, want)
		}
	}
	e, _ := localEnrollment("{}")
	e.OS = "plan9"
	rep := fleetFilesReport(context.Background(), e, nil)
	if rep.Reason != fleet.ReasonOSMismatch || rep.Stage != fleet.StageVerify || rep.Digest != mdm.Digest(e) {
		t.Fatalf("%+v", rep)
	}
}

func TestFleetReportFilesFleetFileWriteFailureIsExitOneWithoutTheCode(t *testing.T) {
	dir := fleetDeviceEnv(t)
	enrollment, _ := localEnrollment("{}")
	bundle := writeBundle(t, dir, "bundle.json", enrollment)
	// A non-empty directory in the file's place makes the rename fail.
	blocker := filepath.Join(dir, "fleet-device.json")
	if err := os.MkdirAll(filepath.Join(blocker, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	srv := receiptServer(t, "pending")
	out, code := runFleet(t, "", "--url", srv.URL, "fleet", "report", "files", "--presence-user", testPresenceUser(t), "--bundle", bundle)
	if code != 1 || !strings.Contains(out, "The receipt was recorded, but the fleet file could not be written: "+blocker) || strings.Contains(out, testPresenceCode) {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if entries, _ := filepath.Glob(filepath.Join(dir, ".fleet-device-*.tmp")); len(entries) != 0 {
		t.Fatalf("temporary files left behind: %v", entries)
	}
}

func TestFleetReportDeviceNotEnrolledNamesTheEnrollCommand(t *testing.T) {
	dir := fleetDeviceEnv(t)
	enrollment, _ := localEnrollment("{}")
	bundle := writeBundle(t, dir, "bundle.json", enrollment)
	srv := newFleetServer(t, map[string]string{"POST /api/v1/fleet/receipts": `ERR 403 {"code":"FLEET_DEVICE_NOT_ENROLLED","message":"this principal is not enrolled","details":{"principal_id":"spiffe://corp/laptop-1"}}`})
	out, code := runFleet(t, "", "--url", srv.URL, "fleet", "report", "files", "--presence-user", testPresenceUser(t), "--bundle", bundle)
	want := "Ask an administrator to enroll this device: aiplex fleet devices enroll --agent <agent> --binding <binding> --ring <ring> --os " + enrollment.OS
	if code != 3 || !strings.Contains(out, want) || !strings.Contains(out, "(FLEET_DEVICE_NOT_ENROLLED)") {
		t.Fatalf("files %d:\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "fleet-device.json")); err == nil {
		t.Fatal("a refused receipt wrote the fleet file")
	}
	// The network report fills the OS from the local one.
	stub := func(context.Context, string) (string, string) { return fleet.NetworkReachable, "" }
	old := fleetProbe
	fleetProbe = stub
	t.Cleanup(func() { fleetProbe = old })
	out, code = runFleet(t, "", "--url", srv.URL, "fleet", "report", "network", "--presence-user", testPresenceUser(t), "--provider", "openai")
	if code != 3 || !strings.Contains(out, "--agent <agent> --binding <binding> --ring <ring> --os "+fleetLocalOS()) {
		t.Fatalf("network %d:\n%s", code, out)
	}
}

func TestFleetReportNetworkUsesTheProbeAndWritesTheFleetFile(t *testing.T) {
	dir := fleetDeviceEnv(t)
	var asked []string
	old := fleetProbe
	t.Cleanup(func() { fleetProbe = old })
	fleetProbe = func(_ context.Context, provider string) (string, string) {
		asked = append(asked, provider)
		return fleet.NetworkBlocked, ""
	}
	srv := receiptServer(t, "blocked")
	out, code := runFleet(t, "", "--url", srv.URL, "fleet", "report", "network", "--presence-user", testPresenceUser(t), "--provider", "anthropic")
	if code != 0 || strings.Contains(out, testPresenceCode) || !strings.Contains(out, "Outcome: blocked") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	r, _ := lastReceipt(t, srv)
	if len(asked) != 1 || asked[0] != "anthropic" || r.Kind != fleet.EvidenceNetwork || r.Network == nil || *r.Network != (fleet.NetworkReport{Provider: "anthropic", Outcome: "blocked"}) {
		t.Fatalf("%v %+v", asked, r)
	}
	if _, err := os.Stat(filepath.Join(dir, "fleet-device.json")); err != nil {
		t.Fatalf("fleet file: %v", err)
	}
	// A probe that could not run is failed with PROBE_FAILED.
	fleetProbe = func(context.Context, string) (string, string) { return fleet.NetworkFailed, fleet.ReasonProbeFailed }
	if out, code = runFleet(t, "", "--url", srv.URL, "fleet", "report", "network", "--presence-user", testPresenceUser(t), "--provider", "google"); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if r, _ = lastReceipt(t, srv); *r.Network != (fleet.NetworkReport{Provider: "google", Outcome: "failed", Reason: "PROBE_FAILED"}) {
		t.Fatalf("%+v", r.Network)
	}
	// An unknown provider sends nothing.
	n := len(srv.calls)
	if out, code = runFleet(t, "", "--url", srv.URL, "fleet", "report", "network", "--presence-user", testPresenceUser(t), "--provider", "other"); code != 2 || len(srv.calls) != n {
		t.Fatalf("unknown provider %d:\n%s", code, out)
	}
}

func TestFleetProbeReportsAnUnknownProviderAsFailed(t *testing.T) {
	if o, r := probeProviderEgress(context.Background(), "nobody"); o != fleet.NetworkFailed || r != fleet.ReasonProbeFailed {
		t.Fatalf("%s %s", o, r)
	}
}

// writeFleetFileForTest writes the file a device report would have written.
func writeFleetFileForTest(t *testing.T) {
	t.Helper()
	exp := time.Now().Add(time.Hour)
	if err := writeFleetFile(fleetFilePath(), fleetDeviceFile{Version: fleetFileVersion, DeviceID: "dev-aaa", PresenceCode: testPresenceCode, ExpiresAt: &exp}, mdm.FileReader{User: testPresenceUser(t)}); err != nil {
		t.Fatal(err)
	}
}

func devResult(kind fleet.EvidenceKind, outcome string) string {
	raw, _ := json.Marshal(fleet.ReceiptResult{DeviceID: "dev-aaa", Kind: kind, Applied: true, Outcome: outcome})
	return string(raw)
}

func TestFleetReportDeveloperCommandsNeedTheFleetFile(t *testing.T) {
	dir := fleetDeviceEnv(t)
	enrollment, _ := localEnrollment("{}")
	bundle := writeBundle(t, dir, "bundle.json", enrollment)
	srv := newFleetServer(t, map[string]string{})
	for _, args := range [][]string{
		{"sign-in", "--bundle", bundle},
		{"inference", "--request-id", "req-1"},
		{"content-policy", "--request-id", "req-1"},
	} {
		out, code := runFleet(t, "", append([]string{"--url", srv.URL, "fleet", "report"}, args...)...)
		if code != 2 || !strings.Contains(out, "this device has not reported yet") || !strings.Contains(out, "aiplex fleet report files") || len(srv.calls) != 0 {
			t.Fatalf("%v: exit %d, calls %v:\n%s", args, code, srv.calls, out)
		}
	}
	// An invalid file, and an expired code, say the same.
	file := filepath.Join(dir, "fleet-device.json")
	_ = os.WriteFile(file, []byte(`{"version":"other"}`), 0o644)
	if out, code := runFleet(t, "", "--url", srv.URL, "fleet", "report", "inference", "--request-id", "req-1"); code != 2 || !strings.Contains(out, "is not valid") {
		t.Fatalf("invalid file %d:\n%s", code, out)
	}
	past := time.Now().Add(-time.Hour)
	if err := writeFleetFile(file, fleetDeviceFile{Version: fleetFileVersion, DeviceID: "dev-aaa", PresenceCode: testPresenceCode, ExpiresAt: &past}, mdm.FileReader{User: testPresenceUser(t)}); err != nil {
		t.Fatal(err)
	}
	if out, code := runFleet(t, "", "--url", srv.URL, "fleet", "report", "inference", "--request-id", "req-1"); code != 2 || !strings.Contains(out, "has expired") {
		t.Fatalf("expired file %d:\n%s", code, out)
	}
}

func TestFleetReportSignInShadowedContextSendsNamedContextMatchesFalse(t *testing.T) {
	dir := fleetDeviceEnv(t)
	managed := `{"current_context":"corp","contexts":{"corp":{"name":"corp","url":"https://managed.example.com"}}}`
	if err := os.WriteFile(filepath.Join(dir, "enterprise.json"), []byte(managed), 0o600); err != nil {
		t.Fatal(err)
	}
	enrollment, _ := localEnrollment(managed)
	bundle := writeBundle(t, dir, "bundle.json", enrollment)
	writeFleetFileForTest(t)
	// The developer's own profile shadows the managed context by name.
	if err := os.MkdirAll(filepath.Join(dir, ".aiplex"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".aiplex", "config.json"), []byte(strings.ReplaceAll(managed, "managed.example.com", "old.example.com")), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := newFleetServer(t, map[string]string{"POST /api/v1/fleet/receipts": devResult(fleet.EvidenceSignIn, fleet.OutcomeContextMismatch)})
	out, code := runFleet(t, "", "--url", srv.URL, "--token", "admin", "fleet", "report", "sign-in", "--bundle", bundle)
	if code != 0 || !strings.Contains(out, "Outcome: context_mismatch") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	r, call := lastReceipt(t, srv)
	if r.Kind != fleet.EvidenceSignIn || r.DeviceID != "dev-aaa" || r.PresenceCode != testPresenceCode || r.SignIn == nil {
		t.Fatalf("%+v", r)
	}
	if r.SignIn.NamedContextMatches || r.SignIn.ActiveContextMatches || r.SignIn.URLSource != fleet.URLSourceFlag {
		t.Fatalf("sign-in report %+v", r.SignIn)
	}
	if strings.Contains(call.body, "corp") || strings.Contains(call.body, "example.com") {
		t.Fatalf("the context name or URL reached the body: %s", call.body)
	}
	if call.auth != "Bearer admin" {
		t.Fatalf("the developer's normal credentials must be used: %q", call.auth)
	}
	if _, err := os.Stat(filepath.Join(dir, "fleet-device.json")); err != nil {
		t.Fatal(err)
	}
}

func TestFleetReportSignInMapsAContextURLSourceToContext(t *testing.T) {
	dir := fleetDeviceEnv(t)
	srv := newFleetServer(t, map[string]string{"POST /api/v1/fleet/receipts": devResult(fleet.EvidenceSignIn, fleet.OutcomeSignedIn)})
	managed := `{"current_context":"corp","contexts":{"corp":{"name":"corp","url":"` + srv.URL + `"}}}`
	if err := os.WriteFile(filepath.Join(dir, "enterprise.json"), []byte(managed), 0o600); err != nil {
		t.Fatal(err)
	}
	enrollment, _ := localEnrollment(managed)
	bundle := writeBundle(t, dir, "bundle.json", enrollment)
	writeFleetFileForTest(t)
	out, code := runFleet(t, "", "--token", "dev-token", "fleet", "report", "sign-in", "--bundle", bundle)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	r, _ := lastReceipt(t, srv)
	if !r.SignIn.NamedContextMatches || !r.SignIn.ActiveContextMatches || r.SignIn.URLSource != fleet.URLSourceContext {
		t.Fatalf("%+v", r.SignIn)
	}
	// Reading the bundle from stdin works as it does for mdm verify-user.
	raw, _ := json.Marshal(enrollment)
	if out, code = runFleet(t, string(raw), "--token", "dev-token", "fleet", "report", "sign-in", "--bundle", "-"); code != 0 {
		t.Fatalf("stdin %d:\n%s", code, out)
	}
}

func TestFleetReportInferencePollsTheExplanationThenSends(t *testing.T) {
	fleetDeviceEnv(t)
	writeFleetFileForTest(t)
	oldI, oldT := fleetExplainInterval, fleetExplainTimeout
	fleetExplainInterval, fleetExplainTimeout = 5*time.Millisecond, 2*time.Second
	t.Cleanup(func() { fleetExplainInterval, fleetExplainTimeout = oldI, oldT })

	// The explanation is not there for the first calls, then appears.
	srv2 := pollingExplanationServer(t, 3, devResult(fleet.EvidenceInference, fleet.OutcomeVerified))
	out, code := runFleet(t, "", "--url", srv2.URL, "fleet", "report", "inference", "--request-id", "req-1", "--harness", "claude-code")
	if code != 0 || !strings.Contains(out, "Outcome: verified") || strings.Contains(out, "not visible") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if n := len(srv2.callsTo("GET", "/api/v1/usage/requests/req-1/explanation")); n != 4 {
		t.Fatalf("explanation polled %d times, want 4", n)
	}
	r, call := lastReceipt(t, srv2)
	if r.Kind != fleet.EvidenceInference || r.Inference == nil || r.Inference.RequestID != "req-1" || r.Inference.Harness != "claude-code" || r.ContentPolicy != nil ||
		r.DeviceID != "dev-aaa" || r.PresenceCode != testPresenceCode || !receiptIDPattern.MatchString(r.ReceiptID) {
		t.Fatalf("%s", call.body)
	}
	// content-policy sends its own member.
	out, code = runFleet(t, "", "--url", srv2.URL, "fleet", "report", "content-policy", "--request-id", "req-1")
	if r, _ = lastReceipt(t, srv2); code != 0 || r.Kind != fleet.EvidenceContentPolicy || r.ContentPolicy == nil || r.Inference != nil {
		t.Fatalf("content-policy %d: %+v\n%s", code, r, out)
	}
}

func TestFleetReportInferenceSendsAnywayWhenTheExchangeNeverAppears(t *testing.T) {
	fleetDeviceEnv(t)
	writeFleetFileForTest(t)
	oldI, oldT := fleetExplainInterval, fleetExplainTimeout
	fleetExplainInterval, fleetExplainTimeout = 5*time.Millisecond, 60*time.Millisecond
	t.Cleanup(func() { fleetExplainInterval, fleetExplainTimeout = oldI, oldT })
	srv := pollingExplanationServer(t, 1<<30, devResult(fleet.EvidenceInference, fleet.OutcomeUnverified))
	out, code := runFleet(t, "", "--url", srv.URL, "fleet", "report", "inference", "--request-id", "req-9")
	if code != 0 || !strings.Contains(out, "not visible in the usage ledger yet") || !strings.Contains(out, "run this command again later") || !strings.Contains(out, "Outcome: unverified") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if len(srv.callsTo("POST", "/api/v1/fleet/receipts")) != 1 || len(srv.callsTo("GET", "/api/v1/usage/requests/req-9/explanation")) < 2 {
		t.Fatalf("calls %+v", srv.calls)
	}
	// A refusal maps through explain: a missing sign-in is a conflict.
	srv3 := newFleetServer(t, map[string]string{
		"GET /api/v1/usage/requests/req-9/explanation": `{"request_id":"req-9","exchanges":[{"record_id":"r1","request_id":"req-9"}]}`,
		"POST /api/v1/fleet/receipts":                  `ERR 409 {"code":"FLEET_SIGN_IN_REQUIRED","message":"no current sign-in"}`,
	})
	out, code = runFleet(t, "", "--url", srv3.URL, "fleet", "report", "inference", "--request-id", "req-9")
	if code != 5 || !strings.Contains(out, "Run aiplex fleet report sign-in first.") || !strings.Contains(out, "(FLEET_SIGN_IN_REQUIRED)") {
		t.Fatalf("refusal %d:\n%s", code, out)
	}
}

// pollingExplanationServer answers the explanation route with 404 for the first
// misses calls and with one exchange afterward, and every receipt with result.
func pollingExplanationServer(t *testing.T, misses int, result string) *fleetServer {
	t.Helper()
	seen := 0
	return newFleetServerFunc(t, func(method, path string) (int, string) {
		switch {
		case method == "GET" && strings.HasSuffix(path, "/explanation"):
			seen++
			if seen <= misses {
				return 404, `{"code":"NOT_FOUND","message":"no such request"}`
			}
			return 200, `{"request_id":"x","exchanges":[{"record_id":"r1","request_id":"x"}],"truncated":false}`
		case method == "POST" && path == "/api/v1/fleet/receipts":
			return 200, result
		}
		return 404, `{"code":"NOT_FOUND","message":"nope"}`
	})
}

func TestFleetReportDeviceCommandsNeedExactlyOnePresenceReader(t *testing.T) {
	dir := fleetDeviceEnv(t)
	enrollment, _ := localEnrollment("{}")
	bundle := writeBundle(t, dir, "bundle.json", enrollment)
	srv := receiptServer(t, "pending")
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"files, none":    {[]string{"files", "--bundle", bundle}, "name who may read the fleet file"},
		"network, none":  {[]string{"network", "--provider", "openai"}, "name who may read the fleet file"},
		"files, both":    {[]string{"files", "--bundle", bundle, "--presence-user", "a", "--presence-group", "b"}, "not both"},
		"files, unknown": {[]string{"files", "--bundle", bundle, "--presence-user", "no-such-user-aiplex"}, "cannot be used"},
		"network, group": {[]string{"network", "--provider", "openai", "--presence-group", "no-such-group-aiplex"}, "cannot be used"},
	} {
		out, code := runFleet(t, "", append([]string{"--url", srv.URL, "fleet", "report"}, tc.args...)...)
		if code != 2 || !strings.Contains(out, tc.want) || !strings.Contains(out, "Nothing was sent.") {
			t.Fatalf("%s: exit %d:\n%s", name, code, out)
		}
	}
	if len(srv.calls) != 0 {
		t.Fatalf("a misconfigured reader still sent a receipt: %v", srv.calls)
	}
	if _, err := os.Stat(filepath.Join(dir, "fleet-device.json")); err == nil {
		t.Fatal("a fleet file was written without a valid reader")
	}
}

// A code from a prior enrollment is replaced by the next device report, which
// carries the code the server issued for the current enrollment.
func TestFleetReportDeviceReplacesACodeFromAPriorEnrollment(t *testing.T) {
	dir := fleetDeviceEnv(t)
	reader := mdm.FileReader{User: testPresenceUser(t)}
	exp := time.Now().Add(time.Hour)
	file := fleetFilePath()
	if err := writeFleetFile(file, fleetDeviceFile{Version: fleetFileVersion, DeviceID: "dev-old", PresenceCode: "fpc_PRIORENROLLMENT", ExpiresAt: &exp}, reader); err != nil {
		t.Skipf("the filesystem cannot limit the file to one reader: %v", err)
	}
	enrollment, path := localEnrollment("{}")
	if _, err := os.Stat(path); err == nil {
		t.Skip("the managed path exists on this machine")
	}
	bundle := writeBundle(t, dir, "bundle.json", enrollment)
	srv := receiptServer(t, "pending") // issues dev-aaa and testPresenceCode
	if out, code := runFleet(t, "", "--url", srv.URL, "fleet", "report", "files", "--presence-user", reader.User, "--bundle", bundle); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "PRIORENROLLMENT") || strings.Contains(string(raw), "dev-old") || !strings.Contains(string(raw), testPresenceCode) {
		t.Fatalf("the fleet file still holds the prior enrollment's code:\n%s", raw)
	}
	if err := mdm.CheckReadableFile(file, reader); err != nil {
		t.Fatal(err)
	}
}

func TestFleetReportDeveloperWithAnUnreadableFleetFileSaysSo(t *testing.T) {
	if os.Geteuid() == 0 || runtime.GOOS == "windows" {
		t.Skip("needs a non-root account on a POSIX system; the TwoLocalUsers test covers root")
	}
	dir := fleetDeviceEnv(t)
	file := filepath.Join(dir, "fleet-device.json")
	if err := os.WriteFile(file, []byte(`{"version":"fleet-device-v1","device_id":"dev-aaa","presence_code":"`+testPresenceCode+`"}`), 0o000); err != nil {
		t.Fatal(err)
	}
	srv := newFleetServer(t, map[string]string{})
	out, code := runFleet(t, "", "--url", srv.URL, "fleet", "report", "inference", "--request-id", "req-1")
	if code != 2 || !strings.Contains(out, "this account cannot read the device's fleet file") || !strings.Contains(out, "only the device's assigned user") || strings.Contains(out, "has not reported yet") || strings.Contains(out, testPresenceCode) || len(srv.calls) != 0 {
		t.Fatalf("exit %d, calls %v:\n%s", code, srv.calls, out)
	}
}
