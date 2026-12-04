package modules

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

type readinessProbeModule struct {
	name         string
	dependencies []Dependency
	slow         atomic.Bool
	failed       atomic.Bool
}

func (m *readinessProbeModule) Descriptor() Descriptor {
	return Descriptor{Name: m.name, Version: "1.0.0", ContractVersion: ContractVersion, Dependencies: m.dependencies}
}
func (*readinessProbeModule) Start(context.Context) error { return nil }
func (*readinessProbeModule) Stop(context.Context) error  { return nil }
func (m *readinessProbeModule) Ready(ctx context.Context) error {
	if m.slow.Load() {
		<-ctx.Done()
		return ctx.Err()
	}
	if m.failed.Load() {
		return errors.New("unavailable")
	}
	return nil
}

func TestReadinessSlowModuleDoesNotDisableIndependentHealthyModule(t *testing.T) {
	slow := &readinessProbeModule{name: "a-slow"}
	healthy := &readinessProbeModule{name: "b-healthy"}
	registry := NewRegistry()
	for _, module := range []Module{slow, healthy} {
		if err := registry.Register(module); err != nil {
			t.Fatal(err)
		}
	}
	runtime := NewRuntime(registry)
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Stop(context.Background()) })
	slow.slow.Store(true)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	readiness := runtime.Readiness(ctx)
	if readiness[slow.name] {
		t.Fatal("unresponsive module reported ready")
	}
	if !readiness[healthy.name] {
		t.Fatalf("one module's deadline disabled its healthy peer: %+v", readiness)
	}
}

func TestReadinessRequiredDependenciesPropagateWithoutDisablingOptionalConsumers(t *testing.T) {
	upstream := &readinessProbeModule{name: "upstream"}
	consumer := &readinessProbeModule{name: "consumer", dependencies: []Dependency{{Name: upstream.name, ContractVersion: ContractVersion}}}
	transitive := &readinessProbeModule{name: "transitive", dependencies: []Dependency{{Name: consumer.name, ContractVersion: ContractVersion}}}
	optional := &readinessProbeModule{name: "optional", dependencies: []Dependency{
		{Name: upstream.name, ContractVersion: ContractVersion, Optional: true},
		{Name: "not-installed", ContractVersion: ContractVersion, Optional: true},
	}}
	independent := &readinessProbeModule{name: "independent"}
	registry := NewRegistry()
	for _, module := range []Module{upstream, consumer, transitive, optional, independent} {
		if err := registry.Register(module); err != nil {
			t.Fatal(err)
		}
	}
	runtime := NewRuntime(registry)
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Stop(context.Background()) })
	upstream.failed.Store(true)
	got := runtime.Readiness(context.Background())
	for name, want := range map[string]bool{upstream.name: false, consumer.name: false, transitive.name: false, optional.name: true, independent.name: true} {
		if got[name] != want {
			t.Errorf("%s readiness=%v, want %v (all: %v)", name, got[name], want, got)
		}
	}
	upstream.failed.Store(false)
	for name, ready := range runtime.Readiness(context.Background()) {
		if !ready {
			t.Errorf("recovered module %s remains unavailable", name)
		}
	}
}
