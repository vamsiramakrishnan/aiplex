package fleet

import (
	"bytes"
	"encoding/json"
	"sort"
	"time"
)

func cloneRollout(r Rollout) Rollout {
	out := r
	out.Bundles = append([]Bundle(nil), r.Bundles...)
	out.Rings = append([]string(nil), r.Rings...)
	out.RequiredEvidence = append([]EvidenceKind(nil), r.RequiredEvidence...)
	if r.Status != nil {
		s := *r.Status
		s.Decisions = make([]Decision, len(r.Status.Decisions))
		for i, d := range r.Status.Decisions {
			s.Decisions[i] = cloneDecision(d)
		}
		out.Status = &s
	}
	return out
}

func cloneRingReport(r RingReport) RingReport {
	out := r
	if r.Gate != nil {
		g := *r.Gate
		out.Gate = &g
	}
	if r.GateMet != nil {
		m := *r.GateMet
		out.GateMet = &m
	}
	return out
}

func cloneGateResult(g *GateResult) *GateResult {
	if g == nil {
		return nil
	}
	out := GateResult{Met: g.Met, Rings: make([]RingReport, len(g.Rings))}
	for i, r := range g.Rings {
		out.Rings[i] = cloneRingReport(r)
	}
	return &out
}

func cloneDecision(d Decision) Decision {
	d.Gate = cloneGateResult(d.Gate)
	return d
}

// Create returns r with a new status: preparing, stage 0 and a create
// decision. The rollout targets nothing until Activate.
func Create(r Rollout, principalID, actorID, reason string, now time.Time) Rollout {
	out := cloneRollout(r)
	if reason == "" {
		reason = "Created"
	}
	out.Status = &RolloutStatus{State: StatePreparing, Stage: 0, Decisions: []Decision{{
		Action: ActionCreate, ToState: StatePreparing, PrincipalID: principalID, ActorID: actorID, At: now.UTC(), Reason: reason,
	}}}
	return out
}

// Activate moves a preparing rollout, read at fromRevision, to active and
// records an activate decision. Any other state returns ErrTransitionInvalid.
func Activate(ro Rollout, fromRevision uint64, principalID, actorID string, now time.Time) (Rollout, error) {
	if ro.Status == nil || ro.Status.State != StatePreparing {
		return Rollout{}, ErrTransitionInvalid
	}
	out := cloneRollout(ro)
	st := out.Status
	st.Decisions = append(st.Decisions, Decision{
		Action: ActionActivate, FromState: StatePreparing, ToState: StateActive, FromStage: st.Stage, ToStage: st.Stage,
		FromRevision: fromRevision, PrincipalID: principalID, ActorID: actorID, At: now.UTC(), Reason: "Activated",
	})
	st.State = StateActive
	if n := len(st.Decisions); n > MaxDecisions {
		st.Decisions = append([]Decision(nil), st.Decisions[n-MaxDecisions:]...)
	}
	return out, nil
}

// SameSpec reports whether a and b are the same rollout apart from Status.
// It compares the JSON encodings, so every field a rollout carries counts.
func SameSpec(a, b Rollout) bool {
	a, b = cloneRollout(a), cloneRollout(b)
	a.Status, b.Status = nil, nil
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && bytes.Equal(x, y)
}

func sortedBundles(b []Bundle) []Bundle {
	out := append([]Bundle(nil), b...)
	sort.Slice(out, func(i, j int) bool { return out[i].OS < out[j].OS })
	return out
}

// Update returns next with current's status. It returns ErrImmutable when
// access_point, bundles (by OS) or rings (in order) differ.
func Update(current, next Rollout) (Rollout, error) {
	if current.AccessPoint != next.AccessPoint || len(current.Rings) != len(next.Rings) || len(current.Bundles) != len(next.Bundles) {
		return Rollout{}, ErrImmutable
	}
	for i := range current.Rings {
		if current.Rings[i] != next.Rings[i] {
			return Rollout{}, ErrImmutable
		}
	}
	a, b := sortedBundles(current.Bundles), sortedBundles(next.Bundles)
	for i := range a {
		if a[i] != b[i] {
			return Rollout{}, ErrImmutable
		}
	}
	if !sameContentPolicy(current.ContentPolicy, next.ContentPolicy) {
		return Rollout{}, ErrImmutable
	}
	out := cloneRollout(next)
	if next.ContentPolicy != nil {
		rule := *next.ContentPolicy
		out.ContentPolicy = &rule
	}
	out.Status = cloneRollout(current).Status
	return out, nil
}

func sameContentPolicy(a, b *ContentPolicyRule) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func gateOver(report RolloutReport, upTo int) GateResult {
	g := GateResult{Met: true, Rings: []RingReport{}}
	for i := 0; i <= upTo; i++ {
		if i >= len(report.Rings) {
			g.Met = false
			continue
		}
		rr := cloneRingReport(report.Rings[i])
		if report.Truncated || rr.GateMet == nil || !*rr.GateMet {
			g.Met = false
		}
		g.Rings = append(g.Rings, rr)
	}
	return g
}

func rollbackGate(report RolloutReport) GateResult {
	g := GateResult{Met: !report.Truncated, Rings: []RingReport{}}
	total := 0
	for _, r := range report.Rings {
		if !r.Targeted {
			continue
		}
		total += r.Counts.Devices
		if r.Counts.FilesReported != r.Counts.Devices {
			g.Met = false
		}
		g.Rings = append(g.Rings, cloneRingReport(r))
	}
	if total == 0 {
		// No devices at all means no evidence that anything was rolled back.
		g.Met = false
	}
	return g
}

// Decide applies a decision to a rollout read at revision. report must be
// Evaluate of that same rollout.
func Decide(current Rollout, revision uint64, req DecisionRequest, report RolloutReport, principalID, actorID string, now time.Time) (Rollout, Decision, error) {
	if current.Status == nil {
		return Rollout{}, Decision{}, ErrTransitionInvalid
	}
	st := current.Status
	d := Decision{
		Action: req.Action, FromState: st.State, ToState: st.State, FromStage: st.Stage, ToStage: st.Stage,
		FromRevision: revision, PrincipalID: principalID, ActorID: actorID, At: now.UTC(), Reason: req.Reason,
	}
	var gate *GateResult
	last := len(current.Rings) - 1
	switch {
	case req.Action == ActionPromote && st.State == StateActive && st.Stage < last:
		g := gateOver(report, st.Stage)
		gate, d.ToStage = &g, st.Stage+1
	case req.Action == ActionComplete && st.State == StateActive && st.Stage == last:
		g := gateOver(report, last)
		gate, d.ToState = &g, StateCompleted
	case req.Action == ActionComplete && st.State == StateRollingBack:
		g := rollbackGate(report)
		gate, d.ToState = &g, StateRolledBack
	case req.Action == ActionRollback && (st.State == StateActive || st.State == StatePaused):
		for _, b := range current.Bundles {
			if b.PreviousDigest == "" {
				return Rollout{}, Decision{}, ErrRollbackUnavailable
			}
		}
		d.ToState = StateRollingBack
	case req.Action == ActionPause && st.State == StateActive:
		d.ToState = StatePaused
	case req.Action == ActionResume && st.State == StatePaused:
		d.ToState = StateActive
	default:
		return Rollout{}, Decision{}, ErrTransitionInvalid
	}
	if gate != nil {
		if !gate.Met && !req.OverrideGate {
			return Rollout{}, Decision{}, &GateError{Result: *gate}
		}
		d.Gate = gate
		d.GateOverridden = req.OverrideGate && !gate.Met
	}
	out := cloneRollout(current)
	out.Status.State, out.Status.Stage = d.ToState, d.ToStage
	out.Status.Decisions = append(out.Status.Decisions, cloneDecision(d))
	if n := len(out.Status.Decisions); n > MaxDecisions {
		out.Status.Decisions = append([]Decision(nil), out.Status.Decisions[n-MaxDecisions:]...)
	}
	return out, cloneDecision(d), nil
}
