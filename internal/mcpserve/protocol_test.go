package mcpserve

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func TestProtocolRejectsMalformedAndOversizedFrames(t *testing.T) {
	for name, input := range map[string]string{
		"malformed": "not json\n",
		"oversized": `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"padding":"` + strings.Repeat("x", MaxMessageBytes) + `"}}` + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			s := stubServer(t)
			if err := s.Serve(context.Background(), strings.NewReader(input), io.Discard); err == nil {
				t.Fatal("invalid frame must terminate the session with an error")
			}
		})
	}
}

func TestServeCancellationUnblocksInput(t *testing.T) {
	in, out := io.Pipe()
	defer out.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- stubServer(t).Serve(ctx, in, io.Discard) }()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancel did not unblock the input reader")
	}
}

func TestSDKCancellationReachesUpstream(t *testing.T) {
	entered, cancelled := make(chan struct{}), make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
		close(cancelled)
	}))
	defer upstream.Close()
	s := &Server{Client: aiplex.NewClient(upstream.URL), Version: "test"}
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverSession, err := s.protocolServer(context.Background()).Connect(context.Background(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer serverSession.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "qualification", Version: "test"}, nil)
	session, err := client.Connect(context.Background(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "whoami", Arguments: map[string]any{}})
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("tool did not reach upstream")
	}
	cancel()
	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("MCP cancellation did not reach upstream")
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("cancelled call succeeded")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled client call did not return")
	}
}

func TestScrubbingPreservesExactNumbers(t *testing.T) {
	s := &Server{Secrets: []string{secret}}
	structured, text, err := s.encodeScrubbedResult(map[string]any{
		"count": int64(1152921504606846983), "secret": secret,
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(structured)
	if err != nil {
		t.Fatal(err)
	}
	for _, got := range []string{string(raw), text} {
		if !strings.Contains(got, "1152921504606846983") || strings.Contains(got, secret) {
			t.Fatalf("result lost integer precision or exposed a secret: %s", got)
		}
	}
}
