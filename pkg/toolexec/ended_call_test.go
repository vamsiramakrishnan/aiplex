package toolexec

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

// A call that the tool server ended is over, even if nobody knows what it did. One that
// was given up here may still run there.
func TestLeaseHearsWhoEndedTheCall(t *testing.T) {
	answer := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}
	}
	for name, test := range map[string]struct {
		server http.HandlerFunc
		status int // as the lease hears it
		ended  bool
	}{
		"error status":         {answer(500, `{}`), 500, true},
		"no JSON-RPC response": {answer(200, `{}`), 200, true},
		"connection lost":      {func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, 0, true},
		"answer cut":           {func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Content-Length", "100") }, 200, true},
		"answer too large":     {answer(200, strings.Repeat(" ", 200)), 200, false},
		"time limit": {func(_ http.ResponseWriter, r *http.Request) {
			_, _ = io.ReadAll(r.Body)
			<-r.Context().Done()
		}, 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(test.server)
			defer server.Close()
			transport := server.Client().Transport.(*http.Transport).Clone()
			defer transport.CloseIdleConnections()
			if name == "time limit" {
				transport.ResponseHeaderTimeout = 20 * time.Millisecond
			}
			lease := &recordingLease{}
			g, _ := failureGateway(t, server, func(o *Options) {
				o.Prepare = func(context.Context, Invocation) (execution.Lease, error) { return lease, nil }
				o.HTTPClient = &http.Client{Transport: transport}
				o.MaxResponseBytes = 100
			})
			g.ServeHTTP(httptest.NewRecorder(), toolRequest(toolBody))
			if len(lease.results) != 1 {
				t.Fatalf("the lease was told %+v", lease.results)
			}
			if got := lease.results[0]; got.EndedByUpstream() != test.ended || got.StatusCode != test.status || got.ResponseComplete || got.Terminal {
				t.Fatalf("the lease was told %+v, want ended %t with status %d", got, test.ended, test.status)
			}
		})
	}
}
