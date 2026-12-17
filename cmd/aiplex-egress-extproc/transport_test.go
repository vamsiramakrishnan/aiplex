package main

import (
	"strings"
	"testing"
	"time"
)

func TestTransportDefaultsTolerateEnvoyKeepalive(t *testing.T) {
	cfg, err := parseConfig([]string{"--aiplex-url=http://127.0.0.1:1"}, func(string) (string, bool) { return "", false }, nil)
	if err != nil {
		t.Fatalf("parseConfig: %v", err)
	}
	tr := cfg.Transport
	// gRPC's own enforcement default is 5m, which answers Envoy's
	// connection_keepalive pings with GOAWAY(too_many_pings).
	if tr.KeepaliveMinTime <= 0 || tr.KeepaliveMinTime > 30*time.Second {
		t.Fatalf("KeepaliveMinTime = %v, want (0, 30s]", tr.KeepaliveMinTime)
	}
	if tr.KeepaliveTime <= 0 || tr.KeepaliveTimeout <= 0 {
		t.Fatalf("server keepalive disabled by default: %+v", tr)
	}
	if tr.MaxConnectionAge != 0 || tr.MaxConcurrentStreams != 0 {
		t.Fatalf("connection age and stream cap must be opt-in: %+v", tr)
	}
	if got := len(tr.serverOptions()); got != 2 {
		t.Fatalf("serverOptions() = %d options, want keepalive params and enforcement", got)
	}
}

func TestTransportFlagsAndEnv(t *testing.T) {
	env := map[string]string{
		"AIPLEX_EGRESS_MAX_CONCURRENT_STREAMS":   "512",
		"AIPLEX_EGRESS_MAX_CONNECTION_AGE":       "5m",
		"AIPLEX_EGRESS_MAX_CONNECTION_AGE_GRACE": "1h",
	}
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	cfg, err := parseConfig([]string{"--aiplex-url=http://127.0.0.1:1", "--keepalive-min-time=20s"}, lookup, nil)
	if err != nil {
		t.Fatalf("parseConfig: %v", err)
	}
	tr := cfg.Transport
	if tr.MaxConcurrentStreams != 512 || tr.MaxConnectionAge != 5*time.Minute || tr.MaxConnectionAgeGrace != time.Hour || tr.KeepaliveMinTime != 20*time.Second {
		t.Fatalf("transport = %+v", tr)
	}
	if got := len(tr.serverOptions()); got != 3 {
		t.Fatalf("serverOptions() = %d options, want stream cap added", got)
	}
	if _, err := buildGRPCOptions(cfg); err != nil {
		t.Fatalf("buildGRPCOptions: %v", err)
	}
}

func TestTransportRejectsInvalidSettings(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--max-concurrent-streams=-1"}, "max-concurrent-streams"},
		{[]string{"--keepalive-time=-1s"}, "keepalive-time"},
		{[]string{"--max-connection-age-grace=1m"}, "requires max-connection-age"},
	} {
		args := append([]string{"--aiplex-url=http://127.0.0.1:1"}, tc.args...)
		_, err := parseConfig(args, func(string) (string, bool) { return "", false }, nil)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("parseConfig(%v) error = %v, want %q", tc.args, err, tc.want)
		}
	}
}
