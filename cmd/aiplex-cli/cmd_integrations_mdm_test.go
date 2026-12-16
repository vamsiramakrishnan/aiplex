package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/cliconfig"
	"github.com/vamsiramakrishnan/aiplex/pkg/mdm"
)

func TestMDMExportPreservesActivationStepsAndRoutingBoundary(t *testing.T) {
	outDir := t.TempDir()
	var output bytes.Buffer
	cmd := mdmExportCmd()
	cmd.SetOut(&output)
	cmd.SetArgs([]string{
		"--target", "files", "--os", "linux", "--access-point", "eng",
		"--base-url", "https://ai.example.com", "--context-name", "prod",
		"--clients", "gemini-cli,antigravity-acp", "--token-proxy=false", "--out-dir", outDir,
	})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Required activation and verification", "aiplex doctor --voice", "not an IAP credential", "connecting MCP does not prove model routing", "aiplex-gemini"} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("MDM terminal output hides required step/boundary %q", want)
		}
	}
	readme, err := os.ReadFile(filepath.Join(outDir, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(readme), "per-user") || !strings.Contains(string(readme), "IAP") {
		t.Fatal("exported bundle loses the activation/identity instructions")
	}
	acp, err := os.ReadFile(filepath.Join(outDir, "managed", "antigravity-acp-admin-settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(acp), "https://ai.example.com/ap/eng") || strings.Contains(string(acp), "127.0.0.1") {
		t.Fatal("ACP export points to a daemon that was not requested")
	}
	launcher, err := os.ReadFile(filepath.Join(outDir, "launchers", "aiplex-gemini.sh"))
	if err != nil || !strings.Contains(string(launcher), "GOOGLE_GEMINI_BASE_URL=https://ai.example.com/ap/eng") {
		t.Fatalf("Gemini export missing model URL launcher: %v", err)
	}
}

func TestMDMUserContextDetectsLocalShadowAndEnvironmentOverride(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	t.Setenv("AIPLEX_URL", "")
	sys := filepath.Join(dir, "enterprise.json")
	t.Setenv("AIPLEX_ENTERPRISE_CONFIG", sys)
	managed := `{"current_context":"corp","contexts":{"corp":{"name":"corp","url":"https://managed.example.com"}}}`
	if err := os.WriteFile(sys, []byte(managed), 0600); err != nil {
		t.Fatal(err)
	}
	osTarget, path := mdm.OSLinux, "/etc/aiplex/config.json"
	switch runtime.GOOS {
	case "windows":
		osTarget, path = mdm.OSWindows, `C:\ProgramData\aiplex\config.json`
	case "darwin":
		osTarget, path = mdm.OSMacOS, "/Library/Application Support/aiplex/config.json"
	}
	payload, _ := json.Marshal(mdm.Enrollment{Version: "v1", OS: osTarget, Files: []mdm.ManagedFile{{Path: path, Content: managed}}})
	run := func() error {
		cmd := mdmVerifyUserCmd()
		cmd.SilenceUsage = true
		cmd.SilenceErrors = true
		cmd.SetArgs([]string{"--bundle", "-"})
		cmd.SetIn(bytes.NewReader(payload))
		cmd.SetOut(io.Discard)
		return cmd.Execute()
	}
	if err := run(); err != nil {
		t.Fatal(err)
	}
	// Exercise the global context flag too. Its validation precedes RunE.
	priorContext := cliconfig.ContextOverride()
	t.Cleanup(func() { cliconfig.SetContextOverride(priorContext) })
	root := newRootCmd()
	root.SetArgs([]string{"--context", "corp", "mdm", "verify-user", "--bundle", "-"})
	root.SetIn(bytes.NewReader(payload))
	root.SetOut(io.Discard)
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".aiplex")); !os.IsNotExist(err) {
		t.Fatal("read-only user check wrote to the profile")
	}
	t.Setenv("AIPLEX_URL", "https://different.example.com")
	if err := run(); err == nil {
		t.Fatal("endpoint override treated as enrolled")
	}
	t.Setenv("AIPLEX_URL", "")
	if err := os.MkdirAll(filepath.Join(dir, ".aiplex"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".aiplex", "config.json"), []byte(strings.ReplaceAll(managed, "managed.example.com", "old.example.com")), 0600); err != nil {
		t.Fatal(err)
	}
	if err := run(); err == nil {
		t.Fatal("same-name local context hid old target")
	}
}

func TestMDMExportTokenProxyCanonicalCLIPath(t *testing.T) {
	for _, tc := range []struct {
		osName     string
		daemonFile string
		wantLine   string
	}{
		{
			osName:     "linux",
			daemonFile: filepath.Join("daemon", "aiplex-token-proxy.service"),
			wantLine:   "ExecStart=" + mdm.POSIXManagedCLIPath + " --context prod auth token-proxy eng --listen 127.0.0.1:8787",
		},
		{
			osName:     "macos",
			daemonFile: filepath.Join("daemon", "com.aiplex.token-proxy.plist"),
			wantLine:   "<string>" + mdm.POSIXManagedCLIPath + "</string>",
		},
	} {
		t.Run(tc.osName, func(t *testing.T) {
			outDir := t.TempDir()
			var output bytes.Buffer
			cmd := mdmExportCmd()
			cmd.SetOut(&output)
			cmd.SetArgs([]string{
				"--target", "files", "--os", tc.osName, "--access-point", "eng",
				"--base-url", "https://ai.example.com", "--context-name", "prod",
				"--clients", "gemini-cli", "--token-proxy=true", "--token-proxy-addr", mdm.DefaultTokenProxyAddr,
				"--out-dir", outDir,
			})
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			daemon, err := os.ReadFile(filepath.Join(outDir, tc.daemonFile))
			if err != nil {
				t.Fatalf("read %s: %v", tc.daemonFile, err)
			}
			if !strings.Contains(string(daemon), tc.wantLine) {
				t.Fatalf("%s missing %q:\n%s", tc.daemonFile, tc.wantLine, string(daemon))
			}
			if strings.Contains(string(daemon), "/usr/local/bin/aiplex") {
				t.Fatalf("%s still references stale /usr/local/bin/aiplex:\n%s", tc.daemonFile, string(daemon))
			}
			readme, err := os.ReadFile(filepath.Join(outDir, "README.md"))
			if err != nil {
				t.Fatalf("read README.md: %v", err)
			}
			if !strings.Contains(string(readme), "Verify "+mdm.POSIXManagedCLIPath+" exists before activation.") {
				t.Fatalf("README missing canonical CLI activation check:\n%s", string(readme))
			}
		})
	}
}

func TestMDMHubEnterprisePolicy(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "pilot")
	var out, warnings bytes.Buffer
	render := func(args ...string) error {
		cmd := mdmCmd()
		cmd.SetOut(&out)
		cmd.SetErr(&warnings)
		cmd.SetArgs(append([]string{"hub-enterprise", "--os", "macos", "--out-dir", dir}, args...))
		return cmd.Execute()
	}
	if err := render("--project", "example-project"); err == nil {
		t.Fatal("implicit licence location")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("invalid input wrote files")
	}
	out.Reset()
	warnings.Reset()
	if err := render("--project", "example-project", "--location", "us"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(warnings.String(), "does not enforce AIPlex quotas") || !strings.Contains(warnings.String(), "doctor --voice") {
		t.Fatal("missing governance or qualification boundary")
	}
	payload, err := os.ReadFile(filepath.Join(dir, "enrollment.json"))
	if err != nil || !bytes.Equal(payload, out.Bytes()) {
		t.Fatal("stdout must return the same enrollment as the file")
	}
	spec, err := mdm.DecodeEnrollment(bytes.NewReader(payload))
	if err != nil || len(spec.Files) != 1 || spec.Files[0].Path != "/Library/Application Support/Antigravity/admin_settings.json" {
		t.Fatalf("unexpected enrollment: %+v %v", spec, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "admin_settings.json"))
	if err != nil || string(raw) != spec.Files[0].Content {
		t.Fatal("managed policy differs from enrollment")
	}
	var settings map[string]map[string]any
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatal(err)
	}
	pin := settings["authControls"]
	if len(settings) != 1 || len(pin) != 4 || pin["disableConsumerLogin"] != true || pin["licenseType"] != "enterprise" || pin["gcpProjectId"] != "example-project" || pin["gcpLocation"] != "us" {
		t.Fatal("expected only a complete enterprise pin")
	}
	if err := render("--project", "another-project", "--location", "eu"); err == nil {
		t.Fatal("must not overwrite a reviewed policy")
	}
	if again, err := os.ReadFile(filepath.Join(dir, "admin_settings.json")); err != nil || !bytes.Equal(again, raw) {
		t.Fatal("existing policy changed on conflict")
	}
}
