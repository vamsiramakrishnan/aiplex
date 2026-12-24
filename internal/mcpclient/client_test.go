package mcpclient

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/mcpcode"
)

type request struct {
	ID     string
	Method string
	Params map[string]any
}

func gateway(t *testing.T, handle func(http.ResponseWriter, request)) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var msg request
		if r.Method != "POST" || r.URL.Path != "/ap/team/mcp" || r.Header.Get("X-Aiplex-Code-Mode") != "v1" ||
			r.Header.Get("Authorization") != "Bearer private" || json.NewDecoder(r.Body).Decode(&msg) != nil || msg.ID == "" {
			t.Error("unexpected RPC or auth")
			w.WriteHeader(400)
			return
		}
		switch msg.Method {
		case "tools/list":
			if msg.Params["codeMode"] != float64(1) || r.Header.Get("X-Aiplex-Code-Revision") != "" {
				t.Error("missing discovery opt-in")
			}
		case "tools/call":
			rev := r.Header.Get("X-Aiplex-Code-Revision")
			if rev != strings.Repeat("b", 64) || msg.Params["codeRevision"] != rev || msg.Params["name"] != "a__read" {
				t.Error("wrong pin or tool")
			}
		default:
			t.Errorf("unexpected %q", msg.Method)
		}
		w.Header().Set("Content-Type", "application/json")
		handle(w, msg)
	}))
	t.Cleanup(s.Close)
	return s.URL
}

const read = `{"name":"a__read","inputSchema":{"type":"object","default":9007199254740993},"annotations":{"readOnlyHint":true}}`

func listing(tools string) string {
	return fmt.Sprintf(`{"tools":[%s],"_meta":{"io.aiplex/codeMode":{"version":1,"scope":"%s","revisions":{"a":"%s"}}}}`, tools, strings.Repeat("a", 64), strings.Repeat("b", 64))
}

func TestCatalogConsistency(t *testing.T) {
	other := strings.Replace(read, "a__read", "a__other", 1)
	reordered := strings.Replace(read, `"type":"object","default":9007199254740993`, `"default":9007199254740993,"type":"object"`, 1)
	items := []string{listing(read + "," + other), listing(other + "," + reordered), strings.Replace(listing(read+","+other), strings.Repeat("a", 64), strings.Repeat("f", 64), 1)}
	var lists, calls atomic.Int32
	base := gateway(t, func(w http.ResponseWriter, m request) {
		if m.Method == "tools/list" {
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%q,"result":%s}`, m.ID, items[lists.Add(1)-1])
			return
		}
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":%q,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"ok\"}]}}\n\n", m.ID)
	})
	get := func() *View {
		v, err := Discover(t.Context(), base, "team", "private")
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	a, b, c := get(), get(), get()
	if a.Catalog.Catalog != b.Catalog.Catalog || a.Catalog.Catalog == c.Catalog.Catalog || a.Catalog.Tools[0].Name != "a__other" {
		t.Fatal("catalog must ignore key order, preserve scope and sort names")
	}
	data, _ := json.Marshal(a.Catalog)
	if !strings.Contains(string(data), "9007199254740993") || strings.Contains(string(data), "private") || strings.Contains(string(data), base) {
		t.Fatal("lossy or unsafe catalog")
	}
	p := mcpcode.Program{Source: `call("a__read", {}).content[0].text`, Catalog: a.Catalog.Catalog}
	if _, err := c.Run(t.Context(), p, 1); err == nil || calls.Load() != 0 {
		t.Fatal("stale view reached dispatch")
	}
	r, err := b.Run(t.Context(), p, 1)
	if err != nil || r.Value != "ok" || r.Calls != 1 || calls.Load() != 1 {
		t.Fatalf("SSE call: %+v %v", r, err)
	}
}

func TestRejectIncomplete(t *testing.T) {
	base := listing(read)
	cases := map[string]string{
		"v1 gateway":       `{"tools":[]}`,
		"partial":          strings.Replace(base, `"tools":`, `"nextCursor":"x","tools":`, 1),
		"truncated":        strings.Replace(base, `"_meta":{`, `"_meta":{"io.aiplex/truncated":true,`, 1),
		"duplicate":        listing(read + "," + read),
		"unknown revision": strings.Replace(base, `"a":`, `"z":`, 1),
		"protocol":         strings.Replace(base, `"version":1`, `"version":2`, 1),
		"missing hint":     strings.Replace(base, `"readOnlyHint"`, `"other"`, 1),
		"destructive":      strings.Replace(base, `"readOnlyHint":true`, `"readOnlyHint":true,"destructiveHint":true`, 1),
		"schema":           strings.Replace(base, `"object"`, `"array"`, 1),
		"unnamespaced":     strings.Replace(base, "a__read", "read", 1),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			url := gateway(t, func(w http.ResponseWriter, m request) {
				fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%q,"result":%s}`, m.ID, data)
			})
			if _, err := Discover(t.Context(), url, "team", "private"); !errors.Is(err, errCatalog) {
				t.Fatalf("expected incomplete catalog, got %v", err)
			}
		})
	}
}

func TestNoRetriesOrDisclosure(t *testing.T) {
	for _, kind := range []string{"quota", "redirect", "mismatch", "tool error", "oversize", "rpc error"} {
		t.Run(kind, func(t *testing.T) {
			var calls atomic.Int32
			base := gateway(t, func(w http.ResponseWriter, m request) {
				if m.Method == "tools/list" {
					fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%q,"result":%s}`, m.ID, listing(read))
					return
				}
				calls.Add(1)
				switch kind {
				case "quota":
					w.Header().Set(errorcode.Header, "QUOTA_BUDGET_EXHAUSTED")
					http.Error(w, "private", 429)
				case "redirect":
					w.Header().Set("Location", "/ap/team/mcp")
					w.WriteHeader(307)
				case "mismatch":
					fmt.Fprint(w, `{"jsonrpc":"2.0","id":"wrong","result":{"content":[]}}`)
				case "tool error":
					fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%q,"result":{"content":[{"type":"text","text":"private"}],"isError":true}}`, m.ID)
				case "oversize":
					fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%q,"result":{"content":[{"type":"text","text":%q}]}}`, m.ID, strings.Repeat("x", 256<<10))
				case "rpc error":
					fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%q,"error":{"code":-32603,"message":"private"}}`, m.ID)
				}
			})
			v, err := Discover(t.Context(), base, "team", "private")
			if err != nil {
				t.Fatal(err)
			}
			r, err := v.Run(t.Context(), mcpcode.Program{Source: `[call("a__read",{}),call("a__read",{})]`}, 2)
			if err == nil || strings.Contains(err.Error(), "private") || calls.Load() != 1 || r.Calls != 1 || r.Value != nil {
				t.Fatalf("expected one failed dispatch, got %+v %v", r, err)
			}
			if kind == "quota" && !strings.Contains(err.Error(), "QUOTA_BUDGET_EXHAUSTED: check aiplex me budgets") {
				t.Fatal(err)
			}
		})
	}
}

// What a budget's operator wrote for the caller arrives.
func TestBudgetRefusalText(t *testing.T) {
	const text = `Ask #ai-budget (budget "Team" (team) is exhausted; remaining 0 USD)`
	base := gateway(t, func(w http.ResponseWriter, m request) {
		if m.Method == "tools/list" {
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%q,"result":%s}`, m.ID, listing(read))
			return
		}
		w.Header().Set(errorcode.Header, "QUOTA_BUDGET_EXHAUSTED")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%q,"error":{"code":-32000,"message":%q}}`, m.ID, text)
	})
	v, err := Discover(t.Context(), base, "team", "private")
	if err != nil {
		t.Fatal(err)
	}
	_, err = v.Run(t.Context(), mcpcode.Program{Source: `call("a__read",{})`}, 1)
	if err == nil || !strings.Contains(err.Error(), "QUOTA_BUDGET_EXHAUSTED: "+text) {
		t.Fatal(err)
	}
}
