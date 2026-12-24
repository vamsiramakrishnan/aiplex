package main

import (
	"context"
	"errors"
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
		{"MODEL_NOT_ALLOWED", "does not allow this model"},
		{"ACCESS_POLICY_DENIED", "access policy refused this request"},
		{"ACCESS_POINT_REQUIRED", "must go through an access point"},
		{"PROXIED_DEVELOPMENT_REQUEST", "direct loopback"},
		{"DEV_HOST_REFUSED", "non-loopback Host"},
		{"DEV_ORIGIN_REFUSED", "disallowed Origin"},
	}
	for _, tc := range cases {
		ce := explain(nil, nil, &aiplex.Error{StatusCode: 403, Code: tc.code, Message: "server says why"})
		text := explainedText(ce)
		if ce.code != exitAuth || !strings.Contains(text, tc.want) || !strings.Contains(text, "server says why") || strings.Contains(text, "role bindings") {
			t.Errorf("%s (exit %d):\n%s", tc.code, ce.code, text)
		}
	}
	ceUnavail := explain(nil, nil, &aiplex.Error{StatusCode: 503, Code: "ACCESS_POLICY_UNAVAILABLE", Message: "group claim missing"})
	if text := explainedText(ceUnavail); !strings.Contains(text, "aiplex whoami --server") || !strings.Contains(text, "aiplex policies list") {
		t.Errorf("ACCESS_POLICY_UNAVAILABLE hints:\n%s", text)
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
	ce := explain(nil, nil, &aiplex.Error{StatusCode: 429, Code: "QUOTA_BUDGET_EXHAUSTED", Message: `budget "Team" (team) has 1 USD remaining, below the reservation of 2 USD`, RetryAfter: 90 * time.Second})
	if text := explainedText(ce); strings.Contains(text, "budget exhausted") || strings.Contains(text, "retry after") || !strings.Contains(text, "Recheck the budget in 1m30s") || !strings.Contains(text, "1 USD remaining") {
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

// The rest of the published tenant-authority codes (docs/tenant-authority.md,
// "Stable refusal semantics") are explained by code. None of them may claim
// that nothing ran or changed, send the reader to role bindings, or present a
// directory or access-lookup outage as a denied permission.
func TestTenantAuthorityRefusalsAreExplainedByCode(t *testing.T) {
	t.Setenv("AIPLEX_URL", "http://127.0.0.1:1")
	never := []string{"Nothing was changed", "Nothing ran", "Nothing was dispatched", "nothing was sent", "role bindings", "bound to no tenant", "refused your tenant"}
	outage := []string{"permission denied", "not allowed", "not permitted", "revoked.", "was revoked", "is suspended", "no data"}
	for _, test := range []struct {
		status  int
		code    string
		message string
		exit    int
		want    []string
		wrong   []string
	}{
		{403, "TENANT_SUSPENDED", "tenant is suspended", exitAuth,
			[]string{"refused for your tenant", "suspended", "new managed model, tool and agent calls", "not a blanket block", "authorized deployment administrator", "GET /api/v1/tenants/<id>", "full specification back with status: active", "not a status-only patch", "PUT /api/v1/tenants/<id>", "Granting you a role does not", "does not show whether", "aiplex usage records --request-id req-authority", "aiplex whoami --server"},
			[]string{"all access", "every request", "cannot use", "sets status: active"}},
		{403, "TENANT_NOT_REGISTERED", "tenant is not registered", exitAuth,
			[]string{"no directory record", "authorized deployment administrator", "full specification with status: active", "PUT /api/v1/tenants/<id>", "Granting you a role does not", "explicit tenant grant", "does not show whether", "aiplex whoami --server"},
			[]string{"all access", "suspended"}},
		{409, "TENANT_CHANGED", "tenant directory changed; start a new request", exitConflict,
			[]string{"changed after this request was admitted", "not a conflict on a resource you changed", "aiplex usage records --request-id req-authority", "--parent-request-id req-authority", "--since 15m for earlier attempts", "does not show that earlier provider work did not happen", "new request"},
			[]string{"changed by someone else", "on top of the latest revision", "already exists", "attempt receipt"}},
		{503, "TENANT_UNAVAILABLE", "tenant directory is unavailable", exitError,
			[]string{"could not establish", "current directory state", "not a suspension, a revoked permission or empty data", "authorizes no provider dispatch", "does not show whether", "aiplex usage records --request-id req-authority", "Try again"},
			outage},
		{503, "AUTHORIZATION_UNAVAILABLE", "current execution authority is unavailable", exitError,
			[]string{"could not look up", "current access", "not a revoked permission or empty data", "authorizes no provider dispatch", "does not show whether", "aiplex usage records --request-id req-authority", "Try again"},
			outage},
		{503, "TENANT_VIEW_UNAVAILABLE", "tenant saved, but its detail view is unavailable; reload before retrying", exitError,
			[]string{"write committed", "was not undone", "Reload the tenant (GET /api/v1/tenants/<id>)", "send its current ETag", "do not retry the write blindly"},
			[]string{"permission denied", "not allowed", "outcome is unknown"}},
	} {
		t.Run(test.code, func(t *testing.T) {
			err := &aiplex.Error{StatusCode: test.status, Code: test.code, Message: test.message, RequestID: "req-authority", TraceID: "4bf92f3577b34da6a3ce929d0e0e4736"}
			if aiplex.IsRevisionConflict(err) || aiplex.IsRevisionRequired(err) {
				t.Fatalf("%s classified as a resource revision refusal", test.code)
			}
			ce := explain(nil, nil, err)
			text := explainedText(ce)
			if ce.code != test.exit {
				t.Errorf("exit %d, want %d:\n%s", ce.code, test.exit, text)
			}
			if !strings.Contains(ce.msg, test.message) {
				t.Errorf("server message lost:\n%s", text)
			}
			if strings.Count(text, "Request ID: req-authority") != 1 || strings.Count(text, "Trace ID: 4bf92f3577b34da6a3ce929d0e0e4736") != 1 {
				t.Errorf("support IDs missing or repeated:\n%s", text)
			}
			var omitted, asserted []string
			for _, want := range test.want {
				if !strings.Contains(text, want) {
					omitted = append(omitted, want)
				}
			}
			for _, wrong := range append(append([]string{}, never...), test.wrong...) {
				if strings.Contains(text, wrong) {
					asserted = append(asserted, wrong)
				}
			}
			if len(omitted) > 0 || len(asserted) > 0 {
				t.Errorf("omitted %q, asserted %q:\n%s", omitted, asserted, text)
			}
		})
	}
}

// Without a request ID the check-before-retry hint falls back to recent
// records; with one it names that request's record and the calls it made.
func TestCheckEarlierWorkNamesTheRequest(t *testing.T) {
	if got := checkEarlierWork(""); !strings.Contains(got, "aiplex usage records --since 15m") || strings.Contains(got, "--request-id") {
		t.Errorf("without a request ID: %q", got)
	}
	got := checkEarlierWork("req-1")
	for _, want := range []string{"aiplex usage records --request-id req-1", "--parent-request-id req-1", "--since 15m"} {
		if !strings.Contains(got, want) {
			t.Errorf("with a request ID, missing %q: %q", want, got)
		}
	}
}

func TestFormatCallerDescriptionIncludesDelegatedActorAndClient(t *testing.T) {
	got := formatCallerDescription(aiplex.IdentityAccess{
		Identity: aiplex.Identity{
			PrincipalID:     "principal-user",
			Email:           "alice@example.com",
			ActorID:         "principal-agent",
			ActorSubject:    "agent-7",
			AuthorizedParty: "harness-cli",
		},
		Roles: []string{"viewer"},
	})
	for _, want := range []string{
		"alice@example.com",
		"principal_id: principal-user",
		"actor_id: principal-agent [subject: agent-7]",
		"oauth_client_id: harness-cli",
		"with role viewer",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}

	plain := formatCallerDescription(aiplex.IdentityAccess{
		Identity: aiplex.Identity{
			PrincipalID: "principal-user",
			Email:       "bob@example.com",
		},
	})
	if plain != "bob@example.com with no role" {
		t.Errorf("plain caller description = %q", plain)
	}
}

// The caller's AIPlex login is valid; the connection needs one at its provider.
func TestExplainDelegatedSession(t *testing.T) {
	ended := &aiplex.Error{
		StatusCode: http.StatusUnauthorized, Code: "DELEGATED_OAUTH_REQUIRED",
		Message: `You signed out of this delegated OAuth session. Sign in again for profile "google-ws". Run aiplex identity authorize google-ws`,
		Details: map[string]any{"reason": "signed_out", "oauth_profile_ref": "google-ws"},
	}
	for name, err := range map[string]error{"call": explainToolCall("docs", "search", ended), "list": explainToolTest("docs", ended)} {
		ce := explain(&cobra.Command{Use: "aiplex"}, nil, err)
		if text := explainedText(ce); ce.code != exitAuth || !strings.Contains(text, "aiplex identity authorize google-ws") || strings.Contains(text, "aiplex login") {
			t.Errorf("%s: exit %d\n%s", name, ce.code, text)
		}
	}
	busy := &aiplex.Error{
		StatusCode: http.StatusServiceUnavailable, Code: "CREDENTIAL_UNAVAILABLE",
		Message: "Secret Manager is throttling requests for delegated OAuth sessions (session_storage_rate_limited). You are still signed in; try again later",
		Details: map[string]any{"reason": "session_storage_rate_limited"},
	}
	var ce *cliError
	if err := explainToolCall("docs", "search", busy); !errors.As(err, &ce) {
		t.Fatal(err)
	}
	if text := explainedText(ce); strings.Contains(text, "secret reference") || !strings.Contains(text, "still signed in") {
		t.Error(text)
	}
}
