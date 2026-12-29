package modelapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"weak"

	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
)

// callersBody notes when the gateway closes it.
type callersBody struct {
	io.Reader
	closed bool
}

func (b *callersBody) Close() error {
	b.closed = true
	return nil
}

// net/http refers to a request until its answer has ended, and a model can take minutes for
// that. A connection that breaks before the provider has answered needs the body again, and
// nothing does afterwards.
func TestAnsweredCallLetsGoOfItsBody(t *testing.T) {
	const origin, sse = "https://provider.example", "text/event-stream"
	speech := &fixtureCall{surface: providerSurfaceFor(Provider{ID: ProviderOpenAI}, ProtocolOpenAIAudio, []string{"fixture-tts"}, "openai.v1.audio-speech"),
		path: "/v1/audio/speech", body: `{"model":"fixture-tts","input":"hi","voice":"alloy"}`, media: "audio/mpeg"}
	for name, tc := range map[string]struct {
		call        *fixtureCall
		media       string
		first, rest string // of the answer
	}{
		"google":   {callVertexStream, sse, "data: " + controlledResponse + "\n\n", "data: " + controlledResponse + "\n\n"},
		"provider": {callOpenAIChatS, sse, `data: {"choices":[{"delta":{"content":"hello"}}]}` + "\n\n", `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"},
		"media":    {speech, speech.media, "some sound, ", "and more"},
	} {
		t.Run(name, func(t *testing.T) {
			callers := &callersBody{Reader: strings.NewReader(tc.call.body)}
			var body weak.Pointer[byte]
			var request *http.Request
			streaming := readerFunc(func([]byte) (int, error) {
				if runtime.GC(); body.Value() != nil || !callers.closed {
					t.Errorf("while the answer is streamed, the body is held: %t, and the caller's is closed: %t", body.Value() != nil, callers.closed)
				}
				return 0, io.EOF
			})
			opts := options(t, origin, newOwnership())
			opts.Credential = CredentialFunc(func(context.Context, *http.Request) error { return nil })
			opts.Authorize = func(_ context.Context, _ contracts.RequestContext, _ Surface, _ Operation, m Metadata) error {
				body = weak.Make(&m.RequestBody[0])
				return nil
			}
			opts.HTTPClient = &http.Client{Transport: modelRoundTrip(func(r *http.Request) (*http.Response, error) {
				request = r
				sent, _ := io.ReadAll(r.Body)
				again, err := r.GetBody()
				if err != nil {
					return nil, err
				}
				if resent, _ := io.ReadAll(again); string(sent) != tc.call.body || string(resent) != tc.call.body || callers.closed {
					t.Errorf("sent %q, and %q on another connection; the caller's body is closed: %t", sent, resent, callers.closed)
				}
				answer := io.MultiReader(strings.NewReader(tc.first), streaming, strings.NewReader(tc.rest))
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {tc.media}}, Body: io.NopCloser(answer)}, nil
			})}
			surface := tc.call.surface(origin)
			if surface.Provider == nil {
				surface.BillingLabels = new(bool) // off: with them a copy of the body is sent
			}
			g, err := NewGateway(surface, opts)
			if err != nil {
				t.Fatal(err)
			}
			w, r := httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, tc.call.path, callers)
			r.Header.Set("Content-Type", "application/json")
			if g.ServeHTTP(w, r); w.Code != http.StatusOK || w.Body.String() != tc.first+tc.rest {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			runtime.KeepAlive(request)
		})
	}
}
