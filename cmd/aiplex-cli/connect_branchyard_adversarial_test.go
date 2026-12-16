package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRepro_ConnectUndoWithFileFlag_SilentlyClobbersDifferentBackupFile proves
// that `aiplex connect --undo --client branchyard --file <repoA>` undoes ONLY
// `<repoA>/branchyard.toml` (never clobbering `<repoB>/branchyard.toml`) and
// refuses write-only / machine-output flags when `--undo` is passed.
func TestRepro_ConnectUndoWithFileFlag_SilentlyClobbersDifferentBackupFile(t *testing.T) {
	home := byEnv(t)
	url, _ := byStub(t)
	t.Setenv("AIPLEX_URL", url)

	repoA := filepath.Join(home, "repoA", "branchyard.toml")
	repoB := filepath.Join(home, "repoB", "branchyard.toml")
	if err := os.MkdirAll(filepath.Dir(repoA), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(repoB), 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Create repoA/branchyard.toml via --write --file repoA
	if _, errs, err := runCLI(t, "connect", "local", "--client", "branchyard", "--write", "--yes", "--file", repoA); err != nil {
		t.Fatalf("write repoA failed: %v\n%s", err, errs)
	}
	// 2. Create repoB/branchyard.toml via --write --yes --file repoB
	if _, errs, err := runCLI(t, "connect", "local", "--client", "branchyard", "--write", "--yes", "--file", repoB); err != nil {
		t.Fatalf("write repoB failed: %v\n%s", err, errs)
	}
	repoBBeforeUndo, err := os.ReadFile(repoB)
	if err != nil {
		t.Fatal(err)
	}

	// 3. Explicitly undo repoA with --file repoA: repoA is undone, repoB stays intact.
	if _, errs, err := runCLI(t, "connect", "--undo", "--client", "branchyard", "--file", repoA, "--yes"); err != nil {
		t.Fatalf("connect --undo --file %s failed: %v\n%s", repoA, err, errs)
	}
	repoBData, repoBErr := os.ReadFile(repoB)
	if repoBErr != nil || string(repoBData) != string(repoBBeforeUndo) {
		t.Fatalf("connect --undo --file %s clobbered/deleted unrelated %s (stat err=%v)", repoA, repoB, repoBErr)
	}
	if _, statErr := os.Stat(repoA); !os.IsNotExist(statErr) {
		t.Fatalf("connect --undo --file %s exited 0 without undoing %s", repoA, repoA)
	}

	// 4. Write-only / connect-only flags must be rejected with usage error (exit 2) when --undo is passed.
	for _, badArgs := range [][]string{
		{"connect", "--undo", "--client", "branchyard", "--auth", "key"},
		{"connect", "--undo", "--client", "branchyard", "--audience", "dev"},
		{"connect", "--undo", "--client", "branchyard", "--with-skills"},
		{"connect", "--undo", "--client", "claude-code", "--model", "m"},
		{"connect", "--undo", "--client", "claude-code", "--token-helper"},
		{"connect", "--undo", "--client", "claude-code", "--with-telemetry", "aiplex"},
		{"connect", "--undo", "--client", "claude-code", "--telemetry-protocol", "http"},
		{"connect", "--undo", "--client", "claude-code", "-o", "json"},
		{"connect", "--undo", "--client", "claude-code", "-o", "yaml"},
		{"connect", "--undo", "--client", "claude-code", "--file", repoB},
	} {
		if _, _, flagErr := runCLI(t, badArgs...); flagErr == nil || exitCodeOf(flagErr) != exitUsage {
			t.Fatalf("%v: expected usage error (exit %d), got %v (exit %d)", badArgs, exitUsage, flagErr, exitCodeOf(flagErr))
		}
	}
}

// TestRepro_ConnectWriteDiff_LeaksPastedBackendKeyOnStdout proves end-to-end
// on the CLI that `aiplex connect local --client branchyard --write --dry-run`
// redacts a pasted non-sk token (such as AIPlex's own tok-... format <32 chars)
// from `[models.backends.<name>] key = "..."` on stdout/stderr.
func TestRepro_ConnectWriteDiff_LeaksPastedBackendKeyOnStdout(t *testing.T) {
	home := byEnv(t)
	url, _ := byStub(t)
	t.Setenv("AIPLEX_URL", url)

	pasted := "tok-LIVE-0123456789-secret"
	yard := filepath.Join(home, "branchyard.toml")
	content := strings.Join([]string{
		"[models.backends.aiplex-local-anthropic]",
		`api = "anthropic"`,
		`url = "https://aiplex.example.com/ap/local"`,
		`key = "` + pasted + `"`,
		`control_plane = "aiplex"`,
		"",
	}, "\n")
	if err := os.WriteFile(yard, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	out, errs, err := runCLI(t, "connect", "local", "--client", "branchyard", "--write", "--dry-run", "--file", yard)
	if err != nil {
		t.Fatalf("dry-run failed: %v\n%s", err, errs)
	}
	if strings.Contains(out+errs, pasted) {
		t.Fatalf("CLI --write --dry-run leaked pasted backend key %q on stdout/stderr:\n%s", pasted, out+errs)
	}
}

// TestSafe_CLIConnectBranchyardModeSwitchingUserRoutesAndUndo verifies safe
// end-to-end CLI behavior across single-protocol APs, mode switching, user
// route/table preservation, malformed TOML refusal, and --undo.
func TestSafe_CLIConnectBranchyardModeSwitchingUserRoutesAndUndo(t *testing.T) {
	home := byEnv(t)

	// 1. Single-protocol google-genai only AP works in both print and --write modes.
	genaiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"access_point_id":"gem","client":"generic","base_urls":{"genai":"https://aiplex.example.com/ap/gem"},
"models":[{"name":"gemini-2.5-pro","protocols":["google-genai"]}],
"endpoints":[],"auth":{"scheme":"bearer","header":"Authorization: Bearer $AIPLEX_TOKEN","token_env":"AIPLEX_TOKEN","steps":[]},"snippets":[],"notes":[]}`))
	}))
	defer genaiSrv.Close()
	t.Setenv("AIPLEX_URL", genaiSrv.URL)

	printOut, printErrs, err := runCLI(t, "connect", "gem", "--client", "branchyard")
	if err != nil {
		t.Fatalf("print gem: %v\n%s", err, printErrs)
	}
	if !strings.Contains(printOut, "[models.backends.aiplex-gem-genai]") || strings.Contains(printOut, "-openai") || strings.Contains(printOut, "-anthropic") {
		t.Fatalf("unexpected single-protocol print output:\n%s", printOut)
	}

	// 2. Mode switching + user tables + undo on newly created --file, then on pre-existing file.
	createdYard := filepath.Join(home, "new-branchyard.toml")
	if _, errs, err := runCLI(t, "connect", "gem", "--client", "branchyard", "--write", "--yes", "--file", createdYard); err != nil {
		t.Fatalf("write new file: %v\n%s", err, errs)
	}
	if _, errs, err := runCLI(t, "connect", "--undo", "--client", "branchyard", "--yes"); err != nil {
		t.Fatalf("undo new file: %v\n%s", err, errs)
	}
	if _, statErr := os.Stat(createdYard); !os.IsNotExist(statErr) {
		t.Fatalf("expected --undo to remove newly created %s", createdYard)
	}

	// Pre-existing file with user backend, route, and budget.
	existingYard := filepath.Join(home, "branchyard.toml")
	orig := strings.Join([]string{
		"version = 1",
		"",
		"[secrets]",
		`OPENAI_API_KEY = "OPENAI_API_KEY"`,
		"",
		"[models.budget]",
		"daily_usd = 10.0",
		"",
		"[models.backends.my_direct_openai]",
		`api = "openai"`,
		`key = "OPENAI_API_KEY"`,
		"",
		"[[models.routes]]",
		`model = "o4-mini"`,
		`backends = ["my_direct_openai"]`,
		"",
	}, "\n")
	if err := os.WriteFile(existingYard, []byte(orig), 0o640); err != nil {
		t.Fatal(err)
	}

	// Write static key -> switch to --token-helper --with-telemetry aiplex -> switch back to static key.
	if _, errs, err := runCLI(t, "connect", "gem", "--client", "branchyard", "--write", "--yes", "--file", existingYard); err != nil {
		t.Fatalf("write static: %v\n%s", err, errs)
	}
	if _, errs, err := runCLI(t, "connect", "gem", "--client", "branchyard", "--write", "--token-helper", "--with-telemetry", "aiplex", "--yes", "--file", existingYard); err != nil {
		t.Fatalf("write token-helper: %v\n%s", err, errs)
	}
	midBytes, _ := os.ReadFile(existingYard)
	mid := string(midBytes)
	if strings.Contains(mid, `key = "aiplex"`) || !strings.Contains(mid, `auth = "token-proxy"`) || !strings.Contains(mid, "daily_usd = 10.0") {
		t.Fatalf("unexpected token-helper merge state:\n%s", mid)
	}
	if _, errs, err := runCLI(t, "connect", "gem", "--client", "branchyard", "--write", "--yes", "--file", existingYard); err != nil {
		t.Fatalf("switch back to static: %v\n%s", err, errs)
	}
	backBytes, _ := os.ReadFile(existingYard)
	back := string(backBytes)
	if strings.Contains(back, `auth = "token-proxy"`) || strings.Contains(back, "token_proxy") || !strings.Contains(back, `key = "aiplex"`) {
		t.Fatalf("stale token-proxy fields remained after switching back:\n%s", back)
	}

	// Malformed TOML is refused fail-closed without touching disk.
	badYard := filepath.Join(home, "bad.toml")
	badContent := "[models]\nroutes = [invalid\n"
	if err := os.WriteFile(badYard, []byte(badContent), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runCLI(t, "connect", "gem", "--client", "branchyard", "--write", "--yes", "--file", badYard); err == nil {
		t.Fatal("expected malformed TOML to fail closed")
	}
	if gotBad, _ := os.ReadFile(badYard); string(gotBad) != badContent {
		t.Fatalf("malformed TOML was modified:\n%s", gotBad)
	}
}

// TestRepro_ConnectBranchyardTokenHelper_DropsExplicitContextFlag proves that
// when a user has multiple AIPlex CLI contexts and runs
// `aiplex --context staging connect local --client branchyard --write --token-helper`,
// `context = "staging"` is emitted inside `token_proxy = { ... }`.
func TestRepro_ConnectBranchyardTokenHelper_DropsExplicitContextFlag(t *testing.T) {
	home := byEnv(t)
	t.Setenv("AIPLEX_TOKEN", "")
	t.Setenv("AIPLEX_URL", "")

	prodSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "wrong server (prod)", http.StatusTeapot)
	}))
	defer prodSrv.Close()
	stagingURL, _ := byStub(t)

	if _, errs, err := runCLI(t, "config", "set-context", "prod", "--url", prodSrv.URL); err != nil {
		t.Fatalf("set-context prod: %v\n%s", err, errs)
	}
	if _, errs, err := runCLI(t, "config", "set-context", "staging", "--url", stagingURL); err != nil {
		t.Fatalf("set-context staging: %v\n%s", err, errs)
	}
	if _, errs, err := runCLI(t, "config", "use-context", "prod"); err != nil {
		t.Fatalf("use-context prod: %v\n%s", err, errs)
	}
	credsDir := filepath.Join(home, ".aiplex")
	if err := os.MkdirAll(credsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	credsJSON := `{"tokens":{"prod":{"access_token":"tok-prod-123"},"staging":{"access_token":"tok-staging-456"}}}`
	if err := os.WriteFile(filepath.Join(credsDir, "credentials.json"), []byte(credsJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	yard := filepath.Join(home, "branchyard.toml")
	if _, errs, err := runCLI(t, "--context", "staging", "connect", "local", "--client", "branchyard", "--write", "--token-helper", "--yes", "--file", yard); err != nil {
		t.Fatalf("connect --context staging: %v\n%s", err, errs)
	}
	gotBytes, err := os.ReadFile(yard)
	if err != nil {
		t.Fatal(err)
	}
	got := string(gotBytes)
	if !strings.Contains(got, `context = "staging"`) {
		t.Fatalf("--context staging was dropped from token_proxy config:\n%s", got)
	}
}
