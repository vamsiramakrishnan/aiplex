package routing

import (
	"encoding/json"
	"reflect"
	"testing"
)

// Persisting a routing block must preserve the policy that the caller chose.
// In particular, an empty outcome list disables those actions, while an
// omitted list selects the defaults.
func FuzzRoutingPolicyRoundTrip(f *testing.F) {
	for _, seed := range []string{
		`{}`,
		`{"retry":{},"fallback":{}}`,
		`{"retry":{"on":[]},"fallback":{"on":[]}}`,
		`{"retry":{"on":["connect_error"]},"fallback":{"on":[],"on_rate_limited":"fail"}}`,
		`{"strategy":"weighted","fallback":{"disabled":true},"breaker":{"open_ms":20}}`,
		`{"strategy":"lowest_cost","lowest_cost":{"require_price":true},"affinity":{}}`,
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		var policy, restored Routing
		if len(raw) > 4096 || json.Unmarshal([]byte(raw), &policy) != nil || policy.Validate(2) != nil {
			return
		}
		wire, err := json.Marshal(policy)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(wire, &restored); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(policy.Effective(), restored.Effective()) {
			t.Fatalf("effective policy changed after save: %s -> %s", raw, wire)
		}
	})
}
