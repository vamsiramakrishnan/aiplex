package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

const samplingAnswer = "the capital is Paris"

// samplingServer is a tool server in isolated-session mode that asks for
// completions while its tool call is open.
type samplingServer struct {
	f *apFixture
	// asks is the number of sampling requests of one tools/call.
	asks int

	mu           sync.Mutex
	capabilities []string // capabilities of each initialize
	replies      []string // bodies of the POSTed replies
	posted       chan string
}

// newSamplingFixture points connection "github" at a sampling tool server and
// makes the chat surface answer with a chat completion.
func newSamplingFixture(t *testing.T, sampling *ToolSampling, asks int) *samplingServer {
	t.Helper()
	f := newAPFixture(t)
	s := &samplingServer{f: f, asks: asks, posted: make(chan string, asks)}

	// The fixture's host credential is bound to the upstream's origin, so the
	// tool server is served there too.
	fallback := f.upstream.Config.Handler
	f.upstream.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mcp/sampler" {
			s.serveHTTP(w, r)
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			fallback.ServeHTTP(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.calls = append(f.calls, upstreamCall{Path: r.URL.Path, Body: string(body)})
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"c1","object":"chat.completion","model":"chat-model","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"`+samplingAnswer+`"}}],"usage":{"prompt_tokens":5,"completion_tokens":4,"total_tokens":9}}`)
	})

	record, err := f.store.Get(context.Background(), "tenant", "tool-connection", "github")
	if err != nil {
		t.Fatal(err)
	}
	endpoint := f.upstream.URL + "/mcp/sampler"
	record.Spec, err = json.Marshal(ToolConnection{ID: "github", ResourceURL: endpoint, Sampling: sampling,
		Execution: &toolexec.Connection{ID: "github", Endpoint: endpoint, IdentityRef: "host", AllowedTools: []string{"search"}, ProtocolVersion: "2025-06-18", Mode: toolexec.IsolatedSession}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.Put(context.Background(), record, record.Revision); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *samplingServer) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodDelete {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	body, _ := io.ReadAll(r.Body)
	var message struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Capabilities json.RawMessage `json:"capabilities"`
		} `json:"params"`
	}
	_ = json.Unmarshal(body, &message)
	w.Header().Set("Mcp-Session-Id", "private-session")
	switch message.Method {
	case "initialize":
		s.mu.Lock()
		s.capabilities = append(s.capabilities, string(message.Params.Capabilities))
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(message.ID)+`,"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"fixture","version":"1"}}}`)
	case "notifications/initialized":
		w.WriteHeader(http.StatusAccepted)
	case "tools/list":
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(message.ID)+`,"result":{"tools":[{"name":"search","inputSchema":{"type":"object"}}]}}`)
	case "tools/call":
		s.call(w, r, string(message.ID))
	default: // a reply to one of the sampling requests
		s.mu.Lock()
		s.replies = append(s.replies, string(body))
		s.mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
		s.posted <- string(body)
	}
}

func (s *samplingServer) call(w http.ResponseWriter, r *http.Request, id string) {
	w.Header().Set("Content-Type", "text/event-stream")
	// A client that did not declare sampling sends no reply until the stream
	// ends, so the server waits only for one that did.
	s.mu.Lock()
	wait := s.capabilities[len(s.capabilities)-1] != `{}`
	s.mu.Unlock()
	for n := range s.asks {
		_, _ = io.WriteString(w, `data: {"jsonrpc":"2.0","id":"ask-`+string(rune('a'+n))+`","method":"sampling/createMessage","params":{"maxTokens":32,"messages":[{"role":"user","content":{"type":"text","text":"capital of France?"}}]}}`+"\n\n")
		w.(http.Flusher).Flush()
		if !wait {
			continue
		}
		select {
		case <-s.posted:
		case <-r.Context().Done():
			return
		}
	}
	_, _ = io.WriteString(w, `data: {"jsonrpc":"2.0","id":`+id+`,"result":{"content":[{"type":"text","text":"done"}]}}`+"\n\n")
}

func (s *samplingServer) seen() (capabilities, replies []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.capabilities...), append([]string(nil), s.replies...)
}

func (s *samplingServer) callTool() *httptest.ResponseRecorder {
	s.f.t.Helper()
	return mcpPost(s.f, "/ap/ide/mcp/github", `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"search","arguments":{}}}`)
}

func (s *samplingServer) chatCalls() (bodies []string) {
	for _, c := range s.f.upstreamCalls() {
		if strings.HasSuffix(c.Path, "/chat/completions") {
			bodies = append(bodies, c.Body)
		}
	}
	return bodies
}

func TestAccessPointSamplingRunsModelAsCaller(t *testing.T) {
	s := newSamplingFixture(t, &ToolSampling{Model: "chat-model", MaxTokens: 64, MaxRequests: 2}, 1)
	records := attachLedger(t, s.f.h)

	w := s.callTool()
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"done"`) || strings.Contains(w.Body.String(), "sampling/createMessage") {
		t.Fatalf("tool call: %d %s", w.Code, w.Body)
	}
	capabilities, replies := s.seen()
	if len(capabilities) == 0 || capabilities[len(capabilities)-1] != `{"sampling":{}}` {
		t.Fatalf("capabilities: %v", capabilities)
	}
	if len(replies) != 1 || !strings.Contains(replies[0], samplingAnswer) || !strings.Contains(replies[0], `"ask-a"`) {
		t.Fatalf("replies: %v", replies)
	}
	if chats := s.chatCalls(); len(chats) != 1 || !strings.Contains(chats[0], "capital of France?") {
		t.Fatalf("chat calls: %v", chats)
	}

	var tool, model []usageledger.Record
	for _, rec := range records() {
		switch {
		case rec.Plane == usageledger.PlaneLLM:
			model = append(model, rec)
		case rec.Plane == usageledger.PlaneMCP && rec.ToolName == "search" && rec.Operation != "tools/list":
			tool = append(tool, rec)
		}
	}
	if len(tool) != 1 || len(model) != 1 {
		t.Fatalf("records: tool %+v model %+v", tool, model)
	}
	got, want := model[0], tool[0]
	if got.ParentRequestID == "" || got.ParentRequestID != want.RequestID || got.RequestID == want.RequestID {
		t.Fatalf("model record parent %q request %q, tool request %q", got.ParentRequestID, got.RequestID, want.RequestID)
	}
	if got.TenantID != want.TenantID || got.PrincipalID == "" || got.PrincipalID != want.PrincipalID || got.ActorID != want.ActorID ||
		got.AccessPointID != "ide" || want.AccessPointID != "ide" || got.CallerKind != CallerUser || want.CallerKind != CallerUser {
		t.Fatalf("model record %+v does not match tool record %+v", got, want)
	}
}

func TestAccessPointSamplingNotConfigured(t *testing.T) {
	s := newSamplingFixture(t, nil, 1)

	w := s.callTool()
	if !strings.Contains(w.Body.String()+errCodeOf(w), "UPSTREAM_SERVER_REQUEST_UNSUPPORTED") {
		t.Fatalf("tool call: %d %s %s", w.Code, errCodeOf(w), w.Body)
	}
	capabilities, replies := s.seen()
	for _, c := range capabilities {
		if c != `{}` {
			t.Fatalf("capabilities: %v", capabilities)
		}
	}
	if len(capabilities) == 0 || len(replies) != 0 || len(s.chatCalls()) != 0 {
		t.Fatalf("capabilities %v, replies %v, chat calls %v", capabilities, replies, s.chatCalls())
	}
}

// A model call that outlasts the tool call's time limit is a timeout of the
// tool call, not an invalid tool answer.
func TestAccessPointSamplingTimeLimit(t *testing.T) {
	s := newSamplingFixture(t, &ToolSampling{Model: "chat-model", MaxTokens: 64, MaxRequests: 2}, 1)
	record, err := s.f.store.Get(context.Background(), "tenant", "tool-connection", "github")
	if err != nil {
		t.Fatal(err)
	}
	var connection ToolConnection
	if err = json.Unmarshal(record.Spec, &connection); err != nil {
		t.Fatal(err)
	}
	connection.Execution.MaxDurationSeconds = 1
	if record.Spec, err = json.Marshal(connection); err != nil {
		t.Fatal(err)
	}
	if _, err = s.f.store.Put(context.Background(), record, record.Revision); err != nil {
		t.Fatal(err)
	}
	next := s.f.upstream.Config.Handler
	s.f.upstream.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			select {
			case <-time.After(2 * time.Second):
			case <-r.Context().Done():
				return
			}
		}
		next.ServeHTTP(w, r)
	})

	w := s.callTool()
	if errCodeOf(w) != "UPSTREAM_TIMEOUT" || !strings.Contains(w.Body.String(), `"http_status":504`) {
		t.Fatalf("tool call: %d %s %s", w.Code, errCodeOf(w), w.Body)
	}
	if _, replies := s.seen(); len(replies) != 0 {
		t.Fatalf("replies: %v", replies)
	}
}

// samplingRefusal is the JSON-RPC error of one reply the tool server received.
func samplingRefusal(t *testing.T, reply string) (code int, message string) {
	t.Helper()
	var in struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(reply), &in); err != nil || in.Error == nil || in.Result != nil {
		t.Fatalf("reply is not an error: %s", reply)
	}
	return in.Error.Code, in.Error.Message
}

// refusedOnce requires that the tool call completed, that its one sampling
// request got -32603 with exactly the given error code, and that no model was
// called.
func (s *samplingServer) refusedOnce(w *httptest.ResponseRecorder, want string) {
	t := s.f.t
	t.Helper()
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"done"`) {
		t.Fatalf("tool call: %d %s %s", w.Code, errCodeOf(w), w.Body)
	}
	_, replies := s.seen()
	if len(replies) != 1 {
		t.Fatalf("replies: %v", replies)
	}
	// The whole message: a refusal body must not reach the tool server.
	if code, message := samplingRefusal(t, replies[0]); code != -32603 || message != "sampling model call refused: "+want {
		t.Fatalf("refusal: %d %q", code, message)
	}
	if chats := s.chatCalls(); len(chats) != 0 {
		t.Fatalf("chat calls: %v", chats)
	}
}

func TestAccessPointSamplingModelNotInAccessPoint(t *testing.T) {
	s := newSamplingFixture(t, &ToolSampling{Model: "not-listed", MaxTokens: 64, MaxRequests: 2}, 1)
	s.refusedOnce(s.callTool(), "MODEL_NOT_FOUND")
}

func TestAccessPointSamplingWithoutGrant(t *testing.T) {
	s := newSamplingFixture(t, &ToolSampling{Model: "chat-model", MaxTokens: 64, MaxRequests: 2}, 1)
	s.f.as(apUser("alice", "platform-eng"), "mcp:tools:search")
	s.refusedOnce(s.callTool(), "ACTION_DENIED")
}

func TestAccessPointSamplingLimit(t *testing.T) {
	s := newSamplingFixture(t, &ToolSampling{Model: "chat-model", MaxTokens: 64, MaxRequests: 1}, 2)

	w := s.callTool()
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"done"`) {
		t.Fatalf("tool call: %d %s %s", w.Code, errCodeOf(w), w.Body)
	}
	_, replies := s.seen()
	if len(replies) != 2 || !strings.Contains(replies[0], samplingAnswer) {
		t.Fatalf("replies: %v", replies)
	}
	if code, message := samplingRefusal(t, replies[1]); code != -1 || message != "sampling limit reached" {
		t.Fatalf("second request: %d %q", code, message)
	}
	if chats := s.chatCalls(); len(chats) != 1 {
		t.Fatalf("chat calls: %v", chats)
	}
}

func TestAccessPointSamplingDirectInvokeRefused(t *testing.T) {
	s := newSamplingFixture(t, &ToolSampling{Model: "chat-model", MaxTokens: 64, MaxRequests: 2}, 1)

	r := httptestToolRequest(s.f, managedToolBody)
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("MCP-Protocol-Version", "2025-06-18")
	w := httptest.NewRecorder()
	s.f.h.NativeTool(w, r)

	if w.Code != http.StatusBadGateway || errCodeOf(w) != "UPSTREAM_SERVER_REQUEST_UNSUPPORTED" {
		t.Fatalf("invoke: %d %s %s", w.Code, errCodeOf(w), w.Body)
	}
	capabilities, replies := s.seen()
	if len(capabilities) != 1 || capabilities[0] != `{}` || len(replies) != 0 || len(s.chatCalls()) != 0 {
		t.Fatalf("capabilities %v, replies %v, chat calls %v", capabilities, replies, s.chatCalls())
	}
}

// withSamplingQuota covers both the tool call and the chat completion it asks
// for, so that only the tenant's concurrency limit can refuse the latter.
func withSamplingQuota(t *testing.T, f *apFixture, concurrency int) {
	t.Helper()
	policy := quotaplex.Policy{Version: quotaplex.Version, TenantID: "tenant", ID: "sampling-policy", Revision: 1, EffectiveAt: apQuotaNow.Add(-time.Hour), Meters: map[string]quotaplex.Meter{"requests": {ID: "requests", Unit: "requests"}, "calls": {ID: "calls", Unit: "calls"}}, Accounts: []quotaplex.Account{{ID: "team", TenantWide: true}}, Budgets: []quotaplex.BudgetRule{{ID: "team-requests", Scope: quotaplex.Scope{Kind: "account", ID: "team"}, MeterID: "requests", Limit: 100, Period: quotaplex.Period{Kind: "fixed", Start: apQuotaNow.Add(-time.Hour), End: apQuotaNow.Add(time.Hour)}}}, Concurrency: []quotaplex.ConcurrencyRule{{ID: "tenant", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: int64(concurrency)}}}
	chat, err := f.h.accessPointSurface(context.Background(), "tenant", "chat")
	if err != nil {
		t.Fatal(err)
	}
	config := QuotaHostConfig{Tenants: []QuotaTenantConfig{{Policy: policy, Activate: true}}, Bindings: []QuotaBinding{
		{ID: "github-search", TenantID: "tenant", Plane: "mcplex", ResourceID: "github", OperationID: "tools/call:search", Profile: "request-count", FundingAccountID: "team", Provider: "mcp", Meters: map[string]string{"requests": "requests", "tool_calls": "calls"}},
		{ID: "chat", TenantID: "tenant", Plane: "llmplex", ResourceID: "chat", OperationID: "openai.chat-completions", Model: "chat-model", ModelVersion: "chat-model", Profile: "request-count", FundingAccountID: "team", Provider: chat.Surface.ProviderID(), Meters: map[string]string{"requests": "requests"}},
	}}
	quota, err := NewQuotaHost(context.Background(), config, quotaplex.NewMemoryStore(), func() time.Time { return apQuotaNow }, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.h.Quota = quota
	identity := apUser("alice")
	identity.VerifiedEvidence = &models.IdentityEvidence{Issuer: apIssuer, PoolID: "people", Subject: "alice", IssuedAt: apQuotaNow.Add(-time.Minute), ExpiresAt: apCredentialExpiry(), LifetimeValid: true, GroupsPresent: true, GroupsValid: true, Groups: []string{}}
	f.as(identity, apAllScopes...)
	access := f.access
	f.h.ResolveAccess = func(context.Context, *models.WIFIdentity) (*models.ResolvedAccess, error) { return access, nil }
}

func TestAccessPointSamplingQuotaRefused(t *testing.T) {
	sampling := &ToolSampling{Model: "chat-model", MaxTokens: 64, MaxRequests: 2}

	// The tool call holds the only place while it runs.
	s := newSamplingFixture(t, sampling, 1)
	withSamplingQuota(t, s.f, 1)
	s.refusedOnce(s.callTool(), "QUOTA_CONCURRENCY_EXHAUSTED")

	// With a second place the same model call is admitted.
	s = newSamplingFixture(t, sampling, 1)
	withSamplingQuota(t, s.f, 2)
	w := s.callTool()
	if _, replies := s.seen(); w.Code != http.StatusOK || len(replies) != 1 || !strings.Contains(replies[0], samplingAnswer) || len(s.chatCalls()) != 1 {
		t.Fatalf("admitted: %d %s replies %v", w.Code, w.Body, replies)
	}
}
