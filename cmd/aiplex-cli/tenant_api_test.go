package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/apiserver"
	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
)

// tenantAPI is the API of the empty tenant acme. The commands reach it through a
// front that keeps the requests and can answer them itself.
type tenantAPI struct {
	url    string
	issuer *devstack.Issuer
	calls  []spCall
	answer func(http.ResponseWriter, *http.Request) bool // false passes the request on
	pass   http.Handler                                  // what gets the requests passed on
}

func newTenantAPI(t *testing.T) *tenantAPI {
	t.Helper()
	issuer, err := devstack.NewIssuer("", "aiplex")
	if err != nil {
		t.Fatal(err)
	}
	keys := httptest.NewServer(issuer.Handler())
	t.Cleanup(keys.Close)
	issuer.SetIssuer(keys.URL)

	dir := t.TempDir()
	file := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for name, value := range map[string]string{
		"AIPLEX_DEV_MODE":        "true",
		"AIPLEX_TENANT_ID":       "acme",
		"AIPLEX_PUBLIC_URL":      "https://aiplex.example.com",
		"AIPLEX_STORAGE_BACKEND": "sqlite",
		"AIPLEX_SQLITE_PATH":     filepath.Join(dir, "aiplex.db"),
		"AIPLEX_CONNECTIONS_FILE": file("connections.json", `{"network":{"allowed_origins":["https://models.example.com","https://tools.example.com","https://agents.example.com"]},
			"identities":[{"id":"agent-token","tenant_id":"acme","type":"bearer-env","token_env":"UNSET","allowed_origins":["https://agents.example.com"]}]}`),
		"AIPLEX_MODULES": devstack.QuotaModules,
		"AIPLEX_QUOTA_FILE": file("quota.json", `{"version":"v1","host":{"max_membership_age":3600000000000,
			"tenants":[{"activate":true,"policy":{"version":"v1","tenant_id":"acme","id":"base","revision":1,"effective_at":"2026-01-01T00:00:00Z",
				"meters":{"requests":{"id":"requests","unit":"requests"}},"accounts":[{"id":"all","priority":1,"tenant_wide":true}],
				"concurrency":[{"id":"active","scope":{"kind":"tenant"},"match":{},"limit":64}]}}],
			"bindings":[{"id":"main","tenant_id":"acme","plane":"llmplex","resource_id":"main","operation_id":"openai.v1.responses","model":"small",
				"profile":"request-count","funding_account_id":"all","provider":"openai","meters":{"requests":"requests"}}]}}`),
		"IDENTITY_WORKFORCE": "true",
		"WORKFORCE_POOL_ID":  "people",
		"JWT_ISSUER":         issuer.IssuerURL(),
		"JWT_AUDIENCE":       issuer.Audience(),
		"JWT_JWKS_URL":       issuer.JWKSURL(),
		"HOST":               "127.0.0.1",
		"LOG_LEVEL":          "error",
		"XDG_CONFIG_HOME":    dir, // of the CLI
	} {
		t.Setenv(name, value)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() {
		defer ln.Close() // so that requests fail if the API does not start
		ended <- apiserver.Run(t.Context(), apiserver.RunOptions{Listener: ln})
	}()
	t.Cleanup(func() {
		if err := <-ended; err != nil {
			t.Errorf("API: %v", err)
		}
	})

	target := &url.URL{Scheme: "http", Host: ln.Addr().String()}
	a := &tenantAPI{issuer: issuer, pass: &httputil.ReverseProxy{Rewrite: func(p *httputil.ProxyRequest) { p.SetURL(target) }}}
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		a.calls = append(a.calls, spCall{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("If-Match"), string(body)})
		if a.answer == nil || !a.answer(w, r) {
			a.pass.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(front.Close)
	a.url = front.URL
	oldURL, oldToken, oldOutput := apiURL, token, output
	apiURL, token, output = front.URL, "", "json"
	t.Cleanup(func() { apiURL, token, output = oldURL, oldToken, oldOutput })
	return a
}

// writes takes the requests that were not reads.
func (a *tenantAPI) writes() []spCall {
	var out []spCall
	for _, c := range a.calls {
		if c.method != http.MethodGet {
			out = append(out, c)
		}
	}
	a.calls = nil
	return out
}

// callAs is the status that a signed-in user gets from an access point.
func (a *tenantAPI) callAs(t *testing.T, user, accessPoint string) int {
	t.Helper()
	bearer, err := a.issuer.Mint(map[string]any{"sub": user}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, a.url+"/ap/"+accessPoint+"/v1/models", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// into decodes an answer of a command.
func into(t *testing.T, text string, value any) {
	t.Helper()
	if err := json.Unmarshal([]byte(text), value); err != nil {
		t.Fatalf("%v in %s", err, text)
	}
}
