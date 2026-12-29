package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The request the Helm chart writes into its ConfigMap (deploy/helm/aiplex,
// templates/egress.yaml with default values).
const chartRequest = `{
  "name": "aiplex-egress",
  "mode": "standalone",
  "listen_port": 8080,
  "admin_port": 9901,
  "aiplex_upstream": "http://aiplex-api.aiplex-system.svc.cluster.local:8080",
  "enable_iap": false,
  "enable_otlp": false,
  "limits": {"max_heap_bytes": 402653184},
  "egress_proxy": {
    "ext_proc_upstream": "http://127.0.0.1:9443",
    "timeout_ms": 5000,
    "max_request_body_bytes": 8388608,
    "stream_idle_timeout_seconds": 1800,
    "identity_header": "x-aiplex-caller-token"
  }
}`

func TestRenderEnvoyWritesEgressBootstrap(t *testing.T) {
	dir := t.TempDir()
	req := filepath.Join(dir, "request.json")
	out := filepath.Join(dir, "envoy", "envoy.yaml")
	if err := os.WriteFile(req, []byte(chartRequest), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runRenderEnvoy([]string{"--request", req, "--out", out}, io.Discard); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	for _, want := range []string{"aiplex_egress_ext_proc", "api.anthropic.com", "deny_unknown_egress", "x-aiplex-caller-token", "402653184"} {
		if !strings.Contains(got, want) {
			t.Fatalf("bootstrap lacks %q", want)
		}
	}
}

func TestRenderEnvoyRefusesOtherRequests(t *testing.T) {
	for name, body := range map[string]string{
		"no egress section": `{"name":"edge","mode":"standalone"}`,
		"other mode":        strings.Replace(chartRequest, `"standalone"`, `"docker-compose"`, 1),
		"unknown field":     strings.Replace(chartRequest, `"name"`, `"nmae"`, 1),
		"remote ext_proc":   strings.Replace(chartRequest, "http://127.0.0.1:9443", "http://bridge.example:9443", 1),
		"trailing data":     chartRequest + "{}",
	} {
		if _, err := renderEgressEnvoy([]byte(body)); err == nil {
			t.Errorf("%s: rendered, want refusal", name)
		}
	}
	if err := runRenderEnvoy([]string{"--request", "x"}, io.Discard); err == nil {
		t.Error("missing --out accepted")
	}
}
