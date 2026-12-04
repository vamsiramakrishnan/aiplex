package toolexec

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

func TestToolCallRechecksAdmissionBeforeEveryCredentialAndDispatch(t *testing.T) {
	for _, revokeAfterFirstSend := range []bool{false, true} {
		t.Run(map[bool]string{false: "credential wait", true: "transport retry"}[revokeAfterFirstSend], func(t *testing.T) {
			var calls, credentials atomic.Int32
			var revoked atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.ReadAll(r.Body)
				calls.Add(1)
				revoked.Store(true)
				conn, _, err := w.(http.Hijacker).Hijack()
				if err == nil {
					_ = conn.Close()
				}
			}))
			defer server.Close()
			opts := toolOptions(server, nil)
			opts.Prepare = nil
			opts.BeforeDispatch = func(context.Context) error {
				if revoked.Load() {
					return &execution.StatusError{Status: http.StatusForbidden, Code: "CALLER_NOT_ALLOWED", Message: "tool admission was revoked"}
				}
				return nil
			}
			opts.TokenSource = TokenSourceFunc(func(context.Context) (string, error) {
				n := credentials.Add(1)
				// The first resolution checks credentials before the claim;
				// the second belongs to the actual send, which must recheck.
				if !revokeAfterFirstSend && n == 2 {
					revoked.Store(true)
				}
				return "operator-token", nil
			})
			opts.Retry = &TransportRetry{Attempts: 3, Call: func(context.Context, Request) bool { return true }}
			g, err := NewGateway(toolConnection(server), opts)
			if err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			g.ServeHTTP(w, toolRequest(toolBody))
			wantCalls := int32(0)
			if revokeAfterFirstSend {
				wantCalls = 1
			}
			if w.Code != http.StatusForbidden || w.Header().Get(errorcode.Header) != "CALLER_NOT_ALLOWED" || calls.Load() != wantCalls || credentials.Load() != 2 {
				t.Fatalf("revoked call dispatched or reacquired retry credentials: status=%d calls=%d credentials=%d body=%s", w.Code, calls.Load(), credentials.Load(), w.Body.String())
			}
		})
	}
}

func TestToolListRechecksAdmissionBeforeEveryCredentialAndDispatch(t *testing.T) {
	for _, revokeAfterFirstSend := range []bool{false, true} {
		t.Run(map[bool]string{false: "credential wait", true: "transport retry"}[revokeAfterFirstSend], func(t *testing.T) {
			var calls, credentials atomic.Int32
			var revoked atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.ReadAll(r.Body)
				calls.Add(1)
				revoked.Store(true)
				conn, _, err := w.(http.Hijacker).Hijack()
				if err == nil {
					_ = conn.Close()
				}
			}))
			defer server.Close()
			opts := toolOptions(server, nil)
			opts.Prepare = func(context.Context, Invocation) (execution.Lease, error) {
				t.Error("tool listing must not acquire a quota lease")
				return nil, nil
			}
			opts.Authorize = func(context.Context, contracts.RequestContext, Connection, Request) error {
				t.Error("tool listing must not require a tools/call grant")
				return nil
			}
			opts.List = &ListOptions{
				Authorize: func(context.Context, contracts.RequestContext, Connection) error { return nil },
				Visible:   func(context.Context, contracts.RequestContext, ListedTool) bool { return true },
			}
			opts.BeforeDispatch = func(context.Context) error {
				if revoked.Load() {
					return &execution.StatusError{Status: http.StatusForbidden, Code: "TENANT_SUSPENDED", Message: "tenant is suspended"}
				}
				return nil
			}
			opts.TokenSource = TokenSourceFunc(func(context.Context) (string, error) {
				credentials.Add(1)
				if !revokeAfterFirstSend {
					revoked.Store(true)
				}
				return "operator-token", nil
			})
			opts.Retry = &TransportRetry{Attempts: 3}
			g, err := NewGateway(toolConnection(server), opts)
			if err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			g.ServeHTTP(w, toolRequest(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
			wantCalls := int32(0)
			if revokeAfterFirstSend {
				wantCalls = 1
			}
			if w.Code != http.StatusForbidden || w.Header().Get(errorcode.Header) != "TENANT_SUSPENDED" || calls.Load() != wantCalls || credentials.Load() != 1 {
				t.Fatalf("revoked listing dispatched or reacquired retry credentials: status=%d calls=%d credentials=%d body=%s", w.Code, calls.Load(), credentials.Load(), w.Body.String())
			}
		})
	}
}

func TestToolListPreservesTypedAuthorizationFailure(t *testing.T) {
	for _, failure := range []execution.StatusError{
		{Status: http.StatusForbidden, Code: "AUTHORIZATION_CHANGED", Message: "execution authority changed"},
		{Status: http.StatusServiceUnavailable, Code: "AUTHORIZATION_UNAVAILABLE", Message: "current execution authority is unavailable"},
	} {
		t.Run(failure.Code, func(t *testing.T) {
			var calls, credentials atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
			defer server.Close()
			opts := toolOptions(server, nil)
			opts.TokenSource = TokenSourceFunc(func(context.Context) (string, error) {
				credentials.Add(1)
				return "operator-token", nil
			})
			opts.List = &ListOptions{
				Authorize: func(context.Context, contracts.RequestContext, Connection) error { return &failure },
				Visible:   func(context.Context, contracts.RequestContext, ListedTool) bool { return true },
			}
			g, err := NewGateway(toolConnection(server), opts)
			if err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			g.ServeHTTP(w, toolRequest(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
			if w.Code != failure.Status || w.Header().Get(errorcode.Header) != failure.Code || calls.Load() != 0 || credentials.Load() != 0 {
				t.Fatalf("listing masked authority failure or acquired credentials: status=%d code=%s calls=%d credentials=%d", w.Code, w.Header().Get(errorcode.Header), calls.Load(), credentials.Load())
			}
		})
	}
}

func TestToolCallPreservesTypedAuthorizationFailure(t *testing.T) {
	for _, failure := range []execution.StatusError{
		{Status: http.StatusForbidden, Code: "AUTHORIZATION_CHANGED", Message: "execution authority changed"},
		{Status: http.StatusServiceUnavailable, Code: "AUTHORIZATION_UNAVAILABLE", Message: "current execution authority is unavailable"},
	} {
		t.Run(failure.Code, func(t *testing.T) {
			var calls, credentials, prepared atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
			defer server.Close()
			opts := toolOptions(server, nil)
			opts.TokenSource = TokenSourceFunc(func(context.Context) (string, error) {
				credentials.Add(1)
				return "operator-token", nil
			})
			opts.Prepare = func(context.Context, Invocation) (execution.Lease, error) {
				prepared.Add(1)
				return &recordingLease{}, nil
			}
			opts.Authorize = func(context.Context, contracts.RequestContext, Connection, Request) error {
				return fmt.Errorf("host admission: %w", &failure)
			}
			g, err := NewGateway(toolConnection(server), opts)
			if err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			g.ServeHTTP(w, toolRequest(toolBody))
			if w.Code != failure.Status || w.Header().Get(errorcode.Header) != failure.Code || calls.Load() != 0 || credentials.Load() != 0 || prepared.Load() != 0 {
				t.Fatalf("call masked authority failure or reached quota/credentials: status=%d code=%s calls=%d credentials=%d prepared=%d", w.Code, w.Header().Get(errorcode.Header), calls.Load(), credentials.Load(), prepared.Load())
			}
		})
	}
}
