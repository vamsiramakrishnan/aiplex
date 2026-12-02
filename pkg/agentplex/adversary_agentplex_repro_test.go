package agentplex

import (
	"context"
	"fmt"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
)

// Repro 1: checkSubagentCycles returns nil (allowed!) when traversal depth > 32,
// failing OPEN on a 35-agent cycle (ag-0 -> ag-34 -> ... -> ag-0).
func TestAdversary_CheckSubagentCycles_FailsOpenPastDepth32(t *testing.T) {
	ctx := context.Background()
	svc := NewService(resources.NewMemoryStore())
	alice := sharing.Caller{TenantID: "t1", PrincipalID: "p-alice", CallerKind: sharing.CallerUser, IsWorkforce: true}

	const chainLen = 35
	for i := 0; i < chainLen; i++ {
		id := fmt.Sprintf("ag-%02d", i)
		var refs []string
		if i > 0 {
			refs = []string{fmt.Sprintf("ag-%02d", i-1)}
		}
		if _, _, err := svc.Create(ctx, alice, CreateInput{
			ID: id,
			Spec: AgentSpec{
				Name:         id,
				Model:        "gpt-4o",
				SubagentRefs: refs,
			},
		}); err != nil {
			t.Fatalf("Create %s: %v", id, err)
		}
	}

	// Close the 35-node cycle: ag-00 -> ag-34 -> ag-33 -> ... -> ag-00
	_, _, err := svc.PublishVersion(ctx, alice, "ag-00", PublishVersionInput{
		Version: "v2",
		Spec: AgentSpec{
			Name:         "ag-00",
			Model:        "gpt-4o",
			SubagentRefs: []string{"ag-34"},
		},
	})
	if err == nil {
		t.Fatalf("EXPECTED ErrCycle when closing 35-agent SubagentRefs cycle; OBSERVED PublishVersion succeeded with nil error")
	}
}
