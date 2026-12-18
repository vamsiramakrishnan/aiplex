package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

const taskJSON = `{"source":"call(\"db__get\", input)","verify":"call(\"db__get\", input.input) == input.value","input":{"id":9007199254740993},"max_calls":2,"verify_calls":1}`

func TestMCPTaskInvalidInputStaysOffline(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()
	t.Setenv("AIPLEX_URL", server.URL)
	path := filepath.Join(t.TempDir(), "task.json")
	check := func(args ...string) {
		t.Helper()
		out, detail, err := runCLI(t, append([]string{"mcp", "task"}, args...)...)
		if err == nil || out != "" || strings.Contains(detail, "NEVER-ECHO") {
			t.Fatalf("expected local error, got %q %v", out, err)
		}
	}
	for _, task := range []string{
		"null", "{}", taskJSON + "{}",
		taskJSON + strings.Repeat(" ", (512<<10)+1-len(taskJSON)),
		strings.Replace(taskJSON, `"id":`, `"\u0069d":1,"id":`, 1),
		strings.Replace(taskJSON, `"source":`, `"Source":"NEVER-ECHO","source":`, 1),
		strings.Replace(taskJSON, `"source":`, `"contract":null,"source":`, 1),
		strings.Replace(taskJSON, `"source":`, `"unknown":"NEVER-ECHO","source":`, 1),
	} {
		if err := os.WriteFile(path, []byte(task), 0600); err != nil {
			t.Fatal(err)
		}
		check("team", "--plan", path)
	}
	if err := os.WriteFile(path, []byte(taskJSON), 0600); err != nil {
		t.Fatal(err)
	}
	check("team")
	check("../bad", "--get", "x")
	check("team", "--get=")
	check("team", "--run", path)
	check("team", "--plan", path, "--key", "x")
	check("team", "--get", "x", "--plan", path)
	check("team", "--get", "x", "--run", path, "--key", "x")
	check("team", "--run", path, "--key", "a/b")
	check("team", "--run", path, "--key=")
	check("team", "--get", strings.Repeat("x", 65))
	if requests.Load() != 0 {
		t.Fatal("invalid task reached a gateway")
	}
}

func TestMCPTaskReceiptAndExitStatus(t *testing.T) {
	pin := strings.Repeat("a", 64)
	path := filepath.Join(t.TempDir(), "task.json")
	task := strings.Replace(taskJSON, `"source":`, `"contract":"`+pin+`","source":`, 1)
	if err := os.WriteFile(path, []byte(task), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, state string
		wantError     bool
	}{
		{"plan", "planned", false},
		{"run", "passed", false},
		{"run", "failed", true},
		{"run", "incomplete", true},
		{"run", "running", true},
		{"get", "running", false},
		{"get", "failed", false},
		{"get", "incomplete", false},
	} {
		t.Run(tc.method+"-"+tc.state, func(t *testing.T) {
			var count atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				count.Add(1)
				var req struct {
					ID, Method string
					Params     struct {
						Key  string
						Task json.RawMessage
					}
				}
				if r.Method != "POST" || r.URL.Path != "/ap/team/mcp" || r.Header.Get("X-Aiplex-Code-Mode") != "v1" ||
					r.Header.Get("X-Aiplex-Code-Revision") != "" || r.Header.Get("Authorization") != "Bearer test-token" ||
					json.NewDecoder(r.Body).Decode(&req) != nil || req.ID == "" || req.Method != "aiplex/tasks/"+tc.method {
					t.Error("invalid task method, target or identity")
				}
				if (tc.method == "plan" && req.Params.Key != "") || (tc.method != "plan" && req.Params.Key != "ci-42") {
					t.Error("task key mismatch")
				}
				if tc.method == "get" {
					if req.Params.Task != nil {
						t.Error("lookup sent a task")
					}
				} else if payload := string(req.Params.Task); !strings.Contains(payload, "9007199254740993") || !strings.Contains(payload, pin) {
					t.Error("dropped contract pin or lost numeric precision")
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%q,"result":{"id":"server-id","state":%q,"contract":%q}}`, req.ID, tc.state, pin)
			}))
			defer s.Close()
			t.Setenv("AIPLEX_URL", s.URL)
			t.Setenv("AIPLEX_TOKEN", "test-token")
			args := map[string][]string{"plan": {"--plan", path}, "run": {"--run", path, "--key", "ci-42"}, "get": {"--get", "ci-42"}}
			out, detail, err := runCLI(t, append([]string{"mcp", "task", "team"}, args[tc.method]...)...)
			var receipt struct{ State, Contract string }
			if (err != nil) != tc.wantError || json.Unmarshal([]byte(out), &receipt) != nil || receipt.State != tc.state || receipt.Contract != pin {
				t.Fatalf("wrong task verdict or missing receipt: %q, %s", out, detail)
			}
			if count.Load() != 1 {
				t.Fatal("unexpected discovery or retry")
			}
		})
	}
}

func TestMCPTaskNeverDowngradesOrReplays(t *testing.T) {
	pin := strings.Repeat("a", 64)
	path := filepath.Join(t.TempDir(), "task.json")
	task := strings.Replace(taskJSON, `"source":`, `"contract":"`+pin+`","source":`, 1)
	if err := os.WriteFile(path, []byte(task), 0600); err != nil {
		t.Fatal(err)
	}
	for name, reply := range map[string]string{
		"unsupported":     `"error":{"code":-32601,"message":"NEVER-ECHO"}`,
		"disconnect":      "",
		"mismatched pin":  `"result":{"state":"passed","id":"x","contract":"` + strings.Repeat("b", 64) + `"}`,
		"ambiguous state": `"result":{"state":"failed","State":"passed","id":"x","contract":"` + pin + `"}`,
		"wrong operation": `"result":{"state":"planned","id":"x","contract":"` + pin + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			var count atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				count.Add(1)
				var req struct{ ID, Method string }
				if json.NewDecoder(r.Body).Decode(&req) != nil || req.Method != "aiplex/tasks/run" {
					t.Error("unexpected task discovery or fallback")
				}
				if reply == "" {
					panic(http.ErrAbortHandler)
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%q,%s}`, req.ID, reply)
			}))
			defer s.Close()
			t.Setenv("AIPLEX_URL", s.URL)
			out, detail, err := runCLI(t, "mcp", "task", "team", "--run", path, "--key", "ci-42")
			if err == nil || out != "" || strings.Contains(detail, "NEVER-ECHO") || !strings.Contains(detail, "--get ci-42") || count.Load() != 1 {
				t.Fatalf("expected one request and safe recovery guidance, got %d, %q, %v", count.Load(), out, err)
			}
		})
	}
}
