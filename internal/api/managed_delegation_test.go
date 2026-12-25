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
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/hooks"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestManagedDelegationPreservesOnlyLocalNativeBudgetRefusal(t *testing.T) {
	const code = "QUOTA_BUDGET_EXHAUSTED"
	const message = `budget "Developer model spend" (developer-models) is exhausted`
	r, cancel := startDelegation(httptest.NewRequest(http.MethodPost, "/", nil), time.Now(), "root")
	defer cancel()
	for _, tc := range []struct {
		name, marker, wantCode, wantMessage string
	}{
		{"local", code, code, message},
		{"provider", "", "DELEGATION_FAILED", "A managed child did not return a verified result."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := nativeErrorBodyWithTopUp(WireOpenAIChat, http.StatusTooManyRequests, code, message, "")
			headers := http.Header{"Content-Type": {"application/json"}}
			if tc.marker != "" {
				errorcode.Set(headers, tc.marker)
			}
			w := httptest.NewRecorder()
			writeDelegationFailure(w, r, http.StatusTooManyRequests, headers, body, nil)
			var failure models.APIError
			if err := json.Unmarshal(w.Body.Bytes(), &failure); err != nil || w.Code != http.StatusTooManyRequests ||
				failure.Code != tc.wantCode || failure.Message != tc.wantMessage || failure.RequestID != "root" {
				t.Fatalf("delegation refusal: %d %s (%v)", w.Code, w.Body.String(), err)
			}
		})
	}
}

// The caller of a delegation learns from the failed child whether a repeat can run
// twice. Children that completed would run again in any case.
func TestManagedDelegationReportsUpstreamFailureOfChild(t *testing.T) {
	r, cancel := startDelegation(httptest.NewRequest(http.MethodPost, "/", nil), time.Unix(1_800_000_000, 0), "root")
	defer cancel()
	completed := []agentplex.ChildInvocation{{RequestID: "child-1"}}
	for _, test := range []struct {
		name      string
		failure   execution.UpstreamError
		completed []agentplex.ChildInvocation
		retry     string
	}{
		{"may have run", execution.UpstreamError{Phase: execution.PhaseHeaders, TimedOut: true}, nil, "false"},
		{"not sent", execution.UpstreamError{Phase: execution.PhaseConnect, NotSent: true}, nil, "true"},
		{"not sent after a completed child", execution.UpstreamError{Phase: execution.PhaseConnect, NotSent: true}, completed, "false"},
	} {
		t.Run(test.name, func(t *testing.T) {
			refusal := test.failure.Refusal()
			child := httptest.NewRecorder()
			child.Header().Set("X-Should-Retry", refusal.Headers["X-Should-Retry"])
			refuseNative(child, WireOpenAIChat, refusal.Status, refusal.Code, refusal.Message)

			w := httptest.NewRecorder()
			writeDelegationFailure(w, r, child.Code, child.Header(), child.Body.Bytes(), test.completed)
			var failure models.APIError
			if err := json.Unmarshal(w.Body.Bytes(), &failure); err != nil || w.Code != refusal.Status || failure.Code != refusal.Code || failure.Message != refusal.Message {
				t.Fatalf("%d %s (%v)", w.Code, w.Body, err)
			}
			if got := w.Header().Get("X-Should-Retry"); got != test.retry {
				t.Fatalf("X-Should-Retry = %q", got)
			}
		})
	}
}

func TestManagedDelegationPinnedChildrenAndPartialFailure(t *testing.T) {
	env := newSharingTrustEnv(t)
	env.putAccessPoint(AccessPoint{ID: "agents", CallerKinds: []string{CallerUser}, Models: []AccessPointModel{{Name: "mock-gpt", SurfaceRef: "openai-surf", NativeModel: "mock-gpt"}}})
	scopes := []string{"llm:surface:openai-surf:*", "llm:model:mock-gpt"}
	alice := env.asUser("alice", nil, nil, scopes...)
	create := func(id, visibility string, spec agentplex.AgentSpec) agentplex.AgentPin {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"id": id, "visibility": visibility, "spec": spec})
		w := env.do(http.MethodPost, "/ap/agents/agents/shared", string(raw))
		if w.Code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", id, w.Code, w.Body.String())
		}
		var ag SharedAgentView
		if err := json.Unmarshal(w.Body.Bytes(), &ag); err != nil {
			t.Fatal(err)
		}
		return agentplex.AgentPin{AgentID: id, Digest: ag.LatestDigest}
	}
	leaf := create("leaf", "tenant", agentplex.AgentSpec{Name: "Leaf", Model: "mock-gpt"})
	private := create("private", "private", agentplex.AgentSpec{Name: "Private", Model: "mock-gpt"})
	makeGroup := func(id string, pins ...agentplex.AgentPin) agentplex.AgentPin {
		return create(id, "tenant", agentplex.AgentSpec{Name: id, Delegation: &agentplex.Delegation{Children: pins}})
	}
	nested := makeGroup("nested", leaf)
	root := makeGroup("root", nested, private)
	invoke := func(id string) *SharedAgentInvokeResponse {
		t.Helper()
		w := env.do(http.MethodPost, "/ap/agents/agents/"+id+"/invoke", `{"input":"Review this."}`)
		if w.Code != http.StatusOK {
			t.Fatalf("invoke %s: %d %s", id, w.Code, w.Body.String())
		}
		var out SharedAgentInvokeResponse
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return &out
	}
	out := invoke(root.AgentID)
	if len(env.mockLLM.Requests()) != 2 || len(out.Children) != 2 || out.Children[0].AgentPin != nested || out.Children[1].AgentPin != private || out.RootRequestID != out.RequestID || !strings.HasPrefix(out.DelegationRunID, "run-") {
		t.Fatalf("unexpected execution: %+v", out)
	}
	page, err := env.ledger.List(context.Background(), "tenant-a", usageledger.Query{Filter: usageledger.Filter{ParentRequestID: out.Children[0].RequestID}})
	if err != nil || len(page.Records) != 1 || page.Records[0].ResourceID != leaf.AgentID || page.Records[0].DelegationRunID != out.DelegationRunID || page.Records[0].RootRequestID != out.RequestID {
		t.Fatalf("missing grandchild lineage: %+v %v", page, err)
	}
	// The published explanation must join the real agent and nested provider
	// records, rather than depending on caller-supplied lineage metadata.
	usage := NewUsageHandler(env.ledger, env.h.Tenant, false)
	explain := chi.NewRouter()
	explain.Get("/usage/requests/{id}/explanation", usage.ExplainRequest)
	read := func(subject string) usageledger.Explanation {
		t.Helper()
		raw := usageGet(t, explain.ServeHTTP, "/usage/requests/"+out.RequestID+"/explanation", viewerAccess(subject), 200)
		var view usageledger.Explanation
		if err := json.Unmarshal(raw, &view); err != nil {
			t.Fatal(err)
		}
		return view
	}
	view := read(alice.PrincipalID)
	planes := map[string]int{}
	for _, e := range view.Exchanges {
		if e.RootRequestID != out.RequestID || e.DelegationRunID != out.DelegationRunID {
			t.Fatalf("lost verified run lineage %+v", e)
		}
		planes[e.Plane]++
	}
	if view.Truncated || planes[usageledger.PlaneA2A] != 4 || planes[usageledger.PlaneLLM] != 2 {
		t.Fatalf("incomplete managed run tree %+v", view)
	}

	// Running this parent as Bob cannot convey Alice's right to the private child.
	// Its first sibling has already completed and must not execute a second time.
	bob := env.asUser("bob", nil, nil, scopes...)
	if foreign := read(bob.PrincipalID); len(foreign.Exchanges) != 0 {
		t.Fatalf("foreign caller gained visibility %+v", foreign)
	}
	w := env.do(http.MethodPost, "/ap/agents/agents/root/invoke", `{"input":"Review this."}`)
	if w.Code != 403 || len(env.mockLLM.Requests()) != 3 || !strings.Contains(w.Body.String(), "DELEGATION_DENIED") {
		t.Fatalf("later-child refusal: %d %s", w.Code, w.Body.String())
	}
	page, err = env.ledger.List(context.Background(), "tenant-a", usageledger.Query{Filter: usageledger.Filter{ResourceID: root.AgentID}, Limit: 1})
	if err != nil || len(page.Records) != 1 || page.Records[0].Status != usageledger.StatusDenied || countedBy220(page.Records[0]) {
		t.Fatalf("record of the refusal: %+v %v", page, err)
	}
	var partial struct {
		RequestID string `json:"request_id"`
		Details   struct {
			RootRequestID string                      `json:"root_request_id"`
			Completed     []agentplex.ChildInvocation `json:"completed_children"`
		} `json:"details"`
	}
	if err = json.Unmarshal(w.Body.Bytes(), &partial); err != nil || len(partial.Details.Completed) != 1 || partial.Details.Completed[0].AgentID != nested.AgentID || partial.Details.RootRequestID != partial.RequestID || partial.RequestID != w.Header().Get(AccessPointRequestIDHeader) {
		t.Fatalf("cannot recover exact prior work: %s", w.Body.String())
	}
	w = env.do(http.MethodPost, "/api/v1/a2a/shared/root/invoke", `{"input":"Review this.","access_point_id":"agents"}`)
	if w.Code != 403 || len(env.mockLLM.Requests()) != 3 {
		t.Fatalf("direct route created an unenforced run: %d", w.Code)
	}
	raw, _ := json.Marshal(map[string]any{"id": "unpublishable", "spec": agentplex.AgentSpec{Name: "test", Delegation: &agentplex.Delegation{Children: []agentplex.AgentPin{private}}}})
	w = env.do(http.MethodPost, "/ap/agents/agents/shared", string(raw))
	if w.Code != 403 {
		t.Fatalf("publishing a private child: %d %s", w.Code, w.Body.String())
	}

	t.Run("revocation between siblings", func(t *testing.T) {
		env.asUser("alice", nil, nil, scopes...)
		visible := makeGroup("revocable", nested, leaf)
		env.asUser("bob", nil, nil, scopes...)
		before := len(env.mockLLM.Requests())
		prev := env.h.ResolveAccess
		t.Cleanup(func() { env.h.ResolveAccess = prev })
		var once sync.Once
		env.h.ResolveAccess = func(ctx context.Context, _ *models.WIFIdentity) (*models.ResolvedAccess, error) {
			if len(env.mockLLM.Requests()) > before {
				once.Do(func() {
					rec, gErr := env.store.Get(context.Background(), "tenant-a", agentplex.KindSharedAgent, visible.AgentID)
					if gErr != nil {
						t.Fatal(gErr)
					}
					var fields map[string]json.RawMessage
					if jErr := json.Unmarshal(rec.Spec, &fields); jErr != nil {
						t.Fatal(jErr)
					}
					fields["visibility"] = json.RawMessage(`"private"`)
					body, jErr := json.Marshal(fields)
					if jErr != nil {
						t.Fatal(jErr)
					}
					_, e := env.store.Put(context.Background(), resources.Record{TenantID: rec.TenantID, Kind: rec.Kind, ID: rec.ID, Spec: body}, rec.Revision)
					if e != nil {
						t.Fatal(e)
					}
				})
			}
			return GetWIFAccess(ctx), nil
		}
		w := env.do(http.MethodPost, "/ap/agents/agents/revocable/invoke", `{"input":"stop after revocation"}`)
		if w.Code != 403 || !strings.Contains(w.Body.String(), "DELEGATION_DENIED") || len(env.mockLLM.Requests()) != before+1 {
			t.Fatalf("dispatch after revocation: status=%d calls=%d %s", w.Code, len(env.mockLLM.Requests())-before, w.Body.String())
		}
	})

	t.Run("root-wide fanout bound", func(t *testing.T) {
		env.asUser("alice", nil, nil, scopes...)
		var leaves, branches []agentplex.AgentPin
		for i := range agentplex.MaxDelegateChildren {
			name := fmt.Sprintf("leaf-%d", i)
			leaves = append(leaves, create(name, "private", agentplex.AgentSpec{Name: name, Model: "mock-gpt"}))
		}
		for i := range agentplex.MaxDelegateChildren {
			branches = append(branches, makeGroup(fmt.Sprintf("branch-%d", i), leaves...))
		}
		makeGroup("wide", branches...)
		before := len(env.mockLLM.Requests())
		w := env.do(http.MethodPost, "/ap/agents/agents/wide/invoke", `{"input":"bounded"}`)
		// Three branches and their twelve leaves consume fifteen slots. The
		// fourth branch receives the last slot and cannot start a leaf.
		if w.Code != 403 || !strings.Contains(w.Body.String(), "DELEGATION_LIMIT") || len(env.mockLLM.Requests()) != before+12 {
			t.Fatalf("total descendant bound: %d %d %s", w.Code, len(env.mockLLM.Requests())-before, w.Body.String())
		}
	})
}

func TestManagedDelegationDepthAndCostAvailability(t *testing.T) {
	env := newSharingTrustEnv(t)
	env.putAccessPoint(AccessPoint{ID: "agents", CallerKinds: []string{CallerUser}, Models: []AccessPointModel{{Name: "mock-gpt", SurfaceRef: "openai-surf", NativeModel: "mock-gpt"}}})
	env.asUser("alice", nil, nil, "llm:surface:openai-surf:*", "llm:model:mock-gpt")
	spec := agentplex.AgentSpec{Model: "mock-gpt"}
	for i := 0; i <= maxDelegationDepth+1; i++ {
		id := fmt.Sprintf("tier-%d", i)
		spec.Name = id
		raw, _ := json.Marshal(map[string]any{"id": id, "spec": spec})
		w := env.do(http.MethodPost, "/ap/agents/agents/shared", string(raw))
		if w.Code != 201 {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
		var view SharedAgentView
		if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
			t.Fatal(err)
		}
		spec = agentplex.AgentSpec{Delegation: &agentplex.Delegation{Children: []agentplex.AgentPin{{AgentID: id, Digest: view.LatestDigest}}}}
	}
	w := env.do(http.MethodPost, fmt.Sprintf("/ap/agents/agents/tier-%d/invoke", maxDelegationDepth+1), `{"input":"test"}`)
	if w.Code != 403 || !strings.Contains(w.Body.String(), "DELEGATION_LIMIT") || len(env.mockLLM.Requests()) != 0 {
		t.Fatalf("depth bound: %d %s", w.Code, w.Body.String())
	}
	spec.Delegation.MaxCostUSD = "1.00"
	spec.Name = "guarded"
	raw, _ := json.Marshal(map[string]any{"id": "guarded", "spec": spec})
	w = env.do(http.MethodPost, "/ap/agents/agents/shared", string(raw))
	if w.Code != 201 {
		t.Fatal(w.Body.String())
	}
	w = env.do(http.MethodPost, "/ap/agents/agents/guarded/invoke", `{"input":"test"}`)
	if w.Code != 503 || !strings.Contains(w.Body.String(), "QUOTA_UNAVAILABLE") || len(env.mockLLM.Requests()) != 0 {
		t.Fatalf("unguarded cost: %d %s", w.Code, w.Body.String())
	}
}

func TestManagedDelegationRootAndTenantCompeteInOneAdmission(t *testing.T) {
	for _, tc := range []struct{ name, root, tenant string }{{"root", ".001", ".010"}, {"tenant", ".010", ".001"}} {
		t.Run(tc.name, func(t *testing.T) {
			tenantBudget := costBudget("tenant-cost", "Cost", "0"+tc.tenant, "deny", "engineering")
			f := budgetHostNew(t, tenantBudget)
			identity := quotaHostTestIdentity(t, f.now, func(c map[string]any) { c["groups"] = []any{"engineering"} })
			first, _ := quotaHostTestInvocation(identity, "root", `{}`)
			r, cancel := startDelegation(first, f.now, "req-example")
			defer cancel()
			g := &delegationGrant{run: delegationFrom(r.Context()).run, amountUSD: "0" + tc.root, drawID: "delegation/root-attempt"}
			type result struct {
				lease execution.Lease
				err   error
			}
			results := make(chan result, 2)
			var workers sync.WaitGroup
			for _, key := range []string{"sibling-one", "sibling-two"} {
				workers.Add(1)
				go func() {
					defer workers.Done()
					rr, in := quotaHostTestInvocation(identity, key, `{}`)
					rr = rr.WithContext(context.WithValue(rr.Context(), managedDelegationKey{}, g))
					l, err := f.host.Prepare(rr.Context(), rr, in)
					results <- result{l, err}
				}()
			}
			workers.Wait()
			close(results)
			wins, denied := 0, 0
			var admitted execution.Lease
			for x := range results {
				if x.err == nil {
					wins++
					admitted = x.lease
					continue
				}
				var e *execution.StatusError
				if !errors.As(x.err, &e) || e.Code != "QUOTA_BUDGET_EXHAUSTED" {
					t.Fatal(x.err)
				}
				denied++
			}
			if wins != 1 || denied != 1 {
				t.Fatalf("wins=%d refusals=%d", wins, denied)
			}
			info, err := f.host.Engines()["tenant"].GetAttempt(context.Background(), "tenant", quotaHostTestAttempt(t, admitted))
			if err != nil || len(info.Demand.Budgets) != 2 {
				t.Fatalf("missing joint admission: %+v %v", info, err)
			}
			draws, err := g.costDraws(QuotaInvocation{Plane: usageledger.PlaneLLM}, f.host.Engines()["tenant"].PolicyMeters())
			if err != nil {
				t.Fatal(err)
			}
			bal, err := f.host.Engines()["tenant"].DrawBalance(context.Background(), "tenant", draws[0], f.now)
			if err != nil || bal.Held != 1000 || f.balance(t, tenantBudget).Held != 1000 {
				t.Fatalf("holds disagree: %+v %v", bal, err)
			}
			if err = admitted.BeforeDispatch(context.Background()); err != nil {
				t.Fatal(err)
			}
			if err = admitted.Finish(context.Background(), execution.Result{Err: errors.New("delivery lost")}); !errors.Is(err, quotaplex.ErrTerminalEvidenceRequired) {
				t.Fatal(err)
			}
			bal, err = f.host.Engines()["tenant"].DrawBalance(context.Background(), "tenant", draws[0], f.now)
			if err != nil || bal.Held != 1000 || f.balance(t, tenantBudget).Held != 1000 {
				t.Fatalf("unknown dispatch released a hold: %+v %v", bal, err)
			}
			if _, err = g.costDraws(QuotaInvocation{Plane: usageledger.PlaneA2A, Target: quotaplex.Target{Provider: "remote"}}, nil); err == nil {
				t.Fatal("opaque remote agent accepted")
			}
		})
	}
}

func TestManagedDelegationDollarCeilingAcrossProviderCalls(t *testing.T) {
	env := newSharingTrustEnv(t)
	now := time.Now().UTC().Truncate(time.Second)
	teamBudget := budgets.Budget{
		ID:      "engineering",
		Members: budgets.Members{Groups: []quotaplex.GroupRef{{Source: auth.MembershipSource(apIssuer, "people"), ID: "eng"}}},
		Windows: []budgets.WindowSpec{
			{ID: "daily", Limit: budgets.Limit{Amount: "5", Unit: budgets.UnitCost, Currency: "USD"}, Window: budgets.Window{Kind: budgets.WindowCalendar, Unit: "day", TimeZone: "Asia/Seoul"}},
			{ID: "monthly", Limit: budgets.Limit{Amount: "50", Unit: budgets.UnitCost, Currency: "USD"}, Window: budgets.Window{Kind: budgets.WindowCalendar, Unit: "month", TimeZone: "Asia/Seoul"}},
		},
	}
	host := attachQuotaAndBudgetsToSharingEnv(t, env, now, teamBudget)
	policy := host.tenants["tenant-a"].policy.Policy()
	policy.Meters["requests"] = quotaplex.Meter{ID: "requests", Unit: "requests", Billable: true}
	policy.PriceBooks = []quotaplex.PriceBook{
		{ID: "model", Revision: 1, Match: quotaplex.Match{ResourceID: "openai-surf"}, Prices: []quotaplex.UnitPrice{{MeterID: "requests", MoneyMeterID: "usd", Numerator: 750_000, Denominator: 1}}}}
	// The in-process shared-agent wrapper itself has a zero tariff.
	policy.PriceBooks = append(policy.PriceBooks, quotaplex.PriceBook{ID: "managed-agent", Revision: 1, Match: quotaplex.Match{Provider: "aiplex-agent"}, Prices: []quotaplex.UnitPrice{{MeterID: "requests", MoneyMeterID: "usd", Numerator: 0, Denominator: 1}}})
	org := &quotaplex.OrganizationPolicy{ID: "company", Unit: quotaplex.DrawCost, Currency: "USD", Scale: 6, Limit: 2_000_000, Period: quotaplex.Period{Kind: "fixed", Start: now, End: now.Add(24 * time.Hour)}}
	cfg := QuotaHostConfig{Organization: org, MaxMembershipAge: time.Hour, Tenants: []QuotaTenantConfig{{Policy: policy, Activate: true}}}
	for _, b := range host.bindings {
		cfg.Bindings = append(cfg.Bindings, b)
	}
	var err error
	env.h.Quota, err = NewQuotaHost(context.Background(), cfg, quotaplex.NewMemoryStore(), func() time.Time { return now }, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.h.Quota.Engines()["tenant-a"].SetOrganizationAllocation(t.Context(), now, 0, 1_500_000, "deployment-admin"); err != nil {
		t.Fatal(err)
	}
	env.h.AttachBudgets()
	env.putAccessPoint(AccessPoint{ID: "agents", CallerKinds: []string{CallerUser}, Models: []AccessPointModel{{Name: "mock-gpt", SurfaceRef: "openai-surf", NativeModel: "mock-gpt"}}})
	asVerifiedQuotaUser(env, now, "alice", nil, []string{"eng"}, "llm:surface:*", "llm:model:*")
	var pins []agentplex.AgentPin
	for _, name := range []string{"first", "second"} {
		w := env.do(http.MethodPost, "/ap/agents/agents/shared", fmt.Sprintf(`{"id":%q,"spec":{"name":%q,"model":"mock-gpt"}}`, name, name))
		if w.Code != 201 {
			t.Fatalf("create %s: %d %s", name, w.Code, w.Body.String())
		}
		var v SharedAgentView
		if err = json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		pins = append(pins, agentplex.AgentPin{AgentID: name, Digest: v.LatestDigest})
	}
	raw, _ := json.Marshal(map[string]any{"id": "parent", "spec": agentplex.AgentSpec{Name: "parent", Delegation: &agentplex.Delegation{MaxCostUSD: "1", Children: pins}}})
	w := env.do(http.MethodPost, "/ap/agents/agents/shared", string(raw))
	if w.Code != 201 {
		t.Fatalf("parent: %d %s", w.Code, w.Body.String())
	}
	invoke := func() {
		w = env.do(http.MethodPost, "/ap/agents/agents/parent/invoke", `{"input":"Review this."}`, "Idempotency-Key", "one-operation")
	}
	invoke()
	if w.Code != 429 || !strings.Contains(w.Body.String(), "QUOTA_BUDGET_EXHAUSTED") || len(env.mockLLM.Requests()) != 1 {
		t.Fatalf("ceiling: %d %s calls=%d", w.Code, w.Body.String(), len(env.mockLLM.Requests()))
	}
	receipt := w.Header().Get(execution.AttemptHeader)
	if receipt == "" {
		t.Fatal("missing root attempt")
	}
	info, err := env.h.Quota.Engines()["tenant-a"].GetAttempt(context.Background(), "tenant-a", receipt)
	if err != nil || info.Demand.Context.ResourceID != "parent" {
		t.Fatalf("root receipt: %+v %v", info, err)
	}
	// A repeated HTTP request with the same attempt key cannot run the paid child again.
	invoke()
	if w.Code < 400 || len(env.mockLLM.Requests()) != 1 {
		t.Fatalf("root replay: %d %s calls=%d", w.Code, w.Body.String(), len(env.mockLLM.Requests()))
	}

	t.Run("response inspection withholds paid work", func(t *testing.T) {
		const policy = `{"id":"output-pii","scope":{"kind":"tenant"},"hooks":[{"id":"pii","type":"redact","phases":["response"],"redact":{"rules":[{"id":"email","builtin":"email","action":"deny"}]}}]}`
		_, err := env.store.Put(t.Context(), resources.Record{TenantID: "tenant-a", Kind: hooks.Kind, ID: "output-pii", Spec: json.RawMessage(policy)}, 0)
		if err != nil {
			t.Fatal(err)
		}
		before := len(env.mockLLM.Requests())
		call := func() {
			w = env.do(http.MethodPost, "/ap/agents/agents/parent/invoke", `{"input":"`+hookEmail+`"}`, "Idempotency-Key", "withheld-operation")
		}
		call()
		if w.Code != 403 || !strings.Contains(w.Body.String(), hooks.CodeDenied) || strings.Contains(w.Body.String(), hookEmail) || len(env.mockLLM.Requests()) != before+1 {
			t.Fatalf("refusal status=%d calls=%d body=%s", w.Code, len(env.mockLLM.Requests())-before, w.Body.String())
		}
		rootID := w.Header().Get(AccessPointRequestIDHeader)
		rootAttemptID := w.Header().Get(execution.AttemptHeader)
		rootAttempt, err := env.h.Quota.Engines()["tenant-a"].GetAttempt(t.Context(), "tenant-a", rootAttemptID)
		if err != nil || rootAttempt.Demand.Context.ResourceID != "parent" || rootAttempt.Decision.State != "settled" {
			t.Fatalf("root attempt: %+v %v", rootAttempt, err)
		}
		children, err := env.ledger.List(t.Context(), "tenant-a", usageledger.Query{Filter: usageledger.Filter{ParentRequestID: rootID, Plane: usageledger.PlaneA2A}})
		if err != nil || rootID == "" || len(children.Records) != 1 || children.Records[0].ResourceID != "first" || children.Records[0].RootRequestID != rootID || children.Records[0].DelegationRunID == "" {
			t.Fatalf("child evidence: %+v %v", children, err)
		}
		child := children.Records[0]
		providers, err := env.ledger.List(t.Context(), "tenant-a", usageledger.Query{Filter: usageledger.Filter{ParentRequestID: child.RequestID, Plane: usageledger.PlaneLLM}})
		if err != nil || len(providers.Records) != 1 {
			t.Fatalf("provider evidence: %+v %v", providers, err)
		}
		provider := providers.Records[0]
		if provider.RootRequestID != rootID || provider.DelegationRunID != child.DelegationRunID || provider.Hooks == nil || provider.Hooks.Decision != usageledger.HookDeny || provider.QuotaAttemptID == rootAttemptID {
			t.Fatalf("provider lineage and delivery: %+v", provider)
		}
		leafAttempt, err := env.h.Quota.Engines()["tenant-a"].GetAttempt(t.Context(), "tenant-a", provider.QuotaAttemptID)
		if err != nil || leafAttempt.Decision.State != "settled" || leafAttempt.Actual["requests"] != 1 || leafAttempt.Actual["usd"] != 750000 {
			t.Fatalf("completed provider accounting: %+v %v", leafAttempt, err)
		}
		windows := map[string]bool{}
		var orgDraw, rootDraw bool
		for _, draw := range leafAttempt.Demand.Budgets {
			switch {
			case draw.ID == teamBudget.ID:
				windows[draw.WindowID] = true
			case draw.ID == quotaplex.OrganizationBudgetID && draw.WindowID == org.ID:
				orgDraw = true
			case draw.ID == "delegation/"+rootAttemptID:
				rootDraw = true
			}
		}
		if !windows["daily"] || !windows["monthly"] || !orgDraw || !rootDraw || len(provider.BudgetIDs) != 1 || provider.BudgetIDs[0] != teamBudget.ID {
			t.Fatalf("provider attempt draws=%+v saved-budget evidence=%+v", leafAttempt.Demand.Budgets, provider.BudgetIDs)
		}

		call()
		if w.Code < 400 || len(env.mockLLM.Requests()) != before+1 {
			t.Fatalf("withheld work repeated: %d calls=%d", w.Code, len(env.mockLLM.Requests())-before)
		}
	})

	// A fresh operation has a fresh subtree ceiling, but both previous paid
	// responses consumed the same organization grant, including withheld output.
	w = env.do(http.MethodPost, "/ap/agents/agents/parent/invoke", `{"input":"fresh operation"}`, "Idempotency-Key", "fresh-operation")
	if w.Code != 429 || len(env.mockLLM.Requests()) != 2 || !strings.Contains(w.Body.String(), "QUOTA_BUDGET_EXHAUSTED") {
		t.Fatalf("organization grant reset: %d %s calls=%d", w.Code, w.Body.String(), len(env.mockLLM.Requests()))
	}
}
