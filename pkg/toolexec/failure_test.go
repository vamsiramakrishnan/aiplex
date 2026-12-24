package toolexec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/testutil/wait"
	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

// failureRequests are the three ways a request reaches a tool server.
var failureRequests = map[string]string{
	"tools/call":     toolBody,
	"resources/list": `{"jsonrpc":"2.0","id":7,"method":"resources/list"}`,
	"tools/list":     `{"jsonrpc":"2.0","id":7,"method":"tools/list"}`,
}

// failureGateway serves all of them and records what the host is told.
func failureGateway(t *testing.T, server *httptest.Server, mutate func(*Options)) (*Gateway, *[]execution.Result) {
	t.Helper()
	opts := toolOptions(server, &recordingLease{})
	opts.AuthorizePrimitive = func(context.Context, contracts.RequestContext, Connection, PrimitiveRequest) error { return nil }
	opts.List = &ListOptions{
		Authorize: func(context.Context, contracts.RequestContext, Connection) error { return nil },
		Visible:   func(context.Context, contracts.RequestContext, ListedTool) bool { return true },
	}
	results := &[]execution.Result{}
	opts.ObserveResult = func(_ context.Context, result execution.Result) { *results = append(*results, result) }
	mutate(&opts)
	g, err := NewGateway(toolConnection(server), opts)
	if err != nil {
		t.Fatal(err)
	}
	return g, results
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestToolTimeoutIs504WithDispatch(t *testing.T) {
	dialFails := func(err error) func(*http.Transport) {
		return func(transport *http.Transport) {
			transport.DialContext = func(context.Context, string, string) (net.Conn, error) {
				return nil, &net.OpError{Op: "dial", Net: "tcp", Err: err}
			}
		}
	}
	hold := func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		<-r.Context().Done()
	}
	for _, test := range []struct {
		name      string
		handler   http.HandlerFunc
		transport func(*http.Transport)
		expires   bool // the call's limit passes between the response head and the body
		status    int
		code      string
		dispatch  string
		retry     string
	}{
		{name: "connect limit", transport: dialFails(os.ErrDeadlineExceeded), status: 504, code: "UPSTREAM_TIMEOUT", dispatch: "not_sent", retry: "true"},
		{name: "connection refused", transport: dialFails(errors.New("connection refused")), status: 502, code: "UPSTREAM_UNAVAILABLE", dispatch: "not_sent", retry: "true"},
		{name: "no response headers", handler: hold, transport: func(tr *http.Transport) { tr.ResponseHeaderTimeout = 20 * time.Millisecond }, status: 504, code: "UPSTREAM_TIMEOUT", dispatch: "unknown", retry: "false"},
		{name: "connection lost", handler: func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, status: 502, code: "UPSTREAM_UNAVAILABLE", dispatch: "unknown", retry: "false"},
		{name: "response not finished", handler: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.(http.Flusher).Flush()
			hold(w, r)
		}, expires: true, status: 504, code: "UPSTREAM_TIMEOUT", dispatch: "responded", retry: "false"},
		{name: "response cut", handler: func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Length", "100")
		}, status: 502, code: "UPSTREAM_RESPONSE_INVALID", dispatch: "responded"},
	} {
		for method, body := range failureRequests {
			t.Run(test.name+"/"+method, func(t *testing.T) {
				server := httptest.NewServer(test.handler)
				defer server.Close()
				transport := server.Client().Transport.(*http.Transport).Clone()
				defer transport.CloseIdleConnections()
				if test.transport != nil {
					test.transport(transport)
				}
				ctx, pass := wait.Deadline(t.Context())
				tries := 0
				g, results := failureGateway(t, server, func(o *Options) {
					o.Retry = &TransportRetry{Attempts: 2, Call: func(context.Context, Request) bool { return true }}
					o.HTTPClient = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
						tries++
						response, err := transport.RoundTrip(r)
						if test.expires {
							pass()
						}
						return response, err
					})}
				})
				w := httptest.NewRecorder()
				g.ServeHTTP(w, toolRequest(body).WithContext(ctx))
				if w.Code != test.status || w.Header().Get(errorcode.Header) != test.code || w.Header().Get("X-Should-Retry") != test.retry {
					t.Fatalf("%d %s, X-Should-Retry %q, %s", w.Code, w.Header().Get(errorcode.Header), w.Header().Get("X-Should-Retry"), w.Body)
				}
				if strings.Contains(w.Body.String(), strings.TrimPrefix(server.URL, "http://")) {
					t.Errorf("the answer names the tool server: %s", w.Body)
				}
				if repeated := tries == 2; repeated != (test.dispatch != "responded") || len(*results) != 1 {
					t.Fatalf("the host was told %d times of %d tries: %+v", len(*results), tries, *results)
				}
				result := (*results)[0]
				var failure *execution.UpstreamError
				if !errors.As(result.Err, &failure) || failure.Dispatch() != test.dispatch || result.NotSent != (test.dispatch == "not_sent") || (result.StatusCode == 200) != (test.dispatch == "responded") {
					t.Fatalf("the host was told %+v", result)
				}
				if method != "tools/call" {
					return
				}
				var got toolErrorBody
				if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
					t.Fatal(err)
				}
				mayRun := got.MayStillBeRunning != nil && *got.MayStillBeRunning
				if got.Code != test.code || got.Dispatch != test.dispatch || mayRun != (test.retry == "false") || (got.AutomaticRetry == nil) != (test.dispatch == "not_sent") {
					t.Fatalf("body %s", w.Body)
				}
			})
		}
	}
}

// A try that AIPlex stops because the caller's grant is gone is no failure of the
// tool server.
func TestStoppedTryIsNoUpstreamFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("the tool server was called") }))
	defer server.Close()
	for method, body := range failureRequests {
		g, _ := failureGateway(t, server, func(o *Options) {
			o.BeforeDispatch = func(context.Context) error { return errors.New("grant lookup failed") }
		})
		w := httptest.NewRecorder()
		g.ServeHTTP(w, toolRequest(body))
		if w.Code != 503 || w.Header().Get(errorcode.Header) != "EXECUTION_UNAVAILABLE" || strings.Contains(w.Body.String(), "grant lookup") {
			t.Errorf("%s: %d %s %s", method, w.Code, w.Header().Get(errorcode.Header), w.Body)
		}
	}
}

// The host settles a call by what it hears about the tool server.
func TestHostHearsWhyThereIsNoResponse(t *testing.T) {
	answer := func(status int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{}`)
		}
	}
	for _, test := range []struct {
		name       string
		server     http.HandlerFunc
		credential error
		status     int
		code       string
		heard      execution.Result // besides an error
	}{
		{"no credential", nil, errors.New("secret reference cannot be resolved"), 503, "CREDENTIAL_UNAVAILABLE", execution.Result{NotSent: true}},
		{"no JSON-RPC response", answer(200), nil, 502, "UPSTREAM_RESPONSE_INVALID", execution.Result{StatusCode: 200, ResponseComplete: true}},
		{"rate limit", answer(429), nil, 502, "UPSTREAM_RESPONSE_INVALID", execution.Result{StatusCode: 429, ResponseComplete: true, Rejected: true}},
	} {
		for method, body := range failureRequests {
			if method == "tools/call" && test.credential != nil {
				continue // refused before the dispatch, so there is nothing to hear
			}
			t.Run(test.name+"/"+method, func(t *testing.T) {
				server := httptest.NewServer(test.server)
				defer server.Close()
				g, results := failureGateway(t, server, func(o *Options) {
					o.TokenSource = TokenSourceFunc(func(context.Context) (string, error) { return "operator-token", test.credential })
				})
				w := httptest.NewRecorder()
				g.ServeHTTP(w, toolRequest(body))
				if w.Code != test.status || w.Header().Get(errorcode.Header) != test.code {
					t.Fatalf("%d %s", w.Code, w.Body)
				}
				if len(*results) != 1 || (*results)[0].Err == nil {
					t.Fatalf("the host was told %+v", *results)
				}
				heard := (*results)[0]
				heard.Err = nil
				if heard != test.heard {
					t.Fatalf("the host was told %+v, want %+v", heard, test.heard)
				}
			})
		}
	}
}

// A handshake that breaks off is a failure of the tool server too, though the call
// itself was never sent.
func TestHostHearsWhyTheHandshakeFailed(t *testing.T) {
	for step, broken := range []string{"initialize", "notifications/initialized"} {
		for _, expires := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/expires %t", broken, expires), func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					method, id := isolatedRequest(t, r)
					w.Header().Set("MCP-Session-Id", "session")
					w.Header().Set("Content-Type", "application/json")
					if method == broken {
						w.Header().Set("Content-Length", "1000") // of which none arrives
					}
					if method != "initialize" {
						w.WriteHeader(http.StatusAccepted)
					} else if method != broken {
						fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, id, initializeResult)
					}
					if method == broken && expires {
						w.(http.Flusher).Flush()
						<-r.Context().Done()
					}
				}))
				defer server.Close()
				ctx, pass := wait.Deadline(t.Context())
				opts, trips := toolOptions(server, &recordingLease{}), 0
				opts.HTTPClient = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
					response, err := server.Client().Transport.RoundTrip(r)
					if trips++; expires && trips == step+1 {
						pass()
					}
					return response, err
				})}
				var results []execution.Result
				opts.ObserveResult = func(_ context.Context, result execution.Result) { results = append(results, result) }
				w := httptest.NewRecorder()
				isolatedGateway(t, server, opts).ServeHTTP(w, toolRequest(toolBody).WithContext(ctx))
				if w.Code != 502 || w.Header().Get(errorcode.Header) != "UPSTREAM_SESSION_FAILED" {
					t.Errorf("%d %s", w.Code, w.Body)
				}
				var failure *execution.UpstreamError
				if len(results) != 1 || !results[0].NotSent || !errors.As(results[0].Err, &failure) || failure.Phase != execution.PhaseBody || failure.TimedOut != expires {
					t.Errorf("the host was told %+v", results)
				}
			})
		}
	}
}

// A caller that leaves ends the call itself. It gets no answer, which the host
// would otherwise record as a failure of the tool server.
func TestCallerThatLeftGetsNoAnswer(t *testing.T) {
	for _, answered := range []bool{false, true} {
		for method, body := range failureRequests {
			ctx, leave := context.WithCancel(t.Context())
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.ReadAll(r.Body)
				if answered {
					w.(http.Flusher).Flush()
				} else {
					leave()
				}
				<-r.Context().Done()
			}))
			lease := &recordingLease{}
			g, results := failureGateway(t, server, func(o *Options) {
				o.Prepare = func(context.Context, Invocation) (execution.Lease, error) { return lease, nil }
				o.HTTPClient = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
					response, err := server.Client().Transport.RoundTrip(r)
					leave()
					return response, err
				})}
			})
			w := httptest.NewRecorder()
			g.ServeHTTP(w, toolRequest(body).WithContext(ctx))
			if w.Body.Len() != 0 || w.Header().Get(errorcode.Header) != "" {
				t.Errorf("%s, answered %t: %d %s", method, answered, w.Code, w.Body)
			}
			if method == "tools/call" && (len(lease.results) != 1 || !lease.results[0].CallerGone) {
				t.Errorf("%s, answered %t: the lease was told %+v", method, answered, lease.results)
			}
			if len(*results) != 1 || (*results)[0].Err == nil || ((*results)[0].StatusCode == 200) != answered {
				t.Errorf("%s, answered %t: the host was told %+v", method, answered, *results)
			}
			server.Close()
		}
	}
}
