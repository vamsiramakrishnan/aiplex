package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// revisionStub is an API that holds each access point and budget at one
// revision and answers PUT the way the server does: a write whose If-Match is
// not the current revision is refused with REVISION_CONFLICT. It records the
// requests it saw as "METHOD path If-Match".
type revisionStub struct {
	mu       sync.Mutex
	current  map[string]uint64 // API path -> revision; 0 means it does not exist
	bumpRead bool              // a concurrent writer changes the resource right after each GET
	calls    []string
}

const (
	apStubSpec     = `{"id":"ide","caller_kinds":["user"],"subjects":{},"models":[{"name":"m","surface_ref":"s","native_model":"m"}]}`
	budgetStubSpec = `{"id":"platform","limit":{"unit":"tokens","amount":"5"},"window":{"kind":"calendar","unit":"day","time_zone":"UTC"}}`
)

func stubRecord(path string, revision uint64, spec string) string {
	kind, id := "access-point", strings.TrimPrefix(path, "/api/v1/access-points/")
	if strings.HasPrefix(path, "/api/v1/budgets/") {
		kind, id = "budget", strings.TrimPrefix(path, "/api/v1/budgets/")
	}
	return fmt.Sprintf(`{"tenant_id":"t","kind":%q,"id":%q,"revision":%d,"spec":%s}`, kind, id, revision, spec)
}

func (s *revisionStub) serve(t *testing.T) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/modules" {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.calls = append(s.calls, strings.TrimSpace(r.Method+" "+r.URL.Path+" "+r.Header.Get("If-Match")))
		rev, known := s.current[r.URL.Path]
		if !known {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"NOT_FOUND","message":"not found"}`))
			return
		}
		spec := apStubSpec
		if strings.HasPrefix(r.URL.Path, "/api/v1/budgets/") {
			spec = budgetStubSpec
		}
		switch r.Method {
		case http.MethodGet:
			if rev == 0 {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"code":"NOT_FOUND","message":"not found"}`))
				return
			}
			_, _ = w.Write([]byte(stubRecord(r.URL.Path, rev, spec)))
			if s.bumpRead {
				s.current[r.URL.Path] = rev + 1
			}
		case http.MethodPut:
			if r.Header.Get("If-Match") != strconv.FormatUint(rev, 10) {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"code":"REVISION_CONFLICT","message":"resource revision changed"}`))
				return
			}
			s.current[r.URL.Path] = rev + 1
			_, _ = w.Write([]byte(stubRecord(r.URL.Path, rev+1, string(body))))
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(server.Close)
	t.Setenv("AIPLEX_URL", server.URL)
	t.Setenv("AIPLEX_TOKEN", "t")
}

// runAgainst runs the CLI against the stub and returns what a person sees:
// standard output, the explained error (message and hints) and the exit code,
// and the requests the API received.
func runAgainst(t *testing.T, s *revisionStub, args ...string) (stdout, errText string, code int, calls []string) {
	t.Helper()
	saved := output
	t.Cleanup(func() { output = saved })
	root := newTestRootCmd(t)
	root.SetArgs(args)
	var out strings.Builder
	root.SetOut(&out)
	root.SetErr(new(strings.Builder))
	cmd, err := root.ExecuteC()
	if err != nil {
		var explained strings.Builder
		code = reportError(&explained, cmd, cmd.Flags().Args(), err)
		errText = explained.String()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return out.String(), errText, code, append([]string(nil), s.calls...)
}

func writeTemp(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// The commands that write a whole specification from a file.
var fileApplyCommands = []struct {
	name string
	path string // the API path of the resource
	spec string
	args func(file string) []string
}{
	{"access-points apply", "/api/v1/access-points/ide", apStubSpec,
		func(f string) []string { return []string{"access-points", "apply", "-f", f} }},
	{"budgets update -f", "/api/v1/budgets/platform", budgetStubSpec,
		func(f string) []string { return []string{"budgets", "update", "platform", "-f", f} }},
	{"budgets create --update -f", "/api/v1/budgets/platform", budgetStubSpec,
		func(f string) []string { return []string{"budgets", "create", "platform", "--update", "-f", f} }},
}

// A file that is the record "get -o json" prints carries the revision it was
// read at. That revision is sent as it is: the command does not read a newer
// one, so a stale file is refused instead of replacing what changed since.
func TestFileRecordRevisionIsPinned(t *testing.T) {
	for _, tc := range fileApplyCommands {
		t.Run(tc.name, func(t *testing.T) {
			s := &revisionStub{current: map[string]uint64{tc.path: 4}}
			s.serve(t)
			stale := writeTemp(t, "rec.json", stubRecord(tc.path, 3, tc.spec))
			_, text, code, calls := runAgainst(t, s, tc.args(stale)...)
			if want := "PUT " + tc.path + " 3"; strings.Join(calls, ",") != want {
				t.Fatalf("requests %v, want only %q (no read of the current revision)", calls, want)
			}
			if code != exitConflict {
				t.Errorf("exit code %d, want %d\n%s", code, exitConflict, text)
			}
			for _, want := range []string{"no longer the one you gave", "does not read a newer one"} {
				if !strings.Contains(text, want) {
					t.Errorf("missing %q in:\n%s", want, text)
				}
			}
			for _, notWant := range []string{"Run the command again to apply your change on top of the latest revision", "create only creates"} {
				if strings.Contains(text, notWant) {
					t.Errorf("a stale pinned write must not say %q:\n%s", notWant, text)
				}
			}

			// A record at the current revision is written at it, and the
			// output says the revision was pinned by the file.
			s.calls = nil
			fresh := writeTemp(t, "rec.yaml", "id: "+filepath.Base(tc.path)+"\nrevision: 4\nspec: "+tc.spec+"\n")
			out, text, code, calls := runAgainst(t, s, tc.args(fresh)...)
			if code != 0 || strings.Join(calls, ",") != "PUT "+tc.path+" 4" {
				t.Fatalf("exit %d, requests %v\n%s", code, calls, text)
			}
			if !strings.Contains(out, "Replaced") || !strings.Contains(out, "Expected revision 4, from the file (pinned)") {
				t.Errorf("output does not say which revision was pinned:\n%s", out)
			}
		})
	}
}

// A bare specification keeps its behavior: the current revision is read, then
// written at once with it.
func TestBareSpecificationReadsTheCurrentRevision(t *testing.T) {
	for _, tc := range fileApplyCommands {
		t.Run(tc.name, func(t *testing.T) {
			s := &revisionStub{current: map[string]uint64{tc.path: 4}}
			s.serve(t)
			out, text, code, calls := runAgainst(t, s, tc.args(writeTemp(t, "spec.json", tc.spec))...)
			if want := "GET " + tc.path + ",PUT " + tc.path + " 4"; code != 0 || strings.Join(calls, ",") != want {
				t.Fatalf("exit %d, requests %v, want %q\n%s", code, calls, want, text)
			}
			if !strings.Contains(out, "Expected revision 4, read just before the write") {
				t.Errorf("output does not say the revision was read:\n%s", out)
			}

			// -o json is the saved record, unchanged.
			s.calls = nil
			out, text, code, _ = runAgainst(t, s, append(tc.args(writeTemp(t, "spec.json", tc.spec)), "-o", "json")...)
			var rec map[string]any
			if code != 0 || json.Unmarshal([]byte(out), &rec) != nil || rec["revision"] != float64(6) {
				t.Fatalf("-o json: exit %d\n%s%s", code, out, text)
			}
		})
	}
}

// --expected-revision pins a revision for a bare specification, and must agree
// with a revision in the file: a disagreement is refused before any request.
func TestExpectedRevisionFlag(t *testing.T) {
	for _, tc := range fileApplyCommands {
		t.Run(tc.name, func(t *testing.T) {
			s := &revisionStub{current: map[string]uint64{tc.path: 4}}
			s.serve(t)
			rec := writeTemp(t, "rec.json", stubRecord(tc.path, 3, tc.spec))
			_, text, code, calls := runAgainst(t, s, append(tc.args(rec), "--expected-revision", "5")...)
			if code != exitUsage || len(calls) != 0 {
				t.Fatalf("exit %d, requests %v; want exit %d and no request\n%s", code, calls, exitUsage, text)
			}
			if !strings.Contains(text, "--expected-revision 5") || !strings.Contains(text, "revision 3") {
				t.Errorf("the refusal does not name both revisions:\n%s", text)
			}

			// The same revision in both is fine.
			s.calls = nil
			s.current[tc.path] = 3
			if _, text, code, calls = runAgainst(t, s, append(tc.args(rec), "--expected-revision", "3")...); code != 0 || strings.Join(calls, ",") != "PUT "+tc.path+" 3" {
				t.Fatalf("exit %d, requests %v\n%s", code, calls, text)
			}

			// With a bare specification the flag is pinned: no read.
			s.calls = nil
			s.current[tc.path] = 4
			out, text, code, calls := runAgainst(t, s, append(tc.args(writeTemp(t, "spec.json", tc.spec)), "--expected-revision", "4")...)
			if code != 0 || strings.Join(calls, ",") != "PUT "+tc.path+" 4" {
				t.Fatalf("exit %d, requests %v\n%s", code, calls, text)
			}
			if !strings.Contains(out, "Expected revision 4, from --expected-revision (pinned)") {
				t.Errorf("output:\n%s", out)
			}
		})
	}
}

// Where --expected-revision does not fit the command it is refused before any
// request: budgets update without -f changes named fields at the revision it
// reads, update never creates, and create without --update only creates.
func TestExpectedRevisionRefusedWhereItDoesNotApply(t *testing.T) {
	for _, tc := range []struct {
		name string
		args func(rec string) []string
	}{
		{"budgets update without -f", func(string) []string {
			return []string{"budgets", "update", "platform", "--amount", "9", "--expected-revision", "4"}
		}},
		{"budgets update -f at revision 0", func(string) []string {
			return []string{"budgets", "update", "platform", "-f", writeTemp(t, "spec.json", budgetStubSpec), "--expected-revision", "0"}
		}},
		{"budgets create from a record without --update", func(rec string) []string {
			return []string{"budgets", "create", "platform", "-f", rec}
		}},
		{"budgets create --expected-revision without --update", func(string) []string {
			return []string{"budgets", "create", "platform", "--unit", "tokens", "--amount", "1", "--window", "day", "--expected-revision", "4"}
		}},
		{"access-points create --expected-revision without --update", func(string) []string {
			return []string{"access-points", "create", "ide", "--model", "m=s", "--expected-revision", "4"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &revisionStub{current: map[string]uint64{"/api/v1/budgets/platform": 4, "/api/v1/access-points/ide": 4}}
			s.serve(t)
			rec := writeTemp(t, "rec.json", stubRecord("/api/v1/budgets/platform", 4, budgetStubSpec))
			_, text, code, calls := runAgainst(t, s, tc.args(rec)...)
			if code != exitUsage || len(calls) != 0 {
				t.Fatalf("exit %d, requests %v; want exit %d and no request\n%s", code, calls, exitUsage, text)
			}
		})
	}
}

// access-points create --update takes --expected-revision like budgets create
// --update: the revision is pinned and not read.
func TestAccessPointsCreateUpdatePinsExpectedRevision(t *testing.T) {
	s := &revisionStub{current: map[string]uint64{"/api/v1/access-points/ide": 4}}
	s.serve(t)
	out, text, code, calls := runAgainst(t, s, "access-points", "create", "ide", "--model", "m=s", "--update", "--expected-revision", "4")
	if code != 0 || strings.Join(calls, ",") != "PUT /api/v1/access-points/ide 4" {
		t.Fatalf("exit %d, requests %v\n%s", code, calls, text)
	}
	if !strings.Contains(out, "Replaced access point ide (revision 5)") || !strings.Contains(out, "Expected revision 4, from --expected-revision (pinned)") {
		t.Errorf("output:\n%s", out)
	}
}

// create --update is apply under a create spelling: a conflict after it read
// the revision means the resource changed, not that it exists, and running it
// again reads the new revision.
func TestCreateUpdateConflictIsNotExplainedAsExisting(t *testing.T) {
	for _, args := range [][]string{
		{"budgets", "create", "platform", "--update", "--unit", "tokens", "--amount", "1", "--window", "day"},
		{"access-points", "create", "ide", "--model", "m=s", "--update"},
	} {
		t.Run(strings.Join(args[:2], " "), func(t *testing.T) {
			s := &revisionStub{current: map[string]uint64{"/api/v1/budgets/platform": 4, "/api/v1/access-points/ide": 4}, bumpRead: true}
			s.serve(t)
			_, text, code, _ := runAgainst(t, s, args...)
			if code != exitConflict {
				t.Fatalf("exit %d\n%s", code, text)
			}
			if strings.Contains(text, "create only creates") || !strings.Contains(text, "changed by someone else") || !strings.Contains(text, "Run the command again") {
				t.Errorf("create --update conflict:\n%s", text)
			}
		})
	}
}

// --expected-revision 0 asks for absence: when the resource exists the
// refusal says so rather than calling 0 a stale revision.
func TestExpectedRevisionZeroOnAnExistingResource(t *testing.T) {
	s := &revisionStub{current: map[string]uint64{"/api/v1/access-points/ide": 4}}
	s.serve(t)
	_, text, code, calls := runAgainst(t, s, "access-points", "create", "ide", "--model", "m=s", "--update", "--expected-revision", "0")
	if code != exitConflict || strings.Join(calls, ",") != "PUT /api/v1/access-points/ide 0" {
		t.Fatalf("exit %d, requests %v\n%s", code, calls, text)
	}
	if !strings.Contains(text, "it already exists, and --expected-revision 0 requires that it does not") {
		t.Errorf("refusal:\n%s", text)
	}
}
