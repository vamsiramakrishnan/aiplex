package aiplex_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func TestSimulateAccessPoint(t *testing.T) {
	data, err := os.ReadFile("../../schemas/control-plane/testdata/simulation.json")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/access-points/local/simulate" {
			t.Errorf("unexpected call %s %s", r.Method, r.URL.Path)
		}
		var input aiplex.SimulationRequest
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.Candidate == nil || input.Candidate.ID != "preview" {
			t.Errorf("missing candidate: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(data)
	}))
	defer server.Close()
	client := aiplex.NewClient(server.URL)
	req := aiplex.SimulationRequest{Model: "mock-gpt-ha", Candidate: &aiplex.AccessPolicy{ID: "preview"}}
	got, err := client.SimulateAccessPoint(t.Context(), "local", req)
	if err != nil || got.Outcome != "eligible" || len(got.Candidates) != 2 || got.Candidates[1].RuleID != "deny-secondary" || got.Candidates[1].Code != "ACCESS_POLICY_DENIED" {
		t.Fatalf("simulation: %+v, %v", got, err)
	}
	req.Model = "other"
	if got, err := client.SimulateAccessPoint(t.Context(), "local", req); err == nil || got != nil {
		t.Fatal("accepted a verdict for another model")
	}
	for _, bad := range []string{"", "a/b", ".."} {
		if _, err := client.SimulateAccessPoint(t.Context(), bad, req); err == nil {
			t.Fatal("accepted invalid ID")
		}
	}
}
