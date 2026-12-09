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

func TestProtocolResourcesListReadAndScrubbing(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/iam/whoami", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"identity":{"principal_id":"user-1","actor_id":"agent-1","client_id":"oauth-client-1","provider":"https://idp.test/` + secret + `"},"tenant_id":"acme","roles":["viewer"],"scopes":["models:read"]}`))
	})
	mux.HandleFunc("/api/v1/overview/access-points", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"code":"FORBIDDEN","message":"operator role required"}`))
	})
	mux.HandleFunc("/api/v1/access-points/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"records":[{"id":"skills-ap","display_name":"Skills","endpoints":[{"kind":"mcp","url":"https://gw.example/ap/skills-ap/mcp"}]}],"next_cursor":"cur-2","scanned":1}`))
	})
	mux.HandleFunc("/api/v1/marketplace", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"entries":[{"id":"openai-prod","plane":"model","resource_kind":"model-surface","name":"OpenAI Prod","owner":{"principal_id":"ops"},"visibility":"tenant","trust_tier":"trusted"}],"total":1,"limit":50,"offset":0}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	c := aiplex.NewClient(ts.URL, aiplex.WithToken(secret))
	s := &Server{Client: c, Version: "test", Secrets: []string{secret}}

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

	listed, err := session.ListResources(context.Background(), &mcp.ListResourcesParams{})
	if err != nil {
		t.Fatalf("resources/list failed: %v", err)
	}
	uris := map[string]bool{}
	for _, r := range listed.Resources {
		uris[r.URI] = true
		if r.MIMEType != "application/json" {
			t.Errorf("resource %s mimeType = %q, want application/json", r.URI, r.MIMEType)
		}
	}
	for _, want := range []string{"aiplex://whoami", "aiplex://access-points", "aiplex://marketplace"} {
		if !uris[want] {
			t.Fatalf("resources/list missing %q: %+v", want, listed.Resources)
		}
	}

	// Read aiplex://whoami — verify tenant/actor/client present and secret scrubbed.
	whoRes, err := session.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: "aiplex://whoami"})
	if err != nil {
		t.Fatalf("read aiplex://whoami failed: %v", err)
	}
	if len(whoRes.Contents) != 1 || whoRes.Contents[0].URI != "aiplex://whoami" {
		t.Fatalf("unexpected whoami contents: %+v", whoRes.Contents)
	}
	whoText := whoRes.Contents[0].Text
	for _, want := range []string{`"principal_id": "user-1"`, `"actor_id": "agent-1"`, `"client_id": "oauth-client-1"`, `"tenant_id": "acme"`, "[redacted]"} {
		if !strings.Contains(whoText, want) {
			t.Errorf("aiplex://whoami missing %s:\n%s", want, whoText)
		}
	}
	if strings.Contains(whoText, secret) {
		t.Fatalf("aiplex://whoami leaked secret: %s", whoText)
	}

	// Read aiplex://access-points — non-operator falls back to caller-scoped page cleanly.
	apRes, err := session.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: "aiplex://access-points"})
	if err != nil {
		t.Fatalf("read aiplex://access-points failed: %v", err)
	}
	apText := apRes.Contents[0].Text
	for _, want := range []string{`"skills-ap"`, `"caller_scoped": true`, `"next_cursor": "cur-2"`} {
		if !strings.Contains(apText, want) {
			t.Errorf("aiplex://access-points missing %s:\n%s", want, apText)
		}
	}

	// Read aiplex://marketplace — unknown trust_score stays omitted, never zero.
	mktRes, err := session.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: "aiplex://marketplace"})
	if err != nil {
		t.Fatalf("read aiplex://marketplace failed: %v", err)
	}
	mktText := mktRes.Contents[0].Text
	if !strings.Contains(mktText, `"openai-prod"`) || strings.Contains(mktText, `"trust_score"`) {
		t.Errorf("aiplex://marketplace unexpected payload:\n%s", mktText)
	}

	// Unknown resource URI must fail closed.
	if _, err := session.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: "aiplex://nonexistent"}); err == nil {
		t.Fatal("reading unknown resource URI must return an error")
	}
}
