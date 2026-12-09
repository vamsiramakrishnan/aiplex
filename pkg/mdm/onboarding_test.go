package mdm

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func onboardingRequest(osName string, clients ...string) Request {
	return Request{AccessPointID: "eng-prod", BaseURL: "https://aiplex.example.com", ContextName: "prod", MDMTarget: TargetFiles, OS: osName, Clients: clients, DefaultModel: "gemini-example"}
}

func findArtifact(t *testing.T, b Bundle, path string) Artifact {
	t.Helper()
	for _, a := range b.Artifacts {
		if a.Path == path {
			return a
		}
	}
	t.Fatalf("missing artifact %q", path)
	return Artifact{}
}

func TestGeminiMDMIncludesModelEnvironmentLauncher(t *testing.T) {
	for _, osName := range []string{OSLinux, OSMacOS, OSWindows} {
		t.Run(osName, func(t *testing.T) {
			b, err := Render(onboardingRequest(osName, ClientGeminiCLI))
			if err != nil {
				t.Fatal(err)
			}
			ext := ".sh"
			if osName == OSWindows {
				ext = ".ps1"
			}
			launcher := findArtifact(t, b, "launchers/aiplex-gemini"+ext)
			for _, want := range []string{"GOOGLE_GEMINI_BASE_URL", "https://aiplex.example.com/ap/eng-prod", "GEMINI_API_KEY", "GEMINI_CLI_SYSTEM_SETTINGS_PATH", "print-token"} {
				if !strings.Contains(launcher.Content, want) {
					t.Errorf("launcher is missing %s", want)
				}
			}
			var settings struct {
				Security struct {
					Auth struct{ SelectedType, EnforcedType string }
				}
			}
			if err := json.Unmarshal([]byte(findArtifact(t, b, "managed/gemini-cli-settings.json").Content), &settings); err != nil {
				t.Fatal(err)
			}
			if settings.Security.Auth.SelectedType != "gemini-api-key" || settings.Security.Auth.EnforcedType != "gemini-api-key" {
				t.Fatalf("managed gateway auth is not selected and required: %+v", settings.Security.Auth)
			}
		})
	}
}

func TestACPDoesNotSelectAnUnprovisionedLoopbackProxy(t *testing.T) {
	for _, daemon := range []bool{false, true} {
		req := onboardingRequest(OSLinux, ClientAntigravity, ClientAntigravityACP)
		req.Guardrails.IncludeTokenProxyDaemon = daemon
		b, err := Render(req)
		if err != nil {
			t.Fatal(err)
		}
		want := req.BaseURL + "/ap/" + req.AccessPointID
		if daemon {
			want = "http://127.0.0.1:8787/ap/" + req.AccessPointID
			findArtifact(t, b, "daemon/aiplex-token-proxy.service")
		}
		for _, client := range req.Clients {
			var cfg struct {
				Gateway struct{ URL string }
			}
			if err := json.Unmarshal([]byte(findArtifact(t, b, "managed/"+client+"-admin-settings.json").Content), &cfg); err != nil {
				t.Fatal(err)
			}
			if cfg.Gateway.URL != want {
				t.Errorf("daemon=%v %s gateway=%q, want %q", daemon, client, cfg.Gateway.URL, want)
			}
		}
	}
}

func TestGeminiLauncherRoutesTheActualChildAndPreservesArguments(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil || runtime.GOOS == "windows" {
		t.Skip("POSIX shell required")
	}
	for _, osName := range []string{OSLinux, OSMacOS} {
		for _, daemon := range []bool{false, true} {
			t.Run(osName+map[bool]string{false: "/direct", true: "/proxy"}[daemon], func(t *testing.T) {
				req := onboardingRequest(osName, ClientGeminiCLI)
				req.Guardrails = Guardrails{IncludeTokenProxyDaemon: daemon, EnableTelemetry: true}
				b, err := Render(req)
				if err != nil {
					t.Fatal(err)
				}
				launcher := findArtifact(t, b, "launchers/aiplex-gemini.sh")
				dir := t.TempDir()
				scriptContent := launcher.Content
				if !daemon {
					if !strings.Contains(scriptContent, "AIPLEX_CLI="+POSIXManagedCLIPath) {
						t.Fatalf("direct launcher does not check canonical %s:\n%s", POSIXManagedCLIPath, scriptContent)
					}
					// Keep test hermetic even if the host has /opt/aiplex/bin/aiplex installed.
					scriptContent = strings.ReplaceAll(scriptContent, POSIXManagedCLIPath, filepath.Join(dir, "managed-aiplex"))
				}
				writeExecutable(t, filepath.Join(dir, "aiplex-gemini"), scriptContent)
				// A context-bound helper must not inherit an unrelated ambient token
				// or URL. No credentials or network service are used by this test.
				writeExecutable(t, filepath.Join(dir, "aiplex"), "#!/bin/sh\nset -eu\n[ \"$*\" = '--context prod auth print-token' ]\n[ -z \"${AIPLEX_TOKEN-}${AIPLEX_URL-}${AIPLEX_CONTEXT-}\" ]\nprintf 'fixture-token\\n'\nprintf 'called\\n' > \"$HELPER_CALLED\"\n")
				writeExecutable(t, filepath.Join(dir, "gemini"), "#!/bin/sh\nprintf '%s\\n' \"$GOOGLE_GEMINI_BASE_URL\" \"$GEMINI_API_KEY\" \"$AIPLEX_TOKEN\" \"$GEMINI_CLI_SYSTEM_SETTINGS_PATH\" \"$GEMINI_TELEMETRY_OTLP_HEADERS\" \"$GEMINI_TELEMETRY_OTLP_ENDPOINT\" \"$GEMINI_TELEMETRY_OTLP_PROTOCOL\" \"$GEMINI_TELEMETRY_LOG_PROMPTS\" \"$@\" > \"$CLIENT_CAPTURE\"\nexit 17\n")
				capture, called := filepath.Join(dir, "capture"), filepath.Join(dir, "called")
				cmd := exec.Command(filepath.Join(dir, "aiplex-gemini"), "-p", "a prompt with spaces; $(false)", "--model", "gemini-example")
				cmd.Env = launcherTestEnv(dir, capture, called)
				output, err := cmd.CombinedOutput()
				if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 17 {
					t.Fatalf("launcher did not preserve child exit: %v %s", err, output)
				}
				if len(output) != 0 {
					t.Fatalf("launcher printed credential data: %s", output)
				}
				data, err := os.ReadFile(capture)
				if err != nil {
					t.Fatal(err)
				}
				endpoint, token := req.BaseURL+"/ap/"+req.AccessPointID, "fixture-token"
				if daemon {
					endpoint, token = "http://127.0.0.1:8787/ap/eng-prod", "aiplex-loopback"
				}
				wantOTLP := req.BaseURL + "/otlp"
				if daemon {
					wantOTLP = "http://127.0.0.1:8787/otlp"
				}
				want := []string{endpoint, token, token, systemPath(osName, ClientGeminiCLI), "Authorization=Bearer " + token, wantOTLP, "http", "false", "-p", "a prompt with spaces; $(false)", "--model", "gemini-example"}
				if got := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n"); !reflect.DeepEqual(got, want) {
					t.Fatalf("child environment/arguments:\ngot %#v\nwant %#v", got, want)
				}
				_, statErr := os.Stat(called)
				if daemon && !os.IsNotExist(statErr) || !daemon && statErr != nil {
					t.Fatalf("unexpected credential helper use daemon=%v: %v", daemon, statErr)
				}
				settings := findArtifact(t, b, "managed/gemini-cli-settings.json")
				if !strings.Contains(settings.Content, endpoint+"/mcp") {
					t.Fatal("MCP endpoint does not match model endpoint")
				}
				if !strings.Contains(settings.Content, wantOTLP) {
					t.Fatal("telemetry route bypasses selected credential proxy")
				}
				install := findArtifact(t, b, "mdm/deploy-eng-prod-"+osName+".sh")
				if !strings.Contains(install.Content, "mdm apply --bundle") || fileMode(launcher.TargetPath) != 0755 {
					t.Fatal("launcher is installed without execute permission")
				}
			})
		}
	}
}

func launcherTestEnv(dir, capture, called string) []string {
	return []string{"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH"), "CLIENT_CAPTURE=" + capture, "HELPER_CALLED=" + called, "AIPLEX_TOKEN=unrelated-fixture", "AIPLEX_URL=https://unrelated.invalid", "AIPLEX_CONTEXT=unrelated", "GEMINI_TELEMETRY_OTLP_ENDPOINT=https://unrelated.invalid", "GEMINI_TELEMETRY_OTLP_PROTOCOL=grpc", "GEMINI_TELEMETRY_LOG_PROMPTS=true"}
}

func writeExecutable(t *testing.T, name, content string) {
	t.Helper()
	if err := os.WriteFile(name, []byte(content), 0755); err != nil {
		t.Fatal(err)
	}
}

func TestGeminiLauncherPrefersManagedCLIWhenPresent(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil || runtime.GOOS == "windows" {
		t.Skip("POSIX shell required")
	}
	b, err := Render(onboardingRequest(OSLinux, ClientGeminiCLI))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	managedPath := filepath.Join(dir, "managed-aiplex")
	scriptContent := strings.ReplaceAll(findArtifact(t, b, "launchers/aiplex-gemini.sh").Content, POSIXManagedCLIPath, managedPath)
	writeExecutable(t, filepath.Join(dir, "aiplex-gemini"), scriptContent)
	writeExecutable(t, managedPath, "#!/bin/sh\nprintf 'managed-token\\n'\n")
	writeExecutable(t, filepath.Join(dir, "aiplex"), "#!/bin/sh\nprintf 'path-token\\n'\n")
	writeExecutable(t, filepath.Join(dir, "gemini"), "#!/bin/sh\nprintf '%s' \"$GEMINI_API_KEY\" > \"$CLIENT_CAPTURE\"\n")
	capture := filepath.Join(dir, "capture")
	cmd := exec.Command(filepath.Join(dir, "aiplex-gemini"))
	cmd.Env = launcherTestEnv(dir, capture, filepath.Join(dir, "called"))
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("launcher failed: %v %s", err, output)
	}
	got, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "managed-token" {
		t.Fatalf("launcher used %q, want managed-token from canonical %s", string(got), POSIXManagedCLIPath)
	}
}

func TestGeminiLauncherRefusesMissingOrFailedCredential(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil || runtime.GOOS == "windows" {
		t.Skip("POSIX shell required")
	}
	for _, helper := range []string{"exit 3", "exit 0", "printf 'first\\nsecond\\n'", "printf 'do-not-print-this\\n'; exit 9"} {
		t.Run(helper, func(t *testing.T) {
			b, err := Render(onboardingRequest(OSLinux, ClientGeminiCLI))
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			scriptContent := strings.ReplaceAll(findArtifact(t, b, "launchers/aiplex-gemini.sh").Content, POSIXManagedCLIPath, filepath.Join(dir, "managed-aiplex"))
			writeExecutable(t, filepath.Join(dir, "launcher"), scriptContent)
			writeExecutable(t, filepath.Join(dir, "aiplex"), "#!/bin/sh\n"+helper+"\n")
			writeExecutable(t, filepath.Join(dir, "gemini"), "#!/bin/sh\nprintf called > \"$CLIENT_CAPTURE\"\n")
			capture := filepath.Join(dir, "capture")
			cmd := exec.Command(filepath.Join(dir, "launcher"))
			cmd.Env = launcherTestEnv(dir, capture, filepath.Join(dir, "called"))
			output, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("missing/failed credential did not stop launch: %s", output)
			}
			if strings.Contains(string(output), "do-not-print-this") {
				t.Fatal("credential helper stdout leaked in error")
			}
			if _, err := os.Stat(capture); !os.IsNotExist(err) {
				t.Fatal("client launched without a usable credential")
			}
		})
	}
}

func TestMDMRejectsUnusableOrUnsafeGatewayAddresses(t *testing.T) {
	for _, bad := range []string{"https://secret@example.com", "https://example.com?key=secret", "https://example.com#fragment", "https://example.com/prefix/../other", "https://example.com/%2fpath", "http://example.com", "https://example.com:70000", "https://example.com/\ncommand"} {
		req := onboardingRequest(OSLinux, ClientGeminiCLI)
		req.BaseURL = bad
		if _, err := Render(req); err == nil {
			t.Errorf("accepted unsafe base_url %q", bad)
		}
	}
	for _, bad := range []string{"0.0.0.0:8787", "example.com:8787", "127.0.0.1:0", "127.0.0.1:70000", "127.0.0.1:8787/path", "127.0.0.1:8787\nExecStart=bad"} {
		req := onboardingRequest(OSLinux, ClientGeminiCLI)
		req.TokenProxyAddr = bad
		if _, err := Render(req); err == nil {
			t.Errorf("accepted unsafe token_proxy_addr %q", bad)
		}
	}
	for _, addr := range []string{"127.0.0.1:8787", "localhost:8787", "[::1]:8787"} {
		req := onboardingRequest(OSLinux, ClientAntigravityACP)
		req.BaseURL = "http://[::1]:8080"
		req.TokenProxyAddr = addr
		req.Guardrails.IncludeTokenProxyDaemon = true
		if _, err := Render(req); err != nil {
			t.Errorf("refused loopback development address %q: %v", addr, err)
		}
	}
}
