package api

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentfederation"
	"github.com/vamsiramakrishnan/aiplex/pkg/fleet"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func (f *fleetFx) addCaller(name string, c fleetCaller) { f.callers[name] = c }

// A device receipt needs the device's own agent identity binding credential,
// and the binding must be the one pinned at enrollment.
func TestFleetDeviceCredentialMustBeThePinnedBinding(t *testing.T) {
	f := newFleetFx(t)
	f.setup("canary")
	f.enroll("ta-admin", 1, "canary")
	f.enroll("ta-admin", 2, "canary")
	receipt := func(n string) map[string]any { return f.filesReceipt("files-"+n, fleetDigest("a")) }

	// A credential with an agent actor and the pinned binding is accepted.
	f.want(f.do("ta-device1", "POST", "/receipts", receipt("0001"), ""), 200, "")

	refused := map[string]func(*fleetCaller){
		"wrong tenant": func(c *fleetCaller) { c.identity.VerifiedEvidence.FederatedTenant = "tb" },
		"wrong pool": func(c *fleetCaller) {
			c.identity.PoolID = auth.FederationPoolID("tb")
			c.identity.VerifiedEvidence.PoolID = c.identity.PoolID
		},
		"client differs from evidence": func(c *fleetCaller) { c.identity.AuthorizedParty = "another-agent" },
		"expired evidence": func(c *fleetCaller) {
			c.identity.VerifiedEvidence.ExpiresAt = f.clock().Add(-time.Second)
		},
		"no binding evidence": func(c *fleetCaller) { c.identity.VerifiedEvidence.FederatedBindingID = "" },
		"workforce":           func(c *fleetCaller) { c.identity.IsWorkforce = true },
		"static source": func(c *fleetCaller) {
			c.identity.VerifiedEvidence = nil
			c.identity.AuthorizedParty, c.identity.ActorID = "", ""
		},
	}
	for name, mutate := range refused {
		c := fleetBoundDevice("ta", 1)
		mutate(&c)
		f.addCaller("ta-refused", c)
		r := f.want(f.do("ta-refused", "POST", "/receipts", receipt("x-"+strings.ReplaceAll(name, " ", "-")), ""), 403, "FLEET_DEVICE_CREDENTIAL_REQUIRED")
		if strings.Contains(string(r.body), "principal-") {
			t.Fatalf("%s: refusal names a principal: %s", name, r.body)
		}
	}
	// A plain non-workforce token (a static-source workload credential).
	plain := fleetCaller{tenant: "ta", identity: &models.WIFIdentity{PrincipalID: fleetDevicePrincipal("ta", 1)}}
	plain.access = &models.ResolvedAccess{Identity: *plain.identity, Roles: []models.IAMRole{models.RoleViewer}}
	f.addCaller("ta-static", plain)
	f.want(f.do("ta-static", "POST", "/receipts", receipt("static"), ""), 403, "FLEET_DEVICE_CREDENTIAL_REQUIRED")

	// Another enrolled device's binding cannot name the first device.
	other := receipt("0002")
	other["device_id"] = fleet.DeviceID("ta", fleetDevicePrincipal("ta", 1))
	f.want(f.do("ta-device2", "POST", "/receipts", other, ""), 403, "FLEET_DEVICE_MISMATCH")

	// The same principal presenting another binding is not the pinned one.
	dev, rec := f.storedDevice("ta", 1)
	dev.Binding = "device-9999"
	spec, _ := json.Marshal(dev)
	if _, err := f.store.Put(context.Background(), resources.Record{TenantID: "ta", Kind: fleet.KindDevice, ID: dev.ID, Spec: spec}, rec.Revision); err != nil {
		t.Fatal(err)
	}
	f.want(f.do("ta-device1", "POST", "/receipts", receipt("0003"), ""), 403, "FLEET_DEVICE_BINDING_MISMATCH")
	dev.Binding, dev.Agent = fleetBindingID(1), "another-agent"
	spec, _ = json.Marshal(dev)
	if _, err := f.store.Put(context.Background(), resources.Record{TenantID: "ta", Kind: fleet.KindDevice, ID: dev.ID, Spec: spec}, rec.Revision+1); err != nil {
		t.Fatal(err)
	}
	f.want(f.do("ta-device1", "POST", "/receipts", receipt("0004"), ""), 403, "FLEET_DEVICE_BINDING_MISMATCH")
}

// One shared service credential is one identity: two laptops presenting it
// are one device with one evidence record.
func TestFleetSharedCredentialIsOneDevice(t *testing.T) {
	f := newFleetFx(t)
	f.setup("canary")
	id := f.enroll("ta-admin", 1, "canary")
	f.addCaller("ta-laptop-a", fleetBoundDevice("ta", 1))
	f.addCaller("ta-laptop-b", fleetBoundDevice("ta", 1))
	a := f.want(f.do("ta-laptop-a", "POST", "/receipts", f.filesReceipt("files-a-0001", fleetDigest("a")), ""), 200, "")
	b := f.want(f.do("ta-laptop-b", "POST", "/receipts", f.filesReceipt("files-b-0001", fleetDigest("a")), ""), 200, "")
	if ra, rb := decodeResult(t, a), decodeResult(t, b); ra.DeviceID != id || rb.DeviceID != id {
		t.Fatalf("device IDs %s %s, want %s", ra.DeviceID, rb.DeviceID, id)
	}
	if n := f.evidenceCount("ta"); n != 1 {
		t.Fatalf("%d evidence records for one shared credential", n)
	}
	if devs := f.do("ta-op", "GET", "/devices", nil, ""); strings.Count(string(devs.body), `"principal_id"`) != 1 {
		t.Fatalf("%s", devs.body)
	}
}

func TestFleetEnrollByBinding(t *testing.T) {
	f := newFleetFx(t)
	f.setup("canary")
	body := func(agent, binding string) map[string]any {
		return map[string]any{"agent": agent, "binding": binding, "ring": "canary", "os": "macos"}
	}
	f.want(f.do("ta-admin", "POST", "/devices", body(fleetAgent, "no-such-binding"), ""), 400, "FLEET_BINDING_NOT_FOUND")
	f.want(f.do("ta-admin", "POST", "/devices", body("another-agent", fleetBindingID(1)), ""), 400, "FLEET_BINDING_NOT_FOUND")
	// Another tenant's binding does not exist here.
	seedFleetBinding(t, f.store, "tb", 7, nil)
	f.want(f.do("ta-admin", "POST", "/devices", body(fleetAgent, fleetBindingID(7)), ""), 400, "FLEET_BINDING_NOT_FOUND")
	seedFleetBinding(t, f.store, "ta", 8, func(b *agentfederation.Binding) { b.Disabled = true })
	f.want(f.do("ta-admin", "POST", "/devices", body(fleetAgent, fleetBindingID(8)), ""), 409, "FLEET_BINDING_DISABLED")
	seedFleetBinding(t, f.store, "ta", 9, func(b *agentfederation.Binding) { b.Issuer = "" })
	f.want(f.do("ta-admin", "POST", "/devices", body(fleetAgent, fleetBindingID(9)), ""), 409, "FLEET_BINDING_UNSUITABLE")

	// The principal is never supplied.
	withPrincipal := body(fleetAgent, fleetBindingID(1))
	withPrincipal["principal_id"] = fleetDevicePrincipal("ta", 2)
	r := f.want(f.do("ta-admin", "POST", "/devices", withPrincipal, ""), 400, "INVALID_SPEC")
	if r.details()["field"] != "principal_id" {
		t.Fatalf("%v", r.details())
	}
	f.want(f.do("ta-admin", "POST", "/devices", map[string]any{"binding": fleetBindingID(1), "ring": "canary", "os": "macos"}, ""), 400, "INVALID_SPEC")
	f.want(f.do("ta-admin", "POST", "/devices", body(fleetAgent, "Bad_ID"), ""), 400, "INVALID_SPEC")

	f.want(f.do("ta-admin", "POST", "/devices", body(fleetAgent, fleetBindingID(1)), ""), 201, "")
	dev, _ := f.storedDevice("ta", 1)
	if dev.PrincipalID != fleetDevicePrincipal("ta", 1) || dev.Agent != fleetAgent || dev.Binding != fleetBindingID(1) || len(dev.EnrollmentID) != 32 {
		t.Fatalf("stored device %+v", dev)
	}
	if dev.ID != fleet.DeviceID("ta", fleetDevicePrincipal("ta", 1)) {
		t.Fatalf("device ID %s", dev.ID)
	}
	f.want(f.do("ta-admin", "POST", "/devices", body(fleetAgent, fleetBindingID(1)), ""), 409, "FLEET_DEVICE_ALREADY_ENROLLED")
}

// A device record without an enrollment ID, agent or binding is not enrolled.
func TestFleetDeviceWithoutPinnedBindingIsNotEnrolled(t *testing.T) {
	f := newFleetFx(t)
	f.setup("canary")
	f.enroll("ta-admin", 1, "canary")
	dev, rec := f.storedDevice("ta", 1)
	f.want(f.do("ta-device1", "POST", "/receipts", f.filesReceipt("files-0001", fleetDigest("a")), ""), 200, "")
	code := "fpc_" + strings.Repeat("0", 32)
	dev.EnrollmentID, dev.Agent, dev.Binding = "", "", ""
	spec, _ := json.Marshal(dev)
	if _, err := f.store.Put(context.Background(), resources.Record{TenantID: "ta", Kind: fleet.KindDevice, ID: dev.ID, Spec: spec}, rec.Revision); err != nil {
		t.Fatal(err)
	}
	f.want(f.do("ta-device1", "POST", "/receipts", f.filesReceipt("files-0002", fleetDigest("a")), ""), 403, "FLEET_DEVICE_NOT_ENROLLED")
	// A developer receipt gets the refusal an unknown device gets, so it
	// cannot tell an unenrolled device from a missing one.
	dr := f.want(f.do("ta-dev1", "POST", "/receipts", f.developerReceipt("sign_in", "sign-0001", dev.ID, code, signInBody()), ""), 403, "FLEET_PRESENCE_REJECTED")
	ur := f.want(f.do("ta-dev1", "POST", "/receipts", f.developerReceipt("sign_in", "sign-0002", "dev-"+strings.Repeat("0", 24), code, signInBody()), ""), 403, "FLEET_PRESENCE_REJECTED")
	if string(dr.body) != string(ur.body) {
		t.Fatalf("an unenrolled device answers differently from an unknown one:\n%s\n%s", dr.body, ur.body)
	}
	d := f.want(f.do("ta-op", "GET", "/devices/"+dev.ID, nil, ""), 200, "")
	if strings.Contains(string(d.body), `"state":"verified"`) || strings.Contains(string(d.body), `"last_seen_at"`) {
		t.Fatalf("a device that is not enrolled shows evidence: %s", d.body)
	}
}

// blockEvidenceWrite makes the first KindEvidence write that match accepts
// wait until release, and reports when it is waiting.
func blockEvidenceWrite(t *testing.T, hs *fleetHookStore, match func(expected uint64) bool) (paused <-chan struct{}, release func()) {
	t.Helper()
	p, rel := make(chan struct{}), make(chan struct{})
	var once, relOnce sync.Once
	release = func() { relOnce.Do(func() { close(rel) }) }
	t.Cleanup(release)
	hs.beforePut = func(rec resources.Record, expected uint64) error {
		if rec.Kind != fleet.KindEvidence || !match(expected) {
			return nil
		}
		first := false
		once.Do(func() { first = true })
		if first {
			close(p)
			<-rel
		}
		return nil
	}
	return p, release
}

func (f *fleetFx) reEnroll(n int, expected uint64) fleet.Device {
	f.t.Helper()
	id := fleet.DeviceID("ta", fleetDevicePrincipal("ta", n))
	f.want(f.do("ta-admin", "DELETE", "/devices/"+id, nil, rev(expected)), 204, "")
	f.enroll("ta-admin", n, "canary")
	d, _ := f.storedDevice("ta", n)
	return d
}

func (f *fleetFx) async(who, path string, body any) <-chan fleetResp {
	out := make(chan fleetResp, 1)
	go func() {
		r, err := f.doErr(who, "POST", path, body, "")
		if err != nil {
			r = fleetResp{status: -1, body: []byte(err.Error())}
		}
		out <- r
	}()
	return out
}

// An in-flight device receipt across re-enrollment is refused and leaves
// nothing at the new enrollment's key.
func TestFleetInFlightDeviceReceiptAcrossReEnrollment(t *testing.T) {
	f := newFleetFx(t)
	f.setup("canary")
	f.enroll("ta-admin", 1, "canary")
	old, _ := f.storedDevice("ta", 1)
	hs := f.hook()
	paused, release := blockEvidenceWrite(t, hs, func(uint64) bool { return true })
	res := f.async("ta-device1", "/receipts", f.filesReceipt("files-0001", fleetDigest("a")))
	<-paused
	cur := f.reEnroll(1, 1)
	release()
	r := <-res
	f.want(r, 403, "FLEET_DEVICE_NOT_ENROLLED")
	if strings.Contains(string(r.body), "fpc_") {
		t.Fatalf("presence code issued: %s", r.body)
	}
	if cur.EnrollmentID == old.EnrollmentID {
		t.Fatal("enrollment ID reused")
	}
	if f.evidenceExists("ta", cur) || f.evidenceExists("ta", old) || f.evidenceCount("ta") != 0 {
		t.Fatalf("evidence left behind (%d records)", f.evidenceCount("ta"))
	}
	// The new enrollment works.
	f.want(f.do("ta-device1", "POST", "/receipts", f.filesReceipt("files-0002", fleetDigest("a")), ""), 200, "")
	if !f.evidenceExists("ta", cur) {
		t.Fatal("no evidence at the new enrollment's key")
	}
}

// The same for a developer receipt.
func TestFleetInFlightDeveloperReceiptAcrossReEnrollment(t *testing.T) {
	f := newFleetFx(t)
	f.setup("canary")
	id := f.enroll("ta-admin", 1, "canary")
	code := f.presence(f.want(f.do("ta-device1", "POST", "/receipts", f.filesReceipt("files-0001", fleetDigest("a")), ""), 200, ""))
	hs := f.hook()
	paused, release := blockEvidenceWrite(t, hs, func(expected uint64) bool { return expected > 0 })
	res := f.async("ta-dev1", "/receipts", f.developerReceipt("sign_in", "sign-0001", id, code, signInBody()))
	<-paused
	cur := f.reEnroll(1, 1)
	release()
	f.want(<-res, 403, "FLEET_DEVICE_NOT_ENROLLED")
	if f.evidenceExists("ta", cur) || f.evidenceCount("ta") != 0 {
		t.Fatalf("evidence left behind (%d records)", f.evidenceCount("ta"))
	}
}

// A best-effort evidence delete from the old enrollment that runs late never
// reaches the new enrollment's evidence.
func TestFleetLateEvidenceDeleteFromOldEnrollment(t *testing.T) {
	f := newFleetFx(t)
	f.setup("canary")
	id := f.enroll("ta-admin", 1, "canary")
	f.want(f.do("ta-device1", "POST", "/receipts", f.filesReceipt("files-0001", fleetDigest("a")), ""), 200, "")
	old, _ := f.storedDevice("ta", 1)

	hs := f.hook()
	p, rel := make(chan struct{}), make(chan struct{})
	var once, relOnce sync.Once
	release := func() { relOnce.Do(func() { close(rel) }) }
	t.Cleanup(release)
	hs.deleteErr = func(_, kind, _ string) error {
		if kind != fleet.KindEvidence {
			return nil
		}
		first := false
		once.Do(func() { first = true })
		if first {
			close(p)
			<-rel
		}
		return nil
	}
	done := make(chan fleetResp, 1)
	go func() {
		r, err := f.doErr("ta-admin", "DELETE", "/devices/"+id, nil, rev(1))
		if err != nil {
			r = fleetResp{status: -1, body: []byte(err.Error())}
		}
		done <- r
	}()
	<-p
	f.enroll("ta-admin", 1, "canary")
	cur, _ := f.storedDevice("ta", 1)
	f.want(f.do("ta-device1", "POST", "/receipts", f.filesReceipt("files-0002", fleetDigest("a")), ""), 200, "")
	release()
	if r := <-done; r.status != 204 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	if !f.evidenceExists("ta", cur) {
		t.Fatal("the late delete removed the new enrollment's evidence")
	}
	if f.evidenceExists("ta", old) {
		t.Fatal("the old enrollment's evidence was not cleaned up")
	}
}

// A presence code issued to an earlier enrollment is refused, and the new
// enrollment issues its own.
func TestFleetPresenceCodeDoesNotSurviveReEnrollment(t *testing.T) {
	f := newFleetFx(t)
	f.setup("canary")
	id := f.enroll("ta-admin", 1, "canary")
	oldCode := f.presence(f.want(f.do("ta-device1", "POST", "/receipts", f.filesReceipt("files-0001", fleetDigest("a")), ""), 200, ""))
	f.reEnroll(1, 1)
	f.want(f.do("ta-dev1", "POST", "/receipts", f.developerReceipt("sign_in", "sign-0001", id, oldCode, signInBody()), ""), 403, "FLEET_PRESENCE_REJECTED")
	newCode := f.presence(f.want(f.do("ta-device1", "POST", "/receipts", f.filesReceipt("files-0002", fleetDigest("a")), ""), 200, ""))
	if newCode == oldCode {
		t.Fatal("presence code was not rotated")
	}
	f.want(f.do("ta-dev1", "POST", "/receipts", f.developerReceipt("sign_in", "sign-0002", id, oldCode, signInBody()), ""), 403, "FLEET_PRESENCE_REJECTED")
	f.want(f.do("ta-dev1", "POST", "/receipts", f.developerReceipt("sign_in", "sign-0003", id, newCode, signInBody()), ""), 200, "")
}

// Evidence stored for another enrollment under this enrollment's key is
// ignored, as missing.
func TestFleetEvidenceOfAnotherEnrollmentIsIgnored(t *testing.T) {
	f := newFleetFx(t)
	f.setup("canary")
	id := f.enroll("ta-admin", 1, "canary")
	dev, _ := f.storedDevice("ta", 1)
	spec, _ := json.Marshal(fleet.Evidence{DeviceID: id, EnrollmentID: "someone-else"})
	if _, err := f.store.Put(context.Background(), resources.Record{TenantID: "ta", Kind: fleet.KindEvidence, ID: fleet.EvidenceID(dev.ID, dev.EnrollmentID), Spec: spec}, 0); err != nil {
		t.Fatal(err)
	}
	f.want(f.do("ta-dev1", "POST", "/receipts", f.developerReceipt("sign_in", "sign-0001", id, "fpc_"+strings.Repeat("0", 32), signInBody()), ""), 403, "FLEET_PRESENCE_REJECTED")
}
