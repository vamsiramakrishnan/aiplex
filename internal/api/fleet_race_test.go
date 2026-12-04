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

// fleetHookStore wraps a store so a test can pause or fail specific calls.
type fleetHookStore struct {
	resources.Store
	// beforePut runs before the write; a non-nil error is returned instead
	// of writing, which simulates a crash or an outage at that point.
	beforePut func(rec resources.Record, expected uint64) error
	afterPut  func(rec resources.Record, expected uint64)
	deleteErr func(tenant, kind, id string) error
}

func (s *fleetHookStore) Put(ctx context.Context, rec resources.Record, expected uint64) (resources.Record, error) {
	if s.beforePut != nil {
		if err := s.beforePut(rec, expected); err != nil {
			return resources.Record{}, err
		}
	}
	out, err := s.Store.Put(ctx, rec, expected)
	if err == nil && s.afterPut != nil {
		s.afterPut(rec, expected)
	}
	return out, err
}

func (s *fleetHookStore) Delete(ctx context.Context, tenant, kind, id string, expected uint64) error {
	if s.deleteErr != nil {
		if err := s.deleteErr(tenant, kind, id); err != nil {
			return err
		}
	}
	return s.Store.Delete(ctx, tenant, kind, id, expected)
}

func (f *fleetFx) hook() *fleetHookStore {
	f.t.Helper()
	hs := &fleetHookStore{Store: f.store}
	f.h.Store = hs
	f.t.Cleanup(func() { f.h.Store = f.store })
	return hs
}

func (f *fleetFx) claimOwner(tenant, ring string) string {
	f.t.Helper()
	rec, err := f.store.Get(context.Background(), tenant, fleet.KindClaim, fleet.ClaimID(ring, "macos"))
	if err != nil {
		return ""
	}
	var cs fleetClaimSpec
	_ = json.Unmarshal(rec.Spec, &cs)
	return cs.Rollout
}

func (f *fleetFx) rolloutExists(tenant, id string) bool {
	_, err := f.store.Get(context.Background(), tenant, fleet.KindRollout, id)
	return err == nil
}

// fleetPauseOnce returns a hook that blocks the first matching write until
// release is called. release is also registered as a cleanup so a failing
// test cannot leave a handler blocked and hang the test server's shutdown.
func fleetPauseOnce(t *testing.T, match func(rec resources.Record) bool) (hook func(resources.Record, uint64), paused <-chan struct{}, release func()) {
	p, rel := make(chan struct{}), make(chan struct{})
	var once, relOnce sync.Once
	release = func() { relOnce.Do(func() { close(rel) }) }
	t.Cleanup(release)
	hook = func(rec resources.Record, _ uint64) {
		if !match(rec) {
			return
		}
		first := false
		once.Do(func() { first = true })
		if !first {
			return
		}
		close(p)
		<-rel
	}
	return hook, p, release
}

func TestFleetOverlappingCreatesPausedAfterClaim(t *testing.T) {
	f := newFleetFx(t)
	f.seedAccessPoint("ta", "eng")
	f.want(f.do("ta-admin", "PUT", "/rings/canary", ringBody("canary", 100, 1, 0), ""), 200, "")
	hs := f.hook()
	var paused <-chan struct{}
	var release func()
	hs.afterPut, paused, release = fleetPauseOnce(t, func(rec resources.Record) bool {
		var cs fleetClaimSpec
		return rec.Kind == fleet.KindClaim && json.Unmarshal(rec.Spec, &cs) == nil && cs.Rollout == "x"
	})
	type result struct {
		r   fleetResp
		err error
	}
	xc := make(chan result, 1)
	go func() {
		r, err := f.doErr("ta-admin", "PUT", "/rollouts/x", rolloutBody("x", "canary"), "")
		xc <- result{r, err}
	}()
	<-paused
	y := f.do("ta-admin", "PUT", "/rollouts/y", rolloutBody("y", "canary"), "")
	release()
	x := <-xc
	if x.err != nil {
		t.Fatal(x.err)
	}
	ok := 0
	for _, r := range []fleetResp{x.r, y} {
		if r.status == 200 {
			ok++
		} else if r.status != 409 || r.code() != "FLEET_ROLLOUT_OVERLAP" {
			t.Fatalf("unexpected %d %s", r.status, r.body)
		}
	}
	if ok != 1 {
		t.Fatalf("%d overlapping rollouts were created (x %d, y %d)", ok, x.r.status, y.status)
	}
	owner := f.claimOwner("ta", "canary")
	if owner == "" || !f.rolloutExists("ta", owner) {
		t.Fatalf("claim owner %q", owner)
	}
	other := map[string]string{"x": "y", "y": "x"}[owner]
	if f.rolloutExists("ta", other) {
		t.Fatalf("the refused rollout %s was left behind", other)
	}
}

func TestFleetOverlappingCreatesPausedAfterRolloutPut(t *testing.T) {
	f := newFleetFx(t)
	f.seedAccessPoint("ta", "eng")
	f.want(f.do("ta-admin", "PUT", "/rings/canary", ringBody("canary", 100, 1, 0), ""), 200, "")
	hs := f.hook()
	var paused <-chan struct{}
	var release func()
	hs.afterPut, paused, release = fleetPauseOnce(t, func(rec resources.Record) bool {
		return rec.Kind == fleet.KindRollout && rec.ID == "x"
	})
	xc := make(chan fleetResp, 1)
	go func() {
		r, _ := f.doErr("ta-admin", "PUT", "/rollouts/x", rolloutBody("x", "canary"), "")
		xc <- r
	}()
	<-paused
	f.want(f.do("ta-admin", "PUT", "/rollouts/y", rolloutBody("y", "canary"), ""), 200, "")
	release()
	f.want(<-xc, 409, "FLEET_ROLLOUT_OVERLAP")
	if f.claimOwner("ta", "canary") != "y" || f.rolloutExists("ta", "x") || !f.rolloutExists("ta", "y") {
		t.Fatalf("owner %q x=%v y=%v", f.claimOwner("ta", "canary"), f.rolloutExists("ta", "x"), f.rolloutExists("ta", "y"))
	}
}

func TestFleetCreateRefusalLeavesNoRecords(t *testing.T) {
	f := newFleetFx(t)
	f.seedAccessPoint("ta", "eng")
	for _, id := range []string{"canary", "early"} {
		f.want(f.do("ta-admin", "PUT", "/rings/"+id, ringBody(id, 100, 1, 0), ""), 200, "")
	}
	f.want(f.do("ta-admin", "PUT", "/rollouts/a", rolloutBody("a", "early"), ""), 200, "")
	// b takes canary, then collides on early: its claim and record are undone.
	f.want(f.do("ta-admin", "PUT", "/rollouts/b", rolloutBody("b", "canary", "early"), ""), 409, "FLEET_ROLLOUT_OVERLAP")
	if f.rolloutExists("ta", "b") || f.claimOwner("ta", "canary") != "" || f.claimOwner("ta", "early") != "a" {
		t.Fatalf("leftovers: b=%v canary=%q early=%q", f.rolloutExists("ta", "b"), f.claimOwner("ta", "canary"), f.claimOwner("ta", "early"))
	}
	// The ring is free again.
	f.want(f.do("ta-admin", "PUT", "/rollouts/c", rolloutBody("c", "canary"), ""), 200, "")
}

func TestFleetRingDeleteRefusedWhileDevicesUseIt(t *testing.T) {
	f := newFleetFx(t)
	f.setup("canary")
	f.want(f.do("ta-admin", "PUT", "/rings/late", ringBody("late", 100, 1, 0), ""), 200, "")
	id := f.enroll("ta-admin", 1, "late")
	f.setRetired("late", 1, true)
	r := f.want(f.do("ta-admin", "DELETE", "/rings/late", nil, rev(2)), 409, "FLEET_RING_IN_USE")
	if r.details()["ring"] != "late" {
		t.Fatalf("%v", r.details())
	}
	// A device record that cannot be decoded might use the ring.
	if _, err := f.store.Put(context.Background(), resources.Record{TenantID: "ta", Kind: fleet.KindDevice, ID: "dev-bad", Spec: json.RawMessage(`{"id":3}`)}, 0); err != nil {
		t.Fatal(err)
	}
	f.want(f.do("ta-admin", "DELETE", "/devices/dev-bad", nil, rev(1)), 204, "")
	f.want(f.do("ta-admin", "DELETE", "/devices/"+id, nil, rev(1)), 204, "")
	if _, err := f.store.Put(context.Background(), resources.Record{TenantID: "ta", Kind: fleet.KindDevice, ID: "dev-bad", Spec: json.RawMessage(`{"id":3}`)}, 0); err != nil {
		t.Fatal(err)
	}
	f.want(f.do("ta-admin", "DELETE", "/rings/late", nil, rev(2)), 409, "FLEET_RING_IN_USE")
	f.want(f.do("ta-admin", "DELETE", "/devices/dev-bad", nil, rev(2)), 204, "")
	// A truncated device walk fails closed.
	f.enroll("ta-admin", 2, "canary")
	f.enroll("ta-admin", 3, "canary")
	old := fleetScanLimit
	fleetScanLimit = 1
	f.want(f.do("ta-admin", "DELETE", "/rings/late", nil, rev(2)), 409, "FLEET_RING_IN_USE")
	fleetScanLimit = old
	if r := f.do("ta-admin", "DELETE", "/rings/late", nil, rev(2)); r.status != 204 {
		t.Fatalf("%d %s", r.status, r.body)
	}
}

func TestFleetReEnrollStartsWithoutEvidence(t *testing.T) {
	f := newFleetFx(t)
	f.setup("canary")
	id := f.enroll("ta-admin", 1, "canary")
	code := f.presence(f.want(f.do("ta-device1", "POST", "/receipts", f.filesReceipt("files-0001", fleetDigest("a")), ""), 200, ""))
	// The best-effort evidence delete on device delete fails.
	hs := f.hook()
	hs.deleteErr = func(_, kind, _ string) error {
		if kind == fleet.KindEvidence {
			return errors.New("store down")
		}
		return nil
	}
	f.want(f.do("ta-admin", "DELETE", "/devices/"+id, nil, rev(1)), 204, "")
	hs.deleteErr = nil
	if _, err := f.store.Get(context.Background(), "ta", fleet.KindEvidence, id); err != nil {
		t.Fatalf("setup: evidence should have survived: %v", err)
	}
	f.enroll("ta-admin", 1, "canary")
	if _, err := f.store.Get(context.Background(), "ta", fleet.KindEvidence, id); !errors.Is(err, resources.ErrNotFound) {
		t.Fatalf("re-enroll kept evidence: %v", err)
	}
	f.want(f.do("ta-dev1", "POST", "/receipts", f.developerReceipt("sign_in", "sign-0001", id, code, signInBody()), ""), 403, "FLEET_PRESENCE_REJECTED")
}

func TestFleetEnrollFailsClosedWhenEvidenceCannotBeCleared(t *testing.T) {
	f := newFleetFx(t)
	f.setup("canary")
	id := fleet.DeviceID("ta", fleetPrincipal(1))
	spec, _ := json.Marshal(fleet.Evidence{DeviceID: id})
	if _, err := f.store.Put(context.Background(), resources.Record{TenantID: "ta", Kind: fleet.KindEvidence, ID: id, Spec: spec}, 0); err != nil {
		t.Fatal(err)
	}
	hs := f.hook()
	hs.deleteErr = func(_, kind, _ string) error {
		if kind == fleet.KindEvidence {
			return errors.New("store down")
		}
		return nil
	}
	f.want(f.do("ta-admin", "POST", "/devices", map[string]any{"principal_id": fleetPrincipal(1), "ring": "canary", "os": "macos"}, ""), 503, "FLEET_UNAVAILABLE")
	if _, err := f.store.Get(context.Background(), "ta", fleet.KindDevice, id); !errors.Is(err, resources.ErrNotFound) {
		t.Fatalf("device record was left behind: %v", err)
	}
	// Retry succeeds once the store recovers.
	hs.deleteErr = nil
	f.enroll("ta-admin", 1, "canary")
}

func TestFleetReceiptForDeviceDeletedMidFlight(t *testing.T) {
	f := newFleetFx(t)
	f.setup("canary")
	id := f.enroll("ta-admin", 1, "canary")
	hs := f.hook()
	hs.afterPut = func(rec resources.Record, expected uint64) {
		if rec.Kind == fleet.KindEvidence && expected == 0 {
			_ = f.store.Delete(context.Background(), "ta", fleet.KindDevice, id, 1)
		}
	}
	f.want(f.do("ta-device1", "POST", "/receipts", f.filesReceipt("files-0001", fleetDigest("a")), ""), 403, "FLEET_DEVICE_NOT_ENROLLED")
	if _, err := f.store.Get(context.Background(), "ta", fleet.KindEvidence, id); !errors.Is(err, resources.ErrNotFound) {
		t.Fatalf("orphan evidence: %v", err)
	}
}
