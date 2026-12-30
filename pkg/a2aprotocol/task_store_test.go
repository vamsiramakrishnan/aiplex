package a2aprotocol

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// store220 writes and reads task records as version 2.2.0 does.
type store220 struct {
	resources.Store
	clock func() time.Time
}

func (s store220) bind(ctx context.Context, owner TaskOwner) error {
	now := s.clock()
	owner.Endpoint, owner.CreatedAt, owner.ExpiresAt = "", now, now.Add(24*time.Hour)
	spec, err := json.Marshal(owner)
	if err != nil {
		return err
	}
	_, err = s.Put(ctx, resources.Record{TenantID: owner.TenantID, Kind: KindTaskOwner, ID: owner.TaskID, Spec: spec}, 0)
	if err == nil {
		return s.deleteExpired(ctx, owner)
	}
	if !errors.Is(err, resources.ErrConflict) {
		return err
	}
	rec, err := s.Get(ctx, owner.TenantID, KindTaskOwner, owner.TaskID)
	if err != nil {
		return err
	}
	var stored TaskOwner
	if err := json.Unmarshal(rec.Spec, &stored); err != nil || !stored.ExpiresAt.After(stored.CreatedAt) {
		return ErrTaskInvalid
	}
	if !now.Before(stored.ExpiresAt) || stored.PrincipalID != owner.PrincipalID || stored.ActorID != owner.ActorID || stored.ConnectionID != owner.ConnectionID {
		return ErrTaskForbidden
	}
	return nil
}

func (s store220) deleteExpired(ctx context.Context, kept TaskOwner) error {
	records, err := s.List(ctx, kept.TenantID, KindTaskOwner)
	if err != nil {
		return err
	}
	for _, rec := range records {
		var stored TaskOwner
		if json.Unmarshal(rec.Spec, &stored) == nil && rec.ID != kept.TaskID && !s.clock().Before(stored.ExpiresAt) {
			if err := s.Delete(ctx, rec.TenantID, rec.Kind, rec.ID, rec.Revision); err != nil {
				return err
			}
		}
	}
	return nil
}

// noScan fails the test when a call reads more than the record of its own task.
type noScan struct {
	resources.Store
	t *testing.T
}

func (s noScan) List(ctx context.Context, tenant, kind string) ([]resources.Record, error) {
	s.t.Error("the records of all tasks were read for one call")
	return s.Store.List(ctx, tenant, kind)
}

// Whoever first sends to a task at an agent keeps it from all others: also through a second
// connection to the agent, on the replicas of 2.2.0 during an upgrade, and when operators
// move the connections to other addresses. After a way back to 2.2.0 months later, that holds
// for the tasks that this version has stored. Callers who use one ID at two agents do not
// meet, except where 2.2.0 stored the owner of one. The model keeps whose task each
// connection and each address has seen first.
func TestTaskKeepsItsFirstOwner(t *testing.T) {
	ctx := context.Background()
	callers, connections := []string{"alice", "bob", "carol"}, []string{"c1", "c2", "c3"}
	agents := []string{"https://agent.example", "https://second.example", "https://third.example"}
	for seed := range uint64(200) {
		rng := rand.New(rand.NewPCG(seed, 0))
		now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
		clock := func() time.Time { return now }
		records := resources.NewMemoryStore()
		store, old := NewResourceTaskStore(noScan{records, t}, WithTaskClock(clock)), store220{records, clock}
		endpoints := map[string]string{"c1": agents[0], "c2": agents[0], "c3": agents[1]}
		first := map[[2]string]string{} // connection or address and task to caller
		bound := map[[2]string]bool{}   // address and task, by a replica of this version
		moves := seed%2 == 1            // after the upgrade, instead of a way back
		for step := range 90 {
			upgrading, back := step < 30, step >= 60 && !moves
			if upgrading { // for less than a day
				now = now.Add(time.Duration(rng.IntN(45)) * time.Minute)
			} else {
				now = now.AddDate(0, 0, rng.IntN(30))
			}
			if step == 60 && back { // the first new task on 2.2.0 deletes what has expired for it
				if err := old.bind(ctx, TaskOwner{TaskID: "back", TenantID: "acme", PrincipalID: "alice", ConnectionID: "c1"}); err != nil {
					t.Fatal(err)
				}
			}
			connection, task := connections[rng.IntN(len(connections))], fmt.Sprintf("t%d", rng.IntN(12))
			if moves && !upgrading && rng.IntN(10) == 0 {
				endpoints[connection] = agents[rng.IntN(len(agents))]
			}
			as := func(caller string) TaskOwner {
				return TaskOwner{TaskID: task, TenantID: "acme", PrincipalID: caller, ConnectionID: connection, Endpoint: endpoints[connection]}
			}
			caller := callers[rng.IntN(len(callers))]
			atConnection, atAgent, anywhere := [2]string{connection, task}, [2]string{endpoints[connection], task}, [2]string{"", task}
			owns := func(caller string) bool {
				for _, place := range [][2]string{atConnection, atAgent, anywhere} {
					if first[place] != "" && first[place] != caller {
						return false
					}
				}
				return true
			}
			mine := owns(caller)
			if back || upgrading && rng.IntN(2) == 0 {
				_, missing := records.Get(ctx, "acme", KindTaskOwner, task)
				err := old.bind(ctx, as(caller))
				if err == nil && !mine && (upgrading || bound[atAgent]) {
					t.Fatalf("seed %d, step %d: 2.2.0 gave the task %s at %s to %s: %v", seed, step, task, connection, caller, first)
				}
				if err == nil {
					first[atConnection], first[atAgent] = caller, caller
				}
				if err == nil && missing != nil { // It stores no address.
					first[anywhere] = caller
				}
				continue
			}
			err := store.Bind(ctx, as(caller))
			if mine && err != nil || !mine && !errors.Is(err, ErrTaskForbidden) {
				t.Fatalf("seed %d, step %d: %s binds the task %s at %s: %v, first %v", seed, step, caller, task, connection, err, first)
			}
			if mine {
				first[atConnection], first[atAgent], bound[atAgent] = caller, caller, true
			}
			for _, reader := range callers {
				want := ErrTaskForbidden
				if owns(reader) {
					want = nil
				}
				if err := store.VerifyOwner(ctx, as(reader)); !errors.Is(err, want) {
					t.Fatalf("seed %d, step %d: %s reads the task %s at %s: %v, want %v, first %v", seed, step, reader, task, connection, err, want, first)
				}
			}
		}
		stored, err := records.List(ctx, "acme", KindTaskOwner)
		if err != nil {
			t.Fatal(err)
		}
		for _, rec := range stored { // names each way to a task once, however many calls came
			var task storedTask
			err, ways := json.Unmarshal(rec.Spec, &task), map[[2]string]bool{}
			for _, owner := range task.owners() {
				ways[[2]string{owner.ConnectionID, owner.Endpoint}] = true
			}
			if err != nil || len(ways) != len(task.owners()) {
				t.Fatalf("seed %d: the record of the task %s: %s %v", seed, rec.ID, rec.Spec, err)
			}
		}
	}
}

// interleaved lets another call run between the read and the write of a call.
type interleaved struct {
	resources.Store
	between func()
}

func (s *interleaved) Put(ctx context.Context, rec resources.Record, revision uint64) (resources.Record, error) {
	if between := s.between; between != nil {
		s.between = nil
		between()
	}
	return s.Store.Put(ctx, rec, revision)
}

// Of two callers who find a task without an owner, one gets it. At two agents both do.
func TestTaskOfTwoCallersAtTheSameTime(t *testing.T) {
	ctx := context.Background()
	at := func(caller, connection, endpoint string) TaskOwner {
		return TaskOwner{TaskID: "t1", TenantID: "acme", PrincipalID: caller, ConnectionID: connection, Endpoint: "https://" + endpoint}
	}
	bob := at("bob", "c1", "agent.example")
	for alice, want := range map[TaskOwner]error{
		at("alice", "c1", "agent.example"):  ErrTaskForbidden,
		at("alice", "c2", "agent.example"):  ErrTaskForbidden,
		at("alice", "c3", "second.example"): nil,
	} {
		for _, existing := range []bool{false, true} { // the record of the task ID, for a third agent
			records := &interleaved{Store: resources.NewMemoryStore()}
			store := NewResourceTaskStore(records)
			if existing {
				if err := store.Bind(ctx, at("carol", "c4", "third.example")); err != nil {
					t.Fatal(err)
				}
			}
			records.between = func() {
				if err := store.Bind(ctx, bob); err != nil {
					t.Fatal(err)
				}
			}
			if err := store.Bind(ctx, alice); !errors.Is(err, want) {
				t.Errorf("alice at %s, bob at c1 (existing record %v): %v, want %v", alice.ConnectionID, existing, err, want)
			}
			if err := store.VerifyOwner(ctx, bob); err != nil {
				t.Errorf("bob lost the task to alice at %s (existing record %v): %v", alice.ConnectionID, existing, err)
			}
		}
	}
}

// One ID can name a task of one caller and a context of another, and the tenants stay apart.
func TestContextOwnersAreApartFromTaskOwners(t *testing.T) {
	ctx := context.Background()
	records := resources.NewMemoryStore()
	tasks := NewResourceTaskStore(records)
	contexts := NewResourceTaskStore(records, WithContextOwners())
	as := func(tenant, caller string) TaskOwner {
		return TaskOwner{TaskID: "x", TenantID: tenant, PrincipalID: caller, ConnectionID: "c1", Endpoint: "https://agent.example"}
	}
	alice, bob := as("acme", "alice"), as("acme", "bob")
	if err := tasks.Bind(ctx, alice); err != nil {
		t.Fatalf("alice binds the task: %v", err)
	}
	if err := contexts.Bind(ctx, bob); err != nil {
		t.Fatalf("bob binds the context: %v", err)
	}
	if err := tasks.VerifyOwner(ctx, bob); !errors.Is(err, ErrTaskForbidden) {
		t.Errorf("bob reads the task of alice: %v, want %v", err, ErrTaskForbidden)
	}
	if err := contexts.VerifyOwner(ctx, alice); !errors.Is(err, ErrTaskForbidden) {
		t.Errorf("alice reads the context of bob: %v, want %v", err, ErrTaskForbidden)
	}
	for name, store := range map[string]*ResourceTaskStore{"task": tasks, "context": contexts} {
		if err := store.VerifyOwner(ctx, as("other", "alice")); !errors.Is(err, ErrTaskNotFound) {
			t.Errorf("another tenant reads the %s: %v, want %v", name, err, ErrTaskNotFound)
		}
	}
}
