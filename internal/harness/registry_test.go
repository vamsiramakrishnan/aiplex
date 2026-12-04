package harness

import (
	"slices"
	"testing"
)

func TestWriterRegistryOwnsDiscoveryAndPlanning(t *testing.T) {
	want := []string{"claude-code", "codex", "gemini-cli", "antigravity", "branchyard"}
	if got := WritableTargets(); !slices.Equal(got, want) {
		t.Fatalf("writable targets: %v", got)
	}
	// Discovery is a snapshot: changing it cannot replace a trusted planner.
	ids := WritableTargets()
	ids[0] = "remote-planner"
	if _, ok := FindTarget(ids[0]); ok {
		t.Fatal("discovery mutated the trusted target registry")
	}
	for _, id := range want {
		target, ok := FindTarget(id)
		if !ok || target.ID != id || target.plan == nil {
			t.Fatalf("target has no trusted planner: %+v", target)
		}
		if _, err := target.Plan(nil, Options{}); err == nil {
			t.Fatalf("%s planned without access point configuration", id)
		}
		apiClient := "generic"
		if id == "codex" || id == "claude-code" {
			apiClient = id
		}
		if target.ConnectClient != apiClient {
			t.Fatalf("%s discovery uses %q, want %q", id, target.ConnectClient, apiClient)
		}
	}
	// A print-only ClientPlex profile is not implicitly a filesystem writer.
	if _, ok := FindTarget("antigravity-acp"); ok {
		t.Fatal("print-only profile unexpectedly writes workstation files")
	}
	if _, err := (Target{}).Plan(connectFixture(), Options{Home: t.TempDir()}); err == nil {
		t.Fatal("target without a trusted planner accepted")
	}
}
