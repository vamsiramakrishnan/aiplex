package fleet

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestCreateAndUpdate(t *testing.T) {
	r := testRollout()
	c := Create(r, "p1", "agent1", "", t0)
	if r.Status != nil {
		t.Fatal("Create mutated input")
	}
	d := c.Status.Decisions
	if c.Status.State != StatePreparing || c.Status.Stage != 0 || len(d) != 1 || d[0].Action != ActionCreate || d[0].Reason != "Created" ||
		d[0].FromRevision != 0 || d[0].ToState != StatePreparing || d[0].FromState != "" || d[0].PrincipalID != "p1" || d[0].ActorID != "agent1" || !d[0].At.Equal(t0) {
		t.Fatalf("%+v", c.Status)
	}
	if c2 := Create(r, "p1", "", "because", t0); c2.Status.Decisions[0].Reason != "because" {
		t.Fatal("reason")
	}
	next := testRollout()
	next.DisplayName = "renamed"
	next.RequiredEvidence = []EvidenceKind{EvidenceFiles}
	next.Freshness.StaleAfterSeconds = 7200
	u, err := Update(c, next)
	if err != nil || u.DisplayName != "renamed" || !reflect.DeepEqual(u.Status, c.Status) || len(u.RequiredEvidence) != 1 {
		t.Fatalf("%v %+v", err, u)
	}
	if u.Status == c.Status {
		t.Fatal("status aliased")
	}
	// Bundles are compared by OS, rings by order.
	two := testRollout()
	two.Bundles = append(two.Bundles, Bundle{OS: OSLinux, Digest: dg("c")})
	cur := Create(two, "p", "", "", t0)
	swapped := two
	swapped.Bundles = []Bundle{two.Bundles[1], two.Bundles[0]}
	if _, err := Update(cur, swapped); err != nil {
		t.Fatalf("bundle order: %v", err)
	}
	bad := map[string]func(*Rollout){
		"access point": func(r *Rollout) { r.AccessPoint = "other" },
		"digest":       func(r *Rollout) { r.Bundles = []Bundle{{OS: OSMacOS, Digest: dg("z")}} },
		"previous":     func(r *Rollout) { r.Bundles[0].PreviousDigest = "" },
		"bundle count": func(r *Rollout) { r.Bundles = append(r.Bundles, Bundle{OS: OSLinux, Digest: dg("c")}) },
		"ring order":   func(r *Rollout) { r.Rings = []string{"early", "canary", "broad"} },
		"ring count":   func(r *Rollout) { r.Rings = r.Rings[:2] },
	}
	for name, f := range bad {
		n := testRollout()
		f(&n)
		if _, err := Update(c, n); !errors.Is(err, ErrImmutable) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func rep(rings ...RingReport) RolloutReport { return RolloutReport{Rings: rings} }

func rr(id string, targeted bool, met *bool, devices, reported int) RingReport {
	g := goodGate()
	return RingReport{Ring: id, Targeted: targeted, Gate: &g, GateMet: met, Counts: Counts{Devices: devices, FilesReported: reported}}
}

func bp(b bool) *bool { return &b }

func req(a Action) DecisionRequest { return DecisionRequest{Action: a, Reason: "because"} }

func TestDecideAllowed(t *testing.T) {
	green := rep(rr("canary", true, bp(true), 1, 1), rr("early", false, nil, 0, 0), rr("broad", false, nil, 0, 0))
	allGreen := rep(rr("canary", true, bp(true), 1, 1), rr("early", true, bp(true), 1, 1), rr("broad", true, bp(true), 1, 1))
	cases := []struct {
		name   string
		cur    Rollout
		action Action
		report RolloutReport
		state  RolloutState
		stage  int
		gated  bool
	}{
		{"promote", activeRollout(0, StateActive), ActionPromote, green, StateActive, 1, true},
		{"pause", activeRollout(1, StateActive), ActionPause, RolloutReport{}, StatePaused, 1, false},
		{"resume", activeRollout(1, StatePaused), ActionResume, RolloutReport{}, StateActive, 1, false},
		{"rollback active", activeRollout(1, StateActive), ActionRollback, RolloutReport{}, StateRollingBack, 1, false},
		{"rollback paused", activeRollout(1, StatePaused), ActionRollback, RolloutReport{}, StateRollingBack, 1, false},
		{"complete", activeRollout(2, StateActive), ActionComplete, allGreen, StateCompleted, 2, true},
		{"complete rollback", activeRollout(1, StateRollingBack), ActionComplete, func() RolloutReport {
			x := rep(rr("canary", true, nil, 2, 2), rr("early", true, nil, 1, 1), rr("broad", false, nil, 5, 0))
			return x
		}(), StateRolledBack, 1, true},
	}
	for _, c := range cases {
		in := Create(c.cur, "p0", "", "", t0)
		in.Status.State, in.Status.Stage = c.cur.Status.State, c.cur.Status.Stage
		before := cloneRollout(in)
		out, d, err := Decide(in, 9, req(c.action), c.report, "p1", "a1", t0.Add(time.Hour))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if out.Status.State != c.state || out.Status.Stage != c.stage || d.ToState != c.state || d.ToStage != c.stage ||
			d.FromState != c.cur.Status.State || d.FromStage != c.cur.Status.Stage || d.FromRevision != 9 || d.PrincipalID != "p1" || d.ActorID != "a1" ||
			d.Reason != "because" || !d.At.Equal(t0.Add(time.Hour)) || d.GateOverridden || (d.Gate != nil) != c.gated || (c.gated && !d.Gate.Met) {
			t.Errorf("%s: %+v", c.name, d)
		}
		if n := len(out.Status.Decisions); n != 2 || !reflect.DeepEqual(out.Status.Decisions[1], d) {
			t.Errorf("%s: decisions", c.name)
		}
		if !reflect.DeepEqual(in, before) {
			t.Errorf("%s: input mutated", c.name)
		}
	}
}

func TestDecideRefused(t *testing.T) {
	last := activeRollout(2, StateActive)
	cases := []struct {
		name   string
		cur    Rollout
		action Action
	}{
		{"promote at last ring", last, ActionPromote},
		{"promote paused", activeRollout(0, StatePaused), ActionPromote},
		{"promote rolling back", activeRollout(0, StateRollingBack), ActionPromote},
		{"pause paused", activeRollout(0, StatePaused), ActionPause},
		{"pause rolling back", activeRollout(0, StateRollingBack), ActionPause},
		{"resume active", activeRollout(0, StateActive), ActionResume},
		{"rollback rolling back", activeRollout(0, StateRollingBack), ActionRollback},
		{"complete before last", activeRollout(1, StateActive), ActionComplete},
		{"complete paused", activeRollout(2, StatePaused), ActionComplete},
		{"create", activeRollout(0, StateActive), ActionCreate},
		{"unknown", activeRollout(0, StateActive), "explode"},
		{"no status", testRollout(), ActionPause},
	}
	for _, s := range []RolloutState{StateCompleted, StateRolledBack} {
		for _, a := range []Action{ActionPromote, ActionPause, ActionResume, ActionRollback, ActionComplete} {
			cases = append(cases, struct {
				name   string
				cur    Rollout
				action Action
			}{string(s) + " " + string(a), activeRollout(2, s), a})
		}
	}
	for _, c := range cases {
		_, _, err := Decide(c.cur, 1, DecisionRequest{Action: c.action, Reason: "x", OverrideGate: true}, RolloutReport{}, "p", "", t0)
		if !errors.Is(err, ErrTransitionInvalid) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

func TestDecideRollbackUnavailable(t *testing.T) {
	r := activeRollout(0, StateActive)
	r.Bundles = append(r.Bundles, Bundle{OS: OSLinux, Digest: dg("c")})
	_, _, err := Decide(r, 1, DecisionRequest{Action: ActionRollback, Reason: "x", OverrideGate: true}, RolloutReport{}, "p", "", t0)
	if !errors.Is(err, ErrRollbackUnavailable) {
		t.Fatal(err)
	}
}

func TestDecideGates(t *testing.T) {
	cur := activeRollout(1, StateActive)
	unmet := rep(rr("canary", true, bp(true), 1, 1), rr("early", true, bp(false), 1, 0), rr("broad", false, nil, 0, 0))
	_, _, err := Decide(cur, 4, req(ActionPromote), unmet, "p", "", t0)
	var ge *GateError
	if !errors.Is(err, ErrGateUnmet) || !errors.As(err, &ge) || ge.Result.Met || len(ge.Result.Rings) != 2 || ge.Result.Rings[1].Ring != "early" {
		t.Fatalf("%v", err)
	}
	o := req(ActionPromote)
	o.OverrideGate = true
	out, d, err := Decide(cur, 4, o, unmet, "p", "", t0)
	if err != nil || !d.GateOverridden || d.Gate == nil || d.Gate.Met || out.Status.Stage != 2 {
		t.Fatalf("%v %+v", err, d)
	}
	// Override with a met gate is not recorded as an override.
	met := rep(rr("canary", true, bp(true), 1, 1), rr("early", true, bp(true), 1, 1), rr("broad", false, nil, 0, 0))
	if _, d, err := Decide(cur, 4, o, met, "p", "", t0); err != nil || d.GateOverridden || !d.Gate.Met {
		t.Fatalf("%v %+v", err, d)
	}
	// Missing ring (GateMet nil), truncation, and missing report rings all count as unmet.
	for name, r := range map[string]RolloutReport{
		"nil gate":  rep(rr("canary", true, bp(true), 1, 1), rr("early", true, nil, 1, 1)),
		"truncated": func() RolloutReport { x := met; x.Truncated = true; return x }(),
		"short":     rep(rr("canary", true, bp(true), 1, 1)),
		"empty":     RolloutReport{},
	} {
		if _, _, err := Decide(cur, 1, req(ActionPromote), r, "p", "", t0); !errors.Is(err, ErrGateUnmet) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Complete from active needs every ring.
	last := activeRollout(2, StateActive)
	if _, _, err := Decide(last, 1, req(ActionComplete), unmet, "p", "", t0); !errors.Is(err, ErrGateUnmet) {
		t.Fatalf("%v", err)
	}
	// Complete from rolling_back.
	rb := activeRollout(1, StateRollingBack)
	partial := rep(rr("canary", true, nil, 2, 2), rr("early", true, nil, 3, 2), rr("broad", false, nil, 1, 0))
	_, _, err = Decide(rb, 1, req(ActionComplete), partial, "p", "", t0)
	if !errors.As(err, &ge) || len(ge.Result.Rings) != 2 || ge.Result.Met {
		t.Fatalf("%v", err)
	}
	_, d, err = Decide(rb, 1, o2(ActionComplete), partial, "p", "", t0)
	if err != nil || !d.GateOverridden || d.ToState != StateRolledBack {
		t.Fatalf("%v %+v", err, d)
	}
	full := rep(rr("canary", true, nil, 2, 2), rr("early", true, nil, 3, 3))
	full.Truncated = true
	if _, _, err := Decide(rb, 1, req(ActionComplete), full, "p", "", t0); !errors.Is(err, ErrGateUnmet) {
		t.Fatalf("truncated: %v", err)
	}
}

func o2(a Action) DecisionRequest { return DecisionRequest{Action: a, Reason: "x", OverrideGate: true} }

func TestDecideCapsDecisions(t *testing.T) {
	r, err := Activate(Create(testRollout(), "p", "", "", t0), 1, "p", "", t0)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < MaxDecisions+20; i++ {
		a := ActionPause
		if r.Status.State == StatePaused {
			a = ActionResume
		}
		var err error
		r, _, err = Decide(r, uint64(i+1), DecisionRequest{Action: a, Reason: "n"}, RolloutReport{}, "p", "", t0.Add(time.Duration(i)*time.Second))
		if err != nil {
			t.Fatal(err)
		}
	}
	ds := r.Status.Decisions
	if len(ds) != MaxDecisions || ds[len(ds)-1].FromRevision != MaxDecisions+20 || ds[0].Action == ActionCreate {
		t.Fatalf("%d %+v", len(ds), ds[0])
	}
}

func TestRollbackGateEmptyRingsNotMet(t *testing.T) {
	rb := activeRollout(1, StateRollingBack)
	empty := rep(rr("canary", true, nil, 0, 0), rr("early", true, nil, 0, 0))
	var ge *GateError
	_, _, err := Decide(rb, 1, req(ActionComplete), empty, "p", "", t0)
	if !errors.As(err, &ge) || ge.Result.Met {
		t.Fatalf("%v", err)
	}
	_, d, err := Decide(rb, 1, o2(ActionComplete), empty, "p", "", t0)
	if err != nil || !d.GateOverridden || d.Gate == nil || len(d.Gate.Rings) != 2 || d.Gate.Rings[0].Counts.Devices != 0 {
		t.Fatalf("%v %+v", err, d)
	}
}

func TestActivate(t *testing.T) {
	c := Create(testRollout(), "p1", "a1", "", t0)
	a, err := Activate(c, 1, "p2", "a2", t0.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	ds := a.Status.Decisions
	if c.Status.State != StatePreparing || len(c.Status.Decisions) != 1 {
		t.Fatal("Activate mutated input")
	}
	if a.Status.State != StateActive || a.Status.Stage != 0 || len(ds) != 2 || ds[0].Action != ActionCreate {
		t.Fatalf("%+v", a.Status)
	}
	if d := ds[1]; d.Action != ActionActivate || d.FromState != StatePreparing || d.ToState != StateActive || d.FromRevision != 1 || d.PrincipalID != "p2" || d.ActorID != "a2" || !d.At.Equal(t0.Add(time.Minute)) {
		t.Fatalf("%+v", d)
	}
	if _, err := Activate(a, 2, "p", "", t0); !errors.Is(err, ErrTransitionInvalid) {
		t.Fatalf("active: %v", err)
	}
	if _, err := Activate(testRollout(), 1, "p", "", t0); !errors.Is(err, ErrTransitionInvalid) {
		t.Fatalf("no status: %v", err)
	}
}

func TestDecideRefusesEveryActionWhilePreparing(t *testing.T) {
	c := Create(testRollout(), "p", "", "", t0)
	for _, a := range []Action{ActionPromote, ActionComplete, ActionRollback, ActionPause, ActionResume, ActionActivate} {
		if _, _, err := Decide(c, 1, DecisionRequest{Action: a, Reason: "x", OverrideGate: true}, RolloutReport{}, "p", "", t0); !errors.Is(err, ErrTransitionInvalid) {
			t.Fatalf("%s: %v", a, err)
		}
	}
}

func TestPreparingTargetsNothingButCovers(t *testing.T) {
	c := Create(testRollout(), "p", "", "", t0)
	for _, ring := range c.Rings {
		d, targeted, covered := ExpectedDigest(c, ring, OSMacOS)
		if targeted || !covered || d == c.Bundles[0].Digest && c.Bundles[0].Digest != c.Bundles[0].PreviousDigest {
			t.Fatalf("%s: %q %v %v", ring, d, targeted, covered)
		}
	}
	rep := Evaluate(c, 1, nil, nil, nil, t0)
	for _, rr := range rep.Rings {
		if rr.Targeted || rr.GateMet != nil && *rr.GateMet {
			t.Fatalf("%+v", rr)
		}
	}
	a, _ := Activate(c, 1, "p", "", t0)
	if _, targeted, _ := ExpectedDigest(a, a.Rings[0], OSMacOS); !targeted {
		t.Fatal("active ring 0 must be targeted")
	}
}

func TestSameSpec(t *testing.T) {
	a := testRollout()
	b := Create(a, "p", "", "", t0)
	if !SameSpec(a, b) {
		t.Fatal("status must not matter")
	}
	b.DisplayName = "other"
	if SameSpec(a, b) {
		t.Fatal("display name")
	}
	c := testRollout()
	c.ContentPolicy = &ContentPolicyRule{Hook: "p/h", PolicyRevision: 1, Phase: "request", Rule: "r"}
	if SameSpec(a, c) {
		t.Fatal("content policy")
	}
}

func TestUpdateContentPolicyImmutable(t *testing.T) {
	rule := func() *ContentPolicyRule {
		return &ContentPolicyRule{Hook: "dlp/armor", PolicyRevision: 7, Phase: "request", Rule: "sdp_match"}
	}
	named := testRollout()
	named.ContentPolicy = rule()
	cur := Create(named, "p1", "agent1", "", t0)
	same := testRollout()
	same.ContentPolicy = rule()
	same.DisplayName = "renamed"
	out, err := Update(cur, same)
	if err != nil || out.ContentPolicy == nil || *out.ContentPolicy != *rule() {
		t.Fatalf("unchanged rule: %+v %v", out.ContentPolicy, err)
	}
	if out.ContentPolicy == same.ContentPolicy {
		t.Fatal("Update must copy the rule")
	}
	changes := map[string]func(*Rollout){
		"removed":  func(r *Rollout) { r.ContentPolicy = nil },
		"hook":     func(r *Rollout) { r.ContentPolicy.Hook = "dlp/other" },
		"revision": func(r *Rollout) { r.ContentPolicy.PolicyRevision = 8 },
		"phase":    func(r *Rollout) { r.ContentPolicy.Phase = "response" },
		"rule":     func(r *Rollout) { r.ContentPolicy.Rule = "model_armor_match" },
	}
	for name, f := range changes {
		n := testRollout()
		n.ContentPolicy = rule()
		f(&n)
		if _, err := Update(cur, n); !errors.Is(err, ErrImmutable) {
			t.Errorf("%s: %v", name, err)
		}
	}
	generic := Create(testRollout(), "p1", "agent1", "", t0)
	n := testRollout()
	n.ContentPolicy = rule()
	if _, err := Update(generic, n); !errors.Is(err, ErrImmutable) {
		t.Errorf("added: %v", err)
	}
}
