package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/pkg/cliconfig"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
)

func TestParseJoinLink(t *testing.T) {
	for raw, want := range map[string]joinLink{
		"https://gw.example.com/join/ide":                 {"https://gw.example.com", "ide", ""},
		"https://gw.example.com/join/ide/":                {"https://gw.example.com", "ide", ""},
		"https://gw.example.com/join":                     {"https://gw.example.com", "", ""},
		"https://gw.example.com":                          {"https://gw.example.com", "", ""},
		"gw.example.com/join/ide":                         {"https://gw.example.com", "ide", ""},
		"https://example.com/ai/join/team.a":              {"https://example.com/ai", "team.a", ""},
		"https://gw.example.com/join/ide?provider=okta":   {"https://gw.example.com", "ide", "okta"},
		"http://127.0.0.1:8080/join/local":                {"http://127.0.0.1:8080", "local", ""},
		"https://gw.example.com/join/join":                {"https://gw.example.com", "join", ""},
		"https://gw.example.com:8443/join/ide?provider=a": {"https://gw.example.com:8443", "ide", "a"},
	} {
		if got, err := parseJoinLink(raw); err != nil || got != want {
			t.Errorf("%s: %+v, %v", raw, got, err)
		}
	}
	for _, raw := range []string{"", "http://gw.example.com/join/ide", "https://user:pw@gw.example.com/join/ide", "https://gw.example.com/join/a/b",
		"https://gw.example.com/join/$(id)", "https://gw.example.com/join/ide?token=x", "https://gw.example.com/join/ide?provider=a%20b", "https://gw.example.com/join/ide?provider=a&provider=b",
		"https://gw.example.com/join/ide#x", "https://gw.example.com/join/ide?provider=a;id", "ftp://gw.example.com/join/ide", "https:///join/ide"} {
		if got, err := parseJoinLink(raw); exitCodeOf(err) != exitUsage {
			t.Errorf("%q was accepted: %+v, %v", raw, got, err)
		}
	}
}

// joinServer is a deployment that has accepted the person already.
func joinServer(t *testing.T, aps string, models string) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/iam/whoami":
			fmt.Fprint(w, `{"identity":{"principal_id":"p","subject":"s-1","email":"dev@example.com"},"roles":[]}`)
		case "/api/v1/access-points/":
			fmt.Fprint(w, aps)
		case "/api/v1/overview/access-points/ide/connect":
			fmt.Fprint(w, strings.Replace(spConnectJSON, `"models":[]`, `"models":[{"name":"m","protocols":["anthropic-messages"]}]`, 1))
		case "/ap/ide/v1/models":
			fmt.Fprint(w, models)
		case "/oauth2/token":
			w.WriteHeader(http.StatusBadRequest) // nor renew the sign-in
			fmt.Fprint(w, `{"error":"invalid_grant"}`)
		case "/.well-known/aiplex-auth":
			w.WriteHeader(http.StatusInternalServerError) // nobody can sign in again
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func signedInTo(t *testing.T, name, url string) {
	t.Helper()
	cfg, err := cliconfig.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.SetContext("work", "https://other.example.com", "", "", "")
	cfg.Contexts[name] = &cliconfig.Context{Name: name, URL: url}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	if err := storeToken(name, makeTestUnsignedJWT(farFuture, "s-1"), "rt", 0, gatewayRenewal(url)); err != nil {
		t.Fatal(err)
	}
}

const oneModel = `{"data":[{"id":"m"}]}`

// The 20 people who are connected already run the same command as everybody
// else: it uses the sign-in and the context they have, and the one that is
// current stays so.
func TestJoinUsesAnExistingSignIn(t *testing.T) {
	home := discoveryEnv(t)
	t.Setenv("AIPLEX_TOKEN", "")
	s := joinServer(t, oneVisibleAP, oneModel)
	signedInTo(t, "mine", s.URL)
	out, errs, err := runCLI(t, "join", s.URL, "--yes", "--client", "claude-code")
	if err != nil {
		t.Fatalf("%v\n%s\n%s", err, out, errs)
	}
	if !strings.Contains(out, "dev@example.com") || strings.Contains(out, "Logging in") {
		t.Errorf("output:\n%s", out)
	}
	settings, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if err != nil || !strings.Contains(string(settings), " --context mine auth print-token") {
		t.Errorf("helper: %s (%v)", settings, err)
	}
	if _, err := os.Stat(filepath.Join(home, ".codex")); !os.IsNotExist(err) {
		t.Error("Codex was set up, and --client named only Claude Code")
	}
	cfg, err := cliconfig.Load()
	if err != nil || cfg.CurrentContext != "work" || len(cfg.Contexts) != 2 {
		t.Errorf("contexts: %+v (%v)", cfg, err)
	}
	if out, _, err = runCLI(t, "join", s.URL+"/join/ide", "--yes", "--client", "claude-code"); err != nil || !strings.Contains(out, "was already connected") {
		t.Errorf("again: %v\n%s", err, out)
	}
}

// Nothing is written for a person whose calls would be refused. That holds for
// each client: it speaks one protocol, and a grant can be for another one.
func TestJoinRefusesWithoutAModel(t *testing.T) {
	for name, models := range map[string]string{
		"no model":         `{"data":[]}`,
		"no surface":       `{"data":[{"id":"m","granted_protocols":[]}]}`,
		"another protocol": `{"data":[{"id":"m","granted_protocols":["openai-responses"]}]}`,
		"another model":    `{"data":[{"id":"other","granted_protocols":["anthropic-messages"]}]}`,
		"an older AIPlex":  `{"data":[{"id":"other"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			home := discoveryEnv(t)
			t.Setenv("AIPLEX_TOKEN", "")
			s := joinServer(t, oneVisibleAP, models)
			signedInTo(t, "mine", s.URL)
			out, errs, err := runCLI(t, "join", s.URL+"/join/ide", "--yes", "--client", "claude-code")
			if exitCodeOf(err) != exitAuth || !strings.Contains(err.Error(), "no access") {
				t.Errorf("error %v", err)
			}
			// The stored sign-in may be older than the access.
			if !strings.Contains(out, "Signing in again") || !strings.Contains(errs, "HTTP 500") {
				t.Errorf("no new sign-in was tried:\n%s\n%s", out, errs)
			}
			if _, err := os.Stat(filepath.Join(home, ".claude")); !os.IsNotExist(err) {
				t.Error("the client was changed")
			}
		})
	}
}

// A stored session is used only if it lasts and is the one the link asks for.
func TestJoinSignsInAgain(t *testing.T) {
	for _, test := range []struct {
		name, refresh, provider, query string
		again                          bool
	}{
		{"usable", "rt", "okta", "", false},
		{"from the provider in the link", "rt", "okta", "?provider=okta", false},
		{"from another provider", "rt", "okta", "?provider=contractors", true},
		{"cannot be renewed", "", "okta", "", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			discoveryEnv(t)
			t.Setenv("AIPLEX_TOKEN", "")
			s := joinServer(t, oneVisibleAP, `{"data":[{"id":"m","granted_protocols":["anthropic-messages"]}]}`)
			signedInTo(t, "mine", s.URL)
			if err := storeToken("mine", makeTestUnsignedJWT(farFuture, "s-1"), test.refresh, 0, &cliconfig.Renewal{ProviderID: test.provider}); err != nil {
				t.Fatal(err)
			}
			_, _, err := runCLI(t, "join", s.URL+"/join/ide"+test.query, "--yes", "--client", "claude-code")
			if again := err != nil && strings.Contains(err.Error(), "HTTP 500"); again != test.again || !again && err != nil {
				t.Errorf("signed in again: %v, want %v (%v)", again, test.again, err)
			}
		})
	}
}

// What can be refused at once is, before a browser opens or a file is written.
func TestJoinRefusesBeforeItSignsIn(t *testing.T) {
	home := discoveryEnv(t)
	t.Setenv("AIPLEX_TOKEN", "")
	const link = "https://gw.example.invalid/join/ide"
	for want, args := range map[int][]string{
		exitNotFound: {"join", link, "--yes"}, // no client is installed
		exitUsage:    {"join", link, "--client", "codex"},
	} {
		if _, _, err := runCLI(t, args...); exitCodeOf(err) != want {
			t.Errorf("%v: %v", args, err)
		}
	}
	for _, args := range [][]string{{"--yes", "--client", "gemini-cli"}, {"--yes", "--client", "codex", "-o", "json"}, {"--yes", "--client", "codex", "--token", "t"}} {
		if _, _, err := runCLI(t, append([]string{"join", link}, args...)...); exitCodeOf(err) != exitUsage {
			t.Errorf("%v: %v", args, err)
		}
	}
	if entries, _ := os.ReadDir(filepath.Join(home, ".aiplex")); len(entries) != 0 {
		t.Errorf("files were written: %v", entries)
	}
}

func TestJoinNeverGuessesTheProvider(t *testing.T) {
	way := func(id string) identityplex.LoginProviderMethod {
		return identityplex.LoginProviderMethod{ProviderID: id, AuthorizationEndpoint: "https://x/a", TokenEndpoint: "https://x/t", ClientID: "c"}
	}
	disc := identityplex.LoginDiscovery{Providers: []identityplex.LoginProviderMethod{way("contractors"), way("okta")}}
	if p, err := chooseJoinProvider(joinCmd(), disc, joinLink{}); exitCodeOf(err) != exitUsage {
		t.Errorf("chose %+v, %v", p, err)
	}
	if p, err := chooseJoinProvider(joinCmd(), disc, joinLink{provider: "okta"}); err != nil || p.ProviderID != "okta" {
		t.Errorf("named in the link: %+v, %v", p, err)
	}
	disc.Providers = disc.Providers[:1]
	if p, err := chooseJoinProvider(joinCmd(), disc, joinLink{}); err != nil || p.ProviderID != "contractors" {
		t.Errorf("the only one: %+v, %v", p, err)
	}
}

// When a whole office signs in at once, the deployment tells some to wait: by
// its limit (429), or because it is overloaded (503).
func TestSignInWaitsForItsTurn(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		var asked atomic.Int64
		var open atomic.Bool
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if asked.Add(1) == 1 {
				time.AfterFunc(900*time.Millisecond, func() { open.Store(true) })
			}
			if !open.Load() {
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(status)
				return
			}
			_ = json.NewEncoder(w).Encode(identityplex.LoginDiscovery{Providers: []identityplex.LoginProviderMethod{{ProviderID: "okta"}}})
		}))
		defer s.Close()
		disc, err := discoverLoginMethods(t.Context(), authHTTPClient(time.Second), s.URL)
		if err != nil || len(disc.Providers) != 1 || asked.Load() != 2 {
			t.Fatalf("%d: %+v, %v, asked %d times", status, disc, err, asked.Load())
		}
	}
}

// The wait is the one that the deployment asks for, in either form. One that
// gives no time is down and not busy, and one that asks for an hour is told to
// the person instead of waited for.
func TestSignInWaitsAsLongAsItIsAsked(t *testing.T) {
	for _, test := range []struct {
		status          int
		retryAfter      string
		atLeast, atMost time.Duration // 0 for no wait
	}{
		{http.StatusServiceUnavailable, "30", 30 * time.Second, 30 * time.Second},
		{http.StatusServiceUnavailable, "120", 2 * time.Minute, 2 * time.Minute},
		{http.StatusServiceUnavailable, longPast.Format(http.TimeFormat), 5 * time.Second, 5 * time.Second},
		{http.StatusServiceUnavailable, farFuture.Format(http.TimeFormat), 0, 0},
		{http.StatusServiceUnavailable, "", 0, 0},
		{http.StatusServiceUnavailable, "3600", 0, 0},
		{http.StatusServiceUnavailable, "99999999999999999999", 0, 0},
		{http.StatusTooManyRequests, "", 5 * time.Second, 5 * time.Second},
		{http.StatusTooManyRequests, "soon", 5 * time.Second, 5 * time.Second},
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if test.retryAfter != "" {
				w.Header().Set("Retry-After", test.retryAfter)
			}
			w.WriteHeader(test.status)
		}))
		_, err := fetchLoginMethods(t.Context(), authHTTPClient(time.Second), s.URL)
		s.Close()
		var busy errDiscoveryBusy
		if errors.As(err, &busy); err == nil || busy.wait < test.atLeast || busy.wait > test.atMost {
			t.Errorf("%d, Retry-After %q: waits %s (%v)", test.status, test.retryAfter, busy.wait, err)
		}
	}
}

// A deployment for several tenants cannot say which company's sign-in to use.
// The device flow works there, as it did before.
func TestLoginWithoutATenantUsesTheDeviceFlow(t *testing.T) {
	asked := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.well-known/aiplex-auth" {
			(&api.IdentityPlexHandler{}).DiscoverLogin(w, r)
			return
		}
		asked++
		w.WriteHeader(http.StatusNotFound)
	}))
	defer s.Close()
	setupLoginTestContext(t, s.URL)
	if _, _, err := runCLI(t, "login"); asked != 1 || exitCodeOf(err) != exitAuth {
		t.Fatalf("the device flow was asked %d times: %v", asked, err)
	}
}

// The device flow has no choice of provider, so a link that names one is
// refused there, as aiplex login does.
func TestJoinWithADeviceCodeRefusesAProvider(t *testing.T) {
	discoveryEnv(t)
	t.Setenv("AIPLEX_TOKEN", "")
	if _, _, err := runCLI(t, "join", "https://gw.example.invalid/join/ide?provider=okta", "--yes", "--device", "--client", "codex"); exitCodeOf(err) != exitUsage {
		t.Errorf("error %v", err)
	}
}

// A deployment that fails is not one without a company sign-in.
func TestJoinSaysWhenTheDeploymentFails(t *testing.T) {
	discoveryEnv(t)
	t.Setenv("AIPLEX_TOKEN", "")
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
	out, _, err := runCLI(t, "join", s.URL+"/join/ide", "--yes", "--client", "codex")
	if err == nil || !strings.Contains(err.Error(), "HTTP 500") || strings.Contains(out+err.Error(), "evice") {
		t.Errorf("failing: %v\n%s", err, out)
	}
	s.Close()
	out, _, err = runCLI(t, "join", s.URL+"/join/ide", "--yes", "--client", "codex")
	if exitCodeOf(err) != exitUnreachable || strings.Contains(out+err.Error(), "evice") {
		t.Errorf("unreachable: %v\n%s", err, out)
	}
}
