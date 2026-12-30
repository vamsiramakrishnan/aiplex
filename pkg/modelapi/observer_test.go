package modelapi

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

type observation struct {
	media string
	body  []byte
	whole bool
}

// observingHooks observes every answer and overwrites the bytes that it is given.
type observingHooks struct {
	inspect   bool
	seen      []observation
	inspected int
}

func (h *observingHooks) Request(_ context.Context, _ HookExchange, body []byte) ([]byte, bool, error) {
	return body, h.inspect, nil
}

func (h *observingHooks) Response(_ context.Context, _ HookExchange, _ string, body []byte) ([]byte, error) {
	h.inspected++
	return body, nil
}

func (h *observingHooks) WantsResponse(context.Context, HookExchange) bool { return true }

func (h *observingHooks) ObserveResponse(_ context.Context, _ HookExchange, media string, body []byte, whole bool) {
	seen := observation{media: media, whole: whole}
	if body != nil {
		seen.body = append([]byte{}, body...)
	}
	h.seen = append(h.seen, seen)
	for i := range body {
		body[i] = 'x'
	}
}

const (
	observedPath   = "/v1/chat/completions"
	observedUnary  = `{"model":"m","messages":[]}`
	observedAnswer = `{"id":"c","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`
)

// observed serves one request against an upstream that answers with the given
// status, type and body.
func observed(t *testing.T, wire string, status int, media, answer string, leased bool, hooks ContentHooks) *httptest.ResponseRecorder {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", media)
		w.Header().Set("Date", "Mon, 02 Jan 2006 15:04:05 GMT")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(upstream.Close)
	chosen := wireNamed(t, wire)
	var lease *modelLease
	if leased {
		lease = &modelLease{}
	}
	g, _ := failureGateway(t, chosen.surface(upstream.URL), lease, func(o *Options) { o.Hooks = hooks })
	return providerServe(g, "POST", chosen.path, observedUnary, nil)
}

func TestResponseObserverCannotChangeBody(t *testing.T) {
	for name, leased := range map[string]bool{"leased": true, "unleased": false} {
		t.Run(name, func(t *testing.T) {
			plain := observed(t, "OpenAI Chat", 200, "application/json", observedAnswer, leased, nil)
			hooks := &observingHooks{}
			got := observed(t, "OpenAI Chat", 200, "application/json", observedAnswer, leased, hooks)
			if got.Body.String() != observedAnswer || got.Code != plain.Code || !reflect.DeepEqual(got.Header(), plain.Header()) {
				t.Errorf("got %d %v %q, without the observer %d %v", got.Code, got.Header(), got.Body, plain.Code, plain.Header())
			}
			want := []observation{{media: "application/json", body: []byte(observedAnswer), whole: true}}
			if !reflect.DeepEqual(hooks.seen, want) {
				t.Errorf("observed %+v", hooks.seen)
			}
		})
	}
}

func TestResponseObserverSeesRelayAsNotWhole(t *testing.T) {
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", sseMedia)
		_, _ = io.WriteString(w, incrementalFirst)
		w.(http.Flusher).Flush()
		select {
		case <-release:
			_, _ = io.WriteString(w, strings.TrimPrefix(incrementalStream, incrementalFirst))
		case <-time.After(5 * time.Second):
		}
	}))
	defer upstream.Close()
	hooks, wire := &observingHooks{}, wireNamed(t, "OpenAI Chat")
	g, _ := failureGateway(t, wire.surface(upstream.URL), nil, func(o *Options) { o.Hooks = hooks })
	front := httptest.NewServer(g)
	defer front.Close()

	response, err := http.Post(front.URL+wire.path, "application/json", strings.NewReader(wire.body))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	reader := bufio.NewReader(response.Body)
	first := make([]byte, len(incrementalFirst))
	if _, err := io.ReadFull(reader, first); err != nil { // the upstream is still open
		t.Fatal(err)
	}
	close(release)
	rest, err := io.ReadAll(reader)
	if err != nil || string(first)+string(rest) != incrementalStream {
		t.Fatalf("got %q, %v", string(first)+string(rest), err)
	}
	if want := []observation{{media: sseMedia}}; !reflect.DeepEqual(hooks.seen, want) {
		t.Errorf("observed %+v", hooks.seen)
	}
}

func TestResponseObserverSeesRawBodyAsNotWhole(t *testing.T) {
	hooks := &observingHooks{}
	got := observed(t, "OpenAI Chat", 200, "text/plain", "words", false, hooks)
	if got.Code != 200 || got.Body.String() != "words" {
		t.Fatalf("got %d %q", got.Code, got.Body)
	}
	if want := []observation{{media: "text/plain"}}; !reflect.DeepEqual(hooks.seen, want) {
		t.Errorf("observed %+v", hooks.seen)
	}
}

func TestResponseObserverNotCalledWhenInspecting(t *testing.T) {
	hooks := &observingHooks{inspect: true}
	got := observed(t, "OpenAI Chat", 200, "application/json", observedAnswer, true, hooks)
	if got.Code != 200 || hooks.inspected != 1 || len(hooks.seen) != 0 {
		t.Errorf("got %d, inspected %d times, observed %+v", got.Code, hooks.inspected, hooks.seen)
	}
}

func TestResponseObserverNotCalledOnProviderError(t *testing.T) {
	hooks := &observingHooks{}
	got := observed(t, "OpenAI Chat", 500, "application/json", `{"error":{"message":"boom"}}`, true, hooks)
	if got.Code != 500 || len(hooks.seen) != 0 {
		t.Errorf("got %d, observed %+v", got.Code, hooks.seen)
	}
}
