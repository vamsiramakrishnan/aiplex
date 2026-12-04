package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func explainedText(ce *cliError) string { return ce.msg + "\n" + strings.Join(ce.hints, "\n") }

// Every API refusal names its request and trace IDs, not only 5xx answers and
// not only with --debug, and explaining it twice does not repeat them.
func TestEveryAPIRefusalShowsItsSupportIDs(t *testing.T) {
	t.Setenv("AIPLEX_URL", "http://127.0.0.1:1")
	for _, status := range []int{403, 404, 409, 429, 503} {
		err := &aiplex.Error{StatusCode: status, Code: "SOMETHING", Message: "refused", RequestID: "req-7", TraceID: "4bf92f3577b34da6a3ce929d0e0e4736"}
		cmd := &cobra.Command{Use: "get"}
		explain(cmd, nil, err)
		text := explainedText(explain(cmd, nil, err))
		if strings.Count(text, "Request ID: req-7") != 1 || strings.Count(text, "Trace ID: 4bf92f3577b34da6a3ce929d0e0e4736") != 1 {
			t.Errorf("%d:\n%s", status, text)
		}
	}
	// A command's own explanation of an API refusal gets them too.
	wrapped := &cliError{msg: "set price", code: exitConflict, err: &aiplex.Error{StatusCode: 409, Code: "REVISION_CONFLICT", RequestID: "req-8"}}
	if text := explainedText(explain(nil, nil, wrapped)); !strings.Contains(text, "Request ID: req-8") {
		t.Errorf("wrapped:\n%s", text)
	}
	// No request ID, no line.
	if text := explainedText(explain(nil, nil, &aiplex.Error{StatusCode: 404, Code: "NOT_FOUND"})); strings.Contains(text, "Request ID") {
		t.Errorf("empty request ID shown:\n%s", text)
	}
}

// A 403 about the tenant, trust, sharing or admission is not explained as a
// missing role.
func TestForbiddenIsExplainedByItsCode(t *testing.T) {
	t.Setenv("AIPLEX_URL", "http://127.0.0.1:1")
	cases := []struct{ code, want string }{
		{"TENANT_REQUIRED", "valid tenant authority is required"},
		{"TENANT_AMBIGUOUS", "more than one tenant"},
		{"TENANT_MISMATCH", "not your verified tenant"},
		{"TENANT_SOMETHING_NEW", "refused your tenant"},
		{"TRUST_POLICY_DENIED", "trust policy refused"},
		{"SHARE_ACCESS_DENIED", "not shared with you"},
		{"DIGEST_MISMATCH", "digest is not the one you pinned"},
		{"CALLER_NOT_ALLOWED", "does not admit you"},
		{"ACCESS_POINT_REQUIRED", "must go through an access point"},
		{"PROXIED_DEVELOPMENT_REQUEST", "direct loopback"},
	}
	for _, tc := range cases {
		ce := explain(nil, nil, &aiplex.Error{StatusCode: 403, Code: tc.code, Message: "server says why"})
		text := explainedText(ce)
		if ce.code != exitAuth || !strings.Contains(text, tc.want) || !strings.Contains(text, "server says why") || strings.Contains(text, "role bindings") {
			t.Errorf("%s (exit %d):\n%s", tc.code, ce.code, text)
		}
	}
	if text := explainedText(explain(nil, nil, &aiplex.Error{StatusCode: 403, Code: "TENANT_REQUIRED"})); !strings.Contains(text, "never from a header") {
		t.Errorf("tenant source not stated:\n%s", text)
	}
	// A missing role still reads as one.
	ce := explain(nil, nil, &aiplex.Error{StatusCode: 403, Code: "FORBIDDEN", Message: "access point changes require the admin role"})
	if text := explainedText(ce); !strings.Contains(text, "permission denied") || !strings.Contains(text, "role bindings") {
		t.Errorf("role refusal:\n%s", text)
	}
}

func TestTenantAuthorityRecoveryPreservesAdmissionMeaning(t *testing.T) {
	t.Setenv("AIPLEX_URL", "http://127.0.0.1:1")
	for _, test := range []struct {
		code string
		want []string
	}{
		{"TENANT_REQUIRED", []string{"explicit tenant grant", "workforce domain mapping", "configured home tenant", "internal admission proof", "new request"}},
		{"AUTHORIZATION_CHANGED", []string{"changed after admission", "Reauthenticate", "new request", "attempt receipt"}},
	} {
		t.Run(test.code, func(t *testing.T) {
			ce := explain(nil, nil, &aiplex.Error{StatusCode: 403, Code: test.code, Message: "server authority refusal", RequestID: "req-authority"})
			text := explainedText(ce)
			if ce.code != exitAuth || !strings.Contains(text, "server authority refusal") || !strings.Contains(text, "Request ID: req-authority") {
				t.Fatalf("authority refusal lost status or diagnostic context: %s", text)
			}
			for _, want := range test.want {
				if !strings.Contains(text, want) {
					t.Errorf("authority recovery omitted %q: %s", want, text)
				}
			}
			for _, wrong := range []string{"bound to no tenant", "role bindings", "Nothing ran", "Nothing was changed"} {
				if strings.Contains(text, wrong) {
					t.Errorf("authority recovery asserted %q: %s", wrong, text)
				}
			}
		})
	}
}

// A write that timed out may have been carried out; a read that timed out
// changed nothing.
func TestTimedOutWriteHasAnUnknownOutcome(t *testing.T) {
	t.Setenv("AIPLEX_URL", "https://aiplex.example.com")
	write := explain(nil, nil, &url.Error{Op: "Post", URL: "https://aiplex.example.com/api/v1/mcp/connections/c/call", Err: context.DeadlineExceeded})
	if text := explainedText(write); write.code != exitUnreachable || !strings.Contains(text, "outcome of this request is unknown") || !strings.Contains(text, "does not stop it") || !strings.Contains(text, "aiplex usage records") {
		t.Errorf("write:\n%s", text)
	}
	read := explain(nil, nil, &url.Error{Op: "Get", URL: "https://aiplex.example.com/api/v1/budgets", Err: context.DeadlineExceeded})
	if text := explainedText(read); strings.Contains(text, "unknown") || !strings.Contains(text, "did not answer in time") {
		t.Errorf("read:\n%s", text)
	}
}

func TestBudgetExhaustionKeepsRetryAfter(t *testing.T) {
	t.Setenv("AIPLEX_URL", "https://aiplex.example.com")
	ce := explain(nil, nil, &aiplex.Error{StatusCode: 429, Code: "QUOTA_BUDGET_EXHAUSTED", Message: `budget "Team" (team) is exhausted`, RetryAfter: 90 * time.Second})
	if text := explainedText(ce); !strings.Contains(text, "budget exhausted") || !strings.Contains(text, "retry after 1m30s") {
		t.Errorf("budget:\n%s", text)
	}
}

// The real chain: the SDK's client timeout on a PUT the server received.
func TestTimedOutWriteFromTheSDK(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-release }))
	defer server.Close()
	defer close(release)
	t.Setenv("AIPLEX_URL", server.URL)
	c := aiplex.NewClient(server.URL, aiplex.WithTimeout(50*time.Millisecond))
	_, err := c.PutResource(context.Background(), "tool-connection", "docs", map[string]any{}, 0)
	if err == nil {
		t.Fatal("want a timeout")
	}
	if text := explainedText(explain(nil, nil, err)); !strings.Contains(text, "outcome of this request is unknown") {
		t.Errorf("%v:\n%s", err, text)
	}
}
