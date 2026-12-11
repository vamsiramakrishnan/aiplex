//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
	"github.com/vamsiramakrishnan/aiplex/internal/testutil/wait"
	"github.com/vamsiramakrishnan/aiplex/pkg/fleet"
	"github.com/vamsiramakrishnan/aiplex/pkg/mdm"
)

// e2ePresenceUser is the OS user the device report names as the device's
// assigned user: the account running the test, or an unused numeric ID when the
// test runs as root (the reader cannot be root).
func e2ePresenceUser(t *testing.T) string {
	t.Helper()
	u, err := user.Current()
	if err != nil {
		t.Skip("no current user: " + err.Error())
	}
	if u.Uid == "0" {
		return "61001"
	}
	return u.Username
}

// fleetStatus runs `aiplex fleet rollouts status <id> -o json` as the admin.
func (e *env) fleetStatus(id string) fleet.RolloutReport {
	e.t.Helper()
	r := e.mustCLI("fleet", "rollouts", "status", id, "-o", "json")
	var rep fleet.RolloutReport
	if err := json.Unmarshal([]byte(r.Out), &rep); err != nil {
		e.t.Fatalf("status is not JSON: %v\n%s", err, r.Out)
	}
	return rep
}

func evidenceOf(t *testing.T, d fleet.DeviceReport, kind fleet.EvidenceKind) fleet.EvidenceStatus {
	t.Helper()
	for _, s := range d.Evidence {
		if s.Kind == kind {
			return s
		}
	}
	t.Fatalf("device %s has no %s evidence: %+v", d.DeviceID, kind, d.Evidence)
	return fleet.EvidenceStatus{}
}

// The CLI ends a fleet refusal's message with its API code, so the refusals
// below are asserted without --debug.
//
// One device and one developer, the real CLI and the real API.
//
// The device is a workload credential from the stack's loopback workload
// issuer, bound to an agent exactly as docs/local-development.md binds one. The
// bundle is a real Linux enrollment rendered by `aiplex mdm export`, so its
// digest is the one `aiplex mdm plan` prints.
//
// What the evidence must be here, by the guide's derivation rules
// (docs/fleet-rollouts.md, "States"):
//   - files: the bundle's files are allowlisted Linux system paths (/etc/aiplex,
//     /etc/claude-code, ...) that do not exist in the test environment, so
//     every action is "install" and the check cannot converge. The receipt is
//     pending; derived state is pending (DIGEST_PENDING applies only when the
//     device converged on the previous bundle, so a plain pending is accepted).
//   - sign_in: verified, because the developer's enterprise context matches the
//     bundle's and no URL override shadows it.
//   - inference: the exchange itself verifies (a managed llmplex record at the
//     rollout's access point by the developer who signed in), but evidence only
//     counts as verified when it is newer than file convergence on the expected
//     bundle. Files never converged, so the state is pending with
//     BEFORE_CONVERGENCE while the receipt outcome stays verified.
//
// Not exercised here: files convergence (writing /etc needs root and a
// protected path layout); a real MDM delivering the bundle; a real device token
// issuer (the stack's loopback issuer stands in); Windows and macOS paths and
// ACLs; the network probe (it would dial public provider hosts); Model Armor
// (the named rehearsal at the end uses a size_limit hook, which runs in the
// process); promotion of a verified ring and a completed rollback, which need
// converged files.
func TestFleetRolloutEvidenceEndToEnd(t *testing.T) {
	e := start(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := e.stack.Seed(ctx, devstack.SeedOptions{}); err != nil {
		t.Fatal(err)
	}

	// 1. The device credential: register an agent, mint a workload token, bind.
	wl := e.stack.Federation.Workload
	e.mustCLI("agents", "register", "fleet-devices", "--name", "Fleet devices", "--scopes", "llm:model:mock-gpt,llm:surface:local-models:*")
	device := e.mustMint(`{"user":"device-0001","issuer":"workload"}`)
	e.mustCLI("agents", "identity", "bind", "fleet-devices", "device-0001", "--preset", "oidc",
		"--input", "issuer="+wl.IssuerURL(), "--input", "jwks_url="+wl.JWKSURL,
		"--input", "subject=device-0001", "--input", "audience="+wl.Audience)

	work := t.TempDir()
	enterprise := filepath.Join(work, "config.json")
	deviceEnv := []string{"AIPLEX_URL=" + e.stack.APIURL, "AIPLEX_TOKEN=" + device.Token, "AIPLEX_ENTERPRISE_CONFIG=" + enterprise}

	who := e.cliEnv(deviceEnv, "whoami", "-o", "json")
	if who.Code != 0 {
		t.Fatalf("device whoami: %s", who)
	}
	var whoami struct {
		Identity struct {
			PrincipalID string `json:"principal_id"`
		} `json:"identity"`
	}
	if err := json.Unmarshal([]byte(who.Out), &whoami); err != nil || whoami.Identity.PrincipalID == "" {
		t.Fatalf("device whoami has no principal: %v\n%s", err, who.Out)
	}
	principal := whoami.Identity.PrincipalID
	if principal != device.PrincipalID {
		t.Fatalf("whoami principal %q, the mint answer said %q", principal, device.PrincipalID)
	}

	// 2. A real bundle: render a Linux enrollment for the seeded access point.
	outDir := filepath.Join(work, "bundle")
	e.mustCLI("mdm", "export", "--target", "fleet", "--os", "linux", "--access-point", devstack.SeedAccessPoint,
		"--base-url", e.stack.APIURL, "--out-dir", outDir)
	bundle := filepath.Join(outDir, "enrollment.json")
	cfg, err := os.ReadFile(filepath.Join(outDir, "managed", "aiplex-config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(enterprise, cfg, 0o644); err != nil {
		t.Fatal(err)
	}
	// The digest is pkg/mdm's, which `aiplex mdm plan` and `aiplex fleet
	// report files` both print and send. `mdm plan` also refuses when a
	// managed system directory is not administrator-owned with trusted
	// parents. That depends on the host (a GitHub-hosted runner's
	// /usr/local/bin is not), and it decides the files outcome below.
	raw, err := os.ReadFile(bundle)
	if err != nil {
		t.Fatal(err)
	}
	enrollment, err := mdm.DecodeEnrollment(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatalf("the exported bundle does not decode: %v", err)
	}
	digest := mdm.Digest(enrollment)
	untrustedHost := false
	plan := e.cliEnv(deviceEnv, "mdm", "plan", "--bundle", bundle, "-o", "json")
	switch {
	case plan.Code == 0:
		var planned struct {
			Digest string `json:"digest"`
		}
		if err := json.Unmarshal([]byte(plan.Out), &planned); err != nil || planned.Digest != digest {
			t.Fatalf("mdm plan digest %q, want %q: %v\n%s", planned.Digest, digest, err, plan.Out)
		}
	case strings.Contains(plan.Err, "managed path requires administrator ownership and trusted parents"):
		untrustedHost = true
		t.Logf("this host's managed system directories are not trusted, so the files report fails with %s: %s", fleet.ReasonUntrustedPath, strings.TrimSpace(plan.Err))
	default:
		t.Fatalf("mdm plan: %s", plan)
	}
	// On a trusted host the system paths are absent, so the check cannot
	// converge and the files outcome is pending. On an untrusted host the
	// device refuses to check and reports UNTRUSTED_PATH, which is failed.
	wantFiles, wantFilesReason, wantFilesState := fleet.OutcomePending, "", fleet.StatePending
	if untrustedHost {
		wantFiles, wantFilesReason, wantFilesState = fleet.OutcomeFailed, fleet.ReasonUntrustedPath, fleet.StateFailed
	}
	previous := strings.Repeat("a", 64)

	// 3. As the admin: a ring, the device, a rollout.
	e.mustCLI("fleet", "rings", "create", "canary", "-f", writeFile(t, "canary.json", map[string]any{
		"id": "canary", "display_name": "Canary laptops",
		"gate": map[string]any{"min_verified_percent": 100, "min_verified_devices": 1, "max_failed_devices": 0}}))
	e.mustCLI("fleet", "rings", "create", "broad", "-f", writeFile(t, "broad.json", map[string]any{
		"id": "broad", "gate": map[string]any{"min_verified_percent": 90, "min_verified_devices": 1, "max_failed_devices": 0}}))
	enrolled := e.mustCLI("fleet", "devices", "enroll", "--agent", "fleet-devices", "--binding", "device-0001", "--ring", "canary", "--os", "linux", "-o", "json")
	var dev struct {
		ID   string `json:"id"`
		Spec struct {
			PrincipalID string `json:"principal_id"`
			Agent       string `json:"agent"`
			Binding     string `json:"binding"`
		} `json:"spec"`
	}
	if err := json.Unmarshal([]byte(enrolled.Out), &dev); err != nil || !strings.HasPrefix(dev.ID, "dev-") {
		t.Fatalf("enroll answer: %v\n%s", err, enrolled.Out)
	}
	// The principal is derived from the binding: it is the device token's.
	if dev.Spec.PrincipalID != principal || dev.Spec.Agent != "fleet-devices" || dev.Spec.Binding != "device-0001" {
		t.Fatalf("enrolled device %+v, the device token's principal is %q", dev.Spec, principal)
	}
	if r := e.cli("fleet", "devices", "enroll", "--agent", "fleet-devices", "--binding", "device-0001", "--ring", "canary", "--os", "linux"); r.Code == 0 || !strings.Contains(r.Err, "FLEET_DEVICE_ALREADY_ENROLLED") {
		t.Fatalf("second enrollment of the same binding: %s", r)
	}
	// No previous digest: the rollout cannot be rolled back.
	e.mustCLI("fleet", "rollouts", "create", "claude-code-2026-12", "-f", writeFile(t, "rollout.json", map[string]any{
		"id": "claude-code-2026-12", "access_point": devstack.SeedAccessPoint,
		"bundles":           []map[string]any{{"os": "linux", "digest": digest}},
		"rings":             []string{"canary", "broad"},
		"required_evidence": []string{"files", "sign_in", "inference"},
		"freshness":         map[string]any{"stale_after_seconds": 86400, "offline_after_seconds": 259200},
	}))

	// 4. As the device: the files report, pending or failed as decided above.
	presenceUser := e2ePresenceUser(t)
	files := e.cliEnv(deviceEnv, "fleet", "report", "files", "--presence-user", presenceUser, "--bundle", bundle, "-o", "json")
	if files.Code != 0 {
		t.Fatalf("fleet report files: %s", files)
	}
	notContains(t, files.Out+files.Err, "fpc_", "files report output (the presence code must not be printed)")
	var filesRes fleet.ReceiptResult
	if err := json.Unmarshal([]byte(files.Out), &filesRes); err != nil {
		t.Fatalf("files report is not JSON: %v\n%s", err, files.Out)
	}
	if filesRes.DeviceID != dev.ID || filesRes.Kind != fleet.EvidenceFiles || !filesRes.Applied || filesRes.Outcome != wantFiles || filesRes.Reason != wantFilesReason {
		t.Fatalf("files receipt: %+v", filesRes)
	}
	fleetFile := filepath.Join(work, "fleet-device.json")
	st, err := os.Stat(fleetFile)
	if err != nil {
		t.Fatalf("the device report wrote no fleet file next to the enterprise config: %v", err)
	}
	// Readable by the assigned user only, never world-readable.
	if st.Mode().Perm()&0o007 != 0 || st.Mode().Perm() == 0o644 {
		t.Fatalf("fleet-device.json mode %v lets other accounts read the presence code", st.Mode().Perm())
	}
	if err := mdm.CheckReadableFile(fleetFile, mdm.FileReader{User: presenceUser}); err != nil {
		t.Fatalf("fleet-device.json is not limited to %s: %v", presenceUser, err)
	}
	raw, _ = os.ReadFile(fleetFile)
	var ff struct {
		DeviceID string `json:"device_id"`
	}
	if err := json.Unmarshal(raw, &ff); err != nil || ff.DeviceID != dev.ID {
		t.Fatalf("fleet-device.json device_id: %v\n%s", err, raw)
	}

	// 5. As the developer: sign in, one managed model turn, the inference report.
	alice := e.mustMint(`{"user":"alice"}`)
	// The access point admits the developer; the grants are the operator's.
	e.mustCLI("agents", "user-scopes", "set", alice.PrincipalID, "--scopes", "llm:model:mock-gpt,llm:surface:local-models:*")
	devEnv := []string{"AIPLEX_TOKEN=" + alice.Token, "AIPLEX_ENTERPRISE_CONFIG=" + enterprise}
	signIn := e.cliEnv(devEnv, "fleet", "report", "sign-in", "--bundle", bundle, "-o", "json")
	if signIn.Code != 0 {
		t.Fatalf("fleet report sign-in: %s", signIn)
	}
	var signRes fleet.ReceiptResult
	if err := json.Unmarshal([]byte(signIn.Out), &signRes); err != nil || signRes.Outcome != fleet.OutcomeSignedIn {
		t.Fatalf("sign-in receipt: %v\n%s", err, signIn.Out)
	}
	chat := e.do("POST", "/ap/"+devstack.SeedAccessPoint+"/v1/chat/completions", chatBody, append(bearer(alice.Token), "Content-Type", "application/json")...)
	if chat.Status != 200 {
		t.Fatalf("developer model call through the access point: %d %s", chat.Status, chat.Body)
	}
	requestID := chat.Header.Get("X-Aiplex-Request-Id")
	if requestID == "" {
		t.Fatalf("the access point returned no X-Aiplex-Request-Id: %v", chat.Header)
	}
	inf := e.cliEnv(devEnv, "fleet", "report", "inference", "--request-id", requestID, "--harness", "other", "-o", "json")
	if inf.Code != 0 {
		t.Fatalf("fleet report inference: %s", inf)
	}
	var infRes fleet.ReceiptResult
	if err := json.Unmarshal([]byte(inf.Out), &infRes); err != nil || infRes.Outcome != fleet.OutcomeVerified {
		t.Fatalf("the inference receipt is not verified (reason %q): %v\n%s", infRes.Reason, err, inf.Out)
	}

	// 6. As the admin: the device's evidence, by the derivation rules above.
	rep := e.fleetStatus("claude-code-2026-12")
	if len(rep.Devices) != 1 || rep.Devices[0].DeviceID != dev.ID {
		t.Fatalf("status devices: %+v", rep.Devices)
	}
	d := rep.Devices[0]
	if f := evidenceOf(t, d, fleet.EvidenceFiles); f.State != wantFilesState || f.Reason != wantFilesReason {
		t.Fatalf("files evidence: %+v", f)
	}
	if s := evidenceOf(t, d, fleet.EvidenceSignIn); s.State != fleet.StateVerified {
		t.Fatalf("sign_in evidence: %+v", s)
	}
	if x := evidenceOf(t, d, fleet.EvidenceInference); x.State != fleet.StatePending || x.Reason != fleet.ReasonBeforeConvergence || x.RequestID != requestID || x.RecordID == "" {
		t.Fatalf("inference evidence: %+v", x)
	}
	// The device state follows its worst required evidence: failed outranks
	// pending, so an untrusted host's device is failed.
	if d.State != wantFilesState {
		t.Fatalf("device state %s, want %s: %+v", d.State, wantFilesState, d)
	}
	wantCounts := fleet.Counts{Devices: 1, Pending: 1}
	if untrustedHost {
		wantCounts = fleet.Counts{Devices: 1, Failed: 1}
	}
	if rep.Rings[0].GateMet == nil || *rep.Rings[0].GateMet || rep.Rings[0].Counts != wantCounts {
		t.Fatalf("canary ring report: %+v", rep.Rings[0])
	}

	// 7. Promotion without an override is refused with exit 5.
	if r := e.cli("fleet", "rollouts", "promote", "claude-code-2026-12", "--reason", "canary looks fine", "--yes"); r.Code != 5 || !strings.Contains(r.Err, "FLEET_GATE_UNMET") {
		t.Fatalf("promote with an unmet gate: %s", r)
	}
	// Rollback with no previous digest is refused.
	if r := e.cli("fleet", "rollouts", "rollback", "claude-code-2026-12", "--reason", "back out", "--yes"); r.Code == 0 || !strings.Contains(r.Err, "FLEET_ROLLBACK_UNAVAILABLE") {
		t.Fatalf("rollback without a previous digest: %s", r)
	}
	// A rollout that names a previous digest can be rolled back; the rollback
	// prints the notice that network policy is not rolled back.
	e.mustCLI("fleet", "rings", "create", "lab", "-f", writeFile(t, "lab.json", map[string]any{
		"id": "lab", "gate": map[string]any{"min_verified_percent": 100, "min_verified_devices": 1, "max_failed_devices": 0}}))
	e.mustCLI("fleet", "rollouts", "create", "with-previous", "-f", writeFile(t, "with-previous.json", map[string]any{
		"id": "with-previous", "access_point": devstack.SeedAccessPoint,
		"bundles":           []map[string]any{{"os": "linux", "digest": digest, "previous_digest": previous}},
		"rings":             []string{"lab"},
		"required_evidence": []string{"files"},
		"freshness":         map[string]any{"stale_after_seconds": 86400, "offline_after_seconds": 259200},
	}))
	rb := e.cli("fleet", "rollouts", "rollback", "with-previous", "--reason", "back out the lab", "--yes")
	if rb.Code != 0 {
		t.Fatalf("rollback with a previous digest: %s", rb)
	}
	contains(t, rb.Out+rb.Err, fleet.RollbackNotice, "rollback output")
	if r := e.mustCLI("fleet", "rollouts", "get", "with-previous", "-o", "json"); !strings.Contains(r.Out, "rolling_back") {
		t.Fatalf("rollout after rollback: %s", r.Out)
	}

	// 8. A named content-policy rehearsal through the same stack.
	e.namedRehearsal(t, work, bundle, cfg, digest, presenceUser, alice)
}

// namedRehearsal runs a rehearsal that names a hook rule through the real
// stack: a size_limit hook policy on the access point, a rollout that names
// its max_chars rule at the policy's stored revision, an oversized chat
// completion the hook refuses, and the rehearsal report. Editing the policy
// moves its revision, and the next rehearsal is then not verified.
func (e *env) namedRehearsal(t *testing.T, work, bundle string, cfg []byte, digest, presenceUser string, alice devstack.DevTokenResponse) {
	t.Helper()
	policyYAML := func(maxChars int) string {
		return fmt.Sprintf(`id: size-guard
description: Refuse oversized requests on the e2e access point.
scope: {kind: access_point, id: %s}
hooks:
  - id: limit
    type: size_limit
    phases: [request]
    size_limit: {max_chars: %d}
`, devstack.SeedAccessPoint, maxChars)
	}
	revision := func() uint64 {
		t.Helper()
		r := e.mustCLI("hooks", "policies", "get", "size-guard", "-o", "json")
		var p struct {
			Revision uint64 `json:"revision"`
		}
		if err := json.Unmarshal([]byte(r.Out), &p); err != nil || p.Revision == 0 {
			t.Fatalf("hook policy answer: %v\n%s", err, r.Out)
		}
		return p.Revision
	}
	e.mustCLI("hooks", "policies", "set", "-f", writeFile(t, "size-guard.yaml", policyYAML(40)))
	first := revision()

	// A second device, in its own ring, so the first rollout is untouched.
	device := e.mustMint(`{"user":"device-0002","issuer":"workload"}`)
	wf := e.stack.Federation.Workload
	e.mustCLI("agents", "identity", "bind", "fleet-devices", "device-0002", "--preset", "oidc",
		"--input", "issuer="+wf.IssuerURL(), "--input", "jwks_url="+wf.JWKSURL,
		"--input", "subject=device-0002", "--input", "audience="+wf.Audience)
	e.mustCLI("fleet", "rings", "create", "rehearsal", "-f", writeFile(t, "rehearsal-ring.json", map[string]any{
		"id": "rehearsal", "gate": map[string]any{"min_verified_percent": 100, "min_verified_devices": 1, "max_failed_devices": 0}}))
	enrolled := e.mustCLI("fleet", "devices", "enroll", "--agent", "fleet-devices", "--binding", "device-0002", "--ring", "rehearsal", "--os", "linux", "-o", "json")
	var dev struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(enrolled.Out), &dev); err != nil || !strings.HasPrefix(dev.ID, "dev-") {
		t.Fatalf("enroll answer: %v\n%s", err, enrolled.Out)
	}
	rollout := map[string]any{
		"id": "rehearsal-1", "access_point": devstack.SeedAccessPoint,
		"bundles":           []map[string]any{{"os": "linux", "digest": digest}},
		"rings":             []string{"rehearsal"},
		"required_evidence": []string{"files", "sign_in", "content_policy"},
		"freshness":         map[string]any{"stale_after_seconds": 86400, "offline_after_seconds": 259200},
		"content_policy":    map[string]any{"hook": "size-guard/limit", "policy_revision": first, "phase": "request", "rule": "max_chars"},
	}
	e.mustCLI("fleet", "rollouts", "create", "rehearsal-1", "-f", writeFile(t, "rehearsal-rollout.json", rollout))
	// A rule that does not match the stored policy is refused at create.
	rollout["id"] = "rehearsal-bad"
	rollout["rings"] = []string{"broad"}
	rollout["content_policy"] = map[string]any{"hook": "size-guard/limit", "policy_revision": first + 100, "phase": "request", "rule": "max_chars"}
	if r := e.cli("fleet", "rollouts", "create", "rehearsal-bad", "-f", writeFile(t, "rehearsal-bad.json", rollout)); r.Code == 0 || !strings.Contains(r.Err, "content_policy does not match a stored hook policy") {
		t.Fatalf("a rollout naming a revision the policy does not have: %s", r)
	}

	// The second device and its developer session, with their own fleet file.
	dir := filepath.Join(work, "device-2")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	enterprise := filepath.Join(dir, "config.json")
	if err := os.WriteFile(enterprise, cfg, 0o644); err != nil {
		t.Fatal(err)
	}
	deviceEnv := []string{"AIPLEX_URL=" + e.stack.APIURL, "AIPLEX_TOKEN=" + device.Token, "AIPLEX_ENTERPRISE_CONFIG=" + enterprise}
	if r := e.cliEnv(deviceEnv, "fleet", "report", "files", "--presence-user", presenceUser, "--bundle", bundle, "-o", "json"); r.Code != 0 {
		t.Fatalf("second device files report: %s", r)
	}
	devEnv := []string{"AIPLEX_TOKEN=" + alice.Token, "AIPLEX_ENTERPRISE_CONFIG=" + enterprise}
	if r := e.cliEnv(devEnv, "fleet", "report", "sign-in", "--bundle", bundle, "-o", "json"); r.Code != 0 {
		t.Fatalf("second device sign-in: %s", r)
	}

	// rehearse sends an oversized request the hook refuses and reports it.
	rehearse := func() (fleet.ReceiptResult, string) {
		t.Helper()
		big := `{"model":"mock-gpt","messages":[{"role":"user","content":"` + strings.Repeat("x", 200) + `"}]}`
		chat := e.do("POST", "/ap/"+devstack.SeedAccessPoint+"/v1/chat/completions", big, append(bearer(alice.Token), "Content-Type", "application/json")...)
		if chat.Status == 200 {
			t.Fatalf("the size_limit hook did not refuse an oversized request: %s", chat.Body)
		}
		id := chat.Header.Get("X-Aiplex-Request-Id")
		if id == "" {
			t.Fatalf("the refusal carries no X-Aiplex-Request-Id (%d %s): %v", chat.Status, chat.Body, chat.Header)
		}
		var res fleet.ReceiptResult
		wait.Until(t, 10*time.Second, "content-policy exchange recorded", func() bool {
			r := e.cliEnv(devEnv, "fleet", "report", "content-policy", "--request-id", id, "--harness", "other", "-o", "json")
			if r.Code != 0 {
				t.Fatalf("fleet report content-policy: %s", r)
			}
			if err := json.Unmarshal([]byte(r.Out), &res); err != nil {
				t.Fatalf("content-policy report is not JSON: %v\n%s", err, r.Out)
			}
			// The ledger records the refusal asynchronously.
			return res.Reason != fleet.ReasonExchangeNotFound
		})
		return res, id
	}
	contentPolicy := func() fleet.EvidenceStatus {
		t.Helper()
		rep := e.fleetStatus("rehearsal-1")
		if len(rep.Devices) != 1 || rep.Devices[0].DeviceID != dev.ID {
			t.Fatalf("rehearsal status devices: %+v", rep.Devices)
		}
		return evidenceOf(t, rep.Devices[0], fleet.EvidenceContentPolicy)
	}

	res, id := rehearse()
	if res.DeviceID != dev.ID || res.Kind != fleet.EvidenceContentPolicy || res.Outcome != fleet.OutcomeEnforced || res.Reason != "" {
		t.Fatalf("the named rehearsal: %+v", res)
	}
	if ev := contentPolicy(); ev.Claim != fleet.ClaimRuleMatched || ev.Hook != "size-guard/limit" || ev.RequestID != id || ev.RecordID == "" || ev.Outcome != fleet.OutcomeEnforced {
		t.Fatalf("named rehearsal evidence: %+v", ev)
	}

	// Editing the policy moves its revision: the rollout still names the old
	// one, so the next rehearsal is not verified.
	e.mustCLI("hooks", "policies", "set", "-f", writeFile(t, "size-guard-v2.yaml", policyYAML(41)))
	if second := revision(); second <= first {
		t.Fatalf("editing the policy left its revision at %d (was %d)", second, first)
	}
	res, id = rehearse()
	if res.Outcome != fleet.OutcomeUnverified || res.Reason != fleet.ReasonPolicyRevisionMismatch {
		t.Fatalf("a rehearsal after the policy changed: %+v", res)
	}
	if ev := contentPolicy(); ev.Outcome != fleet.OutcomeUnverified || ev.Reason != fleet.ReasonPolicyRevisionMismatch || ev.Claim != "" || ev.Hook != "" || ev.RequestID != id {
		t.Fatalf("evidence after the policy changed: %+v", ev)
	}
}
