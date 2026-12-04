package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/fleet"
	"github.com/vamsiramakrishnan/aiplex/pkg/hooks"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// The simulation's merge-condition checks: identity, enrollment isolation,
// crash recovery and named content-policy rehearsals, exercised together with
// the 100 devices. Each check asserts exact counts, and the totals are
// asserted again by simAssertTallies.

// simPutHook and simDeleteHook let a phase fail or pause the store calls of
// the handler under test. The hook is read atomically because the HTTP server
// runs handlers on its own goroutines.
type (
	simPutHook    = func(rec resources.Record, expected uint64) error
	simDeleteHook = func(tenant, kind, id string) error
)

// simConditions is the state the checks share.
type simConditions struct {
	bRule     map[string]any // tenant B's named content_policy
	bRevision uint64
}

const (
	simPilotFirst = 3000 // binding numbers of the crash-recovery scenario's devices
	simStaticDev  = 8    // tenant B device whose principal a static-source credential claims
	simLaptopDev  = 0    // tenant B device whose binding credential five laptops share
	simLaptops    = 5
)

func (s *sim) addConditionCallers(store resources.Store) {
	// A static-source workload credential: it names the principal of tenant B
	// device 8, but carries no federated agent identity binding evidence.
	static := fleetCaller{tenant: "other", identity: &models.WIFIdentity{PrincipalID: fleetDevicePrincipal("other", 2000+simStaticDev)}}
	static.access = &models.ResolvedAccess{Identity: *static.identity, Roles: []models.IAMRole{models.RoleViewer}}
	s.callers["b-static-source"] = static
	// Laptops presenting one shared binding credential.
	for i := 1; i <= simLaptops; i++ {
		s.callers[fmt.Sprintf("b-laptop-%d", i)] = fleetBoundDevice("other", 2000+simLaptopDev)
	}
	// Two devices of the crash-recovery scenario, outside the 100, and one
	// more binding for an enrollment into a retired ring.
	for i := 0; i < 2; i++ {
		n := simPilotFirst + i
		seedFleetBinding(s.t, store, "tenant", n, nil)
		d := &simDev{tenant: "A", idx: 900 + i, behavior: bhNormal, ring: fmt.Sprintf("pilot%d", i+1),
			principal: fleetDevicePrincipal("tenant", n), binding: fleetBindingID(n),
			deviceWho: fmt.Sprintf("a-pilot-device-%d", i), devWho: fmt.Sprintf("a-pilot-dev-%d", i)}
		dev := apUser(fmt.Sprintf("sim-pilot-%d", i), "platform-eng")
		d.devPrincipal = dev.PrincipalID
		s.callers[d.deviceWho] = fleetBoundDevice("tenant", n)
		c := fleetCaller{tenant: "tenant", identity: dev, access: &models.ResolvedAccess{Identity: *dev, Scopes: apAllScopes, Roles: []models.IAMRole{models.RoleViewer}}}
		s.callers[d.devWho] = c
		s.pilot = append(s.pilot, d)
	}
	seedFleetBinding(s.t, store, "tenant", simPilotFirst+2, nil)
}

func (s *sim) failPuts(fn simPutHook) (restore func()) {
	s.putHook.Store(&fn)
	return func() { s.putHook.Store(nil) }
}

// blockEvidencePut makes the first evidence write wait until release, and
// reports when it is waiting.
func (s *sim) blockEvidencePut() (paused <-chan struct{}, release func()) {
	p, rel := make(chan struct{}), make(chan struct{})
	var once, relOnce sync.Once
	releaseOnce := func() { relOnce.Do(func() { close(rel) }) }
	s.t.Cleanup(releaseOnce)
	fn := func(rec resources.Record, _ uint64) error {
		if rec.Kind != fleet.KindEvidence {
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
	s.putHook.Store(&fn)
	return p, func() { releaseOnce(); s.putHook.Store(nil) }
}

func (s *sim) waitPaused(paused <-chan struct{}) {
	s.t.Helper()
	select {
	case <-paused:
	case <-time.After(10 * time.Second):
		s.t.Fatal("the receipt never reached its evidence write")
	}
}

func (s *sim) admin(tenant string) string {
	if tenant == "B" {
		return "b-admin"
	}
	return "a-admin"
}

func (s *sim) rolloutOf(tenant, id string) (resources.Record, fleet.Rollout) {
	s.t.Helper()
	rec, err := s.store.Get(context.Background(), tenant, fleet.KindRollout, id)
	if err != nil {
		s.t.Fatalf("rollout %s: %v", id, err)
	}
	var ro fleet.Rollout
	if err := json.Unmarshal(rec.Spec, &ro); err != nil {
		s.t.Fatal(err)
	}
	return rec, ro
}

func (s *sim) claimOwner(tenant, ring string) string {
	rec, err := s.store.Get(context.Background(), tenant, fleet.KindClaim, fleet.ClaimID(ring, "linux"))
	if err != nil {
		return ""
	}
	var cs fleetClaimSpec
	_ = json.Unmarshal(rec.Spec, &cs)
	return cs.Rollout
}

func simActions(ro fleet.Rollout) string {
	var out []string
	for _, d := range ro.Status.Decisions {
		out = append(out, string(d.Action))
	}
	return strings.Join(out, ",")
}

func (s *sim) evidenceCount(tenant string) int {
	s.t.Helper()
	recs, err := s.store.List(context.Background(), tenant, fleet.KindEvidence)
	if err != nil {
		s.t.Fatal(err)
	}
	return len(recs)
}

func (s *sim) wantEvidence(what, tenant string, want int) {
	s.t.Helper()
	if got := s.evidenceCount(tenant); got != want {
		s.t.Errorf("%s: %d evidence records in tenant %s, want %d", what, got, tenant, want)
	}
}

// detail reads one device as an operator sees it.
func (s *sim) detail(d *simDev) (FleetDeviceDetail, fleet.Device) {
	s.t.Helper()
	r := s.fleetCall("device "+d.id, s.admin(d.tenant), "GET", "/devices/"+d.id, nil, "", 200, "")
	var det FleetDeviceDetail
	if err := json.Unmarshal(r.body, &det); err != nil {
		s.t.Fatal(err, string(r.body))
	}
	var dev fleet.Device
	if err := json.Unmarshal(det.Device.Spec, &dev); err != nil {
		s.t.Fatal(err)
	}
	return det, dev
}

// seedModelArmorPolicy stores a Model Armor hook policy for a rollout to name.
// The simulation has no Model Armor service, and the ledger records of its
// rehearsals are seeded, so the policy is scoped to an access point that
// carries no traffic: the real model calls of the 100 devices never run it.
func (s *sim) seedModelArmorPolicy(tenant, id, phase string) uint64 {
	s.t.Helper()
	spec, err := json.Marshal(hooks.Policy{ID: id, Scope: hooks.Scope{Kind: hooks.ScopeAccessPoint, ID: "rehearsal-only"}, NonText: "deny", Hooks: []hooks.Hook{{
		ID: "armor", Type: hooks.TypeModelArmor, Phases: []string{phase},
		ModelArmor: &hooks.ModelArmorConfig{Template: "projects/aiplex-sim/locations/us-central1/templates/sdp", IdentityRef: "armor-scanner", Action: hooks.ActionDeny},
	}}})
	if err != nil {
		s.t.Fatal(err)
	}
	rec, err := s.store.Put(context.Background(), resources.Record{TenantID: tenant, Kind: hooks.Kind, ID: id, Spec: spec}, 0)
	if err != nil {
		s.t.Fatal(err)
	}
	return rec.Revision
}

func simRule(hook string, revision uint64, phase string) map[string]any {
	return map[string]any{"hook": hook, "policy_revision": revision, "phase": phase, "rule": "sdp_match"}
}

// preparing asserts a status report of a rollout that is still preparing:
// no ring is targeted and no gate is met.
func (s *sim) preparing(what string, rep fleet.RolloutReport) {
	s.t.Helper()
	if rep.State != fleet.StatePreparing || rep.Stage != 0 {
		s.t.Errorf("%s: state %s stage %d, want preparing", what, rep.State, rep.Stage)
	}
	for _, rr := range rep.Rings {
		if rr.Targeted || rr.GateMet != nil {
			s.t.Errorf("%s: ring %s targeted %v, gate met %v", what, rr.Ring, rr.Targeted, rr.GateMet)
		}
	}
}

// createAInterrupted: tenant A's create fails after its first claim, leaves a
// preparing rollout holding that claim, and the same create resumes it.
func (s *sim) createAInterrupted() {
	const id = "claude-code-a"
	body := simRollout(id, fleetDigest("a"), fleetDigest("b"), "canary", "early", "broad")
	restore := s.failPuts(func(rec resources.Record, _ uint64) error {
		if rec.Kind == fleet.KindClaim && rec.ID == fleet.ClaimID("early", "linux") {
			return errors.New("store down")
		}
		return nil
	})
	s.fleetCall("A create with the store down after the first claim", "a-admin", "PUT", "/rollouts/"+id, body, "", 503, "FLEET_UNAVAILABLE")
	restore()
	rec, ro := s.rolloutOf("tenant", id)
	if rec.Revision != 1 || ro.Status.State != fleet.StatePreparing || s.claimOwner("tenant", "canary") != id || s.claimOwner("tenant", "early") != "" || s.claimOwner("tenant", "broad") != "" {
		s.t.Fatalf("A after the interruption: revision %d state %s, claims %q %q %q", rec.Revision, ro.Status.State, s.claimOwner("tenant", "canary"), s.claimOwner("tenant", "early"), s.claimOwner("tenant", "broad"))
	}
	s.preparing("A while preparing", s.status("A"))

	r := s.fleetCall("A create resumed", "a-admin", "PUT", "/rollouts/"+id, body, "", 200, "")
	rec, ro = s.rolloutOf("tenant", id)
	if r.revision() != 2 || rec.Revision != 2 || ro.Status.State != fleet.StateActive || simActions(ro) != "create,activate" {
		s.t.Errorf("A resumed: response revision %d, stored %d, state %s, decisions %s", r.revision(), rec.Revision, ro.Status.State, simActions(ro))
	}
	for _, ring := range []string{"canary", "early", "broad"} {
		if s.claimOwner("tenant", ring) != id {
			s.t.Errorf("A claim %s names %q", ring, s.claimOwner("tenant", ring))
		}
	}
	s.count(s.counters, "creates resumed after a failed write")
}

// createBActivationFails: tenant B's create fails at its activation write
// (after every claim), then two identical retries race and both finish with
// the same revision. B's rollout names a Model Armor sensitive-data rule.
func (s *sim) createBActivationFails() {
	const id = "claude-code-b"
	s.conds.bRevision = s.seedModelArmorPolicy("other", "dlp", hooks.PhaseRequest)
	s.conds.bRule = simRule("dlp/armor", s.conds.bRevision, "request")
	body := simRollout(id, fleetDigest("c"), fleetDigest("d"), "all")
	body["content_policy"] = s.conds.bRule
	restore := s.failPuts(func(rec resources.Record, expected uint64) error {
		if rec.Kind == fleet.KindRollout && expected == 1 {
			return errors.New("store down")
		}
		return nil
	})
	s.fleetCall("B create with the store down at activation", "b-admin", "PUT", "/rollouts/"+id, body, "", 503, "FLEET_UNAVAILABLE")
	restore()
	rec, ro := s.rolloutOf("other", id)
	if rec.Revision != 1 || ro.Status.State != fleet.StatePreparing || s.claimOwner("other", "all") != id {
		s.t.Fatalf("B after the interruption: revision %d state %s claim %q", rec.Revision, ro.Status.State, s.claimOwner("other", "all"))
	}
	s.preparing("B while preparing", s.status("B"))

	var wg sync.WaitGroup
	start := make(chan struct{})
	var res [2]fleetResp
	var errs [2]error
	for i := range res {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			res[i], errs[i] = s.call("b-admin", "PUT", "/api/v1/fleet/rollouts/"+id, body, "")
		}(i)
	}
	close(start)
	wg.Wait()
	for i := range res {
		s.expect(fmt.Sprintf("B create retry %d", i+1), res[i], errs[i], 200, "")
	}
	rec, ro = s.rolloutOf("other", id)
	if res[0].revision() != 2 || res[1].revision() != 2 || rec.Revision != 2 || ro.Status.State != fleet.StateActive || simActions(ro) != "create,activate" {
		s.t.Errorf("B retries: revisions %d and %d, stored %d, state %s, decisions %s", res[0].revision(), res[1].revision(), rec.Revision, ro.Status.State, simActions(ro))
	}
	if ro.ContentPolicy == nil || ro.ContentPolicy.Hook != "dlp/armor" || ro.ContentPolicy.PolicyRevision != s.conds.bRevision || ro.ContentPolicy.Phase != "request" || ro.ContentPolicy.Rule != "sdp_match" {
		s.t.Errorf("B content policy: %+v", ro.ContentPolicy)
	}
	s.count(s.counters, "creates resumed after a failed write")
	s.counters["racing identical retries"] = 2
}

// identity: only the device's own binding credential reports for it.
func (s *sim) identityChecks() {
	dev, other := s.pick("B", simStaticDev, simStaticDev)[0], s.pick("B", simStaticDev+1, simStaticDev+1)[0]
	files := func(label string) map[string]any {
		return s.filesBody(dev.rid(label), s.clock(), fleet.StageVerify, s.desired(dev), fleet.FileCurrent)
	}
	s.receipt("static-source workload credential", "b-static-source", files("static"), 403, "FLEET_DEVICE_CREDENTIAL_REQUIRED")
	s.receipt("workforce credential of the developer", dev.devWho, files("workforce"), 403, "FLEET_DEVICE_CREDENTIAL_REQUIRED")
	named := files("named")
	named["device_id"] = dev.id
	s.receipt("another device's binding naming this device", other.deviceWho, named, 403, "FLEET_DEVICE_MISMATCH")
	s.checkCounts("refused credentials", "B")

	// Five laptops share one binding credential: one device, one evidence record.
	laptop := s.pick("B", simLaptopDev, simLaptopDev)[0]
	s.wantEvidence("before the laptops", "other", 28)
	for i := 1; i <= simLaptops; i++ {
		res := s.receipt(fmt.Sprintf("laptop %d", i), fmt.Sprintf("b-laptop-%d", i),
			s.filesBody(laptop.rid(fmt.Sprintf("laptop-%d", i)), s.clock(), fleet.StageVerify, s.desired(laptop), fleet.FileCurrent), 200, "")
		if res.DeviceID != laptop.id || res.PresenceCode == "" {
			s.t.Errorf("laptop %d reported for %s, want %s", i, res.DeviceID, laptop.id)
		}
	}
	s.wantEvidence("after five laptops on one binding", "other", 29)
	s.counters["laptops sharing one binding"] = simLaptops
	// Files are reported; sign-in and inference are not.
	s.set([]*simDev{laptop}, fleet.StatePending, true)
	s.checkCounts("shared credential", "B")
}

// cpEvidence is the content-policy evidence of a device report.
func cpEvidence(dr fleet.DeviceReport) fleet.EvidenceStatus {
	for _, e := range dr.Evidence {
		if e.Kind == fleet.EvidenceContentPolicy {
			return e
		}
	}
	return fleet.EvidenceStatus{}
}

func (s *sim) tallyClaim(e fleet.EvidenceStatus) string {
	key := e.Outcome + " " + e.Reason
	if e.Claim != "" {
		key = e.Outcome + " " + e.Claim
	}
	s.count(s.claims, key)
	return key
}

// rehearsals: tenant B names a Model Armor sdp_match rule at the stored
// policy revision. Only a deny of that rule at that revision is enforced.
func (s *sim) rehearsals() {
	rev := s.conds.bRevision
	armor := func(revision uint64) *usageledger.HookSummary {
		return fleetDenySummary("dlp/armor", "model_armor", "request", revision, "sdp_match")
	}
	cases := []struct {
		idx                  int
		summary              *usageledger.HookSummary
		outcome, reason, why string
	}{
		{25, armor(rev), fleet.OutcomeEnforced, "", "the named rule at the rollout's revision"},
		{26, fleetDenySummary("p/size", "size_limit", "request", rev, "max_chars"), fleet.OutcomeUnverified, fleet.ReasonUnrelatedDeny, "a size limit deny"},
		{27, armor(0), fleet.OutcomeUnverified, fleet.ReasonPolicyRevisionUnknown, "the revision is absent"},
		{28, armor(rev + 1), fleet.OutcomeUnverified, fleet.ReasonPolicyRevisionMismatch, "another revision"},
		{29, nil, fleet.OutcomeUnverified, fleet.ReasonHookResultMissing, "the named hook's result is omitted"},
	}
	for _, c := range cases {
		d := s.pick("B", c.idx, c.idx)[0]
		request := fmt.Sprintf("sim-cp-%s-%03d", d.tenant, d.idx)
		s.seedRecord("other", request, d.devPrincipal, usageledger.PlaneLLM, usageledger.SourceManaged, usageledger.StatusDenied, c.summary)
		res := s.exchange(d, "content_policy", "cp-named", request)
		if res.Outcome != c.outcome || res.Reason != c.reason {
			s.t.Errorf("%s: %s %s, want %s %s", c.why, res.Outcome, res.Reason, c.outcome, c.reason)
		}
		det, _ := s.detail(d)
		e := cpEvidence(det.Report)
		s.tallyClaim(e)
		if c.outcome == fleet.OutcomeEnforced {
			if e.Claim != fleet.ClaimRuleMatched || e.Hook != "dlp/armor" || e.State == fleet.StateUnknown {
				s.t.Errorf("%s: claim %q hook %q", c.why, e.Claim, e.Hook)
			}
		} else if e.Claim != "" || e.Hook != "" || e.Reason != c.reason {
			s.t.Errorf("%s: status %+v", c.why, e)
		}
	}
	s.checkCounts("named rehearsals", "B")
}

// checkGenericClaims reads tenant A's content-policy evidence, from a status
// report taken after the first reports: its rollout is generic, so a managed
// hook's deny, a size limit included, is enforced with the generic claim.
func (s *sim) checkGenericClaims(reports map[string]fleet.DeviceReport) {
	for _, d := range s.of("A", "") {
		if !d.is(bhPolicyOK, bhPolicyNot) {
			continue
		}
		e := cpEvidence(reports[d.id])
		s.tallyClaim(e)
		switch {
		case d.is(bhPolicyOK):
			hook := "p/h"
			if d.idx == 46 {
				hook = "p/size"
			}
			if e.Outcome != fleet.OutcomeEnforced || e.Claim != fleet.ClaimHookDenied || e.Hook != hook {
				s.t.Errorf("%s generic rehearsal: %+v", d.rid(""), e)
			}
		default:
			if e.Outcome != fleet.OutcomeNotEnforced || e.Reason != fleet.ReasonPolicyNotEnforced || e.Claim != "" {
				s.t.Errorf("%s allowed exchange: %+v", d.rid(""), e)
			}
		}
	}
}

// reEnroll deletes and enrolls the device again and returns the enrollment
// IDs before and after.
func (s *sim) reEnroll(d *simDev) (before, after string) {
	s.t.Helper()
	who := s.admin(d.tenant)
	det, old := s.detail(d)
	s.fleetCall("delete "+d.id, who, "DELETE", "/devices/"+d.id, nil, fmt.Sprint(det.Device.Revision), 204, "")
	s.fleetCall("enroll "+d.id, who, "POST", "/devices", map[string]any{"agent": fleetAgent, "binding": d.binding, "ring": d.ring, "os": "linux"}, "", 201, "")
	_, cur := s.detail(d)
	if old.EnrollmentID == "" || cur.EnrollmentID == "" || old.EnrollmentID == cur.EnrollmentID || cur.ID != d.id {
		s.t.Errorf("%s enrollment IDs %q then %q", d.rid(""), old.EnrollmentID, cur.EnrollmentID)
	}
	s.counters["devices re-enrolled"]++
	return old.EnrollmentID, cur.EnrollmentID
}

func (s *sim) evidenceStored(d *simDev, enrollment string) bool {
	_, err := s.store.Get(context.Background(), s.tenantID(d), fleet.KindEvidence, fleet.EvidenceID(d.id, enrollment))
	return err == nil
}

func (s *sim) signInBody(d *simDev, label string, code string) map[string]any {
	body := s.devBody(d, "sign_in", d.rid(label), map[string]any{"sign_in": map[string]any{
		"named_context_matches": true, "active_context_matches": true, "url_source": "context"}})
	body["presence_code"] = code
	return body
}

// enrollmentIsolation re-enrolls tenant B devices mid-run.
func (s *sim) enrollmentIsolation() {
	s.wantEvidence("before re-enrollment", "other", 29)
	re := s.pick("B", 10, 14)
	old := map[*simDev]string{}
	for _, d := range re {
		old[d] = d.code
		before, after := s.reEnroll(d)
		if s.evidenceStored(d, after) {
			s.t.Errorf("%s: evidence exists under the new enrollment", d.rid(""))
		}
		if s.evidenceStored(d, before) {
			s.t.Errorf("%s: evidence of the old enrollment remains", d.rid(""))
		}
		s.receipt(d.rid("old code")+" after re-enrollment", d.devWho, s.signInBody(d, "old-code", old[d]), 403, "FLEET_PRESENCE_REJECTED")
		det, _ := s.detail(d)
		if det.Report.State != fleet.StateUnknown || det.Report.Reason != fleet.ReasonNoDeviceReceipt || det.Report.LastSeenAt != nil {
			s.t.Errorf("%s after re-enrollment: %+v", d.rid(""), det.Report)
		}
	}
	s.set(re, fleet.StateUnknown, false)
	s.wantEvidence("after five re-enrollments", "other", 24)
	s.checkCounts("re-enrolled", "B")

	// The new enrollment issues its own code; the old one stays refused.
	d := re[0]
	res := s.receipt(d.rid("again"), d.deviceWho, s.filesBody(d.rid("again"), s.clock(), fleet.StageVerify, s.desired(d), fleet.FileCurrent), 200, "")
	if res.PresenceCode == "" || res.PresenceCode == old[d] {
		s.t.Errorf("%s: presence code not rotated", d.rid(""))
	}
	d.code = res.PresenceCode
	s.receipt(d.rid("old code")+" again", d.devWho, s.signInBody(d, "old-code-2", old[d]), 403, "FLEET_PRESENCE_REJECTED")
	if r := s.receipt(d.rid("new code"), d.devWho, s.signInBody(d, "new-code", d.code), 200, ""); r.Outcome != fleet.OutcomeSignedIn {
		s.t.Errorf("%s sign-in with the new code: %+v", d.rid(""), r)
	}
	s.wantEvidence("after the first new report", "other", 25)
	// Files and sign-in are on the new enrollment; the old inference is gone.
	s.set([]*simDev{d}, fleet.StatePending, true)
	s.checkCounts("first report after re-enrollment", "B")

	// A device receipt and a developer receipt paused at their evidence write
	// while their device is re-enrolled are refused and leave nothing behind.
	devDevice, devDeveloper := s.pick("B", 20, 20)[0], s.pick("B", 21, 21)[0]
	for _, c := range []struct {
		d     *simDev
		label string
		send  func(d *simDev)
	}{
		{devDevice, "device receipt", func(d *simDev) {
			s.receipt("in-flight device receipt", d.deviceWho, s.filesBody(d.rid("inflight"), s.clock(), fleet.StageVerify, s.desired(d), fleet.FileCurrent), 403, "FLEET_DEVICE_NOT_ENROLLED")
		}},
		{devDeveloper, "developer receipt", func(d *simDev) {
			s.receipt("in-flight developer receipt", d.devWho, s.signInBody(d, "inflight", d.code), 403, "FLEET_DEVICE_NOT_ENROLLED")
		}},
	} {
		before := s.evidenceCount("other")
		paused, release := s.blockEvidencePut()
		done := make(chan struct{})
		go func() { defer close(done); c.send(c.d) }()
		s.waitPaused(paused)
		_, after := s.reEnroll(c.d)
		release()
		<-done
		// The old enrollment's record was deleted by the re-enrollment; the
		// paused write must not have left one at either key.
		s.wantEvidence("after the in-flight "+c.label, "other", before-1)
		if s.evidenceStored(c.d, after) {
			s.t.Errorf("in-flight %s left evidence under the new enrollment", c.label)
		}
		s.counters["receipts refused across a re-enrollment"]++
	}
	s.set([]*simDev{devDevice, devDeveloper}, fleet.StateUnknown, false)
	s.checkCounts("in-flight receipts", "B")
}

// crashRecoveryAndRings: a rollout interrupted after its first claim does not
// count while preparing, resumes, and its rings keep it when one is retired.
func (s *sim) crashRecoveryAndRings() {
	const id = "claude-code-pilot"
	p1, p2 := s.pilot[0], s.pilot[1]
	revision := s.seedModelArmorPolicy("tenant", "dlp-resp", hooks.PhaseResponse)
	s.seedRings("a-admin", []string{"pilot1", "pilot2"}, [][3]int{{100, 1, 0}, {100, 1, 0}})
	body := simRollout(id, fleetDigest("e"), fleetDigest("f"), "pilot1", "pilot2")
	body["content_policy"] = simRule("dlp-resp/armor", revision, "response")
	restore := s.failPuts(func(rec resources.Record, _ uint64) error {
		if rec.Kind == fleet.KindClaim && rec.ID == fleet.ClaimID("pilot2", "linux") {
			return errors.New("store down")
		}
		return nil
	})
	s.fleetCall("pilot create with the store down after the first claim", "a-admin", "PUT", "/rollouts/"+id, body, "", 503, "FLEET_UNAVAILABLE")
	restore()
	if rec, ro := s.rolloutOf("tenant", id); rec.Revision != 1 || ro.Status.State != fleet.StatePreparing || s.claimOwner("tenant", "pilot1") != id || s.claimOwner("tenant", "pilot2") != "" {
		s.t.Fatalf("pilot after the interruption: revision %d state %s", rec.Revision, ro.Status.State)
	}

	// While it is preparing the devices report, but nothing counts for it.
	for _, d := range s.pilot {
		r := s.fleetCall("enroll "+d.rid(""), "a-admin", "POST", "/devices", map[string]any{"agent": fleetAgent, "binding": d.binding, "ring": d.ring, "os": "linux"}, "", 201, "")
		var rec struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(r.body, &rec)
		d.id = rec.ID
		res := s.receipt(d.rid("files"), d.deviceWho, s.filesBody(d.rid("files"), s.clock(), fleet.StageVerify, fleetDigest("e"), fleet.FileCurrent), 200, "")
		d.code = res.PresenceCode
	}
	for _, d := range s.pilot {
		s.receipt(d.rid("signin"), d.devWho, s.signInBody(d, "signin", d.code), 200, "")
	}
	ok := "sim-pilot-ok"
	s.seedRecord("tenant", ok, p1.devPrincipal, usageledger.PlaneLLM, usageledger.SourceManaged, usageledger.StatusOK, nil)
	s.receipt(p1.rid("preparing"), p1.devWho, s.devBody(p1, "inference", p1.rid("preparing"), map[string]any{"inference": map[string]any{"request_id": ok, "harness": "claude-code"}}), 409, "FLEET_DEVICE_NOT_IN_ROLLOUT")
	if det, _ := s.detail(p1); det.RolloutID != "" {
		s.t.Errorf("a preparing rollout resolved for %s: %s", p1.id, det.RolloutID)
	}
	rep := s.fleetStatus("a-admin", id)
	s.preparing("pilot while preparing", rep)
	if rep.Rings[0].Counts.Verified != 0 || rep.Rings[1].Counts.Verified != 0 {
		s.t.Errorf("a preparing rollout counted devices: %+v", rep.Rings)
	}

	r := s.fleetCall("pilot create resumed", "a-admin", "PUT", "/rollouts/"+id, body, "", 200, "")
	rec, ro := s.rolloutOf("tenant", id)
	if r.revision() != 2 || rec.Revision != 2 || ro.Status.State != fleet.StateActive || simActions(ro) != "create,activate" {
		s.t.Errorf("pilot resumed: response revision %d, stored %d, state %s, decisions %s", r.revision(), rec.Revision, ro.Status.State, simActions(ro))
	}
	s.count(s.counters, "creates resumed after a failed write")
	if det, _ := s.detail(p1); det.RolloutID != id {
		s.t.Errorf("after activation %s resolves %q", p1.id, det.RolloutID)
	}

	// A named response-phase rule: enforced on one attempt, MULTIPLE_ATTEMPTS on two.
	single := fleetDenySummary("dlp-resp/armor", "model_armor", "response", revision, "sdp_match")
	for _, c := range []struct {
		d        *simDev
		attempts int
		outcome  string
		reason   string
	}{{p1, 1, fleet.OutcomeEnforced, ""}, {p2, 2, fleet.OutcomeUnverified, fleet.ReasonMultipleAttempts}} {
		request := fmt.Sprintf("sim-pilot-cp-%d", c.attempts)
		s.seedRecordAttempts("tenant", request, c.d.devPrincipal, usageledger.PlaneLLM, usageledger.SourceManaged, usageledger.StatusDenied, single, c.attempts)
		res := s.exchange(c.d, "content_policy", "cp", request)
		if res.Outcome != c.outcome || res.Reason != c.reason {
			s.t.Errorf("%d attempts: %s %s, want %s %s", c.attempts, res.Outcome, res.Reason, c.outcome, c.reason)
		}
		det, _ := s.detail(c.d)
		e := cpEvidence(det.Report)
		s.tallyClaim(e)
		if c.outcome == fleet.OutcomeEnforced && (e.Claim != fleet.ClaimRuleMatched || e.Hook != "dlp-resp/armor") {
			s.t.Errorf("pilot named claim: %+v", e)
		}
	}

	// Retire a ring that is still referenced: it cannot be deleted, and its
	// devices keep resolving the rollout.
	ring := s.fleetCall("pilot1", "a-admin", "GET", "/rings/pilot1", nil, "", 200, "")
	retire := ringBody("pilot1", 100, 1, 0)
	retire["retired"] = true
	ring = s.fleetCall("retire pilot1", "a-admin", "PUT", "/rings/pilot1", retire, fmt.Sprint(ring.revision()), 200, "")
	s.fleetCall("delete the retired ring pilot1", "a-admin", "DELETE", "/rings/pilot1", nil, fmt.Sprint(ring.revision()), 409, "FLEET_RING_IN_USE")
	two := s.fleetCall("pilot2", "a-admin", "GET", "/rings/pilot2", nil, "", 200, "")
	s.fleetCall("delete the live ring pilot2", "a-admin", "DELETE", "/rings/pilot2", nil, fmt.Sprint(two.revision()), 409, "FLEET_RING_NOT_RETIRED")
	s.fleetCall("enroll into the retired ring", "a-admin", "POST", "/devices", map[string]any{"agent": fleetAgent, "binding": fleetBindingID(simPilotFirst + 2), "ring": "pilot1", "os": "linux"}, "", 409, "FLEET_RING_RETIRED")
	// Stage 0 targets the first ring only, retired or not.
	for i, d := range s.pilot {
		det, _ := s.detail(d)
		if det.RolloutID != id || det.Report.Targeted != (i == 0) {
			s.t.Errorf("%s after retiring pilot1: rollout %q targeted %v", d.rid(""), det.RolloutID, det.Report.Targeted)
		}
	}
	s.count(s.counters, "rings retired while referenced")
}

func (s *sim) fleetStatus(who, id string) fleet.RolloutReport {
	s.t.Helper()
	r := s.fleetCall("status "+id, who, "GET", "/rollouts/"+id+"/status", nil, "", 200, "")
	var rep fleet.RolloutReport
	if err := json.Unmarshal(r.body, &rep); err != nil {
		s.t.Fatal(err, string(r.body))
	}
	return rep
}

// Expected totals of the merge-condition checks, from the plan above.
var (
	simWantRefusals = map[string]int{
		"FLEET_GATE_UNMET":                 4, // the existing promote and complete gates
		"NOT_FOUND":                        4, // the existing tenant separation reads
		"FLEET_PRESENCE_REJECTED":          7, // 1 cross-tenant, 5 old codes after re-enrollment, 1 old code after a new report
		"FLEET_UNAVAILABLE":                3, // A, B and the pilot rollout, each interrupted once
		"FLEET_DEVICE_CREDENTIAL_REQUIRED": 2, // a static-source credential and the developer's workforce token
		"FLEET_DEVICE_MISMATCH":            1,
		"FLEET_DEVICE_NOT_ENROLLED":        2, // the in-flight device and developer receipts
		"FLEET_DEVICE_NOT_IN_ROLLOUT":      1, // an inference receipt while the pilot rollout is preparing
		"FLEET_RING_IN_USE":                1,
		"FLEET_RING_NOT_RETIRED":           1,
		"FLEET_RING_RETIRED":               1,
	}
	simWantClaims = map[string]int{
		"enforced hook_denied":                2, // tenant A: an http hook and a size limit
		"not_enforced POLICY_NOT_ENFORCED":    1, // tenant A: an allowed exchange
		"enforced rule_matched":               2, // tenant B request phase, the pilot response phase
		"unverified UNRELATED_DENY":           1,
		"unverified POLICY_REVISION_UNKNOWN":  1,
		"unverified POLICY_REVISION_MISMATCH": 1,
		"unverified HOOK_RESULT_MISSING":      1,
		"unverified MULTIPLE_ATTEMPTS":        1,
	}
	simWantCounters = map[string]int{
		"creates resumed after a failed write":    3,
		"racing identical retries":                2,
		"laptops sharing one binding":             simLaptops,
		"devices re-enrolled":                     7,
		"receipts refused across a re-enrollment": 2,
		"rings retired while referenced":          1,
	}
)

func simAssertTallies(t *testing.T, s *sim) {
	t.Helper()
	s.tallyMu.Lock()
	defer s.tallyMu.Unlock()
	for _, c := range []struct {
		name      string
		got, want map[string]int
	}{{"refusals by code", s.refusals, simWantRefusals}, {"rehearsal claims", s.claims, simWantClaims}, {"scenario counts", s.counters, simWantCounters}} {
		for k, w := range c.want {
			if c.got[k] != w {
				t.Errorf("%s: %q is %d, want %d", c.name, k, c.got[k], w)
			}
		}
		for k, g := range c.got {
			if _, ok := c.want[k]; !ok {
				t.Errorf("%s: unexpected %q = %d", c.name, k, g)
			}
		}
	}
}

func simLogTallies(t *testing.T, s *sim) {
	s.tallyMu.Lock()
	defer s.tallyMu.Unlock()
	for _, m := range []struct {
		name string
		m    map[string]int
	}{{"refusals by code", s.refusals}, {"content-policy rehearsals", s.claims}, {"scenarios", s.counters}} {
		var parts []string
		for k, v := range m.m {
			parts = append(parts, fmt.Sprintf("%s=%d", k, v))
		}
		sort.Strings(parts)
		t.Logf("%s: %s", m.name, strings.Join(parts, "; "))
	}
}
