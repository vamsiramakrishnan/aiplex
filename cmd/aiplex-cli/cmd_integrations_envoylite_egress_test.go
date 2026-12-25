package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/envoylite"
)

func TestEnvoyLiteRenderEgressProxyFlagsAndCompose(t *testing.T) {
	outDir := t.TempDir()
	cmd := envoyliteRenderCmd()
	cmd.SetArgs([]string{
		"--mode", "docker-compose",
		"--name", "corp-egress",
		"--listen-port", "10443",
		"--egress-proxy-ext-proc-upstream", "https://egress-extproc.internal:9443",
		"--egress-proxy-timeout-ms", "2500",
		"--egress-proxy-max-request-body-bytes", "4194304",
		"--egress-proxy-stream-idle-timeout-seconds", "900",
		"--egress-proxy-exempt-auth-hosts", "sts.googleapis.com,oauth2.googleapis.com",
		"--egress-proxy-governed-hosts", "api.openai.com,api.anthropic.com",
		"--egress-proxy-identity-header", "x-aiplex-caller-id",
		"--out-dir", outDir,
	})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("envoylite render egress proxy failed: %v", err)
	}

	envoyRaw, err := os.ReadFile(filepath.Join(outDir, "envoy.yaml"))
	if err != nil {
		t.Fatalf("missing envoy.yaml: %v", err)
	}
	envoyCfg := string(envoyRaw)
	for _, want := range []string{
		"aiplex_egress_ext_proc",
		"message_timeout: 2.500s",
		"request_body_buffer_limit: 4194304",
		"stream_idle_timeout: 900s",
		`exact: "x-aiplex-caller-id"`,
		"egress_api_openai_com",
		"egress_sts_googleapis_com",
		"status: 403",
	} {
		if !strings.Contains(envoyCfg, want) {
			t.Fatalf("envoy.yaml missing %q", want)
		}
	}
	if strings.Contains(envoyCfg, "aiplex_authz") {
		t.Fatalf("default egress proxy render should default authz_mode to none when --authz-mode is omitted")
	}

	composeRaw, err := os.ReadFile(filepath.Join(outDir, "docker-compose.envoylite.yaml"))
	if err != nil {
		t.Fatalf("missing docker-compose.envoylite.yaml: %v", err)
	}
	compose := string(composeRaw)
	for _, want := range []string{
		"aiplex-egress-extproc:",
		`AIPLEX_EGRESS_HEALTH_ADDR: "0.0.0.0:9444"`,
		`AIPLEX_EGRESS_EVALUATE_TIMEOUT: "2.5s"`,
		`AIPLEX_EGRESS_SETTLE_TIMEOUT: "2.5s"`,
	} {
		if !strings.Contains(compose, want) {
			t.Fatalf("docker-compose.envoylite.yaml missing %q:\n%s", want, compose)
		}
	}
}

func TestEnvoyLiteRenderEgressProxyJSONOutputWithIAPAndOptionARejectsHTTPAuthz(t *testing.T) {
	prevOutput := output
	t.Cleanup(func() { output = prevOutput })
	var out strings.Builder
	cmd := newTestRootCmd(t)
	cmd.SetOut(&out)
	cmd.SetArgs([]string{
		"envoylite", "render",
		"--mode", "standalone",
		"--iap",
		"--iap-audience", "/projects/123/global/backendServices/456",
		"--egress-proxy-ext-proc-upstream", "http://127.0.0.1:9090",
		"-o", "json",
	})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("envoylite render -o json failed: %v", err)
	}
	var bundle envoylite.Bundle
	if err := json.Unmarshal([]byte(out.String()), &bundle); err != nil {
		t.Fatalf("decode json bundle: %v", err)
	}
	if len(bundle.Artifacts) != 1 || !strings.Contains(bundle.Artifacts[0].Content, "name: envoy.filters.http.jwt_authn") || strings.Contains(bundle.Artifacts[0].Content, "name: envoy.filters.http.ext_authz") {
		t.Fatalf("unexpected rendered egress bundle: %+v", bundle.Artifacts)
	}

	for _, mode := range []string{"aiplex-api", "aiplex-authz"} {
		badCmd := newTestRootCmd(t)
		badCmd.SetArgs([]string{
			"envoylite", "render",
			"--mode", "standalone",
			"--authz-mode", mode,
			"--egress-proxy-ext-proc-upstream", "http://127.0.0.1:9090",
		})
		if err := badCmd.Execute(); err == nil || !strings.Contains(err.Error(), "authz_mode=none") {
			t.Fatalf("expected --authz-mode %s with egress proxy to fail closed, got %v", mode, err)
		}
	}
}

func TestEnvoyLiteRenderEgressProxyTrustedIdentity(t *testing.T) {
	outDir := t.TempDir()
	cmd := envoyliteRenderCmd()
	cmd.SetArgs([]string{
		"--egress-proxy-ext-proc-upstream", "http://127.0.0.1:9443",
		"--egress-proxy-ext-authz-upstream", "http://127.0.0.1:8443",
		"--egress-proxy-downstream-mtls",
		"--egress-proxy-governed-hosts", "businessaicode.googleapis.com",
		"--out-dir", outDir,
	})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	cfg, err := os.ReadFile(filepath.Join(outDir, "envoy.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"cluster_name: aiplex_egress_ext_authz", "port_value: 8443", "exact: authorization", "require_client_certificate: true"} {
		if !strings.Contains(string(cfg), want) {
			t.Fatalf("missing %q in trusted identity bootstrap", want)
		}
	}
}

func TestEnvoyLiteEgressProxyFlagValidationErrors(t *testing.T) {
	cases := map[string][]string{
		"mTLS without processor": {"--egress-proxy-downstream-mtls"},
		"identity service without processor": {
			"--egress-proxy-ext-authz-upstream", "https://identity.example",
		},
		"blank identity service": {
			"--egress-proxy-ext-proc-upstream", "https://processor.example",
			"--egress-proxy-ext-authz-upstream", "",
		},
		"timeout without upstream": {
			"--egress-proxy-timeout-ms", "2500",
		},
		"max body without upstream": {
			"--egress-proxy-max-request-body-bytes", "2048",
		},
		"idle timeout without upstream": {
			"--egress-proxy-stream-idle-timeout-seconds", "120",
		},
		"exempt hosts without upstream": {
			"--egress-proxy-exempt-auth-hosts", "sts.googleapis.com",
		},
		"governed hosts without upstream": {
			"--egress-proxy-governed-hosts", "api.openai.com",
		},
		"identity header without upstream": {
			"--egress-proxy-identity-header", "x-aiplex-caller-id",
		},
		"empty upstream explicitly passed": {
			"--egress-proxy-ext-proc-upstream", "",
		},
		"mutually exclusive with ext-proc-upstream": {
			"--require-access-point",
			"--ext-proc-upstream", "https://proc.example:8443",
			"--egress-proxy-ext-proc-upstream", "https://egress.example:9443",
		},
		"rejected in envoy-gateway mode": {
			"--mode", "envoy-gateway",
			"--egress-proxy-ext-proc-upstream", "https://egress.example:9443",
		},
		"overlap between exempt and governed": {
			"--egress-proxy-ext-proc-upstream", "https://egress.example:9443",
			"--egress-proxy-exempt-auth-hosts", "api.openai.com",
			"--egress-proxy-governed-hosts", "api.openai.com",
		},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			cmd := envoyliteRenderCmd()
			cmd.SilenceUsage = true
			cmd.SilenceErrors = true
			cmd.SetArgs(args)
			if err := cmd.Execute(); err == nil {
				t.Fatalf("expected error for %s", name)
			}
		})
	}
}
