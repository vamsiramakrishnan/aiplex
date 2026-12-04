package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func cliErrText(err error) string {
	ce, ok := err.(*cliError)
	if !ok {
		return err.Error()
	}
	return ce.msg + "\n" + strings.Join(ce.hints, "\n")
}

// A 503 from the invoke route is shown with the server's own code and message.
// The credential explanation and the aiplex dev hint appear only for the
// credential failure (plain text, which the SDK reports with code "unknown"),
// for both `connections test` and `connections call`.
func TestGateway503Explanations(t *testing.T) {
	t.Setenv("AIPLEX_URL", "http://127.0.0.1:8080")
	cases := []struct {
		name       string
		err        *aiplex.Error
		credential bool
		want       string
	}{
		{"credential", &aiplex.Error{Code: "unknown", Message: "operator tool credential unavailable", StatusCode: 503}, true, "operator tool credential unavailable"},
		{"identity profile", &aiplex.Error{Code: "unknown", Message: "tool credential unavailable", StatusCode: 503}, true, "tool credential unavailable"},
		{"configuration", &aiplex.Error{Code: "TOOL_CONFIGURATION_UNAVAILABLE", Message: "tool execution prerequisites are unavailable", StatusCode: 503}, false, "TOOL_CONFIGURATION_UNAVAILABLE: tool execution prerequisites"},
		{"quota", &aiplex.Error{Code: "QUOTA_UNAVAILABLE", Message: "quota control is unavailable", StatusCode: 503}, false, "QUOTA_UNAVAILABLE: quota control"},
		{"execution", &aiplex.Error{Code: "TOOL_EXECUTION_UNAVAILABLE", Message: "tool execution is unavailable", StatusCode: 503}, false, "TOOL_EXECUTION_UNAVAILABLE: tool execution"},
		{"unknown plain text", &aiplex.Error{Code: "unknown", Message: "503 Service Unavailable", StatusCode: 503}, false, "503 Service Unavailable"},
	}
	for _, tc := range cases {
		for via, err := range map[string]error{"test": explainToolTest("c1", tc.err), "call": explainToolCall("c1", "echo", tc.err)} {
			text := cliErrText(err)
			if !strings.Contains(text, tc.want) {
				t.Errorf("%s/%s: server text missing:\n%s", tc.name, via, text)
			}
			if got := strings.Contains(text, "AIPLEX_TOOL_SECRET_") || strings.Contains(text, "secret reference"); got != tc.credential {
				t.Errorf("%s/%s: credential/secret hint = %v, want %v:\n%s", tc.name, via, got, tc.credential, text)
			}
		}
	}
	// The aiplex dev environment hint is for a loopback API only.
	t.Setenv("AIPLEX_URL", "https://aiplex.example.com")
	text := cliErrText(explainToolTest("c1", cases[0].err))
	if strings.Contains(text, "AIPLEX_TOOL_SECRET_") || !strings.Contains(text, "aiplex mcp connections get c1") {
		t.Errorf("non-loopback credential failure:\n%s", text)
	}
}

// The whole path: a plain-text 503 from the server reaches the message.
func TestConnectionTestShowsPlainTextGateway503(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "operator tool credential unavailable", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	t.Setenv("AIPLEX_URL", srv.URL)
	err := printConnectionTools(context.Background(), io.Discard, aiplex.NewClient(srv.URL), "c1")
	text := cliErrText(err)
	if !strings.Contains(text, "operator tool credential unavailable") || !strings.Contains(text, "AIPLEX_TOOL_SECRET_") {
		t.Fatalf("%s", text)
	}
}

// A tools/list that never finishes is an error, not "N tools".
func TestConnectionTestSurfacesIncompleteToolList(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"a"}],"nextCursor":"same"}}`))
	}))
	defer srv.Close()
	var out bytes.Buffer
	err := printConnectionTools(context.Background(), &out, aiplex.NewClient(srv.URL), "c1")
	if err == nil || !strings.Contains(cliErrText(err), "not complete") {
		t.Fatalf("want incomplete error, got %v", err)
	}
	if strings.Contains(out.String(), "tools in") {
		t.Fatalf("printed a count as if complete: %s", out.String())
	}
}

// A tenant lifecycle or current-access outage on the gateway route is left to
// explain, which says it is not a denial and that earlier work may have run;
// every gateway 503 keeps the request and trace IDs.
func TestGateway503AuthorityOutagesAndSupportIDs(t *testing.T) {
	t.Setenv("AIPLEX_URL", "http://127.0.0.1:8080")
	for _, test := range []struct {
		code string
		want []string
	}{
		{"TENANT_UNAVAILABLE", []string{"tenant directory is unavailable", "not a suspension, a revoked permission or empty data", "aiplex usage records --request-id req-gw"}},
		{"AUTHORIZATION_UNAVAILABLE", []string{"tenant directory is unavailable", "not a revoked permission or empty data", "aiplex usage records --request-id req-gw"}},
		{"TOOL_CONFIGURATION_UNAVAILABLE", []string{"TOOL_CONFIGURATION_UNAVAILABLE: tenant directory is unavailable"}},
	} {
		for name, call := range map[string]func(error) error{
			"call": func(err error) error { return explainToolCall("docs", "search", err) },
			"test": func(err error) error { return explainToolTest("docs", err) },
		} {
			t.Run(test.code+"/"+name, func(t *testing.T) {
				apiErr := &aiplex.Error{StatusCode: 503, Code: test.code, Message: "tenant directory is unavailable", RequestID: "req-gw", TraceID: "trace-gw"}
				ce := explain(nil, nil, call(apiErr))
				text := explainedText(ce)
				if ce.code != exitError {
					t.Errorf("exit %d, want %d:\n%s", ce.code, exitError, text)
				}
				for _, want := range append(test.want, "Request ID: req-gw", "Trace ID: trace-gw") {
					if !strings.Contains(text, want) {
						t.Errorf("missing %q:\n%s", want, text)
					}
				}
				if strings.HasPrefix(test.code, "TENANT_") || strings.HasPrefix(test.code, "AUTHORIZATION_") {
					if strings.Contains(text, "retry, and check the API log") {
						t.Errorf("authority outage advised a plain retry:\n%s", text)
					}
				}
			})
		}
	}
}

func TestToolCallRecoveryAcrossWireEnvelopes(t *testing.T) {
	for _, tc := range []struct {
		name, code, body string
		status, exit     int
		want, excluded   string
	}{
		{"gateway hook", "HOOK_POLICY_UNAVAILABLE", `{"jsonrpc":"2.0","id":1,"error":{"code":-32001,"message":"hook policies are unavailable","data":{"reason":"hook_policy_unavailable"}}}`, 503, exitError, "HOOK_POLICY_UNAVAILABLE", "the tool server answered"},
		{"quota replay", "QUOTA_ATTEMPT_CONFLICT", "quota attempt cannot be repeated with these facts", 409, exitConflict, "original attempt", "Nothing was changed"},
		{"unrecognized conflict", "", `{"code":"OTHER_CONFLICT","message":"conflict"}`, 409, exitConflict, "conflict", "Nothing was changed"},
		{"authority", "AUTHORIZATION_UNAVAILABLE", `{"jsonrpc":"2.0","id":1,"error":{"code":-32603,"message":"unavailable","data":{"reason":"authorization_unavailable"}}}`, 503, exitError, "could not look up your current access", "the tool server answered"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/api/v1/mcp/connections/files/invoke" {
					t.Errorf("unexpected call %s %s", r.Method, r.URL.Path)
				}
				w.Header().Set("X-Aiplex-Request-Id", "req-wire")
				w.Header().Set("X-Aiplex-Attempt-ID", "attempt-wire")
				if tc.code != "" {
					w.Header().Set("X-Aiplex-Error-Code", tc.code)
				}
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			t.Setenv("AIPLEX_URL", srv.URL)
			_, _, err := runCLI(t, "mcp", "connections", "call", "files", "publish")
			if err == nil {
				t.Fatal("expected refusal")
			}
			ce := explain(nil, nil, err)
			message := explainedText(ce)
			for _, token := range []string{tc.want, "Request ID: req-wire", "aiplex quota attempt attempt-wire"} {
				if !strings.Contains(message, token) {
					t.Errorf("missing %q: %s", token, message)
				}
			}
			if ce.code != tc.exit || strings.Contains(message, tc.excluded) {
				t.Errorf("exit %d: %s", ce.code, message)
			}
		})
	}
}

// A side-effecting upstream completes. Failure to acknowledge its terminal result
// must leave the operator with a read-only recovery path.
type unacknowledgedTool struct{}

func (unacknowledgedTool) BeforeDispatch(context.Context) error                 { return nil }
func (unacknowledgedTool) Resource(context.Context, execution.Resource) error   { return nil }
func (unacknowledgedTool) Observe(context.Context, execution.Observation) error { return nil }
func (unacknowledgedTool) Finish(context.Context, execution.Result) error {
	return errors.New("acknowledgement unavailable")
}
func (unacknowledgedTool) Abort(context.Context) error { return nil }
func (unacknowledgedTool) AttemptID() string           { return "att-published" }

func TestToolRecoveryAfterDispatchOnlyReadsReceipt(t *testing.T) {
	var calls, receiptReads atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"published"}]}}`)
	}))
	defer upstream.Close()
	gw, err := toolexec.NewGateway(toolexec.Connection{ID: "files", Endpoint: upstream.URL, IdentityRef: "test-token", AllowedTools: []string{"publish"}, ProtocolVersion: "2025-03-26", Mode: toolexec.StatelessJSON}, toolexec.Options{
		HTTPClient: upstream.Client(), AllowHTTPForTests: true,
		TokenSource: toolexec.TokenSourceFunc(func(context.Context) (string, error) { return "test-token", nil }),
		Context: func(*http.Request) (contracts.RequestContext, error) {
			return contracts.RequestContext{Version: contracts.Version, TenantID: "team", RequestID: "req-publish", PrincipalID: "caller", ResourceID: "files"}, nil
		},
		Authorize: func(context.Context, contracts.RequestContext, toolexec.Connection, toolexec.Request) error {
			return nil
		},
		Prepare: func(context.Context, toolexec.Invocation) (execution.Lease, error) { return unacknowledgedTool{}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("POST /api/v1/mcp/connections/files/invoke", gw)
	mux.HandleFunc("GET /api/v1/quota/attempts/att-published", func(w http.ResponseWriter, _ *http.Request) { receiptReads.Add(1); io.WriteString(w, `{}`) })
	server := httptest.NewServer(mux)
	defer server.Close()
	t.Setenv("AIPLEX_URL", server.URL)
	_, _, err = runCLI(t, "mcp", "connections", "call", "files", "publish")
	if err == nil {
		t.Fatal("expected failed acknowledgement")
	}
	s := explainedText(explain(nil, nil, err))
	for _, token := range []string{"tool may already have completed", "An empty result leaves the outcome unknown", "aiplex quota attempt att-published"} {
		if !strings.Contains(s, token) {
			t.Errorf("missing %q: %s", token, s)
		}
	}
	if strings.Contains(s, "; retry,") {
		t.Fatal(s)
	}
	if _, _, err := runCLI(t, "quota", "attempt", "att-published"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 || receiptReads.Load() != 1 {
		t.Fatalf("tool dispatched %d times, receipt read %d times", calls.Load(), receiptReads.Load())
	}
}
