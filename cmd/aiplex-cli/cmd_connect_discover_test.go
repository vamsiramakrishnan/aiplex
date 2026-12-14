package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/cliconfig"
)

func discoveryEnv(t *testing.T) string {
	t.Helper()
	home := byEnv(t)
	t.Chdir(t.TempDir())
	for _, k := range []string{"AIPLEX_CONTEXT", "AIPLEX_URL", "CODEX_HOME", "CLAUDE_CONFIG_DIR", "BRANCHYARD_USER_CONFIG"} {
		t.Setenv(k, "")
	}
	t.Setenv("PATH", t.TempDir())
	t.Setenv(cliconfig.EnvEnterpriseConfig, filepath.Join(home, "missing.json"))
	current := cliconfig.ContextOverride()
	old := output
	cliconfig.SetContextOverride("")
	t.Cleanup(func() { cliconfig.SetContextOverride(current); output = old })
	return home
}

func discoveryServer(t *testing.T, list string) *atomic.Int64 {
	t.Helper()
	var plans atomic.Int64
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != "GET" {
			t.Errorf("unexpected %s", r.Method)
		}
		switch r.URL.Path {
		case "/api/v1/access-points/":
			if r.URL.Query().Get("limit") != "20" {
				t.Errorf("missing bounded limit: %s", r.URL.RawQuery)
			}
			fmt.Fprint(w, list)
		case "/api/v1/overview/access-points/ide/connect":
			plans.Add(1)
			fmt.Fprint(w, spConnectJSON)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(s.Close)
	t.Setenv("AIPLEX_URL", s.URL)
	return &plans
}

const oneVisibleAP = `{"records":[{"id":"ide","endpoints":[]}]}`

func TestConnectDiscoverFreshAndReadOnly(t *testing.T) {
	home := discoveryEnv(t)
	t.Setenv("AIPLEX_TOKEN", "")
	out, errs, err := runCLI(t, "connect", "-o", "json")
	var d connectDiscovery
	if err != nil || json.Unmarshal([]byte(out), &d) != nil || len(d.Clients) != 5 || d.AccessPoints != nil || d.Next != "aiplex dev --detach" {
		t.Fatalf("fresh profile: %s %s %v", out, errs, err)
	}
	plans := discoveryServer(t, oneVisibleAP)
	p := filepath.Join(home, ".claude.json")
	if err := os.WriteFile(p, []byte(claudeJSON), 0600); err != nil {
		t.Fatal(err)
	}
	out, errs, err = runCLI(t, "connect", "-o", "json")
	if err != nil || json.Unmarshal([]byte(out), &d) != nil || d.Next != "aiplex connect ide --client claude-code --dry-run" || plans.Load() != 0 {
		t.Fatalf("missing suggestion: %s %s %v", out, errs, err)
	}
	assertNoMarkers(t, "discovery", out+errs)
	for _, action := range []string{"--dry-run", "--check"} {
		out, errs, err = runCLI(t, "connect", action, "-o", "json")
		var plan struct {
			State  string
			Client string
			Files  []struct{ Action string }
		}
		if (action == "--dry-run" && err != nil) || (action == "--check" && exitCodeOf(err) != exitConflict) || json.Unmarshal([]byte(out), &plan) != nil || plan.State != "changes_required" || plan.Client != "claude-code" || len(plan.Files) != 2 || plan.Files[0].Action != "create" || plan.Files[1].Action != "update" {
			t.Fatalf("%s: %s %s %v", action, out, errs, err)
		}
		assertNoMarkers(t, "dry-run and check", out+errs)
	}
	for _, path := range []string{".aiplex", ".claude"} {
		if _, err := os.Stat(filepath.Join(home, path)); !os.IsNotExist(err) {
			t.Errorf("unexpected %s: %v", path, err)
		}
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != claudeJSON {
		t.Fatalf("preview modified existing file: %v", err)
	}
}

func TestConnectCheckApplyDriftAndUndo(t *testing.T) {
	home := discoveryEnv(t)
	discoveryServer(t, oneVisibleAP)
	if _, errs, err := runCLI(t, "connect", "ide", "--client", "claude-code", "--write", "--yes"); err != nil {
		t.Fatal(errs)
	}
	out, errs, err := runCLI(t, "connect", "--check", "-o", "yaml")
	if err != nil || !strings.Contains(out, "state: current") || strings.Count(out, "action: unchanged") != 2 {
		t.Fatal(out, errs, err)
	}
	path := filepath.Join(home, ".claude", "settings.json")
	if err := os.WriteFile(path, []byte(claudeCompact), 0600); err != nil {
		t.Fatal(err)
	}
	out, errs, err = runCLI(t, "connect", "ide", "--check")
	if exitCodeOf(err) != exitConflict || !strings.Contains(out, "update") || !strings.Contains(out, "unchanged") {
		t.Fatal(out, errs, err)
	}
	assertNoMarkers(t, "drift", out+errs)
	if _, errs, err = runCLI(t, "connect", "--undo", "--client", "claude-code", "--yes"); err != nil {
		t.Fatal(errs)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("undo failed")
	}
}

func TestConnectNoGuessing(t *testing.T) {
	for _, list := range []string{
		`{"records":[]}`,
		`{"records":[{"id":"ide","endpoints":[]}],"next_cursor":"more"}`,
		`{"records":[{"id":"ide","endpoints":[]},{"id":"ide2","endpoints":[]}]}`,
		`{"records":[{"id":"-invalid","endpoints":[]}]}`,
		`{"records":[{"id":"ide"}]}`,
	} {
		t.Run(list, func(t *testing.T) {
			discoveryEnv(t)
			plans := discoveryServer(t, list)
			if _, _, err := runCLI(t, "connect", "--client", "claude-code", "--dry-run"); err == nil || plans.Load() != 0 {
				t.Fatalf("auto-selected: %v", err)
			}
		})
	}
	home := discoveryEnv(t)
	plans := discoveryServer(t, oneVisibleAP)
	if _, _, err := runCLI(t, "connect", "--dry-run"); exitCodeOf(err) != exitUsage {
		t.Fatalf("no client: %v", err)
	}
	for _, path := range []string{".claude.json", ".gemini/settings.json"} {
		p := filepath.Join(home, path)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"--dry-run"}, {"ide", "--write", "--yes"}, {"--client", "codex", "--write", "--yes"}, {"--write", "--check"}, {"--check", "--undo"}, {"--check", "--yes"}, {"--check", "--group", "test"}, {"--check", "--dry-run"}} {
		if _, _, err := runCLI(t, append([]string{"connect"}, args...)...); exitCodeOf(err) != exitUsage || plans.Load() != 0 {
			t.Fatalf("ambiguous or invalid %v: %v", args, err)
		}
	}
}

func TestConnectCheckDoesNotConfirmPrintOnlyPlan(t *testing.T) {
	discoveryEnv(t)
	url, _ := byStub(t)
	t.Setenv("AIPLEX_URL", url)
	out, errs, err := runCLI(t, "connect", "local", "--client", "branchyard", "--check", "-o", "json")
	if exitCodeOf(err) != exitConflict || !strings.Contains(out, `"state": "manual"`) || strings.Contains(out+errs, byPlanted) {
		t.Fatalf("manual: %s %s %v", out, errs, err)
	}
}

func TestConnectCheckBindsRequestToPrincipalTenantAndAccessPoint(t *testing.T) {
	discoveryEnv(t)
	const principal = "principal-1"
	const exchange = `{"tenant_id":"t","principal_id":"principal-1","request_id":"req-1","access_point_id":"ide","plane":"llmplex","source":"managed","status":"ok"}`
	for _, test := range []struct{ field, replacement, outcome string }{
		{"llmplex", "llmplex", "verified"},
		{"llmplex", "mcplex", "WRONG_PLANE"},
		{"managed", "reported", "EXCHANGE_NOT_MANAGED"},
		{"ide", "other", "WRONG_ACCESS_POINT"},
		{"ok", "denied", "EXCHANGE_NOT_COMPLETED"},
		{"req-1", "req-2", "EXCHANGE_NOT_FOUND"},
		{principal, "principal-2", "EXCHANGE_NOT_FOUND"},
		{`"t"`, `"tenant2"`, "EXCHANGE_NOT_FOUND"},
	} {
		t.Run(test.replacement, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					t.Errorf("unexpected request: %s", r.Method)
				}
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/v1/overview/access-points/ide/connect":
					fmt.Fprint(w, spConnectJSON)
				case "/api/v1/iam/whoami":
					fmt.Fprint(w, `{"tenant_id":"t","identity":{"principal_id":"principal-1"}}`)
				case "/api/v1/usage/records":
					q := r.URL.Query()
					if q.Get("principal_id") != principal || q.Get("request_id") != "req-1" {
						t.Errorf("unbounded request: %q", q)
					}
					fmt.Fprintf(w, `{"records":[%s]}`, strings.Replace(exchange, test.field, test.replacement, 1))
				default:
					t.Errorf("unexpected request: %s", r.URL.Path)
				}
			}))
			defer s.Close()
			t.Setenv("AIPLEX_URL", s.URL)
			if _, errs, err := runCLI(t, "connect", "ide", "--client", "claude-code", "--write", "--yes"); err != nil {
				t.Fatal(errs)
			}
			out, errs, err := runCLI(t, "connect", "ide", "--client", "claude-code", "--check", "--request-id", "req-1", "-o", "json")
			var report map[string]any
			if json.Unmarshal([]byte(out), &report) != nil || report["state"] != "current" || report["managed_request"] != test.outcome || report["process_identity"] != "unverified" || (err == nil) != (test.outcome == "verified") || strings.Contains(out, principal) {
				t.Fatalf("request check: %s %s %v", out, errs, err)
			}
		})
	}
}

func TestConnectRefusesMismatchedPlanAndOutputFailure(t *testing.T) {
	home := discoveryEnv(t)
	t.Setenv("AIPLEX_URL", connectStub(t))
	if _, _, err := runCLI(t, "connect", "other", "--client", "codex", "--write", "--yes"); err == nil {
		t.Fatal("different access point accepted")
	}
	cmd := newRootCmd()
	reader, writer := io.Pipe()
	_ = reader.Close()
	defer writer.Close()
	cmd.SetOut(writer)
	cmd.SetArgs([]string{"connect", "local", "--client", "codex", "--write", "--yes"})
	if err := cmd.Execute(); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("closed pipe: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".codex", "config.toml")); !os.IsNotExist(err) {
		t.Errorf("write despite preview failure: %v", err)
	}
}

func TestConnectDiscoveryPreservesOneShotContextAndDoesNotRefresh(t *testing.T) {
	discoveryEnv(t)
	discoveryServer(t, oneVisibleAP)
	url := os.Getenv("AIPLEX_URL")
	doctorStoredHome(t, url, storedCreds(`,"expires_at":"2000-01-01T00:00:00Z","refresh_token":"`+doctorRefreshToken+`"`))
	before, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), ".aiplex", "credentials.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"--context", "c", "connect"}, {"--url", url, "connect"}, {"connect", "ide", "--client", "claude-code", "--dry-run"}} {
		out, errs, err := runCLI(t, args...)
		assertNoDoctorSecrets(t, out+errs)
		if err != nil || (args[0] != "connect" && !strings.Contains(out, "aiplex "+args[0]+" "+args[1]+" connect")) {
			t.Fatal(out, errs, err)
		}
	}
	after, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), ".aiplex", "credentials.json"))
	if err != nil || string(before) != string(after) {
		t.Fatalf("read-only operation changed credentials: %v", err)
	}
}
