package api

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/tenants"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
)

const (
	codeEndpoint = "/ap/code/mcp"
	codeList     = `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"codeMode":1}}`
	codeCall     = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"%s","arguments":{},"codeRevision":"%s"}}`
)

func codeFixture(t *testing.T) (*apFixture, *atomic.Int32) {
	t.Helper()
	return codeFixtureWithReply(t, "")
}

func codeFixtureWithReply(t *testing.T, reply string) (*apFixture, *atomic.Int32) {
	t.Helper()
	f := newAPFixture(t)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get(codeModeHeader) != "" || r.Header.Get(codeRevisionHeader) != "" ||
			strings.Contains(string(body), "codeMode") || strings.Contains(string(body), "codeRevision") {
			t.Error("code mode protocol forwarded to upstream")
		}
		var req struct {
			ID     json.RawMessage
			Method string
		}
		if err := json.Unmarshal(body, &req); err != nil {
			t.Error(err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if req.Method == "tools/list" {
			if reply != "" {
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, req.ID, reply)
				return
			}
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{
				"tools":[
					{"name":"search","inputSchema":{"type":"object"},"annotations":{"readOnlyHint":true}},
					{"name":"delete","inputSchema":{"type":"object"},"annotations":{"readOnlyHint":true,"destructiveHint":true}},
					{"name":"other","inputSchema":{"type":"object"}},
					{"name":"searchx","inputSchema":{"type":"object"},"annotations":{"readOnlyHint":false}}
				],
				"_meta":{"io.aiplex/codeMode":"spoof","example.org/key":"ok"}
			}}`, req.ID)
			return
		}
		calls.Add(1)
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"found"}]}}`, req.ID)
	}))
	t.Cleanup(server.Close)
	origins := []string{f.upstream.URL, server.URL}
	runtime, err := connections.New(connections.Config{
		Network:    endpointpolicy.Config{AllowedOrigins: origins, AllowLoopback: true},
		Identities: []connections.Identity{{ID: "host", TenantID: "tenant", Type: "bearer-env", TokenEnv: "COHESION_HOST_CREDENTIAL", AllowedOrigins: origins}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.h.Runtime = runtime
	endpoint := server.URL + "/mcp"
	f.put("tool-connection", "catalog", ToolConnection{ID: "catalog", ResourceURL: endpoint, Execution: &toolexec.Connection{
		ID: "catalog", Endpoint: endpoint, IdentityRef: "host", AllowedTools: []string{"search", "delete", "other", "searchx"},
		ProtocolVersion: "2025-06-18", Mode: toolexec.StatelessJSON,
	}})
	for _, id := range []string{"code", "other"} {
		f.put(AccessPointKind, id, AccessPoint{ID: id, DisplayName: id, CallerKinds: []string{CallerUser}, Tools: []AccessPointTool{{ConnectionRef: "catalog"}}})
	}
	return f, &calls
}

func discoverCode(t *testing.T, f *apFixture) (scope, revision string) {
	t.Helper()
	w := mcpPost(f, codeEndpoint, codeList, codeModeHeader, "v1")
	var envelope struct {
		Result struct {
			Tools []struct{ Name string }
			Meta  map[string]struct {
				Version   int
				Scope     string
				Revisions map[string]string
			} `json:"_meta"`
		}
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &envelope) != nil || len(envelope.Result.Tools) != 1 || envelope.Result.Tools[0].Name != "catalog__search" {
		t.Fatalf("strict discovery: %d %s", w.Code, w.Body)
	}
	mode := envelope.Result.Meta[codeModeMeta]
	if mode.Version != 1 || len(mode.Revisions) != 1 {
		t.Fatalf("missing gateway metadata: %s", w.Body)
	}
	scope, revision = mode.Scope, mode.Revisions["catalog"]
	for _, value := range []string{scope, revision} {
		if _, err := hex.DecodeString(value); err != nil || len(value) != 64 || value != strings.ToLower(value) {
			t.Fatalf("invalid hash: %q", value)
		}
	}
	return scope, revision
}

func invokeCode(f *apFixture, path, name, revision string) *httptest.ResponseRecorder {
	return mcpPost(f, path, fmt.Sprintf(codeCall, name, revision), codeModeHeader, "v1", codeRevisionHeader, revision)
}

func requireCodeRefusal(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	var out struct{ Error, Result json.RawMessage }
	if json.Unmarshal(w.Body.Bytes(), &out) != nil || len(out.Error) == 0 || len(out.Result) != 0 {
		t.Fatalf("expected JSON-RPC error, got %d %s", w.Code, w.Body)
	}
}

func TestMCPCodeModeGovernedCall(t *testing.T) {
	f, calls := codeFixture(t)
	now := time.Unix(1_900_000_000, 0)
	f.h.toolAnnotationClock = func() time.Time { return now }
	scope, revision := discoverCode(t, f)
	if again, pin := discoverCode(t, f); scope != again || revision != pin {
		t.Fatal("unchanged discovery must be stable")
	}
	w := invokeCode(f, codeEndpoint, "catalog__search", revision)
	if w.Code != 200 || calls.Load() != 1 || !strings.Contains(w.Body.String(), "found") {
		t.Fatalf("governed read: %d %s", w.Code, w.Body)
	}
	for _, name := range []string{"catalog__delete", "catalog__other", "catalog__searchx", "catalog__absent", memoryMCPNamespace + "__search"} {
		requireCodeRefusal(t, invokeCode(f, codeEndpoint, name, revision))
	}
	f.as(apUser("alice", "platform-eng"), "mcp:tools:delete")
	requireCodeRefusal(t, invokeCode(f, codeEndpoint, "catalog__search", revision))
	f.as(apUser("alice", "platform-eng"), apAllScopes...)
	now = now.Add(2 * toolAnnotationTTL)
	requireCodeRefusal(t, invokeCode(f, codeEndpoint, "catalog__search", revision))
	if calls.Load() != 1 {
		t.Fatalf("unauthorized upstream calls: %d", calls.Load()-1)
	}
}

func TestMCPCodeModePinsIdentityAndConfiguration(t *testing.T) {
	f, calls := codeFixture(t)
	scope, revision := discoverCode(t, f)
	requireCodeRefusal(t, invokeCode(f, "/ap/other/mcp", "catalog__search", revision))
	f.as(apUser("bob", "platform-eng"), apAllScopes...)
	if other, pin := discoverCode(t, f); scope == other || revision == pin {
		t.Fatal("snapshot shared across principals")
	}
	requireCodeRefusal(t, invokeCode(f, codeEndpoint, "catalog__search", revision))
	otherClient := apUser("alice", "platform-eng")
	otherClient.AuthorizedParty = "another-client"
	f.as(otherClient, apAllScopes...)
	requireCodeRefusal(t, invokeCode(f, codeEndpoint, "catalog__search", revision))
	f.as(apUser("alice", "platform-eng"), apAllScopes...)
	for kind, id := range map[string]string{"tool-connection": "catalog", AccessPointKind: "code"} {
		rec, err := f.store.Get(t.Context(), "tenant", kind, id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.store.Put(t.Context(), rec, rec.Revision); err != nil {
			t.Fatal(err)
		}
		newScope, pin := discoverCode(t, f)
		if newScope != scope || pin == revision {
			t.Fatalf("wrong snapshot after %s update", kind)
		}
		requireCodeRefusal(t, invokeCode(f, codeEndpoint, "catalog__search", revision))
		revision = pin
	}
	if calls.Load() != 0 {
		t.Fatal("stale snapshot reached upstream")
	}
}

func TestMCPCodeModeRequiresBothTransports(t *testing.T) {
	f, calls := codeFixture(t)
	_, pin := discoverCode(t, f)
	request := fmt.Sprintf(codeCall, "catalog__search", pin)
	normalCall := strings.Replace(request, `,"codeRevision":"`+pin+`"`, "", 1)
	normalList := strings.Replace(codeList, `,"params":{"codeMode":1}`, "", 1)
	requireCodeRefusal(t, mcpPost(f, codeEndpoint, codeList))
	requireCodeRefusal(t, mcpPost(f, codeEndpoint, normalList, codeModeHeader, "v1"))
	requireCodeRefusal(t, mcpPost(f, codeEndpoint, codeList, codeModeHeader, "v2"))
	requireCodeRefusal(t, mcpPost(f, codeEndpoint+"/catalog", codeList, codeModeHeader, "v1"))
	requireCodeRefusal(t, invokeCode(f, codeEndpoint+"/catalog", "search", pin))
	requireCodeRefusal(t, mcpPost(f, codeEndpoint, request))
	requireCodeRefusal(t, mcpPost(f, codeEndpoint, request, codeRevisionHeader, pin))
	requireCodeRefusal(t, mcpPost(f, codeEndpoint, request, codeModeHeader, "v1"))
	requireCodeRefusal(t, mcpPost(f, codeEndpoint, request, codeModeHeader, "v1", codeRevisionHeader, strings.Repeat("0", 64)))
	requireCodeRefusal(t, mcpPost(f, codeEndpoint, normalCall, codeModeHeader, "v1", codeRevisionHeader, pin))
	if calls.Load() != 0 {
		t.Fatal("incomplete code mode request reached upstream")
	}
	for _, path := range []string{codeEndpoint, codeEndpoint + "/catalog"} {
		w := mcpPost(f, path, normalList)
		if w.Code != 200 || strings.Contains(w.Body.String(), codeModeMeta) || !strings.Contains(w.Body.String(), "example.org/key") || !strings.Contains(w.Body.String(), "delete") {
			t.Fatalf("normal discovery: %d %s", w.Code, w.Body)
		}
	}
	w := mcpPost(f, codeEndpoint, strings.Replace(normalCall, "search", "delete", 1))
	if calls.Load() != 1 || !strings.Contains(w.Body.String(), "found") {
		t.Fatalf("mixed-mode ordinary call: %d %s", w.Code, w.Body)
	}
}

func TestMCPCodeModeRefusesPartialAggregate(t *testing.T) {
	for _, id := range []string{"loop", "fail2", "endless"} {
		t.Run(id, func(t *testing.T) {
			f, _ := aggregateFixture(t, "three", id)
			w := mcpPost(f, "/ap/paged/mcp", codeList, codeModeHeader, "v1")
			requireCodeRefusal(t, w)
			if strings.Contains(w.Body.String(), "upstream secret") || strings.Contains(w.Body.String(), codeModeMeta) {
				t.Fatalf("unsafe partial catalog: %s", w.Body)
			}
		})
	}
	f, _ := aggregateFixture(t, "three")
	w := mcpPost(f, "/ap/paged/mcp", codeList, codeModeHeader, "v1")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"tools":[]`) || !strings.Contains(w.Body.String(), `"revisions":{}`) || !strings.Contains(w.Body.String(), `"scope":`) {
		t.Fatalf("empty read-only catalog: %d %s", w.Code, w.Body)
	}
}

type codeChangedAfterCheck struct {
	resources.Store
	changed atomic.Bool
}

func (s *codeChangedAfterCheck) Get(ctx context.Context, tenant, kind, id string) (resources.Record, error) {
	record, err := s.Store.Get(ctx, tenant, kind, id)
	if err == nil && kind == toolAnnotationsKind && s.changed.CompareAndSwap(false, true) {
		// Change the connection while its previous revision's positive hint is
		// being used in the authorizer. There is no quota host in this fixture.
		conn, readErr := s.Store.Get(ctx, tenant, "tool-connection", id)
		if readErr != nil {
			return resources.Record{}, readErr
		}
		if _, writeErr := s.Store.Put(ctx, conn, conn.Revision); writeErr != nil {
			return resources.Record{}, writeErr
		}
	}
	return record, err
}

func TestMCPCodeModeRechecksBeforeDispatch(t *testing.T) {
	f, calls := codeFixture(t)
	_, pin := discoverCode(t, f)
	store := &codeChangedAfterCheck{Store: f.store}
	f.h.Store = store
	requireCodeRefusal(t, invokeCode(f, codeEndpoint, "catalog__search", pin))
	if !store.changed.Load() || calls.Load() != 0 {
		t.Fatal("did not refuse the change at dispatch")
	}
}

func TestMCPCodeModeRejectsIncompleteUpstreamResults(t *testing.T) {
	for name, reply := range map[string]string{
		"truncation":              `{"tools":[],"_meta":{"io.aiplex/truncated":[{}]}}`,
		"invalid metadata":        `{"tools":[],"_meta":[]}`,
		"contradictory duplicate": `{"tools":[{"name":"search","annotations":{"readOnlyHint":true}},{"name":"search","annotations":{"readOnlyHint":false}}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			f, _ := codeFixtureWithReply(t, reply)
			requireCodeRefusal(t, mcpPost(f, codeEndpoint, codeList, codeModeHeader, "v1"))
		})
	}
}

func TestMCPCodeModeNativeRouteRefusesMarkers(t *testing.T) {
	f := newTenantExecutionFixture(t, tenants.StatusActive)
	for _, header := range []string{codeModeHeader, codeRevisionHeader} {
		w := f.do(http.MethodPost, "/api/v1/mcp/connections/github/invoke", managedToolBody, "Content-Type", "application/json", header, "v1")
		if w.Code != http.StatusBadRequest || f.credentialCalls.Load() != 0 || len(f.upstreamCalls()) != 0 {
			t.Fatalf("native request with %s: status=%d credentials=%d dispatches=%d", header, w.Code, f.credentialCalls.Load(), len(f.upstreamCalls()))
		}
	}
}
