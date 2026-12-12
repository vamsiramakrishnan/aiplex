package fleet

import (
	"sort"
	"time"
)

func ringIndex(r Rollout, ring string) int {
	for i, id := range r.Rings {
		if id == ring {
			return i
		}
	}
	return -1
}

func bundleFor(r Rollout, os string) *Bundle {
	for i := range r.Bundles {
		if r.Bundles[i].OS == os {
			return &r.Bundles[i]
		}
	}
	return nil
}

// stageOf is the rollout's stage, or -1 when it has no status (no ring is
// targeted).
func stageOf(r Rollout) int {
	if r.Status == nil || !r.Status.State.Activated() {
		// A rollout that has not passed activation targets no ring, but it
		// still covers its rings and OSes so its claims are not stale.
		return -1
	}
	return r.Status.Stage
}

// ExpectedDigest says which digest a device in ring on os should have.
// covered is false when the ring is not in the rollout or no bundle matches os.
func ExpectedDigest(r Rollout, ring, os string) (digest string, targeted bool, covered bool) {
	idx := ringIndex(r, ring)
	b := bundleFor(r, os)
	if idx < 0 || b == nil {
		return "", false, false
	}
	targeted = idx <= stageOf(r)
	if r.Status != nil && (r.Status.State == StateRollingBack || r.Status.State == StateRolledBack) {
		return b.PreviousDigest, targeted, true
	}
	if targeted {
		return b.Digest, true, true
	}
	return b.PreviousDigest, false, true
}

func timePtr(t time.Time) *time.Time { return &t }

func required(r *Rollout, k EvidenceKind) bool {
	if r == nil {
		return false
	}
	for _, x := range r.RequiredEvidence {
		if x == k {
			return true
		}
	}
	return false
}

// DeriveDevice computes one device's state within a rollout. r may be nil.
func DeriveDevice(d Device, ev *Evidence, r *Rollout, now time.Time) DeviceReport {
	rep := DeviceReport{DeviceID: d.ID, Ring: d.Ring, OS: d.OS}
	if ev != nil && ev.LastSeenAt != nil {
		rep.LastSeenAt = cloneTimePtr(ev.LastSeenAt)
	}
	var expected string
	var bundle *Bundle
	covered := false
	if r != nil {
		expected, rep.Targeted, covered = ExpectedDigest(*r, d.Ring, d.OS)
		if covered {
			bundle = bundleFor(*r, d.OS)
		} else {
			expected, rep.Targeted = "", false
		}
	}
	rep.ExpectedDigest = expected
	var empty Evidence
	e := &empty
	if ev != nil {
		e = ev
	}
	var stale time.Duration
	if covered {
		stale = time.Duration(r.Freshness.StaleAfterSeconds) * time.Second
	}
	rep.Evidence = deriveStatuses(e, r, covered, expected, rep.Targeted, bundle, stale, now)

	switch {
	case ev == nil || ev.LastSeenAt == nil:
		rep.State, rep.Reason = StateUnknown, ReasonNoDeviceReceipt
		return rep
	case !covered:
		rep.State, rep.Reason = StatePending, ReasonNoRollout
		return rep
	case now.Sub(*ev.LastSeenAt) > time.Duration(r.Freshness.OfflineAfterSeconds)*time.Second:
		rep.State, rep.Reason = StateOffline, ReasonOffline
		return rep
	}
	rep.State = StateVerified
	for _, want := range []State{StateConflict, StateFailed, StateStale, StatePending} {
		for _, s := range rep.Evidence {
			if !s.Required {
				continue
			}
			if s.State == want || (want == StatePending && s.State == StateUnknown) {
				rep.State, rep.Reason = want, s.Reason
				return rep
			}
		}
	}
	return rep
}

func deriveStatuses(ev *Evidence, r *Rollout, covered bool, expected string, targeted bool, bundle *Bundle, stale time.Duration, now time.Time) []EvidenceStatus {
	files := deriveFiles(ev.Files, expected, targeted, bundle)
	filesReported := files.State == StateReported
	out := []EvidenceStatus{files,
		deriveSignIn(ev.SignIn),
		deriveExchange(EvidenceInference, ev.Inference, r, ev, filesReported),
		deriveContentPolicy(ev.ContentPolicy, r, ev, filesReported),
		deriveNetwork(ev.Network),
	}
	for i := range out {
		out[i].Required = covered && required(r, out[i].Kind)
		if covered && out[i].State != StateUnknown && out[i].ObservedAt != nil && now.Sub(*out[i].ObservedAt) > stale {
			out[i].State, out[i].Reason = StateStale, ReasonStale
		}
	}
	return out
}

func baseStatus(kind EvidenceKind, o Observation) EvidenceStatus {
	return EvidenceStatus{Kind: kind, Outcome: o.Outcome, Reason: o.Reason, ObservedAt: timePtr(o.ObservedAt), Verification: o.Verification}
}

func deriveFiles(f *FilesEvidence, expected string, targeted bool, b *Bundle) EvidenceStatus {
	if f == nil {
		return EvidenceStatus{Kind: EvidenceFiles, State: StateUnknown}
	}
	s := baseStatus(EvidenceFiles, f.Observation)
	s.Digest = f.Digest
	switch f.Outcome {
	case OutcomeConverged:
		switch {
		case !targeted && expected == "":
			s.State, s.Reason = StatePending, ReasonNotTargeted
		case expected != "" && f.Digest == expected:
			s.State = StateReported
		case b != nil && (f.Digest == b.Digest || (b.PreviousDigest != "" && f.Digest == b.PreviousDigest)):
			s.State, s.Reason = StatePending, ReasonDigestPending
		default:
			s.State, s.Reason = StateFailed, ReasonUnexpectedDigest
		}
	case OutcomeConflict:
		s.State = StateConflict
	case OutcomeFailed:
		s.State = StateFailed
	default:
		s.State = StatePending
	}
	return s
}

func deriveSignIn(si *SignInEvidence) EvidenceStatus {
	if si == nil {
		return EvidenceStatus{Kind: EvidenceSignIn, State: StateUnknown}
	}
	s := baseStatus(EvidenceSignIn, si.Observation)
	s.PrincipalID = si.PrincipalID
	if si.Outcome == OutcomeSignedIn {
		s.State = StateVerified
	} else {
		s.State = StateFailed
	}
	return s
}

func deriveExchange(kind EvidenceKind, x *ExchangeEvidence, r *Rollout, ev *Evidence, filesReported bool) EvidenceStatus {
	if x == nil {
		return EvidenceStatus{Kind: kind, State: StateUnknown}
	}
	s := baseStatus(kind, x.Observation)
	s.RequestID, s.RecordID, s.Harness, s.PrincipalID = x.RequestID, x.RecordID, x.Harness, x.PrincipalID
	s.Claim, s.Hook = x.Claim, x.Hook
	switch {
	case ev.SignIn == nil || x.PrincipalID != ev.SignIn.PrincipalID:
		s.State, s.Reason = StatePending, ReasonDeveloperChanged
	case x.Outcome == OutcomeVerified || x.Outcome == OutcomeEnforced:
		// A device keeps its receipts when it moves to a different rollout.
		if r != nil && x.AccessPoint != r.AccessPoint {
			s.State, s.Reason = StatePending, ReasonWrongAccessPoint
			break
		}
		cs := ev.Files != nil && ev.Files.ConvergedSince != nil
		if filesReported && cs && !x.ObservedAt.Before(*ev.Files.ConvergedSince) {
			s.State = StateVerified
		} else {
			s.State, s.Reason = StatePending, ReasonBeforeConvergence
		}
	case x.Outcome == OutcomeUnverified && x.Reason == ReasonExchangeNotFound:
		s.State = StatePending
	default:
		s.State = StateFailed
	}
	return s
}

// deriveContentPolicy is deriveExchange for content-policy evidence, which
// counts for a rollout only if it was judged against the rule the rollout
// names (or, for a generic rollout, against none). A rehearsal judged under
// another rule, another revision or no rule shows its claim but stays
// pending with RULE_NOT_REHEARSED until the rollout's own rule is rehearsed.
func deriveContentPolicy(x *ExchangeEvidence, r *Rollout, ev *Evidence, filesReported bool) EvidenceStatus {
	s := deriveExchange(EvidenceContentPolicy, x, r, ev, filesReported)
	if x == nil || r == nil {
		return s
	}
	if !sameRule(x.ContentPolicy, r.ContentPolicy) {
		s.State, s.Reason = StatePending, ReasonRuleNotRehearsed
	}
	return s
}

// sameRule reports whether two content-policy rules are both absent or
// equal in every field.
func sameRule(a, b *ContentPolicyRule) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func deriveNetwork(n []NetworkEvidence) EvidenceStatus {
	if len(n) == 0 {
		return EvidenceStatus{Kind: EvidenceNetwork, State: StateUnknown}
	}
	oldest := n[0]
	reachable, failed := false, false
	for _, e := range n {
		if e.ObservedAt.Before(oldest.ObservedAt) {
			oldest = e
		}
		reachable = reachable || e.Outcome == NetworkReachable
		failed = failed || (e.Outcome != NetworkBlocked && e.Outcome != NetworkReachable)
	}
	s := baseStatus(EvidenceNetwork, oldest.Observation)
	s.Outcome, s.Reason = NetworkBlocked, ""
	switch {
	case reachable:
		s.State, s.Outcome, s.Reason = StateFailed, NetworkReachable, ReasonDirectEgressOpen
	case failed:
		s.State, s.Outcome, s.Reason = StateFailed, NetworkFailed, ReasonProbeFailed
	default:
		s.State = StateReported
	}
	if len(n) == 1 {
		s.Provider = n[0].Provider
	}
	return s
}

func countState(c *Counts, s State) {
	switch s {
	case StateVerified:
		c.Verified++
	case StatePending:
		c.Pending++
	case StateConflict:
		c.Conflict++
	case StateFailed:
		c.Failed++
	case StateStale:
		c.Stale++
	case StateOffline:
		c.Offline++
	default:
		c.Unknown++
	}
}

// ReportDevices returns the covered devices in stable report order. Store
// adapters can limit the evidence they decode without changing which devices
// the report shows. A clipped result must be marked truncated.
func ReportDevices(r Rollout, devices []Device) ([]Device, bool) {
	in := make([]Device, 0, len(devices))
	for _, d := range devices {
		if ringIndex(r, d.Ring) >= 0 && bundleFor(r, d.OS) != nil {
			in = append(in, d)
		}
	}
	sort.SliceStable(in, func(i, j int) bool {
		a, b := ringIndex(r, in[i].Ring), ringIndex(r, in[j].Ring)
		if a != b {
			return a < b
		}
		return in[i].ID < in[j].ID
	})
	if len(in) > MaxReportDevices {
		return in[:MaxReportDevices], true
	}
	return in, false
}

// Evaluate derives the rollout report. rings holds the ring records by ID;
// evidence holds each device's evidence by device ID.
func Evaluate(r Rollout, revision uint64, rings map[string]Ring, devices []Device, evidence map[string]Evidence, now time.Time) RolloutReport {
	rep := RolloutReport{RolloutID: r.ID, Revision: revision, AccessPoint: r.AccessPoint, GeneratedAt: now, Rings: []RingReport{}}
	if r.Status != nil {
		rep.State, rep.Stage = r.Status.State, r.Status.Stage
	}
	if rep.State == StateRollingBack || rep.State == StateRolledBack {
		rep.Notices = append(rep.Notices, RollbackNotice)
	}
	in, truncated := ReportDevices(r, devices)
	rep.Truncated = truncated
	rep.Devices = make([]DeviceReport, 0, len(in))
	counts := make([]Counts, len(r.Rings))
	for _, d := range in {
		var ev *Evidence
		if e, ok := evidence[d.ID]; ok {
			ev = &e
		}
		dr := DeriveDevice(d, ev, &r, now)
		if dr.Targeted && dr.State != StateVerified {
			ring, exists := rings[d.Ring]
			dr.NextAction, dr.BaselineDigest = remediation(dr, r, rep.Truncated || !exists || ring.Gate.MinVerifiedDevices < 1)
		}
		rep.Devices = append(rep.Devices, dr)
		c := &counts[ringIndex(r, d.Ring)]
		c.Devices++
		countState(c, dr.State)
		for _, s := range dr.Evidence {
			if s.Kind == EvidenceFiles && s.State == StateReported {
				c.FilesReported++
			}
		}
	}
	for i, id := range r.Rings {
		rr := RingReport{Ring: id, Targeted: i <= stageOf(r), Counts: counts[i]}
		if ring, ok := rings[id]; ok {
			g := ring.Gate
			rr.Gate = &g
			if rr.Targeted {
				c := rr.Counts
				met := c.Verified >= g.MinVerifiedDevices && c.Verified*100 >= g.MinVerifiedPercent*c.Devices &&
					c.Conflict+c.Failed <= g.MaxFailedDevices && !rep.Truncated
				rr.GateMet = &met
			}
		}
		rep.Rings = append(rep.Rings, rr)
	}
	return rep
}
