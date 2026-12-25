package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/cliconfig"
)

func runConfigCheck(t *testing.T, wantOK bool, flags ...string) configCheck {
	t.Helper()
	oldOutput, oldContext := output, contextFlag
	t.Cleanup(func() { output, contextFlag = oldOutput, oldContext })
	out, errs, err := runCLI(t, append([]string{"config", "check", "-o", "json"}, flags...)...)
	assertNoDoctorSecrets(t, out+errs)
	var report configCheck
	if json.Unmarshal([]byte(out), &report) != nil || (err == nil) != wantOK || report.OK != wantOK || report.Next == "" || (len(report.Problems) == 0) != wantOK {
		t.Fatalf("config check = %s, %q, %v", out, errs, err)
	}
	if err != nil && explain(nil, nil, err).code != exitUsage {
		t.Fatalf("wanted usage error, got %v", err)
	}
	return report
}

func TestConfigCheckPropagatesOutputErrors(t *testing.T) {
	old := output
	t.Cleanup(func() { output = old })
	for _, format := range []string{"text", "json", "yaml"} {
		output = format
		reader, writer := io.Pipe()
		_ = reader.Close()
		err := (configCheck{Next: "aiplex doctor --client"}).write(writer)
		_ = writer.Close()
		if err == nil {
			t.Errorf("%s output silently succeeded on a closed pipe", format)
		}
	}
}

func TestConfigCheckFreshAndManagedHomesAreReadOnly(t *testing.T) {
	doctorStoredHome(t, "https://remote.example", storedCreds(""))
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	r := runConfigCheck(t, false)
	if r.URL != defaultAPIURL || r.URLSource != "default" || !strings.Contains(r.Next, "aiplex dev") {
		t.Fatalf("fresh home: %+v", r)
	}
	managed := filepath.Join(home, "managed.json")
	t.Setenv(cliconfig.EnvEnterpriseConfig, managed)
	if err := os.WriteFile(managed, []byte(`{"contexts":{"corp":{"url":"https://ai.example"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIPLEX_CONTEXT", "corp")
	r = runConfigCheck(t, true)
	if !r.Managed || r.ContextSource != "AIPLEX_CONTEXT" || r.URLSource != "context corp" || r.TokenSource != "" || !strings.Contains(r.Next, "login --context corp") {
		t.Fatalf("managed target: %+v", r)
	}
	t.Setenv("AIPLEX_CONTEXT", "missing")
	r = runConfigCheck(t, false)
	if !strings.Contains(r.Next, "unset AIPLEX_CONTEXT") {
		t.Fatalf("missing context: %+v", r)
	}
	if _, err := os.Stat(filepath.Join(home, ".aiplex")); !os.IsNotExist(err) {
		t.Fatalf("check touched profile: %v", err)
	}
}

func TestConfigCheckSourcesAndStoredCredentialIsolation(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { requests.Add(1); w.WriteHeader(500) }))
	defer server.Close()
	creds := storedCreds(`,"expires_at":"2020-01-01T00:00:00Z","refresh_token":"` + doctorRefreshToken + `"`)
	doctorStoredHome(t, server.URL+"/alpha", creds)
	r := runConfigCheck(t, true, "--context", "c")
	if r.URL != server.URL+"/alpha" || r.ContextSource != "--context" || r.TokenSource != "context c" || r.RecordedExpiry != "2020-01-01T00:00:00Z" {
		t.Fatalf("stored target: %+v", r)
	}
	r = runConfigCheck(t, true, "--url", server.URL+"/alpha/")
	if r.URLSource != "--url" || r.TokenSource != "context c" {
		t.Fatalf("identical override: %+v", r)
	}
	t.Setenv("AIPLEX_URL", server.URL+"/beta")
	r = runConfigCheck(t, false)
	if r.URLSource != "AIPLEX_URL" || r.TokenSource != "" || r.RecordedExpiry != "" || !strings.Contains(r.Next, "unset AIPLEX_URL") {
		t.Fatalf("different deployment: %+v", r)
	}
	if resolveTarget().Token != "" {
		t.Fatal("stored bearer selected after switching deployment")
	}
	if _, err := tokenHelperContext(resolveTargetOpts(false)); err == nil {
		t.Fatal("generated a token helper for a different deployment")
	}
	f := storedTokenFetcher{targetBaseURL: server.URL + "/beta"}
	if _, _, err := f.fetch(t.Context(), false); err == nil {
		t.Fatal("proxy accepted a different deployment")
	}
	t.Setenv("AIPLEX_TOKEN", doctorStoredToken)
	r = runConfigCheck(t, true)
	if r.TokenSource != "AIPLEX_TOKEN" || r.RecordedExpiry != "" {
		t.Fatalf("explicit token: %+v", r)
	}
	r = runConfigCheck(t, true, "--token", doctorRefreshedToken, "--url", server.URL)
	if r.TokenSource != "--token" || r.URLSource != "--url" {
		t.Fatalf("flag priority: %+v", r)
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("offline check or mismatched target made %d requests", n)
	}
	stored, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), ".aiplex", "credentials.json"))
	if err != nil || string(stored) != creds {
		t.Fatalf("credentials rewritten: %v", err)
	}
}

func TestConfigCheckInvalidInputsAndRedaction(t *testing.T) {
	doctorStoredHome(t, "https://api.example", storedCreds(""))
	for _, bad := range []string{"", "api.example", "http://remote.example", "https://api.example:65536", "https://api.example:0", "https://api.example/?", "https://api.example#", "https://user:" + doctorStoredToken + "@api.example", "https://api.example/?key=" + doctorStoredToken} {
		out, errs, err := runCLI(t, "config", "set-context", "other", "--url", bad)
		assertNoDoctorSecrets(t, out+errs)
		if err == nil || explain(nil, nil, err).code != exitUsage {
			t.Fatalf("invalid --url accepted: %q", bad)
		}
	}
	if cfg, err := cliconfig.Load(); err != nil || cfg.CurrentContext != "c" || len(cfg.Contexts) != 1 {
		t.Fatalf("failed update changed config: %v", err)
	}
	r := runConfigCheck(t, false, "--url", "https://example.org?token="+doctorStoredToken)
	if r.URL != "" {
		t.Fatal("invalid URL was printed")
	}
	out, errs, err := runCLI(t, "config", "check", "-o", "yaml")
	assertNoDoctorSecrets(t, out+errs)
	if err != nil || !strings.Contains(out, "token_source: context c") {
		t.Fatalf("YAML: %q, %v", out, err)
	}
	for _, file := range []string{"credentials.json", "config.json"} {
		if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), ".aiplex", file), []byte(doctorStoredToken), 0600); err != nil {
			t.Fatal(err)
		}
		r = runConfigCheck(t, false)
		if !strings.Contains(r.Next, file) {
			t.Fatalf("bad %s: %+v", file, r)
		}
	}
}

func TestConfigSetContextRejectsRetargetingUntilLogout(t *testing.T) {
	doctorStoredHome(t, "https://api.example", storedCreds(""))
	for _, args := range [][]string{
		{"config", "set-context", "c", "--project", "test", "--domain", "api.example", "--url", "https://api.example/"},
		{"config", "set-context", "c", "--domain="},
	} {
		if _, _, err := runCLI(t, args...); err != nil {
			t.Fatal(err)
		}
	}
	change := []string{"config", "set-context", "c", "--url", "https://other.example/new/"}
	if _, _, err := runCLI(t, change...); err == nil || explain(nil, nil, err).code != exitConflict {
		t.Fatalf("expected conflict: %v", err)
	}
	if resolveTargetOpts(false).Token != doctorStoredToken {
		t.Fatal("failed update dropped credentials")
	}
	if _, _, err := runCLI(t, "logout"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runCLI(t, change...); err != nil {
		t.Fatal(err)
	}
	cfg, err := cliconfig.Load()
	if err != nil {
		t.Fatal(err)
	}
	got := cfg.Contexts["c"]
	if got.URL != "https://other.example/new" || got.Project != "test" || got.Domain != "" || resolveTargetOpts(false).Token != "" {
		t.Fatalf("wrong context: %+v", got)
	}
}

func TestDoctorRejectsFailedOrRedirectedHealthResponses(t *testing.T) {
	for _, status := range []int{http.StatusFound, http.StatusNotFound, http.StatusServiceUnavailable} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var followed atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/healthz":
					if r.Header.Get("Authorization") != "" {
						t.Error("health request carried a bearer")
					}
					w.Header().Set("Location", "/elsewhere")
					w.WriteHeader(status)
				case "/elsewhere":
					followed.Store(true)
				case "/api/v1/iam/whoami":
					fmt.Fprint(w, `{"identity":{"subject":"test"},"roles":["viewer"]}`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			doctorStoredHome(t, server.URL, storedCreds(""))
			_, all, err := runDoctor(t)
			assertNoDoctorSecrets(t, all)
			if err == nil || followed.Load() || strings.Contains(all, "API healthy") || !strings.Contains(all, fmt.Sprintf("HTTP %d", status)) {
				t.Fatalf("incorrect doctor result: %v\n%s", err, all)
			}
		})
	}
}

func TestLoginUsesRequestedContextAndReportsDeviceFailure(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	doctorStoredHome(t, server.URL, storedCreds(""))
	if _, _, err := runCLI(t, "config", "set-context", "other", "--url", server.URL+"/other"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIPLEX_CONTEXT", "c")
	if _, _, err := runCLI(t, "login", "--token", doctorRefreshedToken); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runCLI(t, "login", "--context", "other", "--token", doctorStoredToken); err != nil {
		t.Fatal(err)
	}
	out, errs, err := runCLI(t, "login", "--device")
	assertNoDoctorSecrets(t, out+errs)
	if err == nil || explain(nil, nil, err).code != exitAuth {
		t.Fatalf("expected device sign-in failure, got %v", err)
	}
	creds, err := cliconfig.LoadCredentials()
	if err != nil {
		t.Fatal(err)
	}
	if creds.GetToken("c") == nil || creds.GetToken("c").AccessToken != doctorRefreshedToken || creds.GetToken("other") == nil || creds.GetToken("other").AccessToken != doctorStoredToken {
		t.Fatal("login wrote to the wrong context")
	}
}

func TestDeleteContextPreservesSelectionWhenCredentialsAreUnreadable(t *testing.T) {
	doctorStoredHome(t, "https://api.example", "not-json")
	if _, _, err := runCLI(t, "config", "delete-context", "c", "--yes"); err == nil {
		t.Fatal("reported successful deletion with unreadable credentials")
	}
	if cfg, err := cliconfig.Load(); err != nil || cfg.CurrentContext != "c" || cfg.Contexts["c"] == nil {
		t.Fatalf("lost context on failed delete: %v", err)
	}
}

type doctorClientTransport func(*http.Request) (*http.Response, error)

func (f doctorClientTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDoctorClientUsesOnlyHealthAndIdentity(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			doctorStoredHome(t, "https://work.example/api", storedCreds(""))
			t.Setenv("PATH", t.TempDir())
			previous := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = previous })
			var paths []string
			http.DefaultTransport = doctorClientTransport(func(req *http.Request) (*http.Response, error) {
				paths = append(paths, req.URL.Path)
				code, body := http.StatusOK, ""
				switch req.URL.Path {
				case "/api/healthz":
					if req.Header.Get("Authorization") != "" {
						t.Error("health probe carried credentials")
					}
				case "/api/api/v1/iam/whoami":
					if req.Header.Get("Authorization") != "Bearer "+doctorStoredToken {
						t.Error("missing context credentials")
					}
					code = status
					body = `{"identity":{"subject":"user"},"roles":["admin"]}`
				default:
					t.Fatalf("unexpected request to %s", req.URL.Path)
				}
				return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
			})
			root := newTestRootCmd(t)
			root.SetArgs([]string{"doctor", "--client"})
			out, err := captureStdout(t, root.Execute)
			assertNoDoctorSecrets(t, out)
			if len(paths) != 2 || strings.Contains(out, "No GCP project") || strings.Contains(out, "kubectl") || strings.Contains(out, "platform apply") {
				t.Fatalf("requests = %v\n%s", paths, out)
			}
			if status == 200 {
				if err != nil || !strings.Contains(out, "Authenticated as user") {
					t.Fatalf("%v\n%s", err, out)
				}
			} else if err == nil || explain(nil, nil, err).code != exitAuth {
				t.Fatalf("expected authentication error, got %v\n%s", err, out)
			}
		})
	}
}

func TestLoginTokenStdinPreservesCredentialsOnInvalidInput(t *testing.T) {
	doctorStoredHome(t, "https://test.invalid", storedCreds(""))
	run := func(input string, wantOK bool, extra ...string) {
		t.Helper()
		root := newTestRootCmd(t)
		var out strings.Builder
		root.SetIn(strings.NewReader(input))
		root.SetOut(&out)
		root.SetErr(&out)
		root.SetArgs(append([]string{"login", "--context", "c", "--token-stdin"}, extra...))
		err := root.Execute()
		assertNoDoctorSecrets(t, out.String()+fmt.Sprint(err))
		if (err == nil) != wantOK {
			t.Fatalf("unexpected login result with input length %d, success %t", len(input), err == nil)
		}
	}
	run(doctorRefreshedToken+"\r\n", true)
	for _, input := range []string{"", "\n", "Bearer " + doctorStoredToken, "a\nb", "a\x00b", strings.Repeat("a", (64<<10)+1)} {
		run(input, false)
	}
	run(doctorStoredToken, false, "--token", "conflict")
	run(doctorStoredToken, false, "--provider", "example")
	run(doctorStoredToken, false, "--device")
	creds, err := cliconfig.LoadCredentials()
	if err != nil || creds.GetToken("c") == nil || creds.GetToken("c").AccessToken != doctorRefreshedToken {
		t.Fatal("failed login overwrote the saved token")
	}
}
