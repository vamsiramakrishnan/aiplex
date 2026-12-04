package fleet

import (
	"errors"
	"sort"
	"time"
)

// IngestContext carries what the handler established about a receipt.
type IngestContext struct {
	Now         time.Time
	PrincipalID string   // verified caller principal
	CallerKind  string   // agent | user | client
	Rollout     *Rollout // covering rollout, nil when none
	// ExpectedDigest is ExpectedDigest(...) for the device, "" when none.
	ExpectedDigest string
	// Exchange is the handler's ClassifyExchange result for inference and
	// content_policy receipts.
	Exchange *ExchangeVerdict
	// NewPresenceCode is set by the handler for device-origin receipts,
	// including replays.
	NewPresenceCode string
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func cloneTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	c := *t
	return &c
}

func cloneDecisions(d []FileDecision) []FileDecision {
	if d == nil {
		return nil
	}
	return append([]FileDecision{}, d...)
}

func cloneEvidence(ev Evidence) Evidence {
	out := ev
	out.LastSeenAt = cloneTimePtr(ev.LastSeenAt)
	if ev.Files != nil {
		f := *ev.Files
		f.Decisions = cloneDecisions(f.Decisions)
		f.ConvergedSince = cloneTimePtr(f.ConvergedSince)
		out.Files = &f
	}
	if ev.SignIn != nil {
		s := *ev.SignIn
		out.SignIn = &s
	}
	if ev.Inference != nil {
		x := *ev.Inference
		out.Inference = &x
	}
	if ev.ContentPolicy != nil {
		x := *ev.ContentPolicy
		if x.ContentPolicy != nil {
			rule := *x.ContentPolicy
			x.ContentPolicy = &rule
		}
		out.ContentPolicy = &x
	}
	if ev.Network != nil {
		out.Network = append([]NetworkEvidence{}, ev.Network...)
	}
	if ev.Presence != nil {
		out.Presence = append([]PresenceHash{}, ev.Presence...)
	}
	if ev.Recent != nil {
		out.Recent = append([]ReceiptKey{}, ev.Recent...)
	}
	return out
}

// Public returns a copy without Presence and Recent, for API responses.
func (ev Evidence) Public() Evidence {
	out := cloneEvidence(ev)
	out.Presence, out.Recent = nil, nil
	return out
}

// touchDevice records a device receipt's arrival and rotates the presence code.
func touchDevice(ev *Evidence, ctx IngestContext, res *ReceiptResult) {
	now := ctx.Now.UTC()
	if ev.LastSeenAt == nil || ev.LastSeenAt.Before(now) {
		ev.LastSeenAt = &now
	}
	if ctx.NewPresenceCode == "" {
		return
	}
	exp := now.Add(PresenceTTL)
	list := []PresenceHash{{SHA256: HashPresenceCode(ctx.NewPresenceCode), ExpiresAt: exp}}
	for _, p := range ev.Presence {
		if len(list) < 2 && now.Before(p.ExpiresAt) {
			list = append(list, p)
		}
	}
	ev.Presence = list
	res.PresenceCode = ctx.NewPresenceCode
	res.PresenceExpiresAt = &exp
}

// Ingest merges a receipt that already passed ValidateShape, ValidatePaths,
// ValidateTime and the handler's origin checks. The input is not modified.
// It returns ErrReceiptConflict or ErrSignInRequired without changes.
func Ingest(ev Evidence, rec Receipt, ctx IngestContext) (Evidence, ReceiptResult, error) {
	out := cloneEvidence(ev)
	now := ctx.Now.UTC()
	kind := rec.Kind
	origin := OriginOf(kind)
	key := ReceiptKeyFor(ctx.PrincipalID, rec.ReceiptID)
	body := rec.BodySHA256()
	res := ReceiptResult{DeviceID: ev.DeviceID, Kind: kind}

	// 1. Replay check.
	for _, k := range out.Recent {
		if k.Key != key {
			continue
		}
		if k.BodySHA256 != body {
			return ev, ReceiptResult{}, ErrReceiptConflict
		}
		res.Applied, res.Replayed, res.Outcome, res.Reason = k.Applied, true, k.Outcome, k.Reason
		res.Claim, res.Hook = k.Claim, k.Hook
		if origin == OriginDevice {
			touchDevice(&out, ctx, &res)
		}
		return out, res, nil
	}

	// 2. Sign-in precondition.
	exchange := kind == EvidenceInference || kind == EvidenceContentPolicy
	if exchange && (ev.SignIn == nil || ev.SignIn.PrincipalID != ctx.PrincipalID) {
		return ev, ReceiptResult{}, ErrSignInRequired
	}
	if exchange && ctx.Exchange == nil {
		return ev, ReceiptResult{}, errors.New("fleet: exchange receipt without a verdict")
	}

	// 3. Observation.
	observed := minTime(rec.ObservedAt.UTC(), now)
	if exchange && !ctx.Exchange.StartedAt.IsZero() {
		observed = minTime(ctx.Exchange.StartedAt.UTC(), now)
	}
	obs := Observation{
		ObservedAt: observed, ReceivedAt: now, ReceiptID: rec.ReceiptID, Origin: origin,
		Verification: ReportedByCaller, ExpectedDigest: ctx.ExpectedDigest,
	}
	if kind != EvidenceFiles && kind != EvidenceNetwork {
		obs.Verification = VerifiedByAIPlex
	}
	if ctx.Rollout != nil {
		obs.RolloutID = ctx.Rollout.ID
	}

	// 4 and 5. Outcome by kind, and ordering.
	switch kind {
	case EvidenceFiles:
		f := rec.Files
		switch {
		case f.Reason != "":
			obs.Outcome, obs.Reason = OutcomeFailed, f.Reason
		case hasConflict(f.Decisions):
			obs.Outcome = OutcomeConflict
		case f.Stage == StageVerify && len(f.Decisions) > 0 && allCurrent(f.Decisions):
			obs.Outcome = OutcomeConverged
		default:
			obs.Outcome = OutcomePending
		}
		res.Outcome, res.Reason = obs.Outcome, obs.Reason
		res.Applied = out.Files == nil || !out.Files.ObservedAt.After(observed)
		if res.Applied {
			n := &FilesEvidence{Observation: obs, Stage: f.Stage, Digest: f.Digest, PreviousDigest: f.PreviousDigest, Decisions: cloneDecisions(f.Decisions)}
			if obs.Outcome == OutcomeConverged {
				prev := ev.Files
				if prev != nil && prev.Outcome == OutcomeConverged && prev.Digest == f.Digest &&
					prev.ConvergedSince != nil && !prev.ConvergedSince.After(observed) {
					n.ConvergedSince = cloneTimePtr(prev.ConvergedSince)
				} else {
					since := observed
					n.ConvergedSince = &since
				}
			}
			out.Files = n
		}
	case EvidenceSignIn:
		s := rec.SignIn
		switch {
		case s.NamedContextMatches && s.ActiveContextMatches && s.URLSource == URLSourceContext:
			obs.Outcome = OutcomeSignedIn
		case !s.NamedContextMatches:
			obs.Outcome, obs.Reason = OutcomeContextMismatch, ReasonContextShadowed
		default:
			obs.Outcome, obs.Reason = OutcomeContextMismatch, ReasonContextNotActive
		}
		res.Outcome, res.Reason = obs.Outcome, obs.Reason
		res.Applied = out.SignIn == nil || !out.SignIn.ObservedAt.After(observed)
		if res.Applied {
			if ev.SignIn != nil && ev.SignIn.PrincipalID != ctx.PrincipalID {
				out.Inference, out.ContentPolicy = nil, nil
			}
			out.SignIn = &SignInEvidence{
				Observation: obs, PrincipalID: ctx.PrincipalID, CallerKind: ctx.CallerKind,
				NamedContextMatches: s.NamedContextMatches, ActiveContextMatches: s.ActiveContextMatches, URLSource: s.URLSource,
			}
		}
	case EvidenceInference, EvidenceContentPolicy:
		report, current := rec.Inference, &out.Inference
		if kind == EvidenceContentPolicy {
			report, current = rec.ContentPolicy, &out.ContentPolicy
		}
		v := ctx.Exchange
		obs.Outcome, obs.Reason = v.Outcome, v.Reason
		res.Outcome, res.Reason = obs.Outcome, obs.Reason
		res.Claim, res.Hook = v.Claim, v.Hook
		newNF := obs.Reason == ReasonExchangeNotFound
		switch {
		case *current == nil:
			res.Applied = true
		case newNF && (*current).Reason != ReasonExchangeNotFound:
			// A claim AIPlex cannot find never replaces ledger-backed evidence.
			res.Applied = false
		case !newNF && (*current).Reason == ReasonExchangeNotFound:
			// The ledger write may only have been delayed; the record wins.
			res.Applied = true
		default:
			res.Applied = !(*current).ObservedAt.After(observed)
		}
		if res.Applied {
			ap := v.AccessPoint
			if ap == "" && ctx.Rollout != nil {
				ap = ctx.Rollout.AccessPoint
			}
			x := &ExchangeEvidence{
				Observation: obs, RequestID: report.RequestID, Harness: report.Harness,
				PrincipalID: ctx.PrincipalID, AccessPoint: ap, RecordID: v.RecordID,
				Claim: v.Claim, Hook: v.Hook,
			}
			if kind == EvidenceContentPolicy && ctx.Rollout != nil && ctx.Rollout.ContentPolicy != nil {
				// The rule the handler classified this receipt against.
				rule := *ctx.Rollout.ContentPolicy
				x.ContentPolicy = &rule
			}
			*current = x
		}
	case EvidenceNetwork:
		n := rec.Network
		obs.Outcome = n.Outcome
		switch n.Outcome {
		case NetworkReachable:
			obs.Reason = ReasonDirectEgressOpen
		case NetworkFailed:
			obs.Reason = n.Reason
		}
		res.Outcome, res.Reason = obs.Outcome, obs.Reason
		idx := -1
		for i, e := range out.Network {
			if e.Provider == n.Provider {
				idx = i
			}
		}
		res.Applied = idx < 0 || !out.Network[idx].ObservedAt.After(observed)
		if res.Applied {
			entry := NetworkEvidence{Observation: obs, Provider: n.Provider}
			if idx >= 0 {
				out.Network[idx] = entry
			} else {
				out.Network = append(out.Network, entry)
			}
			sort.Slice(out.Network, func(i, j int) bool { return out.Network[i].Provider < out.Network[j].Provider })
		}
	}

	// 6 and 7. Device-origin receipts.
	if origin == OriginDevice {
		touchDevice(&out, ctx, &res)
	}

	// 8. Recent.
	out.Recent = append(out.Recent, ReceiptKey{Key: key, BodySHA256: body, Kind: kind, Applied: res.Applied, Outcome: res.Outcome, Reason: res.Reason, Claim: res.Claim, Hook: res.Hook})
	if len(out.Recent) > MaxRecentReceipts {
		out.Recent = append([]ReceiptKey{}, out.Recent[len(out.Recent)-MaxRecentReceipts:]...)
	}
	return out, res, nil
}

func hasConflict(d []FileDecision) bool {
	for _, x := range d {
		if x.Action == FileConflict {
			return true
		}
	}
	return false
}

func allCurrent(d []FileDecision) bool {
	for _, x := range d {
		if x.Action != FileCurrent {
			return false
		}
	}
	return true
}
