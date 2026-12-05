package fleet

import (
	"fmt"
	"testing"
	"time"
)

func activeRollout(stage int, state RolloutState) Rollout {
	r := testRollout()
	r.Status = &RolloutStatus{State: state, Stage: stage}
	return r
}

func TestExpectedDigest(t *testing.T) {
	cases := []struct {
		name     string
		r        Rollout
		ring, os string
		digest   string
		targeted bool
		covered  bool
	}{
		{"active targeted", activeRollout(1, StateActive), "early", OSMacOS, dg("a"), true, true},
		{"active later", activeRollout(1, StateActive), "broad", OSMacOS, dg("b"), false, true},
		{"paused first", activeRollout(0, StatePaused), "canary", OSMacOS, dg("a"), true, true},
		{"completed", activeRollout(2, StateCompleted), "broad", OSMacOS, dg("a"), true, true},
		{"rolling back targeted", activeRollout(1, StateRollingBack), "canary", OSMacOS, dg("b"), true, true},
		{"rolling back later", activeRollout(1, StateRollingBack), "broad", OSMacOS, dg("b"), false, true},
		{"rolled back", activeRollout(2, StateRolledBack), "broad", OSMacOS, dg("b"), true, true},
		{"unknown ring", activeRollout(1, StateActive), "nope", OSMacOS, "", false, false},
		{"no bundle for os", activeRollout(1, StateActive), "canary", OSLinux, "", false, false},
	}
	for _, c := range cases {
		d, tg, cv := ExpectedDigest(c.r, c.ring, c.os)
		if d != c.digest || tg != c.targeted || cv != c.covered {
			t.Errorf("%s: %q %v %v", c.name, d, tg, cv)
		}
	}
	r := activeRollout(0, StateActive)
	r.Bundles[0].PreviousDigest = ""
	if d, tg, cv := ExpectedDigest(r, "early", OSMacOS); d != "" || tg || !cv {
		t.Errorf("empty previous: %q %v %v", d, tg, cv)
	}
}

// fixture: converged files at t0-10m, sign-in, inference after convergence.
func goodEvidence() Evidence {
	obs := func(at time.Time, outcome string) Observation {
		return Observation{Outcome: outcome, ObservedAt: at, ReceivedAt: at}
	}
	since := t0.Add(-30 * time.Minute)
	return Evidence{
		DeviceID: "dev-a", LastSeenAt: &t0,
		Files:     &FilesEvidence{Observation: obs(t0.Add(-10*time.Minute), OutcomeConverged), Digest: dg("a"), ConvergedSince: &since},
		SignIn:    &SignInEvidence{Observation: obs(t0.Add(-20*time.Minute), OutcomeSignedIn), PrincipalID: devl},
		Inference: &ExchangeEvidence{Observation: obs(t0.Add(-5*time.Minute), OutcomeVerified), AccessPoint: "eng", PrincipalID: devl, RequestID: "req", RecordID: "rec", Harness: HarnessCodex},
	}
}

func status(rep DeviceReport, k EvidenceKind) EvidenceStatus {
	for _, s := range rep.Evidence {
		if s.Kind == k {
			return s
		}
	}
	return EvidenceStatus{}
}

func TestDeriveDeviceStates(t *testing.T) {
	d := Device{ID: "dev-a", Ring: "canary", OS: OSMacOS}
	r := activeRollout(0, StateActive)
	now := t0
	type mod func(*Evidence)
	cases := []struct {
		name   string
		mod    mod
		state  State
		reason string
		files  State
		freas  string
	}{
		{"verified", func(e *Evidence) {}, StateVerified, "", StateReported, ""},
		{"files pending", func(e *Evidence) { e.Files.Outcome = OutcomePending }, StatePending, "", StatePending, ""},
		{"files conflict", func(e *Evidence) { e.Files.Outcome = OutcomeConflict }, StateConflict, "", StateConflict, ""},
		{"files failed", func(e *Evidence) { e.Files.Outcome, e.Files.Reason = OutcomeFailed, ReasonCheckFailed }, StateFailed, ReasonCheckFailed, StateFailed, ReasonCheckFailed},
		{"previous digest", func(e *Evidence) { e.Files.Digest = dg("b") }, StatePending, ReasonDigestPending, StatePending, ReasonDigestPending},
		{"unexpected digest", func(e *Evidence) { e.Files.Digest = dg("c") }, StateFailed, ReasonUnexpectedDigest, StateFailed, ReasonUnexpectedDigest},
		{"files unknown", func(e *Evidence) { e.Files = nil }, StatePending, "", StateUnknown, ""},
		{"conflict before failed", func(e *Evidence) { e.Files.Outcome = OutcomeConflict; e.SignIn.Outcome = OutcomeContextMismatch }, StateConflict, "", StateConflict, ""},
		{"sign-in mismatch", func(e *Evidence) { e.SignIn.Outcome, e.SignIn.Reason = OutcomeContextMismatch, ReasonContextShadowed }, StateFailed, ReasonContextShadowed, StateReported, ""},
		{"sign-in unknown", func(e *Evidence) { e.SignIn = nil }, StatePending, "", StateReported, ""},
		{"developer changed", func(e *Evidence) { e.Inference.PrincipalID = "principal-x" }, StatePending, ReasonDeveloperChanged, StateReported, ""},
		{"inference before convergence", func(e *Evidence) { e.Inference.ObservedAt = t0.Add(-time.Hour) }, StatePending, ReasonBeforeConvergence, StateReported, ""},
		{"inference not found", func(e *Evidence) { e.Inference.Outcome, e.Inference.Reason = OutcomeUnverified, ReasonExchangeNotFound }, StatePending, ReasonExchangeNotFound, StateReported, ""},
		{"inference unverified", func(e *Evidence) { e.Inference.Outcome, e.Inference.Reason = OutcomeUnverified, ReasonWrongPlane }, StateFailed, ReasonWrongPlane, StateReported, ""},
		{"stale over verified", func(e *Evidence) { e.Files.ObservedAt = t0.Add(-2 * time.Hour) }, StateStale, ReasonStale, StateStale, ReasonStale},
		{"stale inference", func(e *Evidence) {
			e.Inference.ObservedAt = t0.Add(-90 * time.Minute)
			e.Files.ConvergedSince = ptr(t0.Add(-100 * time.Minute))
		}, StateStale, ReasonStale, StateReported, ""},
		{"failed beats stale", func(e *Evidence) {
			e.Files.ObservedAt = t0.Add(-2 * time.Hour)
			e.SignIn.Outcome, e.SignIn.Reason = OutcomeContextMismatch, ReasonContextNotActive
		}, StateFailed, ReasonContextNotActive, StateStale, ReasonStale},
		{"offline before conflict", func(e *Evidence) { e.Files.Outcome = OutcomeConflict; e.LastSeenAt = ptr(t0.Add(-3 * time.Hour)) }, StateOffline, ReasonOffline, StateConflict, ""},
		{"never seen", func(e *Evidence) { e.LastSeenAt = nil }, StateUnknown, ReasonNoDeviceReceipt, StateReported, ""},
	}
	for _, c := range cases {
		ev := goodEvidence()
		c.mod(&ev)
		rep := DeriveDevice(d, &ev, &r, now)
		f := status(rep, EvidenceFiles)
		if rep.State != c.state || rep.Reason != c.reason || f.State != c.files || f.Reason != c.freas {
			t.Errorf("%s: device %s/%s files %s/%s", c.name, rep.State, rep.Reason, f.State, f.Reason)
		}
		if len(rep.Evidence) != 5 || rep.Evidence[0].Kind != EvidenceFiles || rep.Evidence[4].Kind != EvidenceNetwork {
			t.Errorf("%s: evidence order", c.name)
		}
	}
	// Inference verified once all conditions hold, and carries detail.
	ev := goodEvidence()
	rep := DeriveDevice(d, &ev, &r, now)
	inf := status(rep, EvidenceInference)
	if inf.State != StateVerified || inf.RequestID != "req" || inf.RecordID != "rec" || inf.Harness != HarnessCodex || !inf.Required || !rep.Targeted || rep.ExpectedDigest != dg("a") {
		t.Errorf("%+v %+v", inf, rep)
	}
	if status(rep, EvidenceFiles).Digest != dg("a") || status(rep, EvidenceSignIn).PrincipalID != devl {
		t.Error("details")
	}
	if cp := status(rep, EvidenceContentPolicy); cp.Required || cp.State != StateUnknown {
		t.Errorf("%+v", cp)
	}
	// Stale keeps the outcome.
	ev.Files.ObservedAt = t0.Add(-2 * time.Hour)
	if f := status(DeriveDevice(d, &ev, &r, now), EvidenceFiles); f.State != StateStale || f.Outcome != OutcomeConverged {
		t.Errorf("%+v", f)
	}
	// Optional kinds do not count: content policy failing is ignored.
	ev = goodEvidence()
	ev.ContentPolicy = &ExchangeEvidence{Observation: Observation{Outcome: OutcomeNotEnforced, Reason: ReasonPolicyNotEnforced, ObservedAt: t0}, PrincipalID: devl}
	rep = DeriveDevice(d, &ev, &r, now)
	if rep.State != StateVerified || status(rep, EvidenceContentPolicy).State != StateFailed {
		t.Errorf("%s", rep.State)
	}
}

func ptr(t time.Time) *time.Time { return &t }

func TestDeriveDeviceNotTargeted(t *testing.T) {
	r := activeRollout(0, StateActive)
	d := Device{ID: "dev-a", Ring: "broad", OS: OSMacOS}
	ev := goodEvidence()
	ev.Files.Digest = dg("b") // previous bundle: what a later ring expects
	rep := DeriveDevice(d, &ev, &r, t0)
	if rep.Targeted || rep.ExpectedDigest != dg("b") || status(rep, EvidenceFiles).State != StateReported {
		t.Fatalf("%+v", rep)
	}
	// Not targeted with no previous digest: converged is NOT_TARGETED.
	r.Bundles[0].PreviousDigest = ""
	ev.Files.Digest = dg("a")
	if f := status(DeriveDevice(d, &ev, &r, t0), EvidenceFiles); f.State != StatePending || f.Reason != ReasonNotTargeted {
		t.Fatalf("%+v", f)
	}
}

func TestDeriveDeviceNoRollout(t *testing.T) {
	d := Device{ID: "dev-a", Ring: "canary", OS: OSMacOS}
	ev := goodEvidence()
	for name, r := range map[string]*Rollout{"nil": nil, "ring not listed": func() *Rollout { x := activeRollout(0, StateActive); x.Rings = []string{"other"}; return &x }(), "os not bundled": nil} {
		if name == "os not bundled" {
			x := activeRollout(0, StateActive)
			x.Bundles[0].OS = OSLinux
			r = &x
		}
		rep := DeriveDevice(d, &ev, r, t0.Add(1000*time.Hour))
		if rep.State != StatePending || rep.Reason != ReasonNoRollout {
			t.Errorf("%s: %s/%s", name, rep.State, rep.Reason)
		}
		for _, s := range rep.Evidence {
			if s.Required || s.State == StateStale {
				t.Errorf("%s: %+v", name, s)
			}
		}
		if rep.ExpectedDigest != "" || rep.Targeted {
			t.Errorf("%s: expected", name)
		}
	}
	rep := DeriveDevice(d, nil, nil, t0)
	if rep.State != StateUnknown || rep.Reason != ReasonNoDeviceReceipt || len(rep.Evidence) != 5 {
		t.Fatalf("%+v", rep)
	}
	empty := Evidence{}
	r := activeRollout(0, StateActive)
	if rep := DeriveDevice(d, &empty, &r, t0); rep.State != StateUnknown || rep.Reason != ReasonNoDeviceReceipt {
		t.Fatalf("%+v", rep)
	}
}

func TestDeriveNetwork(t *testing.T) {
	r := activeRollout(0, StateActive)
	r.RequiredEvidence = []EvidenceKind{EvidenceFiles, EvidenceNetwork}
	d := Device{ID: "dev-a", Ring: "canary", OS: OSMacOS}
	mk := func(entries ...NetworkEvidence) DeviceReport {
		ev := goodEvidence()
		ev.Network = entries
		return DeriveDevice(d, &ev, &r, t0)
	}
	n := func(p, out string, age time.Duration) NetworkEvidence {
		return NetworkEvidence{Provider: p, Observation: Observation{Outcome: out, ObservedAt: t0.Add(-age)}}
	}
	rep := mk(n(ProviderOpenAI, NetworkBlocked, time.Minute))
	if s := status(rep, EvidenceNetwork); s.State != StateReported || s.Provider != ProviderOpenAI || rep.State != StateVerified {
		t.Errorf("%+v", s)
	}
	rep = mk(n(ProviderOpenAI, NetworkBlocked, time.Minute), n(ProviderGoogle, NetworkBlocked, 2*time.Minute))
	if s := status(rep, EvidenceNetwork); s.Provider != "" || !s.ObservedAt.Equal(t0.Add(-2*time.Minute)) {
		t.Errorf("%+v", s)
	}
	rep = mk(n(ProviderOpenAI, NetworkFailed, 0), n(ProviderGoogle, NetworkBlocked, 0))
	if s := status(rep, EvidenceNetwork); s.State != StateFailed || s.Reason != ReasonProbeFailed || rep.State != StateFailed {
		t.Errorf("%+v", s)
	}
	rep = mk(n(ProviderOpenAI, NetworkFailed, 0), n(ProviderGoogle, NetworkReachable, 0))
	if s := status(rep, EvidenceNetwork); s.State != StateFailed || s.Reason != ReasonDirectEgressOpen {
		t.Errorf("%+v", s)
	}
	rep = mk(n(ProviderOpenAI, NetworkBlocked, 2*time.Hour))
	if s := status(rep, EvidenceNetwork); s.State != StateStale || rep.State != StateStale {
		t.Errorf("%+v", s)
	}
	if s := status(mk(), EvidenceNetwork); s.State != StateUnknown {
		t.Errorf("%+v", s)
	}
}

func TestDeriveContentPolicyVerified(t *testing.T) {
	r := activeRollout(0, StateActive)
	r.RequiredEvidence = []EvidenceKind{EvidenceFiles, EvidenceContentPolicy}
	ev := goodEvidence()
	ev.ContentPolicy = &ExchangeEvidence{Observation: Observation{Outcome: OutcomeEnforced, ObservedAt: t0.Add(-time.Minute)}, AccessPoint: r.AccessPoint, PrincipalID: devl}
	rep := DeriveDevice(Device{ID: "dev-a", Ring: "canary", OS: OSMacOS}, &ev, &r, t0)
	if rep.State != StateVerified || status(rep, EvidenceContentPolicy).State != StateVerified {
		t.Fatalf("%+v", rep)
	}
	ev.ContentPolicy.Outcome, ev.ContentPolicy.Reason = OutcomeNotEnforced, ReasonPolicyNotEnforced
	if rep := DeriveDevice(Device{ID: "dev-a", Ring: "canary", OS: OSMacOS}, &ev, &r, t0); rep.State != StateFailed || rep.Reason != ReasonPolicyNotEnforced {
		t.Fatalf("%+v", rep)
	}
}

// Content-policy evidence counts only for a rollout that names the rule it
// was judged against: a generic rehearsal, another rule or another revision
// never satisfies a named gate, and a named rehearsal does not stand in for
// a generic one.
func TestDeriveContentPolicyBoundToTheRolloutsRule(t *testing.T) {
	dlp := &ContentPolicyRule{Hook: "dlp/armor", PolicyRevision: 7, Phase: "request", Rule: "sdp_match"}
	other := func(f func(*ContentPolicyRule)) *ContentPolicyRule { c := *dlp; f(&c); return &c }
	cases := []struct {
		name    string
		rollout *ContentPolicyRule
		judged  *ContentPolicyRule
		claim   string
		want    State
		reason  string
	}{
		{"named rule rehearsed", dlp, dlp, ClaimRuleMatched, StateVerified, ""},
		{"generic evidence under a named rollout", dlp, nil, ClaimHookDenied, StatePending, ReasonRuleNotRehearsed},
		{"another hook", dlp, other(func(c *ContentPolicyRule) { c.Hook = "size/limit" }), ClaimRuleMatched, StatePending, ReasonRuleNotRehearsed},
		{"another revision", dlp, other(func(c *ContentPolicyRule) { c.PolicyRevision = 6 }), ClaimRuleMatched, StatePending, ReasonRuleNotRehearsed},
		{"another phase", dlp, other(func(c *ContentPolicyRule) { c.Phase = "response" }), ClaimRuleMatched, StatePending, ReasonRuleNotRehearsed},
		{"another rule", dlp, other(func(c *ContentPolicyRule) { c.Rule = "malicious_uris" }), ClaimRuleMatched, StatePending, ReasonRuleNotRehearsed},
		{"generic rollout, generic evidence", nil, nil, ClaimHookDenied, StateVerified, ""},
		{"generic rollout, named evidence", nil, dlp, ClaimRuleMatched, StatePending, ReasonRuleNotRehearsed},
	}
	for _, c := range cases {
		r := activeRollout(0, StateActive)
		r.RequiredEvidence = []EvidenceKind{EvidenceFiles, EvidenceContentPolicy}
		r.ContentPolicy = c.rollout
		ev := goodEvidence()
		ev.ContentPolicy = &ExchangeEvidence{Observation: Observation{Outcome: OutcomeEnforced, ObservedAt: t0.Add(-time.Minute)}, AccessPoint: r.AccessPoint, PrincipalID: devl, Claim: c.claim, Hook: "dlp/armor", ContentPolicy: c.judged}
		rep := DeriveDevice(Device{ID: "dev-a", Ring: "canary", OS: OSMacOS}, &ev, &r, t0)
		s := status(rep, EvidenceContentPolicy)
		if s.State != c.want || s.Reason != c.reason || s.Claim != c.claim {
			t.Errorf("%s: content_policy %+v", c.name, s)
		}
		if c.want != StateVerified && rep.State == StateVerified {
			t.Errorf("%s: the device is verified on another rule's rehearsal: %+v", c.name, rep)
		}
	}
}

func TestEvaluateDeviceMoveRequiresExchangesAtDestination(t *testing.T) {
	source := activeRollout(0, StateActive)
	source.Rings = []string{"canary"}
	source.RequiredEvidence = append(source.RequiredEvidence, EvidenceContentPolicy)
	source.ContentPolicy = &ContentPolicyRule{Hook: "dlp/armor", PolicyRevision: 7, Phase: "request", Rule: "sdp_match"}
	dest := source
	dest.ID, dest.AccessPoint, dest.Rings = "r2", "research", []string{"early"}
	rings := map[string]Ring{"canary": {Gate: goodGate()}, "early": {Gate: goodGate()}}
	device := Device{ID: "dev-a", Ring: "canary", OS: OSMacOS}
	ev := goodEvidence()
	ev.ContentPolicy = &ExchangeEvidence{
		Observation: Observation{Outcome: OutcomeEnforced, ObservedAt: t0},
		AccessPoint: source.AccessPoint, PrincipalID: devl, Claim: ClaimRuleMatched, ContentPolicy: source.ContentPolicy,
	}
	report := func(r Rollout) RolloutReport {
		return Evaluate(r, 1, rings, []Device{device}, map[string]Evidence{device.ID: ev}, t0)
	}
	if gate := report(source).Rings[0].GateMet; gate == nil || !*gate {
		t.Fatal("valid source exchanges must open the source gate")
	}
	device.Ring = dest.Rings[0]
	for _, tc := range []struct {
		name, inferenceAP, policyAP string
	}{
		{"both from source", source.AccessPoint, source.AccessPoint},
		{"missing access points", "", ""},
		{"only destination inference", dest.AccessPoint, source.AccessPoint},
		{"only destination rehearsal", source.AccessPoint, dest.AccessPoint},
		{"both at destination", dest.AccessPoint, dest.AccessPoint},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ev.Inference.AccessPoint, ev.ContentPolicy.AccessPoint = tc.inferenceAP, tc.policyAP
			rep := report(dest)
			for kind, ap := range map[EvidenceKind]string{EvidenceInference: tc.inferenceAP, EvidenceContentPolicy: tc.policyAP} {
				got := status(rep.Devices[0], kind)
				if ap == dest.AccessPoint && got.State != StateVerified {
					t.Errorf("%s from destination: %+v", kind, got)
				}
				if ap != dest.AccessPoint && (got.State != StatePending || got.Reason != ReasonWrongAccessPoint) {
					t.Errorf("%s from %q: %+v", kind, ap, got)
				}
			}
			want := tc.inferenceAP == dest.AccessPoint && tc.policyAP == dest.AccessPoint
			if gate := rep.Rings[0].GateMet; gate == nil || *gate != want {
				t.Errorf("destination gate: %+v, want gate_met=%v", rep.Rings[0], want)
			}
		})
	}
}

func evalFixture(n int) (Rollout, map[string]Ring, []Device, map[string]Evidence) {
	r := activeRollout(0, StateActive)
	rings := map[string]Ring{"canary": {ID: "canary", Gate: Gate{MinVerifiedPercent: 50, MinVerifiedDevices: 1, MaxFailedDevices: 0}}, "early": {ID: "early", Gate: goodGate()}}
	var devs []Device
	ev := map[string]Evidence{}
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("dev-%024d", i)
		devs = append(devs, Device{ID: id, Ring: "canary", OS: OSMacOS})
		ev[id] = goodEvidence()
	}
	return r, rings, devs, ev
}

func TestEvaluateCountsOrderingAndGate(t *testing.T) {
	r, rings, devs, ev := evalFixture(0)
	mk := func(id, ring, os string, e *Evidence) {
		devs = append(devs, Device{ID: id, Ring: ring, OS: os})
		if e != nil {
			ev[id] = *e
		}
	}
	good := goodEvidence()
	conflict := goodEvidence()
	conflict.Files.Outcome = OutcomeConflict
	offline := goodEvidence()
	offline.LastSeenAt = ptr(t0.Add(-24 * time.Hour))
	mk("dev-b", "early", OSMacOS, &good)
	mk("dev-z", "canary", OSMacOS, &good)
	mk("dev-a", "canary", OSMacOS, &conflict)
	mk("dev-m", "canary", OSMacOS, &offline)
	mk("dev-n", "canary", OSMacOS, nil)
	mk("dev-lin", "canary", OSLinux, &good) // no bundle: excluded
	mk("dev-out", "other", OSMacOS, &good)  // ring not in rollout: excluded
	rep := Evaluate(r, 7, rings, devs, ev, t0)
	if rep.RolloutID != "r1" || rep.Revision != 7 || rep.State != StateActive || rep.Stage != 0 || rep.AccessPoint != "eng" || !rep.GeneratedAt.Equal(t0) || rep.Truncated || len(rep.Notices) != 0 {
		t.Fatalf("%+v", rep)
	}
	var order []string
	for _, d := range rep.Devices {
		order = append(order, d.DeviceID)
	}
	want := []string{"dev-a", "dev-m", "dev-n", "dev-z", "dev-b"}
	if fmt.Sprint(order) != fmt.Sprint(want) {
		t.Fatalf("order %v", order)
	}
	c := rep.Rings[0].Counts
	if c.Devices != 4 || c.Verified != 1 || c.Conflict != 1 || c.Offline != 1 || c.Unknown != 1 || c.FilesReported != 2 {
		t.Fatalf("%+v", c)
	}
	// FilesReported counts the stale/offline device whose files are reported.
	if rep.Rings[0].GateMet == nil || *rep.Rings[0].GateMet {
		t.Fatal("conflict 1 > max failed 0 must fail the gate")
	}
	if !rep.Rings[0].Targeted || rep.Rings[1].Targeted || rep.Rings[1].GateMet != nil || rep.Rings[1].Gate == nil {
		t.Fatalf("%+v", rep.Rings)
	}
	if rep.Rings[2].Ring != "broad" || rep.Rings[2].Gate != nil || rep.Rings[2].GateMet != nil {
		t.Fatalf("missing ring: %+v", rep.Rings[2])
	}
	// Mutating the report's gate must not alter the ring record.
	rep.Rings[0].Gate.MinVerifiedPercent = 99
	if rings["canary"].Gate.MinVerifiedPercent != 50 {
		t.Fatal("gate aliased")
	}
}

func TestEvaluateGateMath(t *testing.T) {
	r, rings, devs, ev := evalFixture(4)
	rings["canary"] = Ring{ID: "canary", Gate: Gate{MinVerifiedPercent: 75, MinVerifiedDevices: 3, MaxFailedDevices: 1}}
	met := func() bool { rep := Evaluate(r, 1, rings, devs, ev, t0); return *rep.Rings[0].GateMet }
	if !met() {
		t.Fatal("4/4")
	}
	bad := goodEvidence()
	bad.Files.Outcome = OutcomePending
	ev[devs[0].ID] = bad
	if !met() {
		t.Fatal("3/4 = 75%")
	}
	ev[devs[1].ID] = bad
	if met() {
		t.Fatal("2/4")
	}
	ev[devs[1].ID] = goodEvidence()
	cf := goodEvidence()
	cf.Files.Outcome = OutcomeConflict
	ev[devs[0].ID] = cf
	ev[devs[2].ID] = bad
	if met() {
		t.Fatal("below min devices")
	}
	rings["canary"] = Ring{ID: "canary", Gate: Gate{MinVerifiedPercent: 25, MinVerifiedDevices: 1, MaxFailedDevices: 1}}
	if !met() {
		t.Fatal("one conflict allowed")
	}
	ev[devs[2].ID] = cf
	if met() {
		t.Fatal("two conflicts")
	}
	// Empty ring never passes.
	rep := Evaluate(r, 1, rings, nil, ev, t0)
	if *rep.Rings[0].GateMet {
		t.Fatal("empty ring")
	}
}

func TestEvaluateTruncation(t *testing.T) {
	r, rings, devs, ev := evalFixture(MaxReportDevices + 3)
	rep := Evaluate(r, 1, rings, devs, ev, t0)
	if !rep.Truncated || len(rep.Devices) != MaxReportDevices || rep.Rings[0].Counts.Devices != MaxReportDevices {
		t.Fatalf("%v %d", rep.Truncated, len(rep.Devices))
	}
	if rep.Rings[0].GateMet == nil || *rep.Rings[0].GateMet {
		t.Fatal("truncated report never meets a gate")
	}
}

func TestEvaluateRollbackNotice(t *testing.T) {
	for _, s := range []RolloutState{StateRollingBack, StateRolledBack} {
		r := activeRollout(1, s)
		rep := Evaluate(r, 1, nil, nil, nil, t0)
		if len(rep.Notices) != 1 || rep.Notices[0] != RollbackNotice {
			t.Errorf("%s: %v", s, rep.Notices)
		}
	}
	if rep := Evaluate(activeRollout(0, StatePaused), 1, nil, nil, nil, t0); len(rep.Notices) != 0 {
		t.Error("notice on paused")
	}
}
