package trust

import (
	"slices"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// ResourceFailure reports whether an error class of the usage ledger says that the
// resource itself failed: a server error, a timeout or no connection. No other class counts
// against it, not even a new one: most are refusals, or faults of the caller or of AIPlex.
// The A2A route has its own classes for failures, but its records name no version, so they
// do not reach trust.
func ResourceFailure(class string) bool {
	switch class {
	case "upstream_error", "timeout", "model_invocation_failed", "delegate_invocation_failed", "child_invocation_failed":
		return true
	}
	return false
}

// tally counts the calls of one version, in the order in which they were made.
type tally struct {
	Summary  // the plain counts, and the tier that the calls have earned
	answered int64
	people   map[string]person
	groups   map[string]bool // nil until a call names its groups

	// The evidence of peers: the callers other than the owner, each with no more than
	// the first calls of a day.
	peerAnswered, peerFailed int64
	mostFailed               int64 // failures that the peer with the most of them had
	peerWorkforce            int64
}

// person is what a tally keeps of one caller or judge.
type person struct {
	day, today int64 // calls that count on the latest UTC day with one
	failed     int64 // calls that count as a peer's and failed
	score      float64
	judged     time.Time

	caller, workforce, peer, peerWorkforce bool
}

func newTally() *tally {
	return &tally{Summary: Summary{Tier: TierUnverified}, people: map[string]person{}}
}

// once sets a flag and returns 1 if it was not set before.
func once(flag *bool) int64 {
	if *flag {
		return 0
	}
	*flag = true
	return 1
}

// add counts a call. It is a use if the version answered it or failed it. Anything
// else, such as a refusal, says nothing about the version.
func (t *tally) add(target Target, policy Policy, r usageledger.Record) {
	t.TotalManagedUses++
	failed := r.Status == usageledger.StatusError && ResourceFailure(r.ErrorClass)
	switch {
	case failed:
		t.Errors++
		t.ConsecutiveErrors++
	case r.Status == usageledger.StatusOK:
		t.answered++
		t.ConsecutiveErrors = 0
	case r.Status == usageledger.StatusDenied:
		t.Denied++
		return
	default:
		return
	}
	if r.CallerGroups != nil && t.groups == nil {
		t.groups = map[string]bool{}
	}
	for _, group := range r.CallerGroups {
		if group != "" {
			t.groups[group] = true
		}
	}

	owner := isOwnerRecord(target, policy, r)
	unknownGroup := policy.ExcludeOwnerFromPeerCount && target.Owner.Group != "" && r.CallerGroups == nil
	peer := !owner && !unknownGroup && r.PrincipalID != ""
	workforce := r.CallerKind == sharing.CallerUser || r.CallerKind == sharing.CallerClient
	if owner {
		t.SelfUses++
	}
	p := t.people[r.PrincipalID]
	if r.PrincipalID != "" {
		t.DistinctPrincipals += once(&p.caller)
		if workforce {
			t.DistinctWorkforceUsers += once(&p.workforce)
		}
	}
	if peer && !failed {
		t.DistinctNonOwnerPrincipals += once(&p.peer)
		if workforce {
			t.peerWorkforce += once(&p.peerWorkforce)
		}
	}
	if day := r.StartedAt.Unix() / (24 * 60 * 60); day != p.day {
		p.day, p.today = day, 0
	}
	if p.today < int64(policy.MaxUsesPerPrincipalPerDay) {
		p.today++
		t.DeduplicatedUses++
		switch {
		case !peer:
		case failed:
			p.failed++
			t.peerFailed++
			t.mostFailed = max(t.mostFailed, p.failed)
		default:
			t.peerAnswered++
			t.earn(policy)
		}
	}
	t.people[r.PrincipalID] = p
}

// peerUses counts the calls of peers, without the failures of the one person who had the
// most, so that nobody alone can keep a version from a tier, or lift it to one, by calls
// that fail.
func (t *tally) peerUses() int64 { return t.peerAnswered + t.peerFailed - t.mostFailed }

// earn raises the tier once the calls of peers suffice for it. A tier once earned stays:
// where it is needed to call the version, no call would show that a failure is over.
func (t *tally) earn(policy Policy) {
	uses := t.peerUses()
	bound, _ := WilsonLowerBound95(t.peerAnswered, uses)
	switch {
	case uses >= policy.TrustedMinUses &&
		t.DistinctNonOwnerPrincipals >= policy.TrustedMinNonOwnerPrincipals &&
		t.peerWorkforce >= policy.TrustedMinWorkforceUsers &&
		bound >= policy.TrustedMinWilson:
		t.Tier = TierTrusted
	case t.Tier == TierUnverified &&
		uses >= policy.EmergingMinUses &&
		t.DistinctNonOwnerPrincipals >= policy.EmergingMinNonOwnerPrincipals &&
		bound >= policy.EmergingMinWilson:
		t.Tier = TierEmerging
	}
}

// judge keeps what a person said last about the version.
func (t *tally) judge(f usageledger.Feedback) {
	if p := t.people[f.By]; f.By != "" && !f.CreatedAt.Before(p.judged) {
		p.judged, p.score = f.CreatedAt, f.Score
		t.people[f.By] = p
	}
}

// negativeSince counts the people whose last judgement is negative and later than at.
func (t *tally) negativeSince(at time.Time) (people int64) {
	for _, p := range t.people {
		if p.score < 0 && p.judged.After(at) {
			people++
		}
	}
	return people
}

// summary returns the figures of the version. The tier is that of its calls alone.
func (t *tally) summary(policy Policy) Summary {
	out := t.Summary
	if attempts := t.answered + t.Errors; attempts > 0 {
		rate := float64(t.answered) / float64(attempts)
		out.SuccessRate = &rate
	}
	if t.groups != nil {
		groups := int64(len(t.groups))
		out.DistinctGroups = &groups
	}
	// A negative judgement weighs like some failures of that person. Again the one
	// person with the most is left out.
	against, most := t.peerFailed, t.mostFailed
	for _, p := range t.people {
		switch {
		case p.score > 0:
			out.PositiveFeedbackPrincipals++
		case p.score < 0:
			out.NegativeFeedbackPrincipals++
			against += policy.NegativeFeedbackPenalty
			most = max(most, p.failed+policy.NegativeFeedbackPenalty)
		}
	}
	if t.peerAnswered+t.peerFailed > 0 {
		if bound, known := WilsonLowerBound95(t.peerAnswered, t.peerAnswered+against-most); known {
			out.WilsonLowerBound = &bound
		}
	}
	return out
}

// score rates the version between 0 and 1 by its figures. It is nil while no peer has
// used it and no operator has attested it.
func (t *tally) score(policy Policy, sum Summary) *float64 {
	score := 1.0
	switch {
	case sum.Quarantined:
		if t.answered+t.Errors == 0 {
			return nil
		}
		score = 0
	case sum.WilsonLowerBound != nil:
		breadth := float64(sum.DistinctNonOwnerPrincipals) / float64(policy.TrustedMinNonOwnerPrincipals)
		volume := float64(t.peerUses()) / float64(policy.TrustedMinUses)
		score = 0.65*(*sum.WilsonLowerBound) + 0.20*min(1, breadth) + 0.15*min(1, volume)
		if net := sum.PositiveFeedbackPrincipals - sum.NegativeFeedbackPrincipals; net > 0 {
			score += min(0.05, 0.01*float64(net))
		}
		if sum.Attested {
			score = max(score, 0.90)
		}
		score = min(score, 1)
	case !sum.Attested:
		return nil
	}
	return &score
}

func isOwnerRecord(target Target, policy Policy, r usageledger.Record) bool {
	if target.Owner.PrincipalID != "" && r.PrincipalID == target.Owner.PrincipalID {
		return true
	}
	if target.Provenance.CreatedByPrincipalID != "" && r.PrincipalID == target.Provenance.CreatedByPrincipalID {
		return true
	}
	if target.Owner.AgentID != "" && (r.ActorID == target.Owner.AgentID || r.PrincipalID == target.Owner.AgentID) {
		return true
	}
	if target.Provenance.CreatedByAgentID != "" && (r.ActorID == target.Provenance.CreatedByAgentID || r.PrincipalID == target.Provenance.CreatedByAgentID) {
		return true
	}
	if !policy.ExcludeOwnerFromPeerCount || target.Owner.Group == "" || r.CallerGroups == nil {
		return false
	}
	if slices.Contains(r.CallerGroups, target.Owner.Group) {
		return true
	}
	if !sharing.IsSourceQualifiedGroup(target.Owner.Group) {
		return false
	}
	rawOwnerGroup := sharing.StripGroupSource(target.Owner.Group)
	for _, cg := range r.CallerGroups {
		if !sharing.IsSourceQualifiedGroup(cg) && cg == rawOwnerGroup {
			return true
		}
	}
	return false
}
