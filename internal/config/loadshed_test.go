package config_test

import (
	"context"
	"math"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/config"
)

func TestLoadSheddingDefaultsAndBounds(t *testing.T) {
	t.Setenv("AIPLEX_DEV_MODE", "true")
	t.Setenv("HOST", "127.0.0.1")
	cfg, err := config.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.EffectiveMaxInFlight() != config.DefaultMaxInFlight || cfg.EffectiveMaxQueued() != config.DefaultMaxQueued || cfg.EffectiveQueueTimeout() != config.DefaultQueueTimeout {
		t.Fatalf("defaults = %d/%d/%s", cfg.EffectiveMaxInFlight(), cfg.EffectiveMaxQueued(), cfg.EffectiveQueueTimeout())
	}

	t.Setenv("AIPLEX_MAX_IN_FLIGHT", "64")
	t.Setenv("AIPLEX_MAX_QUEUED", "8")
	t.Setenv("AIPLEX_QUEUE_TIMEOUT", "500ms")
	cfg, err = config.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.EffectiveMaxInFlight() != 64 || cfg.EffectiveMaxQueued() != 8 || cfg.EffectiveQueueTimeout() != 500*time.Millisecond {
		t.Fatalf("configured = %d/%d/%s", cfg.EffectiveMaxInFlight(), cfg.EffectiveMaxQueued(), cfg.EffectiveQueueTimeout())
	}

	for name, bad := range map[string][]string{
		"AIPLEX_MAX_IN_FLIGHT":            {"0", "-1", "1048577"},
		"AIPLEX_MAX_QUEUED":               {"0", "-5", "1048577"},
		"AIPLEX_QUEUE_TIMEOUT":            {"0s", "-1s", "61s"},
		"AIPLEX_MAX_IN_FLIGHT_BODY_BYTES": {"-1", "1099511627777"},
	} {
		for _, value := range bad {
			t.Run(name+"="+value, func(t *testing.T) {
				t.Setenv(name, value)
				if _, err := config.Load(context.Background()); err == nil || !strings.Contains(err.Error(), name) {
					t.Fatalf("Load accepted %s=%s (err %v)", name, value, err)
				}
			})
		}
	}
}

// A pod without the setting is still protected: the chart sets GOMEMLIMIT.
func TestBodyLimitFollowsTheMemoryLimit(t *testing.T) {
	memory := debug.SetMemoryLimit(-1)
	t.Cleanup(func() { debug.SetMemoryLimit(memory) })
	for _, tc := range []struct{ memory, setting, want int64 }{
		{math.MaxInt64, 0, 0}, // no limit
		{math.MaxInt64, 1 << 20, 1 << 20},
		{920 << 20, 0, 115 << 20},
		{920 << 20, 1 << 30, 1 << 30},
	} {
		debug.SetMemoryLimit(tc.memory)
		if got := (&config.Config{MaxInFlightBodyBytes: tc.setting}).EffectiveMaxInFlightBodyBytes(); got != tc.want {
			t.Errorf("with %d and a memory limit of %d: %d, want %d", tc.setting, tc.memory, got, tc.want)
		}
	}
}
