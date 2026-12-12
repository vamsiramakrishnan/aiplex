package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolcredential"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolpolicy"
)

const searchListing = `[{"name":"search","inputSchema":{"type":"object"},"annotations":{"readOnlyHint":true}}]`

type discoveryUpstream struct {
	url                         string
	init, lists, calls, deletes atomic.Int32
}

func newDiscoveryUpstream(t *testing.T, list func() string) *discoveryUpstream {
	t.Helper()
	u := &discoveryUpstream{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer caller-secret" || r.Header.Get("Idempotency-Key") != "" {
			t.Error("caller headers reached upstream")
		}
		if r.Method == http.MethodDelete {
			u.deletes.Add(1)
			w.WriteHeader(204)
			return
		}
		var rpc struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&rpc); err != nil {
			t.Error(err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch rpc.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", fmt.Sprintf("s%d", u.init.Add(1)))
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"fixture","version":"1"}}}`, rpc.ID)
		case "notifications/initialized":
			w.WriteHeader(202)
		case "tools/list":
			u.lists.Add(1)
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"tools":%s}}`, rpc.ID, list())
		case "tools/call":
			u.calls.Add(1)
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"content":[]}}`, rpc.ID)
		default:
			t.Errorf("unexpected method %s", rpc.Method)
		}
	}))
	t.Cleanup(s.Close)
	u.url = s.URL
	return u
}

func (u *discoveryUpstream) connection() ToolConnection {
	c := authConnection(u.url+"/mcp", &toolcredential.Auth{Type: "none"}, &toolexec.ToolPolicy{ReadOnly: true})
	c.Execution.Mode, c.Execution.ProtocolVersion = toolexec.IsolatedSession, "2025-06-18"
	return c
}

func discoverSearch(h *ConnectedHandler) *httptest.ResponseRecorder {
	r := toolCall("search", []string{"mcp:tools:search"})
	r.Header.Set("Authorization", "Bearer caller-secret")
	w := httptest.NewRecorder()
	h.NativeTool(w, r)
	return w
}

func expireSearchHint(t *testing.T, h *ConnectedHandler, record resources.Record) {
	t.Helper()
	now := time.Now().UTC()
	h.toolAnnotationClock = func() time.Time { return now }
	h.observeAnnotations(t.Context(), "tenant", record, map[string]bool{"search": true}, []toolexec.ListedTool{hint("search", true)})
	now = now.Add(toolAnnotationTTL + time.Second)
}

func TestIsolatedDiscoveryConcurrentRenewal(t *testing.T) {
	u := newDiscoveryUpstream(t, func() string { return searchListing })
	h, _ := authHandler(t, resources.NewMemoryStore(), u.url, apiSecrets{})
	record := cohesionRecord(t, h.Store, "tool-connection", "surface", u.connection())
	now := time.Now().UTC()
	h.toolAnnotationClock = func() time.Time { return now }
	if w := discoverSearch(h); w.Code != 403 || u.init.Load() != 0 {
		t.Fatal("first use must require explicit discovery")
	}
	h.observeAnnotations(t.Context(), "tenant", record, map[string]bool{"search": true, "files.read": true}, []toolexec.ListedTool{hint("search", true), hint("files.read", true)})
	now = now.Add(toolAnnotationTTL + time.Second)
	const n = 10
	for round := int32(1); round <= 2; round++ {
		var wg sync.WaitGroup
		for range n {
			wg.Go(func() {
				w := discoverSearch(h)
				if w.Code != 200 || w.Header().Get("Mcp-Session-Id") != "" {
					t.Errorf("discovery call response %d %s", w.Code, w.Body)
				}
			})
		}
		wg.Wait()
		if w := discoverSearch(h); w.Code != 200 {
			t.Fatalf("warm call failed: %d %s", w.Code, w.Body)
		}
		if u.lists.Load() != round || u.calls.Load() != round*(n+1) || u.init.Load() != round*(n+2) || u.deletes.Load() != u.init.Load() {
			t.Fatalf("round %d lists=%d calls=%d init=%d delete=%d", round, u.lists.Load(), u.calls.Load(), u.init.Load(), u.deletes.Load())
		}
		if _, known, expired := h.readOnlyHintState(t.Context(), "tenant", record, "files.read"); known || !expired {
			t.Fatal("refresh of search changed renewal eligibility of other tools")
		}
		now = now.Add(toolAnnotationTTL + time.Second)
	}
}

func TestIsolatedDiscoveryFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name, list, reason string
	}{
		{"absent", `[]`, "read_only_unknown"},
		{"unknown", `[{"name":"search"}]`, "read_only_unknown"},
		{"explicit false", `[{"name":"search","annotations":{"readOnlyHint":false}}]`, "not_read_only"},
		{"conflicting", `[{"name":"search","annotations":{"readOnlyHint":false}},{"name":"search","annotations":{"readOnlyHint":true}}]`, "read_only_unknown"},
		{"malformed", `[{"name":"search","annotations":{"readOnlyHint":"true"}}]`, "read_only_unknown"},
		{"schema drift", searchListing, "read_only_unknown"},
		{"fresh facts", `[{"name":"search","annotations":{"readOnlyHint":true,"destructiveHint":true}}]`, "tool_policy_denied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := newDiscoveryUpstream(t, func() string { return tc.list })
			h, _ := authHandler(t, resources.NewMemoryStore(), u.url, apiSecrets{})
			c := u.connection()
			switch tc.name {
			case "schema drift":
				c.SchemaPin = &toolexec.SchemaPinPolicy{Mode: "enforce", Pins: map[string]string{"search": "sha256:" + strings.Repeat("0", 64)}}
			case "fresh facts":
				c.Tools.Rules = []toolpolicy.Rule{denyRule("destructive", "has(tool.annotations.destructive) && tool.annotations.destructive", "destructive")}
			}
			expireSearchHint(t, h, cohesionRecord(t, h.Store, "tool-connection", "surface", c))
			w := discoverSearch(h)
			if w.Code != 403 || !strings.Contains(w.Body.String(), tc.reason) || u.lists.Load() != 1 || u.calls.Load() != 0 {
				t.Fatalf("status %d lists=%d calls=%d %s", w.Code, u.lists.Load(), u.calls.Load(), w.Body)
			}
			if tc.name == "explicit false" || tc.name == "absent" || tc.name == "unknown" || tc.name == "conflicting" {
				if w = discoverSearch(h); w.Code != 403 || u.lists.Load() != 1 || u.calls.Load() != 0 {
					t.Fatal("missing, ambiguous or negative hint triggered rediscovery")
				}
			}
		})
	}
}

func TestIsolatedDiscoveryChecksPermissionsAndRevision(t *testing.T) {
	for _, tc := range []string{"scope", "connection", "policy", "revision"} {
		t.Run(tc, func(t *testing.T) {
			store := resources.NewMemoryStore()
			ctx := t.Context()
			u := newDiscoveryUpstream(t, func() string {
				if tc == "revision" {
					c, err := store.Get(ctx, "tenant", "tool-connection", "surface")
					if err != nil {
						t.Error(err)
					}
					if _, err = store.Put(ctx, c, c.Revision); err != nil {
						t.Error(err)
					}
				}
				return searchListing
			})
			h, _ := authHandler(t, store, u.url, apiSecrets{})
			c := u.connection()
			scopes := []string{"mcp:tools:search"}
			switch tc {
			case "scope":
				scopes = []string{"mcp:tools:delete"}
			case "connection":
				c.Tools.Deny = []string{"search"}
			case "policy":
				c.Tools.Rules = []toolpolicy.Rule{denyRule("blocked", "tool.name == 'search'", "blocked")}
			}
			expireSearchHint(t, h, cohesionRecord(t, h.Store, "tool-connection", "surface", c))
			w := httptest.NewRecorder()
			h.NativeTool(w, toolCall("search", scopes))
			if w.Code != 403 || u.calls.Load() != 0 || (tc != "revision" && u.init.Load() != 0) || (tc == "revision" && u.lists.Load() != 1) {
				t.Fatalf("status=%d init=%d lists=%d calls=%d %s", w.Code, u.init.Load(), u.lists.Load(), u.calls.Load(), w.Body)
			}
		})
	}
}

func TestIsolatedDiscoveryChargesOnlyTheCall(t *testing.T) {
	t.Setenv("COHESION_HOST_CREDENTIAL", "operator-tool-token")
	u := newDiscoveryUpstream(t, func() string { return searchListing })
	h, quota, request := protectedToolFixture(t, u.url+"/mcp")
	record, err := h.Store.Get(t.Context(), "tenant", "tool-connection", "surface")
	if err != nil {
		t.Fatal(err)
	}
	c := managedToolConnection(u.url + "/mcp")
	c.Tools = &toolexec.ToolPolicy{ReadOnly: true}
	c.Execution.Mode, c.Execution.ProtocolVersion = toolexec.IsolatedSession, "2025-06-18"
	record.Spec, err = json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if record, err = h.Store.Put(t.Context(), record, record.Revision); err != nil {
		t.Fatal(err)
	}
	expireSearchHint(t, h, record)
	w := httptest.NewRecorder()
	h.NativeTool(w, request("renew"))
	info, err := quota.Engines()["tenant"].GetAttempt(t.Context(), "tenant", w.Header().Get("X-Aiplex-Attempt-ID"))
	if w.Code != 200 || err != nil || info.Decision.State != "settled" || info.Actual["calls"] != 1 || info.Actual["requests"] != 1 || u.lists.Load() != 1 || u.calls.Load() != 1 {
		t.Fatalf("status=%d %s quota error=%v lists=%d calls=%d", w.Code, w.Body, err, u.lists.Load(), u.calls.Load())
	}
}

func TestIsolatedDiscoveryRequiresPriorApprovalOnSameRevision(t *testing.T) {
	for _, tc := range []string{"expired false", "new revision", "future observation"} {
		t.Run(tc, func(t *testing.T) {
			u := newDiscoveryUpstream(t, func() string { return searchListing })
			h, _ := authHandler(t, resources.NewMemoryStore(), u.url, apiSecrets{})
			record := cohesionRecord(t, h.Store, "tool-connection", "surface", u.connection())
			now := time.Now().UTC()
			h.toolAnnotationClock = func() time.Time { return now }
			h.observeAnnotations(t.Context(), "tenant", record, map[string]bool{"search": true}, []toolexec.ListedTool{hint("search", tc != "expired false")})
			if tc == "new revision" {
				if _, err := h.Store.Put(t.Context(), record, record.Revision); err != nil {
					t.Fatal(err)
				}
			}
			if tc == "future observation" {
				now = now.Add(-time.Hour)
			} else {
				now = now.Add(toolAnnotationTTL + time.Second)
			}
			w := discoverSearch(h)
			if w.Code != 403 || !strings.Contains(w.Body.String(), "read_only_unknown") || u.init.Load() != 0 {
				t.Fatalf("status=%d init=%d %s", w.Code, u.init.Load(), w.Body)
			}
		})
	}
}

func TestIsolatedDiscoveryCannotUndoRevocation(t *testing.T) {
	var h *ConnectedHandler
	var record resources.Record
	ctx := t.Context()
	u := newDiscoveryUpstream(t, func() string {
		// A manual listing records a revocation while renewal is in flight.
		h.observeAnnotations(ctx, "tenant", record, map[string]bool{"search": true}, []toolexec.ListedTool{hint("search", false)})
		return searchListing
	})
	h, _ = authHandler(t, resources.NewMemoryStore(), u.url, apiSecrets{})
	record = cohesionRecord(t, h.Store, "tool-connection", "surface", u.connection())
	expireSearchHint(t, h, record)
	w := discoverSearch(h)
	value, known := h.readOnlyHint(ctx, "tenant", record, "search")
	if w.Code != 403 || u.calls.Load() != 0 || !known || value {
		t.Fatalf("status=%d calls=%d known=%t value=%t", w.Code, u.calls.Load(), known, value)
	}
}
