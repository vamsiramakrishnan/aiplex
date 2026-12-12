package api

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/fleet"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func TestFleetDriftFollowsActualReceiptsAndRolloutDirection(t *testing.T) {
	f := newFleetFx(t)
	f.setup()
	id := f.enroll("ta-admin", 1, "canary")
	f.enroll("ta-admin", 2, "early")
	status := func(want, target, prior string) {
		t.Helper()
		res := f.want(f.do("ta-op", "GET", "/rollouts/r1/status", nil, ""), 200, "")
		var report fleet.RolloutReport
		if err := json.Unmarshal(res.body, &report); err != nil || len(report.Devices) != 2 {
			t.Fatalf("status: %v %s", err, res.body)
		}
		d := report.Devices[0]
		if d.DeviceID != id || d.NextAction != want || d.ExpectedDigest != target || d.BaselineDigest != prior || report.Devices[1].NextAction != "" {
			t.Fatalf("actions: %s", res.body)
		}
	}
	a, b := fleetDigest("a"), fleetDigest("b")
	status(fleet.RefreshFiles, a, "")
	f.want(f.do("ta-device1", "POST", "/receipts", f.filesReceipt("prior-bundle", b), ""), 200, "")
	status(fleet.DeployBundle, a, b)
	f.verifyDevice("ta-device1", "ta-dev1", 1, id)
	status("", a, "")
	f.want(f.do("ta-admin", "POST", "/rollouts/r1/decisions", map[string]string{"action": "rollback", "reason": "exercise"}, rev(2)), 200, "")
	status(fleet.DeployBundle, b, a)
	f.want(f.do("ta-viewer", "GET", "/rollouts/r1/status", nil, ""), 403, "FORBIDDEN")
	f.want(f.do("tb-op", "GET", "/rollouts/r1/status", nil, ""), 404, "NOT_FOUND")
}

func TestFleetDriftUnreadableDeviceCannotShrinkGate(t *testing.T) {
	f := newFleetFx(t)
	f.setup()
	id := f.enroll("ta-admin", 1, "canary")
	f.verifyDevice("ta-device1", "ta-dev1", 1, id)
	if _, err := f.store.Put(t.Context(), resources.Record{TenantID: "ta", Kind: fleet.KindDevice, ID: fleet.DeviceID("ta", "damaged"), Spec: json.RawMessage(`{}`)}, 0); err != nil {
		t.Fatal(err)
	}
	f.want(f.do("ta-op", "GET", "/rollouts/r1/status", nil, ""), 503, "FLEET_UNAVAILABLE")
	f.want(f.do("ta-admin", "POST", "/rollouts/r1/decisions", map[string]string{"action": "promote", "reason": "exercise"}, rev(2)), 503, "FLEET_UNAVAILABLE")
}

// The 5,001st covered device must suppress delivery across ALL pages.
func TestFleetDriftAcrossStorePages(t *testing.T) {
	if testing.Short() {
		t.Skip("full fleet")
	}
	f := newFleetFx(t)
	f.setup()
	put := func(kind, id string, spec any) {
		t.Helper()
		raw, err := json.Marshal(spec)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.store.Put(t.Context(), resources.Record{TenantID: "ta", Kind: kind, ID: id, Spec: raw}, 0); err != nil {
			t.Fatal(err)
		}
	}
	now := f.clock()
	for i := 0; i <= fleet.MaxReportDevices; i++ {
		id, eid := fmt.Sprintf("dev-%024d", i), fmt.Sprintf("%032d", i)
		put(fleet.KindDevice, id, fleet.Device{ID: id, Ring: "canary", OS: "macos", EnrollmentID: eid, Agent: "demo", Binding: "test"})
		if i%2 == 0 {
			put(fleet.KindEvidence, fleet.EvidenceID(id, eid), fleet.Evidence{DeviceID: id, EnrollmentID: eid, LastSeenAt: &now, Files: &fleet.FilesEvidence{Observation: fleet.Observation{Outcome: fleet.OutcomeConverged, ObservedAt: now}, Digest: fleetDigest("b")}})
		}
		if i < fleet.MaxReportDevices-1 {
			continue
		}
		started := time.Now()
		res := f.want(f.do("ta-op", "GET", "/rollouts/r1/status", nil, ""), 200, "")
		var report fleet.RolloutReport
		if err := json.Unmarshal(res.body, &report); err != nil {
			t.Fatal(err)
		}
		trunc := i == fleet.MaxReportDevices
		if report.Truncated != trunc || len(report.Devices) != fleet.MaxReportDevices {
			t.Fatalf("truncated=%t size=%d", report.Truncated, len(report.Devices))
		}
		for j, d := range report.Devices {
			want := fleet.RefreshFiles
			if j%2 == 0 {
				want = fleet.DeployBundle
			}
			if trunc {
				want = fleet.Hold
			}
			if d.NextAction != want || (trunc && d.BaselineDigest != "") {
				t.Fatalf("%d: %+v", j, d)
			}
		}
		t.Logf("%d devices, API and decode %s, %d bytes, truncated=%v", i+1, time.Since(started), len(res.body), trunc)
	}
}

// Simulate a pause committed while the report is reading evidence.
type pauseDuringFleetScan struct{ *resources.MemoryStore }

func (s pauseDuringFleetScan) ListPage(ctx context.Context, tenant, kind string, q resources.Query) (resources.Page, error) {
	if kind == fleet.KindEvidence {
		rec, err := s.Get(ctx, tenant, fleet.KindRollout, "r1")
		if err != nil {
			return resources.Page{}, err
		}
		var ro fleet.Rollout
		if err := json.Unmarshal(rec.Spec, &ro); err != nil {
			return resources.Page{}, err
		}
		ro.Status.State = fleet.StatePaused
		rec.Spec, err = json.Marshal(ro)
		if err != nil {
			return resources.Page{}, err
		}
		if _, err := s.Put(ctx, rec, rec.Revision); err != nil {
			return resources.Page{}, err
		}
	}
	return s.MemoryStore.ListPage(ctx, tenant, kind, q)
}

func TestFleetDriftRejectsConcurrentPause(t *testing.T) {
	f := newFleetFx(t)
	f.setup()
	f.enroll("ta-admin", 1, "canary")
	f.want(f.do("ta-device1", "POST", "/receipts", f.filesReceipt("prior-bundle", fleetDigest("b")), ""), 200, "")
	restore := f.variant(func(h *ConnectedHandler) { h.Store = pauseDuringFleetScan{f.store} })
	f.want(f.do("ta-op", "GET", "/rollouts/r1/status", nil, ""), 409, "REVISION_CONFLICT")
	restore()
	var rep fleet.RolloutReport
	res := f.want(f.do("ta-op", "GET", "/rollouts/r1/status", nil, ""), 200, "")
	if err := json.Unmarshal(res.body, &rep); err != nil || rep.State != fleet.StatePaused || len(rep.Devices) != 1 || rep.Devices[0].NextAction != fleet.Hold {
		t.Fatalf("retry: %s", res.body)
	}
}
