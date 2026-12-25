package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// legacyRun runs the CLI against a stub API and returns stderr and the
// requests the API saw ("METHOD path If-Match"), leaving out module discovery.
func legacyRun(t *testing.T, args ...string) (string, []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/modules" {
			mu.Lock()
			seen = append(seen, strings.TrimSpace(r.Method+" "+r.URL.Path+" "+r.Header.Get("If-Match")))
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/modules":
			_, _ = w.Write([]byte(`[{"name":"a2aplex","contract_version":"v1"}]`))
			return
		case r.URL.Path == "/api/v1/a2a/delegations":
			_, _ = w.Write([]byte(`{"id":"d1","caller_agent_id":"a","callee_agent_id":"b","task_type":"t","status":"recorded"}`))
		case r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"id":"docs","kind":"tool-connection","revision":3,"spec":{}}`))
		default:
			_, _ = w.Write([]byte(`{"id":"docs","kind":"tool-connection","revision":4,"spec":{}}`))
		}
	}))
	t.Cleanup(server.Close)
	t.Setenv("AIPLEX_URL", server.URL)
	t.Setenv("AIPLEX_TOKEN", "t")
	saved := output
	output = "json"
	t.Cleanup(func() { output = saved })
	root := newTestRootCmd(t)
	root.SetArgs(args)
	var stderr strings.Builder
	root.SetOut(new(strings.Builder))
	root.SetErr(&stderr)
	if _, err := root.ExecuteC(); err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	mu.Lock()
	defer mu.Unlock()
	return stderr.String(), append([]string(nil), seen...)
}

func specFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "spec.json")
	if err := os.WriteFile(path, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// "a2a delegate" still records, but says it does not hand work to the callee
// and names the canonical spelling. The canonical spelling says nothing extra.
func TestDelegateSpellingSaysItOnlyRecords(t *testing.T) {
	stderr, seen := legacyRun(t, "a2a", "delegate", "--caller", "a", "--callee", "b", "--task", "t")
	if len(seen) != 1 || seen[0] != "POST /api/v1/a2a/delegations" {
		t.Fatalf("requests %v, want one POST to record the delegation", seen)
	}
	for _, want := range []string{`"aiplex a2a delegations record"`, "does not invoke the callee"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr missing %q:\n%s", want, stderr)
		}
	}
	if stderr, _ := legacyRun(t, "a2a", "delegations", "record", "--caller", "a", "--callee", "b", "--task", "t"); stderr != "" {
		t.Errorf("canonical spelling wrote to stderr:\n%s", stderr)
	}
	a2a, _, err := newTestRootCmd(t).Find([]string{"a2a"})
	if err != nil {
		t.Fatal(err)
	}
	for _, sub := range a2a.Commands() {
		if sub.Name() == "delegate" && !sub.Hidden {
			t.Error("a2a delegate is still listed in help")
		}
	}
}

// "resources put" and the positional form keep their behavior (a positional
// revision is pinned, so the current one is not read) and name the
// canonical spelling on stderr.
func TestResourcePutSpellingNamesApply(t *testing.T) {
	spec := specFile(t)

	stderr, seen := legacyRun(t, "resources", "put", "tool-connection", "docs", spec, "2")
	if strings.Join(seen, ",") != "PUT /api/v1/mcp/connections/docs 2" {
		t.Errorf("requests %v, want one PUT pinned at revision 2", seen)
	}
	for _, want := range []string{`"aiplex resources apply"`, "--expected-revision <n>", "pinned"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr missing %q:\n%s", want, stderr)
		}
	}

	stderr, seen = legacyRun(t, "resources", "put", "tool-connection", "docs", "-f", spec)
	if strings.Join(seen, ",") != "GET /api/v1/mcp/connections/docs,PUT /api/v1/mcp/connections/docs 3" {
		t.Errorf("requests %v, want a read of the current revision then one PUT at it", seen)
	}
	if !strings.Contains(stderr, `"aiplex resources apply"`) || strings.Contains(stderr, "arguments") {
		t.Errorf("stderr:\n%s", stderr)
	}

	if stderr, _ := legacyRun(t, "resources", "apply", "tool-connection", "docs", "-f", spec); stderr != "" {
		t.Errorf("canonical spelling wrote to stderr:\n%s", stderr)
	}
}
