package cloudagents

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

func TestAgentReauthorizesAfterCredentialsWithoutQuota(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer server.Close()
	c := baseConnection(GoogleRuntime, server.URL)
	c.ResourceID = "projects/p/locations/us-central1/reasoningEngines/agent"
	revoked := false
	checks := 0
	v, err := NewInvoker(c, AuthorizeFunc(func(_ context.Context, a Action) error {
		checks++
		if a.Dispatch != revoked {
			t.Errorf("check %d: Dispatch = %v, credentials used = %v", checks, a.Dispatch, revoked)
		}
		if revoked {
			return &execution.StatusError{Status: http.StatusForbidden, Code: "CALLER_NOT_ALLOWED", Message: "access point no longer admits this caller"}
		}
		return nil
	}), server.Client(), BearerCredentials{Token: func(context.Context) (string, error) {
		revoked = true
		return "operator-token", nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	response, err := v.Invoke(context.Background(), requestContext(), Invocation{Operation: "stream-query", Payload: []byte(`{"hello":"native"}`)})
	if response != nil {
		_ = response.Body.Close()
	}
	var failure *execution.StatusError
	if !errors.As(err, &failure) || failure.Status != http.StatusForbidden || checks != 2 || calls.Load() != 0 {
		t.Fatalf("revoked agent reached dispatch: checks=%d calls=%d err=%v", checks, calls.Load(), err)
	}
}
