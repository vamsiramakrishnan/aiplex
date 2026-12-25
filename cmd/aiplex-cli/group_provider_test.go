package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
)

// The operator is signed in through their own identity provider; okta is a
// configured user identity provider with a different issuer and pool.
const (
	gpOperatorIssuer = "https://idp.operator.example"
	gpOperatorPool   = "operators"
	gpOktaIssuer     = "https://example.okta.com/oauth2/default"
	gpOktaPool       = "user-federation/acme"
)

type gpCall struct{ method, path, body string }

// gpAPI is a stub API answering from a route table keyed by "METHOD path";
// unlisted routes answer 404 NOT_FOUND. It records every call except module
// discovery, which it answers with contract_version v1.
func gpAPI(t *testing.T) func() []gpCall {
	t.Helper()
	routes := map[string]string{
		"GET /api/v1/iam/whoami":                   `{"identity":{"provider":"` + gpOperatorIssuer + `","pool_id":"` + gpOperatorPool + `","subject":"op"}}`,
		"GET /api/v1/identity/user-providers/okta": `{"id":"okta","preset":"okta","inputs":{},"disabled":false,"issuer":"` + gpOktaIssuer + `","jwks_url":"https://example.okta.com/oauth2/default/v1/keys","audience":"api://aiplex","subject_claim":"sub","groups_from":"claim","group_claim":"groups","revision":2,"principal_pool":"` + gpOktaPool + `"}`,
		"PUT /api/v1/budgets/eng":                  `{"tenant_id":"acme","kind":"budget","id":"eng","revision":1,"spec":{"id":"eng"}}`,
		"PUT /api/v1/access-points/eng":            `{"tenant_id":"acme","kind":"access-point","id":"eng","revision":1,"spec":{"id":"eng"}}`,
		"POST /api/v1/budgets/preview":             `{"hypothetical":true,"plane":"llmplex","draws":[]}`,
		"GET /api/v1/budgets/platform":             `{"tenant_id":"acme","kind":"budget","id":"platform","revision":3,"spec":{"id":"platform","limit":{"unit":"tokens","amount":"100"},"window":{"kind":"calendar","unit":"month","time_zone":"UTC"}}}`,
		"PUT /api/v1/budgets/platform":             `{"tenant_id":"acme","kind":"budget","id":"platform","revision":4,"spec":{"id":"platform"}}`,
	}
	var mu sync.Mutex
	var calls []gpCall
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/modules" {
			_, _ = w.Write([]byte(`[{"name":"llmplex","contract_version":"v1"},{"name":"quotaplex","contract_version":"v1"}]`))
			return
		}
		var body bytes.Buffer
		_, _ = body.ReadFrom(r.Body)
		mu.Lock()
		calls = append(calls, gpCall{r.Method, r.URL.Path, body.String()})
		mu.Unlock()
		resp, ok := routes[r.Method+" "+r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"NOT_FOUND","message":"not found"}`))
			return
		}
		_, _ = w.Write([]byte(resp))
	}))
	t.Cleanup(server.Close)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AIPLEX_URL", server.URL)
	t.Setenv("AIPLEX_TOKEN", "t")
	return func() []gpCall {
		mu.Lock()
		defer mu.Unlock()
		return append([]gpCall(nil), calls...)
	}
}

// gpRun runs the CLI and returns stdout, the printed error and the exit code.
func gpRun(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	saved := output
	t.Cleanup(func() { output = saved })
	root := newTestRootCmd(t)
	root.SetArgs(args)
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	cmd, err := root.ExecuteC()
	code := exitOK
	if err != nil {
		var rest []string
		if cmd != nil {
			rest = cmd.Flags().Args()
		}
		code = reportError(&stderr, cmd, rest, err)
	}
	return stdout.String(), stderr.String(), code
}

func gpWrites(calls []gpCall) []gpCall {
	var out []gpCall
	for _, c := range calls {
		if c.method != http.MethodGet && !(c.method == http.MethodPost && c.path == "/api/v1/budgets/preview") {
			out = append(out, c)
		}
	}
	return out
}

func gpLast(t *testing.T, calls []gpCall, method, path string) gpCall {
	t.Helper()
	for i := len(calls) - 1; i >= 0; i-- {
		if calls[i].method == method && calls[i].path == path {
			return calls[i]
		}
	}
	t.Fatalf("no %s %s in %+v", method, path, calls)
	return gpCall{}
}

type gpGroup struct{ Source, ID string }

// gpMembers decodes the group and principal selectors of a body at path
// ("members" for budgets, "subjects" for access points, "subject" for a
// preview).
func gpMembers(t *testing.T, body, key string) ([]gpGroup, []string) {
	t.Helper()
	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("body %s: %v", body, err)
	}
	var m struct {
		Groups     []gpGroup `json:"groups"`
		Principals []string  `json:"principals"`
		Principal  string    `json:"principal"`
	}
	if err := json.Unmarshal(doc[key], &m); err != nil {
		t.Fatalf("%s of %s: %v", key, body, err)
	}
	if m.Principal != "" {
		m.Principals = append(m.Principals, m.Principal)
	}
	return m.Groups, m.Principals
}

// --group-provider qualifies groups and user subjects with the named user
// identity provider's issuer and principal pool, exactly as the server
// derives them for a user that provider verified, not with the operator's.
func TestGroupProviderQualifiesMembersWithTheNamedProvider(t *testing.T) {
	wantSource := auth.MembershipSource(gpOktaIssuer, gpOktaPool)
	wantPrincipal := auth.CanonicalPrincipalID(gpOktaIssuer, gpOktaPool, "00uALICE")
	operatorSource := auth.MembershipSource(gpOperatorIssuer, gpOperatorPool)
	wantNote := "resolved against user identity provider okta (issuer " + gpOktaIssuer + ", pool " + gpOktaPool + ")"

	cases := []struct {
		name, method, path, key string
		args                    []string
	}{
		{"budgets create", http.MethodPut, "/api/v1/budgets/eng", "members",
			[]string{"budgets", "create", "eng", "--unit", "tokens", "--amount", "100", "--window", "month", "--group", "eng", "--user", "00uALICE", "--group-provider", "okta"}},
		{"budgets update", http.MethodPut, "/api/v1/budgets/platform", "members",
			[]string{"budgets", "update", "platform", "--add", "group=eng", "--add", "user=00uALICE", "--group-provider", "okta"}},
		{"budgets preview", http.MethodPost, "/api/v1/budgets/preview", "subject",
			[]string{"budgets", "preview", "--group", "eng", "--user", "00uALICE", "--group-provider", "okta"}},
		{"access-points create", http.MethodPut, "/api/v1/access-points/eng", "subjects",
			[]string{"access-points", "create", "eng", "--model", "gpt=openai", "--allow-groups", "eng", "--allow-users", "00uALICE", "--group-provider", "okta"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := gpAPI(t)
			out, errText, code := gpRun(t, tc.args...)
			if code != exitOK {
				t.Fatalf("exit %d: %s", code, errText)
			}
			body := gpLast(t, calls(), tc.method, tc.path).body
			groups, principals := gpMembers(t, body, tc.key)
			if len(groups) != 1 || groups[0] != (gpGroup{Source: wantSource, ID: "eng"}) {
				t.Errorf("groups %+v, want eng with source %s (okta's issuer and pool)", groups, wantSource)
			}
			if len(principals) != 1 || principals[0] != wantPrincipal {
				t.Errorf("principals %v, want %s (okta's issuer, pool and the subject)", principals, wantPrincipal)
			}
			if strings.Contains(body, operatorSource) {
				t.Errorf("body uses the operator's own source: %s", body)
			}
			if !strings.Contains(out, wantNote) {
				t.Errorf("output does not name the provider (%q):\n%s", wantNote, out)
			}
		})
	}
}

// A provider that does not exist is not found (exit 4), and nothing is
// written: the budget or access point is never read or saved.
func TestGroupProviderUnknownIsNotFoundBeforeAnyWrite(t *testing.T) {
	for _, args := range [][]string{
		{"budgets", "create", "eng", "--unit", "tokens", "--amount", "100", "--window", "month", "--group", "eng", "--group-provider", "nope"},
		{"budgets", "update", "platform", "--add", "group=eng", "--group-provider", "nope"},
		{"budgets", "preview", "--group", "eng", "--group-provider", "nope"},
		{"access-points", "create", "eng", "--model", "gpt=openai", "--allow-groups", "eng", "--group-provider", "nope"},
	} {
		t.Run(args[0]+" "+args[1], func(t *testing.T) {
			calls := gpAPI(t)
			_, errText, code := gpRun(t, args...)
			if code != exitNotFound {
				t.Fatalf("exit %d, want %d (not found): %s", code, exitNotFound, errText)
			}
			if !strings.Contains(errText, `user identity provider "nope" not found`) {
				t.Errorf("error does not name the provider:\n%s", errText)
			}
			seen := calls()
			if w := gpWrites(seen); len(w) > 0 {
				t.Errorf("wrote before resolving the provider: %+v", w)
			}
			for _, c := range seen {
				if c.path == "/api/v1/budgets/preview" || c.path == "/api/v1/budgets/eng" || c.path == "/api/v1/access-points/eng" {
					t.Errorf("reached %s %s before resolving the provider", c.method, c.path)
				}
			}
		})
	}
}

// Without --group-provider the members are qualified with the operator's own
// identity provider, as before, and human output names it; -o json prints
// only the saved record.
func TestGroupProviderDefaultNamesTheOperatorsProvider(t *testing.T) {
	wantSource := auth.MembershipSource(gpOperatorIssuer, gpOperatorPool)
	wantNote := "resolved against your own identity provider " + gpOperatorIssuer + " (pool " + gpOperatorPool + "); use --group-provider"
	for _, tc := range []struct {
		path, key string
		args      []string
	}{
		{"/api/v1/budgets/eng", "members", []string{"budgets", "create", "eng", "--unit", "tokens", "--amount", "100", "--window", "month", "--group", "eng"}},
		{"/api/v1/access-points/eng", "subjects", []string{"access-points", "create", "eng", "--model", "gpt=openai", "--allow-groups", "eng"}},
	} {
		t.Run(tc.args[0], func(t *testing.T) {
			calls := gpAPI(t)
			out, errText, code := gpRun(t, tc.args...)
			if code != exitOK {
				t.Fatalf("exit %d: %s", code, errText)
			}
			groups, _ := gpMembers(t, gpLast(t, calls(), http.MethodPut, tc.path).body, tc.key)
			if len(groups) != 1 || groups[0] != (gpGroup{Source: wantSource, ID: "eng"}) {
				t.Errorf("groups %+v, want eng with the operator's source %s", groups, wantSource)
			}
			if !strings.Contains(out, wantNote) {
				t.Errorf("output does not name the operator's provider (%q):\n%s", wantNote, out)
			}

			out, errText, code = gpRun(t, append(tc.args, "-o", "json")...)
			if code != exitOK {
				t.Fatalf("-o json: exit %d: %s", code, errText)
			}
			var rec map[string]any
			if err := json.Unmarshal([]byte(out), &rec); err != nil || rec["id"] != "eng" {
				t.Errorf("-o json is not the saved record alone: %v\n%s", err, out)
			}
		})
	}
}

// An email cannot be tied to a named provider (a ledger principal does not
// reveal its issuer), and --group-provider with no group or user has nothing
// to apply to: both are usage errors before any write.
func TestGroupProviderRefusesEmailsAndUnusedFlag(t *testing.T) {
	for _, tc := range []struct {
		want string
		args []string
	}{
		{`identifies a user by their "sub" claim, not their email`, []string{"access-points", "create", "eng", "--model", "gpt=openai", "--allow-users", "alice@example.com", "--group-provider", "okta"}},
		{`identifies a user by their "sub" claim, not their email`, []string{"budgets", "create", "eng", "--unit", "tokens", "--amount", "100", "--window", "month", "--user", "alice@example.com", "--group-provider", "okta"}},
		{`--add user "alice@example.com": user identity provider okta`, []string{"budgets", "update", "platform", "--add", "user=alice@example.com", "--group-provider", "okta"}},
		{"--group-provider applies to", []string{"access-points", "create", "eng", "--model", "gpt=openai", "--group-provider", "okta"}},
		{"--group-provider applies to", []string{"budgets", "create", "eng", "--unit", "tokens", "--amount", "100", "--window", "month", "--agent", "a", "--group-provider", "okta"}},
	} {
		calls := gpAPI(t)
		_, errText, code := gpRun(t, tc.args...)
		if code != exitUsage || !strings.Contains(errText, tc.want) {
			t.Errorf("%v: exit %d, want %d with %q:\n%s", tc.args, code, exitUsage, tc.want, errText)
		}
		if w := gpWrites(calls()); len(w) > 0 {
			t.Errorf("%v wrote: %+v", tc.args, w)
		}
	}
}

// A provider ID the SDK will not send names no provider: it is refused as not
// found, like an unknown one, before anything is read or written.
func TestGroupProviderInvalidIDIsNotFound(t *testing.T) {
	calls := gpAPI(t)
	_, errText, code := gpRun(t, "budgets", "create", "eng", "--unit", "tokens", "--amount", "100", "--window", "month", "--group", "eng", "--group-provider", " okta")
	if code != exitNotFound || !strings.Contains(errText, `user identity provider " okta" not found`) {
		t.Fatalf("exit %d, want %d (not found):\n%s", code, exitNotFound, errText)
	}
	if seen := calls(); len(seen) > 0 {
		t.Errorf("sent requests for an invalid provider ID: %+v", seen)
	}
}

func TestGroupProviderRefusesShadowedProviderBeforeWriting(t *testing.T) {
	cases := []struct {
		name, body, want string
	}{
		{
			name: "structured shadowed_by object",
			body: `{"id":"shadowed","preset":"okta","inputs":{},"disabled":false,"issuer":"` + gpOktaIssuer + `","audience":"api://aiplex","revision":2,"principal_pool":"` + gpOktaPool + `","shadowed_by":{"issuer":"` + gpOktaIssuer + `","audience":"api://aiplex","pool_id":"static-pool"}}`,
			want: "static identity source (pool static-pool",
		},
		{
			name: "string shadowed_by",
			body: `{"id":"shadowed","preset":"okta","inputs":{},"disabled":false,"issuer":"` + gpOktaIssuer + `","audience":"api://aiplex","revision":2,"shadowed_by":"static-source"}`,
			want: "shadowed by static-source",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var writes []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/api/v1/modules" {
					_, _ = w.Write([]byte(`[{"name":"quotaplex","contract_version":"v1"}]`))
					return
				}
				if r.Method != http.MethodGet {
					mu.Lock()
					writes = append(writes, r.Method+" "+r.URL.Path)
					mu.Unlock()
				}
				if r.Method == http.MethodGet && r.URL.Path == "/api/v1/identity/user-providers/shadowed" {
					_, _ = w.Write([]byte(tc.body))
					return
				}
				w.WriteHeader(http.StatusNotFound)
			}))
			t.Cleanup(server.Close)
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			t.Setenv("AIPLEX_URL", server.URL)
			t.Setenv("AIPLEX_TOKEN", "t")

			_, errText, code := gpRun(t, "budgets", "create", "eng", "--unit", "tokens", "--amount", "100", "--window", "month", "--group", "eng", "--group-provider", "shadowed")
			if code != exitConflict || !strings.Contains(errText, tc.want) || !strings.Contains(errText, "Nothing was changed") {
				t.Fatalf("exit %d want %d with %q:\n%s", code, exitConflict, tc.want, errText)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(writes) != 0 {
				t.Fatalf("shadowed --group-provider performed writes: %v", writes)
			}
		})
	}
}
