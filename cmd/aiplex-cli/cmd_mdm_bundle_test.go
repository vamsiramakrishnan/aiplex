package main

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/mdm"
)

const mdmBundleTestToken = "test-token-value-0123456789"

// mdmBundleAPI fakes the three reads the bundle makes: the visible access
// point list, one access point, and the connect profile of one client.
func mdmBundleAPI(t *testing.T, visible []string, served map[string]bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer "+mdmBundleTestToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":"UNAUTHENTICATED","message":"sign in"}`))
			return
		}
		path := r.URL.Path
		switch {
		case r.Method == http.MethodGet && path == "/api/v1/access-points/":
			records := make([]map[string]any, 0, len(visible))
			for _, id := range visible {
				records = append(records, map[string]any{"id": id, "display_name": strings.ToUpper(id), "endpoints": []map[string]string{{"kind": "anthropic", "url": "/ap/" + id + "/anthropic"}}})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"records": records})
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/api/v1/access-points/"):
			id := strings.TrimPrefix(path, "/api/v1/access-points/")
			if !slices.Contains(visible, id) {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"code":"NOT_FOUND","message":"access point not found"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "display_name": strings.ToUpper(id), "endpoints": []map[string]string{{"kind": "anthropic", "url": "/ap/" + id + "/anthropic"}}})
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/api/v1/overview/access-points/") && strings.HasSuffix(path, "/connect"):
			client := r.URL.Query().Get("client")
			if !served[client] {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"code":"CLIENT_NOT_APPLICABLE","message":"client ` + client + ` speaks openai-responses, but this access point offers anthropic-messages"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_point_id": strings.TrimSuffix(strings.TrimPrefix(path, "/api/v1/overview/access-points/"), "/connect"),
				"client":          client,
				"endpoints":       []map[string]any{{"protocol": "anthropic-messages", "transport": "http", "url": "/ap/x/anthropic", "models": []string{"m"}}},
				"models":          []map[string]any{{"name": "m"}},
				"auth":            map[string]any{},
				"snippets":        []any{},
				"notes":           []string{},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"NOT_FOUND","message":"not found"}`))
		}
	}))
	t.Cleanup(srv.Close)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AIPLEX_URL", srv.URL)
	t.Setenv("AIPLEX_TOKEN", mdmBundleTestToken)
	t.Setenv("AIPLEX_ENTERPRISE_CONFIG", filepath.Join(home, "absent.json"))
	return srv
}

var mdmBundleServed = map[string]bool{mdm.ClientClaudeCode: true, mdm.ClientGeminiCLI: true, mdm.ClientAntigravity: true}

func TestMDMBundleWritesEveryOSWithoutSecrets(t *testing.T) {
	mdmBundleAPI(t, []string{"eng", "ops"}, mdmBundleServed)
	out := filepath.Join(t.TempDir(), "bundle")
	stdout, stderr, code := gpRun(t, "mdm", "bundle", "--access-point", "eng", "--out", out)
	if code != exitOK {
		t.Fatalf("mdm bundle failed: code=%d stderr=%s stdout=%s", code, stderr, stdout)
	}
	for _, want := range []string{
		"README.txt",
		"macos/mdm/jamf-aiplex-eng.mobileconfig",
		"macos/mdm/deploy-eng-macos.sh",
		"macos/enrollment.json",
		"macos/managed/claude-code-managed-settings.json",
		"windows/mdm/intune-policy-eng-windows.json",
		"windows/mdm/intune-remediate-eng.ps1",
		"windows/mdm/intune-detect-eng.ps1",
		"windows/enrollment.json",
		"linux/mdm/deploy-eng-linux.sh",
		"linux/managed/antigravity-admin-settings.json",
		"linux/managed/gemini-cli-settings.json",
		"linux/enrollment.json",
	} {
		if _, err := os.Stat(filepath.Join(out, filepath.FromSlash(want))); err != nil {
			t.Errorf("bundle is missing %s: %v", want, err)
		}
	}
	// Codex is not served by this access point, so the default set drops it.
	if _, err := os.Stat(filepath.Join(out, "linux", "managed", "codex-requirements.toml")); err == nil {
		t.Error("bundle includes a harness the access point does not serve")
	}
	err := filepath.WalkDir(out, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(raw), mdmBundleTestToken) || jwtLike.Match(raw) {
			t.Errorf("%s contains a credential value", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	settings, err := os.ReadFile(filepath.Join(out, "linux", "managed", "claude-code-managed-settings.json"))
	if err != nil || !strings.Contains(string(settings), "/ap/eng") || !strings.Contains(string(settings), "auth print-token") {
		t.Fatalf("Claude Code settings do not point at the access point and token helper: %v\n%s", err, settings)
	}
	readme, err := os.ReadFile(filepath.Join(out, "README.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"canary", "install.sh", "--prefix /opt/aiplex", "mdm verify --bundle enrollment.json", "mdm verify-user", "Left out codex", "does\nnot serve managed harness settings at a URL"} {
		if !strings.Contains(string(readme), want) {
			t.Errorf("README.txt is missing %q", want)
		}
	}
	// A second run must not mix with the first bundle.
	if _, stderr, code := gpRun(t, "mdm", "bundle", "--access-point", "eng", "--out", out); code != exitUsage || !strings.Contains(stderr, "not empty") {
		t.Fatalf("reusing a bundle directory: code=%d stderr=%s", code, stderr)
	}
}

func TestMDMBundleUsesTheOnlyVisibleAccessPoint(t *testing.T) {
	mdmBundleAPI(t, []string{"solo"}, mdmBundleServed)
	out := filepath.Join(t.TempDir(), "b")
	stdout, stderr, code := gpRun(t, "mdm", "bundle", "--out", out, "--os", "linux", "-o", "json")
	if code != exitOK {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	var s mdmBundleSummary
	if err := json.Unmarshal([]byte(stdout), &s); err != nil {
		t.Fatalf("summary: %v\n%s", err, stdout)
	}
	if s.AccessPointID != "solo" || !strings.Contains(s.AccessPointBy, "only access point") || len(s.OSes) != 1 {
		t.Fatalf("summary = %+v", s)
	}
}

func TestMDMBundleWithoutAccessPointListsVisibleOnes(t *testing.T) {
	mdmBundleAPI(t, []string{"eng", "ops"}, mdmBundleServed)
	out := filepath.Join(t.TempDir(), "b")
	_, stderr, code := gpRun(t, "mdm", "bundle", "--out", out)
	if code != exitUsage || !strings.Contains(stderr, "eng (ENG)") || !strings.Contains(stderr, "ops (OPS)") || !strings.Contains(stderr, "--access-point") {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("a failed resolution created the bundle directory")
	}
}

func TestMDMBundleRejectsMissingAccessPoint(t *testing.T) {
	mdmBundleAPI(t, []string{"eng"}, mdmBundleServed)
	_, stderr, code := gpRun(t, "mdm", "bundle", "--access-point", "default", "--out", filepath.Join(t.TempDir(), "b"))
	if code != exitNotFound || !strings.Contains(stderr, `"default" does not exist`) || !strings.Contains(stderr, "eng (ENG)") {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
}

func TestMDMBundleFailsForANamedHarnessTheAccessPointCannotServe(t *testing.T) {
	mdmBundleAPI(t, []string{"eng"}, mdmBundleServed)
	_, stderr, code := gpRun(t, "mdm", "bundle", "--access-point", "eng", "--clients", "claude-code,codex", "--out", filepath.Join(t.TempDir(), "b"))
	if code != exitUsage || !strings.Contains(stderr, "cannot serve codex") {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
}

func TestMDMBundleNeedsAContext(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AIPLEX_URL", "")
	t.Setenv("AIPLEX_TOKEN", "")
	t.Setenv("AIPLEX_ENTERPRISE_CONFIG", filepath.Join(home, "absent.json"))
	_, stderr, code := gpRun(t, "mdm", "bundle", "--access-point", "eng", "--out", filepath.Join(home, "b"))
	if code != exitUsage || !strings.Contains(stderr, "no context is selected") {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
}

func TestMDMExportNoLongerDefaultsTheAccessPoint(t *testing.T) {
	mdmBundleAPI(t, []string{"eng", "ops"}, mdmBundleServed)
	_, stderr, code := gpRun(t, "mdm", "export", "--target", "files", "--os", "linux", "--clients", "claude-code", "-o", "json")
	if code != exitUsage || !strings.Contains(stderr, "eng (ENG), ops (OPS)") || strings.Contains(stderr, "/ap/default") {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	flag := mdmExportCmd().Flags().Lookup("access-point")
	if flag == nil || flag.DefValue != "" {
		t.Fatalf("--access-point default = %q, want none", flag.DefValue)
	}
}

func TestMDMExportUsesTheOnlyVisibleAccessPoint(t *testing.T) {
	mdmBundleAPI(t, []string{"solo"}, mdmBundleServed)
	stdout, stderr, code := gpRun(t, "mdm", "export", "--target", "files", "--os", "linux", "--clients", "claude-code", "-o", "json")
	if code != exitOK {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	var b mdm.Bundle
	if err := json.Unmarshal([]byte(stdout), &b); err != nil || b.AccessPointID != "solo" {
		t.Fatalf("bundle access point = %q err=%v", b.AccessPointID, err)
	}
}

func TestMDMExportWithoutContextOrAccessPointFails(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AIPLEX_URL", "")
	t.Setenv("AIPLEX_TOKEN", "")
	t.Setenv("AIPLEX_ENTERPRISE_CONFIG", filepath.Join(home, "absent.json"))
	_, stderr, code := gpRun(t, "mdm", "export", "--target", "files", "--os", "linux", "--base-url", "https://ai.example.com", "--clients", "claude-code")
	if code != exitUsage || !strings.Contains(stderr, "no access point given") {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
}

func TestMDMArtifactSecretCheck(t *testing.T) {
	if err := checkMDMArtifactsHoldNoSecrets([]mdm.Artifact{{Path: "a.json", Content: `{"apiKeyHelper":"aiplex auth print-token"}`}}, mdmBundleTestToken); err != nil {
		t.Fatalf("clean artifact refused: %v", err)
	}
	for _, content := range []string{"key=" + mdmBundleTestToken, "Bearer eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJkZXYifQ.c2lnbmF0dXJlLXZhbHVl"} {
		err := checkMDMArtifactsHoldNoSecrets([]mdm.Artifact{{Path: "a.json", Content: content}}, mdmBundleTestToken)
		if err == nil || strings.Contains(err.Error(), mdmBundleTestToken) || strings.Contains(err.Error(), "eyJ") {
			t.Fatalf("credential not refused, or echoed: %v", err)
		}
	}
}
