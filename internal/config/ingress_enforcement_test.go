package config

import (
	"context"
	"strings"
	"testing"
)

func TestIngressEnforcementDefaultsAndConfiguration(t *testing.T) {
	t.Setenv("AIPLEX_DEV_MODE", "false")
	for _, key := range []string{"AIPLEX_IAP_ENABLED", "AIPLEX_IAP_REQUIRED", "AIPLEX_REQUIRE_ACCESS_POINT", "AIPLEX_REQUIRE_REGISTERED_TENANT"} {
		t.Setenv(key, "false")
	}
	t.Setenv("AIPLEX_IAP_AUDIENCE", "")
	t.Setenv("AIPLEX_IAP_ACCESS_LEVELS", "")
	cfg, err := Load(context.Background())
	if err != nil || cfg.IAPRequired || cfg.RequireAccessPoint || cfg.RequireRegisteredTenant {
		t.Fatalf("default enforcement changed: %+v %v", cfg, err)
	}
	t.Setenv("AIPLEX_IAP_REQUIRED", "true")
	if _, err := Load(context.Background()); err == nil || !strings.Contains(err.Error(), "AIPLEX_IAP_ENABLED") {
		t.Fatalf("required IAP accepted without verifier: %v", err)
	}
	t.Setenv("AIPLEX_IAP_ENABLED", "true")
	if _, err := Load(context.Background()); err == nil || !strings.Contains(err.Error(), "AIPLEX_IAP_AUDIENCE") {
		t.Fatalf("required IAP accepted without audience: %v", err)
	}
	t.Setenv("AIPLEX_IAP_AUDIENCE", "/projects/123/global/backendServices/456")
	t.Setenv("AIPLEX_REQUIRE_ACCESS_POINT", "true")
	t.Setenv("AIPLEX_REQUIRE_REGISTERED_TENANT", "true")
	t.Setenv("AIPLEX_IAP_ACCESS_LEVELS", "accessPolicies/123/accessLevels/corp")
	cfg, err = Load(context.Background())
	if err != nil || !cfg.IAPRequired || !cfg.RequireAccessPoint || !cfg.RequireRegisteredTenant || len(cfg.IAPAccessLevels) != 1 {
		t.Fatalf("explicit enforcement not loaded: %+v %v", cfg, err)
	}
	t.Setenv("AIPLEX_DEV_MODE", "true")
	if _, err := Load(context.Background()); err == nil || !strings.Contains(err.Error(), "production authentication") {
		t.Fatalf("valid required-IAP configuration accepted development authorization: %v", err)
	}
}

func TestIngressEnforcementRejectsAmbiguousPins(t *testing.T) {
	for _, cfg := range []Config{
		{IAPEnabled: true, IAPAudience: " /projects/123/global/backendServices/456"},
		{IAPEnabled: true, IAPAudience: "/projects/123/global/backendServices/456\n"},
		{IAPEnabled: true, IAPAudience: "/projects/123/global/backend Services/456"},
		{IAPEnabled: true, IAPAudience: "backend", IAPAccessLevels: []string{""}},
		{IAPEnabled: true, IAPAudience: "backend", IAPAccessLevels: []string{" corp"}},
		{IAPEnabled: true, IAPAudience: "backend", IAPAccessLevels: []string{"accessPolicies/123/accessLevels/corp level"}},
	} {
		if err := cfg.ValidateIngressEnforcement(); err == nil {
			t.Fatal("ambiguous edge configuration accepted")
		}
	}
}
