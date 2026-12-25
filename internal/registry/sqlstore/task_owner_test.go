package sqlstore

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/a2aprotocol"
)

// Callers on two replicas who start tasks with the same ID at the same moment, each over a
// connection of their own: the task at each agent gets one owner, and a caller at one agent
// does not disturb another agent's.
func TestTaskOwnersOnTwoReplicas(t *testing.T) {
	const agents, callersPerAgent = 4, 2
	onBothDatabases(t, func(t *testing.T, a, b *Store) {
		replicas := []*a2aprotocol.ResourceTaskStore{a2aprotocol.NewResourceTaskStore(a.ModuleResources()), a2aprotocol.NewResourceTaskStore(b.ModuleResources())}
		for i := range 10 {
			var owners [agents]atomic.Int32
			var calls sync.WaitGroup
			for agent := range agents {
				for caller := range callersPerAgent {
					calls.Go(func() {
						err := replicas[caller].Bind(t.Context(), a2aprotocol.TaskOwner{
							TaskID: fmt.Sprint("task-", i), TenantID: "acme", PrincipalID: fmt.Sprint("caller-", caller),
							ConnectionID: fmt.Sprint("agent-", agent, "-of-", caller), Endpoint: fmt.Sprint("https://agent-", agent),
						})
						if err == nil {
							owners[agent].Add(1)
						} else if !errors.Is(err, a2aprotocol.ErrTaskForbidden) {
							t.Error(err)
						}
					})
				}
			}
			calls.Wait()
			for agent := range owners {
				if n := owners[agent].Load(); n != 1 {
					t.Errorf("the task %d at agent %d has %d owners", i, agent, n)
				}
			}
		}
	})
}
