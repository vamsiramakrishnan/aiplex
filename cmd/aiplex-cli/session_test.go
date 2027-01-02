package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	noRenew  bool     // the sign-in returns no refresh token
}

var longPast, farFuture = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)

const companyIssuer = "https://company.example.com"

func startCompanyIDP(t *testing.T) *companyIDP {
	t.Helper()
	p := &companyIDP{}
	p.Server = httptest.NewServer(http.HandlerFunc(p.serve))
	t.Cleanup(p.Close)
	return p
}

func (p *companyIDP) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/.well-known/aiplex-auth":
		_ = json.NewEncoder(w).Encode(identityplex.LoginDiscovery{Tenant: "acme", Providers: []identityplex.LoginProviderMethod{
			{ProviderID: "contractors", Issuer: "https://contractors.example.com", AuthorizationEndpoint: p.URL + "/other/authorize", TokenEndpoint: p.URL + "/other/token", ClientID: "other-cid", TokenUse: "id_token"},
			{ProviderID: "okta", Issuer: companyIssuer, AuthorizationEndpoint: p.URL + "/idp/authorize", TokenEndpoint: p.URL + "/idp/token", ClientID: "okta-cid", TokenUse: "id_token"},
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
		answer := map[string]any{"access_token": "for-the-provider-only", "token_type": "Bearer", "expires_in": 3600,
			"id_token": makeTestUnsignedJWT(farFuture, fmt.Sprintf("dev-%d", p.serial))}
		if !p.noRenew {
			answer["refresh_token"] = p.current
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

// expireStoredToken makes the stored token one that has run out.
func expireStoredToken(t *testing.T, name string) {
	t.Helper()
	creds, err := cliconfig.LoadCredentials()
	if err != nil {
		t.Fatal(err)
	}
	entry := creds.GetToken(name)
	entry.AccessToken, entry.ExpiresAt = makeTestUnsignedJWT(longPast, "expired"), longPast.Format(time.RFC3339)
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
		if !ok || !exp.Equal(farFuture) {
			t.Fatalf("renewal %d printed %q, want a current ID token", round, got)
		}
	}
	idp.mu.Lock()
	defer idp.mu.Unlock()
	if idp.renewals != 3 || len(idp.stray) != 0 {
		t.Fatalf("%d renewals at the provider, refresh token also sent to %v", idp.renewals, idp.stray)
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

// Releases up to 2.5.3 did not record where a session was signed in. One from
// the company's provider is renewed there. One from the device flow is renewed
// at AIPlex, and its refresh token is shown to nobody else, also when there is
// only one other place it could be from.
func TestPrintTokenRenewsASessionOfAnOlderRelease(t *testing.T) {
	for _, test := range []struct{ name, issuer, client, want string }{
		{"company", companyIssuer, "", "/idp/token"},
		{"device flow", "https://aiplex.example.com/", "aiplex-cli", "/oauth2/token"},
		{"device flow with an opaque token", "", "", "/oauth2/token"},
	} {
		for _, providers := range []int{1, 2} {
			t.Run(fmt.Sprintf("%s, %d providers", test.name, providers), func(t *testing.T) {
				var asked []string
				var mu sync.Mutex
				var s *httptest.Server
				s = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					if r.URL.Path == "/.well-known/aiplex-auth" {
						all := []identityplex.LoginProviderMethod{
							{ProviderID: "okta", Issuer: companyIssuer, AuthorizationEndpoint: s.URL + "/idp/authorize", TokenEndpoint: s.URL + "/idp/token", ClientID: "c", TokenUse: "id_token"},
							{ProviderID: "other", Issuer: "https://other.example.com", AuthorizationEndpoint: s.URL + "/other/authorize", TokenEndpoint: s.URL + "/other/token", ClientID: "c", TokenUse: "id_token"},
						}
						_ = json.NewEncoder(w).Encode(identityplex.LoginDiscovery{Providers: all[:providers]})
						return
					}
					mu.Lock()
					asked = append(asked, r.URL.Path)
					mu.Unlock()
					renewed := makeTestUnsignedJWT(farFuture, "dev")
					_ = json.NewEncoder(w).Encode(map[string]any{"access_token": renewed, "id_token": renewed, "token_type": "Bearer", "refresh_token": "next"})
				}))
				defer s.Close()
				setupLoginTestContext(t, s.URL)
				old := "opaque"
				if test.issuer != "" {
					old = tokenIssuedBy(test.issuer, test.client)
				}
				creds, err := cliconfig.LoadCredentials()
				if err != nil {
					t.Fatal(err)
				}
				creds.SetToken("testctx", &cliconfig.TokenEntry{AccessToken: old, RefreshToken: "rt", TokenType: "bearer", ExpiresAt: longPast.Format(time.RFC3339)})
				if err := creds.Save(); err != nil {
					t.Fatal(err)
				}
				if _, err := printToken(); err != nil || len(asked) != 1 || asked[0] != test.want {
					t.Fatalf("the refresh token went to %v, want %s (%v)", asked, test.want, err)
				}
			})
		}
	}
}

// A company that AIPlex no longer publishes, or under another issuer, cannot
// be asked. Its refresh token is not for AIPlex either: the person signs in.
func TestPrintTokenKeepsACompanyRefreshToken(t *testing.T) {
	for _, mode := range []string{"no provider", "another issuer", "no discovery"} {
		t.Run(mode, func(t *testing.T) {
			var s *httptest.Server
			s = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/.well-known/aiplex-auth" {
					t.Errorf("%s was asked", r.URL.Path)
				}
				if mode == "no discovery" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				var disc identityplex.LoginDiscovery
				if mode == "another issuer" {
					disc.Providers = []identityplex.LoginProviderMethod{{ProviderID: "okta", Issuer: companyIssuer + "/v2", AuthorizationEndpoint: s.URL + "/a", TokenEndpoint: s.URL + "/idp/token", ClientID: "c", TokenUse: "id_token"}}
				}
				_ = json.NewEncoder(w).Encode(disc)
			}))
			defer s.Close()
			setupLoginTestContext(t, s.URL)
			if err := updateCredentials(func(c *cliconfig.Credentials) {
				c.SetToken("testctx", &cliconfig.TokenEntry{AccessToken: tokenIssuedBy(companyIssuer, ""), RefreshToken: "rt", TokenType: "bearer", ExpiresAt: longPast.Format(time.RFC3339)})
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := printToken(); err == nil || !strings.Contains(err.Error(), "ended") {
				t.Errorf("error %v", err)
			}
		})
	}
}

// tokenIssuedBy is a token that has run out. AIPlex's own name the client.
func tokenIssuedBy(issuer, client string) string {
	claims, _ := json.Marshal(map[string]any{"iss": issuer, "sub": "dev", "exp": longPast.Unix(), "client_id": client})
	return "e30." + base64.RawURLEncoding.EncodeToString(claims) + ".sig"
}

// Nothing renews a session without a refresh token, so waiting does not help.
func TestPrintTokenWithoutARefreshTokenAsksForASignIn(t *testing.T) {
	idp := startCompanyIDP(t)
	idp.noRenew = true
	setupLoginTestContext(t, idp.URL)
	idp.signIn(t, "--provider", "okta")
	expireStoredToken(t, "testctx")
	if _, err := printToken(); err == nil || !strings.Contains(err.Error(), "ended") {
		t.Fatalf("error %v", err)
	}
}
