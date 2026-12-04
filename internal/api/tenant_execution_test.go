package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/tenants"
)

const tenantExecutionModelBody = `{"contents":[{"parts":[{"text":"inspect this request"}]}]}`

var tenantExecutionRoutes = []struct{ name, path, body string }{
	{"access point model", "/ap/ide/v1beta/models/gemini-pro:generateContent", tenantExecutionModelBody},
	{"native model", "/api/v1/llm/native/genai/v1/projects/project/locations/global/publishers/google/models/gemini-2.5-pro:generateContent", tenantExecutionModelBody},
	{"client gateway", "/api/v1/llm/gateway/genai/v1beta/models/gemini-2.5-pro:generateContent", tenantExecutionModelBody},
	{"access point tool", "/ap/ide/mcp/github", managedToolBody},
	{"native tool", "/api/v1/mcp/connections/github/invoke", managedToolBody},
	{"access point agent", "/ap/ide/agents/agent/invoke", `{"operation":"query","payload":{"input":"hello"}}`},
	{"native agent", "/api/v1/a2a/connections/agent/invoke", `{"operation":"query","payload":{"input":"hello"}}`},
	{"native tool listing", "/api/v1/mcp/connections/github/invoke", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`},
}

// Only tenant-directory reads fail; the saved AP, model, tool and agent remain
// available. This prevents an unrelated resource lookup from masking a bypass.
type tenantExecutionDirectory struct {
	resources.Store
	fail atomic.Bool
}

type tenantToolLookupSignal struct {
	resources.Store
	seen atomic.Bool
}

func (s *tenantToolLookupSignal) Get(ctx context.Context, tenant, kind, id string) (resources.Record, error) {
	record, err := s.Store.Get(ctx, tenant, kind, id)
	// AP validation also resolves these resources. Signal only the managed
	// tool handler's lookup, after its initial execution admission has passed.
	route, _ := ctx.Value(chi.RouteCtxKey).(*chi.Context)
	if err == nil && kind == "tool-connection" && id == "github" && route != nil && route.URLParam("id") == "github" {
		s.seen.Store(true)
	}
	return record, err
}

func (s *tenantExecutionDirectory) Get(ctx context.Context, tenant, kind, id string) (resources.Record, error) {
	if tenant == tenants.PlatformNamespace && kind == tenants.Kind && s.fail.Load() {
		return resources.Record{}, errors.New("private directory backend diagnostic")
	}
	return s.Store.Get(ctx, tenant, kind, id)
}

type tenantExecutionFixture struct {
	*apFixture
	directory        *tenantExecutionDirectory
	credentialCalls  atomic.Int64
	credentialMu     sync.Mutex
	beforeCredential func()
}

func putExecutionTenant(t *testing.T, store resources.Store, id, status string) {
	t.Helper()
	prior, err := store.Get(context.Background(), tenants.PlatformNamespace, tenants.Kind, id)
	if err != nil && !errors.Is(err, resources.ErrNotFound) {
		t.Fatal(err)
	}
	raw, err := json.Marshal(tenants.Spec{ID: id, DisplayName: id, Status: status, IsolationTier: tenants.IsolationShared})
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Put(context.Background(), resources.Record{TenantID: tenants.PlatformNamespace, Kind: tenants.Kind, ID: id, Spec: raw}, prior.Revision)
	if err != nil {
		t.Fatal(err)
	}
}

func newTenantExecutionFixture(t *testing.T, status string) *tenantExecutionFixture {
	t.Helper()
	f := &tenantExecutionFixture{apFixture: newAPFixture(t)}
	f.directory = &tenantExecutionDirectory{Store: f.store}
	putExecutionTenant(t, f.store, "tenant", status)
	gate, err := tenants.NewGate(f.directory, tenants.Config{HomeTenantID: "tenant", RequireRegistered: true})
	if err != nil {
		t.Fatal(err)
	}
	f.h.TenantGate = gate
	if f.h.Quota != nil || f.h.RequireAccessPoint {
		t.Fatal("tenant lifecycle regression must run without quota or required-access-point mode")
	}

	// Exercise the real host credential path over loopback. Unlike bearer-env,
	// an STS endpoint lets the test observe any premature credential acquisition.
	t.Setenv("TENANT_EXECUTION_SUBJECT", "local-test-subject")
	sts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.credentialCalls.Add(1)
		f.credentialMu.Lock()
		before := f.beforeCredential
		f.credentialMu.Unlock()
		if before != nil {
			before()
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"local-upstream-token","expires_in":3600,"token_type":"Bearer"}`))
	}))
	t.Cleanup(sts.Close)
	cfg := f.h.Runtime.Config
	cfg.Network.AllowedOrigins = append(cfg.Network.AllowedOrigins, sts.URL)
	cfg.Identities = []connections.Identity{{
		ID: "host", TenantID: "tenant", Type: "gcp-wif-sts", TokenEnv: "TENANT_EXECUTION_SUBJECT",
		SubjectTokenSource: "token_env", TokenURL: sts.URL + "/token",
		Audience:       "//iam.googleapis.com/locations/global/workforcePools/local/providers/test",
		AllowedOrigins: []string{f.upstream.URL},
	}}
	f.h.Runtime, err = connections.New(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.put("agent-connection", "agent", cloudagents.Connection{
		ID: "agent", TenantID: "tenant", Provider: cloudagents.GoogleRuntime,
		Endpoint: f.upstream.URL, ResourceID: "projects/local/locations/global/reasoningEngines/agent",
		IdentityRef: "host", GovernanceMode: "invocation",
	})
	ap := apSpec()
	ap.Agents = []AccessPointAgent{{Name: "agent", ConnectionRef: "agent"}}
	raw, err := json.Marshal(ap)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: AccessPointKind, ID: "ide", Spec: raw}, 1); err != nil {
		t.Fatal(err)
	}
	f.as(apUser("alice", "platform-eng"), append(append([]string(nil), apAllScopes...), "a2a:agent:agent:query")...)
	router := f.router.(chi.Router)
	router.Handle("/api/v1/llm/native/{id}/*", http.HandlerFunc(f.h.NativeModel))
	router.Handle("/api/v1/llm/gateway/{id}/*", http.HandlerFunc(f.h.ClientGateway))
	router.Post("/api/v1/mcp/connections/{id}/invoke", f.h.NativeTool)
	router.Post("/api/v1/a2a/connections/{id}/invoke", f.h.InvokeAgent)
	return f
}

func assertTenantExecutionDenied(t *testing.T, w *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if w.Code != status || (!strings.Contains(w.Body.String(), code) && w.Header().Get("X-Aiplex-Error-Code") != code) {
		t.Fatalf("expected %d %s, got %d %s", status, code, w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "private directory backend diagnostic") {
		t.Fatal("tenant failure exposed the private store diagnostic")
	}
}

func TestTenantSuspensionBlocksExecutionWithoutQuotaOrRequiredAccessPoint(t *testing.T) {
	for _, route := range tenantExecutionRoutes {
		t.Run(route.name, func(t *testing.T) {
			f := newTenantExecutionFixture(t, tenants.StatusSuspended)
			w := f.do(http.MethodPost, route.path, route.body, "Content-Type", "application/json")
			assertTenantExecutionDenied(t, w, http.StatusForbidden, tenants.CodeSuspended)
			if f.credentialCalls.Load() != 0 || len(f.upstreamCalls()) != 0 {
				t.Fatalf("suspended execution acquired credentials or dispatched: credentials=%d upstream=%d", f.credentialCalls.Load(), len(f.upstreamCalls()))
			}
		})
	}
}

func TestTenantActiveAllowsAPAndDirectExecution(t *testing.T) {
	for _, route := range tenantExecutionRoutes {
		t.Run(route.name, func(t *testing.T) {
			f := newTenantExecutionFixture(t, tenants.StatusActive)
			w := f.do(http.MethodPost, route.path, route.body, "Content-Type", "application/json")
			if w.Code != http.StatusOK || f.credentialCalls.Load() != 1 || len(f.upstreamCalls()) != 1 {
				t.Fatalf("active execution did not reach the same credential/provider path: status=%d credentials=%d upstream=%d body=%s", w.Code, f.credentialCalls.Load(), len(f.upstreamCalls()), w.Body.String())
			}
		})
	}
}

func TestTenantDirectoryFailureRefusesAdmission(t *testing.T) {
	for _, route := range tenantExecutionRoutes[:2] {
		t.Run(route.name, func(t *testing.T) {
			f := newTenantExecutionFixture(t, tenants.StatusActive)
			f.directory.fail.Store(true)
			w := f.do(http.MethodPost, route.path, route.body, "Content-Type", "application/json")
			assertTenantExecutionDenied(t, w, http.StatusServiceUnavailable, tenants.CodeUnavailable)
			if f.credentialCalls.Load() != 0 || len(f.upstreamCalls()) != 0 {
				t.Fatal("unavailable tenant directory allowed credential acquisition or dispatch")
			}
		})
	}
}

// The barrier runs within a request hook, after initial admission and before
// the model adapter acquires its upstream credential.
func holdTenantExecutionHook(t *testing.T, f *tenantExecutionFixture) (<-chan struct{}, func()) {
	t.Helper()
	entered, release := make(chan struct{}), make(chan struct{})
	var enterOnce, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	scanner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		enterOnce.Do(func() { close(entered) })
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"decision":"allow"}`))
	}))
	t.Cleanup(scanner.Close)
	t.Cleanup(unblock)
	cfg := f.h.Runtime.Config
	cfg.Network.AllowedOrigins = append(cfg.Network.AllowedOrigins, scanner.URL)
	runtime, err := connections.New(cfg, f.h.Runtime.Secrets)
	if err != nil {
		t.Fatal(err)
	}
	f.h.Runtime = runtime
	putHookPolicy(t, f.store, fmt.Sprintf(`{"id":"tenant-barrier","scope":{"kind":"tenant"},"hooks":[{"id":"inspect","type":"http","phases":["request"],"timeout_ms":10000,"http":{"endpoint":%q}}]}`, scanner.URL))
	return entered, unblock
}

func TestTenantChangesDuringRequestHookRefuseDispatch(t *testing.T) {
	for _, route := range tenantExecutionRoutes[:2] {
		for _, change := range []struct {
			name   string
			status int
			code   string
			apply  func(*testing.T, *tenantExecutionFixture)
		}{
			{"suspend", http.StatusForbidden, tenants.CodeSuspended, func(t *testing.T, f *tenantExecutionFixture) {
				putExecutionTenant(t, f.store, "tenant", tenants.StatusSuspended)
			}},
			{"suspend then reactivate", http.StatusConflict, tenants.CodeChanged, func(t *testing.T, f *tenantExecutionFixture) {
				putExecutionTenant(t, f.store, "tenant", tenants.StatusSuspended)
				putExecutionTenant(t, f.store, "tenant", tenants.StatusActive)
			}},
			{"directory unavailable", http.StatusServiceUnavailable, tenants.CodeUnavailable, func(_ *testing.T, f *tenantExecutionFixture) { f.directory.fail.Store(true) }},
		} {
			t.Run(route.name+"/"+change.name, func(t *testing.T) {
				f := newTenantExecutionFixture(t, tenants.StatusActive)
				entered, release := holdTenantExecutionHook(t, f)
				result := make(chan *httptest.ResponseRecorder, 1)
				go func() { result <- f.do(http.MethodPost, route.path, route.body, "Content-Type", "application/json") }()
				select {
				case <-entered:
				case <-time.After(5 * time.Second):
					t.Fatal("request did not enter the content hook")
				}
				change.apply(t, f)
				release()
				select {
				case w := <-result:
					assertTenantExecutionDenied(t, w, change.status, change.code)
				case <-time.After(5 * time.Second):
					t.Fatal("request did not finish after hook release")
				}
				if f.credentialCalls.Load() != 0 || len(f.upstreamCalls()) != 0 {
					t.Fatalf("changed tenant reached credentials or provider: credentials=%d upstream=%d", f.credentialCalls.Load(), len(f.upstreamCalls()))
				}
			})
		}
	}
}

func TestTenantSuspensionDuringCredentialAcquisitionRefusesDispatch(t *testing.T) {
	for _, index := range []int{1, 4, 6, 7} { // native model, tool call/list and agent
		route := tenantExecutionRoutes[index]
		t.Run(route.name, func(t *testing.T) {
			f := newTenantExecutionFixture(t, tenants.StatusActive)
			entered, release := make(chan struct{}), make(chan struct{})
			var enterOnce, releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			t.Cleanup(unblock)
			f.credentialMu.Lock()
			f.beforeCredential = func() {
				enterOnce.Do(func() { close(entered) })
				<-release
			}
			f.credentialMu.Unlock()
			result := make(chan *httptest.ResponseRecorder, 1)
			go func() { result <- f.do(http.MethodPost, route.path, route.body, "Content-Type", "application/json") }()
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("active request did not enter credential acquisition")
			}
			putExecutionTenant(t, f.store, "tenant", tenants.StatusSuspended)
			unblock()
			select {
			case w := <-result:
				assertTenantExecutionDenied(t, w, http.StatusForbidden, tenants.CodeSuspended)
			case <-time.After(5 * time.Second):
				t.Fatal("request did not finish after credentials returned")
			}
			if f.credentialCalls.Load() != 1 || len(f.upstreamCalls()) != 0 {
				t.Fatalf("suspension during credentials reached provider: credentials=%d upstream=%d", f.credentialCalls.Load(), len(f.upstreamCalls()))
			}
		})
	}
}

func TestTenantSuspensionBlocksSharedAgentChildExecution(t *testing.T) {
	env := newSharingTrustEnv(t)
	putExecutionTenant(t, env.store, "tenant-a", tenants.StatusActive)
	gate, err := tenants.NewGate(env.store, tenants.Config{HomeTenantID: "tenant-a", RequireRegistered: true})
	if err != nil {
		t.Fatal(err)
	}
	env.h.TenantGate = gate
	if env.h.Quota != nil || env.h.RequireAccessPoint {
		t.Fatal("shared-agent lifecycle must not depend on quota or required-access-point mode")
	}
	env.putAccessPoint(AccessPoint{ID: "agents", CallerKinds: []string{CallerUser}, Models: []AccessPointModel{{Name: "mock-gpt", SurfaceRef: "openai-surf", NativeModel: "mock-gpt"}}})
	env.asUser("alice", nil, nil, "llm:surface:openai-surf:*", "llm:model:mock-gpt")
	w := env.do(http.MethodPost, "/ap/agents/agents/shared", `{"id":"reviewer","version":"v1","visibility":"private","spec":{"name":"Reviewer","instructions":"Review code.","model":"mock-gpt"}}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create shared agent: %d %s", w.Code, w.Body.String())
	}
	w = env.do(http.MethodPost, "/ap/agents/agents/reviewer/invoke", `{"input":"Review this change."}`)
	if w.Code != http.StatusOK || len(env.mockLLM.Requests()) != 1 {
		t.Fatalf("active shared-agent child did not execute: %d %s", w.Code, w.Body.String())
	}
	putExecutionTenant(t, env.store, "tenant-a", tenants.StatusSuspended)
	for _, path := range []string{"/ap/agents/agents/reviewer/invoke", "/api/v1/a2a/shared/reviewer/invoke"} {
		w = env.do(http.MethodPost, path, `{"input":"Must not execute."}`)
		assertTenantExecutionDenied(t, w, http.StatusForbidden, tenants.CodeSuspended)
	}
	if len(env.mockLLM.Requests()) != 1 {
		t.Fatal("suspended shared-agent invocation dispatched a child model request")
	}
}

func TestTenantExecutionProofCannotCrossCallerTenantOrHandler(t *testing.T) {
	f := newTenantExecutionFixture(t, tenants.StatusActive)
	putExecutionTenant(t, f.store, "other", tenants.StatusActive)
	r := enforcementRequest(f.apFixture, http.MethodPost, tenantExecutionRoutes[1].path, tenantExecutionModelBody)
	admitted, err := f.h.prepareTenantExecution(r, "tenant")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.h.recheckTenantExecution(admitted, "tenant"); err != nil {
		t.Fatalf("original bound admission was refused: %v", err)
	}
	otherHandler := NewConnectedHandler(f.store, f.h.Runtime, f.h.Tenant, nil, true)
	otherHandler.TenantGate = f.h.TenantGate
	for _, test := range []struct {
		name   string
		h      *ConnectedHandler
		req    *http.Request
		tenant string
	}{
		{"different tenant", f.h, admitted, "other"},
		{"different principal", f.h, admitted.WithContext(context.WithValue(admitted.Context(), keyWIFIdentity, apUser("mallory"))), "tenant"},
		{"different actor", f.h, admitted.WithContext(context.WithValue(admitted.Context(), keyWIFIdentity, &models.WIFIdentity{PrincipalID: f.identity.PrincipalID, ActorID: "actor:other"})), "tenant"},
		{"different handler", otherHandler, admitted, "tenant"},
		{"no admission", f.h, r, "tenant"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var failure *execution.StatusError
			err := test.h.recheckTenantExecution(test.req, test.tenant)
			if !errors.As(err, &failure) || failure.Status != http.StatusForbidden || failure.Code != tenants.CodeRequired {
				t.Fatalf("mismatched execution proof must fail closed with TENANT_REQUIRED: %v", err)
			}
		})
	}
	if f.credentialCalls.Load() != 0 || len(f.upstreamCalls()) != 0 {
		t.Fatal("lifecycle proof validation performed upstream work")
	}
}

func TestTenantAuthorityFailureTerminatesAPToolDiscovery(t *testing.T) {
	for _, path := range []string{"/ap/ide/mcp/github", "/ap/ide/mcp"} {
		for _, change := range []struct {
			name, code string
			status     int
		}{
			{"suspend", tenants.CodeSuspended, http.StatusForbidden},
			{"suspend then reactivate", tenants.CodeChanged, http.StatusConflict},
			{"directory unavailable", tenants.CodeUnavailable, http.StatusServiceUnavailable},
			{"grants removed", "AUTHORIZATION_CHANGED", http.StatusForbidden},
			{"authority unavailable", "AUTHORIZATION_UNAVAILABLE", http.StatusServiceUnavailable},
		} {
			t.Run(path+"/"+change.name, func(t *testing.T) {
				f := newTenantExecutionFixture(t, tenants.StatusActive)
				var changed atomic.Bool
				f.h.ResolveAccess = func(context.Context, *models.WIFIdentity) (*models.ResolvedAccess, error) {
					if changed.Load() && change.name == "authority unavailable" {
						return nil, errors.New("private directory backend diagnostic")
					}
					access := *f.access
					if changed.Load() && change.name == "grants removed" {
						access.Scopes, access.Roles = nil, nil
					}
					return &access, nil
				}
				entered, release := make(chan struct{}), make(chan struct{})
				var enterOnce, releaseOnce sync.Once
				unblock := func() { releaseOnce.Do(func() { close(release) }) }
				t.Cleanup(unblock)
				f.credentialMu.Lock()
				f.beforeCredential = func() {
					enterOnce.Do(func() { close(entered) })
					<-release
				}
				f.credentialMu.Unlock()
				result := make(chan *httptest.ResponseRecorder, 1)
				go func() {
					result <- f.do(http.MethodPost, path, `{"jsonrpc":"2.0","id":"discovery","method":"tools/list"}`, "Content-Type", "application/json")
				}()
				select {
				case <-entered:
				case <-time.After(5 * time.Second):
					t.Fatal("active discovery did not enter credential acquisition")
				}
				switch change.name {
				case "suspend", "suspend then reactivate":
					putExecutionTenant(t, f.store, "tenant", tenants.StatusSuspended)
					if change.name == "suspend then reactivate" {
						putExecutionTenant(t, f.store, "tenant", tenants.StatusActive)
					}
				case "directory unavailable":
					f.directory.fail.Store(true)
				default:
					changed.Store(true)
				}
				unblock()
				select {
				case w := <-result:
					assertTenantExecutionDenied(t, w, change.status, change.code)
					var envelope struct {
						ID     string          `json:"id"`
						Error  json.RawMessage `json:"error"`
						Result json.RawMessage `json:"result"`
					}
					if json.Unmarshal(w.Body.Bytes(), &envelope) != nil || envelope.ID != "discovery" || len(envelope.Error) == 0 || len(envelope.Result) != 0 {
						t.Fatalf("global refusal did not retain the JSON-RPC id/error: %s", w.Body.String())
					}
				case <-time.After(5 * time.Second):
					t.Fatal("discovery did not finish after credentials returned")
				}
				if f.credentialCalls.Load() != 1 || len(f.upstreamCalls()) != 0 {
					t.Fatalf("global discovery refusal acquired more credentials or dispatched: credentials=%d upstream=%d", f.credentialCalls.Load(), len(f.upstreamCalls()))
				}
			})
		}
	}
	t.Run("aggregate discards already gathered entries", func(t *testing.T) {
		f := newTenantExecutionFixture(t, tenants.StatusActive)
		var suspend sync.Once
		f.h.ResolveAccess = func(context.Context, *models.WIFIdentity) (*models.ResolvedAccess, error) {
			if len(f.upstreamCalls()) > 0 {
				suspend.Do(func() { putExecutionTenant(t, f.store, "tenant", tenants.StatusSuspended) })
			}
			access := *f.access
			return &access, nil
		}
		w := f.do(http.MethodPost, "/ap/ide/mcp", `{"jsonrpc":"2.0","id":"discovery","method":"tools/list"}`, "Content-Type", "application/json")
		assertTenantExecutionDenied(t, w, http.StatusForbidden, tenants.CodeSuspended)
		if len(f.upstreamCalls()) != 1 || strings.Contains(w.Body.String(), "github__search") || strings.Contains(w.Body.String(), `"result"`) {
			t.Fatalf("aggregate leaked earlier entries or dispatched after suspension: calls=%d body=%s", len(f.upstreamCalls()), w.Body.String())
		}
	})
	for _, path := range []string{"/api/v1/mcp/connections/github/invoke", "/ap/ide/mcp/github", "/ap/ide/mcp"} {
		for _, unavailable := range []bool{false, true} {
			t.Run(fmt.Sprintf("initial authorization/%s/unavailable=%t", path, unavailable), func(t *testing.T) {
				f := newTenantExecutionFixture(t, tenants.StatusActive)
				signal := &tenantToolLookupSignal{Store: f.store}
				f.h.Store = signal
				f.h.ResolveAccess = func(context.Context, *models.WIFIdentity) (*models.ResolvedAccess, error) {
					access := *f.access
					if signal.seen.Load() {
						if unavailable {
							return nil, errors.New("private directory backend diagnostic")
						}
						access.Identity.PrincipalID = "rebound-principal"
					}
					return &access, nil
				}
				w := f.do(http.MethodPost, path, `{"jsonrpc":"2.0","id":"discovery","method":"tools/list"}`, "Content-Type", "application/json")
				status, code := http.StatusForbidden, "AUTHORIZATION_CHANGED"
				if unavailable {
					status, code = http.StatusServiceUnavailable, "AUTHORIZATION_UNAVAILABLE"
				}
				assertTenantExecutionDenied(t, w, status, code)
				if f.credentialCalls.Load() != 0 || len(f.upstreamCalls()) != 0 {
					t.Fatal("initial listing authority failure acquired credentials or dispatched")
				}
			})
		}
	}
}

func TestTenantAuthorityFailurePreservesToolCallStatus(t *testing.T) {
	for _, path := range []string{"/api/v1/mcp/connections/github/invoke", "/ap/ide/mcp/github"} {
		for _, unavailable := range []bool{false, true} {
			t.Run(fmt.Sprintf("initial authorization/%s/unavailable=%t", path, unavailable), func(t *testing.T) {
				f := newTenantExecutionFixture(t, tenants.StatusActive)
				signal := &tenantToolLookupSignal{Store: f.store}
				f.h.Store = signal
				f.h.ResolveAccess = func(context.Context, *models.WIFIdentity) (*models.ResolvedAccess, error) {
					access := *f.access
					if signal.seen.Load() {
						if unavailable {
							return nil, errors.New("private directory backend diagnostic")
						}
						access.Identity.PrincipalID = "rebound-principal"
					}
					return &access, nil
				}
				w := f.do(http.MethodPost, path, managedToolBody, "Content-Type", "application/json")
				status, code := http.StatusForbidden, "AUTHORIZATION_CHANGED"
				if unavailable {
					status, code = http.StatusServiceUnavailable, "AUTHORIZATION_UNAVAILABLE"
				}
				assertTenantExecutionDenied(t, w, status, code)
				if f.credentialCalls.Load() != 0 || len(f.upstreamCalls()) != 0 {
					t.Fatal("initial call authority failure acquired credentials or dispatched")
				}
			})
		}
	}
	for _, change := range []struct {
		name, code string
		status     int
	}{
		{"identity rebind", "AUTHORIZATION_CHANGED", http.StatusForbidden},
		{"authority unavailable", "AUTHORIZATION_UNAVAILABLE", http.StatusServiceUnavailable},
		{"tool grant removed", "TOOL_SCOPE_REVOKED", http.StatusForbidden},
	} {
		t.Run("dispatch authorization/"+change.name, func(t *testing.T) {
			f := newTenantExecutionFixture(t, tenants.StatusActive)
			var checksAfterCredential atomic.Int32
			f.h.ResolveAccess = func(context.Context, *models.WIFIdentity) (*models.ResolvedAccess, error) {
				access := *f.access
				// The common lifecycle/current-authority check succeeds. The
				// following operation-specific refresh observes the change;
				// it must retain a typed outage or identity error of its own.
				if f.credentialCalls.Load() != 0 && checksAfterCredential.Add(1) >= 2 {
					switch change.name {
					case "identity rebind":
						access.Identity.PrincipalID = "rebound-principal"
					case "authority unavailable":
						return nil, errors.New("private directory backend diagnostic")
					case "tool grant removed":
						access.Scopes = nil
					}
				}
				return &access, nil
			}
			w := f.do(http.MethodPost, "/api/v1/mcp/connections/github/invoke", managedToolBody, "Content-Type", "application/json")
			assertTenantExecutionDenied(t, w, change.status, change.code)
			if checksAfterCredential.Load() != 2 || f.credentialCalls.Load() != 1 || len(f.upstreamCalls()) != 0 {
				t.Fatalf("dispatch authority failure missed its boundary: checks=%d credentials=%d upstream=%d", checksAfterCredential.Load(), f.credentialCalls.Load(), len(f.upstreamCalls()))
			}
		})
	}
}
