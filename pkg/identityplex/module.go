package identityplex

import (
	"context"
	"fmt"
	"sync"

	"github.com/vamsiramakrishnan/aiplex/pkg/modules"
)

// Module implements modules.Module for IdentityPlex.
type Module struct {
	mu      sync.Mutex
	running bool
	ready   func(context.Context) error
}

// NewModule constructs an IdentityPlex module adapter with an optional readiness probe.
func NewModule(ready ...func(context.Context) error) *Module {
	var fn func(context.Context) error
	if len(ready) > 0 {
		fn = ready[0]
	}
	return &Module{ready: fn}
}

// Descriptor returns the module contract descriptor for IdentityPlex.
func (*Module) Descriptor() modules.Descriptor {
	return modules.Descriptor{
		Name:            "identity",
		Version:         "1.0.0",
		ContractVersion: modules.ContractVersion,
		Capabilities: []string{
			"identity.resolve",
			"identity.federation.user",
			"identity.federation.agent",
			"identity.membership.directory",
			"identity.oauth.delegated",
			"identity.login.discovery",
			"identity.governance",
		},
		APIPrefixes: []string{"/api/v1/identity", "/api/v1/iam/native"},
		Navigation:  []modules.Navigation{{Path: "/identity", Title: "IdentityPlex"}},
		Commands: []modules.Command{{
			Name:        "identity",
			Description: "Manage identity providers, groups and delegated OAuth sessions",
		}},
	}
}

// Start marks the module running after verifying context and any configured readiness check.
func (m *Module) Start(ctx context.Context) error {
	if m == nil {
		return fmt.Errorf("identity module is nil")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ready != nil {
		if err := m.ready(ctx); err != nil {
			return err
		}
	}
	m.running = true
	return nil
}

// Ready reports whether the IdentityPlex module is running and healthy.
func (m *Module) Ready(ctx context.Context) error {
	if m == nil {
		return fmt.Errorf("identity module is nil")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	running := m.running
	probe := m.ready
	m.mu.Unlock()
	if !running {
		return fmt.Errorf("identity module is not running")
	}
	if probe != nil {
		return probe(ctx)
	}
	return nil
}

// Stop stops the module and respects context cancellation.
func (m *Module) Stop(ctx context.Context) error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	m.running = false
	m.mu.Unlock()
	return ctx.Err()
}
