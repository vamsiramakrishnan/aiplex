package main

import (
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

// ringServer is a fake ring store: one ring that GET, PUT and DELETE act on,
// with the revision and the retired flag, and the delete rules of the API
// (not retired is refused, then deleted).
type ringServer struct {
	URL      string
	mu       sync.Mutex
	ring     fleet.Ring
	revision uint64
	deleted  bool
	calls    []fleetCall
}

func newRingServer(t *testing.T, ring fleet.Ring, rev uint64) *ringServer {
	t.Helper()
	rs := &ringServer{ring: ring, revision: rev}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		rs.mu.Lock()
		defer rs.mu.Unlock()
		rs.calls = append(rs.calls, fleetCall{r.Method, r.URL.Path, r.Header.Get("If-Match"), "", string(raw)})
		w.Header().Set("Content-Type", "application/json")
		rec := func() string { return fleetRecord(t, fleet.KindRing, rs.ring.ID, rs.revision, rs.ring) }
		fail := func(status int, body string) { w.WriteHeader(status); _, _ = w.Write([]byte(body)) }
		if r.URL.Path != "/api/v1/fleet/rings/canary" || rs.deleted {
			fail(404, `{"code":"NOT_FOUND","message":"nope"}`)
			return
		}
		switch r.Method {
		case http.MethodGet:
			_, _ = w.Write([]byte(rec()))
		case http.MethodPut:
			if r.Header.Get("If-Match") != fleetRev(rs.revision) {
				fail(409, `{"code":"REVISION_CONFLICT","message":"the ring changed"}`)
				return
			}
			var next fleet.Ring
			if err := json.Unmarshal(raw, &next); err != nil {
				fail(400, `{"code":"INVALID_SPEC","message":"bad"}`)
				return
			}
			rs.ring = next
			rs.revision++
			_, _ = w.Write([]byte(rec()))
		case http.MethodDelete:
			if !rs.ring.Retired {
				fail(409, `{"code":"FLEET_RING_NOT_RETIRED","message":"retire the ring before deleting it","details":{"ring":"canary"}}`)
				return
			}
			rs.deleted = true
			w.WriteHeader(204)
		}
	}))
	t.Cleanup(srv.Close)
	rs.URL = srv.URL
	return rs
}

func (rs *ringServer) puts() []fleetCall {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	var out []fleetCall
	for _, c := range rs.calls {
		if c.method == http.MethodPut {
			out = append(out, c)
		}
	}
	return out
}

func TestFleetRingRetireThenDelete(t *testing.T) {
	rs := newRingServer(t, canaryRing, 3)
	// A ring that is not retired cannot be deleted, and the refusal names the
	// next command.
	out, code := runFleet(t, "", fleetFlags(rs.URL, "fleet", "rings", "delete", "canary", "--yes")...)
	if code != 5 || !strings.Contains(out, "Run: aiplex fleet rings retire canary") || !strings.Contains(out, "(FLEET_RING_NOT_RETIRED)") {
		t.Fatalf("delete before retire %d:\n%s", code, out)
	}
	out, code = runFleet(t, "", fleetFlags(rs.URL, "fleet", "rings", "get", "canary")...)
	if code != 0 || !strings.Contains(out, "State:       active") {
		t.Fatalf("get %d:\n%s", code, out)
	}
	// retire reads the ring and writes it back at the revision read.
	out, code = runFleet(t, "", fleetFlags(rs.URL, "fleet", "rings", "retire", "canary")...)
	puts := rs.puts()
	if code != 0 || len(puts) != 1 || puts[0].ifMatch != "3" || !strings.Contains(puts[0].body, `"retired":true`) || !strings.Contains(puts[0].body, `"id":"canary"`) ||
		!strings.Contains(out, "Fleet ring canary retired (revision 4)") || !strings.Contains(out, "read just before the write") || !strings.Contains(out, "Next: aiplex fleet rings delete canary") {
		t.Fatalf("retire %d %+v:\n%s", code, puts, out)
	}
	// list and get show the retired state.
	out, code = runFleet(t, "", fleetFlags(rs.URL, "fleet", "rings", "get", "canary")...)
	if code != 0 || !strings.Contains(out, "State:       retired: new rollouts, enrollments and device moves are refused") || !strings.Contains(out, "fleet rings reinstate canary") {
		t.Fatalf("get after retire %d:\n%s", code, out)
	}
	// Retiring again changes nothing and writes nothing.
	out, code = runFleet(t, "", fleetFlags(rs.URL, "fleet", "rings", "retire", "canary")...)
	if code != 0 || len(rs.puts()) != 1 || !strings.Contains(out, "already retired") {
		t.Fatalf("retire twice %d:\n%s", code, out)
	}
	// delete carries the revision it read.
	out, code = runFleet(t, "", fleetFlags(rs.URL, "fleet", "rings", "delete", "canary", "--yes")...)
	var del fleetCall
	for _, c := range rs.calls {
		if c.method == http.MethodDelete {
			del = c
		}
	}
	if code != 0 || del.ifMatch != "4" || !strings.Contains(out, "Deleted fleet ring canary") {
		t.Fatalf("delete after retire %d %+v:\n%s", code, del, out)
	}
}

func TestFleetRingReinstateAndExpectedRevision(t *testing.T) {
	retired := canaryRing
	retired.Retired = true
	rs := newRingServer(t, retired, 7)
	// A stale pinned revision is a conflict, and nothing is written.
	out, code := runFleet(t, "", fleetFlags(rs.URL, "fleet", "rings", "reinstate", "canary", "--expected-revision", "6")...)
	if code != 5 || rs.revision != 7 || !rs.ring.Retired {
		t.Fatalf("stale reinstate %d:\n%s", code, out)
	}
	if out, code = runFleet(t, "", fleetFlags(rs.URL, "fleet", "rings", "reinstate", "canary", "--expected-revision", "0")...); code != 2 {
		t.Fatalf("zero revision %d:\n%s", code, out)
	}
	out, code = runFleet(t, "", fleetFlags(rs.URL, "fleet", "rings", "reinstate", "canary", "--expected-revision", "7")...)
	puts := rs.puts()
	last := puts[len(puts)-1]
	if code != 0 || last.ifMatch != "7" || strings.Contains(last.body, "retired") || !strings.Contains(out, "Fleet ring canary reinstated (revision 8)") || !strings.Contains(out, "pinned") {
		t.Fatalf("reinstate %d %+v:\n%s", code, last, out)
	}
	out, code = runFleet(t, "", fleetFlags(rs.URL, "fleet", "rings", "reinstate", "canary")...)
	if code != 0 || !strings.Contains(out, "already reinstated") {
		t.Fatalf("reinstate twice %d:\n%s", code, out)
	}
}

func TestFleetRingsListShowsRetired(t *testing.T) {
	old := fleet.Ring{ID: "old", Retired: true}
	srv := newFleetServer(t, map[string]string{"GET /api/v1/fleet/rings": "[" + fleetRecord(t, fleet.KindRing, "canary", 3, canaryRing) + "," + fleetRecord(t, fleet.KindRing, "old", 2, old) + "]"})
	out, code := runFleet(t, "", fleetFlags(srv.URL, "fleet", "rings", "list")...)
	if code != 0 || !strings.Contains(out, "STATE") {
		t.Fatalf("list %d:\n%s", code, out)
	}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) > 2 && f[0] == "old" && !strings.Contains(line, "retired") {
			t.Fatalf("retired ring not shown retired: %q", line)
		}
		if len(f) > 2 && f[0] == "canary" && !strings.Contains(line, "active") {
			t.Fatalf("ring not shown active: %q", line)
		}
	}
	// delete's help states what the API requires.
	out, code = runFleet(t, "", "fleet", "rings", "delete", "--help")
	for _, want := range []string{"retired", "any state", "completed and rolled-back"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("delete help missing %q:\n%s", want, out)
		}
	}
}

func preparingRollout() fleet.Rollout {
	ro := testRollout()
	ro.Status = &fleet.RolloutStatus{State: fleet.StatePreparing, Decisions: []fleet.Decision{
		{Action: fleet.ActionCreate, ToState: fleet.StatePreparing, PrincipalID: "admin-1", At: time.Now().Add(-time.Minute), Reason: "start"}}}
	return ro
}

func TestFleetPreparingRolloutIsExplained(t *testing.T) {
	ro := preparingRollout()
	rep := fleet.RolloutReport{RolloutID: "q1", Revision: 1, State: fleet.StatePreparing, Stage: 0, AccessPoint: "eng", GeneratedAt: time.Now(),
		Rings: []fleet.RingReport{{Ring: "canary"}, {Ring: "broad"}, {Ring: "all"}}}
	srv := newFleetServer(t, map[string]string{
		"GET /api/v1/fleet/rollouts":           "[" + fleetRecord(t, fleet.KindRollout, "q1", 1, ro) + "]",
		"GET /api/v1/fleet/rollouts/q1":        fleetRecord(t, fleet.KindRollout, "q1", 1, ro),
		"GET /api/v1/fleet/rollouts/q1/status": mustJSON(t, rep),
	})
	out, code := runFleet(t, "", fleetFlags(srv.URL, "fleet", "rollouts", "list")...)
	if code != 0 || !strings.Contains(out, "preparing") {
		t.Fatalf("list %d:\n%s", code, out)
	}
	for _, args := range [][]string{{"fleet", "rollouts", "get", "q1"}, {"fleet", "rollouts", "status", "q1"}} {
		out, code = runFleet(t, "", fleetFlags(srv.URL, args...)...)
		for _, want := range []string{
			"preparing: the rollout's ring claims are not all verified yet. No device targets it and no gate is evaluated.",
			"Repeat the same create to finish it: aiplex fleet rollouts create q1 -f rollout.yaml",
			"Or delete it: aiplex fleet rollouts delete q1",
		} {
			if code != 0 || !strings.Contains(out, want) {
				t.Fatalf("%v %d missing %q:\n%s", args, code, want, out)
			}
		}
	}
}

func TestFleetRolloutCreateResumesAPreparingRollout(t *testing.T) {
	ro := preparingRollout()
	spec := testRollout()
	spec.Status = nil
	file := filepath.Join(t.TempDir(), "rollout.json")
	if err := os.WriteFile(file, []byte(mustJSON(t, spec)), 0o600); err != nil {
		t.Fatal(err)
	}
	active := testRollout()
	srv := newFleetServer(t, map[string]string{
		"GET /api/v1/fleet/rollouts/q1": fleetRecord(t, fleet.KindRollout, "q1", 1, ro),
		"PUT /api/v1/fleet/rollouts/q1": fleetRecord(t, fleet.KindRollout, "q1", 2, active),
	})
	out, code := runFleet(t, "", fleetFlags(srv.URL, "fleet", "rollouts", "create", "q1", "-f", file)...)
	puts := srv.callsTo("PUT", "/api/v1/fleet/rollouts/q1")
	if code != 0 || len(puts) != 1 || puts[0].ifMatch != "0" || !strings.Contains(out, "still preparing from an earlier attempt. If this file has the same specification, this create resumes it") || !strings.Contains(out, "Finished fleet rollout q1 (revision 2)") {
		t.Fatalf("resume %d %+v:\n%s", code, puts, out)
	}
	// An active rollout is still refused before any write.
	srv2 := newFleetServer(t, map[string]string{"GET /api/v1/fleet/rollouts/q1": fleetRecord(t, fleet.KindRollout, "q1", 2, active)})
	out, code = runFleet(t, "", fleetFlags(srv2.URL, "fleet", "rollouts", "create", "q1", "-f", file)...)
	if code != 5 || srv2.sent("PUT") || !strings.Contains(out, "already exists (revision 2)") {
		t.Fatalf("create over an active rollout %d:\n%s", code, out)
	}
	// A refused resume explains itself.
	srv3 := newFleetServer(t, map[string]string{
		"GET /api/v1/fleet/rollouts/q1": fleetRecord(t, fleet.KindRollout, "q1", 1, ro),
		"PUT /api/v1/fleet/rollouts/q1": `ERR 409 {"code":"FLEET_ROLLOUT_INTERRUPTED","message":"could not finish","details":{"rollout":"q1"}}`,
	})
	out, code = runFleet(t, "", fleetFlags(srv3.URL, "fleet", "rollouts", "create", "q1", "-f", file)...)
	if code != 5 || !strings.Contains(out, "Repeat the same create to resume it") {
		t.Fatalf("interrupted %d:\n%s", code, out)
	}
	// The decisions list shows the activate decision.
	act := testRollout()
	act.Status.Decisions = []fleet.Decision{
		{Action: fleet.ActionCreate, ToState: fleet.StatePreparing, PrincipalID: "admin-1", At: time.Now().Add(-time.Hour), Reason: "start"},
		{Action: fleet.ActionActivate, FromState: fleet.StatePreparing, ToState: fleet.StateActive, PrincipalID: "admin-1", At: time.Now().Add(-time.Minute), Reason: "claims verified"},
	}
	srv4 := newFleetServer(t, map[string]string{"GET /api/v1/fleet/rollouts/q1": fleetRecord(t, fleet.KindRollout, "q1", 2, act)})
	out, code = runFleet(t, "", fleetFlags(srv4.URL, "fleet", "rollouts", "get", "q1")...)
	if code != 0 || !strings.Contains(out, "activate") || !strings.Contains(out, "preparing 0") || !strings.Contains(out, "active 0") {
		t.Fatalf("decisions %d:\n%s", code, out)
	}
}

func TestFleetRolloutShowsItsContentPolicy(t *testing.T) {
	generic := testRollout()
	named := testRollout()
	named.ContentPolicy = &fleet.ContentPolicyRule{Hook: "pii-guard/model-armor", PolicyRevision: 4, Phase: "request", Rule: "sdp_match"}
	srv := newFleetServer(t, map[string]string{
		"GET /api/v1/fleet/rollouts/generic": fleetRecord(t, fleet.KindRollout, "generic", 3, generic),
		"GET /api/v1/fleet/rollouts/named":   fleetRecord(t, fleet.KindRollout, "named", 3, named),
	})
	out, code := runFleet(t, "", fleetFlags(srv.URL, "fleet", "rollouts", "get", "generic")...)
	if code != 0 || !strings.Contains(out, "Rehearsal:    generic rehearsal: a managed hook denied the exchange") {
		t.Fatalf("generic %d:\n%s", code, out)
	}
	out, code = runFleet(t, "", fleetFlags(srv.URL, "fleet", "rollouts", "get", "named")...)
	if code != 0 || !strings.Contains(out, "named content-policy rule: sdp_match from hook pii-guard/model-armor, policy revision 4, request phase") {
		t.Fatalf("named %d:\n%s", code, out)
	}
	// A specification file may carry content_policy, and it is sent as given.
	spec := named
	spec.Status = nil
	file := filepath.Join(t.TempDir(), "named.json")
	if err := os.WriteFile(file, []byte(mustJSON(t, spec)), 0o600); err != nil {
		t.Fatal(err)
	}
	srv2 := newFleetServer(t, map[string]string{"PUT /api/v1/fleet/rollouts/q1": fleetRecord(t, fleet.KindRollout, "q1", 2, named)})
	spec.ID = "q1"
	_ = os.WriteFile(file, []byte(mustJSON(t, spec)), 0o600)
	out, code = runFleet(t, "", fleetFlags(srv2.URL, "fleet", "rollouts", "create", "q1", "-f", file)...)
	puts := srv2.callsTo("PUT", "/api/v1/fleet/rollouts/q1")
	if code != 0 || len(puts) != 1 || !strings.Contains(puts[0].body, `"content_policy":{"hook":"pii-guard/model-armor","policy_revision":4,"phase":"request","rule":"sdp_match"}`) {
		t.Fatalf("create %d %+v:\n%s", code, puts, out)
	}
	out, code = runFleet(t, "", "fleet", "rollouts", "create", "--help")
	if code != 0 || !strings.Contains(out, "content_policy") || !strings.Contains(out, "sdp_match") {
		t.Fatalf("create help %d:\n%s", code, out)
	}
}

func TestFleetEvidenceRendersTheClaimAndEveryReason(t *testing.T) {
	obs := time.Now().Add(-time.Minute)
	named := testRollout()
	named.ContentPolicy = &fleet.ContentPolicyRule{Hook: "pii-guard/model-armor", PolicyRevision: 4, Phase: "response", Rule: "sdp_match"}
	ev := func(reason, claim, hook string, outcome string) fleet.EvidenceStatus {
		return fleet.EvidenceStatus{Kind: fleet.EvidenceContentPolicy, Required: true, State: fleet.StateVerified, Outcome: outcome, Reason: reason, Claim: claim, Hook: hook, ObservedAt: &obs, Verification: fleet.VerifiedByAIPlex}
	}
	// Device get: a generic claim names the hook and nothing else.
	detail := func(e fleet.EvidenceStatus) string {
		return mustJSON(t, map[string]any{"device": json.RawMessage(fleetDeviceRecord(t, 2)), "rollout_id": "q1",
			"report": fleet.DeviceReport{DeviceID: "dev-aaa", Ring: "canary", OS: "macos", Targeted: true, State: fleet.StateVerified, LastSeenAt: &obs, Evidence: []fleet.EvidenceStatus{e}}})
	}
	srv := newFleetServer(t, map[string]string{"GET /api/v1/fleet/devices/dev-aaa": detail(ev("", fleet.ClaimHookDenied, "pii-guard/size", fleet.OutcomeEnforced)), "GET /api/v1/fleet/rollouts/q1": fleetRecord(t, fleet.KindRollout, "q1", 3, named)})
	out, code := runFleet(t, "", fleetFlags(srv.URL, "fleet", "devices", "get", "dev-aaa")...)
	if code != 0 || !strings.Contains(out, "a managed hook denied the exchange (hook pii-guard/size); it does not say which policy, rule or reason") || strings.Contains(out, "named rule matched") {
		t.Fatalf("hook_denied %d:\n%s", code, out)
	}
	// A matched rule is rendered from the rollout's content_policy.
	srv = newFleetServer(t, map[string]string{"GET /api/v1/fleet/devices/dev-aaa": detail(ev("", fleet.ClaimRuleMatched, "pii-guard/model-armor", fleet.OutcomeEnforced)), "GET /api/v1/fleet/rollouts/q1": fleetRecord(t, fleet.KindRollout, "q1", 3, named)})
	out, code = runFleet(t, "", fleetFlags(srv.URL, "fleet", "devices", "get", "dev-aaa")...)
	if code != 0 || !strings.Contains(out, "the named rule matched: named content-policy rule: sdp_match from hook pii-guard/model-armor, policy revision 4, response phase") || strings.Contains(out, "a managed hook denied the exchange") {
		t.Fatalf("rule_matched %d:\n%s", code, out)
	}
	// The rule cannot be read: the claim is still shown, without a made-up rule.
	srv = newFleetServer(t, map[string]string{"GET /api/v1/fleet/devices/dev-aaa": detail(ev("", fleet.ClaimRuleMatched, "pii-guard/model-armor", fleet.OutcomeEnforced))})
	out, code = runFleet(t, "", fleetFlags(srv.URL, "fleet", "devices", "get", "dev-aaa")...)
	if code != 0 || !strings.Contains(out, "the rollout's named content-policy rule matched (hook pii-guard/model-armor)") {
		t.Fatalf("rule_matched, rollout unreadable %d:\n%s", code, out)
	}
	// Every reason code has a plain explanation in device get and status.
	reasons := []string{fleet.ReasonHookResultMissing, fleet.ReasonUnrelatedDeny, fleet.ReasonPolicyRevisionUnknown, fleet.ReasonPolicyRevisionMismatch,
		fleet.ReasonHookNotDecided, fleet.ReasonMultipleAttempts, fleet.ReasonExchangeAmbiguous, fleet.ReasonExchangeNotFound, fleet.ReasonExchangeNotManaged,
		fleet.ReasonWrongPlane, fleet.ReasonWrongAccessPoint, fleet.ReasonExchangeNotCompleted, fleet.ReasonPolicyNotEnforced,
		fleet.ReasonPartialDelivery}
	for _, reason := range reasons {
		if fleetReasonText(reason) == "" {
			t.Fatalf("reason %s has no explanation", reason)
		}
		srv = newFleetServer(t, map[string]string{"GET /api/v1/fleet/devices/dev-aaa": detail(ev(reason, "", "", fleet.OutcomeUnverified))})
		out, code = runFleet(t, "", fleetFlags(srv.URL, "fleet", "devices", "get", "dev-aaa")...)
		if code != 0 || !strings.Contains(out, "reason "+reason) || !strings.Contains(out, reason+": "+fleetReasonText(reason)) {
			t.Fatalf("device get %s %d:\n%s", reason, code, out)
		}
	}
	if fleetReasonText("SOMETHING_NEW") != "" {
		t.Fatal("an unknown reason must not get an explanation")
	}
	// Rollout status lists the evidence notes under the devices table.
	rep := fleetReport(t)
	rep.Devices = []fleet.DeviceReport{{DeviceID: "dev-aaa", Ring: "canary", OS: "macos", Targeted: true, State: fleet.StateVerified, Evidence: []fleet.EvidenceStatus{
		ev("", fleet.ClaimRuleMatched, "pii-guard/model-armor", fleet.OutcomeEnforced)}},
		{DeviceID: "dev-bbb", Ring: "canary", OS: "linux", Targeted: true, State: fleet.StatePending, Evidence: []fleet.EvidenceStatus{
			ev(fleet.ReasonUnrelatedDeny, "", "", fleet.OutcomeUnverified)}},
		{DeviceID: "dev-ccc", Ring: "canary", OS: "linux", Targeted: true, State: fleet.StateVerified, Evidence: []fleet.EvidenceStatus{
			ev("", fleet.ClaimHookDenied, "pii-guard/size", fleet.OutcomeEnforced)}}}
	srv = newFleetServer(t, map[string]string{"GET /api/v1/fleet/rollouts/q1/status": mustJSON(t, rep), "GET /api/v1/fleet/rollouts/q1": fleetRecord(t, fleet.KindRollout, "q1", 3, named)})
	out, code = runFleet(t, "", fleetFlags(srv.URL, "fleet", "rollouts", "status", "q1")...)
	for _, want := range []string{
		"Rehearsal:    named content-policy rule: sdp_match from hook pii-guard/model-armor, policy revision 4, response phase",
		"Evidence notes",
		"dev-aaa content_policy: the named rule matched: named content-policy rule: sdp_match",
		"dev-bbb content_policy: UNRELATED_DENY: a different hook, phase or rule denied the exchange",
		"dev-ccc content_policy: a managed hook denied the exchange (hook pii-guard/size)",
	} {
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("status %d missing %q:\n%s", code, want, out)
		}
	}
	// With the rollout unreadable the status still prints and the rehearsal is
	// described as generic only when the rollout is known not to name a rule.
	srv = newFleetServer(t, map[string]string{"GET /api/v1/fleet/rollouts/q1/status": mustJSON(t, rep)})
	if out, code = runFleet(t, "", fleetFlags(srv.URL, "fleet", "rollouts", "status", "q1")...); code != 0 {
		t.Fatalf("status without rollout %d:\n%s", code, out)
	}
}

func TestFleetReportContentPolicyExplainsTheReason(t *testing.T) {
	fleetDeviceEnv(t)
	writeFleetFileForTest(t)
	srv := pollingExplanationServer(t, 0, mustJSON(t, fleet.ReceiptResult{DeviceID: "dev-aaa", Kind: fleet.EvidenceContentPolicy, Applied: true, Outcome: fleet.OutcomeUnverified, Reason: fleet.ReasonPolicyRevisionMismatch}))
	out, code := runFleet(t, "", "--url", srv.URL, "fleet", "report", "content-policy", "--request-id", "req-1")
	if code != 0 || !strings.Contains(out, "Reason:  POLICY_REVISION_MISMATCH") || !strings.Contains(out, "the named hook ran at a different policy revision than the rollout names") || strings.Contains(out, "Claim:") {
		t.Fatalf("%d:\n%s", code, out)
	}
	srv = pollingExplanationServer(t, 0, mustJSON(t, fleet.ReceiptResult{DeviceID: "dev-aaa", Kind: fleet.EvidenceContentPolicy, Applied: true, Outcome: fleet.OutcomeEnforced}))
	out, code = runFleet(t, "", "--url", srv.URL, "fleet", "report", "content-policy", "--request-id", "req-2")
	if code != 0 || !strings.Contains(out, "Claim:   a managed hook denied the exchange.") {
		t.Fatalf("enforced %d:\n%s", code, out)
	}
	srv = pollingExplanationServer(t, 0, mustJSON(t, fleet.ReceiptResult{DeviceID: "dev-aaa", Kind: fleet.EvidenceContentPolicy, Applied: true, Outcome: fleet.OutcomeEnforced, Claim: fleet.ClaimRuleMatched, Hook: "dlp/armor"}))
	out, code = runFleet(t, "", "--url", srv.URL, "fleet", "report", "content-policy", "--request-id", "req-3")
	if code != 0 || !strings.Contains(out, "Claim:   the rollout's named content-policy rule matched (hook dlp/armor).") || strings.Contains(out, "denied the exchange") {
		t.Fatalf("rule matched %d:\n%s", code, out)
	}
	srv = pollingExplanationServer(t, 0, mustJSON(t, fleet.ReceiptResult{DeviceID: "dev-aaa", Kind: fleet.EvidenceContentPolicy, Applied: true, Outcome: fleet.OutcomeEnforced, Claim: fleet.ClaimHookDenied, Hook: "p/size"}))
	out, code = runFleet(t, "", "--url", srv.URL, "fleet", "report", "content-policy", "--request-id", "req-4")
	if code != 0 || !strings.Contains(out, "Claim:   a managed hook denied the exchange (hook p/size); it does not say which policy, rule or reason") || strings.Contains(out, "rule matched") {
		t.Fatalf("hook denied %d:\n%s", code, out)
	}
}
