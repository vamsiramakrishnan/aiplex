package aiplex_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func TestDecodeAPIErrorRedactsSecretsAndPreservesCodesAndHeaders(t *testing.T) {
	jwt := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.signaturetoken123"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/budgets/redact":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Upstream-Request-Id", "up-req-99")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{
				"code":"UPSTREAM_AUTH_FAILED",
				"message":"Authorization: Bearer secret-bearer-xyz987 failed for sk-proj-abcd1234efgh5678ijkl and ` + jwt + ` with api_key=rawkey123456 at https://user:topsecret@api.example.com",
				"details":{
					"authorization":"Bearer inner-secret-12345",
					"token":"tok-should-hide",
					"secret_ref":"tenant-api-key",
					"oauth_profile_ref":"google-ws",
					"nested":{"note":"token=innersecretvalue99"}
				}
			}`))
		case "/api/v1/budgets/jsonrpc-num":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"error":{"code":-32602,"message":"invalid params","data":{"field":"params/id"}}}`))
		case "/api/v1/budgets/jsonrpc-str":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"error":{"code":"TOOL_DENIED","message":"denied by rule"}}`))
		case "/api/v1/budgets/plain-secret":
			w.Header().Set("X-Upstream-Request-Id", "up-only-1")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("Bearer supersecrettokenvalue123 rejected"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := aiplex.NewClient(srv.URL)
	ctx := context.Background()

	_, err := c.GetBudget(ctx, "redact")
	var apiErr *aiplex.Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("want *Error, got %T (%v)", err, err)
	}
	for _, secret := range []string{"secret-bearer-xyz987", "sk-proj-abcd1234efgh5678ijkl", jwt, "rawkey123456", "topsecret", "inner-secret-12345", "tok-should-hide", "innersecretvalue99"} {
		if strings.Contains(apiErr.Message, secret) {
			t.Errorf("error message leaked secret %q: %s", secret, apiErr.Message)
		}
		if v, ok := apiErr.Details["authorization"].(string); ok && strings.Contains(v, secret) {
			t.Errorf("details.authorization leaked %q: %s", secret, v)
		}
		if v, ok := apiErr.Details["token"].(string); ok && strings.Contains(v, secret) {
			t.Errorf("details.token leaked %q: %s", secret, v)
		}
		if nested, ok := apiErr.Details["nested"].(map[string]any); ok {
			if note, _ := nested["note"].(string); strings.Contains(note, secret) {
				t.Errorf("details.nested.note leaked %q: %s", secret, note)
			}
		}
	}
	if apiErr.Details["secret_ref"] != "tenant-api-key" || apiErr.Details["oauth_profile_ref"] != "google-ws" {
		t.Errorf("non-secret references were over-redacted: %+v", apiErr.Details)
	}
	if apiErr.RequestID != "up-req-99" || apiErr.UpstreamRequestID != "up-req-99" {
		t.Errorf("RequestID=%q UpstreamRequestID=%q, want up-req-99", apiErr.RequestID, apiErr.UpstreamRequestID)
	}

	_, err = c.GetBudget(ctx, "jsonrpc-num")
	if !errors.As(err, &apiErr) || apiErr.Code != "-32602" || apiErr.Field() != "params/id" {
		t.Fatalf("numeric JSON-RPC code not preserved: %+v (%v)", apiErr, err)
	}

	_, err = c.GetBudget(ctx, "jsonrpc-str")
	if !errors.As(err, &apiErr) || apiErr.Code != "TOOL_DENIED" {
		t.Fatalf("string JSON-RPC code not preserved: %+v (%v)", apiErr, err)
	}

	_, err = c.GetBudget(ctx, "plain-secret")
	if !errors.As(err, &apiErr) || strings.Contains(apiErr.Message, "supersecrettokenvalue123") || !strings.Contains(apiErr.Message, "[REDACTED]") || apiErr.RequestID != "up-only-1" {
		t.Fatalf("plain secret not redacted or upstream request id lost: %+v", apiErr)
	}
}
