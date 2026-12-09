package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const auditPageBody = `{"events":[{"id":"aud_1","timestamp":"2026-12-01T10:00:00Z","tenant_id":"acme","principal_id":"principal-a","actor_id":"principal-bot","method":"PUT","path":"/api/v1/budgets/team","action":"budget.put","resource_kind":"budget","resource_id":"team","status_code":200,"duration_ms":14,"request_id":"req-1","trace_id":"trace-1","summary":"updated budget"}],"next_cursor":"cur-2"}`

func TestAuditListFiltersTableWideJSONAndYAML(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/audit": auditPageBody,
	})
	out, err := runSP(t, "", auditCmd(), "list", "--resource-kind", "budget", "--resource-id", "team", "--status-code", "200", "--limit", "10", "--cursor", "cur-1")
	if err != nil {
		t.Fatalf("audit list: %v\n%s", err, out)
	}
	if len(calls) != 1 || !strings.Contains(calls[0].query, "resource_kind=budget") ||
		!strings.Contains(calls[0].query, "resource_id=team") ||
		!strings.Contains(calls[0].query, "status_code=200") ||
		!strings.Contains(calls[0].query, "limit=10") ||
		!strings.Contains(calls[0].query, "cursor=cur-1") {
		t.Fatalf("unexpected query: %+v", calls)
	}
	for _, want := range []string{"budget.put", "budget", "team", "principal-a", "200", "1 audit event(s)", "Continue with: aiplex audit list", "--cursor cur-2"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}

	output = "wide"
	wideOut, err := runSP(t, "", auditCmd(), "list")
	if err != nil || !strings.Contains(wideOut, "principal-bot") || !strings.Contains(wideOut, "14ms") || !strings.Contains(wideOut, "req-1") {
		t.Fatalf("wide output missing expected columns (%v):\n%s", err, wideOut)
	}

	output = "json"
	jout, err := runSP(t, "", auditCmd(), "list")
	if err != nil {
		t.Fatal(err)
	}
	var page map[string]any
	if err := json.Unmarshal([]byte(jout), &page); err != nil || page["next_cursor"] != "cur-2" {
		t.Fatalf("json output invalid: %v\n%s", err, jout)
	}

	output = "yaml"
	yout, err := runSP(t, "", auditCmd(), "list")
	if err != nil || !strings.Contains(yout, "next_cursor: cur-2") || !strings.Contains(yout, "action: budget.put") {
		t.Fatalf("yaml output invalid: %v\n%s", err, yout)
	}
}

func TestAuditListEmptyPageWithCursorAndInputValidation(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/audit": `{"events":[],"next_cursor":"cur-more"}`,
	})
	out, err := runSP(t, "", auditCmd(), "list")
	if err != nil {
		t.Fatal(err, out)
	}
	if strings.Contains(out, "No audit events match.") || !strings.Contains(out, "--cursor cur-more") {
		t.Fatalf("empty page with cursor must preserve continuation:\n%s", out)
	}

	calls = nil
	for _, args := range [][]string{
		{"list", "--limit", "0"},
		{"list", "--limit", "9999"},
		{"list", "--status-code", "999"},
		{"list", "--since", "2026-12-02T00:00:00Z", "--until", "2026-12-01T00:00:00Z"},
	} {
		cmd := auditCmd()
		if _, err := runSP(t, "", cmd, args...); codeOf(cmd, err) != exitUsage {
			t.Errorf("%v: want exitUsage, got %v (code %d)", args, err, codeOf(cmd, err))
		}
	}
	if len(calls) != 0 {
		t.Fatalf("invalid flags reached API: %+v", calls)
	}
}

func runAuditExportStub(t *testing.T, status int, body string, format string, args ...string) (string, string, error) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/audit/export" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if status != http.StatusOK {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	prevURL, prevTok, prevOut := apiURL, token, output
	apiURL, token, output = srv.URL, "t", format
	t.Cleanup(func() { apiURL, token, output = prevURL, prevTok, prevOut })

	cmd := auditCmd()
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs(append([]string{"export"}, args...))
	err := cmd.Execute()
	return stdout.String(), stderr.String(), err
}

func TestAuditExportFailClosedTrailerSemantics(t *testing.T) {
	evLine := `{"id":"aud_1","timestamp":"2026-12-01T10:00:00Z","tenant_id":"acme","principal_id":"principal-a","method":"PUT","path":"/api/v1/budgets/team","action":"budget.put","resource_kind":"budget","resource_id":"team","status_code":200,"duration_ms":5}`

	// Complete trailer -> exits 0 in both NDJSON and JSON modes.
	completeBody := evLine + "\n" + `{"export_status":"complete","events":1}` + "\n"
	out, stderr, err := runAuditExportStub(t, 200, completeBody, "table")
	if err != nil {
		t.Fatalf("complete NDJSON export failed: %v\nstdout=%s\nstderr=%s", err, out, stderr)
	}
	if !strings.Contains(out, `"id":"aud_1"`) || !strings.Contains(out, `"export_status":"complete"`) || !strings.Contains(stderr, "export_status: complete") {
		t.Fatalf("complete NDJSON output unexpected:\nstdout=%s\nstderr=%s", out, stderr)
	}

	jout, _, err := runAuditExportStub(t, 200, completeBody, "json")
	if err != nil {
		t.Fatalf("complete JSON export failed: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(jout), &parsed); err != nil || parsed["truncated"] != false {
		t.Fatalf("complete JSON output invalid: %v\n%s", err, jout)
	}

	// Truncated trailer -> prints events + next_cursor, fails closed with exit 1!
	truncBody := evLine + "\n" + `{"export_status":"truncated","events":1,"next_cursor":"cur-resume"}` + "\n"
	out, _, err = runAuditExportStub(t, 200, truncBody, "table", "--resource-kind", "budget")
	if err == nil || codeOf(auditCmd(), err) != exitError {
		t.Fatalf("truncated NDJSON export must fail closed (exit 1), got err=%v", err)
	}
	if !strings.Contains(out, `"id":"aud_1"`) || !strings.Contains(cliErrorText(err), "--cursor cur-resume") {
		t.Fatalf("truncated export missing event or resume cursor: out=%s err=%s", out, cliErrorText(err))
	}

	jout, _, err = runAuditExportStub(t, 200, truncBody, "json")
	if err == nil || codeOf(auditCmd(), err) != exitError {
		t.Fatalf("truncated JSON export must fail closed (exit 1), got err=%v", err)
	}
	var truncJSON map[string]any
	if err := json.Unmarshal([]byte(jout), &truncJSON); err != nil || truncJSON["truncated"] != true || truncJSON["next_cursor"] != "cur-resume" {
		t.Fatalf("truncated JSON output invalid: %v\n%s", err, jout)
	}

	// Error trailer -> fails closed with exit 1 and resume cursor.
	errBody := evLine + "\n" + `{"export_status":"error","events":1,"next_cursor":"cur-err","error":"store unavailable"}` + "\n"
	_, _, err = runAuditExportStub(t, 200, errBody, "table")
	if err == nil || codeOf(auditCmd(), err) != exitError || !strings.Contains(cliErrorText(err), "store unavailable") || !strings.Contains(cliErrorText(err), "--cursor cur-err") {
		t.Fatalf("error trailer must fail closed with message and cursor: %s", cliErrorText(err))
	}

	// Missing trailer -> fails closed with exit 1.
	_, _, err = runAuditExportStub(t, 200, evLine+"\n", "table")
	if err == nil || codeOf(auditCmd(), err) != exitError {
		t.Fatalf("missing trailer must fail closed: %v", err)
	}

	// Unrecognized export_status -> fails closed with exit 1.
	_, _, err = runAuditExportStub(t, 200, evLine+"\n"+`{"export_status":"mystery","events":1}`+"\n", "table")
	if err == nil || codeOf(auditCmd(), err) != exitError {
		t.Fatalf("unknown export_status must fail closed: %v", err)
	}

	// 503 AUDIT_UNAVAILABLE -> fails closed.
	_, _, err = runAuditExportStub(t, 503, `{"code":"AUDIT_UNAVAILABLE","message":"audit store not configured"}`, "table")
	if err == nil || codeOf(auditCmd(), err) != exitError {
		t.Fatalf("503 AUDIT_UNAVAILABLE must fail closed: %v", err)
	}
}
