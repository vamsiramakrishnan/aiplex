package api

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
)

// failingStatsStore fails every read the dashboard stream makes.
type failingStatsStore struct{ registry.Store }

func (failingStatsStore) ListInstances(context.Context, models.Plane) ([]models.Instance, error) {
	return nil, errors.New("store down")
}
func (failingStatsStore) ListAgents(context.Context) ([]models.Agent, error) {
	return nil, errors.New("store down")
}
func (failingStatsStore) CountDelegations(context.Context) (int64, error) {
	return 0, errors.New("store down")
}
func (failingStatsStore) CountPolicyDenialsSince(context.Context, time.Time) (int64, error) {
	return 0, errors.New("store down")
}

func TestSSEStatsUnknownWhenStoreFails(t *testing.T) {
	h := NewSSEHandler(failingStatsStore{registry.NewMemoryStore()})
	got := h.statsPayload(context.Background(), time.Now())
	for _, k := range []string{"total_instances", "running", "mcplex", "a2aplex", "llmplex", "skillsplex", "agents", "delegations", "denials"} {
		if got[k] != nil {
			t.Errorf("%s = %v after a failed read; want null (unknown), not a count", k, got[k])
		}
	}
	if got["timestamp"] == nil {
		t.Error("timestamp missing")
	}
}

func TestSSEStatsCountsWhenStoreWorks(t *testing.T) {
	h := NewSSEHandler(registry.NewMemoryStore())
	got := h.statsPayload(context.Background(), time.Now())
	for _, k := range []string{"total_instances", "running", "agents", "delegations", "denials"} {
		if got[k] != 0 && got[k] != int64(0) {
			t.Errorf("%s = %v on an empty store; want 0", k, got[k])
		}
	}
}
