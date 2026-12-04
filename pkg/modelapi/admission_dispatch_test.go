package modelapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

func revokedDispatch(revoked *atomic.Bool) func(context.Context) error {
	return func(context.Context) error {
		if revoked.Load() {
			return &execution.StatusError{Status: http.StatusConflict, Code: "ACCESS_POINT_CHANGED", Message: "access point changed after admission"}
		}
		return nil
	}
}

func TestHostAdmissionRecheckedAfterCredentialsAcrossHTTPTransports(t *testing.T) {
	cases := []struct {
		name, path, body string
		surface          func(string) Surface
	}{
		{"google unary", controlledPath, controlledBody, func(origin string) Surface { return surface(t, origin, "models.generateContent") }},
		{"google stream", controlledStreamPath, controlledBody, func(origin string) Surface { return surface(t, origin, "models.streamGenerateContent") }},
		{"provider unary", callOpenAIChat.path, callOpenAIChat.body, callOpenAIChat.surface},
		{"provider stream", callOpenAIChatS.path, callOpenAIChatS.body, callOpenAIChatS.surface},
		{"extended media", "/v1/audio/speech", `{"model":"fixture-tts","input":"hi","voice":"alloy"}`, providerSurfaceFor(Provider{ID: ProviderOpenAI}, ProtocolOpenAIAudio, []string{"fixture-tts"}, "openai.v1.audio-speech")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, controlled := range []bool{false, true} {
				var calls, credentials atomic.Int32
				var revoked atomic.Bool
				server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
				defer server.Close()
				s := tc.surface(server.URL)
				opts := options(t, server.URL, newOwnership())
				opts.BeforeDispatch = revokedDispatch(&revoked)
				obtain := func() {
					credentials.Add(1)
					revoked.Store(true)
				}
				if s.Provider == nil {
					opts.TokenSource = TokenSourceFunc(func(context.Context) (string, error) { obtain(); return "operator-token", nil })
				} else {
					opts.Credential = CredentialFunc(func(context.Context, *http.Request) error { obtain(); return nil })
				}
				lease := &modelLease{}
				if controlled {
					opts.Execution = ExecutionPreparerFunc(func(context.Context, ExecutionRequest) (execution.Lease, error) { return lease, nil })
				}
				g, err := NewGateway(s, opts)
				if err != nil {
					t.Fatal(err)
				}
				w := serve(t, g, http.MethodPost, tc.path, tc.body, "")
				if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "ACCESS_POINT_CHANGED") || credentials.Load() != 1 || calls.Load() != 0 {
					t.Fatalf("controlled=%t: status=%d credentials=%d dispatches=%d body=%s", controlled, w.Code, credentials.Load(), calls.Load(), w.Body.String())
				}
				if controlled && (lease.aborts != 1 || len(lease.calls) != 1 || lease.calls[0] != "abort") {
					t.Fatalf("unconsumed admission was not aborted: %+v", lease.calls)
				}
			}
		})
	}
}

type changingAdmissionCache struct{ revoked *atomic.Bool }

func (c changingAdmissionCache) Lookup(context.Context, HookExchange, []byte) (*CachedResponse, CacheStore) {
	c.revoked.Store(true)
	return &CachedResponse{Status: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: []byte(`{"private":"cached result"}`)}, nil
}

func TestHostAdmissionRecheckedBeforeCachedDeliveryWithoutQuota(t *testing.T) {
	var revoked atomic.Bool
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer server.Close()
	opts := options(t, server.URL, newOwnership())
	opts.BeforeDispatch = revokedDispatch(&revoked)
	opts.Cache = changingAdmissionCache{revoked: &revoked}
	opts.TokenSource = TokenSourceFunc(func(context.Context) (string, error) {
		t.Error("cache lookup acquired a credential")
		return "token", nil
	})
	g, err := NewGateway(surface(t, server.URL, "models.generateContent"), opts)
	if err != nil {
		t.Fatal(err)
	}
	w := serve(t, g, http.MethodPost, controlledPath, controlledBody, "")
	if w.Code != http.StatusConflict || strings.Contains(w.Body.String(), "cached result") || calls.Load() != 0 {
		t.Fatalf("revoked cache delivery: %d %s calls=%d", w.Code, w.Body.String(), calls.Load())
	}
}

func TestHostAdmissionRecheckedAfterWebSocketCredentialsWithoutQuota(t *testing.T) {
	for _, call := range []*fixtureCall{callRealtime, callLive} {
		t.Run(call.ws, func(t *testing.T) {
			var revoked atomic.Bool
			var credentials atomic.Int32
			const origin = "https://provider.example"
			s := call.surface(origin)
			opts := options(t, origin, newOwnership())
			dialer := &captureLiveDialer{}
			opts.LiveDialer = dialer
			opts.BeforeDispatch = revokedDispatch(&revoked)
			obtain := func() { credentials.Add(1); revoked.Store(true) }
			if s.Provider == nil {
				opts.TokenSource = TokenSourceFunc(func(context.Context) (string, error) { obtain(); return "operator-token", nil })
			} else {
				opts.Credential = CredentialFunc(func(context.Context, *http.Request) error { obtain(); return nil })
			}
			g, err := NewGateway(s, opts)
			if err != nil {
				t.Fatal(err)
			}
			conn, _, err := dialGateway(t, g, call.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if call.ws == "live" {
				if err = conn.WriteMessage(websocket.TextMessage, []byte(call.body)); err != nil {
					t.Fatal(err)
				}
			}
			err = drain(conn)
			if !websocket.IsCloseError(err, websocket.ClosePolicyViolation) || !strings.Contains(err.Error(), "ACCESS_POINT_CHANGED") || credentials.Load() != 1 {
				t.Fatalf("session not refused after credential acquisition: credentials=%d err=%v", credentials.Load(), err)
			}
			dialer.mu.Lock()
			defer dialer.mu.Unlock()
			if dialer.dialURL != "" {
				t.Fatal("revoked admission reached the upstream WebSocket dial")
			}
		})
	}
}
