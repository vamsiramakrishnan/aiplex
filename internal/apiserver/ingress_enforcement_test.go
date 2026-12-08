package apiserver

import (
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func TestIdentityConstructorRequiresIAPVerifierAndAudience(t *testing.T) {
	for _, cfg := range []*config.Config{
		{IAPRequired: true},
		{IAPRequired: true, IAPEnabled: true},
		{IAPRequired: true, DevelopmentMode: true},
		{IAPRequired: true, IAPEnabled: true, IAPAudience: "/projects/123/global/backendServices/456", DevelopmentMode: true},
	} {
		if _, err := identityValidator(registry.NewMemoryStore(), cfg); err == nil {
			t.Fatal("inconsistent required-edge configuration reached startup")
		}
	}
	v, err := identityValidator(registry.NewMemoryStore(), &config.Config{IAPRequired: true, IAPEnabled: true, IAPAudience: "/projects/123/global/backendServices/456"})
	if err != nil || !v.RequiresIAPAssertion() {
		t.Fatalf("mandatory edge not wired: %v", err)
	}
	optional, err := identityValidator(registry.NewMemoryStore(), &config.Config{IAPEnabled: true, IAPAudience: "/projects/123/global/backendServices/456"})
	if err != nil || optional.RequiresIAPAssertion() {
		t.Fatalf("optional edge compatibility changed: %v", err)
	}
}

func TestConnectedConstructorWiresMandatoryAccessPoint(t *testing.T) {
	for _, required := range []bool{false, true} {
		h, _, err := connectedHandlers(connectedDeps{
			Store:  resources.NewMemoryStore(),
			Config: &config.Config{RequireAccessPoint: required},
		})
		if err != nil || h.RequireAccessPoint != required {
			t.Fatalf("mandatory access-point flag not wired: %v", err)
		}
	}
}
