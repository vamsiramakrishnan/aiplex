package modelapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/vamsiramakrishnan/aiplex/internal/testutil/wait"
	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/providerlimits"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

// unresolvedLease settles like QuotaPlex: a call without final evidence is
// recorded as unknown, and its settlement fails. The error tells a complete answer
// from a broken one.
type unresolvedLease struct{ *modelLease }

func (l unresolvedLease) Finish(ctx context.Context, result execution.Result) error {
	_ = l.modelLease.Finish(ctx, result)
	switch {
	case result.Terminal || result.Rejected:
		return nil
	case result.ResponseComplete && result.Err == nil:
		return fmt.Errorf("%w: %w", execution.ErrUsageUnresolved, quotaplex.ErrTerminalEvidenceRequired)
	}
	return quotaplex.ErrTerminalEvidenceRequired
}

// failureWire is one way a model call reaches a provider.
type failureWire struct {
	name       string
	surface    func(origin string) Surface
	path, body string
}

// wireNamed returns the wire with the name from failureWires.
func wireNamed(t *testing.T, name string) failureWire {
	t.Helper()
	wires := failureWires(t)
	i := slices.IndexFunc(wires, func(wire failureWire) bool { return wire.name == name })
	if i < 0 {
		t.Fatalf("there is no wire %q", name)
	}
	return wires[i]
}

func failureWires(t *testing.T) []failureWire {
	google := func(id string) func(string) Surface {
		return func(origin string) Surface { return surface(t, origin, id) }
	}
	return []failureWire{
		{name: "Google", surface: google("models.generateContent"), path: controlledPath, body: controlledBody},
		{name: "Google stream", surface: google("models.streamGenerateContent"), path: controlledStreamPath + "?alt=sse", body: controlledBody},
		{name: "OpenAI Chat", surface: providerSurfaceFor(Provider{ID: ProviderOpenAI}, ProtocolOpenAIChat, []string{"m"}, "openai.v1.chat-completions"),
			path: "/v1/chat/completions", body: `{"model":"m","stream":true,"stream_options":{"include_usage":true},"messages":[]}`},
		{name: "OpenAI Responses", surface: providerSurfaceFor(Provider{ID: ProviderOpenAI}, ProtocolOpenAIResponses, []string{"m"}, "openai.v1.responses"),
			path: "/v1/responses", body: `{"model":"m","stream":true,"input":"hi","store":false}`},
		{name: "Anthropic", surface: providerSurfaceFor(Provider{ID: ProviderAnthropic, AnthropicVersion: "2023-06-01"}, ProtocolAnthropicMessages, []string{"m"}, "anthropic.messages"),
			path: "/v1/messages", body: `{"model":"m","max_tokens":8,"stream":true,"messages":[{"role":"user","content":"hi"}]}`},
		{name: "Bedrock", surface: providerSurfaceFor(Provider{ID: ProviderBedrock, Region: "us-east-1"}, ProtocolBedrockConverse, []string{"m.x-v1:0"}, "bedrock.converse-stream"),
			path: "/model/m.x-v1:0/converse-stream", body: `{"messages":[]}`},
		{name: "speech", surface: providerSurfaceFor(Provider{ID: ProviderOpenAI}, ProtocolOpenAIAudio, []string{"m"}, "openai.v1.audio-speech"),
			path: "/v1/audio/speech", body: `{"model":"m","input":"x","voice":"alloy"}`},
	}
}

// failureGateway serves the surface and records the failures that it reports. The host
// has to hear of one before the lease does. Only a complete answer is settled first: that
// its usage is missing, or that it is too long to inspect, shows afterwards.
func failureGateway(t *testing.T, s Surface, lease *modelLease, mutate func(*Options)) (*Gateway, *[]UpstreamFailure) {
	t.Helper()
	opts := options(t, s.Origin, newOwnership())
	if s.Provider != nil {
		opts.LiveDialer, opts.TokenSource = nil, nil
		opts.Credential = headerCredential("Authorization", "Bearer ")
	}
	failures := &[]UpstreamFailure{}
	opts.OnUpstreamFailure = func(_ context.Context, failure UpstreamFailure) {
		if lease != nil && lease.settledFailure() {
			t.Error("the lease was settled before its failure was reported")
		}
		*failures = append(*failures, failure)
	}
	if lease != nil {
		opts.Execution = ExecutionPreparerFunc(func(context.Context, ExecutionRequest) (execution.Lease, error) { return unresolvedLease{lease}, nil })
	}
	if mutate != nil {
		mutate(&opts)
	}
	g, err := NewGateway(s, opts)
	if err != nil {
		t.Fatal(err)
	}
	return g, failures
}

func (l *modelLease) settledFailure() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.ContainsFunc(l.results, func(result execution.Result) bool { return result.Err != nil })
}

// wantRefusal checks an answer that AIPlex gave in place of the provider's.
func wantRefusal(t *testing.T, w *httptest.ResponseRecorder, status int, code, retry string) {
	t.Helper()
	if w.Code != status || w.Header().Get(errorcode.Header) != code || w.Header().Get("X-Should-Retry") != retry {
		t.Fatalf("%d %s, X-Should-Retry %q, %q; want %d %s, %q", w.Code, w.Header().Get(errorcode.Header), w.Header().Get("X-Should-Retry"), w.Body, status, code, retry)
	}
}

func TestTransportFailureSurvivesUnresolvedLease(t *testing.T) {
	silent := func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		<-r.Context().Done()
	}
	for _, fault := range []struct {
		name    string
		handler http.HandlerFunc
		client  func(*http.Transport)
		status  int
		code    string
		retry   string
		kind    string
	}{
		{"no response headers", silent, func(tr *http.Transport) { tr.ResponseHeaderTimeout = 20 * time.Millisecond },
			504, "UPSTREAM_TIMEOUT", "false", "timeout"},
		{"connection lost", func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, func(*http.Transport) {},
			502, "UPSTREAM_UNAVAILABLE", "false", "transport"},
		{"connection refused", nil, func(tr *http.Transport) {
			tr.DialContext = func(context.Context, string, string) (net.Conn, error) {
				return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
			}
		}, 502, "UPSTREAM_UNAVAILABLE", "true", "transport"},
	} {
		server := httptest.NewServer(fault.handler)
		transport := server.Client().Transport.(*http.Transport).Clone()
		fault.client(transport)
		for _, wire := range failureWires(t) {
			for _, lease := range []*modelLease{nil, {}} {
				t.Run(fmt.Sprintf("%s/%s/lease %t", fault.name, wire.name, lease != nil), func(t *testing.T) {
					g, failures := failureGateway(t, wire.surface(server.URL), lease, func(o *Options) { o.HTTPClient = &http.Client{Transport: transport} })
					w := providerServe(g, "POST", wire.path, wire.body, nil)
					wantRefusal(t, w, fault.status, fault.code, fault.retry)
					if strings.Contains(w.Body.String(), strings.TrimPrefix(server.URL, "http://")) {
						t.Errorf("the answer names the upstream: %q", w.Body)
					}
					if len(*failures) != 1 {
						t.Fatalf("reported %d failures: %+v", len(*failures), *failures)
					}
					attempt := ""
					if lease != nil {
						attempt = "attempt-1"
						if len(lease.results) != 1 || !errors.As(lease.results[0].Err, new(*execution.UpstreamError)) || lease.results[0].NotSent != (fault.retry == "true") {
							t.Errorf("settled as %+v", lease.results)
						}
					}
					got := (*failures)[0]
					if got.Kind != fault.kind || got.Status != 0 || got.AttemptID != attempt || got.Operation != g.surface.Operations[0].ID || got.Model != g.surface.Models[0] || got.Err == nil || got.Elapsed <= 0 {
						t.Errorf("reported %+v", got)
					}
				})
			}
		}
		transport.CloseIdleConnections()
		server.Close()
	}
}

// The provider's own answer is the caller's answer: with its status, its text and its
// headers about a retry, whatever becomes of the settlement. The status counts as well if
// the text breaks off or is too long.
func TestProviderErrorRelayedUnderLease(t *testing.T) {
	const bound = 4096
	const body = `{"error":{"message":"the provider's words"}}`
	long := strings.Repeat("x", 2*bound)
	for _, text := range []struct {
		name, sent, delivered string
		announced             int
	}{
		{"whole", body, body, len(body)},
		{"cut", body, body, 1000},
		{"too long", long, long[:bound], len(long)},
	} {
		for _, status := range []int{400, 408, 429, 500, 503, 504} {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Content-Length", strconv.Itoa(text.announced))
				w.Header().Set("Retry-After", "7")
				w.Header().Set("X-Should-Retry", "true")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, text.sent)
			}))
			for _, wire := range failureWires(t) {
				t.Run(fmt.Sprintf("%s/%d/%s", text.name, status, wire.name), func(t *testing.T) {
					lease := &modelLease{}
					limits := 0
					g, failures := failureGateway(t, wire.surface(server.URL), lease, func(o *Options) {
						o.MaxBodyBytes = bound
						o.ObserveLimits = func(context.Context, Owner, providerlimits.Limits) { limits++ }
					})
					w := providerServe(g, "POST", wire.path, wire.body, nil)
					if w.Code != status || w.Body.String() != text.delivered || w.Header().Get("Retry-After") != "7" || w.Header().Get("X-Should-Retry") != "true" || w.Header().Get(errorcode.Header) != "" {
						t.Fatalf("got %d %q %v", w.Code, w.Body, w.Header())
					}
					if len(lease.results) != 1 || !lease.results[0].ResponseComplete || lease.results[0].StatusCode != status || len(*failures) != 0 {
						t.Fatalf("settled as %+v, reported %+v", lease.results, *failures)
					}
					if (limits == 1) != (g.surface.Provider != nil) {
						t.Errorf("observed the rate limits %d times", limits)
					}
				})
			}
			server.Close()
		}
	}
}

// Every read that must see a whole body before delivery tells a cut body from one
// that is too large.
func TestCutBodyIsNotTooLarge(t *testing.T) {
	const bound = 4096
	openAIBatches := func(id string) func(string) Surface {
		return providerSurfaceFor(Provider{ID: ProviderOpenAI}, ProtocolOpenAIBatches, []string{"m"}, id)
	}
	google := func(id string) func(string) Surface {
		return func(origin string) Surface { return surface(t, origin, id) }
	}
	chat := wireNamed(t, "OpenAI Chat").surface
	const chatBody = `{"model":"m","messages":[]}`
	upload, uploadType := multipartBody(t, map[string]string{"purpose": "batch"}, "input.jsonl", []byte(`{"body":{"model":"m"}}`+"\n"))
	for _, read := range []struct {
		name         string
		surface      func(string) Surface
		method, path string
		body         string
		contentType  string
		unleased     bool
		mutate       func(*Options)
	}{
		{name: "Google", surface: google("models.generateContent"), path: controlledPath, body: controlledBody},
		{name: "Google unleased", surface: google("models.generateContent"), path: controlledPath, body: controlledBody, unleased: true},
		{name: "provider", surface: chat, path: "/v1/chat/completions", body: chatBody},
		{name: "provider unleased", surface: chat, path: "/v1/chat/completions", body: chatBody, unleased: true},
		{name: "inspected", surface: chat, path: "/v1/chat/completions", body: chatBody, mutate: func(o *Options) { o.Hooks = wholeResponseHooks{} }},
		{name: "inspected unleased", surface: chat, path: "/v1/chat/completions", body: chatBody, unleased: true, mutate: func(o *Options) { o.Hooks = wholeResponseHooks{} }},
		{name: "image", surface: providerSurfaceFor(Provider{ID: ProviderOpenAI}, ProtocolOpenAIImages, []string{"m"}, "openai.v1.images-generations"), path: "/v1/images/generations", body: `{"model":"m","prompt":"x"}`},
		{name: "file upload", surface: openAIBatches("openai.v1.files-create"), path: "/v1/files", body: string(upload), contentType: uploadType},
		{name: "batch create", surface: openAIBatches("openai.v1.batches-create"), path: "/v1/batches", body: `{"input_file_id":"file-1","endpoint":"/v1/chat/completions","completion_window":"24h"}`},
		{name: "batch read", surface: openAIBatches("openai.v1.batches-get"), method: "GET", path: "/v1/batches/batch_1"},
		{name: "batch list", surface: openAIBatches("openai.v1.batches-list"), method: "GET", path: "/v1/batches"},
		{name: "prediction", surface: geminiDASurface("gemini.models.predictLongRunning"), path: "/v1beta/models/model-a:predictLongRunning", body: `{"instances":[{"prompt":"x"}]}`},
	} {
		for _, large := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/too large %t", read.name, large), func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("Content-Length", strconv.Itoa(2*bound))
					sent := 100
					if large {
						sent = 2 * bound
					}
					_, _ = io.WriteString(w, strings.Repeat(" ", sent))
				}))
				defer server.Close()
				lease := &modelLease{}
				if read.unleased {
					lease = nil
				}
				g, failures := failureGateway(t, read.surface(server.URL), lease, func(o *Options) {
					o.MaxBodyBytes, o.Batches, o.BatchSettler = bound, NewMemoryBatchStore(), &fakeBatchSettler{}
					o.AllowShared = func(context.Context, contracts.RequestContext, Surface, Operation) bool { return true }
					for _, resource := range []Resource{{openAIBatchFileResource, "file-1"}, {providerBatchResource, "batch_1"}} {
						if err := o.Ownership.(BatchFiles).BindFile(context.Background(), Owner{"tenant", "alice", "native"}, resource, []string{"m"}); err != nil {
							t.Fatal(err)
						}
					}
					if read.mutate != nil {
						read.mutate(o)
					}
				})
				headers := map[string]string{}
				if read.contentType != "" {
					headers["Content-Type"] = read.contentType
				}
				method := read.method
				if method == "" {
					method = "POST"
				}
				w := providerServe(g, method, read.path, read.body, headers)
				code, kind := "UPSTREAM_RESPONSE_INCOMPLETE", "incomplete"
				if large {
					code, kind = "UPSTREAM_RESPONSE_TOO_LARGE", "unacknowledged"
				}
				wantRefusal(t, w, 502, code, "false")
				if len(*failures) != 1 || (*failures)[0].Kind != kind {
					t.Errorf("reported %+v, want %s", *failures, kind)
				}
				if lease != nil && (len(lease.results) != 1 || lease.results[0].ResponseComplete || lease.results[0].Err == nil) {
					t.Errorf("settled as %+v", lease.results)
				}
			})
		}
	}
}

// wholeResponseHooks inspects every answer and withholds errors.
type wholeResponseHooks struct{}

func (wholeResponseHooks) Request(_ context.Context, _ HookExchange, body []byte) ([]byte, bool, error) {
	return body, true, nil
}
func (wholeResponseHooks) Response(_ context.Context, _ HookExchange, _ string, body []byte) ([]byte, error) {
	return body, nil
}
func (wholeResponseHooks) WithholdErrorResponse(context.Context, HookExchange) bool { return true }

// A stream that breaks before its first event can still be answered with a status.
func TestStreamFailureBeforeTheFirstEvent(t *testing.T) {
	for _, stream := range wireStreams(t) {
		for _, limit := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/limit %t", stream.name, limit), func(t *testing.T) {
				ctx, pass := wait.Deadline(t.Context())
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_, _ = io.ReadAll(r.Body)
					w.Header().Set("Content-Type", stream.media)
					if !limit {
						w.Header().Set("Content-Length", "100")
						return
					}
					w.(http.Flusher).Flush()
					<-r.Context().Done()
				}))
				defer server.Close()
				lease := &modelLease{}
				g, failures := failureGateway(t, stream.surface(server.URL), lease, func(o *Options) {
					o.ObserveDispatch = func(context.Context, DispatchOutcome) {
						if limit {
							pass()
						}
					}
				})
				r := httptest.NewRequestWithContext(ctx, "POST", stream.path, strings.NewReader(stream.body))
				r.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				g.ServeHTTP(w, r)
				status, code, kind := 502, "UPSTREAM_RESPONSE_INCOMPLETE", "incomplete"
				if limit {
					status, code, kind = 504, "UPSTREAM_TIMEOUT", "timeout"
				}
				wantRefusal(t, w, status, code, "false")
				if len(*failures) != 1 || (*failures)[0].Kind != kind || (*failures)[0].Status != 200 {
					t.Errorf("reported %+v", *failures)
				}
			})
		}
	}
}

// Nobody reads the answer of a caller that has gone, and the upstream did not fail.
func TestGoneCallerIsNoUpstreamFailure(t *testing.T) {
	for _, wire := range failureWires(t) {
		t.Run(wire.name, func(t *testing.T) {
			ctx, leave := context.WithCancel(t.Context())
			server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				_, _ = io.ReadAll(r.Body)
				leave()
				<-r.Context().Done()
			}))
			defer server.Close()
			lease := &modelLease{}
			g, failures := failureGateway(t, wire.surface(server.URL), lease, nil)
			r := httptest.NewRequestWithContext(ctx, "POST", wire.path, strings.NewReader(wire.body))
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			g.ServeHTTP(w, r)
			if len(*failures) != 0 || w.Body.Len() != 0 || w.Header().Get(errorcode.Header) != "" {
				t.Fatalf("reported %+v and wrote %q %v", *failures, w.Body, w.Header())
			}
			if len(lease.results) != 1 || !errors.Is(lease.results[0].Err, context.Canceled) {
				t.Fatalf("settled as %+v", lease.results)
			}
		})
	}
}

// Refusals of an answer the provider gave outlive a failed settlement as well. An error is
// withheld by its status, so it does not matter that its text breaks off.
func TestRefusedAnswerSurvivesUnresolvedLease(t *testing.T) {
	for _, test := range []struct {
		name        string
		status      int
		hooks       ContentHooks
		want        int
		code, retry string
		kinds       []string
	}{
		{"redirect", 307, nil, 502, "UPSTREAM_REDIRECT_REFUSED", "false", []string{"unacknowledged"}},
		{"withheld error", 503, wholeResponseHooks{}, 503, "UPSTREAM_ERROR_WITHHELD", "", nil},
	} {
		for _, wire := range []failureWire{wireNamed(t, "OpenAI Chat"), wireNamed(t, "speech")} {
			t.Run(test.name+"/"+wire.name, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Location", "/elsewhere")
					w.Header().Set("Content-Length", "1000")
					w.WriteHeader(test.status)
					_, _ = io.WriteString(w, "the provider's words")
				}))
				defer server.Close()
				lease := &modelLease{}
				g, failures := failureGateway(t, wire.surface(server.URL), lease, func(o *Options) { o.Hooks = test.hooks })
				w := providerServe(g, "POST", wire.path, wire.body, nil)
				wantRefusal(t, w, test.want, test.code, test.retry)
				if strings.Contains(w.Body.String(), "the provider's words") {
					t.Errorf("the refusal shows the answer: %q", w.Body)
				}
				var kinds []string
				for _, failure := range *failures {
					kinds = append(kinds, failure.Kind)
				}
				if len(lease.results) != 1 || lease.results[0].StatusCode != test.status || !slices.Equal(kinds, test.kinds) {
					t.Fatalf("settled as %+v, reported %+v", lease.results, *failures)
				}
			})
		}
	}
}

// The host learns that a session has opened before anything is relayed, but gets no
// dispatch outcome for it.
func TestOpenedSessionIsReported(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"session.created"}`))
		_ = drain(conn)
	}))
	defer upstream.Close()
	for _, session := range []struct {
		path, setup string
		surface     func(string) Surface
	}{
		{daLivePath, `{"setup":{"model":"models/model-a"}}`, geminiDASurface(geminiLiveOperation)},
		{callRealtime.path, "", callRealtime.surface},
	} {
		t.Run(session.path, func(t *testing.T) {
			var opened atomic.Int32
			g, _ := failureGateway(t, session.surface(upstream.URL), nil, func(o *Options) {
				var err error
				if o.LiveDialer, err = NewLiveDialer(&net.Dialer{}, nil); err != nil {
					t.Fatal(err)
				}
				o.OnSessionOpen = func() { opened.Add(1) }
				o.ObserveDispatch = func(_ context.Context, outcome DispatchOutcome) { t.Errorf("observed %+v", outcome) }
			})
			conn, _, err := dialGateway(t, g, session.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if session.setup != "" {
				_ = conn.WriteMessage(websocket.TextMessage, []byte(session.setup))
			}
			if _, _, err = conn.ReadMessage(); err != nil || opened.Load() != 1 {
				t.Fatalf("reported %d times, %v", opened.Load(), err)
			}
		})
	}
}

// refusingNetwork has nobody listening.
type refusingNetwork struct{}

func (refusingNetwork) DialContext(context.Context, string, string) (net.Conn, error) {
	return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
}

// A session dial fails after the upgrade, so its caller only gets a close code. The host
// still learns why, also from a provider that refused the handshake, and the lease settles
// what became of the request as for any other call.
func TestSessionDialFailureIsReported(t *testing.T) {
	answers := func(status int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }
	}
	for _, session := range []struct {
		name, path string
		surface    func(string) Surface
	}{
		{"Live", daLivePath, geminiDASurface(geminiLiveOperation)},
		{"Realtime", "/v1/realtime?model=fixture-model-c", callRealtime.surface},
	} {
		for _, dial := range []struct {
			name     string
			network  SafeNetworkDialer
			provider http.HandlerFunc
			kind     string
			settled  execution.Result // but for its error and evidence
		}{
			{"connection refused", refusingNetwork{}, nil, "transport", execution.Result{NotSent: true}},
			{"connection lost", &net.Dialer{}, func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, "transport", execution.Result{}},
			{"refused", &net.Dialer{}, answers(403), "provider_error", execution.Result{StatusCode: 403, ResponseComplete: true, Rejected: true}},
			{"failed", &net.Dialer{}, answers(503), "provider_error", execution.Result{StatusCode: 503, ResponseComplete: true}},
			{"no valid handshake", &net.Dialer{}, answers(101), "provider_error", execution.Result{StatusCode: 101}},
		} {
			t.Run(session.name+"/"+dial.name, func(t *testing.T) {
				upstream := httptest.NewServer(dial.provider)
				defer upstream.Close()
				s := session.surface(upstream.URL)
				lease := &requestCountModelLease{}
				var outcomes []DispatchOutcome
				g, failures := failureGateway(t, s, nil, func(o *Options) {
					o.Execution = ExecutionPreparerFunc(func(context.Context, ExecutionRequest) (execution.Lease, error) { return lease, nil })
					var err error
					if o.LiveDialer, err = NewLiveDialer(dial.network, nil); err != nil {
						t.Fatal(err)
					}
					o.ObserveDispatch = func(_ context.Context, outcome DispatchOutcome) { outcomes = append(outcomes, outcome) }
					o.OnSessionOpen = func() { t.Error("no session has opened") }
				})
				conn, _, err := dialGateway(t, g, session.path, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"setup":{"model":"models/model-a"}}`))
				var closed *websocket.CloseError
				if err = drain(conn); !websocketCloseCode(err, &closed) || closed.Code != websocket.CloseTryAgainLater || closed.Text != "upstream unavailable" {
					t.Fatalf("session ended with %v", err)
				}
				status := dial.settled.StatusCode
				if len(*failures) != 1 || (*failures)[0].Kind != dial.kind || (*failures)[0].Status != status || (*failures)[0].Operation != s.Operations[0].ID || (*failures)[0].Model == "" || (*failures)[0].AttemptID != "attempt-1" || (*failures)[0].Err == nil {
					t.Errorf("reported %+v", *failures)
				}
				if len(outcomes) != 1 || outcomes[0].Status != status || outcomes[0].NotSent != dial.settled.NotSent || (outcomes[0].Err == nil) != (status != 0) {
					t.Errorf("observed %+v", outcomes)
				}
				if len(lease.results) != 1 || lease.results[0].Err == nil {
					t.Fatalf("settled as %+v", lease.results)
				}
				settled := lease.results[0]
				settled.Err, settled.Evidence = nil, execution.ResultEvidence{}
				if settled != dial.settled {
					t.Errorf("settled as %+v, want %+v", settled, dial.settled)
				}
			})
		}
	}
}
