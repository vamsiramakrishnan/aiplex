package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

var scopesPrincipal = "principal-" + strings.Repeat("a", 64)

// scopesServer stands in for GET and PUT /auth/users/{id}/scopes. Like the
// API (internal/api/auth.go), a PUT whose If-Match is not the stored revision
// is refused with 412 REVISION_CONFLICT and changes nothing; a write that is
// accepted advances the revision. bumpAfterRead simulates someone else
// changing the grants between the CLI's read and its write.
type scopesServer struct {
	mu            sync.Mutex
	revision      int64
	scopes        []string
	bumpAfterRead bool
	seen          []string // "GET" or "PUT <If-Match>"
}

func (s *scopesServer) start(t *testing.T) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if r.URL.Path != "/auth/users/"+scopesPrincipal+"/scopes" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodGet:
			s.seen = append(s.seen, "GET")
			_ = json.NewEncoder(w).Encode(map[string]any{"user_id": scopesPrincipal, "revision": s.revision, "scopes": s.scopes, "by_plane": map[string][]string{}})
			if s.bumpAfterRead {
				s.revision++
				s.bumpAfterRead = false
			}
		case http.MethodPut:
			s.seen = append(s.seen, "PUT "+r.Header.Get("If-Match"))
			if strings.Trim(r.Header.Get("If-Match"), `"`) != strconv.FormatInt(s.revision, 10) {
				w.WriteHeader(http.StatusPreconditionFailed)
				_, _ = w.Write([]byte(`{"code":"REVISION_CONFLICT","message":"configuration changed; reload before retrying"}`))
				return
			}
			var body struct {
				Scopes []string `json:"scopes"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			s.scopes, s.revision = body.Scopes, s.revision+1
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(server.Close)
	t.Setenv("AIPLEX_URL", server.URL)
	t.Setenv("AIPLEX_TOKEN", "t")
}

// runScopesSet runs "agents user-scopes set" and returns stdout, stderr and,
// for a refusal, what reportError prints and the exit code.
func runScopesSet(t *testing.T, args ...string) (stdout, stderr, refusal string, code int) {
	t.Helper()
	root := newTestRootCmd(t)
	root.SetArgs(append([]string{"agents", "user-scopes", "set", scopesPrincipal}, args...))
	var out, errb strings.Builder
	root.SetOut(&out)
	root.SetErr(&errb)
	cmd, err := root.ExecuteC()
	if err != nil {
		var explained strings.Builder
		code = reportError(&explained, cmd, cmd.Flags().Args(), err)
		refusal = explained.String()
	}
	return out.String(), errb.String(), refusal, code
}

// A pinned write sends the revision the admin gave in one PUT and does not
// read the grants first; the result is read after the write.
func TestUserScopesSetSendsThePinnedRevisionWithoutReading(t *testing.T) {
	s := &scopesServer{revision: 4, scopes: []string{"llm:model:old"}}
	s.start(t)
	stdout, stderr, refusal, _ := runScopesSet(t, "--scopes", "llm:model:new", "--expected-revision", "4")
	if refusal != "" {
		t.Fatal(refusal)
	}
	if strings.Join(s.seen, ",") != "PUT 4,GET" {
		t.Fatalf("requests %v, want one PUT with If-Match 4 and no read before it", s.seen)
	}
	if !strings.Contains(stdout, "Replaced grants for "+scopesPrincipal+" (revision 5)") {
		t.Errorf("stdout:\n%s", stdout)
	}
	if strings.Contains(stderr, "Replacing") {
		t.Errorf("a pinned write described a replacement it did not read:\n%s", stderr)
	}
}

// Without a revision the command reads the current grants, says which it
// removes and adds and that later changes are replaced too, then writes at
// the revision it read. -o json prints the same record as before.
func TestUserScopesSetWithoutRevisionShowsWhatItReplaces(t *testing.T) {
	s := &scopesServer{revision: 5, scopes: []string{"llm:model:old", "mcp:tools:*"}}
	s.start(t)
	stdout, stderr, refusal, _ := runScopesSet(t, "--scopes", "llm:model:new,mcp:tools:*")
	if refusal != "" {
		t.Fatal(refusal)
	}
	if strings.Join(s.seen, ",") != "GET,PUT 5,GET" {
		t.Fatalf("requests %v, want a read, then one PUT at the revision read", s.seen)
	}
	for _, want := range []string{"revision 5", "remove  llm:model:old", "add     llm:model:new", "1 grant unchanged", "since you last read", "--expected-revision"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr missing %q:\n%s", want, stderr)
		}
	}
	if strings.Contains(stderr, "remove  mcp:tools:*") || strings.Contains(stderr, "add     mcp:tools:*") {
		t.Errorf("a kept grant is listed as changed:\n%s", stderr)
	}
	if !strings.Contains(stdout, "Replaced grants for "+scopesPrincipal+" (revision 6)") || strings.Contains(stdout, "Updated") {
		t.Errorf("stdout:\n%s", stdout)
	}

	s.seen = nil
	stdout, _, refusal, _ = runScopesSet(t, "--scopes", "mcp:tools:*", "-o", "json")
	if refusal != "" {
		t.Fatal(refusal)
	}
	var record map[string]any
	if err := json.Unmarshal([]byte(stdout), &record); err != nil {
		t.Fatalf("-o json is not JSON: %v\n%s", err, stdout)
	}
	if record["user_id"] != scopesPrincipal || record["revision"] != float64(7) {
		t.Errorf("-o json record: %v", record)
	}
}

// With nothing stored yet the write is at revision 0 and says Created.
func TestUserScopesSetFirstWriteSaysCreated(t *testing.T) {
	s := &scopesServer{}
	s.start(t)
	stdout, stderr, refusal, _ := runScopesSet(t, "--scopes", "llm:model:new")
	if refusal != "" {
		t.Fatal(refusal)
	}
	if strings.Join(s.seen, ",") != "GET,PUT 0,GET" || !strings.Contains(stdout, "Created grants for "+scopesPrincipal+" (revision 1)") {
		t.Errorf("requests %v, stdout:\n%s", s.seen, stdout)
	}
	if !strings.Contains(stderr, "Creating the grants of "+scopesPrincipal+" (none stored") || !strings.Contains(stderr, "add     llm:model:new") ||
		strings.Contains(stderr, "Replacing") || strings.Contains(stderr, "replaced too") {
		t.Errorf("stderr:\n%s", stderr)
	}
}

// A stale pinned revision is refused, nothing is re-read or retried, and the
// advice does not tell the admin to run the same command again.
func TestUserScopesSetStalePinnedRevisionIsAConflict(t *testing.T) {
	s := &scopesServer{revision: 5, scopes: []string{"llm:model:old"}}
	s.start(t)
	_, _, refusal, code := runScopesSet(t, "--scopes", "llm:model:new", "--expected-revision", "4")
	if code != exitConflict {
		t.Fatalf("exit code %d, want %d:\n%s", code, exitConflict, refusal)
	}
	if strings.Join(s.seen, ",") != "PUT 4" {
		t.Fatalf("requests %v, want only the pinned PUT", s.seen)
	}
	for _, want := range []string{"no longer the one you gave", "does not read a newer one", "Nothing was changed.", "aiplex agents user-scopes get " + scopesPrincipal} {
		if !strings.Contains(refusal, want) {
			t.Errorf("missing %q in:\n%s", want, refusal)
		}
	}
	if strings.Contains(refusal, "Run the command again to apply") {
		t.Errorf("pinned conflict advises a blind rerun:\n%s", refusal)
	}
}

// A change between the command's own read and its write is refused too, and
// the command does not retry on its own.
func TestUserScopesSetChangeAfterItsReadIsAConflict(t *testing.T) {
	s := &scopesServer{revision: 5, scopes: []string{"llm:model:old"}, bumpAfterRead: true}
	s.start(t)
	_, _, refusal, code := runScopesSet(t, "--scopes", "llm:model:new")
	if code != exitConflict || strings.Join(s.seen, ",") != "GET,PUT 5" {
		t.Fatalf("exit code %d, requests %v:\n%s", code, s.seen, refusal)
	}
	if !strings.Contains(refusal, "changed by someone else") {
		t.Errorf("refusal:\n%s", refusal)
	}
}

// get names the principal and the revision that --expected-revision takes.
func TestUserScopesGetShowsPrincipalAndRevision(t *testing.T) {
	s := &scopesServer{revision: 4, scopes: []string{"llm:model:old"}}
	s.start(t)
	root := newTestRootCmd(t)
	root.SetArgs([]string{"agents", "user-scopes", "get", scopesPrincipal})
	var out strings.Builder
	root.SetOut(&out)
	root.SetErr(&strings.Builder{})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Principal: "+scopesPrincipal+" (revision 4)") {
		t.Errorf("get output:\n%s", out.String())
	}
}
