package fleet

import (
	"testing"
	"time"
)

func TestRemediationUsesCurrentRequiredEvidenceAndApprovedBaseline(t *testing.T) {
	r, rings, devs, ev := evalFixture(1)
	id := devs[0].ID
	for _, tc := range []struct {
		name, want, baseline string
		change               func(*Rollout, *Evidence)
	}{
		{"verified", "", "", func(r *Rollout, e *Evidence) {}},
		{"optional probe", "", "", func(r *Rollout, e *Evidence) {
			e.Network = []NetworkEvidence{{Observation: Observation{ObservedAt: t0, Outcome: NetworkReachable}}}
		}},
		{"pending", DeployBundle, dg("b"), func(r *Rollout, e *Evidence) { e.Files.Outcome = OutcomePending }},
		{"unknown pending digest", ReviewFiles, "", func(r *Rollout, e *Evidence) { e.Files.Outcome, e.Files.Digest = OutcomePending, dg("c") }},
		{"previous", DeployBundle, dg("b"), func(r *Rollout, e *Evidence) { e.Files.Digest = dg("b") }},
		{"rollback", DeployBundle, dg("a"), func(r *Rollout, e *Evidence) { r.Status.State = StateRollingBack }},
		{"other", ReviewFiles, "", func(r *Rollout, e *Evidence) { e.Files.Digest = dg("c") }},
		{"conflict", ResolveConflict, "", func(r *Rollout, e *Evidence) { e.Files.Outcome = OutcomeConflict }},
		{"failed", ReviewFiles, "", func(r *Rollout, e *Evidence) { e.Files.Outcome = OutcomeFailed }},
		{"missing", RefreshFiles, "", func(r *Rollout, e *Evidence) { e.Files = nil }},
		{"never reported", RefreshFiles, "", func(r *Rollout, e *Evidence) { e.LastSeenAt = nil }},
		{"stale", RefreshFiles, "", func(r *Rollout, e *Evidence) { e.Files.Digest = dg("b"); e.Files.ObservedAt = t0.Add(-2 * time.Hour) }},
		{"offline", Reconnect, "", func(r *Rollout, e *Evidence) { e.LastSeenAt = ptr(t0.Add(-24 * time.Hour)) }},
		{"sign in", CheckSignIn, "", func(r *Rollout, e *Evidence) { e.SignIn = nil }},
		{"inference", VerifyInference, "", func(r *Rollout, e *Evidence) { e.Inference = nil }},
		{"policy", RehearsePolicy, "", func(r *Rollout, e *Evidence) { r.RequiredEvidence = append(r.RequiredEvidence, EvidenceContentPolicy) }},
		{"probe", CheckNetwork, "", func(r *Rollout, e *Evidence) {
			r.RequiredEvidence = append(r.RequiredEvidence, EvidenceNetwork)
			e.Network = []NetworkEvidence{{Observation: Observation{ObservedAt: t0, Outcome: "unknown"}}}
		}},
		{"paused", Hold, "", func(r *Rollout, e *Evidence) { r.Status.State = StatePaused; e.Files.Digest = dg("b") }},
		{"terminal", Hold, "", func(r *Rollout, e *Evidence) { r.Status.State = StateCompleted; e.Files.Digest = dg("b") }},
		{"preparing", "", "", func(r *Rollout, e *Evidence) { r.Status.State = StatePreparing; e.Files.Outcome = OutcomeConflict }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ro, e := cloneRollout(r), goodEvidence()
			tc.change(&ro, &e)
			ev[id] = e
			rep := Evaluate(ro, 7, rings, devs, ev, t0)
			d := rep.Devices[0]
			if d.NextAction != tc.want || d.BaselineDigest != tc.baseline {
				t.Fatalf("want %s %s, got %+v", tc.want, tc.baseline, d)
			}
			rep.MarkTruncated()
			if d.Targeted && d.State != StateVerified && (rep.Devices[0].NextAction != Hold || rep.Devices[0].BaselineDigest != "") {
				t.Fatalf("partial scan published a plan: %+v", rep.Devices[0])
			}
		})
	}
}

func BenchmarkFleetDrift5000(b *testing.B) {
	r, rings, devices, ev := evalFixture(MaxReportDevices)
	for i, d := range devices {
		if i%2 == 0 {
			ev[d.ID].Files.Digest = dg("b")
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		rep := Evaluate(r, 7, rings, devices, ev, t0)
		if rep.Truncated || rep.Devices[0].NextAction != DeployBundle || rep.Rings[0].Counts.Verified != len(devices)/2 {
			b.Fatal("incorrect rollout")
		}
	}
}

// FuzzFleetRemediation checks advice against independently generated evidence.
// Bits model missing, stale, offline, untargeted and incomplete snapshots.
func FuzzFleetRemediation(f *testing.F) {
	for _, seed := range []struct{ state, outcome, digest, flags uint8 }{
		{0, 0, 1, 0}, {0, 0, 129, 0}, {0, 0, 129, 64}, {0, 1, 0, 0}, {1, 0, 0, 0}, {0, 2, 1, 0}, {0, 0, 1, 1}, {0, 0, 1, 4}, {0, 0, 1, 16}, {0, 0, 1, 128}, {2, 0, 1, 0},
	} {
		f.Add(seed.state, seed.outcome, seed.digest, seed.flags)
	}
	states := []RolloutState{StateActive, StateRollingBack, StatePaused, StatePreparing, StateCompleted, StateRolledBack}
	outcomes := []string{OutcomeConverged, OutcomePending, OutcomeConflict, OutcomeFailed, "unknown"}
	digests := []string{dg("a"), dg("b"), dg("c"), ""}
	f.Fuzz(func(t *testing.T, state, outcome, digest, flags uint8) {
		r, rings, devices, ev := evalFixture(1)
		r.Status.State = states[int(state)%len(states)]
		e := ev[devices[0].ID]
		e.Files.Outcome = outcomes[int(outcome)%len(outcomes)]
		e.Files.Digest = digests[int(digest)%len(digests)]
		if digest&128 != 0 {
			e.Inference.ObservedAt = t0.Add(-2 * time.Hour)
		}
		if flags&1 != 0 {
			e.Files.ObservedAt = t0.Add(-3 * time.Hour)
		}
		if flags&2 != 0 {
			e.Files = nil
		}
		if flags&4 != 0 {
			e.LastSeenAt = ptr(t0.Add(-5 * time.Hour))
		}
		if flags&8 != 0 {
			devices[0].Ring = "early"
		}
		if flags&16 != 0 {
			e.LastSeenAt = nil
		}
		if flags&32 != 0 {
			delete(rings, "canary")
		}
		if flags&64 != 0 {
			e.SignIn.ObservedAt = t0.Add(-2 * time.Hour)
		}
		ev[devices[0].ID] = e
		rep := Evaluate(r, 5, rings, devices, ev, t0)
		if flags&128 != 0 {
			rep.MarkTruncated()
		}
		d := rep.Devices[0]
		if (!d.Targeted || d.State == StateVerified) && d.NextAction != "" {
			t.Fatal("unexpected advice on verified or untargeted device")
		}
		if d.NextAction != DeployBundle {
			if d.BaselineDigest != "" {
				t.Fatal("baseline leaked without a deployment")
			}
			return
		}
		wantState := StatePending
		if digest&128 != 0 {
			wantState = StateStale
		}
		if flags != 0 || d.State != wantState || (r.Status.State != StateActive && r.Status.State != StateRollingBack) || (e.Files.Outcome != OutcomePending && e.Files.Outcome != OutcomeConverged) {
			t.Fatalf("unsafe deployment %+v", d)
		}
		want, prior := dg("a"), dg("b")
		if r.Status.State == StateRollingBack {
			want, prior = prior, want
		}
		if d.ExpectedDigest != want || d.BaselineDigest != prior || (e.Files.Digest != want && e.Files.Digest != prior) {
			t.Fatalf("deployment used unauthorized pins %+v", d)
		}
	})
}

// Exchanges can only be refreshed after the intended files have converged.
// Keep stale counts and gates authoritative while advising the prerequisite.
func TestRemediationOrdersFileDeliveryBeforeExchange(t *testing.T) {
	for _, kind := range []EvidenceKind{EvidenceInference, EvidenceContentPolicy} {
		t.Run(string(kind), func(t *testing.T) {
			r, rings, devices, ev := evalFixture(1)
			id := devices[0].ID
			e := ev[id]
			x := e.Inference
			next := VerifyInference
			if kind == EvidenceContentPolicy {
				r.RequiredEvidence = append(r.RequiredEvidence, kind)
				policy := *e.Inference
				policy.Outcome = OutcomeEnforced
				e.ContentPolicy, x, next = &policy, &policy, RehearsePolicy
			}
			x.ObservedAt = t0.Add(-2 * time.Hour)
			e.Files.Digest = dg("b")
			check := func(want string) {
				t.Helper()
				ev[id] = e
				rep := Evaluate(r, 7, rings, devices, ev, t0)
				d := rep.Devices[0]
				if d.NextAction != want || d.State != StateStale || rep.Rings[0].Counts.Stale != 1 ||
					(d.BaselineDigest != "") != (want == DeployBundle) || *rep.Rings[0].GateMet {
					t.Fatalf("want %s, got %+v", want, d)
				}
			}
			check(DeployBundle)
			e.SignIn.ObservedAt = x.ObservedAt
			check(CheckSignIn)
			e.SignIn.ObservedAt = t0
			r.RequiredEvidence = append(r.RequiredEvidence, EvidenceNetwork)
			e.Network = []NetworkEvidence{{Observation: Observation{ObservedAt: x.ObservedAt, Outcome: NetworkBlocked}}}
			check(CheckNetwork)
			e.Network[0].ObservedAt = t0
			e.Files.ObservedAt = x.ObservedAt
			check(RefreshFiles)
			e.Files.ObservedAt, e.Files.Digest = t0, dg("a")
			check(next)
		})
	}
}
