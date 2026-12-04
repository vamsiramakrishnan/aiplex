package aiplex_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/fleet"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func TestFleetClientRoutesAndRevisions(t *testing.T) {
	type seen struct{ method, path, ifMatch string }
	var calls []seen
	var lastBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, seen{r.Method, r.URL.Path, r.Header.Get("If-Match")})
		lastBody = nil
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&lastBody)
		}
		switch {
		case r.Method == http.MethodDelete:
			w.WriteHeader(204)
		case r.URL.Path == "/api/v1/fleet/rollouts/r1/status":
			json.NewEncoder(w).Encode(fleet.RolloutReport{RolloutID: "r1", Revision: 3, State: fleet.StateActive, Truncated: true})
		case r.URL.Path == "/api/v1/fleet/rollouts/r1/decisions":
			json.NewEncoder(w).Encode(fleet.DecisionResult{Revision: 4, Notices: []string{"n"}})
		case r.URL.Path == "/api/v1/fleet/receipts":
			json.NewEncoder(w).Encode(fleet.ReceiptResult{DeviceID: "dev-1", Kind: fleet.EvidenceFiles, Applied: true, Outcome: "converged", PresenceCode: "fpc_x"})
		case r.URL.Path == "/api/v1/fleet/devices/dev-1" && r.Method == http.MethodGet:
			json.NewEncoder(w).Encode(map[string]any{"device": map[string]any{"id": "dev-1", "revision": 2}, "rollout_id": "r1", "report": map[string]any{"device_id": "dev-1", "state": "pending"}})
		case r.URL.Path == "/api/v1/fleet/rings" || r.URL.Path == "/api/v1/fleet/rollouts" || r.URL.Path == "/api/v1/fleet/devices" && r.Method == http.MethodGet:
			json.NewEncoder(w).Encode([]map[string]any{{"id": "x", "revision": 3}})
		default:
			json.NewEncoder(w).Encode(map[string]any{"id": "x", "revision": 5})
		}
	}))
	defer server.Close()
	c := aiplex.NewClient(server.URL)
	ctx := context.Background()

	if l, err := c.ListFleetRings(ctx); err != nil || len(l) != 1 || l[0].Revision != 3 {
		t.Fatal(l, err)
	}
	if rec, err := c.PutFleetRing(ctx, fleet.Ring{ID: "canary"}, 3); err != nil || rec.Revision != 5 {
		t.Fatal(rec, err)
	}
	if lastBody["id"] != "canary" {
		t.Fatal(lastBody)
	}
	if _, err := c.GetFleetRing(ctx, "canary"); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteFleetRing(ctx, "canary", 0); err == nil {
		t.Fatal("ring delete without a revision accepted")
	}
	if err := c.DeleteFleetRing(ctx, "canary", 5); err != nil {
		t.Fatal(err)
	}
	if l, err := c.ListFleetRollouts(ctx); err != nil || len(l) != 1 {
		t.Fatal(l, err)
	}
	if _, err := c.PutFleetRollout(ctx, fleet.Rollout{ID: "r1"}, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetFleetRollout(ctx, "r1"); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteFleetRollout(ctx, "r1", 0); err == nil {
		t.Fatal("rollout delete without a revision accepted")
	}
	if err := c.DeleteFleetRollout(ctx, "r1", 6); err != nil {
		t.Fatal(err)
	}
	if st, err := c.FleetRolloutStatus(ctx, "r1"); err != nil || st.Revision != 3 || !st.Truncated {
		t.Fatal(st, err)
	}
	if _, err := c.DecideFleetRollout(ctx, "r1", 0, fleet.DecisionRequest{Action: fleet.ActionPause, Reason: "x"}); err == nil {
		t.Fatal("decision without a revision accepted")
	}
	if res, err := c.DecideFleetRollout(ctx, "r1", 3, fleet.DecisionRequest{Action: fleet.ActionPause, Reason: "x", OverrideGate: true}); err != nil || res.Revision != 4 {
		t.Fatal(res, err)
	}
	if lastBody["action"] != "pause" || lastBody["override_gate"] != true {
		t.Fatal(lastBody)
	}
	if l, err := c.ListFleetDevices(ctx); err != nil || len(l) != 1 {
		t.Fatal(l, err)
	}
	if d, err := c.GetFleetDevice(ctx, "dev-1"); err != nil || d.RolloutID != "r1" || d.Device.Revision != 2 || d.Report.State != fleet.StatePending {
		t.Fatal(d, err)
	}
	if _, err := c.EnrollFleetDevice(ctx, fleet.EnrollRequest{Agent: "a", Binding: "b", Ring: "canary", OS: "linux"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.UpdateFleetDevice(ctx, "dev-1", 0, fleet.DeviceUpdate{Ring: "a", OS: "linux"}); err == nil {
		t.Fatal("device update without a revision accepted")
	}
	if _, err := c.UpdateFleetDevice(ctx, "dev-1", 2, fleet.DeviceUpdate{Ring: "a", OS: "linux"}); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteFleetDevice(ctx, "dev-1", 2); err != nil {
		t.Fatal(err)
	}
	if res, err := c.SubmitFleetReceipt(ctx, fleet.Receipt{ReceiptID: "rcpt-12345678", Kind: fleet.EvidenceFiles}); err != nil || res.PresenceCode != "fpc_x" {
		t.Fatal(res, err)
	}
	if _, err := c.GetFleetRollout(ctx, "../x"); err == nil {
		t.Fatal("path aliasing accepted")
	}

	want := []seen{
		{"GET", "/api/v1/fleet/rings", ""}, {"PUT", "/api/v1/fleet/rings/canary", "3"}, {"GET", "/api/v1/fleet/rings/canary", ""}, {"DELETE", "/api/v1/fleet/rings/canary", "5"},
		{"GET", "/api/v1/fleet/rollouts", ""}, {"PUT", "/api/v1/fleet/rollouts/r1", "0"}, {"GET", "/api/v1/fleet/rollouts/r1", ""}, {"DELETE", "/api/v1/fleet/rollouts/r1", "6"},
		{"GET", "/api/v1/fleet/rollouts/r1/status", ""}, {"POST", "/api/v1/fleet/rollouts/r1/decisions", "3"},
		{"GET", "/api/v1/fleet/devices", ""}, {"GET", "/api/v1/fleet/devices/dev-1", ""}, {"POST", "/api/v1/fleet/devices", ""},
		{"PUT", "/api/v1/fleet/devices/dev-1", "2"}, {"DELETE", "/api/v1/fleet/devices/dev-1", "2"}, {"POST", "/api/v1/fleet/receipts", ""},
	}
	if len(calls) != len(want) {
		t.Fatalf("%v", calls)
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Fatalf("call %d = %v, want %v", i, calls[i], want[i])
		}
	}
}

func TestFleetClientErrorKeepsCodeAndDetails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(409)
		w.Write([]byte(`{"code":"FLEET_GATE_UNMET","message":"gate","details":{"gate":{"met":false,"rings":[{"ring":"canary"}]}},"request_id":"req-1"}`))
	}))
	defer server.Close()
	_, err := aiplex.NewClient(server.URL).DecideFleetRollout(context.Background(), "r1", 3, fleet.DecisionRequest{Action: fleet.ActionPromote, Reason: "x"})
	var apiErr *aiplex.Error
	if !errors.As(err, &apiErr) || apiErr.Code != "FLEET_GATE_UNMET" || apiErr.StatusCode != 409 || apiErr.Details["gate"] == nil {
		t.Fatalf("%#v", err)
	}
}
