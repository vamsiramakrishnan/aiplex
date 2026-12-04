package deploy_test

import (
	"context"
	"errors"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/deploy"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
)

func TestApplyFailureReturnsFailedDeploymentErrorWithStoredID(t *testing.T) {
	store := lifecycleFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	engine := deploy.NewEngineWithK8s(store, canceledApplyK8s{cancel}, "test.local", "gateway")
	_, err := engine.Deploy(ctx, models.PlaneMCPlex, "cohesion", nil, "owner", "")
	var failed *deploy.FailedDeploymentError
	if !errors.As(err, &failed) || !errors.Is(err, context.Canceled) {
		t.Fatalf("want typed error wrapping the cause, got %T %v", err, err)
	}
	stored, getErr := store.GetInstance(context.Background(), failed.InstanceID)
	if getErr != nil || stored.Status != models.StatusFailed {
		t.Fatalf("returned ID is not a stored failed instance: %+v %v", stored, getErr)
	}
}

func TestFailureStateNotPersistedReturnsNoInstanceID(t *testing.T) {
	store := lifecycleFixture(t)
	store.failRunning, store.failFailed = true, true
	engine := deploy.NewEngineWithK8s(store, &routeCountingK8s{}, "test.local", "gateway")
	_, err := engine.Deploy(context.Background(), models.PlaneMCPlex, "cohesion", nil, "owner", "")
	var failed *deploy.FailedDeploymentError
	if err == nil || errors.As(err, &failed) {
		t.Fatalf("must not claim a failed instance when the failure was not stored: %v", err)
	}
}

func TestPrePersistFailureIsNotFailedDeploymentError(t *testing.T) {
	store := lifecycleFixture(t)
	engine := deploy.NewEngineWithK8s(store, &routeCountingK8s{}, "test.local", "gateway")
	_, err := engine.Deploy(context.Background(), models.PlaneMCPlex, "missing-template", nil, "owner", "")
	var failed *deploy.FailedDeploymentError
	if err == nil || errors.As(err, &failed) {
		t.Fatalf("want plain error before persistence, got %T %v", err, err)
	}
}
