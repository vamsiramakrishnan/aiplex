package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"
	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/testutil/wait"
	"github.com/vamsiramakrishnan/aiplex/pkg/a2aprotocol"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// scriptedSessions answers every read with err while it is set.
type scriptedSessions struct {
	*identityplex.MemorySessionSecretStore
	mu  sync.Mutex
	err error
}

func (s *scriptedSessions) fail(err error) { s.mu.Lock(); s.err = err; s.mu.Unlock() }
func (s *scriptedSessions) SessionVersion(ctx context.Context, tenant, key string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return "", s.err
	}
	return s.MemorySessionSecretStore.SessionVersion(ctx, tenant, key)
}
func (s *scriptedSessions) GetSessionVersion(ctx context.Context, tenant, key string) ([]byte, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return nil, "", s.err
	}
	return s.MemorySessionSecretStore.GetSessionVersion(ctx, tenant, key)
}

func TestDelegatedSessionAnswersOnEveryPlane(t *testing.T) {
	f := newAPFixture(t)
	f.h.Runtime.Config.Identities = append(f.h.Runtime.Config.Identities, connections.Identity{ID: "delegated", TenantID: "tenant", Type: "delegated-oauth", OAuthProfileRef: "google-ws", AllowedOrigins: []string{f.upstream.URL}})
	profile := identityplex.OAuthProfile{ID: "google-ws", Preset: identityplex.OAuthPresetGoogleWorkspace, TokenEndpoint: "https://oauth2.example/token", ClientID: "client", RedirectURIs: []string{"http://localhost:8080/cb"}, PKCERequired: true}
	sessions := &scriptedSessions{MemorySessionSecretStore: identityplex.NewMemorySessionSecretStore()}
	broker, err := identityplex.NewOAuthBroker(identityplex.OAuthBrokerConfig{Sessions: sessions, SessionCacheTTL: 5 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	defer broker.Close()
	f.h.Runtime.OAuthBroker = broker
	f.h.Runtime.OAuthProfiles = func(context.Context, string, string) (identityplex.OAuthProfile, error) { return profile, nil }
	ledger := usageledger.NewMemoryStore()
	f.h.Ledger = usageledger.NewRecorder(ledger)
	records := func() []usageledger.Record {
		f.h.Ledger.Flush()
		page, err := ledger.List(t.Context(), "tenant", usageledger.Query{Limit: 200})
		if err != nil {
			t.Fatal(err)
		}
		return page.Records
	}

	genaiOps, _ := modelapi.SelectOperations("models.generateContent", "models.streamGenerateContent", "live.connect")
	chatOps, _ := modelapi.SelectOperations("openai.chat-completions")
	base := modelapi.Surface{Origin: f.upstream.URL, APIVersion: "v1", Project: "project", Location: "global", Publisher: "google"}
	genai, chat := base, base
	genai.ID, genai.Protocol, genai.Models, genai.Operations = "d-genai", clientplex.GenAI, []string{"gemini-2.5-pro"}, genaiOps
	chat.ID, chat.Protocol, chat.Endpoint, chat.Models, chat.Operations = "d-chat", clientplex.OpenAIChat, "openapi", []string{"chat-model"}, chatOps
	for _, s := range []modelapi.Surface{genai, chat} {
		f.put("model-surface", s.ID, ModelConnection{Surface: s, IdentityRef: "delegated"})
	}
	for _, id := range []string{"d-github", "d-search"} {
		endpoint := f.upstream.URL + "/mcp/" + strings.TrimPrefix(id, "d-")
		f.put("tool-connection", id, ToolConnection{ID: id, ResourceURL: endpoint, Execution: &toolexec.Connection{ID: id, Endpoint: endpoint, IdentityRef: "delegated", AllowedTools: []string{"search"}, ProtocolVersion: "2025-06-18", Mode: toolexec.StatelessJSON}})
	}
	f.put("agent-connection", "d-agent", cloudagents.Connection{ID: "d-agent", TenantID: "tenant", Provider: cloudagents.GoogleRuntime, Endpoint: f.upstream.URL, IdentityRef: "delegated", ResourceID: "projects/p/locations/global/reasoningEngines/1", GovernanceMode: "invocation"})
	f.put("agent-connection", "d-a2a", cloudagents.Connection{ID: "d-a2a", TenantID: "tenant", Provider: cloudagents.ProviderA2A, Endpoint: f.upstream.URL + "/a2a", IdentityRef: "delegated", ResourceID: "agent", GovernanceMode: "invocation"})
	f.put(KindAgentConnectionACL, "d-a2a", AgentConnectionACL{ConnectionID: "d-a2a", TenantID: "tenant", Owner: sharing.Owner{PrincipalID: apUser("alice").PrincipalID}, Visibility: sharing.VisibilityTenant})
	f.put(AccessPointKind, "team", AccessPoint{ID: "team", CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{{Name: "gemini-pro", SurfaceRef: "d-genai", NativeModel: "gemini-2.5-pro"}, {Name: "chat-model", SurfaceRef: "d-chat", NativeModel: "chat-model"}},
		Tools:  []AccessPointTool{{ConnectionRef: "d-github"}, {ConnectionRef: "search"}},
		Agents: []AccessPointAgent{{Name: "agent", ConnectionRef: "d-agent"}, {Name: "peer", ConnectionRef: "d-a2a"}},
	})
	who := apUser("alice")
	f.as(who, append(append([]string{}, apAllScopes...), "llm:surface:d-genai:*", "llm:surface:d-chat:*", "a2a:agent:d-agent:*", "a2a:agent:d-a2a:*")...)
	f.h.ResolveAccess = func(context.Context, *models.WIFIdentity) (*models.ResolvedAccess, error) { return f.access, nil }
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := context.WithValue(r.Context(), keyRequestID, "request-1")
			ctx = context.WithValue(ctx, keyWIFIdentity, f.identity)
			ctx = context.WithValue(ctx, keyWIFAccess, f.access)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	})
	gw := NewA2AGatewayHandler(f.h, a2aprotocol.NewResourceTaskStore(f.store))
	f.h.MountAccessPointEndpoints(router, gw.MountAP)
	router.Handle("/api/v1/llm/native/{id}/*", http.HandlerFunc(f.h.NativeModel))
	router.Post("/api/v1/agents/{id}/invoke", f.h.InvokeAgent)
	router.Post("/api/v1/mcp/connections/{id}/invoke", f.h.NativeTool)
	f.router = router

	signedIn := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	sealed, err := identityplex.MarshalSealedSession(identityplex.OAuthSession{TenantID: "tenant", PrincipalID: who.PrincipalID, ProfileID: "google-ws", Issuer: identityplex.GoogleWorkspaceIssuer, AccessToken: "session-token", RefreshToken: "refresh", UpdatedAt: signedIn, ExpiresAt: signedIn.AddDate(100, 0, 0)})
	if err != nil {
		t.Fatal(err)
	}
	if err := sessions.Put(t.Context(), "tenant", identityplex.SessionStoreKey("tenant", who.PrincipalID, "google-ws"), sealed); err != nil {
		t.Fatal(err)
	}

	call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search","arguments":{}}}`
	list := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	generate := `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`
	requests := []struct {
		name, path, body string
		rpc              bool // answers with HTTP 200 and a JSON-RPC error
	}{
		{"model", "/api/v1/llm/native/d-genai/v1/projects/project/locations/global/publishers/google/models/gemini-2.5-pro:generateContent", generate, false},
		{"model, access point", "/ap/team/v1beta/models/gemini-pro:generateContent", generate, false},
		{"model stream, access point", "/ap/team/v1beta/models/gemini-pro:streamGenerateContent?alt=sse", generate, false},
		{"model, OpenAI wire", "/ap/team/v1/chat/completions", `{"model":"chat-model","messages":[{"role":"user","content":"hi"}]}`, false},
		{"agent", "/api/v1/agents/d-agent/invoke", `{"operation":"stream-query","payload":{"input":"hi"}}`, false},
		{"agent, access point", "/ap/team/agents/agent/invoke", `{"operation":"stream-query","payload":{"input":"hi"}}`, false},
		{"a2a", "/ap/team/a2a/peer", `{"jsonrpc":"2.0","id":"1","method":"tasks/send","params":{"id":"task-1","message":{"role":"user","parts":[{"text":"hi"}]}}}`, false},
		{"tool call", "/api/v1/mcp/connections/d-github/invoke", call, false},
		{"tool list", "/api/v1/mcp/connections/d-github/invoke", list, false},
		{"tool call, access point", "/ap/team/mcp/d-github", call, true},
		{"tool list, access point", "/ap/team/mcp/d-github", list, true},
		{"tool call, aggregate", "/ap/team/mcp", strings.Replace(call, `"search"`, `"d-github__search"`, 1), true},
	}
	for _, tc := range []struct {
		name    string
		err     error
		status  int
		code    string
		reason  string
		retry   string
		path    bool
		class   string
		private string
	}{
		{name: "signed in", status: 200},
		{name: "ended", err: &identityplex.SessionEndedError{Reason: identityplex.OAuthReasonSignedOut}, status: 401, code: "delegated_oauth_required", reason: "signed_out", path: true, class: "delegated_oauth_required"},
		{name: "unavailable", err: &identityplex.SessionUnavailableError{Reason: identityplex.OAuthReasonStorageRateLimited, Err: errors.New("private detail")}, status: 503, code: "credential_unavailable", reason: "session_storage_rate_limited", retry: "10", class: "delegated_oauth_unavailable", private: "private detail"},
		{name: "paused", err: &identityplex.SessionUnavailableError{Reason: identityplex.OAuthReasonRefreshFailed, RetryAfter: 41500 * time.Millisecond}, status: 503, code: "credential_unavailable", reason: "token_refresh_failed", retry: "42", class: "delegated_oauth_unavailable"},
	} {
		sessions.fail(tc.err)
		for _, q := range requests {
			t.Run(tc.name+"/"+q.name, func(t *testing.T) {
				before := records()
				w := f.do("POST", q.path, q.body, "Content-Type", "application/json")
				body := w.Body.String()
				status := tc.status
				if q.rpc {
					status = 200
				}
				if w.Code != status {
					t.Fatalf("%d %s", w.Code, body)
				}
				if tc.err == nil {
					return
				}
				if q.rpc && !strings.Contains(body, fmt.Sprintf(`"http_status":%d`, tc.status)) {
					t.Fatal(body)
				}
				if !strings.Contains(strings.ToLower(body), tc.code) || !strings.Contains(body, tc.reason) || w.Header().Get("Retry-After") != tc.retry {
					t.Fatalf("%v %s", w.Header(), body)
				}
				if got := strings.Contains(body, "/api/v1/identity/oauth-profiles/google-ws/authorize"); got != tc.path {
					t.Fatalf("authorize path %v: %s", got, body)
				}
				if tc.private != "" && strings.Contains(body, tc.private) {
					t.Fatalf("the answer shows internal detail: %s", body)
				}
				after := records()
				if len(after) != len(before)+1 || after[0].ErrorClass != tc.class {
					t.Fatalf("%d new usage records", len(after)-len(before))
				}
			})
		}
		if tc.err == nil {
			continue
		}
		// A live session is upgraded first. Its close frame names the code.
		t.Run(tc.name+"/live", func(t *testing.T) {
			before := records()
			server := httptest.NewServer(f.router)
			defer server.Close()
			ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/api/v1/llm/native/d-genai/ws/google.cloud.aiplatform.v1.LlmBidiService/BidiGenerateContent", nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ws.Close() }()
			_ = ws.WriteMessage(websocket.TextMessage, []byte(`{"setup":{"model":"projects/project/locations/global/publishers/google/models/gemini-2.5-pro"}}`))
			defer time.AfterFunc(5*time.Second, func() { _ = ws.Close() }).Stop()
			_, _, err = ws.ReadMessage()
			var closed *websocket.CloseError
			if !errors.As(err, &closed) || !strings.HasPrefix(strings.ToLower(closed.Text), tc.code) || tc.private != "" && strings.Contains(closed.Text, tc.private) {
				t.Fatal(err)
			}
			// The handler writes the usage record after the close frame.
			var after []usageledger.Record
			wait.Until(t, 5*time.Second, "the usage record", func() bool { after = records(); return len(after) > len(before) })
			if len(after) != len(before)+1 || after[0].ErrorClass != tc.class {
				t.Fatalf("%d new usage records", len(after)-len(before))
			}
		})
	}
}

// stuckSignOut fails one step of a sign-out while its error is set.
type stuckSignOut struct {
	*identityplex.MemorySessionSecretStore
	record, remove error
}

func (s *stuckSignOut) SignOut(ctx context.Context, tenant, key string) error {
	if s.record != nil {
		return s.record
	}
	return s.MemorySessionSecretStore.SignOut(ctx, tenant, key)
}

func (s *stuckSignOut) RemoveGrant(ctx context.Context, tenant, key, version string) error {
	if s.remove != nil {
		return s.remove
	}
	return s.MemorySessionSecretStore.RemoveGrant(ctx, tenant, key, version)
}

func TestIncompleteSignOutSaysWhatIsLeft(t *testing.T) {
	f := newIdentityPlexFixture(t, false)
	const path = "/api/v1/identity/oauth-profiles/google-ws"
	profile := identityplex.OAuthProfile{
		Preset: identityplex.OAuthPresetGoogleWorkspace, TokenEndpoint: "https://oauth2.example/token", RevocationEndpoint: "https://oauth2.example/revoke",
		ClientID: "client", RedirectURIs: []string{"http://localhost:8080/cb"}, PKCERequired: true,
	}
	if w := f.do("PUT", path, "tenant-a", "admin-1", "admin", "", profile); w.Code != http.StatusCreated {
		t.Fatal(w.Body)
	}
	sealed, err := identityplex.MarshalSealedSession(identityplex.OAuthSession{
		TenantID: "tenant-a", PrincipalID: "alice", ProfileID: "google-ws", Issuer: identityplex.GoogleWorkspaceIssuer,
		AccessToken: "private-access", RefreshToken: "private-refresh", ExpiresAt: time.Date(2126, 1, 1, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name      string
		store     stuckSignOut
		provider  int
		says      string
		signedOut bool
	}{
		{"the end was not recorded", stuckSignOut{record: errors.New("private-detail")}, 200, "the sign-out could not be recorded, so the session may still be in use", false},
		{"the provider refuses", stuckSignOut{}, 503, "signed out in AIPlex, but the provider has not revoked the grant yet", true},
		{"the grant stays", stuckSignOut{remove: errors.New("private-detail")}, 200, "signed out in AIPlex, but the stored grant has not been removed yet", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			store := tc.store
			store.MemorySessionSecretStore = identityplex.NewMemorySessionSecretStore()
			if err := store.Put(t.Context(), "tenant-a", identityplex.SessionStoreKey("tenant-a", "alice", "google-ws"), sealed); err != nil {
				t.Fatal(err)
			}
			provider := roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tc.provider, Body: io.NopCloser(strings.NewReader("private-detail"))}, nil
			})
			if f.handler.Broker, err = identityplex.NewOAuthBroker(identityplex.OAuthBrokerConfig{Sessions: &store, HTTP: &http.Client{Transport: provider}}); err != nil {
				t.Fatal(err)
			}
			defer f.handler.Broker.Close()
			connected := func() bool {
				w := f.do("GET", path+"/status", "tenant-a", "alice", "viewer", "", nil)
				return strings.Contains(w.Body.String(), `"connected":true`)
			}
			w := f.do("DELETE", path+"/session", "tenant-a", "alice", "viewer", "", nil)
			if body := w.Body.String(); w.Code != http.StatusBadGateway || !strings.Contains(body, "OAUTH_REVOKE_FAILED") || !strings.Contains(body, tc.says+"; repeat the request") {
				t.Fatalf("%d %s", w.Code, body)
			}
			if connected() == tc.signedOut {
				t.Fatal("the answer does not say what the status says")
			}
			if text := logs.String(); !strings.Contains(text, `"event":"oauth_revoke_failed","oauth_profile_ref":"google-ws","request_id":"req-test-1"`) || strings.Contains(text+w.Body.String(), "private") {
				t.Fatalf("%s %s", w.Body, text)
			}
			store.record, store.remove, tc.provider = nil, nil, 200
			if w := f.do("DELETE", path+"/session", "tenant-a", "alice", "viewer", "", nil); w.Code != http.StatusNoContent || connected() {
				t.Fatalf("the repeated request: %d %s", w.Code, w.Body)
			}
		})
	}
}
