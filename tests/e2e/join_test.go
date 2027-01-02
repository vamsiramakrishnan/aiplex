//go:build e2e

package e2e

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
	"github.com/vamsiramakrishnan/aiplex/internal/testutil/wait"
)

// joinIDP is a company identity provider's sign-in, over HTTPS as AIPlex
// requires. Its tokens come from the stack's workforce issuer, so the API
// verifies them as it would any company's. A browser says who sits at it with
// the header X-Person, "name:group".
type joinIDP struct {
	mu       sync.Mutex
	srv      *httptest.Server
	signIns  int
	renewals int
	sessions map[string]string // refresh token to person; each is good for one use
	left     map[string]bool   // who has left the company
	moved    map[string]string // the new group of a person who changed teams
	stale    bool              // a renewal keeps the groups of the sign-in
	lifetime time.Duration     // of a token
	refused  int               // renewals with a refresh token that was used or ended
	asking   chan struct{}     // if set, a renewal waits here for another one
}

func newJoinIDP(t *testing.T, e *env) *joinIDP {
	p := &joinIDP{sessions: map[string]string{}, left: map[string]bool{}, moved: map[string]string{}, lifetime: time.Hour}
	p.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/authorize":
			q := r.URL.Query()
			http.Redirect(w, r, q.Get("redirect_uri")+"?"+url.Values{"code": {r.Header.Get("X-Person")}, "state": {q.Get("state")}}.Encode(), http.StatusFound)
		case "/token":
			p.token(w, r, e)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(p.srv.Close)
	return p
}

// with changes or reads the provider while it may be answering.
func (p *joinIDP) with(f func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	f()
}

func (p *joinIDP) token(w http.ResponseWriter, r *http.Request, e *env) {
	_ = r.ParseForm()
	var asking chan struct{}
	p.with(func() { asking = p.asking })
	if asking != nil && r.Form.Get("grant_type") == "refresh_token" {
		select { // a slow provider, until a second renewal meets the first
		case asking <- struct{}{}:
		case <-asking:
		case <-time.After(time.Second):
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	person := r.Form.Get("code")
	if r.Form.Get("grant_type") == "refresh_token" {
		used := r.Form.Get("refresh_token")
		if person = p.sessions[used]; person == "" || p.left[person] {
			p.refused++
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
			return
		}
		delete(p.sessions, used)
		p.renewals++
	} else {
		p.signIns++
	}
	name, group, _ := strings.Cut(person, ":")
	if to := p.moved[name]; to != "" && (!p.stale || r.Form.Get("grant_type") != "refresh_token") {
		group = to
	}
	token, err := e.stack.Federation.IDP.Issuer.Mint(map[string]any{"sub": name, "email": name + "@idp.localhost", "groups": []string{group}}, p.lifetime)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	next := fmt.Sprintf("rt-%d", p.signIns+p.renewals)
	p.sessions[next] = person
	_ = json.NewEncoder(w).Encode(map[string]any{"id_token": token, "access_token": "not-for-aiplex", "refresh_token": next, "expires_in": int(p.lifetime.Seconds())})
}

// joinSetup is a deployment with a company sign-in, an access point for the
// groups eng, design, halfway and openai. Only eng has every grant that
// both clients need.
func joinSetup(t *testing.T) (*env, *joinIDP) {
	e := start(t)
	if _, err := e.stack.Seed(t.Context(), devstack.SeedOptions{}); err != nil {
		t.Fatal(err)
	}
	idp := newJoinIDP(t, e)
	company := e.stack.Federation.IDP
	e.mustCLI("identity", "user-providers", "apply", "-f", writeFile(t, "idp.json", map[string]any{
		"id": "company", "preset": "oidc", "display_name": "Company",
		"inputs": map[string]string{"issuer": company.IssuerURL(), "jwks_url": company.JWKSURL, "audience": company.Audience, "groups_from": "claim", "group_claim": "groups"},
		"login": map[string]any{"enabled": true, "authorization_endpoint": idp.srv.URL + "/authorize", "token_endpoint": idp.srv.URL + "/token",
			"client_id": company.Audience, "scopes": []string{"openid", "offline_access"}, "token_use": "id_token"}}))
	e.mustCLI("access-points", "create", "ide", "--model", "mock-claude=local-messages", "--model", "mock-responses=local-responses",
		"--tool", "local-tools", "--allow-groups", "eng,design,halfway,openai", "--group-provider", "company")
	// One grant for the whole group. Nobody is named, so a person who joins
	// the group at the company needs nothing from an administrator here.
	for group, scopes := range map[string][]string{
		"eng":     {"llm:model:*", "llm:surface:local-messages:*", "llm:surface:local-responses:*"},
		"halfway": {"llm:model:*"}, // without a surface no call is allowed
		"openai":  {"llm:model:*", "llm:surface:local-responses:*"},
	} {
		grantModels(t, e, group, scopes...)
	}
	return e, idp
}

// grantModels gives the scopes to everybody in the group.
func grantModels(t *testing.T, e *env, group string, scopes ...string) {
	t.Helper()
	id := fmt.Sprintf("%s-%d", group, len(scopes))
	e.mustCLI("iam", "role-bindings", "apply", "-f", writeFile(t, id+".json", map[string]any{
		"id": id, "group": group, "provider": e.stack.Federation.IDP.IssuerURL(), "pool_id": "user-federation/development", "role": "agent", "scopes": scopes}))
}

// laptop is a machine with Claude Code and Codex where nothing of AIPlex is
// configured.
type laptop struct {
	e    *env
	home string
	env  []string
}

// laptopOf is the laptop of a person, "name:group".
func laptopOf(t *testing.T, e *env, idp *joinIDP, person string) laptop {
	t.Helper()
	home, bin := t.TempDir(), t.TempDir()
	for name, body := range map[string]string{
		// The person's browser: it signs in and follows the way back.
		"xdg-open": `curl -fsSkL -H 'X-Person: ` + person + `' "$1" >/dev/null`,
		"claude":   "exit 0",
		"codex":    "exit 0",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(cliBin, filepath.Join(bin, "aiplex")); err != nil {
		t.Fatal(err)
	}
	ca := filepath.Join(bin, "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: idp.srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return laptop{e, home, []string{"HOME=" + home, "PATH=" + bin + ":/usr/bin:/bin", "SSL_CERT_FILE=" + ca}}
}

// run is an aiplex command typed on the laptop.
func (l laptop) run(args ...string) result { return l.e.cliEnv(l.env, args...) }

// helper runs a command line from a client's configuration as an IDE would,
// without the PATH of the person's shell.
func (l laptop) helper(t *testing.T, line string) string {
	t.Helper()
	cmd := exec.Command("sh", "-c", line)
	cmd.Env = append(append(cleanEnv(), l.env...), "PATH=/usr/bin:/bin")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s: %v", line, err)
	}
	return strings.TrimSpace(string(out))
}

// One command takes a person from the link to working clients: it signs them
// in with the company, finds what they may use, sets up Claude Code and Codex,
// and leaves nothing to do by hand.
func TestJoinConnectsClaudeCodeAndCodex(t *testing.T) {
	e, idp := joinSetup(t)
	contains(t, e.mustCLI("connect", "ide").Out, e.stack.APIURL+"/join/ide", "the link to send")
	l := laptopOf(t, e, idp, "alice:eng")

	page := e.do(http.MethodGet, "/join/ide", "")
	if page.Status != http.StatusOK {
		t.Fatalf("join page: %d %s", page.Status, page.Body)
	}
	link := e.stack.APIURL + "/join/ide"
	contains(t, page.Body, "aiplex join "+link, "the page shows the command")

	r := l.run("join", link, "--yes")
	if r.Code != 0 {
		t.Fatalf("join: %s", r)
	}
	notContains(t, r.Out, "AIPLEX_TOKEN", "a step is left to do by hand")
	notContains(t, r.Out, "by hand", "a step is left to do by hand")

	var settings struct {
		APIKeyHelper string            `json:"apiKeyHelper"`
		Env          map[string]string `json:"env"`
	}
	if err := json.Unmarshal([]byte(fileText(t, filepath.Join(l.home, ".claude", "settings.json"))), &settings); err != nil {
		t.Fatal(err)
	}
	call := func() httpResp {
		return e.do(http.MethodPost, strings.TrimPrefix(settings.Env["ANTHROPIC_BASE_URL"], e.stack.APIURL)+"/v1/messages",
			`{"model":"mock-claude","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`,
			"Authorization", "Bearer "+l.helper(t, settings.APIKeyHelper), "Content-Type", "application/json", "anthropic-version", "2023-06-01")
	}
	if got := call(); got.Status != http.StatusOK {
		t.Fatalf("Claude Code's first call: %d %s", got.Status, got.Body)
	}
	codex := fileText(t, filepath.Join(l.home, ".codex", "config.toml"))
	contains(t, codex, e.stack.APIURL+"/ap/ide/v1", "Codex's model endpoint")
	claudeJSON := fileText(t, filepath.Join(l.home, ".claude.json"))
	notContains(t, codex+claudeJSON, "AIPLEX_TOKEN", "a client needs a variable")

	// The tools of the access point answer with what the helper prints.
	var servers struct {
		MCPServers map[string]struct{ URL, HeadersHelper string } `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(claudeJSON), &servers); err != nil {
		t.Fatal(err)
	}
	mcp := servers.MCPServers["aiplex-ide"]
	var headers map[string]string
	if err := json.Unmarshal([]byte(l.helper(t, mcp.HeadersHelper)), &headers); err != nil {
		t.Fatal(err)
	}
	contains(t, codex, "http_headers_helper = ", "Codex's tools")
	if got := e.do(http.MethodPost, strings.TrimPrefix(mcp.URL, e.stack.APIURL), `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`,
		"Authorization", headers["Authorization"], "Content-Type", "application/json", "Accept", "application/json, text/event-stream"); got.Status != http.StatusOK {
		t.Fatalf("tools: %d %s", got.Status, got.Body)
	}

	// Nothing that was written holds a token, but for the sealed credentials.
	_ = filepath.Walk(l.home, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && strings.Contains(fileText(t, p), "eyJ") {
			t.Errorf("token in %s", p)
		}
		return nil
	})

	// Again: still signed in, nothing to change.
	if r = l.run("join", link, "--yes"); r.Code != 0 || idp.signIns != 1 {
		t.Fatalf("second join, %d sign-ins: %s", idp.signIns, r)
	}
	contains(t, r.Out, "already", "the second join says that nothing changed")

	// The link may leave the access point out. Two admit alice here (the
	// stack's own admits everybody), so she gets the link of each.
	r = l.run("join", e.stack.APIURL, "--yes")
	if r.Code != 2 {
		t.Fatalf("join without an access point: %s", r)
	}
	contains(t, r.Err, "aiplex join "+link, "the choices")
}

// A person who is not admitted, or is admitted but may use no model, is told
// so, and their clients are left as they were.
func TestJoinLeavesTheClientsAloneWithoutAccess(t *testing.T) {
	e, idp := joinSetup(t)
	for _, person := range []string{"mallory:sales", "dana:design", "hugo:halfway"} {
		l := laptopOf(t, e, idp, person)
		r := l.run("join", e.stack.APIURL+"/join/ide", "--yes")
		if r.Code != 3 {
			t.Fatalf("%s: %s", person, r)
		}
		contains(t, r.Err, "no access", "the reason")
		for _, f := range []string{".claude/settings.json", ".claude.json", ".codex/config.toml"} {
			if _, err := os.Stat(filepath.Join(l.home, f)); err == nil {
				t.Errorf("%s: %s was written", person, f)
			}
		}
	}
}

// A client whose calls would be refused is left alone, and the other one works.
func TestJoinSetsUpOnlyTheClientThatMayCall(t *testing.T) {
	e, idp := joinSetup(t)
	l := laptopOf(t, e, idp, "olga:openai")
	r := l.run("join", e.stack.APIURL+"/join/ide", "--yes")
	if r.Code != 0 {
		t.Fatalf("join: %s", r)
	}
	contains(t, r.Out, "Claude Code was left alone", "the reason")
	contains(t, r.Out, "Codex is connected", "the other client")
	if _, err := os.Stat(filepath.Join(l.home, ".claude", "settings.json")); err == nil {
		t.Error("Claude Code was set up, and its calls would be refused")
	}
}

// An access point can serve one of the two clients only. The other one is no
// reason to set up neither.
func TestJoinWithAnAccessPointForOneClient(t *testing.T) {
	e, idp := joinSetup(t)
	for ap, c := range map[string]struct{ model, works, not string }{
		"claude-only": {"mock-claude=local-messages", "Claude Code is connected", "Codex was left alone"},
		"codex-only":  {"mock-responses=local-responses", "Codex is connected", "Claude Code was left alone"},
	} {
		e.mustCLI("access-points", "create", ap, "--model", c.model, "--allow-groups", "eng", "--group-provider", "company")
		l := laptopOf(t, e, idp, "alice:eng")
		r := l.run("join", e.stack.APIURL+"/join/"+ap, "--yes")
		if r.Code != 0 {
			t.Errorf("%s: %s", ap, r)
			continue
		}
		contains(t, r.Out, c.works, ap)
		contains(t, r.Out, c.not, ap)
	}
}

// A person who was refused is added to the group, and runs the command again
// as the refusal said. The groups are in the token, so that takes a new one:
// a renewed one, or a new sign-in where the provider renews the old groups.
func TestJoinAgainAfterAccessWasGiven(t *testing.T) {
	for _, stale := range []bool{false, true} {
		e, idp := joinSetup(t)
		idp.stale = stale
		l := laptopOf(t, e, idp, "dana:design")
		if r := l.run("join", e.stack.APIURL+"/join/ide", "--yes"); r.Code != 3 {
			t.Fatalf("before: %s", r)
		}
		idp.with(func() { idp.moved["dana"] = "eng" })
		r := l.run("join", e.stack.APIURL+"/join/ide", "--yes")
		if want := map[bool]int{false: 1, true: 2}[stale]; r.Code != 0 || idp.signIns != want {
			t.Fatalf("after, renewals keep the groups: %v, %d sign-ins: %s", stale, idp.signIns, r)
		}
		contains(t, r.Out, "Claude Code is connected", "after")
	}
}

// The same holds for a person with one client that works already.
func TestJoinAgainForTheOtherClient(t *testing.T) {
	e, idp := joinSetup(t)
	l := laptopOf(t, e, idp, "olga:openai")
	link := e.stack.APIURL + "/join/ide"
	if r := l.run("join", link, "--yes"); r.Code != 0 || !strings.Contains(r.Out, "Claude Code was left alone") {
		t.Fatalf("before: %s", r)
	}
	// Nothing has changed: no browser opens, and she reads what to do.
	r := l.run("join", link, "--yes")
	if r.Code != 0 || idp.signIns != 1 {
		t.Fatalf("again, %d sign-ins: %s", idp.signIns, r)
	}
	contains(t, r.Out, "aiplex login --context", "what to do where a renewal keeps the groups")
	idp.with(func() { idp.moved["olga"] = "eng" })
	r = l.run("join", link, "--yes")
	if r.Code != 0 || idp.signIns != 1 {
		t.Fatalf("after, %d sign-ins: %s", idp.signIns, r)
	}
	contains(t, r.Out, "Claude Code is connected", "after")
}

// An access policy hides the models from a group. Its people read that they
// have no access, and the next join finds what they have been given since.
func TestJoinWhenAPolicyHidesTheModels(t *testing.T) {
	e, idp := joinSetup(t)
	grantModels(t, e, "design", "llm:model:*", "llm:surface:local-messages:*", "llm:surface:local-responses:*")
	for _, m := range []string{"mock-claude", "mock-responses"} {
		e.mustCLI("policies", "deny-model", "no-"+m, "--rule-id", "deny", "--group", "design", "--group-provider", "company", "--model", m, "--message", "no")
	}
	l := laptopOf(t, e, idp, "dana:design")
	r := l.run("join", e.stack.APIURL+"/join/ide", "--yes")
	if r.Code != 3 {
		t.Fatalf("before: %s", r)
	}
	contains(t, r.Err, "no access", "the reason")
	idp.with(func() { idp.moved["dana"] = "eng" })
	if r = l.run("join", e.stack.APIURL+"/join/ide", "--yes"); r.Code != 0 {
		t.Fatalf("after: %s", r)
	}
	contains(t, r.Out, "Codex is connected", "after")
}

// The renewed token is the one that the clients use from then on. If it has
// less access than the old one, join does not go by the old one.
func TestJoinAgainAfterAccessWasTaken(t *testing.T) {
	e, idp := joinSetup(t)
	l := laptopOf(t, e, idp, "olga:openai")
	if r := l.run("join", e.stack.APIURL+"/join/ide", "--yes"); r.Code != 0 {
		t.Fatalf("before: %s", r)
	}
	idp.with(func() { idp.moved["olga"] = "sales" })
	r := l.run("join", e.stack.APIURL+"/join/ide", "--yes")
	if r.Code != 3 {
		t.Fatalf("after: %s", r)
	}
	notContains(t, r.Out, "connected", "her calls are refused")
}

// Join cannot tell a model that is hidden from one that is not there. It opens
// no browser for a client that can never work, and says what to do.
func TestJoinWithNothingToSetUp(t *testing.T) {
	e, idp := joinSetup(t)
	e.mustCLI("access-points", "create", "codex-only", "--model", "mock-responses=local-responses", "--allow-groups", "eng", "--group-provider", "company")
	l := laptopOf(t, e, idp, "alice:eng")
	for range 2 {
		r := l.run("join", e.stack.APIURL+"/join/codex-only", "--yes", "--client", "claude-code")
		if r.Code == 0 || idp.signIns != 1 {
			t.Fatalf("%d sign-ins: %s", idp.signIns, r)
		}
		contains(t, r.Err, "Claude Code was left alone", "the reason")
	}
	r := l.run("join", e.stack.APIURL+"/join/codex-only", "--yes", "--client", "claude-code")
	contains(t, r.Err, "aiplex login --context", "what to do if she has been given access")
}

// A wrong link, opened while the browser has another account, does not take
// away the sign-in that the clients use.
func TestJoinKeepsASignInThatWorks(t *testing.T) {
	e, idp := joinSetup(t)
	l := laptopOf(t, e, idp, "alice:eng")
	if r := l.run("join", e.stack.APIURL+"/join/ide", "--yes"); r.Code != 0 {
		t.Fatalf("join: %s", r)
	}
	l.env[1] = laptopOf(t, e, idp, "mallory:sales").env[1]
	if r := l.run("join", e.stack.APIURL+"/join/typo", "--yes"); r.Code != 3 || idp.signIns != 2 {
		t.Fatalf("the wrong link, %d sign-ins: %s", idp.signIns, r)
	}
	r := l.run("whoami")
	contains(t, r.Out, "alice", "the sign-in of the clients")
	// Nor does it end that sign-in at the provider.
	if r = l.run("join", e.stack.APIURL+"/join/ide", "--yes"); r.Code != 0 || idp.signIns != 2 || idp.refused != 0 {
		t.Fatalf("the right link again, %d sign-ins, %d refused renewals: %s", idp.signIns, idp.refused, r)
	}
}

// A model can answer Claude Code through a bridge, as its only backend or as
// one of several. What the access point serves decides, and not the first
// backend's own protocol.
func TestJoinWithABridgedModel(t *testing.T) {
	e, idp := joinSetup(t)
	grantModels(t, e, "eng", "llm:model:*", "llm:surface:local-messages:*", "llm:surface:local-models:*")
	chat := map[string]any{"surface_ref": "local-models", "native_model": "mock-gpt", "bridge": "anthropic-to-openai-chat"}
	claude := map[string]any{"surface_ref": "local-messages", "native_model": "mock-claude"}
	for ap, model := range map[string]map[string]any{
		"bridged":      {"name": "sonnet", "surface_ref": "local-models", "native_model": "mock-gpt", "bridge": "anthropic-to-openai-chat"},
		"claude-first": {"name": "sonnet", "backends": []any{claude, chat}},
		"bridge-first": {"name": "sonnet", "backends": []any{chat, claude}},
	} {
		e.mustCLI("access-points", "create", ap, "--model", "sonnet=local-messages:mock-claude", "--allow-groups", "eng", "--group-provider", "company")
		var saved struct{ Spec map[string]any }
		got := e.do(http.MethodGet, "/api/v1/access-points/"+ap, "", "Authorization", "Bearer "+e.stack.Token)
		if err := json.Unmarshal([]byte(got.Body), &saved); err != nil || saved.Spec == nil {
			t.Fatalf("%v: %s", err, got.Body)
		}
		saved.Spec["models"] = []any{model}
		e.mustCLI("access-points", "apply", "-f", writeFile(t, ap+".json", saved.Spec))

		l := laptopOf(t, e, idp, "alice:eng")
		r := l.run("join", e.stack.APIURL+"/join/"+ap, "--yes", "--client", "claude-code")
		if r.Code != 0 {
			t.Errorf("%s: %s", ap, r)
			continue
		}
		contains(t, r.Out, "Claude Code is connected", ap)
		call := e.do(http.MethodPost, "/ap/"+ap+"/v1/messages", `{"model":"sonnet","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`,
			"Authorization", "Bearer "+strings.TrimSpace(l.run("auth", "print-token").Out), "Content-Type", "application/json", "anthropic-version", "2023-06-01")
		if call.Status != http.StatusOK {
			t.Errorf("%s: the first call: %d %s", ap, call.Status, call.Body)
		}
	}
}

// A deployment without a company sign-in hands out tokens, which people store
// with aiplex login --token-stdin. Join uses one, and says when it ends.
func TestJoinWithAStoredToken(t *testing.T) {
	e, idp := joinSetup(t)
	e.mustCLI("identity", "user-providers", "delete", "company", "--yes")
	l := laptopOf(t, e, idp, "nobody:none")
	if r := l.run("config", "set-context", "local", "--url", e.stack.APIURL); r.Code != 0 {
		t.Fatal(r)
	}
	login := exec.Command(cliBin, "login", "--context", "local", "--token-stdin")
	login.Env, login.Stdin = append(cleanEnv(), l.env...), strings.NewReader(e.stack.Token)
	if out, err := login.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	r := l.run("join", e.stack.APIURL+"/join/local", "--yes", "--client", "claude-code")
	if r.Code != 0 {
		t.Fatalf("join: %s", r)
	}
	contains(t, r.Out, "Claude Code is connected", "the stored token works")
	contains(t, r.Out, "cannot be renewed", "the token ends")
}

// A person who leaves the company loses access without anybody doing anything
// in AIPlex: the company does not renew the sign-in, and the token runs out.
func TestJoinEndsWhenThePersonLeaves(t *testing.T) {
	e, idp := joinSetup(t)
	idp.lifetime = 3 * time.Second
	l := laptopOf(t, e, idp, "alice:eng")
	if r := l.run("join", e.stack.APIURL+"/join/ide", "--yes"); r.Code != 0 {
		t.Fatalf("join: %s", r)
	}
	var settings struct{ APIKeyHelper string }
	if err := json.Unmarshal([]byte(fileText(t, filepath.Join(l.home, ".claude", "settings.json"))), &settings); err != nil {
		t.Fatal(err)
	}
	args := strings.Fields(settings.APIKeyHelper)[1:]
	renewed := 0
	r := l.run(args...)
	idp.with(func() { renewed = idp.renewals })
	if r.Code != 0 || renewed == 0 {
		t.Fatalf("while employed, %d renewals: %s", renewed, r)
	}
	idp.with(func() { idp.left["alice:eng"] = true })
	wait.Until(t, 20*time.Second, "the last token to run out", func() bool { r = l.run(args...); return r.Code != 0 })
	notContains(t, r.Out, "eyJ", "a token is printed after the person left")
	contains(t, r.Err, "your sign-in has ended", "the reason")
}

// Several coding agents on one machine ask for a token when it runs out. The
// provider replaces the refresh token on every use, so the processes renew
// once and share the result: a second renewal would sign the person out.
func TestJoinedClientsRenewOnce(t *testing.T) {
	const agents = 8
	e, idp := joinSetup(t)
	idp.lifetime = time.Minute // so close to its end that the next use renews it
	l := laptopOf(t, e, idp, "alice:eng")
	if r := l.run("join", e.stack.APIURL+"/join/ide", "--yes", "--client", "codex"); r.Code != 0 {
		t.Fatalf("join: %s", r)
	}
	before, asking := 0, make(chan struct{})
	idp.with(func() { idp.lifetime, idp.asking, before = time.Hour, asking, idp.renewals })
	results := make([]result, agents)
	var wg sync.WaitGroup
	for i := range agents {
		wg.Go(func() { results[i] = l.run("auth", "print-token") })
	}
	wg.Wait()
	idp.mu.Lock()
	defer idp.mu.Unlock()
	if idp.renewals != before+1 || idp.refused != 0 {
		t.Fatalf("%d renewals, %d refused", idp.renewals-before, idp.refused)
	}
	for i, r := range results {
		if r.Code != 0 || r.Out == "" || r.Out != results[0].Out {
			t.Fatalf("agent %d got another token than agent 0: %s", i, r)
		}
	}
}

// A whole office opens the link on the same morning.
func TestJoinManyAtOnce(t *testing.T) {
	const people = 24
	e, idp := joinSetup(t)
	laptops, results := make([]laptop, people), make([]result, people)
	for i := range people {
		laptops[i] = laptopOf(t, e, idp, fmt.Sprintf("dev%d:eng", i))
	}
	var wg sync.WaitGroup
	for i, l := range laptops {
		wg.Go(func() { results[i] = l.run("join", e.stack.APIURL+"/join/ide", "--yes") })
	}
	wg.Wait()
	for i, r := range results {
		if r.Code != 0 {
			t.Errorf("person %d: %s", i, r)
		}
	}
	idp.mu.Lock()
	defer idp.mu.Unlock()
	if idp.signIns != people {
		t.Errorf("%d sign-ins for %d people", idp.signIns, people)
	}
}
