package cloudagents

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

type agentHookLease struct {
	events                          *[]string
	claimErr, observeErr, finishErr error
	claims, aborts                  int
	observations                    []execution.Observation
	results                         []execution.Result
	resourceID                      string
}

func (l *agentHookLease) AttemptID() string { return "attempt-agent" }
func (l *agentHookLease) BeforeDispatch(context.Context) error {
	l.claims++
	if l.events != nil {
		*l.events = append(*l.events, "claim")
	}
	return l.claimErr
}
func (l *agentHookLease) Observe(_ context.Context, o execution.Observation) error {
	l.observations = append(l.observations, o)
	if l.events != nil {
		*l.events = append(*l.events, "observe")
	}
	return l.observeErr
}
func (l *agentHookLease) Resource(_ context.Context, r execution.Resource) error {
	l.resourceID = r.ID
	return nil
}
func (l *agentHookLease) Finish(_ context.Context, r execution.Result) error {
	l.results = append(l.results, r)
	if l.events != nil {
		*l.events = append(*l.events, "finish")
	}
	return l.finishErr
}
func (l *agentHookLease) Abort(context.Context) error { l.aborts++; return nil }
func controlledAgent(t *testing.T, server *httptest.Server, lease *agentHookLease, credentials Authenticator, prepareErr error) *Invoker {
	t.Helper()
	c := baseConnection(GoogleRuntime, server.URL)
	c.ResourceID = "projects/p/locations/us-central1/reasoningEngines/agent"
	v, e := NewInvoker(c, AuthorizeFunc(allow), server.Client(), credentials, WithExecutionPreparer(ExecutionPreparerFunc(func(_ context.Context, in ExecutionRequest) (execution.Lease, error) {
		if lease.events != nil {
			*lease.events = append(*lease.events, "prepare")
		}
		if in.Method != "POST" || !strings.HasSuffix(in.Path, ":streamQuery") || string(in.Body) != `{"hello":"native"}` || in.Headers.Get("Authorization") != "" {
			t.Error("invalid private execution snapshot", in)
		}
		return lease, prepareErr
	})))
	if e != nil {
		t.Fatal(e)
	}
	return v
}
func TestControlledAgentAdmissionBeforeCredentialsAndOneShotDispatch(t *testing.T) {
	var calls atomic.Int32
	events := []string{}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		events = append(events, "dispatch")
		io.WriteString(w, "native-agent-result")
	}))
	defer server.Close()
	for _, denied := range []bool{true, false} {
		events = nil
		lease := &agentHookLease{events: &events}
		credentials := 0
		var rejected error
		if denied {
			rejected = &execution.StatusError{Status: 429, Code: "QUOTA_DENIED", Message: "quota exhausted"}
		}
		v := controlledAgent(t, server, lease, BearerCredentials{Token: func(context.Context) (string, error) {
			credentials++
			events = append(events, "credentials")
			return "token", nil
		}}, rejected)
		response, e := v.Invoke(context.Background(), requestContext(), Invocation{Operation: "stream-query", Payload: []byte(`{"hello":"native"}`)})
		if denied {
			if e == nil || credentials != 0 || calls.Load() != 0 {
				t.Fatal("admission denial acquired credentials/dispatched", e, credentials, calls.Load())
			}
			continue
		}
		if e != nil {
			t.Fatal(e)
		}
		body, e := io.ReadAll(response.Body)
		response.Body.Close()
		if e != nil || string(body) != "native-agent-result" || response.Header.Get(execution.AttemptHeader) != "attempt-agent" {
			t.Fatal(string(body), e)
		}
		if !reflect.DeepEqual(events, []string{"prepare", "credentials", "claim", "dispatch", "observe", "finish"}) {
			t.Fatal("wrong lifecycle order", events)
		}
		if len(lease.results) != 1 || !lease.results[0].ResponseComplete || lease.observations[0].Counters["requests"] != 1 {
			t.Fatal("HTTP-RPC completion not acknowledged", lease.results, lease.observations)
		}
	}
}
func TestControlledAgentBinaryStreamRetainsTailUntilDurableEOF(t *testing.T) {
	for _, badAck := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "unacknowledged"}[badAck], func(t *testing.T) {
			release := make(chan struct{})
			var once sync.Once
			closeRelease := func() { once.Do(func() { close(release) }) }
			defer closeRelease()
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
				w.Write([]byte{0, 1, 2, 3})
				w.(http.Flusher).Flush()
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
				w.Write([]byte{4, 5})
			}))
			defer server.Close()
			lease := &agentHookLease{}
			if badAck {
				lease.observeErr = errors.New("durability unavailable")
			}
			v := controlledAgent(t, server, lease, BearerCredentials{Token: func(context.Context) (string, error) { return "token", nil }}, nil)
			response, e := v.Invoke(context.Background(), requestContext(), Invocation{Operation: "stream-query", Payload: []byte(`{"hello":"native"}`)})
			if e != nil {
				t.Fatal(e)
			}
			defer response.Body.Close()
			first := make([]byte, 3)
			if _, e = io.ReadFull(response.Body, first); e != nil || !bytes.Equal(first, []byte{0, 1, 2}) {
				t.Fatal("early native stream buffered/changed", first, e)
			}
			if len(lease.observations) != 0 {
				t.Fatal("partial HTTP stream settled")
			}
			closeRelease()
			tail, e := io.ReadAll(response.Body)
			if badAck {
				if e == nil || bytes.Contains(tail, []byte{5}) {
					t.Fatal("unacknowledged final byte released", tail, e)
				}
			} else if e != nil || !bytes.Equal(append(first, tail...), []byte{0, 1, 2, 3, 4, 5}) {
				t.Fatal("binary native bytes changed", tail, e)
			}
		})
	}
}
func TestControlledAgentCloseOrCancelledReadRetainsUnknownExposure(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "partial")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	lease := &agentHookLease{}
	v := controlledAgent(t, server, lease, BearerCredentials{Token: func(context.Context) (string, error) { return "token", nil }}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	response, e := v.Invoke(ctx, requestContext(), Invocation{Operation: "stream-query", Payload: []byte(`{"hello":"native"}`)})
	if e != nil {
		cancel()
		t.Fatal(e)
	}
	cancel()
	response.Body.Close()
	if lease.aborts != 0 || lease.claims != 1 || len(lease.observations) != 0 || len(lease.results) != 1 || lease.results[0].ResponseComplete {
		t.Fatal("uncertain dispatch was refunded or settled", lease)
	}
	if !lease.results[0].CallerGone {
		t.Fatal("the lease does not learn that the caller left", lease.results)
	}
}
func TestControlledAgentPreclaimFailureAbortsOnlyUndispatchedLease(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer server.Close()
	lease := &agentHookLease{claimErr: errors.New("scope changed")}
	v := controlledAgent(t, server, lease, BearerCredentials{Token: func(context.Context) (string, error) { return "token", nil }}, nil)
	if _, e := v.Invoke(context.Background(), requestContext(), Invocation{Operation: "stream-query", Payload: []byte(`{"hello":"native"}`)}); e == nil || calls.Load() != 0 || lease.aborts != 1 || len(lease.results) != 0 {
		t.Fatal("preclaim failure created provider work", e, calls.Load(), lease)
	}
}

// A settlement that fails may withhold a result. It replaces neither the reason
// an invocation failed nor the agent's own error.
func TestAgentSettlementErrorDoesNotReplaceFailure(t *testing.T) {
	invoke := func(t *testing.T, handler http.HandlerFunc, dialErr error) (execution.Result, string, error) {
		server := httptest.NewTLSServer(handler)
		defer server.Close()
		if dialErr != nil {
			server.Client().Transport.(*http.Transport).DialContext = func(context.Context, string, string) (net.Conn, error) { return nil, dialErr }
		}
		lease := &agentHookLease{finishErr: &execution.StatusError{Status: 503, Code: "QUOTA_UNKNOWN_UNACKNOWLEDGED", Message: "not recorded"}}
		v := controlledAgent(t, server, lease, BearerCredentials{Token: func(context.Context) (string, error) { return "token", nil }}, nil)
		response, err := v.Invoke(t.Context(), requestContext(), Invocation{Operation: "stream-query", Payload: []byte(`{"hello":"native"}`)})
		var body []byte
		if err == nil {
			body, err = io.ReadAll(response.Body)
			response.Body.Close()
		}
		if len(lease.results) != 1 {
			t.Fatalf("settled %d times: %+v", len(lease.results), lease.results)
		}
		return lease.results[0], string(body), err
	}
	for _, test := range []struct {
		name    string
		handler http.HandlerFunc
		dialErr error
		code    string
		result  execution.Result
	}{
		{name: "connection refused", dialErr: errors.New("connection refused"), code: "UPSTREAM_UNAVAILABLE", result: execution.Result{NotSent: true}},
		{name: "connection lost", handler: func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, code: "UPSTREAM_UNAVAILABLE"},
		{name: "response cut", handler: func(w http.ResponseWriter, _ *http.Request) {
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}, code: "UPSTREAM_RESPONSE_INCOMPLETE", result: execution.Result{StatusCode: 200}},
	} {
		t.Run(test.name, func(t *testing.T) {
			result, _, err := invoke(t, test.handler, test.dialErr)
			var failure *execution.UpstreamError
			var settlement *execution.StatusError
			if !errors.As(err, &failure) || failure.Refusal().Code != test.code || errors.As(err, &settlement) {
				t.Fatalf("the caller got %v", err)
			}
			if result.Err != err || result.NotSent != test.result.NotSent || result.StatusCode != test.result.StatusCode || result.ResponseComplete {
				t.Fatalf("settled as %+v", result)
			}
		})
	}
	t.Run("agent error", func(t *testing.T) {
		result, body, err := invoke(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, "agent failed")
		}, nil)
		if err != nil || body != "agent failed" || result.StatusCode != 500 {
			t.Fatalf("%q, %v, settled as %+v", body, err, result)
		}
	})
	t.Run("result", func(t *testing.T) {
		_, body, err := invoke(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "agent result") }, nil)
		var settlement *execution.StatusError
		if !errors.As(err, &settlement) || body == "agent result" {
			t.Fatalf("an unsettled result was delivered: %q, %v", body, err)
		}
	})
}
func TestControlledCopilotConversationSeparatesDelegatedActors(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"conversationId":"conversation1"}`) }))
	defer server.Close()
	sessions := NewMemorySessionStore()
	lease := &agentHookLease{}
	v, e := NewInvoker(baseConnection(CopilotStudio, server.URL), AuthorizeFunc(allow), server.Client(), BearerCredentials{Token: func(context.Context) (string, error) { return "token", nil }}, WithSessionStore(sessions), WithExecutionPreparer(ExecutionPreparerFunc(func(context.Context, ExecutionRequest) (execution.Lease, error) { return lease, nil })))
	if e != nil {
		t.Fatal(e)
	}
	caller := requestContext()
	caller.ActorID = "actor-a"
	response, e := v.Invoke(context.Background(), caller, Invocation{Operation: "start-conversation"})
	if e != nil {
		t.Fatal(e)
	}
	io.ReadAll(response.Body)
	response.Body.Close()
	if lease.resourceID != "conversation1" {
		t.Fatal("native session was not pinned")
	}
	caller.ActorID = "actor-b"
	if _, e = v.Invoke(context.Background(), caller, Invocation{Operation: "send-activity", SessionID: "conversation1"}); e == nil {
		t.Fatal("another delegated actor adopted conversation")
	}
}

func TestControlledAgentUpstreamRejectionSettlesZeroWithoutUnknownHold(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		read   bool
	}{
		{"401-small", http.StatusUnauthorized, `{"error":"unauthorized"}`, false},
		{"403-small-closed-early", http.StatusForbidden, `{"error":"forbidden"}`, false},
		{"403-large-closed-early", http.StatusForbidden, strings.Repeat("X", 256*1024), false},
		{"429-small-read-all", http.StatusTooManyRequests, `{"error":"rate limited"}`, true},
		{"429-large-closed-early", http.StatusTooManyRequests, strings.Repeat("R", 256*1024), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			lease := &agentHookLease{}
			v := controlledAgent(t, server, lease, BearerCredentials{Token: func(context.Context) (string, error) { return "token", nil }}, nil)
			resp, err := v.Invoke(context.Background(), requestContext(), Invocation{Operation: "stream-query", Payload: []byte(`{"hello":"native"}`)})
			if err != nil {
				t.Fatal(err)
			}
			if tc.read {
				_, _ = io.ReadAll(resp.Body)
			} else {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			}
			if err := resp.Body.Close(); err != nil {
				t.Fatalf("unexpected close error: %v", err)
			}
			if len(lease.observations) != 0 {
				t.Fatalf("rejected upstream response observed billable requests: %+v", lease.observations)
			}
			if len(lease.results) != 1 || !lease.results[0].Rejected || !lease.results[0].ResponseComplete || lease.results[0].StatusCode != tc.status || lease.results[0].Err != nil {
				t.Fatalf("expected clean Rejected finish for status %d, got %+v", tc.status, lease.results)
			}
		})
	}
}
