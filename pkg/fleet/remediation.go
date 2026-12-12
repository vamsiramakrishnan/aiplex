package fleet

// Next actions are advice for the operator, never grants to modify a device.
const (
	Hold            = "hold"
	Reconnect       = "reconnect"
	RefreshFiles    = "refresh_files"
	ResolveConflict = "resolve_conflict"
	ReviewFiles     = "review_files"
	DeployBundle    = "deploy_bundle"
	CheckSignIn     = "check_sign_in"
	VerifyInference = "verify_inference"
	RehearsePolicy  = "rehearse_policy"
	CheckNetwork    = "check_network"
	Investigate     = "investigate"
)

// DeliveryPins resolves the approved target and replacement baseline for
// this rollout direction. Unlike ExpectedDigest it excludes paused, terminal
// and future rings, which are still visible for evidence review.
func (r Rollout) DeliveryPins(ring, os string) (target, baseline string, ok bool) {
	if r.Status == nil || r.Status.Stage >= len(r.Rings) || (r.Status.State != StateActive && r.Status.State != StateRollingBack) {
		return "", "", false
	}
	target, targeted, _ := ExpectedDigest(r, ring, os)
	if !targeted || !ValidDigest(target) {
		return "", "", false
	}
	b := bundleFor(r, os)
	baseline = b.PreviousDigest
	if r.Status.State == StateRollingBack {
		baseline = b.Digest
	}
	if (baseline != "" && !ValidDigest(baseline)) || (r.Status.State == StateRollingBack && baseline == "") || target == baseline {
		return "", "", false
	}
	return target, baseline, true
}

// deliveryState keeps stale exchange evidence visible to rollout gates.
// Only inference and content-policy checks depend on file convergence.
func (d DeviceReport) deliveryState() bool {
	staleExchange := false
	for _, e := range d.Evidence {
		if !e.Required {
			continue
		}
		switch e.State {
		case StateStale:
			if e.Kind != EvidenceInference && e.Kind != EvidenceContentPolicy {
				return false
			}
			staleExchange = true
		case StateVerified, StateReported, StatePending, StateUnknown:
		default:
			return false
		}
	}
	if staleExchange {
		return d.State == StateStale
	}
	return d.State == StatePending
}

// PendingDelivery checks the file evidence behind a deployment suggestion.
// A conflicting, stale, duplicated or unrelated receipt cannot justify it.
func (d DeviceReport) PendingDelivery(target, prior string) bool {
	return d.Targeted && ValidDigest(target) && d.deliveryState() && d.pendingFiles(target, prior)
}

func (d DeviceReport) pendingFiles(target, prior string) bool {
	found := false
	for _, e := range d.Evidence {
		if e.Kind != EvidenceFiles {
			continue
		}
		if found || !e.Required || e.State != StatePending ||
			(e.Outcome != OutcomePending && e.Reason != ReasonDigestPending) ||
			!ValidDigest(e.Digest) || (e.Digest != target && e.Digest != prior) {
			return false
		}
		found = true
	}
	return found
}

// remediation follows the order in deriveStatuses. A fresh, recognizable
// file report is a prerequisite for delivery. Never infer a trusted baseline
// from the files a device says it has.
func remediation(d DeviceReport, r Rollout, incomplete bool) (action, baseline string) {
	target, prior, live := r.DeliveryPins(d.Ring, d.OS)
	if incomplete || !live || target != d.ExpectedDigest {
		return Hold, ""
	}
	if d.State == StateOffline {
		return Reconnect, ""
	}
	if d.State == StateUnknown {
		return RefreshFiles, ""
	}
	signedIn, filesPending := false, false
	for _, e := range d.Evidence {
		if e.Kind == EvidenceSignIn {
			signedIn = e.State == StateVerified
		}
		if !e.Required || e.State == StateVerified || e.State == StateReported {
			continue
		}
		switch e.Kind {
		case EvidenceFiles:
			switch e.State {
			case StateStale, StateUnknown:
				return RefreshFiles, ""
			case StateConflict:
				return ResolveConflict, ""
			case StatePending:
				if !d.deliveryState() {
					filesPending = true
					continue
				}
				if d.pendingFiles(target, prior) {
					return DeployBundle, prior
				}
			}
			return ReviewFiles, ""
		case EvidenceSignIn:
			return CheckSignIn, ""
		case EvidenceInference, EvidenceContentPolicy:
			if filesPending {
				continue
			}
			if !signedIn {
				return CheckSignIn, ""
			}
			if e.Kind == EvidenceInference {
				return VerifyInference, ""
			}
			return RehearsePolicy, ""
		case EvidenceNetwork:
			return CheckNetwork, ""
		}
	}
	return Investigate, ""
}

// MarkTruncated invalidates gates and delivery advice if either store scan
// stopped early, even when the visible cohort fit within the report limit.
func (r *RolloutReport) MarkTruncated() {
	r.Truncated = true
	for i := range r.Rings {
		if r.Rings[i].GateMet != nil {
			*r.Rings[i].GateMet = false
		}
	}
	for i := range r.Devices {
		d := &r.Devices[i]
		if d.Targeted && d.State != StateVerified {
			d.NextAction, d.BaselineDigest = Hold, ""
		}
	}
}
