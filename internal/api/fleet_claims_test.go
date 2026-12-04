package api

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/fleet"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// setRolloutState rewrites a rollout's state through the store, as a
// finished rollback or completion leaves it.
func (f *fleetFx) setRolloutState(id string, state fleet.RolloutState) {
	f.t.Helper()
	rec, ro := f.rolloutRecord(id)
	ro.Status.State = state
	spec, _ := json.Marshal(ro)
	rec.Spec = spec
	if _, err := f.store.Put(context.Background(), rec, rec.Revision); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fleetFx) deviceRollout(id string) string {
	f.t.Helper()
	d := f.want(f.do("ta-op", "GET", "/devices/"+id, nil, ""), 200, "")
	var detail fleet.DeviceDetail
	if err := json.Unmarshal(d.body, &detail); err != nil {
		f.t.Fatal(err)
	}
	return detail.RolloutID
}

// rolledBackOnCanary leaves r1 rolled back on canary, still resolving for
// the canary device it returns, and r3 active on early.
func rolledBackOnCanary(t *testing.T) (*fleetFx, string) {
	t.Helper()
	f := newFleetFx(t)
	f.seedLifecycle()
	f.want(f.do("ta-admin", "PUT", "/rollouts/r1", rolloutBody("r1", "canary"), ""), 200, "")
	f.setRolloutState("r1", fleet.StateRolledBack)
	f.want(f.do("ta-admin", "PUT", "/rollouts/r3", rolloutBody("r3", "early"), ""), 200, "")
	id := f.enroll("ta-admin", 1, "canary")
	if got := f.deviceRollout(id); got != "r1" {
		t.Fatalf("setup: the canary device resolves %q", got)
	}
	return f, id
}

// A create that overlaps a live rollout is refused before it writes, so the
// terminal rollout whose claim it would have taken keeps it.
func TestFleetRefusedCreateKeepsATerminalRolloutsClaim(t *testing.T) {
	f, id := rolledBackOnCanary(t)
	hs := f.hook()
	var writes []string
	var mu sync.Mutex
	hs.afterPut = func(rec resources.Record, _ uint64) {
		mu.Lock()
		writes = append(writes, rec.Kind+"/"+rec.ID)
		mu.Unlock()
	}
	r := f.want(f.do("ta-admin", "PUT", "/rollouts/r2", rolloutBody("r2", "canary", "early"), ""), 409, "FLEET_ROLLOUT_OVERLAP")
	if r.details()["ring"] != "early" {
		t.Fatalf("%v", r.details())
	}
	if len(writes) != 0 {
		t.Fatalf("a refused create wrote %v", writes)
	}
	if f.rolloutExists("ta", "r2") || f.claimOwner("ta", "canary") != "r1" || f.claimOwner("ta", "early") != "r3" {
		t.Fatalf("r2=%v canary=%q early=%q", f.rolloutExists("ta", "r2"), f.claimOwner("ta", "canary"), f.claimOwner("ta", "early"))
	}
	if got := f.deviceRollout(id); got != "r1" {
		t.Fatalf("the canary device resolves %q after a refused create", got)
	}
}

// A create that takes a terminal rollout's claim and is then abandoned,
// because a racing create took a later ring, gives the claim back.
func TestFleetAbandonedCreateGivesATakenClaimBack(t *testing.T) {
	f := newFleetFx(t)
	f.seedLifecycle()
	f.want(f.do("ta-admin", "PUT", "/rollouts/r1", rolloutBody("r1", "canary"), ""), 200, "")
	f.setRolloutState("r1", fleet.StateRolledBack)
	id := f.enroll("ta-admin", 1, "canary")

	hs := f.hook()
	var once sync.Once
	hs.beforePut = func(rec resources.Record, _ uint64) error {
		if rec.Kind != fleet.KindClaim || rec.ID != fleet.ClaimID("canary", "macos") || fleetClaimOf(rec).Rollout != "r2" {
			return nil
		}
		once.Do(func() {
			// The racing create runs to completion before r2's takeover.
			hs.beforePut = nil
			f.want(f.do("ta-admin", "PUT", "/rollouts/r3", rolloutBody("r3", "early"), ""), 200, "")
		})
		return nil
	}
	f.want(f.do("ta-admin", "PUT", "/rollouts/r2", rolloutBody("r2", "canary", "early"), ""), 409, "FLEET_ROLLOUT_OVERLAP")
	if f.rolloutExists("ta", "r2") || f.claimOwner("ta", "canary") != "r1" || f.claimOwner("ta", "early") != "r3" {
		t.Fatalf("r2=%v canary=%q early=%q", f.rolloutExists("ta", "r2"), f.claimOwner("ta", "canary"), f.claimOwner("ta", "early"))
	}
	if got := f.deviceRollout(id); got != "r1" {
		t.Fatalf("the canary device resolves %q after an abandoned create", got)
	}
}

// Deleting a preparing rollout gives back the claims it took; a claim it
// took from a rollout that no longer exists is deleted.
func TestFleetPreparingDeleteGivesTakenClaimsBack(t *testing.T) {
	f := newFleetFx(t)
	f.seedLifecycle()
	f.want(f.do("ta-admin", "PUT", "/rollouts/r1", rolloutBody("r1", "canary"), ""), 200, "")
	f.setRolloutState("r1", fleet.StateRolledBack)
	// A claim on early names a rollout whose record is gone.
	ghost, _ := json.Marshal(fleetClaimSpec{Rollout: "gone"})
	if _, err := f.store.Put(context.Background(), resources.Record{TenantID: "ta", Kind: fleet.KindClaim, ID: fleet.ClaimID("early", "macos"), Spec: ghost}, 0); err != nil {
		t.Fatal(err)
	}
	id := f.enroll("ta-admin", 1, "canary")

	// r2 takes both claims and is interrupted before it activates.
	hs := f.hook()
	hs.beforePut = func(rec resources.Record, expected uint64) error {
		if rec.Kind == fleet.KindRollout && rec.ID == "r2" && expected != 0 {
			return errors.New("store down")
		}
		return nil
	}
	f.want(f.do("ta-admin", "PUT", "/rollouts/r2", rolloutBody("r2", "canary", "early"), ""), 503, "FLEET_UNAVAILABLE")
	hs.beforePut = nil
	if f.claimOwner("ta", "canary") != "r2" || f.claimOwner("ta", "early") != "r2" {
		t.Fatalf("setup: canary=%q early=%q", f.claimOwner("ta", "canary"), f.claimOwner("ta", "early"))
	}

	f.want(f.do("ta-admin", "DELETE", "/rollouts/r2", nil, rev(1)), 204, "")
	if f.claimOwner("ta", "canary") != "r1" {
		t.Fatalf("canary=%q, want it back on r1", f.claimOwner("ta", "canary"))
	}
	if _, err := f.store.Get(context.Background(), "ta", fleet.KindClaim, fleet.ClaimID("early", "macos")); err == nil {
		t.Fatalf("early=%q, want the claim deleted", f.claimOwner("ta", "early"))
	}
	if got := f.deviceRollout(id); got != "r1" {
		t.Fatalf("the canary device resolves %q after the preparing delete", got)
	}
}

// A takeover that judged a claim stale because its rollout's record was
// missing loses to that rollout's own retry, which recreates the record and
// rewrites the claim before the takeover's revision-checked write. Only one
// rollout ends active on the ring.
func TestFleetStaleTakeoverLosesToTheOwnersResume(t *testing.T) {
	f := newFleetFx(t)
	f.seedLifecycle()
	// r1's claim outlived its record, as an abandon that stopped after
	// deleting the record leaves it.
	orphan, _ := json.Marshal(fleetClaimSpec{Rollout: "r1"})
	if _, err := f.store.Put(context.Background(), resources.Record{TenantID: "ta", Kind: fleet.KindClaim, ID: fleet.ClaimID("canary", "macos"), Spec: orphan}, 0); err != nil {
		t.Fatal(err)
	}
	hs := f.hook()
	var once sync.Once
	hs.beforePut = func(rec resources.Record, _ uint64) error {
		if rec.Kind != fleet.KindClaim || fleetClaimOf(rec).Rollout != "r2" {
			return nil
		}
		once.Do(func() {
			hs.beforePut = nil
			f.want(f.do("ta-admin", "PUT", "/rollouts/r1", rolloutBody("r1", "canary"), ""), 200, "")
		})
		return nil
	}
	r := f.want(f.do("ta-admin", "PUT", "/rollouts/r2", rolloutBody("r2", "canary"), ""), 409, "FLEET_ROLLOUT_OVERLAP")
	if r.details()["ring"] != "canary" {
		t.Fatalf("%v", r.details())
	}
	_, r1 := f.rolloutRecord("r1")
	if r1.Status.State != fleet.StateActive || f.rolloutExists("ta", "r2") || f.claimOwner("ta", "canary") != "r1" {
		t.Fatalf("r1=%s r2=%v canary=%q", r1.Status.State, f.rolloutExists("ta", "r2"), f.claimOwner("ta", "canary"))
	}
}

// A resume whose activation write loses to another attempt that deleted the
// preparing rollout and started it again, and was itself interrupted, finds
// the rollout still preparing. It answers FLEET_ROLLOUT_INTERRUPTED, never a
// 200 for a rollout that is not active.
func TestFleetResumeThatFindsTheRolloutStillPreparingIsInterrupted(t *testing.T) {
	f := interruptAfterFirstClaim(t)
	hs := f.hook()
	var once sync.Once
	hs.beforePut = func(rec resources.Record, expected uint64) error {
		if rec.Kind != fleet.KindRollout || rec.ID != "r1" || expected != 1 {
			return nil
		}
		once.Do(func() {
			hs.beforePut = func(rec resources.Record, _ uint64) error {
				if rec.Kind == fleet.KindClaim && rec.ID == fleet.ClaimID("early", "macos") {
					return errors.New("store down")
				}
				return nil
			}
			f.want(f.do("ta-admin", "DELETE", "/rollouts/r1", nil, rev(1)), 204, "")
			f.want(f.do("ta-admin", "PUT", "/rollouts/r1", rolloutBody("r1", "canary", "early"), ""), 503, "FLEET_UNAVAILABLE")
			hs.beforePut = nil
		})
		return nil
	}
	r := f.want(f.do("ta-admin", "PUT", "/rollouts/r1", rolloutBody("r1", "canary", "early"), ""), 409, "FLEET_ROLLOUT_INTERRUPTED")
	if r.details()["rollout"] != "r1" {
		t.Fatalf("%v", r.details())
	}
	rec, ro := f.rolloutRecord("r1")
	if rec.Revision != 2 || ro.Status.State != fleet.StatePreparing || f.claimOwner("ta", "canary") != "r1" {
		t.Fatalf("rev %d state %s canary %q", rec.Revision, ro.Status.State, f.claimOwner("ta", "canary"))
	}
	// Repeating the create finishes it.
	f.want(f.do("ta-admin", "PUT", "/rollouts/r1", rolloutBody("r1", "canary", "early"), ""), 200, "")
	if _, ro = f.rolloutRecord("r1"); ro.Status.State != fleet.StateActive {
		t.Fatalf("after the repeat: %s", ro.Status.State)
	}
}
