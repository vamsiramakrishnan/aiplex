package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

// codeOf is the exit code main would return for err.
func codeOf(cmd *cobra.Command, err error) int {
	if err == nil {
		return 0
	}
	return explain(cmd, nil, err).code
}

func noRequests(t *testing.T) *[]spCall {
	t.Helper()
	var calls []spCall
	spServer(t, &calls, map[string]string{})
	return &calls
}

const a2aDelegationJSON = `{"id":"d-1","caller_agent_id":"tutor","callee_agent_id":"research","task_type":"research","status":"running","user_id":"","started_at":"2026-11-01T10:00:00Z","reported_by":"collector"}`

func TestA2AInvokeSendsTheCallAndStreamsTheReply(t *testing.T) {
	release := make(chan struct{})
	var mu sync.Mutex
	var gotBody, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotBody, gotPath = string(b), r.URL.Path
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("X-Request-Id", "req-9")
		_, _ = io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		<-release
		_, _ = io.WriteString(w, "data: second\n\n")
	}))
	defer srv.Close()
	oldURL, oldToken, oldOut := apiURL, token, output
	apiURL, token, output = srv.URL, "t", "table"
	defer func() { apiURL, token, output = oldURL, oldToken, oldOut }()

	pr, pw := io.Pipe()
	cmd := a2aCmd()
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	cmd.SetOut(pw)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"invoke", "bedrock", "--operation", "invoke", "--session", "s-1", "--payload", `{"input": "hello"}`})
	done := make(chan error, 1)
	go func() { err := cmd.Execute(); pw.Close(); done <- err }()

	first := make([]byte, len("data: first\n\n"))
	got := make(chan string, 1)
	go func() { _, _ = io.ReadFull(pr, first); got <- string(first) }()
	select {
	case s := <-got:
		if s != "data: first\n\n" {
			t.Fatalf("first chunk: %q", s)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the first event was not printed while the reply was still open")
	}
	close(release)
	rest, _ := io.ReadAll(pr)
	if err := <-done; err != nil || string(rest) != "data: second\n\n" {
		t.Fatalf("%v %q", err, rest)
	}
	mu.Lock()
	defer mu.Unlock()
	if gotPath != "/api/v1/a2a/connections/bedrock/invoke" {
		t.Fatal(gotPath)
	}
	var sent map[string]any
	if err := json.Unmarshal([]byte(gotBody), &sent); err != nil || sent["operation"] != "invoke" || sent["session_id"] != "s-1" {
		t.Fatalf("%v %s", err, gotBody)
	}
	if p, _ := sent["payload"].(map[string]any); p["input"] != "hello" {
		t.Fatalf("payload not sent as given: %s", gotBody)
	}
}

func TestA2AInvokeJSONOutputIsAnEnvelopeAroundTheRawReply(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{"POST /api/v1/a2a/connections/c1/invoke": `{"answer":42}`})
	output = "json"
	out, err := runSP(t, "", a2aCmd(), "invoke", "c1", "--operation", "invoke")
	if err != nil {
		t.Fatal(err, out)
	}
	var env struct {
		Status      int             `json:"status"`
		ContentType string          `json:"content_type"`
		Body        json.RawMessage `json:"body"`
	}
	if json.Unmarshal([]byte(out), &env) != nil || env.Status != 200 || !strings.Contains(string(env.Body), `"answer"`) {
		t.Fatalf("%s", out)
	}
	if strings.Contains(calls[0].body, "payload") {
		t.Fatalf("no payload was given, none may be sent: %s", calls[0].body)
	}
}

func TestA2AInvokePayloadFileAndStdin(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{"POST /api/v1/a2a/connections/c1/invoke": `{}`})
	if _, err := runSP(t, `{"from":"stdin"}`, a2aCmd(), "invoke", "c1", "--operation", "invoke", "--payload-file", "-"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(calls[0].body, `"from":"stdin"`) {
		t.Fatal(calls[0].body)
	}
	f := filepath.Join(t.TempDir(), "p.json")
	if err := os.WriteFile(f, []byte(`{"from":"file"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runSP(t, "", a2aCmd(), "invoke", "c1", "--operation", "invoke", "--payload-file", f); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(calls[1].body, `"from":"file"`) {
		t.Fatal(calls[1].body)
	}
}

func TestA2AInvokeRefusesBadInputWithExitCode2AndSendsNothing(t *testing.T) {
	calls := noRequests(t)
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.json")
	_ = os.WriteFile(empty, nil, 0o600)
	secret := "sk-live-SECRET-VALUE"
	cases := map[string][]string{
		"no operation":             {"invoke", "c1"},
		"no connection":            {"invoke", "--operation", "invoke"},
		"payload and file":         {"invoke", "c1", "--operation", "invoke", "--payload", "{}", "--payload-file", "-"},
		"payload not JSON":         {"invoke", "c1", "--operation", "invoke", "--payload", `{"k":"` + secret},
		"empty payload":            {"invoke", "c1", "--operation", "invoke", "--payload", ""},
		"empty payload file":       {"invoke", "c1", "--operation", "invoke", "--payload-file", empty},
		"missing payload file":     {"invoke", "c1", "--operation", "invoke", "--payload-file", filepath.Join(dir, "nope.json")},
		"padded operation":         {"invoke", "c1", "--operation", " invoke"},
		"traversal connection ID":  {"invoke", "..", "--operation", "invoke"},
		"slash in connection ID":   {"invoke", "a/b", "--operation", "invoke"},
		"unknown flag":             {"invoke", "c1", "--operation", "invoke", "--nope"},
		"oversized payload (1MiB)": {"invoke", "c1", "--operation", "invoke", "--payload", `"` + strings.Repeat("x", 1<<20) + `"`},
	}
	for name, args := range cases {
		cmd := a2aCmd()
		out, err := runSP(t, "", cmd, args...)
		if err == nil || codeOf(cmd, err) != exitUsage {
			t.Errorf("%s: want exit 2, got %v (code %d)", name, err, codeOf(cmd, err))
			continue
		}
		if strings.Contains(out+err.Error(), secret) {
			t.Errorf("%s: the payload leaked into the error: %v", name, err)
		}
	}
	if len(*calls) != 0 {
		t.Fatalf("requests were sent: %+v", *calls)
	}
}

func TestA2AInvokeMapsServerRefusals(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		_, _ = io.WriteString(w, `{"code":"ACTION_DENIED","message":"missing a2a:agent:c1:invoke"}`)
	}))
	defer srv.Close()
	old := apiURL
	apiURL = srv.URL
	defer func() { apiURL = old }()
	cmd := a2aCmd()
	_, err := runSP(t, "", cmd, "invoke", "c1", "--operation", "invoke", "--payload", `{"k":"SECRETISH"}`)
	if codeOf(cmd, err) != exitAuth || strings.Contains(err.Error(), "SECRETISH") {
		t.Fatalf("%v", err)
	}
}

func TestA2ADelegationsListFiltersAndStatesWhatItShows(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{"GET /api/v1/a2a/delegations": "[" + a2aDelegationJSON + `,{"id":"d-2","caller_agent_id":"a","callee_agent_id":"b","task_type":"t","status":"completed","started_at":"2026-11-01T10:00:00Z","completed_at":"2026-11-01T10:00:02Z","duration_ms":2000}]`})
	out, err := runSP(t, "", a2aCmd(), "delegations", "list", "--agent", "tutor", "--limit", "2")
	if err != nil {
		t.Fatal(err, out)
	}
	if calls[0].query != "agent_id=tutor&limit=2" {
		t.Fatal(calls[0].query)
	}
	// Running has no duration yet: unknown, not 0. Completed shows its own.
	lines := strings.Split(out, "\n")
	var d1, d2 string
	for _, l := range lines {
		if strings.HasPrefix(l, "d-1") {
			d1 = l
		}
		if strings.HasPrefix(l, "d-2") {
			d2 = l
		}
	}
	if d1 == "" || strings.Contains(d1, "0ms") || !strings.Contains(d1, "unknown") || !strings.Contains(d2, "2000ms") {
		t.Fatalf("\n%s", out)
	}
	if !strings.Contains(out, "reported history") || !strings.Contains(out, "not proof") {
		t.Fatalf("the reported-history caveat is missing:\n%s", out)
	}
	if !strings.Contains(out, "limit") {
		t.Fatalf("a full page must say it may be truncated:\n%s", out)
	}
}

func TestA2ADelegationsListRejectsBadLimitBeforeSending(t *testing.T) {
	calls := noRequests(t)
	for _, limit := range []string{"0", "-3", "1001", "abc"} {
		cmd := a2aCmd()
		_, err := runSP(t, "", cmd, "delegations", "list", "--limit", limit)
		if err == nil || codeOf(cmd, err) != exitUsage {
			t.Errorf("--limit %s: %v (code %d)", limit, err, codeOf(cmd, err))
		}
	}
	cmd := a2aCmd()
	if _, err := runSP(t, "", cmd, "delegations", "list", "--agent", " x"); codeOf(cmd, err) != exitUsage {
		t.Errorf("padded agent: %v", err)
	}
	if len(*calls) != 0 {
		t.Fatalf("%+v", *calls)
	}
}

func TestA2ADelegationsListJSONAndEmpty(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{"GET /api/v1/a2a/delegations": "[]"})
	out, err := runSP(t, "", a2aCmd(), "delegations", "list", "--agent", "ghost")
	if err != nil || !strings.Contains(out, "No delegations for agent ghost") {
		t.Fatal(out, err)
	}
	output = "json"
	out, err = runSP(t, "", a2aCmd(), "delegations", "list")
	if err != nil || strings.TrimSpace(out) != "[]" {
		t.Fatalf("%q %v", out, err)
	}
}

func TestA2ADelegationsGetAndChain(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/a2a/delegations/d-1":       a2aDelegationJSON,
		"GET /api/v1/a2a/delegations/d-1/chain": `{"root":` + a2aDelegationJSON + `,"children":[{"id":"d-3","caller_agent_id":"research","callee_agent_id":"search","task_type":"q","status":"failed","started_at":"2026-11-01T10:00:01Z"}],"depth":2,"total_duration_ms":0}`,
	})
	out, err := runSP(t, "", a2aCmd(), "delegations", "get", "d-1")
	if err != nil || !strings.Contains(out, "tutor") || !strings.Contains(out, "Reported user:   -") || !strings.Contains(out, "not proof") {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "Duration:        unknown") || strings.Contains(out, "0ms") {
		t.Fatalf("an unknown duration must not print as 0:\n%s", out)
	}
	out, err = runSP(t, "", a2aCmd(), "delegations", "chain", "d-1")
	if err != nil || !strings.Contains(out, "tutor -> research") || !strings.Contains(out, "research -> search") || !strings.Contains(out, "not proof") {
		t.Fatalf("%v\n%s", err, out)
	}
	cmd := a2aCmd()
	if _, err = runSP(t, "", cmd, "delegations", "get", "missing"); codeOf(cmd, err) != exitNotFound {
		t.Fatalf("%v", err)
	}
	for _, bad := range []string{"..", "a/b"} {
		for _, verb := range []string{"get", "chain"} {
			cmd = a2aCmd()
			if _, err = runSP(t, "", cmd, "delegations", verb, bad); codeOf(cmd, err) != exitUsage {
				t.Errorf("%s %q: %v", verb, bad, err)
			}
		}
	}
}

func TestA2ADelegationsUpdate(t *testing.T) {
	failedRunning := strings.Replace(a2aDelegationJSON, `"status":"running"`, `"status":"running","error":"timeout upstream"`, 1)
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/a2a/delegations/d-1":   a2aDelegationJSON,
		"PATCH /api/v1/a2a/delegations/d-1": strings.Replace(a2aDelegationJSON, `"running"`, `"completed"`, 1),
		"GET /api/v1/a2a/delegations/d-2":   failedRunning,
		"PATCH /api/v1/a2a/delegations/d-2": failedRunning,
	})
	out, err := runSP(t, "", a2aCmd(), "delegations", "update", "d-1", "--status", "completed")
	if err != nil || !strings.Contains(out, "running -> completed") {
		t.Fatalf("%v\n%s", err, out)
	}
	last := calls[len(calls)-1]
	if last.method != "PATCH" || last.body != `{"status":"completed"}` {
		t.Fatalf("%+v", last)
	}

	// d-2 holds an error text; the PATCH replaces it, so it must be stated.
	n := len(calls)
	cmd := a2aCmd()
	_, err = runSP(t, "", cmd, "delegations", "update", "d-2", "--status", "failed")
	if err == nil || codeOf(cmd, err) != exitUsage || !strings.Contains(err.Error(), "timeout upstream") {
		t.Fatalf("silently dropping the stored error must be refused: %v", err)
	}
	for _, c := range calls[n:] {
		if c.method == "PATCH" {
			t.Fatalf("PATCH sent: %+v", c)
		}
	}
	if _, err = runSP(t, "", a2aCmd(), "delegations", "update", "d-2", "--status", "failed", "--error", "gave up"); err != nil {
		t.Fatal(err)
	}
	if last = calls[len(calls)-1]; last.body != `{"status":"failed","error":"gave up"}` {
		t.Fatalf("%+v", last)
	}
	if _, err = runSP(t, "", a2aCmd(), "delegations", "update", "d-2", "--status", "failed", "--clear-error"); err != nil {
		t.Fatal(err)
	}
	if last = calls[len(calls)-1]; last.body != `{"status":"failed"}` {
		t.Fatalf("%+v", last)
	}

	n = len(calls)
	for name, args := range map[string][]string{
		"no status":       {"delegations", "update", "d-1"},
		"bad status":      {"delegations", "update", "d-1", "--status", "done"},
		"error and clear": {"delegations", "update", "d-1", "--status", "failed", "--error", "x", "--clear-error"},
		"bad id":          {"delegations", "update", "../x", "--status", "failed"},
		"long error":      {"delegations", "update", "d-1", "--status", "failed", "--error", strings.Repeat("x", 8193)},
	} {
		cmd = a2aCmd()
		if _, err = runSP(t, "", cmd, args...); err == nil || codeOf(cmd, err) != exitUsage {
			t.Errorf("%s: %v (code %d)", name, err, codeOf(cmd, err))
		}
	}
	for _, c := range calls[n:] {
		if c.method == "PATCH" {
			t.Fatalf("PATCH sent for refused input: %+v", c)
		}
	}
}

const a2aConnRecord = `{"tenant_id":"t","kind":"agent-connection","id":"bedrock","revision":4,"spec":{"id":"bedrock","provider":"aws-agentcore-runtime","endpoint":"https://bedrock-agentcore.us-east-1.amazonaws.com","resource_id":"arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/r1","identity_ref":"aws-prod","region":"us-east-1","governance_mode":"observe"}}`

func TestA2AConnectionsListGetDelete(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/a2a/connections/":           "[" + a2aConnRecord + `,{"tenant_id":"t","kind":"agent-connection","id":"odd","revision":1,"spec":{}}]`,
		"GET /api/v1/a2a/connections/bedrock":    a2aConnRecord,
		"DELETE /api/v1/a2a/connections/bedrock": "204",
	})
	out, err := runSP(t, "", a2aCmd(), "connections", "list")
	if err != nil || !strings.Contains(out, "bedrock") || !strings.Contains(out, "aws-agentcore-runtime") || !strings.Contains(out, "aws-prod") {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "unknown") {
		t.Fatalf("a connection without a provider must show it as unknown:\n%s", out)
	}
	out, err = runSP(t, "", a2aCmd(), "connections", "get", "bedrock")
	if err != nil || !strings.Contains(out, "Agent connection bedrock (revision 4)") || !strings.Contains(out, "Identity:") || !strings.Contains(out, "aws-prod") {
		t.Fatalf("%v\n%s", err, out)
	}
	output = "json"
	out, err = runSP(t, "", a2aCmd(), "connections", "get", "bedrock")
	var rec map[string]any
	if err != nil || json.Unmarshal([]byte(out), &rec) != nil || rec["revision"] != float64(4) {
		t.Fatalf("%v\n%s", err, out)
	}
	output = "table"

	cmd := a2aCmd()
	if _, err = runSP(t, "", cmd, "connections", "delete", "bedrock"); err == nil || codeOf(cmd, err) != exitUsage {
		t.Fatalf("delete without --yes and without a terminal must be refused with exit 2: %v", err)
	}
	for _, c := range calls {
		if c.method == "DELETE" {
			t.Fatal("deleted without confirmation")
		}
	}
	out, err = runSP(t, "", a2aCmd(), "connections", "delete", "bedrock", "--yes")
	if err != nil || !strings.Contains(out, "Deleted agent connection bedrock") {
		t.Fatalf("%v\n%s", err, out)
	}
	if last := calls[len(calls)-1]; last.method != "DELETE" || last.ifMatch != "4" {
		t.Fatalf("delete must carry the revision it read: %+v", last)
	}
	cmd = a2aCmd()
	if _, err = runSP(t, "", cmd, "connections", "get", "../x"); codeOf(cmd, err) != exitUsage {
		t.Fatalf("%v", err)
	}
}

func TestA2AExistingDelegationCommandsStillWork(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/a2a/delegations":     "[" + a2aDelegationJSON + "]",
		"GET /api/v1/a2a/delegations/d-1": a2aDelegationJSON,
	})
	for _, c := range []*cobra.Command{listCmd(), getCmd()} {
		args := []string{"delegations"}
		if c.Name() == "get" {
			args = []string{"delegation", "d-1"}
		}
		var buf bytes.Buffer
		old := os.Stdout
		r, w, _ := os.Pipe()
		os.Stdout = w
		out, err := runSP(t, "", c, args...)
		_ = w.Close()
		os.Stdout = old
		_, _ = buf.ReadFrom(r)
		// "list delegations" writes to the command's output, "get delegation" to stdout.
		if got := buf.String() + out; err != nil || !strings.Contains(got, "tutor") || !strings.Contains(got, "collector") {
			t.Fatalf("%s: %v\n%s", c.Name(), err, got)
		}
	}
}

func chainOut(t *testing.T, body string) string {
	t.Helper()
	var calls []spCall
	spServer(t, &calls, map[string]string{"GET /api/v1/a2a/delegations/c/chain": body})
	out, err := runSP(t, "", a2aCmd(), "delegations", "chain", "c")
	if err != nil {
		t.Fatal(err, out)
	}
	return out
}

func span(id, status string, durationMs int, finished bool) string {
	done := ""
	if finished {
		done = `,"completed_at":"2026-11-01T10:00:09Z"`
	}
	return fmt.Sprintf(`{"id":%q,"caller_agent_id":"a","callee_agent_id":"b","task_type":"t","status":%q,"started_at":"2026-11-01T10:00:00Z","duration_ms":%d%s}`, id, status, durationMs, done)
}

func TestA2AChainSpanTimeSaysWhatItLeavesOut(t *testing.T) {
	// Every span finished: the total, including a real zero.
	out := chainOut(t, `{"root":`+span("r", "completed", 1500, true)+`,"children":[`+span("c", "completed", 0, true)+`],"depth":2,"total_duration_ms":1500}`)
	if !strings.Contains(out, "recorded span time 1500ms (") || strings.Contains(out, "not counted") {
		t.Fatal(out)
	}
	out = chainOut(t, `{"root":`+span("r", "completed", 0, true)+`,"depth":1,"total_duration_ms":0}`)
	if !strings.Contains(out, "recorded span time 0ms (") {
		t.Fatalf("a finished span of 0ms is 0ms:\n%s", out)
	}
	// Some unfinished: the known total and how many are left out. The API's
	// own total is deliberately wrong here to show it is not trusted.
	out = chainOut(t, `{"root":`+span("r", "completed", 1500, true)+`,"children":[`+span("c", "running", 0, false)+`,`+span("d", "pending", 0, false)+`],"depth":2,"total_duration_ms":99999}`)
	if !strings.Contains(out, "1500ms for 1 of 3 spans (2 unfinished or without a duration are not counted") || strings.Contains(out, "99999") {
		t.Fatal(out)
	}
	// Nothing finished: unknown, with the count.
	out = chainOut(t, `{"root":`+span("r", "running", 0, false)+`,"children":[`+span("c", "pending", 0, false)+`],"depth":2,"total_duration_ms":0}`)
	if !strings.Contains(out, "recorded span time unknown (2 of 2 spans unfinished") || strings.Contains(out, "0ms") {
		t.Fatal(out)
	}
}

func TestA2ADelegationsUpdateValidatesFlagsBeforeAnyRequest(t *testing.T) {
	calls := noRequests(t)
	for name, args := range map[string][]string{
		"bad status": {"delegations", "update", "d-1", "--status", "done"},
		"long error": {"delegations", "update", "d-1", "--status", "failed", "--error", strings.Repeat("x", 8193)},
	} {
		cmd := a2aCmd()
		if _, err := runSP(t, "", cmd, args...); err == nil || codeOf(cmd, err) != exitUsage {
			t.Errorf("%s: %v (code %d)", name, err, codeOf(cmd, err))
		}
	}
	if len(*calls) != 0 {
		t.Fatalf("requests were sent: %+v", *calls)
	}
}

func TestA2AInvokeYAMLAndPlainTextReplies(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{"POST /api/v1/a2a/connections/c1/invoke": `{"answer":{"text":"forty-two"},"n":42}`, "POST /api/v1/a2a/connections/c2/invoke": "just some text"})
	output = "yaml"
	out, err := runSP(t, "", a2aCmd(), "invoke", "c1", "--operation", "invoke")
	if err != nil || !strings.Contains(out, "status: 200") || !strings.Contains(out, "text: forty-two") || !strings.Contains(out, "\"n\": 42") || strings.Contains(out, "- 123") {
		t.Fatalf("the body must be structured YAML:\n%s %v", out, err)
	}
	out, err = runSP(t, "", a2aCmd(), "invoke", "c2", "--operation", "invoke")
	if err != nil || !strings.Contains(out, "body: just some text") {
		t.Fatalf("plain text must print as a string:\n%s %v", out, err)
	}
	output = "json"
	out, err = runSP(t, "", a2aCmd(), "invoke", "c2", "--operation", "invoke")
	if err != nil || !strings.Contains(out, `"body": "just some text"`) {
		t.Fatalf("%s %v", out, err)
	}
}

// The SDK refuses a malformed ID before sending; commands that were not
// written for A2APlex must exit 2 (invalid input), as docs/cli.md says.
func TestBadIDsInOtherCommandsExitWithUsageCode(t *testing.T) {
	calls := noRequests(t)
	for _, tc := range []struct {
		cmd  func() *cobra.Command
		args []string
	}{
		{accessPointsCmd, []string{"get", "../x"}},
		{budgetsCmd, []string{"get", "a%2Fb"}},
	} {
		cmd := tc.cmd()
		_, err := runSP(t, "", cmd, tc.args...)
		if err == nil || codeOf(cmd, err) != exitUsage {
			t.Errorf("%v: %v (code %d)", tc.args, err, codeOf(cmd, err))
		}
	}
	if len(*calls) != 0 {
		t.Fatalf("requests were sent: %+v", *calls)
	}
}

func TestA2ASharedAgentsAccessPointInvokeAndSkillsPlexUsage(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"POST /api/v1/a2a/shared":                    `{"id":"pr-reviewer","name":"pr-reviewer","revision":1,"visibility":"shared","latest_version":"1.0.0","latest_digest":"sha256:111","trust":{"tier":"unverified","total_managed_uses":0}}`,
		"POST /ap/local/agents/pr-reviewer/invoke":   `{"agent_id":"pr-reviewer","version":"1.0.0","digest":"sha256:111","request_id":"req-ag-1","output":"Patch looks clean.","trust":{"tier":"emerging","total_managed_uses":6}}`,
		"GET /api/v1/a2a/shared/pr-reviewer/trust":   `{"tier":"unverified","digest":"sha256:111","total_managed_uses":0}`,
		"POST /ap/local/agents/bedrock/invoke":       `{"reply":"from-ap"}`,
		"PUT /api/v1/a2a/connections/bedrock/shares": `{"connection_id":"bedrock","tenant_id":"t","visibility":"shared","revision":2,"grants":[{"subject_kind":"group","subject":"eng","verbs":["read","invoke"]}],"trust":{"tier":"trusted","total_managed_uses":22}}`,
		"GET /api/v1/a2a/connections/bedrock/trust":  `{"tier":"trusted","total_managed_uses":22}`,
		"GET /api/v1/usage/summary":                  `{"group_by":["skill","resource_digest"],"records_scanned":3,"groups":[{"key":{"skill":"go-review","resource_digest":"sha256:abc"},"records":3,"requests":3,"distinct_principals":2,"tokens":{},"tokens_unknown":{},"cost":[]}]}`,
		"GET /api/v1/usage/records":                  `{"records":[{"id":"ul_child","plane":"skillsplex","skill_name":"go-review","resource_digest":"sha256:abc","parent_request_id":"req-ag-1","status":"ok","source":"managed","requests":1,"started_at":"2026-11-01T10:00:00Z","finished_at":"2026-11-01T10:00:01Z","cost":{"basis":"unknown"}}]}`,

		"POST /api/v1/a2a/connections/bedrock/quarantine":   `{"quarantine":{"active":true,"reason":"under review"},"trust":{"tier":"quarantined","quarantined":true}}`,
		"DELETE /api/v1/a2a/connections/bedrock/quarantine": `{"quarantine":{"active":false},"trust":{"tier":"unverified"}}`,
	})

	out, err := runSP(t, "", a2aCmd(), "shared", "create", "pr-reviewer", "--model", "mock-gpt", "--instructions", "Check Go diffs.", "--skill-pin", "go-review@1.0.0|emerging", "--visibility", "shared")
	if err != nil || !strings.Contains(out, "Created shared agent pr-reviewer") {
		t.Fatalf("a2a shared create: %v\n%s", err, out)
	}

	out, err = runSP(t, "", a2aCmd(), "shared", "invoke", "pr-reviewer", "--access-point", "local", "--input", "Review this diff")
	if err != nil || !strings.Contains(out, "Patch looks clean.") {
		t.Fatalf("a2a shared invoke: %v\n%s", err, out)
	}

	out, err = runSP(t, "", a2aCmd(), "shared", "trust", "pr-reviewer")
	if err != nil || !strings.Contains(out, "Success rate:          unknown") {
		t.Fatalf("a2a shared trust: %v\n%s", err, out)
	}

	out, err = runSP(t, "", a2aCmd(), "invoke", "bedrock", "--access-point", "local", "--operation", "invoke", "--payload", `{"input":"hi"}`)
	if err != nil || !strings.Contains(out, `"from-ap"`) {
		t.Fatalf("a2a invoke --access-point: %v\n%s", err, out)
	}

	out, err = runSP(t, "", a2aCmd(), "connections", "share", "bedrock", "--visibility", "shared", "--grant", "group:eng:read,invoke")
	if err != nil || !strings.Contains(out, "Updated sharing on agent connection bedrock") {
		t.Fatalf("a2a connections share: %v\n%s", err, out)
	}

	out, err = runSP(t, "", a2aCmd(), "connections", "trust", "bedrock")
	if err != nil || !strings.Contains(out, "trusted") {
		t.Fatalf("a2a connections trust: %v\n%s", err, out)
	}

	out, err = runSP(t, "", a2aCmd(), "connections", "quarantine", "bedrock", "--reason", "under review")
	if err != nil || !strings.Contains(out, "Quarantined agent connection bedrock: under review") {
		t.Fatalf("a2a connections quarantine: %v\n%s", err, out)
	}
	out, err = runSP(t, "", a2aCmd(), "connections", "quarantine", "bedrock", "--clear")
	if err != nil || !strings.Contains(out, "Cleared quarantine on agent connection bedrock (current tier: unverified)") {
		t.Fatalf("a2a connections quarantine --clear: %v\n%s", err, out)
	}

	// Verify usage summary --plane skillsplex --by skill,digest & unknown success_rate in wide output.
	runUsageCapture := func(outMode string, args ...string) string {
		output = outMode
		old := os.Stdout
		r, w, _ := os.Pipe()
		os.Stdout = w
		_, uerr := runSP(t, "", usageCmd(), args...)
		_ = w.Close()
		os.Stdout = old
		if uerr != nil {
			t.Fatalf("usage %v: %v", args, uerr)
		}
		var b bytes.Buffer
		_, _ = b.ReadFrom(r)
		return b.String()
	}
	sumOut := runUsageCapture("wide", "summary", "--plane", "skillsplex", "--by", "skill,digest")
	if last := calls[len(calls)-1]; !strings.Contains(last.query, "plane=skillsplex") || !strings.Contains(last.query, "group_by=skill%2Cresource_digest") {
		t.Fatalf("unexpected usage summary query: %+v", last)
	}
	if !strings.Contains(sumOut, "SUCCESS RATE") || !strings.Contains(sumOut, "unknown") || strings.Contains(sumOut, "0.0%") {
		t.Fatalf("expected unknown success rate in wide summary:\n%s", sumOut)
	}

	recOut := runUsageCapture("json", "records", "--parent-request-id", "req-ag-1", "--plane", "skillsplex")
	if !strings.Contains(recOut, `"skill_name": "go-review"`) {
		t.Fatalf("usage records --parent-request-id:\n%s", recOut)
	}
}

// The verified reporter is the one identity on a delegation the API takes from
// a credential, so the default table shows it; caller and callee stay as
// reported. -o json is the API's record as it was.
func TestA2ADelegationsListShowsTheVerifiedReporterByDefault(t *testing.T) {
	unreported := `{"id":"d-9","caller_agent_id":"a","callee_agent_id":"b","task_type":"t","status":"pending","started_at":"2026-11-01T10:00:00Z"}`
	var calls []spCall
	spServer(t, &calls, map[string]string{"GET /api/v1/a2a/delegations": "[" + a2aDelegationJSON + "," + unreported + "]"})
	out, err := runSP(t, "", a2aCmd(), "delegations", "list")
	if err != nil {
		t.Fatal(err, out)
	}
	if !strings.Contains(out, "REPORTED BY") {
		t.Fatalf("the default table must show REPORTED BY:\n%s", out)
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "d-1") && !strings.Contains(l, "collector") {
			t.Fatalf("the reporter is missing from its row:\n%s", out)
		}
		if strings.HasPrefix(l, "d-9") && !strings.Contains(l, "unknown") {
			t.Fatalf("a record with no verified reporter must say unknown:\n%s", out)
		}
	}
	if !strings.Contains(out, "as reported and not verified") {
		t.Fatalf("the footer must say caller, callee and user are as reported:\n%s", out)
	}

	out, err = runSP(t, "", listCmd(), "delegations")
	if err != nil || !strings.Contains(out, "REPORTED BY") || !strings.Contains(out, "collector") {
		t.Fatalf("aiplex list delegations must show the same columns: %v\n%s", err, out)
	}

	output = "json"
	out, err = runSP(t, "", a2aCmd(), "delegations", "list")
	var rows []map[string]any
	if err != nil || json.Unmarshal([]byte(out), &rows) != nil || len(rows) != 2 {
		t.Fatalf("%v\n%s", err, out)
	}
	if rows[0]["reported_by"] != "collector" || rows[0]["caller_agent_id"] != "tutor" {
		t.Fatalf("-o json must carry the API's fields unchanged: %v", rows[0])
	}
	if _, ok := rows[1]["reported_by"]; ok {
		t.Fatalf("-o json must not invent a reporter: %v", rows[1])
	}
}

func TestA2ADelegationsGetLabelsReportedValuesAndTheVerifiedReporter(t *testing.T) {
	withUser := strings.Replace(a2aDelegationJSON, `"user_id":""`, `"user_id":"alice"`, 1)
	unreported := `{"id":"d-9","caller_agent_id":"a","callee_agent_id":"b","task_type":"t","status":"pending","started_at":"2026-11-01T10:00:00Z"}`
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/a2a/delegations/d-1": withUser,
		"GET /api/v1/a2a/delegations/d-9": unreported,
	})
	out, err := runSP(t, "", a2aCmd(), "delegations", "get", "d-1")
	if err != nil {
		t.Fatal(err, out)
	}
	for _, want := range []string{"Reported caller: tutor", "Reported callee: research", "Reported user:   alice", "Reported by:     collector (verified)"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	for _, bare := range []string{"  Caller:", "  Callee:", "  User:"} {
		if strings.Contains(out, bare) {
			t.Errorf("%q reads as a verified identity:\n%s", bare, out)
		}
	}
	out, err = runSP(t, "", a2aCmd(), "delegations", "get", "d-9")
	if err != nil || !strings.Contains(out, "Reported by:     unknown (no verified reporter") {
		t.Fatalf("a record without a verified reporter must say so: %v\n%s", err, out)
	}
}

func TestA2ADelegationRecordSaysValuesAreReportedAndNothingRan(t *testing.T) {
	cmd := a2aCmd()
	rec, _, err := cmd.Find([]string{"delegations", "record"})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"caller", "callee", "user"} {
		if u := rec.Flags().Lookup(name).Usage; !strings.Contains(u, "as reported; not verified") {
			t.Errorf("--%s help %q must say the value is as reported and not verified", name, u)
		}
	}
	var calls []spCall
	spServer(t, &calls, map[string]string{"POST /api/v1/a2a/delegations": a2aDelegationJSON})
	out, err := runSP(t, "", a2aCmd(), "delegations", "record", "--caller", "tutor", "--callee", "research", "--task", "research")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"No agent was invoked", "Reported caller: tutor", "Reported by:     collector (verified)"} {
		if !strings.Contains(out, want) {
			t.Errorf("record output missing %q:\n%s", want, out)
		}
	}
}

// --tool-ref and --subagent-ref are stored with the version and read by
// nothing at run time; --delegate is a real managed invocation. The help and
// "shared get" must say which is which.
func TestA2ASharedAgentFlagsSayWhatRunsAndWhatIsOnlyDeclared(t *testing.T) {
	for _, verb := range []string{"create", "publish"} {
		c, _, err := a2aCmd().Find([]string{"shared", verb})
		if err != nil {
			t.Fatal(err)
		}
		for flag, want := range map[string][]string{
			"tool-ref":     {"not called"},
			"subagent-ref": {"not called or spawned"},
			"delegate":     {"invokes", "records no delegation history"},
		} {
			u := c.Flags().Lookup(flag).Usage
			for _, w := range want {
				if !strings.Contains(u, w) {
					t.Errorf("shared %s --%s help %q must contain %q", verb, flag, u, w)
				}
			}
		}
		if !strings.Contains(c.Long, "Nothing calls those") {
			t.Errorf("shared %s help must say references are not executed:\n%s", verb, c.Long)
		}
	}

	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/a2a/shared/orchestrator": `{"id":"orchestrator","name":"orchestrator","revision":2,"visibility":"shared","latest_version":"1.0.0","latest_digest":"sha256:222","spec":{"name":"orchestrator","delegate_connection_id":"bedrock","tool_refs":["github.search","jira.create"],"subagent_refs":["researcher"]},"trust":{"tier":"unverified","total_managed_uses":0}}`,
	})
	out, err := runSP(t, "", a2aCmd(), "shared", "get", "orchestrator")
	if err != nil {
		t.Fatal(err, out)
	}
	for _, want := range []string{
		"Invokes:        agent connection bedrock when run",
		"Tool refs:      github.search, jira.create (declared, not executed",
		"Subagent refs:  researcher (declared, not executed",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("shared get missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Delegates to") {
		t.Errorf("--delegate is an invocation, not a delegation record:\n%s", out)
	}
}

func TestA2ASharedPartialDelegationRecoveryKeepsRoot(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"code":"DELEGATION_DENIED","message":"pinned child access refused","request_id":"req-root","details":{"delegation_run_id":"run-server","completed_children":[{"agent_id":"first","request_id":"req-first"}]}}`)
	}))
	defer server.Close()
	t.Setenv("AIPLEX_URL", server.URL)
	cmd := a2aCmd()
	_, err := runSP(t, "", cmd, "shared", "invoke", "review", "--access-point", "team", "--input", "hello")
	if err == nil {
		t.Fatal("partial run appeared successful")
	}
	ce := explain(cmd, nil, err)
	text := strings.Join(ce.hints, " ")
	if ce.code != exitAuth || calls != 1 || !strings.Contains(text, "Earlier children may have completed") || !strings.Contains(text, "--request-id req-root") || strings.Contains(text, "role binding") {
		t.Fatalf("unsafe recovery: %d %d %s", calls, ce.code, text)
	}
}

func TestA2AInvokeJSONSurfacesAiplexAndUpstreamRequestIDs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Aiplex-Request-Id", "aiplex-req-1")
		w.Header().Set("X-Request-Id", "upstream-legacy")
		w.Header().Set("X-Upstream-Request-Id", "up-req-99")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(srv.Close)
	prevURL, prevTok, prevOut := apiURL, token, output
	apiURL, token, output = srv.URL, "t", "json"
	t.Cleanup(func() { apiURL, token, output = prevURL, prevTok, prevOut })

	out, err := runSP(t, "", a2aCmd(), "invoke", "c1", "--operation", "invoke")
	if err != nil {
		t.Fatalf("invoke: %v\n%s", err, out)
	}
	var env map[string]any
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, out)
	}
	if env["request_id"] != "aiplex-req-1" || env["upstream_request_id"] != "up-req-99" {
		t.Fatalf("expected X-Aiplex-Request-Id and X-Upstream-Request-Id, got %+v", env)
	}
}

func TestA2ADelegationsSurfaceUpdatedByAndCursorPagination(t *testing.T) {
	const updatedDel = `{"id":"d-9","caller_agent_id":"tutor","callee_agent_id":"research","task_type":"research","status":"completed","user_id":"","started_at":"2026-11-01T10:00:00Z","completed_at":"2026-11-01T10:00:02Z","duration_ms":2000,"reported_by":"principal-reporter","updated_by":"principal-updater","updated_at":"2026-11-01T10:00:05Z"}`
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/a2a/delegations/d-9":   updatedDel,
		"PATCH /api/v1/a2a/delegations/d-9": updatedDel,
		"GET /api/v1/a2a/delegations":       `{"delegations":[` + updatedDel + `],"next_cursor":"del-cur-2"}`,
		"GET /api/v1/dashboard/denials":     `{"denials":[{"id":"x1","plane":"llmplex","agent_id":"a","action":"chat","reason":"scope","timestamp":"2026-11-01T10:00:00Z"}],"next_cursor":"den-cur-2"}`,
	})

	// H15: get shows Last updated by.
	out, err := runSP(t, "", a2aCmd(), "delegations", "get", "d-9")
	if err != nil || !strings.Contains(out, "Last updated by: principal-updater (verified) at 2026-11-01 10:00:05Z") {
		t.Fatalf("delegations get H15: %v\n%s", err, out)
	}

	// H15: update shows Last updated by.
	out, err = runSP(t, "", a2aCmd(), "delegations", "update", "d-9", "--status", "completed")
	if err != nil || !strings.Contains(out, "Last updated by: principal-updater (verified) at 2026-11-01 10:00:05Z") {
		t.Fatalf("delegations update H15: %v\n%s", err, out)
	}

	// H8 + H15: a2a delegations list --cursor '' returns next_cursor and wide columns show UPDATED BY.
	output = "wide"
	out, err = runSP(t, "", a2aCmd(), "delegations", "list", "--cursor", "")
	if err != nil || !strings.Contains(out, "principal-updater") || !strings.Contains(out, "--cursor del-cur-2") {
		t.Fatalf("delegations list --cursor wide: %v\n%s", err, out)
	}

	output = "json"
	jout, err := runSP(t, "", a2aCmd(), "delegations", "list", "--cursor", "del-cur-1")
	if err != nil {
		t.Fatal(err)
	}
	var delPage map[string]any
	if json.Unmarshal([]byte(jout), &delPage) != nil || delPage["next_cursor"] != "del-cur-2" {
		t.Fatalf("delegations page json: %s", jout)
	}

	// H8: list denials --cursor '' preserves next_cursor.
	jout, err = runSP(t, "", listCmd(), "denials", "--cursor", "")
	if err != nil {
		t.Fatal(err)
	}
	var denPage map[string]any
	if json.Unmarshal([]byte(jout), &denPage) != nil || denPage["next_cursor"] != "den-cur-2" {
		t.Fatalf("denials page json: %s", jout)
	}
}
