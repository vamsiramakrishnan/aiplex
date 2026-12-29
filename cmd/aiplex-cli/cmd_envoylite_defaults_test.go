package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/cliconfig"
)

// envoyliteHome isolates the CLI configuration and target for one test.
func envoyliteHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AIPLEX_URL", "")
	t.Setenv("AIPLEX_CONTEXT", "")
	t.Setenv(cliconfig.EnvEnterpriseConfig, filepath.Join(home, "none.json"))
	prev := apiURL
	apiURL = ""
	t.Cleanup(func() { apiURL = prev })
	return home
}

func saveEnvoyliteContext(t *testing.T, url, ap string) {
	t.Helper()
	cfg, err := cliconfig.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.SetContext("prod", url, "", "", "")
	cfg.Contexts["prod"].AccessPoint = ap
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
}

func renderEnvoyliteForTest(t *testing.T, args ...string) (string, error) {
	t.Helper()
	out := t.TempDir()
	cmd := envoyliteRenderCmd()
	cmd.SetArgs(append(args, "--out-dir", out))
	if err := cmd.Execute(); err != nil {
		return "", err
	}
	raw, err := os.ReadFile(filepath.Join(out, "envoy.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw), nil
}

func TestEnvoyLiteRenderEgressNeedsOneFlag(t *testing.T) {
	envoyliteHome(t)
	envoy, err := renderEnvoyliteForTest(t, "--egress")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"aiplex_egress_ext_proc", `exact: "x-aiplex-caller-token"`, "deny_unknown_egress", `address: "127.0.0.1"`, "port_value: 9443"} {
		if !strings.Contains(envoy, want) {
			t.Fatalf("envoy.yaml lacks %q", want)
		}
	}
	// IAP supplies identity itself: no token header is added for it.
	envoy, err = renderEnvoyliteForTest(t, "--egress", "--iap", "--iap-audience", "/projects/1/global/backendServices/2")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(envoy, "x-aiplex-caller-token") {
		t.Fatal("--egress with IAP added the token header")
	}
}

func TestEnvoyLiteRenderDefaultsFromContext(t *testing.T) {
	envoyliteHome(t)
	saveEnvoyliteContext(t, "https://aiplex.example.com", "engineering")
	cmd := &cobra.Command{Use: "render"}
	var opts envoyliteRenderOpts
	registerEnvoyLiteRenderFlags(cmd, &opts)
	if err := cmd.ParseFlags([]string{"--egress"}); err != nil {
		t.Fatal(err)
	}
	used, err := applyEnvoyLiteDefaults(cmd, &opts)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, d := range used {
		got[d.Flag] = d.Value + " <- " + d.Source
	}
	for flag, want := range map[string]string{
		"--upstream":                       "https://aiplex.example.com <- context prod",
		"--access-point":                   "engineering <- context prod",
		"--egress-proxy-ext-proc-upstream": defaultEgressExtProcUpstream,
		"--egress-proxy-identity-header":   defaultEgressIdentityHeader,
	} {
		if !strings.HasPrefix(got[flag], want) {
			t.Errorf("%s = %q, want %q", flag, got[flag], want)
		}
	}
	line := egressBridgeCommand(opts)
	for _, want := range []string{"--aiplex-url https://aiplex.example.com", "--access-point engineering", "--identity-header x-aiplex-caller-token", "--listen-addr 127.0.0.1:9443"} {
		if !strings.Contains(line, want) {
			t.Errorf("bridge command %q lacks %q", line, want)
		}
	}

	// Explicit flags win, and the saved access point belongs to its context's API.
	cmd = &cobra.Command{Use: "render"}
	opts = envoyliteRenderOpts{}
	registerEnvoyLiteRenderFlags(cmd, &opts)
	if err := cmd.ParseFlags([]string{"--upstream", "http://127.0.0.1:9000", "--access-point", "ops", "--egress-proxy-identity-header", "x-corp-assertion"}); err != nil {
		t.Fatal(err)
	}
	if used, err = applyEnvoyLiteDefaults(cmd, &opts); err != nil || len(used) != 0 {
		t.Fatalf("explicit flags replaced: %+v, %v", used, err)
	}
	if opts.upstream != "http://127.0.0.1:9000" || opts.accessPoint != "ops" {
		t.Fatalf("flags overridden: %+v", opts)
	}
	t.Setenv("AIPLEX_URL", "https://other.example.com")
	cmd = &cobra.Command{Use: "render"}
	opts = envoyliteRenderOpts{}
	registerEnvoyLiteRenderFlags(cmd, &opts)
	used, err = applyEnvoyLiteDefaults(cmd, &opts)
	if err != nil || opts.accessPoint != "" || opts.upstream != "https://other.example.com" || len(used) != 1 {
		t.Fatalf("AIPLEX_URL target: %+v %+v %v", opts, used, err)
	}
}

func TestEnvoyLiteRenderListsMissingSettings(t *testing.T) {
	envoyliteHome(t)
	_, err := renderEnvoyliteForTest(t, "--egress", "--mode", "docker-compose", "--iap")
	if err == nil {
		t.Fatal("rendered without the Compose bridge origin and the IAP audience")
	}
	for _, want := range []string{"--egress-proxy-ext-proc-upstream", "--iap-audience"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %s", err, want)
		}
	}
	saveEnvoyliteContext(t, "https://aiplex.example.com/tenant-a", "")
	if _, err := renderEnvoyliteForTest(t); err == nil || !strings.Contains(err.Error(), "base path") {
		t.Fatalf("a context URL with a base path became the upstream: %v", err)
	}
}

func TestConfigSetContextKeepsAccessPoint(t *testing.T) {
	envoyliteHome(t)
	run := func(args ...string) {
		t.Helper()
		cmd := configSetContextCmd()
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
	}
	run("prod", "--url", "https://aiplex.example.com", "--access-point", "engineering")
	run("prod", "--project", "p1")
	cfg, err := cliconfig.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Contexts["prod"]; got.AccessPoint != "engineering" || got.Project != "p1" {
		t.Fatalf("context after update: %+v", got)
	}
	cmd := configSetContextCmd()
	cmd.SetArgs([]string{"prod", "--access-point", "../x"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("accepted an invalid access point")
	}
}
