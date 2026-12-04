package api

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/fleet"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// TestFleetSDKRoundTrip drives the real fleet routes with the Go SDK client,
// proving the SDK decodes the server's responses (JSON keys, status codes and
// list shapes).
func TestFleetSDKRoundTrip(t *testing.T) {
	f := newFleetFx(t)
	f.seedAccessPoint("ta", "eng")
	ctx := context.Background()
	client := func(who string) *aiplex.Client { return aiplex.NewClient(f.srv.URL, aiplex.WithToken(who)) }
	admin, op, device, dev := client("ta-admin"), client("ta-op"), client("ta-device1"), client("ta-dev1")

	gate := fleet.Gate{MinVerifiedPercent: 100, MinVerifiedDevices: 1}
	for _, id := range []string{"canary", "early"} {
		ring, err := admin.PutFleetRing(ctx, fleet.Ring{ID: id, DisplayName: id, Gate: gate}, 0)
		if err != nil || ring.Revision != 1 || ring.Spec.Gate != gate {
			t.Fatalf("put ring: %+v %v", ring, err)
		}
	}
	rings, err := op.ListFleetRings(ctx)
	if err != nil || len(rings) != 2 {
		t.Fatalf("list rings: %+v %v", rings, err)
	}

	rolloutSpec := fleet.Rollout{
		ID: "r1", AccessPoint: "eng",
		Bundles:          []fleet.Bundle{{OS: fleet.OSMacOS, Digest: fleetDigest("a"), PreviousDigest: fleetDigest("b")}},
		Rings:            []string{"canary", "early"},
		RequiredEvidence: []fleet.EvidenceKind{fleet.EvidenceFiles, fleet.EvidenceSignIn, fleet.EvidenceInference},
		Freshness:        fleet.Freshness{StaleAfterSeconds: 86400, OfflineAfterSeconds: 259200},
	}
	rollout, err := admin.PutFleetRollout(ctx, rolloutSpec, 0)
	if err != nil || rollout.Revision != 2 || rollout.Spec.Status == nil || rollout.Spec.Status.State != fleet.StateActive {
		t.Fatalf("put rollout: %+v %v", rollout, err)
	}

	enrolled, err := admin.EnrollFleetDevice(ctx, fleet.EnrollRequest{Agent: fleetAgent, Binding: fleetBindingID(1), Ring: "canary", OS: fleet.OSMacOS})
	if err != nil || enrolled.ID != fleet.DeviceID("ta", fleetDevicePrincipal("ta", 1)) || enrolled.Spec.PrincipalID != fleetDevicePrincipal("ta", 1) {
		t.Fatalf("enroll: %+v %v", enrolled, err)
	}
	id := enrolled.ID

	// A gate refusal carries the gate; an override goes through.
	_, err = admin.DecideFleetRollout(ctx, "r1", 2, fleet.DecisionRequest{Action: fleet.ActionPromote, Reason: "try"})
	var apiErr *aiplex.Error
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusConflict || apiErr.Code != "FLEET_GATE_UNMET" || apiErr.Details["gate"] == nil {
		t.Fatalf("gate refusal: %#v", err)
	}
	decision, err := admin.DecideFleetRollout(ctx, "r1", 2, fleet.DecisionRequest{Action: fleet.ActionPromote, Reason: "override", OverrideGate: true})
	if err != nil || decision.Revision != 3 || !decision.Decision.GateOverridden || decision.Rollout.Status.Stage != 1 {
		t.Fatalf("decision: %+v %v", decision, err)
	}

	// Device files receipt, with the empty-digest BUNDLE_INVALID form first.
	res, err := device.SubmitFleetReceipt(ctx, fleet.Receipt{ReceiptID: "files-bad1", Kind: fleet.EvidenceFiles, ObservedAt: f.clock(),
		Files: &fleet.FilesReport{Stage: fleet.StageVerify, Decisions: []fleet.FileDecision{}, Reason: fleet.ReasonBundleInvalid}})
	if err != nil || res.Outcome != fleet.OutcomeFailed {
		t.Fatalf("bundle invalid receipt: %+v %v", res, err)
	}
	f.advance(time.Second)
	res, err = device.SubmitFleetReceipt(ctx, fleet.Receipt{ReceiptID: "files-0001", Kind: fleet.EvidenceFiles, ObservedAt: f.clock(),
		Files: &fleet.FilesReport{Stage: fleet.StageVerify, Digest: fleetDigest("a"), Decisions: []fleet.FileDecision{{Path: fleetCfgPath, Action: fleet.FileCurrent}}}})
	if err != nil || res.DeviceID != id || res.Outcome != fleet.OutcomeConverged || res.PresenceCode == "" || res.PresenceExpiresAt == nil || !res.Applied {
		t.Fatalf("files receipt: %+v %v", res, err)
	}
	code := res.PresenceCode
	f.advance(time.Minute)

	// Developer sign-in with the presence code.
	signIn, err := dev.SubmitFleetReceipt(ctx, fleet.Receipt{ReceiptID: "sign-0001", Kind: fleet.EvidenceSignIn, ObservedAt: f.clock(), DeviceID: id, PresenceCode: code,
		SignIn: &fleet.SignInReport{NamedContextMatches: true, ActiveContextMatches: true, URLSource: fleet.URLSourceContext}})
	if err != nil || signIn.Outcome != fleet.OutcomeSignedIn || signIn.PresenceCode != "" {
		t.Fatalf("sign-in receipt: %+v %v", signIn, err)
	}
	f.ledgerRecord("ta", "led-1", "req-1", f.callers["ta-dev1"].identity.PrincipalID, "eng", usageledger.PlaneLLM, usageledger.SourceManaged, usageledger.StatusOK, nil)
	f.advance(time.Second)
	inf, err := dev.SubmitFleetReceipt(ctx, fleet.Receipt{ReceiptID: "inf-0001", Kind: fleet.EvidenceInference, ObservedAt: f.clock(), DeviceID: id, PresenceCode: code,
		Inference: &fleet.ExchangeReport{RequestID: "req-1", Harness: fleet.HarnessClaudeCode}})
	if err != nil || inf.Outcome != fleet.OutcomeVerified {
		t.Fatalf("inference receipt: %+v %v", inf, err)
	}

	// A receipt the server refuses decodes into a typed error.
	_, err = dev.SubmitFleetReceipt(ctx, fleet.Receipt{ReceiptID: "sign-0002", Kind: fleet.EvidenceSignIn, ObservedAt: f.clock(), DeviceID: id, PresenceCode: "fpc_" + fleetDigest("0")[:32],
		SignIn: &fleet.SignInReport{URLSource: fleet.URLSourceContext}})
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusForbidden || apiErr.Code != "FLEET_PRESENCE_REJECTED" {
		t.Fatalf("presence rejection: %#v", err)
	}

	report, err := op.FleetRolloutStatus(ctx, "r1")
	if err != nil || report.RolloutID != "r1" || report.Revision != 3 || report.Stage != 1 || len(report.Devices) != 1 || report.Rings[0].Counts.Verified != 1 || report.Devices[0].State != fleet.StateVerified {
		t.Fatalf("status: %+v %v", report, err)
	}
	detail, err := op.GetFleetDevice(ctx, id)
	if err != nil || detail.RolloutID != "r1" || detail.Device.Spec.Ring != "canary" || detail.Report.State != fleet.StateVerified || len(detail.Report.Evidence) == 0 {
		t.Fatalf("detail: %+v %v", detail, err)
	}
	devices, err := op.ListFleetDevices(ctx)
	if err != nil || len(devices) != 1 || devices[0].ID != id {
		t.Fatalf("devices: %+v %v", devices, err)
	}
	rollouts, err := op.ListFleetRollouts(ctx)
	if err != nil || len(rollouts) != 1 || rollouts[0].Spec.Status.Stage != 1 {
		t.Fatalf("rollouts: %+v %v", rollouts, err)
	}
	got, err := op.GetFleetRollout(ctx, "r1")
	if err != nil || got.Revision != 3 {
		t.Fatalf("get rollout: %+v %v", got, err)
	}

	// Update, then delete the device.
	upd, err := admin.UpdateFleetDevice(ctx, id, enrolled.Revision, fleet.DeviceUpdate{Ring: "early", OS: fleet.OSMacOS})
	if err != nil || upd.Spec.Ring != "early" {
		t.Fatalf("update: %+v %v", upd, err)
	}
	if err := admin.DeleteFleetDevice(ctx, id, upd.Revision); err != nil {
		t.Fatal(err)
	}
	// A viewer cannot read the fleet.
	if _, err := client("ta-viewer").ListFleetDevices(ctx); !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusForbidden {
		t.Fatalf("viewer: %#v", err)
	}
}
