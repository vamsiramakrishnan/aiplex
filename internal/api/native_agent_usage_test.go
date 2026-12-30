package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// TestNativeAgentInnerUsageIsUnknown pins down what AIPlex records for a
// native (A2A) agent exchange. The upstream agent reports token usage and a
// cost inside its JSON-RPC result. AIPlex sees one HTTP exchange and must not
// turn the agent's inner usage into a known count or a cost: the record stays
// unknown, with no price or quota applied.
func TestNativeAgentInnerUsageIsUnknown(t *testing.T) {
	fx := newA2ATestFixture(t, func(w http.ResponseWriter, r *http.Request) {
		var env struct {
			ID any `json:"id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&env)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      env.ID,
			"result": map[string]any{
				"id":     "task-native-1",
				"status": map[string]any{"state": "completed"},
				"usage": map[string]any{
					"input_tokens":  999,
					"output_tokens": 5,
					"total_cost":    "5.00",
				},
			},
		})
	})

	aliceID := auth.CanonicalPrincipalID(apIssuer, "people", "alice")
	fx.putAgentConn("conn-native", cloudagents.ProviderA2A, fx.upstream.URL, &AgentConnectionACL{
		Owner:      sharing.Owner{PrincipalID: aliceID},
		Visibility: sharing.VisibilityTenant,
	})
	fx.putAP(AccessPoint{
		ID:          "ap-native",
		CallerKinds: []string{CallerUser},
		Subjects:    AccessPointSubjects{Principals: []string{aliceID}},
		Agents:      []AccessPointAgent{{Name: "native", ConnectionRef: "conn-native"}},
	})
	fx.asUser("alice", "", nil, nil, "a2a:agent:conn-native:*")

	rec := fx.do(http.MethodPost, "/ap/ap-native/a2a/native", `{"jsonrpc":"2.0","id":"req-n1","method":"tasks/send","params":{"id":"task-native-1","message":{"role":"user","parts":[{"text":"hi"}]}}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("tasks/send = %d (%s)", rec.Code, rec.Body.String())
	}

	fx.connected.Ledger.Flush()
	page, err := fx.ledger.List(context.Background(), "tenant-a", usageledger.Query{Filter: usageledger.Filter{Plane: usageledger.PlaneA2A}})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Records) != 1 {
		t.Fatalf("a2aplex records = %d, want 1", len(page.Records))
	}
	got := page.Records[0]
	if got.Usage.Known() {
		t.Fatalf("native agent inner usage recorded as known: %+v", got.Usage)
	}
	// A nil Usage is the unknown state; when present, no counter may carry
	// the inner agent's value.
	if u := got.Usage; u != nil {
		for name, v := range map[string]*int64{
			"input":       u.InputTokens,
			"output":      u.OutputTokens,
			"total":       u.TotalTokens,
			"cache_read":  u.CacheReadTokens,
			"cache_write": u.CacheWriteTokens,
			"reasoning":   u.ReasoningTokens,
		} {
			if v != nil && *v == 999 {
				t.Fatalf("%s token counter took the inner agent's value 999", name)
			}
		}
	}
	if got.Cost.Basis != usageledger.BasisUnknown {
		t.Fatalf("cost basis = %q, want %q", got.Cost.Basis, usageledger.BasisUnknown)
	}
}
