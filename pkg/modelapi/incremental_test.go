package modelapi

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

const (
	incrementalFirst  = `data: {"id":"c","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"content":"first"}}]}` + "\n\n"
	incrementalSecond = `data: {"id":"c","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"content":"second"}}]}` + "\n\n"
	incrementalThird  = `data: {"id":"c","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"content":"third"}}]}` + "\n\n"
	incrementalEnd    = `data: {"id":"c","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n" +
		`data: {"id":"c","object":"chat.completion.chunk","model":"m","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":3,"total_tokens":6}}` + "\n\n" +
		"data: [DONE]\n\n"
	incrementalStream = incrementalFirst + incrementalSecond + incrementalThird + incrementalEnd
)

// lastEventInspector holds the newest write back. It refuses on the push with
// the number denyPush, or at Close.
type lastEventInspector struct {
	held                  []byte
	denyPush              int
	denyClose             bool
	pushes, closes, abort int
}

var errIncrementalDeny = &HookRefusal{Status: http.StatusForbidden, Code: "CONTENT_POLICY_DENIED", Message: "denied by policy"}

func (i *lastEventInspector) Push(_ context.Context, p []byte) ([]byte, error) {
	i.pushes++
	if i.pushes == i.denyPush {
		return nil, errIncrementalDeny
	}
	out := i.held
	i.held = bytes.Clone(p)
	return out, nil
}

func (i *lastEventInspector) Close(context.Context) ([]byte, error) {
	i.closes++
	if i.denyClose {
		return nil, errIncrementalDeny
	}
	return i.held, nil
}

func (i *lastEventInspector) Abort(context.Context) { i.abort++ }

type incrementalHooks struct {
	wholeResponseHooks
	inspector *lastEventInspector // nil keeps the buffered path
	whole     *string
}

func (h incrementalHooks) StreamInspector(context.Context, HookExchange, string) StreamInspector {
	if h.inspector == nil {
		return nil
	}
	return h.inspector
}

func (h incrementalHooks) Response(_ context.Context, _ HookExchange, _ string, body []byte) ([]byte, error) {
	*h.whole += string(body)
	return body, nil
}

type incrementalRun struct {
	w      *httptest.ResponseRecorder
	lease  *modelLease
	aborts int
	whole  string
}

// runIncremental serves one chat stream. Without hooked there are no hooks at all.
func runIncremental(t *testing.T, sent string, inspector *lastEventInspector, hooked bool) *incrementalRun {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", sseMedia)
		_, _ = io.WriteString(w, sent)
	}))
	t.Cleanup(upstream.Close)
	wire := wireNamed(t, "OpenAI Chat")
	run := &incrementalRun{lease: &modelLease{}}
	g, _ := failureGateway(t, wire.surface(upstream.URL), run.lease, func(o *Options) {
		o.AbortResponse = func() { run.aborts++ }
		if hooked {
			o.Hooks = incrementalHooks{inspector: inspector, whole: &run.whole}
		}
	})
	run.w = providerServe(g, "POST", wire.path, wire.body, nil)
	return run
}

// wantSettledAs compares the lease with that of the same stream without hooks.
func wantSettledAs(t *testing.T, got *incrementalRun, sent string) {
	t.Helper()
	plain := runIncremental(t, sent, nil, false)
	if !reflect.DeepEqual(got.lease.results, plain.lease.results) || !reflect.DeepEqual(got.lease.observations, plain.lease.observations) {
		t.Errorf("settled as %+v %+v, without hooks %+v %+v", got.lease.results, got.lease.observations, plain.lease.results, plain.lease.observations)
	}
}

func TestIncrementalRelayPassesStream(t *testing.T) {
	inspector := &lastEventInspector{}
	run := runIncremental(t, incrementalStream, inspector, true)
	if run.w.Code != 200 || run.w.Body.String() != incrementalStream || run.w.Header().Get("Content-Type") != sseMedia {
		t.Fatalf("got %d %v %q", run.w.Code, run.w.Header(), run.w.Body)
	}
	if inspector.closes != 1 || inspector.abort != 0 || run.aborts != 0 || run.whole != "" {
		t.Errorf("inspector %+v, %d aborts, buffered %q", inspector, run.aborts, run.whole)
	}
	wantSettledAs(t, run, incrementalStream)
}

func TestIncrementalRelayDenyBeforeFirstByte(t *testing.T) {
	inspector := &lastEventInspector{denyPush: 1}
	run := runIncremental(t, incrementalStream, inspector, true)
	wantRefusal(t, run.w, 403, "CONTENT_POLICY_DENIED", "")
	if strings.Contains(run.w.Body.String(), "data:") || run.w.Header().Get("Content-Type") != "application/json" {
		t.Errorf("got %v %q", run.w.Header(), run.w.Body)
	}
	if inspector.pushes != 1 || inspector.closes != 0 || inspector.abort != 0 || run.aborts != 0 {
		t.Errorf("inspector %+v, %d aborts", inspector, run.aborts)
	}
	wantSettledAs(t, run, incrementalStream)
}

// wantCut checks a stream that was refused after some of it had been delivered.
func wantCut(t *testing.T, run *incrementalRun, released string) {
	t.Helper()
	event := string(StreamErrorEvent(StreamOpenAI, 403, "CONTENT_POLICY_DENIED", "denied by policy"))
	if run.w.Code != 200 || run.w.Body.String() != released+event {
		t.Errorf("got %d %q, want %q and the error event", run.w.Code, run.w.Body, released)
	}
	if run.aborts != 1 {
		t.Errorf("%d aborts", run.aborts)
	}
	wantSettledAs(t, run, incrementalStream)
}

func TestIncrementalRelayDenyMidStream(t *testing.T) {
	inspector := &lastEventInspector{denyPush: 3}
	run := runIncremental(t, incrementalStream, inspector, true)
	wantCut(t, run, incrementalFirst)
	if inspector.pushes != 3 || inspector.closes != 0 || inspector.abort != 0 {
		t.Errorf("inspector %+v", inspector)
	}
}

func TestIncrementalRelayDenyAtClose(t *testing.T) {
	inspector := &lastEventInspector{denyClose: true}
	run := runIncremental(t, incrementalStream, inspector, true)
	// The end of the answer, one write under a lease, is what is still held.
	wantCut(t, run, incrementalFirst+incrementalSecond+incrementalThird)
	if inspector.closes != 1 || inspector.abort != 0 {
		t.Errorf("inspector %+v", inspector)
	}
}

func TestIncrementalRelayBrokenUpstream(t *testing.T) {
	inspector := &lastEventInspector{}
	run := runIncremental(t, incrementalFirst+incrementalSecond, inspector, true)
	body := run.w.Body.String()
	if run.w.Code != 200 || !strings.HasPrefix(body, incrementalFirst) || strings.Contains(body, "second") || !strings.Contains(body, `"upstream_response_incomplete"`) {
		t.Errorf("got %d %q", run.w.Code, body)
	}
	if inspector.closes != 0 || inspector.abort != 1 || run.aborts != 1 {
		t.Errorf("inspector %+v, %d aborts", inspector, run.aborts)
	}
}

func TestIncrementalRelayCallerLeaves(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", sseMedia)
		_, _ = io.WriteString(w, incrementalStream)
	}))
	defer upstream.Close()
	wire, inspector, lease := wireNamed(t, "OpenAI Chat"), &lastEventInspector{}, &modelLease{}
	g, _ := failureGateway(t, wire.surface(upstream.URL), lease, func(o *Options) {
		o.Hooks = incrementalHooks{inspector: inspector}
		o.AbortResponse = func() {}
	})
	r := httptest.NewRequest("POST", wire.path, strings.NewReader(wire.body))
	r.Header.Set("Content-Type", "application/json")
	g.ServeHTTP(leavingWriter{ResponseRecorder: httptest.NewRecorder()}, r)
	if inspector.closes != 0 || inspector.abort != 1 || len(lease.results) != 1 {
		t.Errorf("inspector %+v, settled as %+v", inspector, lease.results)
	}
}

func TestIncrementalRelayFallsBackToBuffer(t *testing.T) {
	run := runIncremental(t, incrementalStream, nil, true)
	if run.w.Code != 200 || run.w.Body.String() != incrementalStream || run.whole != incrementalStream {
		t.Errorf("got %d %q, hooks read %q", run.w.Code, run.w.Body, run.whole)
	}
}
