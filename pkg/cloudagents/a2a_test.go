package cloudagents

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

func TestProviderA2AValidationWithAndWithoutLoopback(t *testing.T) {
	if ProviderA2A != "a2a" {
		t.Fatalf("ProviderA2A = %q, want a2a", ProviderA2A)
	}

	validCases := []struct {
		name     string
		endpoint string
		resource string
		prodOK   bool
		loopOK   bool
	}{
		{"https origin", "https://agents.example.com", "research-agent", true, true},
		{"https origin slash", "https://agents.example.com/", "research-agent", true, true},
		{"https subpath", "https://agents.example.com/ap/team-1/a2a", "agents/research-agent", true, true},
		{"loopback 127.0.0.1", "http://127.0.0.1:9000", "research-agent", false, true},
		{"loopback localhost path", "http://localhost:9000/ap/dev/a2a", "research-agent", false, true},
		{"loopback ipv6", "http://[::1]:9000/a2a", "a2a:research", false, true},
		{"non-loopback http", "http://agents.example.com", "research-agent", false, false},
		{"nip.io loopback bypass", "http://127.0.0.1.nip.io:9000", "research-agent", false, false},
		{"localtest.me bypass", "http://localtest.me:9000", "research-agent", false, false},
		{"unspecified 0.0.0.0", "http://0.0.0.0:9000", "research-agent", false, false},
		{"https 0.0.0.0", "https://0.0.0.0", "research-agent", false, false},
		{"metadata ip http", "http://169.254.169.254", "research-agent", false, false},
		{"metadata ip https", "https://169.254.169.254", "research-agent", false, false},
		{"userinfo", "https://user:pass@agents.example.com", "research-agent", false, false},
		{"query", "https://agents.example.com?token=secret", "research-agent", false, false},
		{"empty query", "https://agents.example.com?", "research-agent", false, false},
		{"fragment", "https://agents.example.com#frag", "research-agent", false, false},
		{"dotdot path", "https://agents.example.com/a/../b", "research-agent", false, false},
		{"double slash path", "https://agents.example.com/a//b", "research-agent", false, false},
		{"trailing slash subpath", "https://agents.example.com/a2a/", "research-agent", false, false},
		{"percent escape path", "https://agents.example.com/%2e%2e/a2a", "research-agent", false, false},
		{"uppercase scheme", "HTTPS://agents.example.com", "research-agent", false, false},
		{"empty resource", "https://agents.example.com", "", false, false},
		{"url in resource", "https://agents.example.com", "https://evil.example", false, false},
		{"traversal in resource", "https://agents.example.com", "agents/../secret", false, false},
		{"space in resource", "https://agents.example.com", "bad agent", false, false},
	}

	for _, tc := range validCases {
		t.Run(tc.name, func(t *testing.T) {
			c := baseConnection(ProviderA2A, tc.endpoint)
			c.ResourceID = tc.resource
			if got := c.Validate() == nil; got != tc.prodOK {
				t.Errorf("Validate() = %v, want %v", got, tc.prodOK)
			}
			if got := c.ValidateWith(false) == nil; got != tc.prodOK {
				t.Errorf("ValidateWith(false) = %v, want %v", got, tc.prodOK)
			}
			if got := c.ValidateWith(true) == nil; got != tc.loopOK {
				t.Errorf("ValidateWith(true) = %v, want %v", got, tc.loopOK)
			}
		})
	}
}

func TestA2ATargetURLAndStreamingClassification(t *testing.T) {
	if !IsStreamingOperation(ProviderA2A, A2AOperationSendSubscribe) {
		t.Fatal("send-subscribe must be classified as streaming")
	}
	for _, op := range []string{A2AOperationSend, A2AOperationGet, A2AOperationCancel, A2AOperationCard} {
		if IsStreamingOperation(ProviderA2A, op) {
			t.Fatalf("%s must not be classified as streaming", op)
		}
	}
	if !IsStreamingOperation(GoogleRuntime, "stream-query") || IsStreamingOperation(GoogleRuntime, "query") {
		t.Fatal("GoogleRuntime streaming classification changed")
	}
	if !IsStreamingOperation(GeminiEnterprise, "stream-assist") || IsStreamingOperation(GeminiEnterprise, "assist") {
		t.Fatal("GeminiEnterprise streaming classification changed")
	}

	cases := []struct {
		endpoint, op, wantMethod, wantURL string
		wantStream                        bool
	}{
		{"https://agent.example.com", "send", "POST", "https://agent.example.com/", false},
		{"https://agent.example.com/", "send-subscribe", "POST", "https://agent.example.com/", true},
		{"https://agent.example.com", "get", "POST", "https://agent.example.com/", false},
		{"https://agent.example.com", "cancel", "POST", "https://agent.example.com/", false},
		{"https://agent.example.com", "card", "GET", "https://agent.example.com/.well-known/agent.json", false},
		{"https://agent.example.com/ap/team/a2a", "send", "POST", "https://agent.example.com/ap/team/a2a", false},
		{"https://agent.example.com/ap/team/a2a", "send-subscribe", "POST", "https://agent.example.com/ap/team/a2a", true},
		{"https://agent.example.com/ap/team/a2a", "card", "GET", "https://agent.example.com/ap/team/a2a/.well-known/agent.json", false},
	}
	for _, tc := range cases {
		m, u, s, err := A2ATargetURL(tc.endpoint, tc.op)
		if err != nil {
			t.Fatalf("A2ATargetURL(%q, %q) error: %v", tc.endpoint, tc.op, err)
		}
		if m != tc.wantMethod || u != tc.wantURL || s != tc.wantStream {
			t.Fatalf("A2ATargetURL(%q, %q) = (%q, %q, %v), want (%q, %q, %v)", tc.endpoint, tc.op, m, u, s, tc.wantMethod, tc.wantURL, tc.wantStream)
		}
	}
	if _, _, _, err := A2ATargetURL("https://agent.example.com", "unknown-op"); err == nil {
		t.Fatal("unsupported operation accepted")
	}
}

func TestProviderA2AInvokeOperationsStreamingAndSmugglingPrevention(t *testing.T) {
	arrived := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce atomic.Bool
	closeRelease := func() {
		if releaseOnce.CompareAndSwap(false, true) {
			close(release)
		}
	}
	defer closeRelease()

	var gotMethod, gotPath, gotAccept, gotAuth string
	var gotBody []byte
	var hits atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotAccept = r.Header.Get("Accept")
		gotAuth = r.Header.Get("Authorization")
		gotBody, _ = io.ReadAll(r.Body)

		if r.Method == http.MethodGet && r.URL.Path == "/ap/team-1/a2a/.well-known/agent.json" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"name":"team-1","url":"https://agent.example.com/ap/team-1/a2a","version":"1.0.0","capabilities":{"streaming":true},"skills":[]}`)
			return
		}
		if strings.Contains(string(gotBody), `"tasks/sendSubscribe"`) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("data: {\"jsonrpc\":\"2.0\",\"id\":\"1\",\"result\":{\"id\":\"t1\",\"status\":{\"state\":\"working\"}}}\n\n"))
			w.(http.Flusher).Flush()
			close(arrived)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			_, _ = w.Write([]byte("data: {\"jsonrpc\":\"2.0\",\"id\":\"1\",\"result\":{\"id\":\"t1\",\"status\":{\"state\":\"completed\"},\"final\":true}}\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":"1","result":{"id":"t1","status":{"state":"completed"}}}`)
	}))
	defer server.Close()

	c := baseConnection(ProviderA2A, server.URL+"/ap/team-1/a2a")
	c.ResourceID = "research-agent"
	creds := BearerCredentials{Token: func(context.Context) (string, error) { return "a2a-token", nil }}

	var seenStreaming []bool
	lease := &agentHookLease{}
	inv, err := NewInvoker(c, AuthorizeFunc(allow), server.Client(), creds, WithExecutionPreparer(ExecutionPreparerFunc(func(_ context.Context, req ExecutionRequest) (execution.Lease, error) {
		seenStreaming = append(seenStreaming, req.Streaming)
		return lease, nil
	})))
	if err != nil {
		t.Fatalf("NewInvoker failed: %v", err)
	}

	// 1. "card" operation uses GET /.well-known/agent.json with nil body and non-streaming classification.
	resp, err := inv.Invoke(context.Background(), requestContext(), Invocation{Operation: A2AOperationCard})
	if err != nil {
		t.Fatalf("card invoke failed: %v", err)
	}
	cardBytes, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || gotMethod != http.MethodGet || gotPath != "/ap/team-1/a2a/.well-known/agent.json" || len(gotBody) != 0 || gotAuth != "Bearer a2a-token" || !strings.Contains(string(cardBytes), `"streaming":true`) {
		t.Fatalf("unexpected card call: method=%s path=%s auth=%q body=%q resp=%q err=%v", gotMethod, gotPath, gotAuth, gotBody, cardBytes, err)
	}

	// 2. "send", "get", "cancel" POST JSON-RPC 2.0 to the endpoint path cleanly.
	for _, tc := range []struct {
		op     string
		method string
	}{
		{A2AOperationSend, "tasks/send"},
		{A2AOperationGet, "tasks/get"},
		{A2AOperationCancel, "tasks/cancel"},
	} {
		payload := []byte(`{"jsonrpc":"2.0","id":"1","method":"` + tc.method + `","params":{"id":"t1"}}`)
		resp, err := inv.Invoke(context.Background(), requestContext(), Invocation{Operation: tc.op, Payload: payload})
		if err != nil {
			t.Fatalf("%s invoke failed: %v", tc.op, err)
		}
		_, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		if gotMethod != http.MethodPost || gotPath != "/ap/team-1/a2a" || string(gotBody) != string(payload) {
			t.Fatalf("%s call mismatch: method=%s path=%s body=%s", tc.op, gotMethod, gotPath, gotBody)
		}
	}

	// 3. "send-subscribe" classifies Streaming=true, sets Accept: text/event-stream, and streams without buffering.
	subPayload := []byte(`{"jsonrpc":"2.0","id":"1","method":"tasks/sendSubscribe","params":{"id":"t1"}}`)
	subResp, err := inv.Invoke(context.Background(), requestContext(), Invocation{Operation: A2AOperationSendSubscribe, Payload: subPayload})
	if err != nil {
		t.Fatalf("send-subscribe invoke failed: %v", err)
	}
	<-arrived
	if gotAccept != "text/event-stream" {
		closeRelease()
		subResp.Body.Close()
		t.Fatalf("send-subscribe Accept = %q, want text/event-stream", gotAccept)
	}
	firstFrame := "data: {\"jsonrpc\":\"2.0\",\"id\":\"1\",\"result\":{\"id\":\"t1\",\"status\":{\"state\":\"working\"}}}\n\n"
	buf := make([]byte, len(firstFrame)-1)
	if _, err := io.ReadFull(subResp.Body, buf); err != nil || string(buf) != firstFrame[:len(firstFrame)-1] {
		closeRelease()
		subResp.Body.Close()
		t.Fatalf("send-subscribe stream buffered/altered: %q %v", buf, err)
	}
	if len(lease.observations) != 4 {
		closeRelease()
		subResp.Body.Close()
		t.Fatalf("partial send-subscribe stream settled prematurely: %+v", lease.observations)
	}
	closeRelease()
	tail, err := io.ReadAll(subResp.Body)
	subResp.Body.Close()
	wantSecond := "data: {\"jsonrpc\":\"2.0\",\"id\":\"1\",\"result\":{\"id\":\"t1\",\"status\":{\"state\":\"completed\"},\"final\":true}}\n\n"
	if err != nil || string(buf)+string(tail) != firstFrame+wantSecond {
		t.Fatalf("send-subscribe body = %q, %v", string(buf)+string(tail), err)
	}
	if len(lease.results) != 5 || !lease.results[4].ResponseComplete || !lease.results[4].Terminal {
		t.Fatalf("expected clean EOF lease completion for send-subscribe, got %+v", lease.results)
	}

	wantStreaming := []bool{false, false, false, false, true}
	if len(seenStreaming) != len(wantStreaming) {
		t.Fatalf("seenStreaming = %v, want %v", seenStreaming, wantStreaming)
	}
	for i := range wantStreaming {
		if seenStreaming[i] != wantStreaming[i] {
			t.Fatalf("seenStreaming[%d] = %v, want %v", i, seenStreaming[i], wantStreaming[i])
		}
	}

	// 4. Operation smuggling & invalid JSON-RPC payloads are rejected BEFORE credentials or network I/O.
	hitsBefore := hits.Load()
	noCredInv, err := NewInvoker(c, AuthorizeFunc(allow), server.Client(), BearerCredentials{Token: func(context.Context) (string, error) {
		t.Fatal("credential fetched for invalid A2A invocation")
		return "", nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	badInvocations := []Invocation{
		{Operation: A2AOperationGet, Payload: []byte(`{"jsonrpc":"2.0","id":"1","method":"tasks/cancel","params":{"id":"t1"}}`)},
		{Operation: A2AOperationSend, Payload: []byte(`[{"jsonrpc":"2.0","id":"1","method":"tasks/send","params":{"id":"t1"}}]`)},
		{Operation: A2AOperationSend, Payload: []byte(`{"jsonrpc":"2.0","id":"1","\u006dethod":"tasks/send","params":{"id":"t1"}}`)},
		{Operation: A2AOperationSend, Payload: []byte(`{"jsonrpc":"2.0","id":"1","method":"tasks/send","params":{"id":"../evil"}}`)},
		{Operation: A2AOperationCard, Payload: []byte(`{"unexpected":true}`)},
		{Operation: "unknown-op", Payload: []byte(`{"jsonrpc":"2.0","id":"1","method":"tasks/send","params":{"id":"t1"}}`)},
	}
	for i, bad := range badInvocations {
		if _, err := noCredInv.Invoke(context.Background(), requestContext(), bad); err == nil {
			t.Errorf("case %d (%+v): expected rejection, got nil", i, bad)
		}
	}
	if hits.Load() != hitsBefore {
		t.Fatalf("invalid invocations hit upstream server: %d -> %d", hitsBefore, hits.Load())
	}

	// 5. Loopback HTTP server works ONLY with AllowLoopbackHTTP(true).
	loopServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"name":"local","url":"http://127.0.0.1/a2a","version":"1.0.0","capabilities":{"streaming":false},"skills":[]}`)
	}))
	defer loopServer.Close()
	loopConn := baseConnection(ProviderA2A, loopServer.URL)
	if _, err := NewInvoker(loopConn, AuthorizeFunc(allow), http.DefaultClient, creds); err == nil {
		t.Fatal("loopback HTTP A2A accepted without AllowLoopbackHTTP(true)")
	}
	loopInv, err := NewInvoker(loopConn, AuthorizeFunc(allow), http.DefaultClient, creds, AllowLoopbackHTTP(true))
	if err != nil {
		t.Fatalf("loopback HTTP A2A rejected with AllowLoopbackHTTP(true): %v", err)
	}
	loopResp, err := loopInv.Invoke(context.Background(), requestContext(), Invocation{Operation: A2AOperationCard})
	if err != nil {
		t.Fatalf("loopback card invoke failed: %v", err)
	}
	loopResp.Body.Close()

	// 6. Authorization failure prevents credential fetch and network dispatch.
	deniedCalls := 0
	deniedInv, err := NewInvoker(c, AuthorizeFunc(func(context.Context, Action) error { return errors.New("denied") }), server.Client(), BearerCredentials{Token: func(context.Context) (string, error) {
		deniedCalls++
		return "tok", nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := deniedInv.Invoke(context.Background(), requestContext(), Invocation{Operation: A2AOperationCard}); err == nil || deniedCalls != 0 || hits.Load() != hitsBefore {
		t.Fatalf("authorization bypass on A2A: err=%v credCalls=%d hits=%d", err, deniedCalls, hits.Load())
	}
}

func TestA2AMessageMethodsNeedTheOption(t *testing.T) {
	var gotBody []byte
	var hits atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":"1","result":{"kind":"message","role":"agent","messageId":"m2","parts":[]}}`)
	}))
	defer server.Close()

	c := baseConnection(ProviderA2A, server.URL)
	c.ResourceID = "research-agent"
	var actions []Action
	authorizer := AuthorizeFunc(func(_ context.Context, a Action) error {
		actions = append(actions, a)
		return nil
	})
	creds := BearerCredentials{Token: func(context.Context) (string, error) { return "a2a-token", nil }}
	plain, err := NewInvoker(c, authorizer, server.Client(), creds)
	if err != nil {
		t.Fatal(err)
	}
	withMessages, err := NewInvoker(c, authorizer, server.Client(), creds, WithA2AMessageMethods())
	if err != nil {
		t.Fatal(err)
	}
	payload := func(method string) []byte {
		return []byte(`{ "jsonrpc":"2.0", "id":"1", "method":"` + method + `", "params":{"message":{"role":"user","messageId":"m1","taskId":"t-7","contextId":"c-7","parts":[{"kind":"text","text":"hi"}]}} }`)
	}
	refused := func(inv *Invoker, operation, method string) {
		t.Helper()
		_, err := inv.Invoke(context.Background(), requestContext(), Invocation{Operation: operation, Payload: payload(method)})
		var status *execution.StatusError
		if !errors.As(err, &status) || status.Status != http.StatusBadRequest || status.Code != "INVALID_INVOCATION" {
			t.Fatalf("%s under %s: err = %v, want 400 INVALID_INVOCATION", method, operation, err)
		}
		if len(actions) != 0 || hits.Load() != 0 {
			t.Fatalf("%s under %s: refused call reached authorizer (%d) or upstream (%d)", method, operation, len(actions), hits.Load())
		}
	}

	refused(plain, A2AOperationSend, "message/send")
	refused(plain, A2AOperationSendSubscribe, "message/stream")
	refused(withMessages, A2AOperationSendSubscribe, "message/send")
	refused(withMessages, A2AOperationSend, "message/stream")
	for _, operation := range []string{A2AOperationGet, A2AOperationCancel} {
		refused(withMessages, operation, "message/send")
		refused(withMessages, operation, "message/stream")
	}

	for _, tc := range []struct{ operation, method string }{
		{A2AOperationSend, "message/send"},
		{A2AOperationSendSubscribe, "message/stream"},
	} {
		actions = nil
		resp, err := withMessages.Invoke(context.Background(), requestContext(), Invocation{Operation: tc.operation, Payload: payload(tc.method)})
		if err != nil {
			t.Fatalf("%s: %v", tc.method, err)
		}
		_, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(gotBody) != string(payload(tc.method)) {
			t.Fatalf("%s: upstream body = %s", tc.method, gotBody)
		}
		if len(actions) != 2 || actions[0].TaskID != "t-7" || actions[1].TaskID != "t-7" || actions[0].Dispatch || !actions[1].Dispatch {
			t.Fatalf("%s: actions = %+v", tc.method, actions)
		}
	}
}
