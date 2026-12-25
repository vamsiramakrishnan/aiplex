package main

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/cliconfig"
)

// Secrets the doctor tests store; none of them may appear in doctor's output.
const (
	doctorStoredToken    = "doctor-stored-secret"
	doctorRefreshToken   = "doctor-refresh-secret"
	doctorRefreshedToken = "doctor-refreshed-secret"
)

// doctorStoredHome makes context "c" (pointing at url) current in a fresh HOME
// and stores creds as its credentials file. --url, --token, AIPLEX_URL and
// AIPLEX_TOKEN are cleared, so the stored token is the one doctor reads.
func doctorStoredHome(t *testing.T, url, creds string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("AIPLEX_URL", "")
	t.Setenv("AIPLEX_TOKEN", "")
	t.Setenv("AIPLEX_CONTEXT", "")
	t.Setenv(cliconfig.EnvEnterpriseConfig, filepath.Join(home, "no-enterprise-config.json"))
	oldURL, oldToken, oldOverride := apiURL, token, cliconfig.ContextOverride()
	apiURL, token = "", ""
	cliconfig.SetContextOverride("")
	t.Cleanup(func() {
		apiURL, token = oldURL, oldToken
		cliconfig.SetContextOverride(oldOverride)
	})
	dir := filepath.Join(home, ".aiplex")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	config := `{"current_context":"c","contexts":{"c":{"name":"c","url":"` + url + `"}}}`
	for name, body := range map[string]string{"config.json": config, "credentials.json": creds} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func storedCreds(fields string) string {
	return `{"tokens":{"c":{"access_token":"` + doctorStoredToken + `"` + fields + `}}}`
}

// runDoctor runs `aiplex doctor` through the root command and returns its
// standard output, split at the API Server check: before is what doctor says
// without asking the API.
func runDoctor(t *testing.T) (before, all string, err error) {
	t.Helper()
	root := newTestRootCmd(t)
	root.SetArgs([]string{"doctor"})
	root.SetErr(&strings.Builder{})
	all, err = captureStdout(t, root.Execute)
	before, _, found := strings.Cut(all, "\n[5/7] API Server\n")
	if !found {
		t.Fatalf("doctor did not reach the API Server check:\n%s", all)
	}
	return before, all, err
}

func assertNoDoctorSecrets(t *testing.T, out string) {
	t.Helper()
	for _, secret := range []string{doctorStoredToken, doctorRefreshToken, doctorRefreshedToken} {
		if strings.Contains(out, secret) {
			t.Errorf("doctor printed a token:\n%s", out)
		}
	}
}

// doctorAPI answers /healthz, exchanges doctorRefreshToken at /oauth2/token
// (counting the exchanges), and answers whoami only for the bearer accept.
func doctorAPI(t *testing.T, accept string) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var refreshes atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			w.WriteHeader(http.StatusOK)
		case "/oauth2/token":
			refreshes.Add(1)
			if r.FormValue("refresh_token") != doctorRefreshToken {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"` + doctorRefreshedToken + `","refresh_token":"` + doctorRefreshToken + `","token_type":"bearer"}`))
		case "/api/v1/iam/whoami":
			if r.Header.Get("Authorization") != "Bearer "+accept {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"code":"UNAUTHENTICATED","message":"no"}`))
				return
			}
			_, _ = w.Write([]byte(`{"identity":{"principal_id":"p","email":"dev@localhost","subject":"dev"},"roles":["admin"],"scopes":[],"group_scopes":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server, &refreshes
}

// A stored token that has expired, with no refresh token, is a warning with its
// expiry; doctor does not call it authenticated before asking the API.
func TestDoctorWarnsAboutAnExpiredStoredToken(t *testing.T) {
	server, refreshes := doctorAPI(t, doctorStoredToken)
	expired := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	doctorStoredHome(t, server.URL, storedCreds(`,"expires_at":"`+expired.Format(time.RFC3339)+`"`))

	before, all, _ := runDoctor(t)
	want := "[WARN] Token stored for context c: its recorded expiry " + expired.Format(time.RFC3339) + " (1h ago) has passed"
	if !strings.Contains(before, want) {
		t.Errorf("missing %q before the API check:\n%s", want, all)
	}
	// The API in this test is loopback, which doctor treats as `aiplex dev`.
	if !strings.Contains(before, "restart `aiplex dev`") {
		t.Errorf("no fix for a local developer token:\n%s", all)
	}
	if strings.Contains(before, "Authenticated") {
		t.Errorf("called authenticated before the API check:\n%s", all)
	}
	if n := refreshes.Load(); n != 0 {
		t.Errorf("refreshed %d times without a refresh token", n)
	}
	assertNoDoctorSecrets(t, all)
}

// A stored token within its recorded expiry is reported as stored and not yet
// verified; when the API cannot be reached nothing says authenticated.
func TestDoctorStoredTokenIsNotYetVerified(t *testing.T) {
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	expires := time.Now().Add(23*time.Hour + 30*time.Minute).UTC().Truncate(time.Second)
	doctorStoredHome(t, gone.URL, storedCreds(`,"expires_at":"`+expires.Format(time.RFC3339)+`"`))

	before, all, err := runDoctor(t)
	if err == nil {
		t.Errorf("doctor passed with the API unreachable:\n%s", all)
	}
	want := "[pass] Token stored for context c, recorded expiry " + expires.Format(time.RFC3339) + " (in 23h), not yet verified ([5/7] checks it with the API)"
	if !strings.Contains(before, want) {
		t.Errorf("missing %q before the API check:\n%s", want, all)
	}
	if strings.Contains(all, "[pass] Authenticated") {
		t.Errorf("called authenticated without the API:\n%s", all)
	}
	if !strings.Contains(all, "[FAIL] Identity check failed") {
		t.Errorf("the identity check did not fail:\n%s", all)
	}
	assertNoDoctorSecrets(t, all)
}

// An expired stored token with a refresh token is refreshed once, by the
// identity check; the configuration check reports the stored state.
func TestDoctorExpiredStoredTokenWithRefreshToken(t *testing.T) {
	server, refreshes := doctorAPI(t, doctorRefreshedToken)
	expired := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Second)
	doctorStoredHome(t, server.URL, storedCreds(`,"refresh_token":"`+doctorRefreshToken+`","expires_at":"`+expired.Format(time.RFC3339)+`"`))

	before, all, err := runDoctor(t)
	if err != nil {
		t.Fatalf("doctor failed: %v\n%s", err, all)
	}
	want := "[INFO] Token stored for context c: its recorded expiry " + expired.Format(time.RFC3339) + " (2h ago) has passed; a refresh token is stored, so the CLI will try to refresh it on its next request (the identity check in [5/7])"
	if !strings.Contains(before, want) {
		t.Errorf("missing %q before the API check:\n%s", want, all)
	}
	if strings.Contains(before, "Authenticated") || strings.Contains(before, "[WARN]") {
		t.Errorf("unexpected verdict before the API check:\n%s", all)
	}
	if !strings.Contains(all, "[pass] Authenticated as dev@localhost") {
		t.Errorf("the refreshed token was not verified:\n%s", all)
	}
	if n := refreshes.Load(); n != 1 {
		t.Errorf("refreshed %d times, want once", n)
	}
	assertNoDoctorSecrets(t, all)
}

// With no recorded expiry, or one that cannot be read, the expiry is unknown;
// an empty stored token is no token.
func TestDoctorStoredTokenExpiryUnknown(t *testing.T) {
	cases := []struct {
		name, creds, want string
	}{
		{"none recorded", storedCreds(``), "[pass] Token stored for context c, expiry unknown (none recorded), not yet verified"},
		{"unreadable", storedCreds(`,"expires_at":"tomorrow"`), "[pass] Token stored for context c, expiry unknown (the recorded expiry is not an RFC 3339 time), not yet verified"},
		{"empty token", `{"tokens":{"c":{"access_token":"","expires_at":"2999-01-01T00:00:00Z"}}}`, "[WARN] No token for this context"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server, _ := doctorAPI(t, doctorStoredToken)
			doctorStoredHome(t, server.URL, tc.creds)
			before, all, _ := runDoctor(t)
			if !strings.Contains(before, tc.want) {
				t.Errorf("missing %q before the API check:\n%s", tc.want, all)
			}
			if strings.Contains(before, "Authenticated") {
				t.Errorf("called authenticated before the API check:\n%s", all)
			}
			assertNoDoctorSecrets(t, all)
		})
	}
}

// A token from AIPLEX_TOKEN is named by its source and not yet verified.
func TestDoctorEnvironmentTokenIsNotYetVerified(t *testing.T) {
	server, _ := doctorAPI(t, doctorStoredToken)
	doctorStoredHome(t, server.URL, `{"tokens":{}}`)
	t.Setenv("AIPLEX_TOKEN", doctorStoredToken)

	before, all, err := runDoctor(t)
	if err != nil {
		t.Fatalf("doctor failed: %v\n%s", err, all)
	}
	if want := "[pass] Token from AIPLEX_TOKEN, not yet verified ([5/7] checks it with the API)"; !strings.Contains(before, want) {
		t.Errorf("missing %q before the API check:\n%s", want, all)
	}
	if strings.Contains(before, "Authenticated") {
		t.Errorf("called authenticated before the API check:\n%s", all)
	}
	if !strings.Contains(all, "[pass] Authenticated as dev@localhost") {
		t.Errorf("the API check did not verify the token:\n%s", all)
	}
	assertNoDoctorSecrets(t, all)
}

// For a deployed API, an expired stored token without a refresh token names
// aiplex login for its context; a far-past expiry prints its time once.
func TestStoredTokenCheckForADeployedAPI(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	entry := &cliconfig.TokenEntry{AccessToken: doctorStoredToken, ExpiresAt: "2026-12-04T11:00:00Z"}
	cases := []struct {
		name        string
		entry       *cliconfig.TokenEntry
		refreshable bool
		want        string
		warn        bool
	}{
		{"expired, no refresh", entry, false, "  [WARN] Token stored for context prod: its recorded expiry 2026-12-04T11:00:00Z (1h ago) has passed — run: aiplex login --context prod", true},
		{"expired, refreshable", entry, true, "  [INFO] Token stored for context prod: its recorded expiry 2026-12-04T11:00:00Z (1h ago) has passed; a refresh token is stored, so the CLI will try to refresh it on its next request (the identity check in [5/7])", false},
		{"long expired", &cliconfig.TokenEntry{AccessToken: doctorStoredToken, ExpiresAt: "2001-01-01T00:00:00Z"}, false, "  [WARN] Token stored for context prod: its recorded expiry 2001-01-01T00:00:00Z has passed — run: aiplex login --context prod", true},
		{"offset expiry", &cliconfig.TokenEntry{AccessToken: doctorStoredToken, ExpiresAt: "2026-12-04T14:00:00+01:00"}, false, "  [pass] Token stored for context prod, recorded expiry 2026-12-04T13:00:00Z (in 1h), not yet verified ([5/7] checks it with the API)", false},
		// The token's own exp passed an hour ago, but the CLI recorded 24 hours
		// at login: the CLI will not refresh it yet, so this is not a pass.
		{"own expiry passed", &cliconfig.TokenEntry{AccessToken: doctorJWT(now.Add(-time.Hour)), RefreshToken: "r", ExpiresAt: "2026-12-05T10:00:00Z"}, true, "  [WARN] Token stored for context prod: the token's own expiry 2026-12-04T11:00:00Z (1h ago) has passed (read without verifying it), and the CLI will not refresh it before its recorded expiry 2026-12-05T10:00:00Z (in 22h) — run: aiplex login --context prod", true},
		{"own expiry passed, none recorded", &cliconfig.TokenEntry{AccessToken: doctorJWT(now.Add(-time.Hour))}, false, "  [WARN] Token stored for context prod: the token's own expiry 2026-12-04T11:00:00Z (1h ago) has passed (read without verifying it), and the CLI does not refresh a token with no readable recorded expiry — run: aiplex login --context prod", true},
		{"own expiry in the future", &cliconfig.TokenEntry{AccessToken: doctorJWT(now.Add(time.Hour)), ExpiresAt: "2026-12-05T10:00:00Z"}, false, "  [pass] Token stored for context prod, recorded expiry 2026-12-05T10:00:00Z (in 22h), not yet verified ([5/7] checks it with the API)", false},
		{"own expiry passed, recorded expiry near", &cliconfig.TokenEntry{AccessToken: doctorJWT(now.Add(-time.Hour)), RefreshToken: "r", ExpiresAt: "2026-12-04T11:30:00Z"}, true, "  [INFO] Token stored for context prod: its recorded expiry 2026-12-04T11:30:00Z (30m ago) has passed; a refresh token is stored, so the CLI will try to refresh it on its next request (the identity check in [5/7])", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			line, warn := storedTokenCheck("prod", tc.entry, tc.refreshable, false, now)
			if line != tc.want || warn != tc.warn {
				t.Errorf("got (%q, %v)\nwant (%q, %v)", line, warn, tc.want, tc.warn)
			}
		})
	}
}

// doctorJWT is an unsigned JWT whose only claim is exp; doctor reads it
// without verifying it, as whoami does for display.
func doctorJWT(exp time.Time) string {
	claims := base64.RawURLEncoding.EncodeToString([]byte(`{"exp":` + strconv.FormatInt(exp.Unix(), 10) + `}`))
	return "eyJhbGciOiJub25lIn0." + claims + ".sig"
}

// A config.json whose current_context names no defined context (edited by
// hand) is reported as a failure; doctor used to panic on it.
func TestDoctorUndefinedCurrentContext(t *testing.T) {
	server, _ := doctorAPI(t, doctorStoredToken)
	doctorStoredHome(t, server.URL, storedCreds(``))
	home := os.Getenv("HOME")
	config := `{"current_context":"gone","contexts":{"c":{"name":"c","url":"` + server.URL + `"}}}`
	if err := os.WriteFile(filepath.Join(home, ".aiplex", "config.json"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	root := newTestRootCmd(t)
	root.SetArgs([]string{"doctor"})
	root.SetErr(&strings.Builder{})
	out, _ := captureStdout(t, root.Execute)
	if !strings.Contains(out, `[FAIL] The current context "gone" is not defined in config.json`) {
		t.Errorf("missing the undefined-context failure:\n%s", out)
	}
	assertNoDoctorSecrets(t, out)
}
