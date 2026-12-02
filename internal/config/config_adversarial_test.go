package config_test

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/config"
)

// TestRepro_ConfigLoad_WildcardAndMalformedConsoleOriginsAcceptedInProduction
// verifies S4-7: production config.Load rejects "*", "null", origins with paths,
// queries, fragments, userinfo, trailing slashes, and bare hostnames.
func TestRepro_ConfigLoad_WildcardAndMalformedConsoleOriginsAcceptedInProduction(t *testing.T) {
	t.Setenv("AIPLEX_DEV_MODE", "false")
	t.Setenv("HOST", "0.0.0.0")

	badOrigins := []string{
		"*",
		"https://console.corp.example,*",
		"null",
		"NULL",
		"https://user:pass@console.corp.example",
		"https://console.corp.example/app?debug=1",
		"https://console.corp.example#frag",
		"https://console.corp.example/",
		"console.corp.example",
	}
	var accepted []string
	for _, raw := range badOrigins {
		t.Setenv("CONSOLE_ORIGINS", raw)
		cfg, err := config.Load(context.Background())
		if err == nil {
			accepted = append(accepted, fmt.Sprintf("CONSOLE_ORIGINS=%q -> AllowedOrigins=%v", raw, cfg.AllowedOrigins))
		}
	}
	if len(accepted) > 0 {
		t.Fatalf("expected production config.Load to reject wildcard/malformed CONSOLE_ORIGINS, but accepted:\n- %s", strings.Join(accepted, "\n- "))
	}

	// Valid full HTTPS origins pass in production; "*" passes in development mode.
	t.Setenv("CONSOLE_ORIGINS", "https://console.corp.example,https://admin.corp.example:8443")
	if _, err := config.Load(context.Background()); err != nil {
		t.Fatalf("expected valid production CONSOLE_ORIGINS to load, got: %v", err)
	}
	t.Setenv("AIPLEX_DEV_MODE", "true")
	t.Setenv("HOST", "127.0.0.1")
	t.Setenv("CONSOLE_ORIGINS", "*")
	if _, err := config.Load(context.Background()); err != nil {
		t.Fatalf("expected development CONSOLE_ORIGINS=* to load, got: %v", err)
	}
}

// TestRepro_ConfigLoad_InvalidPortsProxyHopsAndLogLevelAccepted verifies S4-7:
// config.Load validates PORT, WORKLOAD_PORT, TRUSTED_PROXY_HOPS, and LOG_LEVEL.
func TestRepro_ConfigLoad_InvalidPortsProxyHopsAndLogLevelAccepted(t *testing.T) {
	cases := []struct {
		env string
		val string
	}{
		{"PORT", "0"},
		{"PORT", "-1"},
		{"PORT", "70000"},
		{"WORKLOAD_PORT", "0"},
		{"WORKLOAD_PORT", "-80"},
		{"WORKLOAD_PORT", "70000"},
		{"TRUSTED_PROXY_HOPS", "-1"},
		{"TRUSTED_PROXY_HOPS", "17"},
		{"TRUSTED_PROXY_HOPS", "100"},
		{"LOG_LEVEL", "not-a-valid-log-level"},
	}

	var accepted []string
	for _, tc := range cases {
		t.Run(tc.env+"="+tc.val, func(t *testing.T) {
			t.Setenv("AIPLEX_DEV_MODE", "false")
			t.Setenv("HOST", "0.0.0.0")
			t.Setenv(tc.env, tc.val)
			if cfg, err := config.Load(context.Background()); err == nil {
				accepted = append(accepted, fmt.Sprintf("%s=%q accepted (Port=%d WorkloadPort=%d TrustedProxyHops=%d LogLevel=%q)",
					tc.env, tc.val, cfg.Port, cfg.WorkloadPort, cfg.TrustedProxyHops, cfg.LogLevel))
			}
		})
	}
	if len(accepted) > 0 {
		t.Fatalf("config.Load accepted invalid ports, proxy hops, or log level instead of failing closed:\n- %s", strings.Join(accepted, "\n- "))
	}

	for _, lvl := range []string{"trace", "DEBUG", "info", "Warn", "warning", "ERROR", "fatal", "panic", "disabled"} {
		t.Run("valid_LOG_LEVEL="+lvl, func(t *testing.T) {
			t.Setenv("AIPLEX_DEV_MODE", "false")
			t.Setenv("HOST", "0.0.0.0")
			t.Setenv("LOG_LEVEL", lvl)
			if _, err := config.Load(context.Background()); err != nil {
				t.Fatalf("expected LOG_LEVEL=%q to be accepted, got: %v", lvl, err)
			}
		})
	}
}

// TestRepro_ConfigLoad_InsecureOrMalformedURLsAndUnboundedBodyLimitsAccepted
// verifies S4-7 & S4-8: config.Load rejects malformed/metadata/cleartext non-loopback
// URLs in AIPLEX_MCP_REGISTRY_URL and AIPLEX_PUBLIC_URL, and enforces upper ceilings
// on AIPLEX_MAX_CONTROL_BODY_BYTES, AIPLEX_MAX_MODEL_BODY_BYTES, and AIPLEX_MAX_AGENT_BODY_BYTES.
func TestRepro_ConfigLoad_InsecureOrMalformedURLsAndUnboundedBodyLimitsAccepted(t *testing.T) {
	cases := []struct {
		env string
		val string
	}{
		{"AIPLEX_MCP_REGISTRY_URL", "://not-a-url"},
		{"AIPLEX_MCP_REGISTRY_URL", "http://169.254.169.254/latest/meta-data"},
		{"AIPLEX_MCP_REGISTRY_URL", "https://169.254.169.254"},
		{"AIPLEX_MCP_REGISTRY_URL", "http://mcp-registry.corp.example"},
		{"AIPLEX_PUBLIC_URL", "http://aiplex.corp.example"},
		{"AIPLEX_PUBLIC_URL", "https://user:secret@aiplex.corp.example?x=1"},
		{"AIPLEX_PUBLIC_URL", "https://169.254.169.254"},
		{"AIPLEX_MAX_CONTROL_BODY_BYTES", fmt.Sprintf("%d", int64(math.MaxInt64))},
		{"AIPLEX_MAX_CONTROL_BODY_BYTES", fmt.Sprintf("%d", int64(64<<20)+1)},
		{"AIPLEX_MAX_MODEL_BODY_BYTES", fmt.Sprintf("%d", int64(math.MaxInt64))},
		{"AIPLEX_MAX_MODEL_BODY_BYTES", fmt.Sprintf("%d", int64(256<<20)+1)},
		{"AIPLEX_MAX_AGENT_BODY_BYTES", fmt.Sprintf("%d", int64(math.MaxInt64))},
		{"AIPLEX_MAX_AGENT_BODY_BYTES", fmt.Sprintf("%d", int64(256<<20)+1)},
	}

	var accepted []string
	for _, tc := range cases {
		t.Run(tc.env+"="+tc.val, func(t *testing.T) {
			t.Setenv("AIPLEX_DEV_MODE", "false")
			t.Setenv("HOST", "0.0.0.0")
			t.Setenv(tc.env, tc.val)
			if _, err := config.Load(context.Background()); err == nil {
				accepted = append(accepted, fmt.Sprintf("%s=%q accepted without error", tc.env, tc.val))
			}
		})
	}
	if len(accepted) > 0 {
		t.Fatalf("config.Load accepted insecure/malformed URLs or unbounded body limits:\n- %s", strings.Join(accepted, "\n- "))
	}
}

// TestSafe_ConfigLoad_RejectsNonPositiveTimeoutsBodyLimitsProdRateLimitAndNonLoopbackDev
// verifies fail-closed bounds enforced by config.Load.
func TestSafe_ConfigLoad_RejectsNonPositiveTimeoutsBodyLimitsProdRateLimitAndNonLoopbackDev(t *testing.T) {
	rejected := []struct {
		name string
		envs map[string]string
	}{
		{"zero control body", map[string]string{"AIPLEX_DEV_MODE": "false", "AIPLEX_MAX_CONTROL_BODY_BYTES": "0"}},
		{"negative model body", map[string]string{"AIPLEX_DEV_MODE": "false", "AIPLEX_MAX_MODEL_BODY_BYTES": "-1"}},
		{"otlp body < 1024", map[string]string{"AIPLEX_DEV_MODE": "false", "AIPLEX_OTLP_MAX_BODY_BYTES": "512"}},
		{"otlp body > 64MiB", map[string]string{"AIPLEX_DEV_MODE": "false", "AIPLEX_OTLP_MAX_BODY_BYTES": "67108865"}},
		{"zero agent body", map[string]string{"AIPLEX_DEV_MODE": "false", "AIPLEX_MAX_AGENT_BODY_BYTES": "0"}},
		{"zero read header timeout", map[string]string{"AIPLEX_DEV_MODE": "false", "AIPLEX_READ_HEADER_TIMEOUT": "0s"}},
		{"negative idle timeout", map[string]string{"AIPLEX_DEV_MODE": "false", "AIPLEX_IDLE_TIMEOUT": "-5s"}},
		{"zero max header bytes", map[string]string{"AIPLEX_DEV_MODE": "false", "AIPLEX_MAX_HEADER_BYTES": "0"}},
		{"zero usage retention", map[string]string{"AIPLEX_DEV_MODE": "false", "AIPLEX_USAGE_RETENTION": "0s"}},
		{"negative prod rate limit", map[string]string{"AIPLEX_DEV_MODE": "false", "AIPLEX_CALLER_RATE_LIMIT_RPM": "-1"}},
		{"dev mode non-loopback 0.0.0.0", map[string]string{"AIPLEX_DEV_MODE": "true", "HOST": "0.0.0.0"}},
		{"dev mode non-loopback private IP", map[string]string{"AIPLEX_DEV_MODE": "true", "HOST": "10.0.0.5"}},
	}

	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range tc.envs {
				t.Setenv(k, v)
			}
			if _, err := config.Load(context.Background()); err == nil {
				t.Fatalf("expected config.Load to reject %s, got nil error", tc.name)
			}
		})
	}
}
