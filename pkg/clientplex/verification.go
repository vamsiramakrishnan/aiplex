package clientplex

import "time"

// VerificationKind is the resources.Store kind that holds the latest client
// verification of a registration. The record id is the registration id.
const VerificationKind = "client-verification"

// Verification states. A failed verification is stored too, so a later
// failure replaces an earlier success.
const (
	VerificationVerified = "verified"
	VerificationFailed   = "failed"
)

// Verification records the outcome of one proof that a single request with a
// token for this registration reached its access point. It holds no secrets.
type Verification struct {
	Status               string    `json:"status"`
	Reason               string    `json:"reason,omitempty"`
	CheckedAt            time.Time `json:"checked_at"`
	RequestID            string    `json:"request_id"`
	RegistrationRevision uint64    `json:"registration_revision"`
	AccessPointID        string    `json:"access_point_id"`
	AccessPointRevision  uint64    `json:"access_point_revision"`
}

// ApplyVerification attaches the stored verification to the plan. It upgrades
// support_status to verified only when the verification succeeded and both
// revisions are non-zero and equal to the current registration and access point
// revisions. Anything else leaves the plan configured-unverified.
func (p *Plan) ApplyVerification(v Verification, registrationRevision, accessPointRevision uint64) {
	p.Verification = &v
	if v.Status != VerificationVerified {
		return
	}
	if registrationRevision == 0 || accessPointRevision == 0 {
		return
	}
	if v.RegistrationRevision != registrationRevision || v.AccessPointRevision != accessPointRevision {
		return
	}
	p.SupportStatus = "verified"
	p.Coverage.ClientVerification = "observed"
}
