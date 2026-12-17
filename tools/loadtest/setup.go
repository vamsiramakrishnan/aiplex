package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
	"github.com/vamsiramakrishnan/aiplex/internal/testutil/upstream"
)

const (
	accessPoint = "load"
	surfaceID   = "load-models"
	model       = "load-gpt"
	connection  = "load-tools"
)

// upstreamHandler serves the OpenAI fake for model calls and the MCP fake on
// /mcp for tool calls.
func upstreamHandler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/mcp", &upstream.MCP{})
	mux.Handle("/", upstream.NewOpenAI())
	return mux
}

func serveUpstream(args []string) error {
	fs := flag.NewFlagSet("upstream", flag.ContinueOnError)
	listen := fs.String("listen", "127.0.0.1:19090", "loopback address to serve the fakes on")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	if host, _, _ := net.SplitHostPort(ln.Addr().String()); !net.ParseIP(host).IsLoopback() {
		return fmt.Errorf("refusing non-loopback address %s", ln.Addr())
	}
	srv := &http.Server{Handler: upstreamHandler(), ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	fmt.Printf("fake upstream on http://%s (OpenAI /v1/..., MCP /mcp)\n", ln.Addr())
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func apiFromEnv() (devstack.API, error) {
	api := devstack.API{URL: os.Getenv("AIPLEX_URL"), Token: os.Getenv("AIPLEX_TOKEN"), HTTP: &http.Client{Timeout: 30 * time.Second}}
	if api.URL == "" || api.Token == "" {
		return api, errors.New(`AIPLEX_URL and AIPLEX_TOKEN are required: eval "$(aiplex dev env)"`)
	}
	return api, nil
}

func seed(args []string) error {
	fs := flag.NewFlagSet("seed", flag.ContinueOnError)
	origin := fs.String("origin", "http://127.0.0.1:18474", "upstream origin the API calls (the toxiproxy listener)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	api, err := apiFromEnv()
	if err != nil {
		return err
	}
	ctx := context.Background()
	surface, _, err := devstack.SurfaceSpec(surfaceID, "mock", *origin, model)
	if err != nil {
		return err
	}
	if err := api.Upsert(ctx, "/api/v1/llm/surfaces/"+surfaceID, surface); err != nil {
		return fmt.Errorf("model surface: %w", err)
	}
	if err := api.Upsert(ctx, "/api/v1/mcp/connections/"+connection, devstack.ToolConnectionSpec(connection, *origin+"/mcp", upstream.MCPTools, nil, nil)); err != nil {
		return fmt.Errorf("tool connection: %w", err)
	}
	ap := map[string]any{
		"id": accessPoint, "display_name": "Load test", "caller_kinds": []string{"user", "agent", "client"},
		"subjects": map[string]any{},
		"models":   []map[string]any{{"name": model, "surface_ref": surfaceID, "native_model": model}},
		"tools":    []map[string]any{{"connection_ref": connection}},
	}
	if err := api.Upsert(ctx, "/api/v1/access-points/"+accessPoint, ap); err != nil {
		return fmt.Errorf("access point: %w", err)
	}
	fmt.Printf("access point %q: model %s via %s, tools %s\n", accessPoint, model, *origin, connection)
	return nil
}

// Request bodies for the two load shapes.
const (
	modelBody = `{"model":"load-gpt","messages":[{"role":"user","content":"Load test"}]}`
	toolBody  = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"load-tools__add","arguments":{"a":2,"b":40}}}`
)

func modelRequest(base, token string, body string) (*http.Request, error) {
	r, err := http.NewRequest(http.MethodPost, base+"/ap/"+accessPoint+"/v1/chat/completions", stringsReader(body))
	if err != nil {
		return nil, err
	}
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	return r, nil
}

func toolHeaders(token string) http.Header {
	return http.Header{
		"Authorization":        {"Bearer " + token},
		"Content-Type":         {"application/json"},
		"Accept":               {"application/json, text/event-stream"},
		"Mcp-Protocol-Version": {"2025-06-18"},
	}
}

type vegetaTarget struct {
	Method string      `json:"method"`
	URL    string      `json:"url"`
	Body   string      `json:"body"`
	Header http.Header `json:"header"`
}

func targets(args []string) error {
	fs := flag.NewFlagSet("targets", flag.ContinueOnError)
	dir := fs.String("dir", ".", "directory for model.json and tool.json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	api, err := apiFromEnv()
	if err != nil {
		return err
	}
	write := func(name string, t vegetaTarget) error {
		t.Body = base64.StdEncoding.EncodeToString([]byte(t.Body))
		b, err := json.Marshal(t)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(*dir, name), append(b, '\n'), 0o600)
	}
	if err := write("model.json", vegetaTarget{Method: http.MethodPost, URL: api.URL + "/ap/" + accessPoint + "/v1/chat/completions", Body: modelBody,
		Header: http.Header{"Authorization": {"Bearer " + api.Token}, "Content-Type": {"application/json"}}}); err != nil {
		return err
	}
	return write("tool.json", vegetaTarget{Method: http.MethodPost, URL: api.URL + "/ap/" + accessPoint + "/mcp", Body: toolBody, Header: toolHeaders(api.Token)})
}
