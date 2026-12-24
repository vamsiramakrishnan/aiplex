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
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/vamsiramakrishnan/aiplex/internal/testutil/wait"
	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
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
	media      bool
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
			path: "/v1/audio/speech", body: `{"model":"m","input":"x","voice":"alloy"}`, media: true},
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
						// A media lease does not release a call that was not sent.
						if len(lease.results) != 1 || !errors.As(lease.results[0].Err, new(*execution.UpstreamError)) || lease.results[0].NotSent != (fault.retry == "true" && !wire.media) {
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

// The provider's own answer is the caller's answer: with its status, its body and
// its Retry-After, whatever becomes of the settlement.
func TestProviderErrorRelayedUnderLease(t *testing.T) {
	const body = `{"error":{"message":"the provider's words"}}`
	for _, status := range []int{408, 429, 500, 503, 504} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}))
		for _, wire := range failureWires(t) {
			t.Run(fmt.Sprintf("%d/%s", status, wire.name), func(t *testing.T) {
				lease := &modelLease{}
				g, failures := failureGateway(t, wire.surface(server.URL), lease, nil)
				w := providerServe(g, "POST", wire.path, wire.body, nil)
				if w.Code != status || w.Body.String() != body || w.Header().Get("Retry-After") != "7" || w.Header().Get(errorcode.Header) != "" {
					t.Fatalf("got %d %q %v", w.Code, w.Body, w.Header())
				}
				if len(lease.results) != 1 || !lease.results[0].ResponseComplete || lease.results[0].StatusCode != status || len(*failures) != 0 {
					t.Fatalf("settled as %+v, reported %+v", lease.results, *failures)
				}
			})
		}
		server.Close()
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
	chat := failureWires(t)[2].surface
	const chatBody = `{"model":"m","messages":[]}`
	upload, uploadType := multipartBody(t, map[string]string{"purpose": "batch"}, "input.jsonl", []byte("{}\n"))
	for _, read := range []struct {
		name         string
		surface      func(string) Surface
		method, path string
		body         string
		contentType  string
		status       int
		unleased     bool
		mutate       func(*Options)
	}{
		{name: "Google", surface: google("models.generateContent"), path: controlledPath, body: controlledBody},
		{name: "Google error", surface: google("models.generateContent"), path: controlledPath, body: controlledBody, status: 503},
		{name: "Google unleased", surface: google("models.generateContent"), path: controlledPath, body: controlledBody, unleased: true},
		{name: "provider", surface: chat, path: "/v1/chat/completions", body: chatBody},
		{name: "provider error", surface: chat, path: "/v1/chat/completions", body: chatBody, status: 503},
		{name: "provider error read twice", surface: chat, path: "/v1/chat/completions", body: chatBody, status: 429},
		{name: "provider unleased", surface: chat, path: "/v1/chat/completions", body: chatBody, unleased: true},
		{name: "inspected", surface: chat, path: "/v1/chat/completions", body: chatBody, mutate: func(o *Options) { o.Hooks = wholeResponseHooks{} }},
		{name: "inspected unleased", surface: chat, path: "/v1/chat/completions", body: chatBody, unleased: true, mutate: func(o *Options) { o.Hooks = wholeResponseHooks{} }},
		{name: "withheld error", surface: chat, path: "/v1/chat/completions", body: chatBody, status: 503, mutate: func(o *Options) { o.Hooks = wholeResponseHooks{} }},
		{name: "image", surface: providerSurfaceFor(Provider{ID: ProviderOpenAI}, ProtocolOpenAIImages, []string{"m"}, "openai.v1.images-generations"), path: "/v1/images/generations", body: `{"model":"m","prompt":"x"}`},
		{name: "image error", surface: providerSurfaceFor(Provider{ID: ProviderOpenAI}, ProtocolOpenAIImages, []string{"m"}, "openai.v1.images-generations"), path: "/v1/images/generations", body: `{"model":"m","prompt":"x"}`, status: 503},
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
					if read.status != 0 {
						w.WriteHeader(read.status)
					}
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
						if err := o.Ownership.Bind(context.Background(), Owner{"tenant", "alice", "native"}, resource); err != nil {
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
	for _, wire := range failureWires(t)[1:5] {
		for _, limit := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/limit %t", wire.name, limit), func(t *testing.T) {
				ctx, pass := wait.Deadline(t.Context())
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_, _ = io.ReadAll(r.Body)
					w.Header().Set("Content-Type", "text/event-stream")
					if !limit {
						w.Header().Set("Content-Length", "100")
						return
					}
					w.(http.Flusher).Flush()
					<-r.Context().Done()
				}))
				defer server.Close()
				lease := &modelLease{}
				g, failures := failureGateway(t, wire.surface(server.URL), lease, func(o *Options) {
					o.ObserveDispatch = func(context.Context, DispatchOutcome) {
						if limit {
							pass()
						}
					}
				})
				r := httptest.NewRequestWithContext(ctx, "POST", wire.path, strings.NewReader(wire.body))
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

// Refusals of an answer the provider gave outlive a failed settlement as well.
func TestRefusedAnswerSurvivesUnresolvedLease(t *testing.T) {
	chat := failureWires(t)[2]
	speech := failureWires(t)[6]
	for _, test := range []struct {
		name   string
		status int
		hooks  ContentHooks
		want   int
		code   string
	}{
		{"redirect", 307, nil, 502, "UPSTREAM_REDIRECT_REFUSED"},
		{"withheld error", 503, wholeResponseHooks{}, 503, ""},
	} {
		for _, wire := range []failureWire{chat, speech} {
			t.Run(test.name+"/"+wire.name, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Location", "/elsewhere")
					w.WriteHeader(test.status)
					_, _ = io.WriteString(w, "the provider's words")
				}))
				defer server.Close()
				lease := &modelLease{}
				g, _ := failureGateway(t, wire.surface(server.URL), lease, func(o *Options) { o.Hooks = test.hooks })
				w := providerServe(g, "POST", wire.path, wire.body, nil)
				if w.Code != test.want || test.code != "" && w.Header().Get(errorcode.Header) != test.code || strings.Contains(w.Body.String(), "the provider's words") {
					t.Fatalf("got %d %v %q", w.Code, w.Header(), w.Body)
				}
				if len(lease.results) != 1 {
					t.Fatalf("settled %d times", len(lease.results))
				}
			})
		}
	}
}

// A session dial fails after the upgrade, so its caller only gets a close code.
// The host still learns why, but not of an upstream that refused the handshake.
func TestSessionDialFailureIsReported(t *testing.T) {
	const setup = `{"setup":{"model":"models/model-a"}}`
	for _, session := range []struct {
		name    string
		surface func(string) Surface
		path    string
	}{
		{"Live", geminiDASurface(geminiLiveOperation), daLivePath},
		{"Realtime", callRealtime.surface, "/v1/realtime?model=fixture-model-c"},
	} {
		for _, answers := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/upstream answers %t", session.name, answers), func(t *testing.T) {
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					if !answers {
						panic(http.ErrAbortHandler)
					}
					w.WriteHeader(http.StatusServiceUnavailable)
				}))
				defer upstream.Close()
				s := session.surface(upstream.URL)
				opts := options(t, upstream.URL, newOwnership())
				opts.TokenSource, opts.Credential = nil, headerCredential("Authorization", "Bearer ")
				var mu sync.Mutex
				var failures []UpstreamFailure
				opts.OnUpstreamFailure = func(_ context.Context, failure UpstreamFailure) {
					mu.Lock()
					defer mu.Unlock()
					failures = append(failures, failure)
				}
				g, err := NewGateway(s, opts)
				if err != nil {
					t.Fatal(err)
				}
				conn, _, err := dialGateway(t, g, session.path, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				_ = conn.WriteMessage(websocket.TextMessage, []byte(setup))
				var closed *websocket.CloseError
				if err = drain(conn); !websocketCloseCode(err, &closed) || closed.Code != websocket.CloseTryAgainLater || closed.Text != "upstream unavailable" {
					t.Fatalf("session ended with %v", err)
				}
				mu.Lock()
				defer mu.Unlock()
				if answers {
					if len(failures) != 0 {
						t.Fatalf("reported %+v", failures)
					}
					return
				}
				if len(failures) != 1 || failures[0].Kind != "transport" || failures[0].Operation != s.Operations[0].ID || failures[0].Model == "" {
					t.Fatalf("reported %+v", failures)
				}
			})
		}
	}
}
