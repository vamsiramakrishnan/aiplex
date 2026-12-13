package apiserver

import (
	"encoding/json"
	"maps"
	"os"
	"testing"
)

// Branchyard compares the requests emitted by its scheduler against the same
// fixture in tools/sandbox_contract.json. Replay it through the HTTP handler
// without re-encoding requests as Go structs, which could hide a renamed field.
func TestSandboxSchedulerContract(t *testing.T) {
	data, err := os.ReadFile("../../tools/qualification/sandbox_contract.json")
	if err != nil {
		t.Fatal(err)
	}
	type fields = map[string]any
	var pair struct {
		Version       int
		Parent, Child fields
	}
	if err := json.Unmarshal(data, &pair); err != nil {
		t.Fatal(err)
	}
	if pair.Version != 1 || pair.Child["parent_id"] == nil || pair.Child["parent_generation"] == nil {
		t.Fatal("expected a v1 scheduler fixture with a pinned child")
	}

	s := newAuthzServer(t)
	// Leave room for a third lease in every dimension except storage.
	const policy = `{"providers":["container"],"max_concurrent":3,"max_cpu_millis":3000,"max_memory_mib":3072,"max_storage_mib":256,"max_lifetime_seconds":900}`
	s.sandboxCall(t, "PUT", "policy", callerAdmin, policy, 200)
	post := func(action string, request fields, want int) fields {
		t.Helper()
		body, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		response := s.do(t, "POST", sandboxPath+action, string(callerDeployer), string(body))
		if response.Code != want {
			t.Fatalf("%s %v returned %d, want %d", action, request["attempt_id"], response.Code, want)
		}
		if want != 200 {
			return nil
		}
		var lease fields
		if err := json.Unmarshal(response.Body.Bytes(), &lease); err != nil {
			t.Fatal(err)
		}
		for key, value := range request {
			if lease[key] != value {
				t.Fatalf("%s changed %s from %v to %v", action, key, value, lease[key])
			}
		}
		return lease
	}
	// The example grant issued by the Branchyard mock is well formed but
	// grants no capacity in this tenant. A missing parent must be refused.
	post("reserve", pair.Child, 403)
	parent := post("reserve", pair.Parent, 200)
	post("activate", fields{"id": parent["id"], "generation": parent["generation"], "runtime_id": "parent-runtime"}, 200)
	// Only the issuer can assign the parent identity and generation.
	child := pair.Child
	child["parent_id"], child["parent_generation"] = parent["id"], parent["generation"]
	missing := maps.Clone(child)
	delete(missing, "storage_mib")
	post("reserve", missing, 403)
	missing = maps.Clone(child)
	delete(missing, "parent_id")
	post("reserve", missing, 400)
	stale := maps.Clone(child)
	stale["parent_generation"] = parent["generation"].(float64) + 1
	post("reserve", stale, 403)
	post("reserve", child, 200)

	extra := maps.Clone(pair.Parent)
	extra["attempt_id"], extra["storage_mib"] = "extra", 1
	post("reserve", extra, 429)
}
