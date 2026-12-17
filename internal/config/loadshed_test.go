package config_test

import (
	"context"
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
		"AIPLEX_MAX_IN_FLIGHT": {"0", "-1", "1048577"},
		"AIPLEX_MAX_QUEUED":    {"0", "-5", "1048577"},
		"AIPLEX_QUEUE_TIMEOUT": {"0s", "-1s", "61s"},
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
