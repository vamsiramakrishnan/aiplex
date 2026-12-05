package fleet

import (
	"strings"
	"time"
)

var t0 = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

func dg(c string) string { return strings.Repeat(c, 64) }

func testRollout() Rollout {
	return Rollout{
		ID: "r1", AccessPoint: "eng",
		Bundles:          []Bundle{{OS: OSMacOS, Digest: dg("a"), PreviousDigest: dg("b")}},
		Rings:            []string{"canary", "early", "broad"},
		RequiredEvidence: []EvidenceKind{EvidenceFiles, EvidenceSignIn, EvidenceInference},
		Freshness:        Freshness{StaleAfterSeconds: 3600, OfflineAfterSeconds: 7200},
	}
}

func goodGate() Gate { return Gate{MinVerifiedPercent: 100, MinVerifiedDevices: 1} }

func filesReceipt(id string, at time.Time, digest string, action string) Receipt {
	return Receipt{ReceiptID: id, Kind: EvidenceFiles, ObservedAt: at, Files: &FilesReport{
		Stage: StageVerify, Digest: digest,
		Decisions: []FileDecision{{Path: "/Library/Application Support/aiplex/config.json", Action: action}},
	}}
}
