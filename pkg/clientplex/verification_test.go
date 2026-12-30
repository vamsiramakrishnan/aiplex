package clientplex

import "testing"

func TestApplyVerification(t *testing.T) {
	const regRev, apRev = uint64(3), uint64(7)
	base := Verification{
		Status:               VerificationVerified,
		RequestID:            "req-1",
		RegistrationRevision: regRev,
		AccessPointID:        "models",
		AccessPointRevision:  apRev,
	}
	tests := []struct {
		name       string
		v          Verification
		regRev     uint64
		apRev      uint64
		wantStatus string
		wantCover  string
		wantSet    bool
	}{
		{"match", base, regRev, apRev, "verified", "observed", true},
		{"failed status", withStatus(base, VerificationFailed), regRev, apRev, "configured-unverified", "not-observed", true},
		{"stale registration revision", base, regRev + 1, apRev, "configured-unverified", "not-observed", true},
		{"stale access point revision", base, regRev, apRev + 1, "configured-unverified", "not-observed", true},
		{"zero registration revision", zeroRevs(base, true, false), 0, apRev, "configured-unverified", "not-observed", true},
		{"zero access point revision", zeroRevs(base, false, true), regRev, 0, "configured-unverified", "not-observed", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := Plan{SupportStatus: "configured-unverified", Coverage: TrafficCoverage{ClientVerification: "not-observed"}}
			p.ApplyVerification(tt.v, tt.regRev, tt.apRev)
			if p.SupportStatus != tt.wantStatus {
				t.Fatalf("support_status = %q, want %q", p.SupportStatus, tt.wantStatus)
			}
			if p.Coverage.ClientVerification != tt.wantCover {
				t.Fatalf("client_verification = %q, want %q", p.Coverage.ClientVerification, tt.wantCover)
			}
			if (p.Verification != nil) != tt.wantSet {
				t.Fatalf("verification set = %v, want %v", p.Verification != nil, tt.wantSet)
			}
		})
	}
}

func withStatus(v Verification, status string) Verification {
	v.Status = status
	return v
}

func zeroRevs(v Verification, reg, ap bool) Verification {
	if reg {
		v.RegistrationRevision = 0
	}
	if ap {
		v.AccessPointRevision = 0
	}
	return v
}
