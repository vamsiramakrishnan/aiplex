package mcpserve

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/testutil/upstream"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func TestServeRejectsPipelinedOversizedMessage(t *testing.T) {
	first := `{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n"
	oversized := `{"jsonrpc":"2.0","id":2,"method":"ping","params":{"padding":"` + strings.Repeat("x", MaxMessageBytes) + `"}}` + "\n"
	if err := stubServer(t).Serve(context.Background(), strings.NewReader(first+oversized), io.Discard); err == nil {
		t.Fatal("a preceding frame let an oversized message bypass the inbound limit")
	}
}

func TestServeShutdownCancelsActiveUpstream(t *testing.T) {
	for _, ending := range []string{"server cancellation", "input EOF"} {
		t.Run(ending, func(t *testing.T) {
			entered, cancelled := make(chan struct{}), make(chan struct{})
			// The fake holds the request in its Hook until the client goes
			// away, then answers nothing.
			api := &upstream.Fake{Hook: func(r *http.Request) {
				close(entered)
				<-r.Context().Done()
				close(cancelled)
			}}
			server := upstream.Start(t, api)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			in, send := io.Pipe()
			defer send.Close()
			done := make(chan error, 1)
			s := &Server{Client: aiplex.NewClient(server.URL), Version: "test"}
			go func() { done <- s.Serve(ctx, in, io.Discard) }()
			request := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"whoami","arguments":{},"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}` + "\n"
			if _, err := io.WriteString(send, request); err != nil {
				t.Fatal(err)
			}
			select {
			case <-entered:
			case <-time.After(time.Second):
				t.Fatal("tool did not reach upstream")
			}
			if ending == "server cancellation" {
				cancel()
			} else {
				_ = send.Close()
			}
			select {
			case <-cancelled:
			case <-time.After(time.Second):
				t.Error("server shutdown did not cancel the active API request")
				// Unblock the regression's old behavior without waiting for the
				// HTTP client timeout or leaking the fixture's goroutines.
				_ = send.Close()
			}
			select {
			case err := <-done:
				if ending == "server cancellation" && !errors.Is(err, context.Canceled) {
					t.Fatalf("cancellation returned %v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("server did not stop after its active request ended")
			}
		})
	}
}
