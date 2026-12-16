package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// A second terminal switches the saved default while the first API is
// responding. The running command must still describe one deployment.
func TestOnboardingKeepsSelectedContext(t *testing.T) {
	for _, action := range []string{"doctor", "connect"} {
		t.Run(action, func(t *testing.T) {
			home := discoveryEnv(t)
			t.Setenv("AIPLEX_TOKEN", "")
			var otherCalls, identityCalls atomic.Int64
			other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				otherCalls.Add(1)
				http.Error(w, "wrong deployment", http.StatusTeapot)
			}))
			defer other.Close()
			dir := filepath.Join(home, ".aiplex")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			config := filepath.Join(dir, "config.json")
			profile := func(name, base string) string {
				return fmt.Sprintf(`{"current_context":%q,"contexts":{"team":{"url":%q},"other":{"url":%q}}}`, name, base, other.URL)
			}
			first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/healthz", "/api/v1/overview/access-points/ide/connect":
					if err := os.WriteFile(config, []byte(profile("other", "http://"+r.Host)), 0600); err != nil {
						t.Error(err)
					}
					if r.URL.Path != "/healthz" {
						fmt.Fprint(w, spConnectJSON)
					}
				case "/api/v1/iam/whoami":
					identityCalls.Add(1)
					fmt.Fprint(w, `{"identity":{"principal_id":"p","subject":"dev"},"roles":["viewer"]}`)
				default:
					t.Errorf("unexpected URL %s", r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer first.Close()
			if err := os.WriteFile(config, []byte(profile("team", first.URL)), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "credentials.json"), []byte(`{"tokens":{"team":{"access_token":"test"},"other":{"access_token":"different"}}}`), 0600); err != nil {
				t.Fatal(err)
			}
			if action == "doctor" {
				_, errs, err := runCLI(t, "doctor", "--client")
				if err != nil || identityCalls.Load() != 1 || otherCalls.Load() != 0 {
					t.Fatalf("identity calls to selected=%d other=%d: %s", identityCalls.Load(), otherCalls.Load(), errs)
				}
			} else {
				_, errs, err := runCLI(t, "connect", "ide", "--client", "claude-code", "--write", "--yes", "--token-helper")
				if err != nil {
					t.Fatal(errs)
				}
				settings, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
				if err != nil || !strings.Contains(string(settings), "--context team ") {
					t.Fatalf("helper does not match the selected deployment: %s (%v)", settings, err)
				}
			}
			if b, err := os.ReadFile(config); err != nil || string(b) != profile("other", first.URL) {
				t.Fatalf("concurrent selection did not survive: %v", err)
			}
		})
	}
}

func TestConnectRejectsStaleSelectionAcrossActions(t *testing.T) {
	home := discoveryEnv(t)
	plans := discoveryServer(t, oneVisibleAP)
	dir := filepath.Join(home, ".aiplex")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"current_context":"gone","contexts":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, flags := range [][]string{nil, {"ide"}, {"ide", "--dry-run", "--client", "claude-code"}, {"ide", "--check", "--client", "claude-code"}, {"ide", "--write", "--yes", "--client", "claude-code"}} {
		if _, _, err := runCLI(t, append([]string{"connect"}, flags...)...); exitCodeOf(err) != exitUsage {
			t.Errorf("connect %v should reject a missing context, got %v", flags, err)
		}
	}
	if plans.Load() != 0 {
		t.Fatalf("made %d planning requests with a stale context", plans.Load())
	}
	if _, err := os.Stat(filepath.Join(home, ".claude")); !os.IsNotExist(err) {
		t.Fatalf("unexpected client directory: %v", err)
	}
}

func TestOnboardingContextOverrideLastsOneCommand(t *testing.T) {
	home := discoveryEnv(t)
	dir := filepath.Join(home, ".aiplex")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	settings := `{"current_context":"team","contexts":{"team":{"url":"https://team.example"},"other":{"url":"https://other.example"}}}`
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(settings), 0600); err != nil {
		t.Fatal(err)
	}
	if r := runConfigCheck(t, true, "--context", "other"); r.Context != "other" {
		t.Fatalf("override not applied: %+v", r)
	}
	if r := runConfigCheck(t, true); r.Context != "team" || r.ContextSource != "current_context" {
		t.Fatalf("one-command override leaked to the next command: %+v", r)
	}
}
