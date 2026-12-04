package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/fleet"
)

// fleetCall is one request the canned server saw.
type fleetCall struct {
	method, path, ifMatch, auth, body string
}

type fleetStub struct {
	status int
	body   string
	header map[string]string
}

// fleetServer answers from a table keyed "METHOD path". A value starting with
// "ERR <status> " is an error response; "204" is no content. Unlisted routes
// answer 404 NOT_FOUND.
type fleetServer struct {
	URL   string
	mu    sync.Mutex
	calls []fleetCall
}

func newFleetServer(t *testing.T, routes map[string]string) *fleetServer {
	t.Helper()
	fs := &fleetServer{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		fs.mu.Lock()
		fs.calls = append(fs.calls, fleetCall{r.Method, r.URL.Path, r.Header.Get("If-Match"), r.Header.Get("Authorization"), string(raw)})
		fs.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		resp, ok := routes[r.Method+" "+r.URL.Path]
		switch {
		case !ok:
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"code":"NOT_FOUND","message":"nope"}`))
		case resp == "204":
			w.WriteHeader(204)
		case strings.HasPrefix(resp, "ERR "):
			var status int
			var body string
			_, rest, _ := strings.Cut(resp, " ")
			statusText, body, _ := strings.Cut(rest, " ")
			status = atoiOr(statusText, 500)
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		default:
			_, _ = w.Write([]byte(resp))
		}
	}))
	t.Cleanup(srv.Close)
	fs.URL = srv.URL
	return fs
}

// newFleetServerFunc is newFleetServer with the answer computed per call.
func newFleetServerFunc(t *testing.T, answer func(method, path string) (int, string)) *fleetServer {
	t.Helper()
	fs := &fleetServer{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		fs.mu.Lock()
		fs.calls = append(fs.calls, fleetCall{r.Method, r.URL.Path, r.Header.Get("If-Match"), r.Header.Get("Authorization"), string(raw)})
		status, body := answer(r.Method, r.URL.Path)
		fs.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	fs.URL = srv.URL
	return fs
}

func atoiOr(s string, d int) int {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return d
		}
		n = n*10 + int(r-'0')
	}
	return n
}

func (f *fleetServer) callsTo(method, path string) []fleetCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []fleetCall
	for _, c := range f.calls {
		if c.method == method && c.path == path {
			out = append(out, c)
		}
	}
	return out
}

func (f *fleetServer) sent(method string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c.method == method {
			return true
		}
	}
	return false
}

// runFleet runs the whole CLI like main does: a failure is printed the way
// reportError prints it, and the exit code is returned with everything written.
func runFleet(t *testing.T, stdin string, args ...string) (string, int) {
	t.Helper()
	oldURL, oldToken, oldOutput, oldContext := apiURL, token, output, contextFlag
	t.Cleanup(func() { apiURL, token, output, contextFlag = oldURL, oldToken, oldOutput, oldContext })
	root := newRootCmd()
	var buf bytes.Buffer
	root.SetOut(&buf)
	root.SetErr(&buf)
	root.SetIn(strings.NewReader(stdin))
	root.SetArgs(args)
	cmd, err := root.ExecuteC()
	if err != nil {
		var a []string
		if cmd != nil {
			a = cmd.Flags().Args()
		}
		code := reportError(&buf, cmd, a, err)
		return buf.String(), code
	}
	return buf.String(), 0
}

func fleetFlags(url string, rest ...string) []string {
	return append([]string{"--url", url, "--token", "admin"}, rest...)
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func fleetRecord(t *testing.T, kind, id string, rev uint64, spec any) string {
	return mustJSON(t, map[string]any{"tenant_id": "t", "kind": kind, "id": id, "revision": rev, "spec": spec})
}

var canaryRing = fleet.Ring{ID: "canary", DisplayName: "Canary laptops", Gate: fleet.Gate{MinVerifiedPercent: 100, MinVerifiedDevices: 1}}

func testRollout() fleet.Rollout {
	return fleet.Rollout{
		ID: "q1", DisplayName: "Q1 policy", AccessPoint: "eng",
		Bundles:          []fleet.Bundle{{OS: "macos", Digest: strings.Repeat("a", 64), PreviousDigest: strings.Repeat("b", 64)}, {OS: "linux", Digest: strings.Repeat("c", 64)}},
		Rings:            []string{"canary", "broad", "all"},
		RequiredEvidence: []fleet.EvidenceKind{fleet.EvidenceFiles, fleet.EvidenceSignIn},
		Freshness:        fleet.Freshness{StaleAfterSeconds: 86400, OfflineAfterSeconds: 259200},
		Status: &fleet.RolloutStatus{State: fleet.StateActive, Stage: 1, Decisions: []fleet.Decision{
			{Action: fleet.ActionCreate, ToState: fleet.StateActive, PrincipalID: "admin-1", At: time.Now().Add(-48 * time.Hour), Reason: "start"},
			{Action: fleet.ActionPromote, FromState: fleet.StateActive, ToState: fleet.StateActive, FromStage: 0, ToStage: 1, FromRevision: 1, PrincipalID: "admin-1", At: time.Now().Add(-time.Hour), Reason: "canary ok", GateOverridden: true},
		}},
	}
}

func TestFleetRingsListGetCreateUpdateDelete(t *testing.T) {
	rec := fleetRecord(t, fleet.KindRing, "canary", 3, canaryRing)
	srv := newFleetServer(t, map[string]string{
		"GET /api/v1/fleet/rings":           "[" + rec + "]",
		"GET /api/v1/fleet/rings/canary":    rec,
		"PUT /api/v1/fleet/rings/canary":    fleetRecord(t, fleet.KindRing, "canary", 4, canaryRing),
		"PUT /api/v1/fleet/rings/new":       fleetRecord(t, fleet.KindRing, "new", 1, fleet.Ring{ID: "new"}),
		"DELETE /api/v1/fleet/rings/canary": "204",
	})
	out, code := runFleet(t, "", fleetFlags(srv.URL, "fleet", "rings", "list")...)
	for _, want := range []string{"ID", "Canary laptops", "100% verified, at least 1 device(s), at most 0 failed", "REV", "3"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("list %d missing %q:\n%s", code, want, out)
		}
	}
	out, code = runFleet(t, "", fleetFlags(srv.URL, "fleet", "rings", "get", "canary")...)
	if code != 0 || !strings.Contains(out, "Fleet ring canary (revision 3)") || !strings.Contains(out, "Gate:") {
		t.Fatalf("get %d:\n%s", code, out)
	}
	// -o json is the record, so it round-trips into update.
	out, code = runFleet(t, "", fleetFlags(srv.URL, "-o", "json", "fleet", "rings", "get", "canary")...)
	var back struct {
		ID       string
		Revision uint64
		Spec     fleet.Ring
	}
	if err := json.Unmarshal([]byte(out), &back); code != 0 || err != nil || back.Revision != 3 || back.Spec.ID != "canary" {
		t.Fatalf("json %d %v:\n%s", code, err, out)
	}
	file := filepath.Join(t.TempDir(), "ring.json")
	if err := os.WriteFile(file, []byte(out), 0o600); err != nil {
		t.Fatal(err)
	}
	// A record file pins its revision: no read before the write.
	srv.calls = nil
	out, code = runFleet(t, "", fleetFlags(srv.URL, "fleet", "rings", "update", "canary", "-f", file)...)
	puts := srv.callsTo("PUT", "/api/v1/fleet/rings/canary")
	if code != 0 || len(puts) != 1 || puts[0].ifMatch != "3" || !strings.Contains(out, "Updated fleet ring canary (revision 4)") || !strings.Contains(out, "pinned") {
		t.Fatalf("update %d %+v:\n%s", code, srv.calls, out)
	}
	if len(srv.callsTo("GET", "/api/v1/fleet/rings/canary")) != 0 {
		t.Fatal("a pinned update read the ring first")
	}
	// A bare specification is written at the revision read just before.
	bare := filepath.Join(t.TempDir(), "bare.yaml")
	if err := os.WriteFile(bare, []byte("id: canary\ngate: {min_verified_percent: 50, min_verified_devices: 1, max_failed_devices: 1}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv.calls = nil
	out, code = runFleet(t, "", fleetFlags(srv.URL, "fleet", "rings", "update", "canary", "-f", bare)...)
	puts = srv.callsTo("PUT", "/api/v1/fleet/rings/canary")
	if code != 0 || len(puts) != 1 || puts[0].ifMatch != "3" || !strings.Contains(out, "read just before the write") {
		t.Fatalf("bare update %d %+v:\n%s", code, srv.calls, out)
	}
	// create sends If-Match 0 and refuses an existing ring before writing.
	newFile := filepath.Join(t.TempDir(), "new.yaml")
	if err := os.WriteFile(newFile, []byte("id: new\ngate: {min_verified_percent: 100, min_verified_devices: 1, max_failed_devices: 0}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv.calls = nil
	out, code = runFleet(t, "", fleetFlags(srv.URL, "fleet", "rings", "create", "new", "-f", newFile)...)
	puts = srv.callsTo("PUT", "/api/v1/fleet/rings/new")
	if code != 0 || len(puts) != 1 || puts[0].ifMatch != "0" || !strings.Contains(out, "Created fleet ring new (revision 1)") {
		t.Fatalf("create %d:\n%s", code, out)
	}
	srv.calls = nil
	out, code = runFleet(t, "", fleetFlags(srv.URL, "fleet", "rings", "create", "canary", "-f", file)...)
	if code != 2 {
		t.Fatalf("create from a record at a positive revision: %d\n%s", code, out)
	}
	oldCanary := filepath.Join(t.TempDir(), "canary.yaml")
	_ = os.WriteFile(oldCanary, []byte("id: canary\ngate: {min_verified_percent: 100, min_verified_devices: 1, max_failed_devices: 0}\n"), 0o600)
	out, code = runFleet(t, "", fleetFlags(srv.URL, "fleet", "rings", "create", "canary", "-f", oldCanary)...)
	if code != 5 || !strings.Contains(out, "already exists (revision 3)") || srv.sent("PUT") {
		t.Fatalf("create over an existing ring %d:\n%s", code, out)
	}
	// A file for another id is refused before any request.
	out, code = runFleet(t, "", fleetFlags(srv.URL, "fleet", "rings", "update", "other", "-f", bare)...)
	if code != 2 || !strings.Contains(out, "differs") {
		t.Fatalf("id mismatch %d:\n%s", code, out)
	}
	// delete: no terminal and no --yes refuses; --yes carries the revision read.
	srv.calls = nil
	out, code = runFleet(t, "", fleetFlags(srv.URL, "fleet", "rings", "delete", "canary")...)
	if code != 2 || srv.sent("DELETE") {
		t.Fatalf("delete without --yes %d:\n%s", code, out)
	}
	out, code = runFleet(t, "", fleetFlags(srv.URL, "fleet", "rings", "delete", "canary", "--yes")...)
	dels := srv.callsTo("DELETE", "/api/v1/fleet/rings/canary")
	if code != 0 || len(dels) != 1 || dels[0].ifMatch != "3" || !strings.Contains(out, "Deleted fleet ring canary") {
		t.Fatalf("delete %d:\n%s", code, out)
	}
}

func TestFleetRolloutsListGetAndUpdateDropsStatusFromARecord(t *testing.T) {
	ro := testRollout()
	rec := fleetRecord(t, fleet.KindRollout, "q1", 5, ro)
	srv := newFleetServer(t, map[string]string{
		"GET /api/v1/fleet/rollouts":    "[" + rec + "]",
		"GET /api/v1/fleet/rollouts/q1": rec,
		"PUT /api/v1/fleet/rollouts/q1": rec,
	})
	out, code := runFleet(t, "", fleetFlags(srv.URL, "fleet", "rollouts", "list")...)
	for _, want := range []string{"STATE", "STAGE", "ACCESS POINT", "BUNDLES", "active", "broad (2 of 3)", "eng", "macos,linux", "Q1 policy"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("list %d missing %q:\n%s", code, want, out)
		}
	}
	out, code = runFleet(t, "", fleetFlags(srv.URL, "fleet", "rollouts", "get", "q1")...)
	for _, want := range []string{"Fleet rollout q1 (revision 5)", "active, broad (2 of 3)", strings.Repeat("a", 64), "gate overridden", "canary ok"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("get %d missing %q:\n%s", code, want, out)
		}
	}
	// Round trip: get -o yaml, then update that file. The status is not sent,
	// and nothing is printed about it.
	yamlOut, code := runFleet(t, "", fleetFlags(srv.URL, "-o", "yaml", "fleet", "rollouts", "get", "q1")...)
	if code != 0 || !strings.Contains(yamlOut, "status:") {
		t.Fatalf("yaml %d:\n%s", code, yamlOut)
	}
	file := filepath.Join(t.TempDir(), "r.yaml")
	if err := os.WriteFile(file, []byte(yamlOut), 0o600); err != nil {
		t.Fatal(err)
	}
	srv.calls = nil
	out, code = runFleet(t, "", fleetFlags(srv.URL, "fleet", "rollouts", "update", "q1", "-f", file)...)
	puts := srv.callsTo("PUT", "/api/v1/fleet/rollouts/q1")
	if code != 0 || len(puts) != 1 || puts[0].ifMatch != "5" {
		t.Fatalf("update %d %+v:\n%s", code, srv.calls, out)
	}
	if strings.Contains(puts[0].body, "status") || strings.Contains(strings.ToLower(out), "status") {
		t.Fatalf("status leaked into the update:\n%s\n%s", puts[0].body, out)
	}
	// A bare file that carries status is sent as it is (the server refuses it).
	bare := filepath.Join(t.TempDir(), "bare.json")
	if err := os.WriteFile(bare, []byte(mustJSON(t, ro)), 0o600); err != nil {
		t.Fatal(err)
	}
	srv.calls = nil
	_, _ = runFleet(t, "", fleetFlags(srv.URL, "fleet", "rollouts", "update", "q1", "-f", bare)...)
	puts = srv.callsTo("PUT", "/api/v1/fleet/rollouts/q1")
	if len(puts) != 1 || !strings.Contains(puts[0].body, `"status"`) {
		t.Fatalf("a bare file with status must be sent as it is: %+v", puts)
	}
	// An explicit revision that differs from the record's is a usage error.
	out, code = runFleet(t, "", fleetFlags(srv.URL, "fleet", "rollouts", "update", "q1", "-f", file, "--expected-revision", "4")...)
	if code != 2 {
		t.Fatalf("conflicting revisions %d:\n%s", code, out)
	}
}

func fleetReport(t *testing.T) fleet.RolloutReport {
	t.Helper()
	yes := true
	no := false
	seen := time.Now().Add(-3 * time.Minute)
	return fleet.RolloutReport{
		RolloutID: "q1", Revision: 5, State: fleet.StateActive, Stage: 1, AccessPoint: "eng", GeneratedAt: time.Now(),
		Rings: []fleet.RingReport{
			{Ring: "canary", Targeted: true, GateMet: &yes, Counts: fleet.Counts{Devices: 2, Verified: 2, FilesReported: 2}},
			{Ring: "broad", Targeted: true, GateMet: &no, Counts: fleet.Counts{Devices: 5, Verified: 1, Pending: 1, Conflict: 1, Failed: 0, Stale: 1, Offline: 1, Unknown: 0, FilesReported: 4}},
			{Ring: "all", Targeted: false},
		},
		Devices: []fleet.DeviceReport{
			{DeviceID: "dev-aaa", Ring: "canary", OS: "macos", Targeted: true, State: fleet.StateVerified, LastSeenAt: &seen, Evidence: []fleet.EvidenceStatus{
				{Kind: fleet.EvidenceFiles, State: fleet.StateVerified}, {Kind: fleet.EvidenceSignIn, State: fleet.StateVerified}, {Kind: fleet.EvidenceInference, State: fleet.StateReported},
				{Kind: fleet.EvidenceContentPolicy, State: fleet.StatePending}, {Kind: fleet.EvidenceNetwork, State: fleet.StateReported, Provider: "openai"}, {Kind: fleet.EvidenceNetwork, State: fleet.StateFailed, Provider: "google"}}},
			{DeviceID: "dev-bbb", Ring: "broad", OS: "linux", Targeted: true, State: fleet.StateOffline, Reason: fleet.ReasonOffline},
		},
		Truncated: true,
		Notices:   []string{"Rollout notice one."},
	}
}

func TestFleetRolloutStatusTablesTruncationAndNotices(t *testing.T) {
	srv := newFleetServer(t, map[string]string{"GET /api/v1/fleet/rollouts/q1/status": mustJSON(t, fleetReport(t))})
	t.Setenv("COLUMNS", "")
	out, code := runFleet(t, "", fleetFlags(srv.URL, "fleet", "rollouts", "status", "q1")...)
	for _, want := range []string{
		"RING", "TARGETED", "GATE", "DEVICES", "VERIFIED", "PENDING", "CONFLICT", "FAILED", "STALE", "OFFLINE", "UNKNOWN", "RECEIVED",
		"met", "not met", "DEVICE", "REASON", "FILES", "SIGN-IN", "INFERENCE", "LAST SEEN",
		"dev-aaa", "dev-bbb", "OFFLINE", "3m ago",
		"Only the first 2 devices are shown; counts cover those devices.", "Rollout notice one.",
	} {
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("status %d missing %q:\n%s", code, want, out)
		}
	}
	if strings.Contains(out, "CONTENT-POLICY") || strings.Contains(out, "NETWORK") {
		t.Fatalf("narrow output must not show wide columns:\n%s", out)
	}
	// The untargeted ring has no gate to report, and the device that never
	// reported shows dashes, never a state it does not have.
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) > 3 && f[0] == "all" && f[2] != "-" {
			t.Fatalf("untargeted ring shows a gate: %q", line)
		}
		if len(f) > 3 && f[0] == "dev-bbb" && strings.Contains(line, "verified") {
			t.Fatalf("device without evidence shows a state: %q", line)
		}
	}
	out, code = runFleet(t, "", fleetFlags(srv.URL, "-o", "wide", "fleet", "rollouts", "status", "q1")...)
	for _, want := range []string{"CONTENT-POLICY", "NETWORK", "openai:reported", "google:failed"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("wide status %d missing %q:\n%s", code, want, out)
		}
	}
	out, code = runFleet(t, "", fleetFlags(srv.URL, "-o", "json", "fleet", "rollouts", "status", "q1")...)
	var rep fleet.RolloutReport
	if err := json.Unmarshal([]byte(out), &rep); code != 0 || err != nil || !rep.Truncated || len(rep.Devices) != 2 {
		t.Fatalf("json status %d %v:\n%s", code, err, out)
	}
}

func decisionResult(t *testing.T, action fleet.Action, to fleet.RolloutState, stage int, rev uint64, notices ...string) string {
	ro := testRollout()
	return mustJSON(t, fleet.DecisionResult{
		Decision: fleet.Decision{Action: action, ToState: to, ToStage: stage, FromRevision: rev - 1, PrincipalID: "admin-1"},
		Revision: rev, Rollout: ro, Notices: notices,
	})
}

func TestFleetDecisionReadsRevisionConfirmsAndPrintsTheResult(t *testing.T) {
	rec := fleetRecord(t, fleet.KindRollout, "q1", 5, testRollout())
	srv := newFleetServer(t, map[string]string{
		"GET /api/v1/fleet/rollouts/q1":            rec,
		"POST /api/v1/fleet/rollouts/q1/decisions": decisionResult(t, fleet.ActionPromote, fleet.StateActive, 2, 6, "Deliver the next ring through your MDM."),
	})
	// No terminal and no --yes: refused before any request.
	out, code := runFleet(t, "", fleetFlags(srv.URL, "fleet", "rollouts", "promote", "q1", "--reason", "canary ok")...)
	if code != 2 || len(srv.calls) != 0 || !strings.Contains(out, "--yes") {
		t.Fatalf("promote without --yes %d, calls %v:\n%s", code, srv.calls, out)
	}
	out, code = runFleet(t, "", fleetFlags(srv.URL, "fleet", "rollouts", "promote", "q1", "--reason", "canary ok", "--yes")...)
	posts := srv.callsTo("POST", "/api/v1/fleet/rollouts/q1/decisions")
	if code != 0 || len(posts) != 1 || posts[0].ifMatch != "5" {
		t.Fatalf("promote %d %+v:\n%s", code, srv.calls, out)
	}
	var body fleet.DecisionRequest
	if err := json.Unmarshal([]byte(posts[0].body), &body); err != nil || body.Action != fleet.ActionPromote || body.Reason != "canary ok" || body.OverrideGate {
		t.Fatalf("body %s", posts[0].body)
	}
	for _, want := range []string{"Decision promote on fleet rollout q1", "active, all (3 of 3)", "(revision 6)", "read just before the write", "Deliver the next ring through your MDM."} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q:\n%s", want, out)
		}
	}
	// A pinned revision is not read, and --override-gate is sent.
	srv.calls = nil
	out, code = runFleet(t, "", fleetFlags(srv.URL, "fleet", "rollouts", "pause", "q1", "--reason", "hold", "--expected-revision", "9", "--override-gate", "-y")...)
	posts = srv.callsTo("POST", "/api/v1/fleet/rollouts/q1/decisions")
	if code != 0 || len(posts) != 1 || posts[0].ifMatch != "9" || !strings.Contains(posts[0].body, `"override_gate":true`) || len(srv.callsTo("GET", "/api/v1/fleet/rollouts/q1")) != 0 || !strings.Contains(out, "pinned") {
		t.Fatalf("pinned pause %d %+v:\n%s", code, srv.calls, out)
	}
	// A reason is required, and a zero revision cannot decide.
	if out, code = runFleet(t, "", fleetFlags(srv.URL, "fleet", "rollouts", "resume", "q1", "--yes")...); code != 2 {
		t.Fatalf("no reason %d:\n%s", code, out)
	}
	if out, code = runFleet(t, "", fleetFlags(srv.URL, "fleet", "rollouts", "resume", "q1", "--reason", "x", "--expected-revision", "0", "--yes")...); code != 2 {
		t.Fatalf("revision 0 %d:\n%s", code, out)
	}
	// -o json is the decision result and nothing else.
	out, code = runFleet(t, "", fleetFlags(srv.URL, "-o", "json", "fleet", "rollouts", "promote", "q1", "--reason", "x", "--yes")...)
	var res fleet.DecisionResult
	if err := json.Unmarshal([]byte(out), &res); code != 0 || err != nil || res.Revision != 6 {
		t.Fatalf("json %d %v:\n%s", code, err, out)
	}
}

func TestFleetRollbackShowsTheNoticeBeforeTheQuestion(t *testing.T) {
	srv := newFleetServer(t, map[string]string{
		"GET /api/v1/fleet/rollouts/q1":            fleetRecord(t, fleet.KindRollout, "q1", 5, testRollout()),
		"POST /api/v1/fleet/rollouts/q1/decisions": decisionResult(t, fleet.ActionRollback, fleet.StateRollingBack, 1, 6, fleet.RollbackNotice),
	})
	// Even when the confirmation is refused for lack of a terminal, the notice comes first.
	out, code := runFleet(t, "", fleetFlags(srv.URL, "fleet", "rollouts", "rollback", "q1", "--reason", "bad policy")...)
	i, j := strings.Index(out, fleet.RollbackNotice), strings.Index(out, "refusing to proceed")
	if code != 2 || i < 0 || j < 0 || i > j || srv.sent("POST") {
		t.Fatalf("rollback %d (notice at %d, refusal at %d):\n%s", code, i, j, out)
	}
	out, code = runFleet(t, "", fleetFlags(srv.URL, "fleet", "rollouts", "rollback", "q1", "--reason", "bad policy", "--yes")...)
	if code != 0 || strings.Count(out, fleet.RollbackNotice) != 2 || !strings.Contains(out, "rolling_back") {
		t.Fatalf("rollback --yes %d:\n%s", code, out)
	}
	// With -o json stdout carries only the result.
	out, code = runFleet(t, "", fleetFlags(srv.URL, "-o", "json", "fleet", "rollouts", "rollback", "q1", "--reason", "bad policy", "--yes")...)
	var res fleet.DecisionResult
	if err := json.Unmarshal([]byte(out[strings.Index(out, "{"):]), &res); code != 0 || err != nil {
		t.Fatalf("json %d %v:\n%s", code, err, out)
	}
}

func TestFleetDecisionGateUnmetExplainsEachRingAndExitsConflict(t *testing.T) {
	no := false
	gate := fleet.GateResult{Met: false, Rings: []fleet.RingReport{
		{Ring: "canary", Targeted: true, GateMet: &no, Gate: &fleet.Gate{MinVerifiedPercent: 100, MinVerifiedDevices: 1}, Counts: fleet.Counts{Devices: 4, Verified: 3, Pending: 1}},
	}}
	srv := newFleetServer(t, map[string]string{
		"GET /api/v1/fleet/rollouts/q1": fleetRecord(t, fleet.KindRollout, "q1", 5, testRollout()),
		"POST /api/v1/fleet/rollouts/q1/decisions": "ERR 409 " + mustJSON(t, map[string]any{
			"code": "FLEET_GATE_UNMET", "message": "ring canary does not meet its gate", "details": map[string]any{"gate": gate}, "request_id": "req-1"}),
	})
	out, code := runFleet(t, "", fleetFlags(srv.URL, "fleet", "rollouts", "promote", "q1", "--reason", "go", "--yes")...)
	for _, want := range []string{"ring canary does not meet its gate (FLEET_GATE_UNMET)", "Ring canary: gate not met; 4 device(s): 3 verified, 1 pending, 0 conflict, 0 failed", "needs 100% verified", "--override-gate", "recorded with the decision"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q:\n%s", want, out)
		}
	}
	if code != 5 {
		t.Fatalf("exit %d, want 5", code)
	}
}

func TestFleetRevisionConflictKeepsTheExistingExplanation(t *testing.T) {
	srv := newFleetServer(t, map[string]string{
		"POST /api/v1/fleet/rollouts/q1/decisions": `ERR 409 {"code":"REVISION_CONFLICT","message":"stale"}`,
		"GET /api/v1/fleet/rollouts/q1":            fleetRecord(t, fleet.KindRollout, "q1", 5, testRollout()),
	})
	out, code := runFleet(t, "", fleetFlags(srv.URL, "fleet", "rollouts", "pause", "q1", "--reason", "x", "--expected-revision", "4", "-y")...)
	if code != 5 || !strings.Contains(out, "its revision is no longer the one you gave") || !strings.Contains(out, "does not read a newer one") {
		t.Fatalf("pinned conflict %d:\n%s", code, out)
	}
	out, code = runFleet(t, "", fleetFlags(srv.URL, "fleet", "rollouts", "pause", "q1", "--reason", "x", "-y")...)
	if code != 5 || !strings.Contains(out, "Run the command again to apply your change on top of the latest revision.") {
		t.Fatalf("read conflict %d:\n%s", code, out)
	}
}

func fleetDeviceRecord(t *testing.T, rev uint64) string {
	return fleetRecord(t, fleet.KindDevice, "dev-aaa", rev, fleet.Device{ID: "dev-aaa", PrincipalID: "spiffe://corp/laptop-1", Agent: "fleet-devices", Binding: "laptop-1", EnrollmentID: "0123456789abcdef0123456789abcdef", Ring: "canary", OS: "macos", EnrolledAt: time.Now().Add(-2 * time.Hour), EnrolledBy: "admin-1"})
}

func TestFleetDevicesCommands(t *testing.T) {
	seen := time.Now().Add(-10 * time.Minute)
	obs := time.Now().Add(-5 * time.Minute)
	detail := mustJSON(t, map[string]any{
		"device": json.RawMessage(fleetDeviceRecord(t, 2)), "rollout_id": "q1",
		"report": fleet.DeviceReport{DeviceID: "dev-aaa", Ring: "canary", OS: "macos", Targeted: true, State: fleet.StatePending, LastSeenAt: &seen, Evidence: []fleet.EvidenceStatus{
			{Kind: fleet.EvidenceFiles, Required: true, State: fleet.StateReported, Outcome: "converged", ObservedAt: &obs, Verification: fleet.ReportedByCaller},
			{Kind: fleet.EvidenceSignIn, Required: true, State: fleet.StateVerified, Outcome: "signed_in", ObservedAt: &obs, Verification: fleet.VerifiedByAIPlex},
			{Kind: fleet.EvidenceInference, Required: true, State: fleet.StatePending, Outcome: "unverified", Reason: fleet.ReasonExchangeNotFound, ObservedAt: &obs, Verification: fleet.ReportedByCaller},
			{Kind: fleet.EvidenceContentPolicy, State: fleet.StateUnknown},
		}},
	})
	updated := fleetRecord(t, fleet.KindDevice, "dev-aaa", 3, fleet.Device{ID: "dev-aaa", Ring: "broad", OS: "macos"})
	srv := newFleetServer(t, map[string]string{
		"GET /api/v1/fleet/devices":            "[" + fleetDeviceRecord(t, 2) + "," + fleetRecord(t, fleet.KindDevice, "dev-bbb", 1, fleet.Device{ID: "dev-bbb", Ring: "", OS: "linux"}) + "]",
		"GET /api/v1/fleet/devices/dev-aaa":    detail,
		"PUT /api/v1/fleet/devices/dev-aaa":    updated,
		"DELETE /api/v1/fleet/devices/dev-aaa": "204",
	})
	out, code := runFleet(t, "", fleetFlags(srv.URL, "fleet", "devices", "list")...)
	for _, want := range []string{"ID", "AGENT", "BINDING", "ENROLLMENT", "RING", "OS", "ENROLLED", "REV", "dev-aaa", "fleet-devices", "laptop-1", "0123456789abcdef0123456789abcdef", "2h ago", "canary"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("list %d missing %q:\n%s", code, want, out)
		}
	}
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) > 0 && f[0] == "dev-bbb" && (f[1] != "-" || f[2] != "-" || f[3] != "-" || f[4] != "-" || f[6] != "-") {
			t.Fatalf("empty values must show a dash, not a made-up value: %q", line)
		}
	}
	out, code = runFleet(t, "", fleetFlags(srv.URL, "fleet", "devices", "get", "dev-aaa")...)
	for _, want := range []string{"Enrolled device dev-aaa (revision 2)", "Rollout:    q1", "State:      pending", "Agent:      fleet-devices", "Binding:    laptop-1", "Enrollment: 0123456789abcdef0123456789abcdef",
		"checked by AIPlex", "reported by the device", "reported by the developer", "reason EXCHANGE_NOT_FOUND", "EXCHANGE_NOT_FOUND: no usage record for this request ID is visible yet", "not observed yet", "(not required)"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("get %d missing %q:\n%s", code, want, out)
		}
	}
	out, code = runFleet(t, "", fleetFlags(srv.URL, "-o", "json", "fleet", "devices", "get", "dev-aaa")...)
	var d struct {
		RolloutID string `json:"rollout_id"`
		Device    struct{ Revision uint64 }
		Report    fleet.DeviceReport
	}
	if err := json.Unmarshal([]byte(out), &d); code != 0 || err != nil || d.RolloutID != "q1" || d.Device.Revision != 2 || len(d.Report.Evidence) != 4 {
		t.Fatalf("json get %d %v:\n%s", code, err, out)
	}
	// enroll
	srv2 := newFleetServer(t, map[string]string{"POST /api/v1/fleet/devices": fleetDeviceRecord(t, 1)})
	out, code = runFleet(t, "", fleetFlags(srv2.URL, "fleet", "devices", "enroll", "--agent", "fleet-devices", "--binding", "laptop-1", "--ring", "canary", "--os", "macos")...)
	posts := srv2.callsTo("POST", "/api/v1/fleet/devices")
	if code != 0 || len(posts) != 1 || !strings.Contains(posts[0].body, `"agent":"fleet-devices"`) || !strings.Contains(posts[0].body, `"binding":"laptop-1"`) || strings.Contains(posts[0].body, "principal") || !strings.Contains(out, "Enrolled device dev-aaa") {
		t.Fatalf("enroll %d:\n%s", code, out)
	}
	for _, missing := range [][]string{{"--ring", "canary", "--os", "macos", "--binding", "b"}, {"--ring", "canary", "--os", "macos", "--agent", "a"}} {
		if out, code = runFleet(t, "", fleetFlags(srv2.URL, append([]string{"fleet", "devices", "enroll"}, missing...)...)...); code != 2 {
			t.Fatalf("enroll without --agent or --binding %d:\n%s", code, out)
		}
	}
	// update merges the flags into the current ring and OS, at the revision read.
	srv.calls = nil
	out, code = runFleet(t, "", fleetFlags(srv.URL, "fleet", "devices", "update", "dev-aaa", "--ring", "broad")...)
	puts := srv.callsTo("PUT", "/api/v1/fleet/devices/dev-aaa")
	if code != 0 || len(puts) != 1 || puts[0].ifMatch != "2" || puts[0].body != `{"ring":"broad","os":"macos"}` || !strings.Contains(out, "Updated device dev-aaa") {
		t.Fatalf("update %d %+v:\n%s", code, puts, out)
	}
	if out, code = runFleet(t, "", fleetFlags(srv.URL, "fleet", "devices", "update", "dev-aaa")...); code != 2 {
		t.Fatalf("update with nothing to change %d:\n%s", code, out)
	}
	// delete
	srv.calls = nil
	if out, code = runFleet(t, "", fleetFlags(srv.URL, "fleet", "devices", "delete", "dev-aaa")...); code != 2 || srv.sent("DELETE") {
		t.Fatalf("delete without --yes %d:\n%s", code, out)
	}
	out, code = runFleet(t, "", fleetFlags(srv.URL, "fleet", "devices", "delete", "dev-aaa", "--yes")...)
	dels := srv.callsTo("DELETE", "/api/v1/fleet/devices/dev-aaa")
	if code != 0 || len(dels) != 1 || dels[0].ifMatch != "2" {
		t.Fatalf("delete %d:\n%s", code, out)
	}
}
