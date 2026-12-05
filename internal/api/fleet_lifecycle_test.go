package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/fleet"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// seedLifecycle seeds the access point and the canary and early rings, with no
// rollout.
func (f *fleetFx) seedLifecycle() {
	f.t.Helper()
	f.seedAccessPoint("ta", "eng")
	for _, id := range []string{"canary", "early"} {
		f.want(f.do("ta-admin", "PUT", "/rings/"+id, ringBody(id, 100, 1, 0), ""), 200, "")
	}
}

func (f *fleetFx) setRetired(id string, at uint64, retired bool) {
	f.t.Helper()
	b := ringBody(id, 100, 1, 0)
	b["retired"] = retired
	f.want(f.do("ta-admin", "PUT", "/rings/"+id, b, rev(at)), 200, "")
}

func (f *fleetFx) rolloutRecord(id string) (resources.Record, fleet.Rollout) {
	f.t.Helper()
	rec, err := f.store.Get(context.Background(), "ta", fleet.KindRollout, id)
	if err != nil {
		f.t.Fatalf("rollout %s: %v", id, err)
	}
	var ro fleet.Rollout
	if err := json.Unmarshal(rec.Spec, &ro); err != nil {
		f.t.Fatal(err)
	}
	return rec, ro
}

func decisionActions(ro fleet.Rollout) []string {
	var out []string
	for _, d := range ro.Status.Decisions {
		out = append(out, string(d.Action))
	}
	return out
}

func wantActions(t *testing.T, ro fleet.Rollout, want ...string) {
	t.Helper()
	got := decisionActions(ro)
	if len(got) != len(want) {
		t.Fatalf("decisions %v, want %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("decisions %v, want %v", got, want)
		}
	}
}

// failClaimWrite fails the write of one ring's claim.
func failClaimWrite(hs *fleetHookStore, ring string) {
	hs.beforePut = func(rec resources.Record, _ uint64) error {
		if rec.Kind == fleet.KindClaim && rec.ID == fleet.ClaimID(ring, "macos") {
			return errors.New("store down")
		}
		return nil
	}
}

// interruptAfterFirstClaim leaves r1 (canary, early) preparing with the canary
// claim and returns the fixture. The early claim write fails once.
func interruptAfterFirstClaim(t *testing.T) *fleetFx {
	t.Helper()
	f := newFleetFx(t)
	f.seedLifecycle()
	hs := f.hook()
	failClaimWrite(hs, "early")
	f.want(f.do("ta-admin", "PUT", "/rollouts/r1", rolloutBody("r1", "canary", "early"), ""), 503, "FLEET_UNAVAILABLE")
	hs.beforePut = nil
	rec, ro := f.rolloutRecord("r1")
	if rec.Revision != 1 || ro.Status.State != fleet.StatePreparing || f.claimOwner("ta", "canary") != "r1" || f.claimOwner("ta", "early") != "" {
		t.Fatalf("setup: rev %d state %s canary %q early %q", rec.Revision, ro.Status.State, f.claimOwner("ta", "canary"), f.claimOwner("ta", "early"))
	}
	return f
}

func TestFleetCreateInterruptedAfterFirstClaimResumes(t *testing.T) {
	f := interruptAfterFirstClaim(t)
	id := f.enroll("ta-admin", 1, "canary")
	d := f.want(f.do("ta-op", "GET", "/devices/"+id, nil, ""), 200, "")
	var detail fleet.DeviceDetail
	_ = json.Unmarshal(d.body, &detail)
	if detail.RolloutID != "" {
		t.Fatalf("a preparing rollout resolved for a device: %s", d.body)
	}

	r := f.want(f.do("ta-admin", "PUT", "/rollouts/r1", rolloutBody("r1", "canary", "early"), ""), 200, "")
	rec, ro := f.rolloutRecord("r1")
	if r.revision() != rec.Revision || rec.Revision != 2 || ro.Status.State != fleet.StateActive || ro.Status.Stage != 0 {
		t.Fatalf("resumed: %s", r.body)
	}
	wantActions(t, ro, "create", "activate")
	if f.claimOwner("ta", "canary") != "r1" || f.claimOwner("ta", "early") != "r1" {
		t.Fatal("every claim must name r1")
	}
	d = f.want(f.do("ta-op", "GET", "/devices/"+id, nil, ""), 200, "")
	_ = json.Unmarshal(d.body, &detail)
	if detail.RolloutID != "r1" {
		t.Fatalf("after activation: %s", d.body)
	}
}

func TestFleetCreateInterruptedAfterLastClaimResumes(t *testing.T) {
	f := newFleetFx(t)
	f.seedLifecycle()
	hs := f.hook()
	hs.beforePut = func(rec resources.Record, expected uint64) error {
		if rec.Kind == fleet.KindRollout && expected == 1 {
			return errors.New("store down")
		}
		return nil
	}
	f.want(f.do("ta-admin", "PUT", "/rollouts/r1", rolloutBody("r1", "canary", "early"), ""), 503, "FLEET_UNAVAILABLE")
	hs.beforePut = nil
	rec, ro := f.rolloutRecord("r1")
	if rec.Revision != 1 || ro.Status.State != fleet.StatePreparing || f.claimOwner("ta", "canary") != "r1" || f.claimOwner("ta", "early") != "r1" {
		t.Fatalf("setup: rev %d state %s", rec.Revision, ro.Status.State)
	}
	f.want(f.do("ta-admin", "PUT", "/rollouts/r1", rolloutBody("r1", "canary", "early"), ""), 200, "")
	_, ro = f.rolloutRecord("r1")
	if ro.Status.State != fleet.StateActive {
		t.Fatalf("state %s", ro.Status.State)
	}
	wantActions(t, ro, "create", "activate")
}

func TestFleetCreateRetryWithDifferentBodyOrAfterMoveOn(t *testing.T) {
	f := interruptAfterFirstClaim(t)
	other := rolloutBody("r1", "canary", "early")
	other["display_name"] = "Different"
	r := f.want(f.do("ta-admin", "PUT", "/rollouts/r1", other, ""), 409, "FLEET_ROLLOUT_EXISTS")
	if r.details()["state"] != "preparing" {
		t.Fatalf("%v", r.details())
	}
	if rec, _ := f.rolloutRecord("r1"); rec.Revision != 1 {
		t.Fatal("a refused retry changed the record")
	}
	fin := f.want(f.do("ta-admin", "PUT", "/rollouts/r1", rolloutBody("r1", "canary", "early"), ""), 200, "")
	again := f.want(f.do("ta-admin", "PUT", "/rollouts/r1", rolloutBody("r1", "canary", "early"), ""), 200, "")
	if again.revision() != fin.revision() {
		t.Fatalf("a finished create must return the same revision: %d vs %d", again.revision(), fin.revision())
	}
	f.want(f.do("ta-admin", "PUT", "/rollouts/r1", other, ""), 409, "FLEET_ROLLOUT_EXISTS")
	f.want(f.do("ta-admin", "POST", "/rollouts/r1/decisions", map[string]any{"action": "pause", "reason": "x"}, rev(fin.revision())), 200, "")
	r = f.want(f.do("ta-admin", "PUT", "/rollouts/r1", rolloutBody("r1", "canary", "early"), ""), 409, "FLEET_ROLLOUT_EXISTS")
	if r.details()["state"] != "paused" {
		t.Fatalf("%v", r.details())
	}
}

func TestFleetConcurrentResumeBothSucceed(t *testing.T) {
	f := interruptAfterFirstClaim(t)
	hs := f.hook()
	paused, rel := make(chan struct{}), make(chan struct{})
	first := make(chan struct{}, 1)
	first <- struct{}{}
	t.Cleanup(func() {
		select {
		case <-rel:
		default:
			close(rel)
		}
	})
	hs.beforePut = func(rec resources.Record, expected uint64) error {
		if rec.Kind == fleet.KindRollout && expected == 1 {
			select {
			case <-first:
				close(paused)
				<-rel
			default:
			}
		}
		return nil
	}
	type result struct {
		r   fleetResp
		err error
	}
	ac := make(chan result, 1)
	go func() {
		r, err := f.doErr("ta-admin", "PUT", "/rollouts/r1", rolloutBody("r1", "canary", "early"), "")
		ac <- result{r, err}
	}()
	<-paused
	b := f.want(f.do("ta-admin", "PUT", "/rollouts/r1", rolloutBody("r1", "canary", "early"), ""), 200, "")
	close(rel)
	a := <-ac
	if a.err != nil {
		t.Fatal(a.err)
	}
	f.want(a.r, 200, "")
	rec, ro := f.rolloutRecord("r1")
	if a.r.revision() != b.revision() || b.revision() != rec.Revision || ro.Status.State != fleet.StateActive {
		t.Fatalf("revisions %d %d, stored %d, state %s", a.r.revision(), b.revision(), rec.Revision, ro.Status.State)
	}
	wantActions(t, ro, "create", "activate")
}

func TestFleetWhilePreparing(t *testing.T) {
	f := interruptAfterFirstClaim(t)
	id := f.enroll("ta-admin", 1, "canary")

	// A files receipt is accepted but records no rollout context.
	r := f.want(f.do("ta-device1", "POST", "/receipts", f.filesReceipt("files-prep-1", fleetDigest("a")), ""), 200, "")
	code := f.presence(r)
	dev, _ := f.storedDevice("ta", 1)
	ev, err := f.store.Get(context.Background(), "ta", fleet.KindEvidence, fleet.EvidenceID(dev.ID, dev.EnrollmentID))
	if err != nil {
		t.Fatal(err)
	}
	var stored fleet.Evidence
	_ = json.Unmarshal(ev.Spec, &stored)
	if stored.Files == nil || stored.Files.RolloutID != "" {
		t.Fatalf("files evidence names a rollout: %+v", stored.Files)
	}
	// An inference receipt has no access point to check.
	inf := f.developerReceipt("inference", "inf-prep-1", id, code, map[string]any{"inference": map[string]any{"request_id": "req-1", "harness": "claude-code"}})
	f.want(f.do("ta-dev1", "POST", "/receipts", inf, ""), 409, "FLEET_DEVICE_NOT_IN_ROLLOUT")

	// Status: preparing, no gate met.
	st := f.want(f.do("ta-op", "GET", "/rollouts/r1/status", nil, ""), 200, "")
	var rep fleet.RolloutReport
	_ = json.Unmarshal(st.body, &rep)
	if rep.State != fleet.StatePreparing {
		t.Fatalf("state %s", rep.State)
	}
	for _, rr := range rep.Rings {
		if rr.Targeted || rr.GateMet != nil && *rr.GateMet {
			t.Fatalf("a preparing rollout targets or passes a ring: %s", st.body)
		}
	}
	// Decisions and updates are refused.
	for _, action := range []string{"promote", "pause", "rollback", "complete"} {
		g := f.want(f.do("ta-admin", "POST", "/rollouts/r1/decisions", map[string]any{"action": action, "reason": "x", "override_gate": true}, rev(1)), 409, "FLEET_TRANSITION_INVALID")
		if g.details()["state"] != "preparing" {
			t.Fatalf("%v", g.details())
		}
	}
	f.want(f.do("ta-admin", "PUT", "/rollouts/r1", rolloutBody("r1", "canary", "early"), rev(1)), 409, "FLEET_ROLLOUT_PREPARING")
	// The held claim keeps another rollout out.
	f.want(f.do("ta-admin", "PUT", "/rollouts/r2", rolloutBody("r2", "canary"), ""), 409, "FLEET_ROLLOUT_OVERLAP")
	if f.rolloutExists("ta", "r2") || f.claimOwner("ta", "canary") != "r1" {
		t.Fatal("a refused create disturbed r1")
	}
	// An admin can delete a preparing rollout, which frees its claims.
	f.want(f.do("ta-admin", "DELETE", "/rollouts/r1", nil, rev(1)), 204, "")
	if f.claimOwner("ta", "canary") != "" {
		t.Fatal("deleting a preparing rollout must release its claims")
	}
	f.want(f.do("ta-admin", "PUT", "/rollouts/r2", rolloutBody("r2", "canary"), ""), 200, "")
}

func TestFleetResumeOverlapAbandonsPreparing(t *testing.T) {
	f := interruptAfterFirstClaim(t)
	// Another rollout takes the ring the interrupted one has not claimed yet.
	f.want(f.do("ta-admin", "PUT", "/rollouts/r2", rolloutBody("r2", "early"), ""), 200, "")
	r := f.want(f.do("ta-admin", "PUT", "/rollouts/r1", rolloutBody("r1", "canary", "early"), ""), 409, "FLEET_ROLLOUT_OVERLAP")
	if r.details()["ring"] != "early" {
		t.Fatalf("%v", r.details())
	}
	if f.rolloutExists("ta", "r1") || f.claimOwner("ta", "canary") != "" || f.claimOwner("ta", "early") != "r2" {
		t.Fatalf("r1=%v canary=%q early=%q", f.rolloutExists("ta", "r1"), f.claimOwner("ta", "canary"), f.claimOwner("ta", "early"))
	}
}

func TestFleetRingRetirementAndDelete(t *testing.T) {
	f := newFleetFx(t)
	f.seedLifecycle()
	f.want(f.do("ta-admin", "PUT", "/rings/late", ringBody("late", 100, 1, 0), ""), 200, "")

	r := f.want(f.do("ta-admin", "DELETE", "/rings/late", nil, rev(1)), 409, "FLEET_RING_NOT_RETIRED")
	if r.details()["ring"] != "late" {
		t.Fatalf("%v", r.details())
	}
	f.setRetired("late", 1, true)
	// A retired ring takes no new rollout, device or move.
	f.want(f.do("ta-admin", "PUT", "/rollouts/rl", rolloutBody("rl", "late"), ""), 409, "FLEET_RING_RETIRED")
	if f.rolloutExists("ta", "rl") {
		t.Fatal("a refused create left a record")
	}
	f.want(f.do("ta-admin", "POST", "/devices", map[string]any{"agent": fleetAgent, "binding": fleetBindingID(2), "ring": "late", "os": "macos"}, ""), 409, "FLEET_RING_RETIRED")
	id := f.enroll("ta-admin", 1, "canary")
	f.want(f.do("ta-admin", "PUT", "/devices/"+id, map[string]any{"ring": "late", "os": "macos"}, rev(1)), 409, "FLEET_RING_RETIRED")
	if rec, err := f.store.Get(context.Background(), "ta", fleet.KindDevice, id); err != nil || rec.Revision != 1 {
		t.Fatalf("a refused move changed the device: %+v %v", rec, err)
	}
	// Un-retiring works.
	f.setRetired("late", 2, false)
	f.want(f.do("ta-admin", "PUT", "/devices/"+id, map[string]any{"ring": "late", "os": "macos"}, rev(1)), 200, "")
	f.setRetired("late", 3, true)
	// A device in a retired ring blocks the delete.
	f.want(f.do("ta-admin", "DELETE", "/rings/late", nil, rev(4)), 409, "FLEET_RING_IN_USE")
	f.want(f.do("ta-admin", "PUT", "/devices/"+id, map[string]any{"ring": "canary", "os": "macos"}, rev(2)), 200, "")
	// A stale ETag is refused before anything else.
	f.want(f.do("ta-admin", "DELETE", "/rings/late", nil, rev(3)), 409, "REVISION_CONFLICT")
	f.want(f.do("ta-admin", "DELETE", "/rings/late", nil, rev(4)), 204, "")
}

func TestFleetRetiredRingKeepsResolving(t *testing.T) {
	f := newFleetFx(t)
	f.setup("canary")
	id := f.enroll("ta-admin", 1, "canary")
	f.setRetired("canary", 1, true)

	d := f.want(f.do("ta-op", "GET", "/devices/"+id, nil, ""), 200, "")
	var detail fleet.DeviceDetail
	_ = json.Unmarshal(d.body, &detail)
	if detail.RolloutID != "r1" || !detail.Report.Targeted {
		t.Fatalf("device in a retired ring: %s", d.body)
	}
	f.verifyDevice("ta-device1", "ta-dev1", 1, id)
	st := f.want(f.do("ta-op", "GET", "/rollouts/r1/status", nil, ""), 200, "")
	var rep fleet.RolloutReport
	_ = json.Unmarshal(st.body, &rep)
	if len(rep.Rings) != 1 || rep.Rings[0].GateMet == nil || !*rep.Rings[0].GateMet || rep.Rings[0].Gate == nil {
		t.Fatalf("a retired ring must still evaluate its gate: %s", st.body)
	}
	// Completing and deleting the rollout is not enough while it exists:
	// even a terminal rollout keeps its ring resolvable.
	f.want(f.do("ta-admin", "DELETE", "/rings/canary", nil, rev(2)), 409, "FLEET_RING_IN_USE")
	f.want(f.do("ta-admin", "DELETE", "/devices/"+id, nil, rev(1)), 204, "")
	f.want(f.do("ta-admin", "DELETE", "/rings/canary", nil, rev(2)), 409, "FLEET_RING_IN_USE")
	f.want(f.do("ta-admin", "POST", "/rollouts/r1/decisions", map[string]any{"action": "complete", "reason": "done", "override_gate": true}, rev(2)), 200, "")
	f.want(f.do("ta-admin", "DELETE", "/rings/canary", nil, rev(2)), 409, "FLEET_RING_IN_USE")
	f.want(f.do("ta-admin", "DELETE", "/rollouts/r1", nil, rev(3)), 204, "")
	f.want(f.do("ta-admin", "DELETE", "/rings/canary", nil, rev(2)), 204, "")
}

// A ring retired while a create is acquiring claims refuses the create, and
// the create leaves nothing behind.
func TestFleetCreateRefusedWhenRingRetiredMidCreate(t *testing.T) {
	f := newFleetFx(t)
	f.seedLifecycle()
	hs := f.hook()
	retired := false
	hs.afterPut = func(rec resources.Record, _ uint64) {
		if rec.Kind == fleet.KindClaim && rec.ID == fleet.ClaimID("early", "macos") && !retired {
			retired = true
			b := ringBody("early", 100, 1, 0)
			b["retired"] = true
			raw, _ := json.Marshal(b)
			ring, _ := fleet.DecodeRing("early", raw)
			spec, _ := json.Marshal(ring)
			_, _ = f.store.Put(context.Background(), resources.Record{TenantID: "ta", Kind: fleet.KindRing, ID: "early", Spec: spec}, 1)
		}
	}
	f.want(f.do("ta-admin", "PUT", "/rollouts/r1", rolloutBody("r1", "canary", "early"), ""), 409, "FLEET_RING_RETIRED")
	if f.rolloutExists("ta", "r1") || f.claimOwner("ta", "canary") != "" || f.claimOwner("ta", "early") != "" {
		t.Fatal("the refused create left records behind")
	}
}

// The enroll race: the ring is retired and deleted around the device write.
// Whatever the interleaving, no device may reference a missing ring.
func TestFleetEnrollRacesRingRetirement(t *testing.T) {
	for _, mode := range []string{"before-write", "after-write"} {
		t.Run(mode, func(t *testing.T) {
			f := newFleetFx(t)
			f.seedLifecycle()
			f.want(f.do("ta-admin", "PUT", "/rings/late", ringBody("late", 100, 1, 0), ""), 200, "")
			hs := f.hook()
			match := func(rec resources.Record) bool { return rec.Kind == fleet.KindDevice }
			hook, paused, release := fleetPauseOnce(t, match)
			if mode == "before-write" {
				hs.beforePut = func(rec resources.Record, expected uint64) error { hook(rec, expected); return nil }
			} else {
				hs.afterPut = hook
			}
			ec := make(chan fleetResp, 1)
			go func() {
				r, _ := f.doErr("ta-admin", "POST", "/devices", map[string]any{"agent": fleetAgent, "binding": fleetBindingID(1), "ring": "late", "os": "macos"}, "")
				ec <- r
			}()
			<-paused
			f.setRetired("late", 1, true)
			del := f.do("ta-admin", "DELETE", "/rings/late", nil, rev(2))
			if mode == "after-write" {
				// The device is already written, so the walk refuses.
				f.want(del, 409, "FLEET_RING_IN_USE")
			} else if del.status != http.StatusNoContent {
				t.Fatalf("delete %d %s", del.status, del.body)
			}
			release()
			f.want(<-ec, 409, "FLEET_RING_RETIRED")
			if mode == "after-write" {
				f.want(f.do("ta-admin", "DELETE", "/rings/late", nil, rev(2)), 204, "")
			}
			devs, err := f.store.List(context.Background(), "ta", fleet.KindDevice)
			if err != nil || len(devs) != 0 {
				t.Fatalf("a device survived the refused enroll: %v %v", devs, err)
			}
		})
	}
}

// A move races a retirement the same way: the device returns to its old ring.
func TestFleetDeviceMoveRacesRingRetirement(t *testing.T) {
	f := newFleetFx(t)
	f.seedLifecycle()
	f.want(f.do("ta-admin", "PUT", "/rings/late", ringBody("late", 100, 1, 0), ""), 200, "")
	id := f.enroll("ta-admin", 1, "canary")
	hs := f.hook()
	hook, paused, release := fleetPauseOnce(t, func(rec resources.Record) bool { return rec.Kind == fleet.KindDevice })
	hs.afterPut = hook
	mc := make(chan fleetResp, 1)
	go func() {
		r, _ := f.doErr("ta-admin", "PUT", "/devices/"+id, map[string]any{"ring": "late", "os": "macos"}, rev(1))
		mc <- r
	}()
	<-paused
	f.setRetired("late", 1, true)
	f.want(f.do("ta-admin", "DELETE", "/rings/late", nil, rev(2)), 409, "FLEET_RING_IN_USE")
	release()
	f.want(<-mc, 409, "FLEET_RING_RETIRED")
	rec, err := f.store.Get(context.Background(), "ta", fleet.KindDevice, id)
	var dev fleet.Device
	_ = json.Unmarshal(rec.Spec, &dev)
	if err != nil || dev.Ring != "canary" {
		t.Fatalf("device left in %q (%v)", dev.Ring, err)
	}
	f.want(f.do("ta-admin", "DELETE", "/rings/late", nil, rev(2)), 204, "")
}
