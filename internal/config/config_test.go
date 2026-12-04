package config

import (
	"context"
	"os"
	"slices"
	"testing"
)

func TestDevelopmentRequiresLoopbackBind(t *testing.T) {
	t.Setenv("AIPLEX_DEV_MODE", "true")
	for _, host := range []string{"0.0.0.0", "example.com", "::", ""} {
		t.Setenv("HOST", host)
		if _, e := Load(context.Background()); e == nil {
			t.Fatalf("accepted insecure bind %q", host)
		}
	}
	for _, host := range []string{"127.0.0.1", "::1", "localhost"} {
		t.Setenv("HOST", host)
		if _, e := Load(context.Background()); e != nil {
			t.Fatal(e)
		}
	}
}

func TestDevelopmentDefaultsToLoopbackOnlyWhenHostUnset(t *testing.T) {
	t.Setenv("HOST", "")
	os.Unsetenv("HOST")
	t.Setenv("AIPLEX_DEV_MODE", "true")
	cfg, err := Load(context.Background())
	if err != nil || cfg.Host != "127.0.0.1" {
		t.Fatalf("development default bind: %+v %v", cfg, err)
	}
	t.Setenv("AIPLEX_DEV_MODE", "false")
	if cfg, err = Load(context.Background()); err != nil || cfg.Host != "0.0.0.0" {
		t.Fatalf("production default bind changed: %+v %v", cfg, err)
	}
}

func TestConfigDefaultsAndOverrides(t *testing.T) {
	cfg, err := Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxControlBodyBytes != 1<<20 || cfg.MaxModelBodyBytes != 8<<20 || cfg.MaxOTLPBodyBytes != 8<<20 || cfg.MaxAgentBodyBytes != 8<<20 {
		t.Fatalf("unexpected default body limits: %+v", cfg)
	}
	if cfg.CallerRateLimitRPM != 200 || cfg.EffectiveCallerRateLimitRPM() != 200 {
		t.Fatalf("unexpected production rate limit default: %d (%d)", cfg.CallerRateLimitRPM, cfg.EffectiveCallerRateLimitRPM())
	}
	if cfg.ReadHeaderTimeout.Seconds() != 10 || cfg.IdleTimeout.Seconds() != 90 || cfg.MaxHeaderBytes != 64<<10 {
		t.Fatalf("unexpected HTTP server defaults: %+v", cfg)
	}
	if cfg.UsageRetention.Hours() != 90*24 {
		t.Fatalf("unexpected retention default: %v", cfg.UsageRetention)
	}
	if cfg.MCPRegistryURL != "" || cfg.CatalogSeedDisabled || cfg.CatalogSeedFile != "" {
		t.Fatalf("unexpected catalog defaults: %+v", cfg)
	}

	// Dev mode defaults CallerRateLimitRPM to 1200 and allows <= 0 to disable.
	t.Setenv("AIPLEX_DEV_MODE", "true")
	t.Setenv("HOST", "127.0.0.1")
	devCfg, err := Load(context.Background())
	if err != nil || devCfg.EffectiveCallerRateLimitRPM() != 1200 {
		t.Fatalf("unexpected dev rate limit: %+v %v", devCfg, err)
	}
	t.Setenv("AIPLEX_CALLER_RATE_LIMIT_RPM", "0")
	devDisabled, err := Load(context.Background())
	if err != nil || devDisabled.EffectiveCallerRateLimitRPM() != 0 {
		t.Fatalf("expected dev rate limit disabled on 0: %+v %v", devDisabled, err)
	}

	// Production rejects <= 0 CallerRateLimitRPM and > 64 MiB OTLP max body.
	t.Setenv("AIPLEX_DEV_MODE", "false")
	t.Setenv("HOST", "0.0.0.0")
	if _, err := Load(context.Background()); err == nil {
		t.Fatal("expected production to reject AIPLEX_CALLER_RATE_LIMIT_RPM=0")
	}
	t.Setenv("AIPLEX_CALLER_RATE_LIMIT_RPM", "500")
	t.Setenv("AIPLEX_OTLP_MAX_BODY_BYTES", "33554432") // 32 MiB
	t.Setenv("AIPLEX_USAGE_RETENTION", "720h")
	t.Setenv("AIPLEX_MCP_REGISTRY_URL", "https://mcp-registry.corp.example")
	t.Setenv("AIPLEX_DISABLE_DEFAULT_CATALOG_SEED", "true")
	t.Setenv("AIPLEX_CATALOG_SEED_FILE", "/etc/aiplex/catalog.json")
	prodCustom, err := Load(context.Background())
	if err != nil {
		t.Fatalf("expected custom production config to load: %v", err)
	}
	if prodCustom.EffectiveCallerRateLimitRPM() != 500 || prodCustom.EffectiveMaxOTLPBodyBytes() != 32<<20 || prodCustom.EffectiveUsageRetention().Hours() != 720 || prodCustom.MCPRegistryURL != "https://mcp-registry.corp.example" || !prodCustom.CatalogSeedDisabled || prodCustom.CatalogSeedFile != "/etc/aiplex/catalog.json" {
		t.Fatalf("unexpected custom config values: %+v", prodCustom)
	}

	t.Setenv("AIPLEX_OTLP_MAX_BODY_BYTES", "134217728") // 128 MiB > 64 MiB
	if _, err := Load(context.Background()); err == nil {
		t.Fatal("expected > 64 MiB AIPLEX_OTLP_MAX_BODY_BYTES to fail")
	}
}

func TestDefaultAndExplicitInspectionModules(t *testing.T) {
	t.Setenv("AIPLEX_MODULES", "")
	if err := os.Unsetenv("AIPLEX_MODULES"); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(context.Background())
	if err != nil || !slices.Contains(cfg.EnabledModules, "inspectionplex") {
		t.Fatalf("default modules %+v: %v", cfg, err)
	}
	t.Setenv("AIPLEX_MODULES", "llmplex")
	cfg, err = Load(context.Background())
	if err != nil || !slices.Equal(cfg.EnabledModules, []string{"llmplex"}) {
		t.Fatalf("explicit modules %+v: %v", cfg, err)
	}
}
