package mcpserve

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/vamsiramakrishnan/aiplex/pkg/mcpcode"
)

func codeClient(t *testing.T, discover func(context.Context) (mcpcode.Catalog, error), run func(context.Context, mcpcode.Program) (mcpcode.Result, error)) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	in, send := io.Pipe()
	receive, out := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- ServeCode(ctx, in, out, "test", discover, run)
		out.Close()
	}()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.IOTransport{Reader: receive, Writer: send}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		session.Close()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("code server did not stop")
		}
	})
	return session
}

func codeCall(t *testing.T, session *mcp.ClientSession, name string, args map[string]any, wantError bool) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	r, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	text := r.Content[0].(*mcp.TextContent).Text
	if r.IsError != wantError || (r.StructuredContent == nil) != wantError {
		t.Fatalf("unexpected %s result: %s", name, text)
	}
	return text
}

func TestCodeProtocol(t *testing.T) {
	pin := strings.Repeat("a", 64)
	const source = `cel.bind(r, call("b__echo", {"id": input.id}), r.content[0].text)`
	schema := json.RawMessage(`{"type":"object"}`)
	var lists atomic.Int32
	session := codeClient(t, func(context.Context) (mcpcode.Catalog, error) {
		n := lists.Add(1)
		c := mcpcode.Catalog{Catalog: pin, AccessPoint: "team", Tools: []mcpcode.Tool{
			{Name: "a__hello", Description: "Greet visitors", InputSchema: schema, OutputSchema: schema},
			{Name: "b__greet", InputSchema: schema},
			{Name: "b__echo", InputSchema: schema},
		}}
		if n > 2 {
			c.Catalog = strings.Repeat("b", 64)
		}
		return c, nil
	}, func(ctx context.Context, p mcpcode.Program) (mcpcode.Result, error) {
		if p.Catalog != pin || p.Source != source {
			return mcpcode.Result{}, errors.New("wrong program")
		}
		v, err := mcpcode.Execute(ctx, p.Source, p.Input, []string{"b__echo"}, 1, func(_ context.Context, _ string, args map[string]any) (any, error) {
			id, err := json.Marshal(args["id"])
			return map[string]any{"content": []any{map[string]any{"text": string(id)}}}, err
		})
		return mcpcode.Result{Value: v, Catalog: p.Catalog, Calls: 1}, err
	})
	list, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Tools) != 2 || list.Tools[0].Name != "execute" || list.Tools[1].Name != "search" || lists.Load() != 0 {
		t.Fatalf("tools/list must expose only code tools, with no discovery: %v", list.Tools)
	}
	for _, tool := range list.Tools {
		if !tool.Annotations.ReadOnlyHint || *tool.Annotations.DestructiveHint {
			t.Fatalf("expected read annotation on %s", tool.Name)
		}
	}
	args := map[string]any{"query": "GREET", "limit": 1}
	var page codePage
	first := codeCall(t, session, "search", args, false)
	if err := json.Unmarshal([]byte(first), &page); err != nil || page.AccessPoint != "team" || page.Catalog != pin || page.Total != 2 || page.NextOffset != 1 || len(page.Tools) != 1 || string(page.Tools[0].OutputSchema) != string(schema) {
		t.Fatalf("first page: %s", first)
	}
	args["catalog"], args["offset"] = page.Catalog, page.NextOffset
	second := codeCall(t, session, "search", args, false)
	if !strings.Contains(second, "b__greet") || strings.Contains(second, "next_offset") {
		t.Fatal(second)
	}
	result := codeCall(t, session, "execute", map[string]any{"source": source, "catalog": pin, "input": map[string]any{"id": int64(9007199254740993)}}, false)
	if !strings.Contains(result, `"value":"9007199254740993"`) || !strings.Contains(result, `"calls":1`) || !strings.Contains(result, pin) {
		t.Fatal(result)
	}
	if !strings.Contains(codeCall(t, session, "search", args, true), "catalog changed") {
		t.Fatal("did not detect drift")
	}
}

func TestCodeRejectsBadArgumentsBeforeUpstream(t *testing.T) {
	pin := strings.Repeat("a", 64)
	var requests atomic.Int32
	session := codeClient(t, func(context.Context) (mcpcode.Catalog, error) {
		requests.Add(1)
		return mcpcode.Catalog{}, errors.New("discovery unavailable")
	}, func(context.Context, mcpcode.Program) (mcpcode.Result, error) {
		requests.Add(1)
		return mcpcode.Result{}, errors.New("quota exhausted")
	})
	for _, args := range []map[string]any{{}, {"query": false}, {"query": "", "limit": 0}, {"query": "", "offset": -1}, {"query": "", "limit": 21}, {"query": "ok", "token": secret}} {
		if strings.Contains(codeCall(t, session, "search", args, true), secret) {
			t.Fatal("echoed parameter")
		}
	}
	for _, args := range []map[string]any{{"source": "1"}, {"source": "1", "catalog": "bogus"}, {"catalog": pin}, {"source": "1", "catalog": pin, "url": secret}} {
		if strings.Contains(codeCall(t, session, "execute", args, true), secret) {
			t.Fatal("echoed parameter")
		}
	}
	if requests.Load() != 0 {
		t.Fatal("bad requests reached upstream")
	}
	if s := codeCall(t, session, "execute", map[string]any{"source": "1", "catalog": pin}, true); s != "quota exhausted" {
		t.Fatal(s)
	}
	if s := codeCall(t, session, "search", map[string]any{"query": ""}, true); s != "discovery unavailable" {
		t.Fatal(s)
	}
}

// The code of a refusal and the beginning of the operator's text must arrive, however
// long the text is.
func TestCodeShortensALongRefusal(t *testing.T) {
	refusal := "QUOTA_BUDGET_EXHAUSTED: " + strings.Repeat("\U0001F600", 512) // four bytes each
	session := codeClient(t, func(context.Context) (mcpcode.Catalog, error) { return mcpcode.Catalog{}, errors.New(refusal) }, nil)
	got := codeCall(t, session, "search", map[string]any{"query": ""}, true)
	if !strings.HasPrefix(refusal, got) || len(got) < 2040 || len(got) > 2048 {
		t.Fatalf("%d bytes: %.60q", len(got), got)
	}
}

func TestCodeSearchPageUsesWholeSchemas(t *testing.T) {
	large := mcpcode.Tool{Name: "big__read", Description: strings.Repeat("x", maxSearchBytes/2), InputSchema: json.RawMessage(`{"type":"object"}`)}
	c := mcpcode.Catalog{Tools: []mcpcode.Tool{large, large, {Name: "small__read"}}}
	page, err := searchPage(c, "", 0, 10)
	if err != nil || page.NextOffset != 1 || page.Total != 3 || len(page.Tools) != 1 {
		t.Fatalf("unexpected page length %d, next %d, total %d: %v", len(page.Tools), page.NextOffset, page.Total, err)
	}
	c.Tools[0].Description += large.Description
	if _, err := searchPage(c, "", 0, 10); err == nil {
		t.Fatal("oversized schema was silently skipped")
	}
}

func TestCodeBusyAndCancellation(t *testing.T) {
	entered, cancelled := make(chan struct{}), make(chan struct{})
	session := codeClient(t, func(ctx context.Context) (mcpcode.Catalog, error) {
		close(entered)
		<-ctx.Done()
		close(cancelled)
		return mcpcode.Catalog{}, ctx.Err()
	}, func(context.Context, mcpcode.Program) (mcpcode.Result, error) {
		return mcpcode.Result{}, errors.New("unexpected execution")
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "search", Arguments: map[string]any{"query": ""}})
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("discovery did not start")
	}
	busy := codeCall(t, session, "execute", map[string]any{"source": "1", "catalog": strings.Repeat("a", 64)}, true)
	if !strings.Contains(busy, "busy") {
		t.Fatal(busy)
	}
	cancel()
	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("cancellation didn't reach discovery")
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("canceled call succeeded")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("canceled call didn't return")
	}
}
