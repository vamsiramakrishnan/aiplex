package toolexec

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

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
