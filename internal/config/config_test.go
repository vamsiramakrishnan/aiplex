package config

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"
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

func TestRateLimitLoadShedAndRecoveryConfigValidation(t *testing.T) {
	var nilCfg *Config
	if nilCfg.EffectiveAdminRateLimitRPM() != DefaultProdAdminRateLimitRPM {
		t.Fatalf("nil EffectiveAdminRateLimitRPM = %d", nilCfg.EffectiveAdminRateLimitRPM())
	}
	if nilCfg.EffectiveRateLimitBackend() != "memory" {
		t.Fatalf("nil EffectiveRateLimitBackend = %q", nilCfg.EffectiveRateLimitBackend())
	}
	if nilCfg.EffectiveBreakerBackend() != "memory" {
		t.Fatalf("nil EffectiveBreakerBackend = %q", nilCfg.EffectiveBreakerBackend())
	}
	if nilCfg.EffectiveAdminMaxInFlight() != DefaultAdminMaxInFlight {
		t.Fatalf("nil EffectiveAdminMaxInFlight = %d", nilCfg.EffectiveAdminMaxInFlight())
	}
	if nilCfg.EffectiveAdminMaxQueued() != DefaultAdminMaxQueued {
		t.Fatalf("nil EffectiveAdminMaxQueued = %d", nilCfg.EffectiveAdminMaxQueued())
	}

	// Default production values and getters.
	cfg, err := Load(context.Background())
	if err != nil {
		t.Fatalf("default Load: %v", err)
	}
	if cfg.EffectiveAdminRateLimitRPM() != DefaultProdAdminRateLimitRPM {
		t.Fatalf("default EffectiveAdminRateLimitRPM = %d", cfg.EffectiveAdminRateLimitRPM())
	}
	if cfg.EffectiveRateLimitBackend() != "memory" {
		t.Fatalf("default EffectiveRateLimitBackend = %q", cfg.EffectiveRateLimitBackend())
	}
	if cfg.EffectiveBreakerBackend() != "memory" {
		t.Fatalf("default EffectiveBreakerBackend = %q", cfg.EffectiveBreakerBackend())
	}
	if cfg.EffectiveAdminMaxInFlight() != DefaultAdminMaxInFlight || cfg.EffectiveAdminMaxQueued() != DefaultAdminMaxQueued {
		t.Fatalf("default admin concurrency = %d/%d", cfg.EffectiveAdminMaxInFlight(), cfg.EffectiveAdminMaxQueued())
	}

	// Dev mode disables admin rate limit when caller rate limit is 0.
	t.Run("dev-disabled-admin-rate-limit", func(t *testing.T) {
		t.Setenv("AIPLEX_DEV_MODE", "true")
		t.Setenv("HOST", "127.0.0.1")
		t.Setenv("AIPLEX_CALLER_RATE_LIMIT_RPM", "0")
		c, err := Load(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if c.EffectiveAdminRateLimitRPM() != 0 {
			t.Fatalf("expected 0 when caller rate limit disabled, got %d", c.EffectiveAdminRateLimitRPM())
		}
	})

	// Explicit overrides for backend, admin rate limit, admin concurrency, cache TTL, and recovery timers.
	t.Run("explicit-overrides", func(t *testing.T) {
		t.Setenv("AIPLEX_ADMIN_RATE_LIMIT_RPM", "1500")
		t.Setenv("AIPLEX_RATE_LIMIT_BACKEND", "STORE")
		t.Setenv("AIPLEX_BREAKER_BACKEND", "STORE")
		t.Setenv("AIPLEX_ADMIN_MAX_IN_FLIGHT", "128")
		t.Setenv("AIPLEX_ADMIN_MAX_QUEUED", "48")
		t.Setenv("AIPLEX_OAUTH_SESSION_CACHE_TTL", "45s")
		t.Setenv("AIPLEX_QUOTA_CLIENT_DISCONNECT_SETTLE_AFTER", "15m")
		t.Setenv("AIPLEX_QUOTA_UNKNOWN_AUTO_EXPIRE_AFTER", "24h")
		c, err := Load(context.Background())
		if err != nil {
			t.Fatalf("explicit overrides Load: %v", err)
		}
		if c.EffectiveAdminRateLimitRPM() != 1500 || c.EffectiveRateLimitBackend() != "store" ||
			c.EffectiveAdminMaxInFlight() != 128 || c.EffectiveAdminMaxQueued() != 48 {
			t.Fatalf("unexpected overrides: %+v", c)
		}
		if c.EffectiveBreakerBackend() != "store" {
			t.Fatalf("EffectiveBreakerBackend = %q, want store", c.EffectiveBreakerBackend())
		}
		neg := &Config{AdminMaxInFlight: -1}
		if neg.EffectiveAdminMaxInFlight() != 0 {
			t.Fatalf("negative AdminMaxInFlight should clamp to 0, got %d", neg.EffectiveAdminMaxInFlight())
		}
	})

	invalidCases := []struct {
		name string
		env  map[string]string
	}{
		{"admin_max_in_flight_neg", map[string]string{"AIPLEX_ADMIN_MAX_IN_FLIGHT": "-1"}},
		{"admin_max_queued_zero", map[string]string{"AIPLEX_ADMIN_MAX_QUEUED": "0"}},
		{"admin_rate_limit_zero", map[string]string{"AIPLEX_ADMIN_RATE_LIMIT_RPM": "0"}},
		{"rate_limit_backend_bad", map[string]string{"AIPLEX_RATE_LIMIT_BACKEND": "redis"}},
		{"breaker_backend_bad", map[string]string{"AIPLEX_BREAKER_BACKEND": "bogus"}},
		{"oauth_cache_ttl_high", map[string]string{"AIPLEX_OAUTH_SESSION_CACHE_TTL": "10m"}},
		{"disconnect_settle_low", map[string]string{"AIPLEX_QUOTA_CLIENT_DISCONNECT_SETTLE_AFTER": "10s"}},
		{"unknown_auto_expire_high", map[string]string{"AIPLEX_QUOTA_UNKNOWN_AUTO_EXPIRE_AFTER": "1000h"}},
		{"policy_handover_high", map[string]string{"AIPLEX_QUOTA_POLICY_HANDOVER": "2h"}},
		{"policy_handover_negative", map[string]string{"AIPLEX_QUOTA_POLICY_HANDOVER": "-1s"}},
		{"breaker_failures_negative", map[string]string{"AIPLEX_UPSTREAM_BREAKER_FAILURES": "-1"}},
		{"breaker_failures_high", map[string]string{"AIPLEX_UPSTREAM_BREAKER_FAILURES": "1001"}},
		{"breaker_cooldown_zero", map[string]string{"AIPLEX_UPSTREAM_BREAKER_COOLDOWN": "0s"}},
		{"breaker_cooldown_high", map[string]string{"AIPLEX_UPSTREAM_BREAKER_COOLDOWN": "2h", "AIPLEX_UPSTREAM_BREAKER_MAX_COOLDOWN": "2h"}},
		{"breaker_max_below_cooldown", map[string]string{"AIPLEX_UPSTREAM_BREAKER_COOLDOWN": "10m", "AIPLEX_UPSTREAM_BREAKER_MAX_COOLDOWN": "5m"}},
		{"breaker_max_high", map[string]string{"AIPLEX_UPSTREAM_BREAKER_MAX_COOLDOWN": "61m"}},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			if _, err := Load(context.Background()); err == nil {
				t.Fatalf("expected Load error for %s (%v)", tc.name, tc.env)
			}
		})
	}
}

func TestUpstreamBreakerSettings(t *testing.T) {
	c, err := Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if c.UpstreamBreakerFailures != 5 || c.UpstreamBreakerCooldown != 30*time.Second || c.UpstreamBreakerMaxCooldown != time.Minute {
		t.Fatalf("defaults: %d %s %s", c.UpstreamBreakerFailures, c.UpstreamBreakerCooldown, c.UpstreamBreakerMaxCooldown)
	}
	// A cooldown above the default maximum needs no maximum of its own.
	t.Setenv("AIPLEX_UPSTREAM_BREAKER_COOLDOWN", "2m")
	if c, err = Load(context.Background()); err != nil || c.UpstreamBreakerMaxCooldown != 2*time.Minute {
		t.Fatalf("cooldown alone: %+v %v", c, err)
	}
	// 0 failures turns the breaker off; a cooldown without backoff is allowed.
	t.Setenv("AIPLEX_UPSTREAM_BREAKER_FAILURES", "0")
	t.Setenv("AIPLEX_UPSTREAM_BREAKER_MAX_COOLDOWN", "2m")
	if c, err = Load(context.Background()); err != nil || c.UpstreamBreakerFailures != 0 || c.UpstreamBreakerMaxCooldown != 2*time.Minute {
		t.Fatalf("off: %+v %v", c, err)
	}
	t.Setenv("AIPLEX_UPSTREAM_BREAKER_MAX_COOLDOWN", "1m")
	if _, err = Load(context.Background()); err == nil {
		t.Fatal("a maximum below the cooldown is refused, also below the default")
	}
}
