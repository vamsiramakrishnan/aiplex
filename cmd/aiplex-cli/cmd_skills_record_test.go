package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// recordRun is what one "aiplex skills record-invocation" run produced.
type recordRun struct {
	stdout, stderr string
	code           int
	refusal        string           // the message main would print for a refusal
	requests       int              // every request the API saw, module discovery included
	records        []map[string]any // decoded bodies sent to the record route
}

// runRecordInvocation runs the command through the root command (so the
// SkillsPlex module check applies) against a stub API. The stub answers the
// record route with stored, the record as the API would return it.
func runRecordInvocation(t *testing.T, stored string, args ...string) recordRun {
	t.Helper()
	var mu sync.Mutex
	var run recordRun
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		run.requests++
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/modules":
			_, _ = w.Write([]byte(`[{"name":"skillsplex","contract_version":"v1"}]`))
		case "POST /api/v1/skills/invocations":
			raw, _ := io.ReadAll(r.Body)
			var body map[string]any
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Errorf("record body is not JSON: %v: %s", err, raw)
			}
			run.records = append(run.records, body)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(stored))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"NOT_FOUND","message":"nope"}`))
		}
	}))
	t.Cleanup(server.Close)
	t.Setenv("AIPLEX_URL", server.URL)
	t.Setenv("AIPLEX_TOKEN", "t")
	saved := output
	t.Cleanup(func() { output = saved })

	root := newTestRootCmd(t)
	root.SetArgs(append([]string{"skills", "record-invocation"}, args...))
	var stdout, stderr strings.Builder
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	cmd, err := root.ExecuteC()
	run.code = codeOf(cmd, err)
	if err != nil {
		run.refusal = explain(cmd, nil, err).msg
	}
	run.stdout, run.stderr = stdout.String(), stderr.String()
	mu.Lock()
	defer mu.Unlock()
	return run
}

const recordedSuccess = `{"reported_by":"collector","reported_at":"2026-12-01T10:00:01Z","id":"inv-1","agent_id":"tutor","instance_id":"skills-abc","skill_name":"summarize","status":"success","started_at":"2026-12-01T10:00:00Z","trace_id":"0123456789abcdef0123456789abcdef","span_id":"0123456789abcdef"}`

const recordedFailure = `{"reported_by":"collector","reported_at":"2026-12-01T10:00:01Z","id":"inv-2","agent_id":"tutor","instance_id":"skills-abc","skill_name":"summarize","status":"failed","started_at":"2026-12-01T10:00:00Z","error":"x","trace_id":"0123456789abcdef0123456789abcdef","span_id":"0123456789abcdef"}`

var recordArgs = []string{"--agent", "tutor", "--instance", "skills-abc", "--skill", "summarize"}

const recordedUnknown = `{"reported_by":"collector","reported_at":"2026-12-01T10:00:01Z","id":"inv-1","agent_id":"tutor","instance_id":"skills-abc","skill_name":"summarize","status":"unknown","started_at":"2026-12-01T10:00:00Z","trace_id":"0123456789abcdef0123456789abcdef","span_id":"0123456789abcdef"}`

// Without --status the request carries no status (the API records unknown per
// H9), the command notes this on stderr, and its output does not claim that
// the skill was invoked or succeeded.
func TestRecordInvocationWithoutStatusSendsNoneAndSaysSo(t *testing.T) {
	run := runRecordInvocation(t, recordedUnknown, recordArgs...)
	if run.code != exitOK || len(run.records) != 1 {
		t.Fatalf("exit %d, records %v\nstderr:\n%s", run.code, run.records, run.stderr)
	}
	if _, sent := run.records[0]["status"]; sent {
		t.Errorf("a status was sent without --status: %v", run.records[0])
	}
	for _, want := range []string{"--status was not given", "records an invocation without a status as unknown (this record: unknown)", "--status success or --status failed"} {
		if !strings.Contains(run.stderr, want) {
			t.Errorf("stderr missing %q:\n%s", want, run.stderr)
		}
	}
	for _, want := range []string{"Recorded reported skill invocation inv-1", "unknown (set by the API: no status was sent)", "does not run the skill or prove that it ran"} {
		if !strings.Contains(run.stdout, want) {
			t.Errorf("stdout missing %q:\n%s", want, run.stdout)
		}
	}
	if strings.Contains(run.stdout, "invoked") {
		t.Errorf("stdout says the skill was invoked:\n%s", run.stdout)
	}
}

// --status and --error are sent as given; the output names the reported status
// and does not claim that the skill was invoked.
func TestRecordInvocationSendsTheReportedStatusAndError(t *testing.T) {
	run := runRecordInvocation(t, recordedFailure, append(recordArgs, "--status", "failed", "--error", "x")...)
	if run.code != exitOK || len(run.records) != 1 {
		t.Fatalf("exit %d, records %v\nstderr:\n%s", run.code, run.records, run.stderr)
	}
	if got := run.records[0]; got["status"] != "failed" || got["error"] != "x" {
		t.Errorf("body %v, want status failed and error x", got)
	}
	if run.stderr != "" {
		t.Errorf("stderr with an explicit status:\n%s", run.stderr)
	}
	for _, want := range []string{"Recorded reported skill invocation inv-2", "Status:   failed (as reported)", "Error:    x", "does not run the skill or prove that it ran"} {
		if !strings.Contains(run.stdout, want) {
			t.Errorf("stdout missing %q:\n%s", want, run.stdout)
		}
	}
	if strings.Contains(run.stdout, "invoked") {
		t.Errorf("stdout says the skill was invoked:\n%s", run.stdout)
	}

	run = runRecordInvocation(t, recordedSuccess, append(recordArgs, "--status", "success")...)
	if run.code != exitOK || len(run.records) != 1 || run.records[0]["status"] != "success" || run.stderr != "" {
		t.Errorf("--status success: exit %d, records %v, stderr %q", run.code, run.records, run.stderr)
	}
}

// The API accepts only success and failed (internal/api/skills.go). Anything
// else, including an explicit empty value the API would record as success, is
// a usage error before any request is made.
func TestRecordInvocationRefusesAStatusTheAPIDoesNotAccept(t *testing.T) {
	for _, bad := range []string{"ok", "Success", "FAILED", "succeeded", "unknown", "pending", ""} {
		run := runRecordInvocation(t, recordedSuccess, append(recordArgs, "--status="+bad)...)
		if run.code != exitUsage || !strings.Contains(run.refusal, "must be success or failed") {
			t.Errorf("--status=%q: exit %d (want %d), refusal %q", bad, run.code, exitUsage, run.refusal)
		}
		if len(run.records) != 0 || run.requests != 0 {
			t.Errorf("--status=%q: %d request(s), %d to the record route; want none", bad, run.requests, len(run.records))
		}
	}
}

// -o json prints the stored record as before; the note about a missing status
// goes to stderr only.
func TestRecordInvocationJSONIsTheStoredRecord(t *testing.T) {
	run := runRecordInvocation(t, recordedSuccess, append(recordArgs, "-o", "json")...)
	if run.code != exitOK {
		t.Fatalf("exit %d\nstderr:\n%s", run.code, run.stderr)
	}
	var got, want map[string]any
	if err := json.Unmarshal([]byte(run.stdout), &got); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, run.stdout)
	}
	_ = json.Unmarshal([]byte(recordedSuccess), &want)
	for k, v := range want {
		if got[k] != v {
			t.Errorf("json %s = %v, want %v", k, got[k], v)
		}
	}
	if !strings.HasPrefix(run.stdout, "{\n  \"reported_by\"") || strings.Contains(run.stdout, "Note:") {
		t.Errorf("stdout is not the indented record alone:\n%s", run.stdout)
	}
	if !strings.Contains(run.stderr, "--status was not given") {
		t.Errorf("stderr missing the note:\n%s", run.stderr)
	}
}
