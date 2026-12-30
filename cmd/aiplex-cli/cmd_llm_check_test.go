package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
)

const llmCheckTestToken = "check-token-do-not-print"

// llmCheckServer is a fake server with one access point and two surfaces:
// "chat" and "emb". It counts every request by method and path.
type llmCheckServer struct {
	mu     sync.Mutex
	hits   map[string]int
	status int    // of model requests
	usage  string // JSON of a record's usage; "" means no record
	points string
}

const (
	llmCheckChatPath = "POST /ap/team/v1/chat/completions"
	llmCheckEmbPath  = "POST /ap/team/v1/embeddings"
)

func startLLMCheckServer(t *testing.T) *llmCheckServer {
	t.Helper()
	s := &llmCheckServer{
		hits:   map[string]int{},
		status: http.StatusOK,
		usage:  `{"input_tokens":3,"output_tokens":5}`,
		points: `[{"id":"team","revision":1,"spec":{"id":"team","models":[{"name":"m-chat","surface_ref":"chat"},{"name":"m-emb","surface_ref":"emb"}]}}]`,
	}
	srv := httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(srv.Close)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AIPLEX_URL", srv.URL)
	t.Setenv("AIPLEX_TOKEN", llmCheckTestToken)
	return s
}

func (s *llmCheckServer) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hits[r.Method+" "+r.URL.Path]++
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.URL.Path == "/api/v1/modules":
		_, _ = io.WriteString(w, `[{"name":"llmplex","contract_version":"v1"}]`)
	case r.URL.Path == "/api/v1/access-points/":
		_, _ = io.WriteString(w, s.points)
	case r.URL.Path == "/api/v1/llm/surfaces/":
		_, _ = io.WriteString(w, `[{"id":"chat","revision":1,"spec":{"surface":{"protocol":"openai-chat"}}},{"id":"emb","revision":1,"spec":{"surface":{"protocol":"openai-embeddings"}}}]`)
	case strings.HasPrefix(r.URL.Path, "/ap/"):
		w.Header().Set("X-Aiplex-Request-Id", "req-1")
		if s.status != http.StatusOK {
			w.Header().Set(errorcode.Header, "UPSTREAM_ERROR")
		}
		w.WriteHeader(s.status)
		// A provider body that must not be printed.
		_, _ = io.WriteString(w, `{"error":{"message":"provider-secret-text `+llmCheckTestToken+`"}}`)
	case strings.HasPrefix(r.URL.Path, "/api/v1/usage/"):
		records := []any{}
		if s.usage != "" {
			records = append(records, map[string]any{"id": "rec-1", "usage": json.RawMessage(s.usage)})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"records": records})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// count sums the requests whose "METHOD /path" contains part.
func (s *llmCheckServer) count(part string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for k, v := range s.hits {
		if strings.Contains(k, part) {
			n += v
		}
	}
	return n
}

func runLLMCheck(t *testing.T, extra ...string) (string, string, int) {
	t.Helper()
	return runPoliciesCLI(t, append([]string{"llm", "check-usage"}, extra...)...)
}

func sendLLMCheck(t *testing.T, extra ...string) (string, string, int) {
	t.Helper()
	return runLLMCheck(t, append([]string{"--send-billable-requests", "--access-point", "team"}, extra...)...)
}

func TestLLMCheckUsageNeedsTheBillableFlag(t *testing.T) {
	for name, args := range map[string][]string{
		"absent": {"--access-point", "team"},
		"false":  {"--access-point", "team", "--send-billable-requests=false"},
	} {
		t.Run(name, func(t *testing.T) {
			s := startLLMCheckServer(t)
			_, errText, code := runLLMCheck(t, args...)
			if code != exitUsage || !strings.Contains(errText, "nothing was sent") {
				t.Fatalf("code=%d err=%s", code, errText)
			}
			if n := s.count("/"); n != 0 {
				t.Fatalf("server got %d requests: %v", n, s.hits)
			}
		})
	}
}

func TestLLMCheckUsageNeedsAnAccessPoint(t *testing.T) {
	s := startLLMCheckServer(t)
	_, errText, code := runLLMCheck(t, "--send-billable-requests")
	if code != exitUsage || s.count("/ap/") != 0 {
		t.Fatalf("code=%d err=%s hits=%v", code, errText, s.hits)
	}
}

func TestLLMCheckUsageSendsNothingOnBadSelection(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		code int
	}{
		"unknown access point": {[]string{"--access-point", "typo"}, exitNotFound},
		"unknown surface":      {[]string{"--surface", "typo"}, exitUsage},
		"max out of range":     {[]string{"--max-requests", "501"}, exitUsage},
	} {
		t.Run(name, func(t *testing.T) {
			s := startLLMCheckServer(t)
			_, errText, code := sendLLMCheck(t, tc.args...)
			if code != tc.code || s.count("/ap/") != 0 {
				t.Fatalf("code=%d err=%s hits=%v", code, errText, s.hits)
			}
		})
	}
}

func TestLLMCheckUsageRefusesTooManyRequests(t *testing.T) {
	s := startLLMCheckServer(t)
	_, errText, code := sendLLMCheck(t, "--max-requests", "1")
	if code != exitUsage || !strings.Contains(errText, "2 requests") || s.count("/ap/") != 0 {
		t.Fatalf("code=%d err=%s hits=%v", code, errText, s.hits)
	}
}

func TestLLMCheckUsageAllKnown(t *testing.T) {
	s := startLLMCheckServer(t)
	out, errText, code := sendLLMCheck(t)
	if code != exitOK || !strings.Contains(out, "req-1") || strings.Contains(out, llmCheckUnknown) {
		t.Fatalf("code=%d err=%s out=%s", code, errText, out)
	}
	if s.hits[llmCheckChatPath] != 1 || s.hits[llmCheckEmbPath] != 1 {
		t.Fatalf("hits=%v", s.hits)
	}
}

func TestLLMCheckUsageUnknownFails(t *testing.T) {
	s := startLLMCheckServer(t)
	s.usage = `null`
	out, errText, code := sendLLMCheck(t)
	if code != exitError || !strings.Contains(out, llmCheckUnknown) || !strings.Contains(errText, "2 of 2") {
		t.Fatalf("code=%d err=%s out=%s", code, errText, out)
	}
}

func TestLLMCheckUsageZeroIsKnown(t *testing.T) {
	s := startLLMCheckServer(t)
	s.usage = `{"input_tokens":0,"output_tokens":0}`
	if out, errText, code := sendLLMCheck(t); code != exitOK {
		t.Fatalf("code=%d err=%s out=%s", code, errText, out)
	}
}

func TestLLMCheckUsageUpstreamErrorAndNotChecked(t *testing.T) {
	s := startLLMCheckServer(t)
	s.status = http.StatusBadGateway
	s.points = `[{"id":"team","revision":1,"spec":{"id":"team","models":[{"name":"m-chat","surface_ref":"chat"}]}}]`
	table, errText, code := sendLLMCheck(t)
	if code != exitError || s.count("/api/v1/usage/") != 0 {
		t.Fatalf("code=%d err=%s hits=%v", code, errText, s.hits)
	}
	for _, want := range []string{llmCheckFailed, "HTTP 502 UPSTREAM_ERROR", llmCheckNotChecked} {
		if !strings.Contains(table, want) {
			t.Errorf("output lacks %q:\n%s", want, table)
		}
	}
}

func TestLLMCheckUsageSendsEachProbeOnce(t *testing.T) {
	for name, set := range map[string]func(*llmCheckServer){
		"provider 500": func(s *llmCheckServer) { s.status = http.StatusInternalServerError },
		"no record":    func(s *llmCheckServer) { s.usage = "" },
	} {
		t.Run(name, func(t *testing.T) {
			s := startLLMCheckServer(t)
			set(s)
			_, errText, code := sendLLMCheck(t)
			if code != exitError {
				t.Fatalf("code=%d err=%s", code, errText)
			}
			if s.hits[llmCheckChatPath] != 1 || s.hits[llmCheckEmbPath] != 1 || s.count("/ap/") != 2 {
				t.Fatalf("hits=%v", s.hits)
			}
		})
	}
}

func TestLLMCheckUsageNeverPrintsTheToken(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusUnauthorized} {
		for _, format := range []string{"table", "json"} {
			s := startLLMCheckServer(t)
			s.status = status
			root := newTestRootCmd(t)
			var stdout, stderr strings.Builder
			root.SetOut(&stdout)
			root.SetErr(&stderr)
			root.SetArgs([]string{"llm", "check-usage", "--send-billable-requests", "--access-point", "team", "--debug", "-o", format})
			printed, err := captureStdout(t, root.Execute)
			all := printed + stdout.String() + stderr.String()
			if err != nil {
				all += err.Error()
			}
			if strings.Contains(all, llmCheckTestToken) || strings.Contains(all, "provider-secret-text") {
				t.Fatalf("status %d %s leaked:\n%s", status, format, all)
			}
		}
	}
}
