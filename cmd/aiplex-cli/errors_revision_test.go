package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// runExplained runs the CLI against a stub API and returns what a person sees
// for the refusal: the message and hints that reportError prints, and the exit code.
func runExplained(t *testing.T, putStatus int, putBody string, args ...string) (string, int) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"id":"docs","kind":"tool-connection","revision":3,"spec":{}}`))
			return
		}
		w.WriteHeader(putStatus)
		_, _ = w.Write([]byte(putBody))
	}))
	t.Cleanup(server.Close)
	t.Setenv("AIPLEX_URL", server.URL)
	t.Setenv("AIPLEX_TOKEN", "t")
	spec := filepath.Join(t.TempDir(), "spec.json")
	if err := os.WriteFile(spec, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	root := newTestRootCmd(t)
	root.SetArgs(append(args, "-f", spec))
	root.SetOut(new(strings.Builder))
	root.SetErr(new(strings.Builder))
	cmd, err := root.ExecuteC()
	if err == nil {
		t.Fatalf("%v: want a refusal", args)
	}
	var out strings.Builder
	code := reportError(&out, cmd, cmd.Flags().Args(), err)
	return out.String(), code
}

const staleBody = `{"code":"REVISION_CONFLICT","message":"resource revision changed"}`

// What to do after a stale revision depends on the verb (docs/naming.md):
// only a command that reads the current revision itself succeeds when run again.
func TestRevisionConflictAdviceFollowsTheVerb(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		args    []string
		want    []string
		notWant string
	}{
		{"apply reads the revision", 409, staleBody,
			[]string{"resources", "apply", "tool-connection", "docs"},
			[]string{"changed by someone else", "Run the command again", "aiplex resources get tool-connection docs"}, "does not read a newer one"},
		{"apply with a pinned revision", 409, staleBody,
			[]string{"resources", "apply", "tool-connection", "docs", "--expected-revision", "2"},
			[]string{"no longer the one you gave", "does not read a newer one"}, "Run the command again to apply"},
		{"replace", 409, staleBody,
			[]string{"resources", "replace", "tool-connection", "docs", "--expected-revision", "2"},
			[]string{"no longer the one you gave", "does not read a newer one"}, "Run the command again to apply"},
		{"create of an existing resource", 409, staleBody,
			[]string{"resources", "create", "tool-connection", "docs"},
			[]string{"it already exists", "create only creates"}, "Run the command again"},
		{"stale configuration object (412)", 412, `{"code":"REVISION_CONFLICT","message":"configuration changed; reload before retrying"}`,
			[]string{"resources", "apply", "tool-connection", "docs"},
			[]string{"changed by someone else", "Run the command again"}, ""},
		{"no revision sent (PRECONDITION_REQUIRED)", 428, `{"code":"PRECONDITION_REQUIRED","message":"read the current revision and supply If-Match"}`,
			[]string{"resources", "apply", "tool-connection", "docs"},
			[]string{"needs the current revision", "send its revision"}, "changed by someone else"},
		{"no revision sent (REVISION_REQUIRED)", 428, `{"code":"REVISION_REQUIRED","message":"If-Match revision required"}`,
			[]string{"resources", "apply", "tool-connection", "docs"},
			[]string{"needs the current revision"}, "changed by someone else"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			text, code := runExplained(t, tc.status, tc.body, tc.args...)
			if code != exitConflict {
				t.Errorf("exit code %d, want %d", code, exitConflict)
			}
			for _, w := range tc.want {
				if !strings.Contains(text, w) {
					t.Errorf("missing %q in:\n%s", w, text)
				}
			}
			if tc.notWant != "" && strings.Contains(text, tc.notWant) {
				t.Errorf("unexpected %q in:\n%s", tc.notWant, text)
			}
		})
	}
}

// A 409 that is not about a revision is not explained as one: running the
// command again after re-reading does not help.
func TestNonRevisionConflictIsNotExplainedAsStale(t *testing.T) {
	text, code := runExplained(t, 409, `{"code":"ROUTE_IN_USE","message":"remove fallback references before deleting this route"}`,
		"resources", "apply", "tool-connection", "docs")
	if code != exitConflict {
		t.Errorf("exit code %d", code)
	}
	if !strings.Contains(text, "remove fallback references") || strings.Contains(text, "changed by someone else") || strings.Contains(text, "Run the command again") {
		t.Errorf("non-revision conflict explained as stale:\n%s", text)
	}
}
