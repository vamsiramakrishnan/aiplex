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

	"github.com/vamsiramakrishnan/aiplex/pkg/mcpcode"
)

func TestMCPCodeInvalidFlagsStayOffline(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()
	t.Setenv("AIPLEX_URL", server.URL)
	for _, args := range [][]string{
		{"code", "team", "--eval", "1", "--run", "-"},
		{"code", "team", "--eval", " "},
		{"code", "team", "--eval", strings.Repeat("a", 8193)},
		{"code", "team", "--run="},
		{"code", "team", "--eval", "1", "--max-calls", "0"},
		{"code", "team", "--eval", "1", "--max-calls", "33"},
		{"code", "../other", "--eval", "1"},
		{"sdk", "../other"},
		{"sdk", "team", "--watch"},
		{"sdk", "team", "--interval", "1s"},
		{"sdk", "team", "--out", "sdk.py", "--watch", "--interval", "999ms"},
		{"sdk", "team", "--out", "sdk.ts", "--watch", "--interval", "25h"},
		{"sdk", "team", "--out", "sdk.js"},
		{"sdk", "team", "--out", "sdk.py", "--anvil", "unexpected"},
	} {
		if out, _, err := runCLI(t, append([]string{"mcp"}, args...)...); err == nil || out != "" {
			t.Errorf("expected failure with empty stdout for %s %s, got %q (%v)", args[0], args[1], out, err)
		}
	}
	if requests.Load() != 0 {
		t.Fatal("invalid arguments reached the gateway")
	}
}

func TestReadProgramRejectsAmbiguousInput(t *testing.T) {
	for _, input := range []string{
		``, `[]`, `null`, `{}`, `{"source":`, `{"source":"1"}{}`,
		`{"source":null}`, `{"source":false}`, `{"source":"   "}`,
		`{"source":"1","source":"2"}`, `{"source":"1","Source":"2"}`,
		`{"source":"1","input":{"a":1,"\u0061":2}}`,
		`{"source":"1","catalog":null}`, `{"source":"1","catalog":""}`,
		`{"source":"1","catalog":0}`, `{"source":"1","Catalog":"NEVER-ECHO"}`,
		`{"source":"1","catalog":"` + strings.Repeat("x", 64) + `"}`,
		`{"source":"1","catalog":"` + strings.Repeat("a", 63) + `"}`,
		`{"source":"1","extra":"NEVER-ECHO"}`,
		`{"source":"` + strings.Repeat("é", 4097) + `"}`,
		`{"source":"` + "\xff" + `"}`,
	} {
		_, err := readProgram(strings.NewReader(input), "-")
		var ce *cliError
		if !errors.As(err, &ce) || ce.code != exitUsage || strings.Contains(err.Error(), "NEVER-ECHO") {
			t.Errorf("expected a safe usage error for %.60q, got %v", input, err)
		}
	}
}

func TestReadProgramPreservesPinAndNumbers(t *testing.T) {
	program := `{"source":"input.id","input":{"id":9007199254740993},"catalog":"\u0061` + strings.Repeat("b", 63) + `"}`
	full := program + strings.Repeat(" ", (512<<10)-len(program))
	p, err := readProgram(strings.NewReader(full), "-")
	if err != nil || p.Source != "input.id" || p.Catalog != "a"+strings.Repeat("b", 63) || p.Input.(map[string]any)["id"] != json.Number("9007199254740993") {
		t.Fatalf("program lost precision or digest: %+v, %v", p, err)
	}
	if _, err := readProgram(strings.NewReader(full+" "), "-"); err == nil {
		t.Fatal("accepted program larger than 512 KiB")
	}
}

func TestMCPCodePinsCallerAcrossDiscoveryAndExecution(t *testing.T) {
	var changed atomic.Bool
	var calls atomic.Int32
	rev := strings.Repeat("c", 64)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     string
			Method string
			Params struct {
				CodeRevision string
				Name         string
				Arguments    json.RawMessage
			}
		}
		if r.URL.Path != "/ap/team/mcp" || json.NewDecoder(r.Body).Decode(&req) != nil {
			t.Error("invalid gateway request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "tools/list":
			scope := strings.Repeat("a", 64)
			if changed.Load() {
				scope = strings.Repeat("b", 64)
			}
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%q,"result":{"tools":[{"name":"db__get","inputSchema":{"type":"object"},"annotations":{"readOnlyHint":true}}],"_meta":{"io.aiplex/codeMode":{"version":1,"scope":%q,"revisions":{"db":%q}}}}}`, req.ID, scope, rev)
		case "tools/call":
			calls.Add(1)
			if req.Params.Name != "db__get" || req.Params.CodeRevision != rev || string(req.Params.Arguments) != `{"id":9007199254740993}` {
				t.Error("wrong tool, revision or arguments")
			}
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%q,"result":{"content":[{"type":"text","text":"ok"}]}}`, req.ID)
		default:
			t.Errorf("unexpected method %q", req.Method)
		}
	}))
	defer server.Close()
	t.Setenv("AIPLEX_URL", server.URL)
	t.Setenv("AIPLEX_TOKEN", "test-token")
	out, detail, err := runCLI(t, "mcp", "sdk", "team")
	var catalog mcpcode.Catalog
	if err != nil || json.Unmarshal([]byte(out), &catalog) != nil || catalog.AccessPoint != "team" || len(catalog.Tools) != 1 || !programDigest.MatchString(catalog.Catalog) {
		t.Fatalf("sdk returned %q, %s", out, detail)
	}
	path := filepath.Join(t.TempDir(), "program.json")
	program := fmt.Sprintf(`{"source":"call(\"db__get\", {\"id\":input.id}).content[0].text","input":{"id":9007199254740993},"catalog":%q}`, catalog.Catalog)
	if err := os.WriteFile(path, []byte(program), 0600); err != nil {
		t.Fatal(err)
	}
	run := func() (string, string, error) {
		return runCLI(t, "mcp", "code", "team", "--run", path, "--max-calls", "1")
	}
	out, detail, err = run()
	var result mcpcode.Result
	if err != nil || json.Unmarshal([]byte(out), &result) != nil || result.Catalog != catalog.Catalog || result.Calls != 1 || result.Value != "ok" {
		t.Fatalf("run returned %q, %s", out, detail)
	}
	session := &codeSession{ap: "team"}
	if _, err := session.discover(t.Context()); err != nil {
		t.Fatal(err)
	}
	changed.Store(true)
	if _, err := session.discover(t.Context()); !errors.Is(err, errCodeTargetChanged) {
		t.Fatalf("long-lived session ignored a caller change: %v", err)
	}
	if out, detail, err := run(); err == nil || out != "" || !strings.Contains(detail, "catalog changed") || calls.Load() != 1 {
		t.Fatalf("stale pin allowed dispatch or output: %q, %s, %d calls", out, detail, calls.Load())
	}
}
