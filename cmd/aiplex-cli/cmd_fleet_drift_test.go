package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/fleet"
	"github.com/vamsiramakrishnan/aiplex/pkg/mdm"
)

func driftFixture() fleet.RolloutReport {
	ro := testRollout()
	first, second, later := fleet.DeviceID("ta", "one"), fleet.DeviceID("ta", "two"), fleet.DeviceID("ta", "later")
	now := time.Now().UTC()
	good := fleet.Evidence{LastSeenAt: &now, Files: &fleet.FilesEvidence{Digest: ro.Bundles[0].Digest, Observation: fleet.Observation{Outcome: fleet.OutcomeConverged, ObservedAt: now}}, SignIn: &fleet.SignInEvidence{PrincipalID: "private-principal", Observation: fleet.Observation{Outcome: fleet.OutcomeSignedIn, ObservedAt: now}}}
	old := good
	old.Files = &fleet.FilesEvidence{Digest: ro.Bundles[0].PreviousDigest, Observation: fleet.Observation{Outcome: fleet.OutcomeConverged, ObservedAt: now}}
	return fleet.Evaluate(ro, 42, map[string]fleet.Ring{"canary": canaryRing, "broad": {ID: "broad", Gate: canaryRing.Gate}, "all": {ID: "all", Gate: canaryRing.Gate}},
		[]fleet.Device{{ID: first, Ring: "canary", OS: "macos"}, {ID: second, Ring: "broad", OS: "macos"}, {ID: later, Ring: "all", OS: "linux"}},
		map[string]fleet.Evidence{first: good, second: old}, now)
}

func TestFleetDriftReadOnlyAndCheckScope(t *testing.T) {
	rep := driftFixture()
	const route = "GET /api/v1/fleet/rollouts/q1/status"
	srv := newFleetServer(t, map[string]string{route: mustJSON(t, rep), "GET /api/v1/fleet/rollouts/q1": fleetRecord(t, fleet.KindRollout, "q1", 42, testRollout())})
	run := func(args ...string) (string, int) {
		return runFleet(t, "", fleetFlags(srv.URL, append([]string{"fleet", "rollouts", "drift", "q1"}, args...)...)...)
	}
	out, code := run("-o", "json")
	var p fleetDriftPlan
	if code != 0 || json.Unmarshal([]byte(out), &p) != nil || strings.Contains(out, "private-principal") || p.OK || p.Targeted != 2 || p.Verified != 1 || p.Revision != 42 || p.Actions[fleet.DeployBundle] != 1 || len(p.Devices) != 1 || p.Devices[0].ExpectedDigest != strings.Repeat("a", 64) || p.Devices[0].BaselineDigest != strings.Repeat("b", 64) {
		t.Fatalf("%d: %s", code, out)
	}
	for _, tc := range []struct {
		flags []string
		exit  int
		want  string
	}{
		{[]string{"--ring", "canary", "--check"}, 0, "1 of 1 targets verified"},
		{[]string{"--ring", "all", "--check"}, 5, "0 of 0 targets verified"},
		{[]string{"--ring", "other"}, 2, "outside this rollout"},
		{[]string{"--os", "linux", "--check"}, 5, "0 of 0 targets verified"},
		{[]string{"--action", "resolve_conflict", "--check"}, 5, "Showing 0 of 1 unresolved"},
		{[]string{"--action", "bad"}, 2, "unknown action"},
		{[]string{"--os", "not-an-os"}, 2, "valid rollout"},
		{[]string{"-o", "wide"}, 0, strings.Repeat("b", 64)},
		{[]string{"-o", "yaml"}, 0, "baseline_digest:"},
	} {
		if out, code := run(tc.flags...); code != tc.exit || !strings.Contains(out, tc.want) {
			t.Errorf("%v got %d %s", tc.flags, code, out)
		}
	}
	if srv.sent("POST") || srv.sent("PUT") || srv.sent("DELETE") {
		t.Fatal("drift must never write")
	}
}

func TestFleetDriftFailsClosed(t *testing.T) {
	rep := driftFixture()
	rep.Truncated = true
	p, err := planFleetDrift(&rep, "", "", "")
	if err != nil || p.OK || p.Actions[fleet.Hold] != 1 || p.Devices[0].BaselineDigest != "" {
		t.Fatalf("partial plan %+v %v", p, err)
	}
	if p, err := planFleetDrift(&rep, "canary", "", ""); err != nil || p.OK {
		t.Fatalf("clean subset on partial scan %+v %v", p, err)
	}
	rep.Truncated = false
	rep.Devices[1].NextAction = ""
	if p, err := planFleetDrift(&rep, "", "", ""); err != nil || p.Actions[fleet.Investigate] != 1 {
		t.Fatalf("older server %+v %v", p, err)
	}
	rep.Devices[1].NextAction = fleet.DeployBundle
	rep.Devices[1].ExpectedDigest = "untrusted"
	if _, err := planFleetDrift(&rep, "", "", ""); err == nil {
		t.Fatal("untrusted digest in plan")
	}
	rep = driftFixture()
	rep.Devices = rep.Devices[:1]
	if _, err := planFleetDrift(&rep, "canary", "", ""); err == nil {
		t.Fatal("incomplete device list passed")
	}
	srv := newFleetServer(t, map[string]string{"GET /api/v1/fleet/rollouts/q1/status": `{"rollout_id":"q1"}`})
	if out, code := runFleet(t, "", fleetFlags(srv.URL, "fleet", "rollouts", "drift", "q1", "--check")...); code == 0 || !strings.Contains(out, "truncation flag") {
		t.Fatalf("absent truncation flag %d %s", code, out)
	}
}

// Use a foreign OS so even a broken digest check cannot modify a workstation.
func TestMDMDigestPinsBeforeReconcile(t *testing.T) {
	osName, path := "linux", "/etc/aiplex/config.json"
	if fleetLocalOS() == "linux" {
		osName, path = "macos", "/Library/Application Support/aiplex/config.json"
	}
	enroll := func(content string) mdm.Enrollment {
		return mdm.Enrollment{Version: "v1", OS: osName, Files: []mdm.ManagedFile{{Path: path, Content: content}}}
	}
	desired, previous := enroll("approved"), enroll("baseline")
	target, prior := mdm.Digest(desired), mdm.Digest(previous)
	one := mustJSON(t, desired)
	two := mustJSON(t, map[string]any{"version": "transition-v1", "desired": desired, "previous": previous})
	for _, verb := range []string{"plan", "apply", "verify"} {
		for _, tc := range []struct {
			body  string
			flags []string
			code  int
			want  string
		}{
			{one, []string{"--expect-digest", ""}, 2, "--expect-digest"},
			{one, []string{"--expect-digest", prior}, 5, "Nothing changed"},
			{one, []string{"--expect-digest", target, "--expect-previous-digest", prior}, 2, "requires a transition"},
			{two, []string{"--expect-digest", target}, 2, "--expect-previous-digest"},
			{two, []string{"--expect-digest", target, "--expect-previous-digest", target}, 5, "Nothing changed"},
			{two, []string{"--expect-digest", target, "--expect-previous-digest", prior}, 1, mdm.ErrWrongOS.Error()},
			{one, []string{"--expect-digest", target}, 1, mdm.ErrWrongOS.Error()},
		} {
			out, code := runFleet(t, tc.body, append([]string{"mdm", verb, "--bundle", "-"}, tc.flags...)...)
			if code != tc.code || !strings.Contains(out, tc.want) {
				t.Errorf("%s %v: %d %s", verb, tc.flags, code, out)
			}
		}
	}
}

func TestFleetDriftRejectsStaleOrUnpinnedAdvice(t *testing.T) {
	for _, changed := range []string{"revision", "pause", "stage", "digest", "missing-baseline", "rollback", "conflict", "duplicate-files", "missing-files", "other-ap"} {
		t.Run(changed, func(t *testing.T) {
			rep, ro := driftFixture(), testRollout()
			switch changed {
			case "revision":
				rep.Revision++
			case "pause":
				ro.Status.State = fleet.StatePaused
			case "stage":
				ro.Status.Stage = 0
			case "digest":
				rep.Devices[1].ExpectedDigest = strings.Repeat("c", 64)
			case "missing-baseline":
				rep.Devices[1].BaselineDigest = ""
			case "rollback":
				ro.Status.State = fleet.StateRollingBack
			case "conflict":
				rep.Devices[1].State = fleet.StateConflict
			case "duplicate-files":
				rep.Devices[1].Evidence = append(rep.Devices[1].Evidence, rep.Devices[1].Evidence[0])
			case "missing-files":
				rep.Devices[1].Evidence = nil
			case "other-ap":
				rep.AccessPoint = "other"
			}
			srv := newFleetServer(t, map[string]string{
				"GET /api/v1/fleet/rollouts/q1/status": mustJSON(t, rep),
				"GET /api/v1/fleet/rollouts/q1":        fleetRecord(t, fleet.KindRollout, "q1", 42, ro),
			})
			out, code := runFleet(t, "", fleetFlags(srv.URL, "fleet", "rollouts", "drift", "q1", "-o", "json")...)
			if code == 0 || strings.Contains(out, "deploy_bundle") || strings.Contains(out, "expected_digest") {
				t.Fatalf("unsafe advice %d %s", code, out)
			}
		})
	}
}

func TestFleetDriftPreviewPreservesStaleExchangeStatus(t *testing.T) {
	rep := driftFixture()
	d := &rep.Devices[1]
	d.State = fleet.StateStale
	markStale := func(kind fleet.EvidenceKind) {
		for i := range d.Evidence {
			if d.Evidence[i].Kind == kind {
				d.Evidence[i].Required, d.Evidence[i].State = true, fleet.StateStale
			}
		}
	}
	markStale(fleet.EvidenceContentPolicy)
	p, err := planFleetDrift(&rep, "", "", fleet.DeployBundle)
	if err != nil || p.OK || len(p.Devices) != 1 || p.Devices[0].State != fleet.StateStale || p.Devices[0].BaselineDigest != d.BaselineDigest {
		t.Fatalf("expected unverified upgrade plan, got %+v %v", p, err)
	}
	markStale(fleet.EvidenceNetwork)
	if _, err := planFleetDrift(&rep, "", "", fleet.DeployBundle); err == nil {
		t.Fatal("preview accepted stale network evidence")
	}
}
