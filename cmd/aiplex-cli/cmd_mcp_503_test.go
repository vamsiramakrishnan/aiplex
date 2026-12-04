package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
		{"TOOL_CONFIGURATION_UNAVAILABLE", []string{"TOOL_CONFIGURATION_UNAVAILABLE: tenant directory is unavailable", "The gateway could not serve the call"}},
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
