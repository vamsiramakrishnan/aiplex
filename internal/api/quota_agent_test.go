package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func protectedAgentFixture(t *testing.T, server *httptest.Server) (*ConnectedHandler, *QuotaHost, cloudagents.Connection, func(string) *http.Request) {
	t.Helper()
	return protectedAgentFixtureWithStore(t, server, quotaplex.NewMemoryStore())
}

func protectedAgentFixtureWithStore(t *testing.T, server *httptest.Server, quota quotaplex.Store) (*ConnectedHandler, *QuotaHost, cloudagents.Connection, func(string) *http.Request) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	policy := quotaplex.Policy{Version: quotaplex.Version, TenantID: "tenant", ID: "agent-policy", Revision: 1, EffectiveAt: now.Add(-time.Hour), Meters: map[string]quotaplex.Meter{"requests": {ID: "requests", Unit: "requests"}}, Accounts: []quotaplex.Account{{ID: "team", TenantWide: true}}, Budgets: []quotaplex.BudgetRule{{ID: "agent-requests", Scope: quotaplex.Scope{Kind: "account", ID: "team"}, MeterID: "requests", Limit: 1, Period: quotaplex.Period{Kind: "fixed", Start: now.Add(-time.Hour), End: now.Add(time.Hour)}}}, Concurrency: []quotaplex.ConcurrencyRule{{ID: "active", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 1}}}
	host, e := NewQuotaHost(context.Background(), QuotaHostConfig{Tenants: []QuotaTenantConfig{{Policy: policy, Activate: true}}, Bindings: []QuotaBinding{{ID: "agent-query", TenantID: "tenant", Plane: "a2aplex", ResourceID: "surface", OperationID: "stream-query", Provider: string(cloudagents.GoogleRuntime), Profile: "request-count", FundingAccountID: "team", Meters: map[string]string{"requests": "requests"}}}}, quota, func() time.Time { return now }, nil, nil)
	if e != nil {
		t.Fatal(e)
	}
	network := endpointpolicy.Config{AllowedOrigins: []string{server.URL}, AllowLoopback: true, TLSConfig: server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()}
	runtime, e := connections.New(connections.Config{Network: network, Identities: []connections.Identity{{ID: "agent-server", TenantID: "tenant", Type: "bearer-env", TokenEnv: "QUOTA_AGENT_TOKEN", AllowedOrigins: []string{server.URL}}}}, nil)
	if e != nil {
		t.Fatal(e)
	}
	store := resources.NewMemoryStore()
	connection := cloudagents.Connection{ID: "surface", TenantID: "tenant", Provider: cloudagents.GoogleRuntime, Endpoint: server.URL, ResourceID: "projects/project/locations/global/reasoningEngines/runtime", IdentityRef: "agent-server", GovernanceMode: "invocation"}
	cohesionRecord(t, store, "agent-connection", "surface", connection)
	h := NewConnectedHandler(store, runtime, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
	h.Quota = host
	identity := models.WIFIdentity{PrincipalID: auth.CanonicalPrincipalID("https://identity.example", "people", "subject"), Subject: "subject", Provider: "https://identity.example", PoolID: "people", IsWorkforce: true, VerifiedEvidence: &models.IdentityEvidence{Issuer: "https://identity.example", PoolID: "people", Subject: "subject", IssuedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour), LifetimeValid: true, GroupsPresent: true, GroupsValid: true, Groups: []string{}}}
	scope := "a2a:agent:surface:stream-query"
	h.ResolveAccess = func(context.Context, *models.WIFIdentity) (*models.ResolvedAccess, error) {
		return &models.ResolvedAccess{Identity: identity, Scopes: []string{scope}}, nil
	}
	request := func(key string) *http.Request {
		r := trustedConnectedRequest("/api/v1/a2a/connections/surface/invoke", `{"operation":"stream-query","payload":{"input":"hello"}}`, []string{scope})
		ctx := context.WithValue(r.Context(), keyWIFIdentity, &identity)
		ctx = context.WithValue(ctx, keyWIFAccess, &models.ResolvedAccess{Identity: identity, Scopes: []string{scope}})
		r = r.WithContext(ctx)
		r.Header.Set("Idempotency-Key", key)
		r.Header.Set("Content-Type", "application/json")
		return r
	}
	return h, host, connection, request
}
func TestManagedNativeAgentRequestBudgetSettlesOnceAndBlocksDispatch(t *testing.T) {
	var calls atomic.Int32
	native := "data: {\"native\":true}\n\n"
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer native-agent-token" {
			t.Error("wrong native identity")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, native)
	}))
	defer server.Close()
	t.Setenv("QUOTA_AGENT_TOKEN", "native-agent-token")
	h, host, _, request := protectedAgentFixture(t, server)
	w := httptest.NewRecorder()
	h.InvokeAgent(w, request("first"))
	if w.Code != 200 || w.Body.String() != native || calls.Load() != 1 {
		t.Fatal(w.Code, w.Body.String(), calls.Load())
	}
	attempt, e := host.Engines()["tenant"].GetAttempt(context.Background(), "tenant", w.Header().Get("X-Aiplex-Attempt-ID"))
	if e != nil || attempt.Decision.State != "settled" || attempt.Actual["requests"] != 1 {
		t.Fatal("native HTTP exchange did not settle", attempt, e)
	}
	t.Setenv("QUOTA_AGENT_TOKEN", "")
	for _, key := range []string{"second", "first"} {
		w = httptest.NewRecorder()
		h.InvokeAgent(w, request(key))
		if (key == "second" && w.Code != 429) || (key == "first" && w.Code != 409) || calls.Load() != 1 {
			t.Fatal("denied/replayed native invocation acquired credentials or dispatched", key, w.Code, w.Body.String(), calls.Load())
		}
	}
}
func TestManagedNativeAgentTruncatedHTTPRetainsUnknownHold(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: partial\n\n")
		w.(http.Flusher).Flush()
		connection, _, e := w.(http.Hijacker).Hijack()
		if e != nil {
			t.Error(e)
			return
		}
		connection.Close()
	}))
	defer server.Close()
	t.Setenv("QUOTA_AGENT_TOKEN", "native-agent-token")
	h, host, _, request := protectedAgentFixture(t, server)
	w := httptest.NewRecorder()
	h.InvokeAgent(w, request("truncated"))
	attempt, e := host.Engines()["tenant"].GetAttempt(context.Background(), "tenant", w.Header().Get("X-Aiplex-Attempt-ID"))
	if e != nil || attempt.Decision.State != "unknown" || len(attempt.Actual) != 0 {
		t.Fatal("truncated HTTP exchange fabricated final usage", attempt, e)
	}
	balance, e := host.Engines()["tenant"].BudgetBalance(context.Background(), "tenant", attempt.Plan.Budgets[0].Key)
	if e != nil || balance.Held != 1 || balance.Consumed != 0 {
		t.Fatal("uncertain exchange refunded exposure", balance, e)
	}
	w = httptest.NewRecorder()
	h.InvokeAgent(w, request("next"))
	if w.Code != 429 || calls.Load() != 1 {
		t.Fatal("unknown hold allowed another invocation", w.Code, calls.Load())
	}
}
func TestManagedNativeAgentRechecksSavedTargetBeforeDispatch(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer server.Close()
	t.Setenv("QUOTA_AGENT_TOKEN", "native-agent-token")
	h, host, c, request := protectedAgentFixture(t, server)
	original := h.ResolveAccess
	checks := 0
	h.ResolveAccess = func(ctx context.Context, identity *models.WIFIdentity) (*models.ResolvedAccess, error) {
		checks++
		if checks == 2 {
			c.ResourceID = "projects/project/locations/global/reasoningEngines/changed"
			raw, _ := json.Marshal(c)
			if _, e := h.Store.Put(ctx, resources.Record{TenantID: "tenant", Kind: "agent-connection", ID: "surface", Spec: raw}, 1); e != nil {
				t.Error(e)
			}
		}
		return original(ctx, identity)
	}
	w := httptest.NewRecorder()
	h.InvokeAgent(w, request("changed"))
	if w.Code != 403 || calls.Load() != 0 {
		t.Fatal("changed agent target reached provider", w.Code, w.Body.String(), calls.Load())
	}
	attempt, e := host.Engines()["tenant"].GetAttempt(context.Background(), "tenant", w.Header().Get("X-Aiplex-Attempt-ID"))
	if e != nil || attempt.Decision.State != "aborted" {
		t.Fatal("undispatched changed target hold remained", attempt, e)
	}
}

// After a failed settlement an agent's own error still reaches the caller and the
// ledger. An answer that has not begun is refused, and nobody should repeat the call:
// the agent has run.
func TestNativeAgentAnswerWithoutSettlement(t *testing.T) {
	for _, test := range []struct {
		name, body   string // of the agent
		answered     int
		status       int // for the caller
		retry, class string
	}{
		{"error", "the agent's own words", 500, 500, "", "upstream_error"},
		{"no content", "", 204, 503, "false", "quota_usage_unacknowledged"},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := &busyQuotaStore{Store: quotaplex.NewMemoryStore()}
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				store.busy.Store(true)
				w.WriteHeader(test.answered)
				_, _ = io.WriteString(w, test.body)
			}))
			defer server.Close()
			t.Setenv("QUOTA_AGENT_TOKEN", "native-agent-token")
			h, _, _, request := protectedAgentFixtureWithStore(t, server, store)
			records := attachLedger(t, h)
			failures := LeaseFinishFailures()

			w := httptest.NewRecorder()
			h.InvokeAgent(w, request("first"))
			if w.Code != test.status || w.Header().Get("X-Should-Retry") != test.retry || !strings.Contains(w.Body.String(), test.body) {
				t.Fatalf("%d %v %s", w.Code, w.Header(), w.Body)
			}
			if record := onlyRecord(t, records()); record.ErrorClass != test.class || LeaseFinishFailures() == failures {
				t.Fatalf("ledger class %q, %d settlements counted as failed", record.ErrorClass, LeaseFinishFailures()-failures)
			}
		})
	}
}

// fewReports is a quota store that takes the usage reports of so many calls.
type fewReports struct {
	quotaplex.Store
	left int
}

type fewReportsTx struct {
	quotaplex.Tx
	store *fewReports
}

func (s *fewReports) Update(ctx context.Context, tenant string, fn func(quotaplex.Tx) error) error {
	return s.Store.Update(ctx, tenant, func(tx quotaplex.Tx) error { return fn(fewReportsTx{tx, s}) })
}

func (tx fewReportsTx) Create(kind, id string, value any) error {
	if kind == "terminal-evidence" {
		if tx.store.left == 0 {
			return errors.New("no further report")
		}
		tx.store.left--
	}
	return tx.Tx.Create(kind, id, value)
}

// sharedAgentWithReports is a sharedAgent under a request budget. The quota store takes
// the usage reports of so many calls.
func sharedAgentWithReports(t *testing.T, spec string, answered, reports int) *sharingTrustEnv {
	t.Helper()
	env := sharedAgent(t, spec, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(answered)
		_, _ = io.WriteString(w, `{"id":"1","model":"mock-gpt","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}]}`)
	})
	host := attachQuotaAndBudgetsToSharingEnv(t, env, apQuotaNow, budgets.Budget{
		ID: "agent-calls", Limit: budgets.Limit{Amount: "9", Unit: budgets.UnitRequests},
		Window: budgets.Window{Kind: "rolling", Hours: 1}, Members: budgets.Members{Providers: []string{"aiplex-agent"}},
	})
	asVerifiedQuotaUser(env, apQuotaNow, "alice", nil, []string{"eng"}, "a2a:agent:helper:*", "llm:surface:*", "llm:model:*")
	// The credential expires an hour after apQuotaNow, which is the start of
	// the hour the package began in: judge it at that time, not by the wall
	// clock, or a run that crosses the next hour finds it expired.
	env.h.authorizationClock = func() time.Time { return apQuotaNow }
	tenant := host.tenants["tenant-a"]
	var err error
	if tenant.engine, err = quotaplex.NewEngine(tenant.policy, &fewReports{Store: host.store, left: reports}, host.clock); err != nil {
		t.Fatal(err)
	}
	host.tenants["tenant-a"] = tenant
	return env
}

// A shared agent settles its own call after the call of its child. If its settlement
// fails, an answer is refused, and nobody should repeat the call: the child has run. A
// failure of the child stays what it was.
func TestSharedAgentWithoutSettlement(t *testing.T) {
	for _, agent := range sharedAgentKinds {
		for _, test := range []struct {
			answered, status   int // by the child, and by the agent
			code, retry, class string
		}{
			{200, 503, "QUOTA_USAGE_UNACKNOWLEDGED", "false", "quota_usage_unacknowledged"},
			{500, 500, "", "", agent.name + "_invocation_failed"},
		} {
			t.Run(fmt.Sprintf("%s/%d", agent.name, test.answered), func(t *testing.T) {
				env := sharedAgentWithReports(t, agent.spec, test.answered, 1)
				w := env.do(http.MethodPost, "/ap/team-ap/agents/outer/invoke", agent.input)
				if w.Code != test.status || w.Header().Get("X-Aiplex-Error-Code") != test.code || w.Header().Get("X-Should-Retry") != test.retry {
					t.Fatalf("%d %v %s", w.Code, w.Header(), w.Body)
				}
				env.h.Ledger.Flush()
				page, err := env.ledger.List(t.Context(), "tenant-a", usageledger.Query{Filter: usageledger.Filter{ResourceID: "outer"}, Limit: 10})
				if err != nil || len(page.Records) != 1 || page.Records[0].ErrorClass != test.class {
					t.Fatalf("%v, ledger %+v", err, page.Records)
				}
			})
		}
	}
}

// The same holds for an agent whose children are agents. The quota store takes the
// reports of the child and of its model.
func TestManagedDelegationWithoutSettlement(t *testing.T) {
	for _, test := range []struct {
		answered, status   int // by the child's model, and by the agent
		code, retry, class string
	}{
		{200, 503, "QUOTA_USAGE_UNACKNOWLEDGED", "false", "quota_usage_unacknowledged"},
		{500, 500, "DELEGATION_FAILED", "", "child_invocation_failed"},
	} {
		t.Run(strconv.Itoa(test.answered), func(t *testing.T) {
			env := sharedAgentWithReports(t, `"model": "mock-gpt"`, test.answered, 2)
			var child SharedAgentView
			if w := env.do(http.MethodGet, "/ap/team-ap/agents/shared/outer", ""); w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &child) != nil {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			lead, _ := json.Marshal(map[string]any{"id": "lead", "spec": agentplex.AgentSpec{Name: "Lead", Delegation: &agentplex.Delegation{
				Children: []agentplex.AgentPin{{AgentID: "outer", Digest: child.LatestDigest}},
			}}})
			if w := env.do(http.MethodPost, "/ap/team-ap/agents/shared", string(lead)); w.Code != 201 {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			w := env.do(http.MethodPost, "/ap/team-ap/agents/lead/invoke", `{"input":"hi"}`)
			if w.Code != test.status || w.Header().Get("X-Aiplex-Error-Code") != test.code || w.Header().Get("X-Should-Retry") != test.retry {
				t.Fatalf("%d %v %s", w.Code, w.Header(), w.Body)
			}
			env.h.Ledger.Flush()
			page, err := env.ledger.List(t.Context(), "tenant-a", usageledger.Query{Filter: usageledger.Filter{ResourceID: "lead"}, Limit: 10})
			if err != nil || len(page.Records) != 1 || page.Records[0].ErrorClass != test.class {
				t.Fatalf("%v, ledger %+v", err, page.Records)
			}
		})
	}
}
