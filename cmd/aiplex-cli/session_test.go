package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/cliconfig"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
)

// companyIDP is a company identity provider that replaces the refresh token on
// every use and ends the session when it sees a used one again, as RFC 9700
// section 4.14.2 recommends and Okta and Entra ID can do. The gateway in front
// of it has no token endpoint of its own.
type companyIDP struct {
	*httptest.Server
	mu       sync.Mutex
	current  string // the refresh token the provider accepts next
	serial   int
	ended    bool
	renewals int
	stray    []string // token requests that did not reach the provider's endpoint
	lifetime time.Duration
	noRenew  bool          // the sign-in returns no refresh token
	answers  time.Duration // how long a renewal takes to answer, once it is made
}

func startCompanyIDP(t *testing.T) *companyIDP {
	t.Helper()
	p := &companyIDP{lifetime: time.Hour}
	p.Server = httptest.NewServer(http.HandlerFunc(p.serve))
	t.Cleanup(p.Close)
	return p
}

func (p *companyIDP) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/.well-known/aiplex-auth":
		_ = json.NewEncoder(w).Encode(identityplex.LoginDiscovery{Tenant: "acme", Providers: []identityplex.LoginProviderMethod{
			{ProviderID: "contractors", AuthorizationEndpoint: p.URL + "/other/authorize", TokenEndpoint: p.URL + "/other/token", ClientID: "other-cid", TokenUse: "id_token"},
			{ProviderID: "okta", AuthorizationEndpoint: p.URL + "/idp/authorize", TokenEndpoint: p.URL + "/idp/token", ClientID: "okta-cid", TokenUse: "id_token"},
		}})
	case "/idp/token":
		_ = r.ParseForm()
		p.mu.Lock()
		defer p.mu.Unlock()
		if r.PostForm.Get("grant_type") == "refresh_token" {
			if p.ended || r.PostForm.Get("client_id") != "okta-cid" || r.PostForm.Get("refresh_token") != p.current {
				p.ended = true
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
				return
			}
			p.renewals++
		}
		p.serial++
		p.current = fmt.Sprintf("rt-%d", p.serial)
		answer := map[string]any{"access_token": "for-the-provider-only", "token_type": "Bearer", "expires_in": int(p.lifetime.Seconds()),
			"id_token": makeTestUnsignedJWT(time.Now().Add(p.lifetime), fmt.Sprintf("dev-%d", p.serial))}
		if !p.noRenew {
			answer["refresh_token"] = p.current
		}
		if p.answers > 0 {
			p.mu.Unlock()
			time.Sleep(p.answers)
			p.mu.Lock()
		}
		_ = json.NewEncoder(w).Encode(answer)
	default:
		if strings.HasSuffix(r.URL.Path, "/token") {
			p.mu.Lock()
			p.stray = append(p.stray, r.URL.Path)
			p.mu.Unlock()
		}
		w.WriteHeader(http.StatusNotFound)
	}
}

func (p *companyIDP) signIn(t *testing.T, args ...string) string {
	t.Helper()
	opener := loginBrowserOpener
	t.Cleanup(func() { loginBrowserOpener = opener })
	loginBrowserOpener = func(raw string) error {
		u, _ := url.Parse(raw)
		q := u.Query()
		go func() {
			if resp, err := http.Get(q.Get("redirect_uri") + "?code=ok&state=" + url.QueryEscape(q.Get("state"))); err == nil {
				resp.Body.Close()
			}
		}()
		return nil
	}
	cmd := loginCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("sign in: %v\n%s", err, out.String())
	}
	return out.String()
}

// expireStoredToken makes the stored token one that ran out a minute ago.
func expireStoredToken(t *testing.T, name string) {
	t.Helper()
	creds, err := cliconfig.LoadCredentials()
	if err != nil {
		t.Fatal(err)
	}
	entry := creds.GetToken(name)
	past := time.Now().Add(-time.Minute)
	entry.AccessToken, entry.ExpiresAt = makeTestUnsignedJWT(past, "expired"), past.Format(time.RFC3339)
	if err := creds.Save(); err != nil {
		t.Fatal(err)
	}
}

func printToken() (string, error) {
	cmd := authCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"print-token"})
	err := cmd.Execute()
	return strings.TrimSpace(out.String()), err
}

// Claude Code and Codex run `aiplex auth print-token` for every new token.
// After a company sign-in it has to renew at the provider the person used,
// or they sign in again whenever a token runs out.
func TestPrintTokenRenewsACompanySignIn(t *testing.T) {
	idp := startCompanyIDP(t)
	setupLoginTestContext(t, idp.URL)
	idp.signIn(t, "--provider", "okta")

	for round := 1; round <= 3; round++ { // a rotated refresh token is used next
		expireStoredToken(t, "testctx")
		got, err := printToken()
		if err != nil {
			t.Fatalf("renewal %d: %v", round, err)
		}
		exp, ok := jwtExpiry(got)
		if !ok || !exp.After(time.Now()) {
			t.Fatalf("renewal %d printed %q, want a current ID token", round, got)
		}
	}
	idp.mu.Lock()
	defer idp.mu.Unlock()
	if idp.renewals != 3 || len(idp.stray) != 0 {
		t.Fatalf("%d renewals at the provider, refresh token also sent to %v", idp.renewals, idp.stray)
	}
}

// Several coding agents on one machine ask for a token when it runs out. They
// are separate processes, so the test runs this binary again for each.
func TestPrintTokenRenewsOnceForProcessesThatAskTogether(t *testing.T) {
	if os.Getenv("AIPLEX_TEST_PRINT_TOKEN") == "1" {
		got, err := printToken()
		if err != nil {
			t.Fatal(err)
		}
		fmt.Println("TOKEN=" + got)
		return
	}
	idp := startCompanyIDP(t)
	setupLoginTestContext(t, idp.URL)
	idp.signIn(t, "--provider", "okta")
	expireStoredToken(t, "testctx")
	idp.mu.Lock()
	idp.answers = 500 * time.Millisecond // the others ask meanwhile
	idp.mu.Unlock()

	const agents = 8
	outs := make([]string, agents)
	var wg sync.WaitGroup
	for i := range agents {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := exec.Command(os.Args[0], "-test.run=^TestPrintTokenRenewsOnceForProcessesThatAskTogether$", "-test.v")
			cmd.Env = append(os.Environ(), "AIPLEX_TEST_PRINT_TOKEN=1")
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Errorf("agent %d: %v\n%s", i, err, out)
			}
			_, after, _ := strings.Cut(string(out), "TOKEN=")
			outs[i], _, _ = strings.Cut(after, "\n")
		}()
	}
	wg.Wait()
	idp.mu.Lock()
	defer idp.mu.Unlock()
	if idp.renewals != 1 || idp.ended {
		t.Fatalf("%d renewals, session ended by the provider: %v", idp.renewals, idp.ended)
	}
	for i, out := range outs {
		if out == "" || out != outs[0] {
			t.Fatalf("agent %d got a different token than agent 0", i)
		}
	}
}

// A session the provider has ended needs a new sign-in. A provider that is
// down does not: signing in again would fail as well.
func TestPrintTokenSaysWhyItCannotRenew(t *testing.T) {
	idp := startCompanyIDP(t)
	setupLoginTestContext(t, idp.URL)
	idp.signIn(t, "--provider", "okta")
	expireStoredToken(t, "testctx")
	idp.mu.Lock()
	idp.ended = true
	idp.mu.Unlock()
	if _, err := printToken(); err == nil || !strings.Contains(err.Error(), "ended") {
		t.Fatalf("ended session: %v", err)
	}
	idp.Close()
	if _, err := printToken(); err == nil || !strings.Contains(err.Error(), "could not be renewed") || strings.Contains(err.Error(), "rt-") {
		t.Fatalf("provider down: %v", err)
	}
}

func TestLoginSaysWhenItCannotBeRenewed(t *testing.T) {
	idp := startCompanyIDP(t)
	idp.noRenew = true
	setupLoginTestContext(t, idp.URL)
	out := idp.signIn(t, "--provider", "okta")
	if !strings.Contains(out, "offline_access") || !strings.Contains(out, "okta") {
		t.Fatalf("login did not say that the session ends with the token:\n%s", out)
	}
}
