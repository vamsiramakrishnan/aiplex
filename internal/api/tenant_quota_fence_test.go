package api

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/tenants"
)

// Use the real durable scheduler rather than accepting a test-only allow. This
// exercises the same tenant fence in both queue and attempt replay fingerprints.
type tenantFenceScheduler struct {
	scheduler *quotaplex.AtomicScheduler
	now       time.Time
}

func (*tenantFenceScheduler) ConfigurationDigest() string { return strings.Repeat("c", 64) }
func (s *tenantFenceScheduler) Recheck(ctx context.Context, _ *quotaplex.Engine, _ quotaplex.Demand) error {
	return s.scheduler.Ready(ctx)
}
func (s *tenantFenceScheduler) Admit(ctx context.Context, _ *quotaplex.Engine, demand quotaplex.Demand) (quotaplex.Decision, error) {
	status, err := s.scheduler.Enqueue(ctx, quotaplex.ScheduledRequest{Demand: demand, FlowID: "shared", Deadline: s.now.Add(time.Minute)})
	if err != nil {
		return quotaplex.Decision{}, err
	}
	if status.Decision != nil {
		return *status.Decision, nil
	}
	selected, err := s.scheduler.Next(ctx, "select-"+demand.AttemptID)
	if err != nil {
		return quotaplex.Decision{}, err
	}
	if selected == nil || selected.Status.Decision == nil || selected.Demand.AttemptID != demand.AttemptID {
		return quotaplex.Decision{}, fmt.Errorf("fixture scheduler did not select its request")
	}
	return *selected.Status.Decision, nil
}

func tenantQuotaHostFixture(t *testing.T, scheduled bool) *quotaHostTestFixture {
	t.Helper()
	if !scheduled {
		return quotaHostTestNew(t)
	}
	f := &quotaHostTestFixture{now: time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC), store: quotaplex.NewMemoryStore()}
	f.config = quotaHostTestConfig(f.now)
	f.config.Bindings[0].PoolID = "tenant-lifecycle-pool"
	controller := &tenantFenceScheduler{now: f.now}
	var err error
	f.host, err = NewQuotaHost(context.Background(), f.config, f.store, func() time.Time { return f.now }, nil, nil, WithQuotaAdmissionController(controller))
	if err != nil {
		t.Fatal(err)
	}
	controller.scheduler, err = quotaplex.NewAtomicScheduler(f.host.Engines()["tenant"], quotaplex.SchedulerConfig{
		ID:       "tenant-lifecycle-queue",
		Queue:    quotaplex.QueuePolicy{TenantID: "tenant", PoolID: "tenant-lifecycle-pool", Generation: 1, MeterID: "requests", MaxEntries: 8, MaxReceipts: 16, MaxWait: time.Minute, MaxCost: 10, Quantum: 1, Weights: map[string]uint32{"shared": 1}},
		Capacity: quotaplex.CapacityAttestation{ID: "tenant-lifecycle-capacity", SourceRef: "local-test-capacity", Version: "1", TenantID: "tenant", PoolID: "tenant-lifecycle-pool", MeterID: "requests", Target: quotaplex.Match{Provider: "google", PoolID: "tenant-lifecycle-pool"}, Rate: 100, Burst: 100, Interval: time.Second, IssuedAt: f.now.Add(-time.Minute), ExpiresAt: f.now.Add(time.Hour)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := controller.scheduler.Activate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return f
}

func tenantQuotaDirectory(t *testing.T, registered bool) (*resources.MemoryStore, *ConnectedHandler) {
	t.Helper()
	store := resources.NewMemoryStore()
	if registered {
		putExecutionTenant(t, store, "tenant", tenants.StatusActive)
	}
	gate, err := tenants.NewGate(store, tenants.Config{HomeTenantID: "tenant"})
	if err != nil {
		t.Fatal(err)
	}
	return store, &ConnectedHandler{TenantGate: gate}
}

func tenantQuotaRequest(t *testing.T, h *ConnectedHandler, r *http.Request, tenant string) *http.Request {
	t.Helper()
	admitted, err := h.prepareTenantExecution(r, tenant)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := tenantExecutionFenceFrom(admitted.Context()); !ok {
		t.Fatal("real tenant admission did not produce a quota fence")
	}
	return admitted
}

func TestTenantQuotaNewGenerationCannotReplayRetainedAttempt(t *testing.T) {
	for _, scheduled := range []bool{false, true} {
		t.Run(fmt.Sprintf("scheduled=%v", scheduled), func(t *testing.T) {
			f := tenantQuotaHostFixture(t, scheduled)
			directory, executionHost := tenantQuotaDirectory(t, true)
			identity := quotaHostTestIdentity(t, f.now, nil)
			r, in := quotaHostTestInvocation(identity, "retained-lifecycle-attempt", `{}`)
			r = tenantQuotaRequest(t, executionHost, r, "tenant")
			callContext := r.Context()
			if !scheduled {
				// Detached call contexts must not discard request authority.
				callContext = context.Background()
			}
			lease, err := f.host.Prepare(callContext, r, in)
			if err != nil {
				t.Fatal(err)
			}
			attempt := quotaHostTestAttempt(t, lease)
			engine := f.host.Engines()["tenant"]
			original, err := engine.GetAttempt(context.Background(), "tenant", attempt)
			if err != nil || original.Decision.State != "admitted" || original.Claim.Fence != 0 {
				t.Fatalf("expected a retained, undispatched attempt: %+v, %v", original, err)
			}
			putExecutionTenant(t, directory, "tenant", tenants.StatusSuspended)
			putExecutionTenant(t, directory, "tenant", tenants.StatusActive)
			freshRequest, freshInvocation := quotaHostTestInvocation(identity, "retained-lifecycle-attempt", `{}`)
			freshRequest = tenantQuotaRequest(t, executionHost, freshRequest, "tenant")
			freshInvocation.Context.RequestID = "new-http-request"
			freshContext := freshRequest.Context()
			if !scheduled {
				freshContext = context.Background()
			}
			if replay, err := f.host.Prepare(freshContext, freshRequest, freshInvocation); err == nil {
				t.Fatalf("new lifecycle generation replayed an older admitted attempt: %s", quotaHostTestAttempt(t, replay))
			} else {
				quotaHostTestStatus(t, err, http.StatusConflict)
			}
			retained, err := engine.GetAttempt(context.Background(), "tenant", attempt)
			if err != nil || !reflect.DeepEqual(original, retained) {
				t.Fatalf("denied replay rewrote the original attempt: before=%+v after=%+v err=%v", original, retained, err)
			}
			if len(quotaHostTestAttempts(t, f.store)) != 1 {
				t.Fatal("generation conflict created an additional attempt")
			}
			for _, budget := range retained.Plan.Budgets {
				balance, err := engine.BudgetBalance(context.Background(), "tenant", budget.Key)
				if err != nil || balance.Held != 1 || balance.Consumed != 0 {
					t.Fatalf("conflict changed retained accounting: %+v, %v", balance, err)
				}
			}
		})
	}
}

func TestTenantQuotaSameGenerationReplayAndPinnedSettlement(t *testing.T) {
	for _, scheduled := range []bool{false, true} {
		t.Run(fmt.Sprintf("scheduled=%v", scheduled), func(t *testing.T) {
			f := tenantQuotaHostFixture(t, scheduled)
			directory, executionHost := tenantQuotaDirectory(t, true)
			identity := quotaHostTestIdentity(t, f.now, nil)
			r, in := quotaHostTestInvocation(identity, "same-generation", `{}`)
			r = tenantQuotaRequest(t, executionHost, r, "tenant")
			first, err := f.host.Prepare(r.Context(), r, in)
			if err != nil {
				t.Fatal(err)
			}
			attempt := quotaHostTestAttempt(t, first)
			retryRequest, retryInvocation := quotaHostTestInvocation(identity, "same-generation", `{}`)
			retryRequest = tenantQuotaRequest(t, executionHost, retryRequest, "tenant")
			retryInvocation.Context.RequestID = "different-http-correlation"
			replayed, err := f.host.Prepare(retryRequest.Context(), retryRequest, retryInvocation)
			if err != nil || quotaHostTestAttempt(t, replayed) != attempt || len(quotaHostTestAttempts(t, f.store)) != 1 {
				t.Fatalf("same-generation replay was not retained: %v", err)
			}
			if err := replayed.BeforeDispatch(retryRequest.Context()); err != nil {
				t.Fatal(err)
			}
			engine := f.host.Engines()["tenant"]
			before, err := engine.GetAttempt(context.Background(), "tenant", attempt)
			if err != nil {
				t.Fatal(err)
			}
			putExecutionTenant(t, directory, "tenant", tenants.StatusSuspended)
			putExecutionTenant(t, directory, "tenant", tenants.StatusActive)
			// Already-dispatched provider work still owes its original accounting;
			// suspension neither refunds the charge nor changes the pinned plan.
			if err := replayed.Observe(retryRequest.Context(), execution.Observation{Source: "upstream", Counters: map[string]int64{"requests": 1}, Cumulative: true, Terminal: true}); err != nil {
				t.Fatal(err)
			}
			if err := replayed.Finish(retryRequest.Context(), execution.Result{StatusCode: http.StatusOK, ResponseComplete: true, Terminal: true}); err != nil {
				t.Fatal(err)
			}
			after, err := engine.GetAttempt(context.Background(), "tenant", attempt)
			if err != nil || after.Decision.State != "settled" || after.Actual["requests"] != 1 || !reflect.DeepEqual(before.Demand, after.Demand) || !reflect.DeepEqual(before.Plan, after.Plan) {
				t.Fatalf("lifecycle change altered original settlement: %+v, %v", after, err)
			}
			for _, budget := range after.Plan.Budgets {
				balance, err := engine.BudgetBalance(context.Background(), "tenant", budget.Key)
				if err != nil || balance.Held != 0 || balance.Consumed != 1 {
					t.Fatalf("settlement did not consume exactly once: %+v, %v", balance, err)
				}
			}
		})
	}
}

func TestTenantQuotaLegacyHomeRegistrationChangesReplayIdentity(t *testing.T) {
	f := quotaHostTestNew(t)
	directory, executionHost := tenantQuotaDirectory(t, false)
	identity := quotaHostTestIdentity(t, f.now, nil)
	r, in := quotaHostTestInvocation(identity, "legacy-home-attempt", `{}`)
	r = tenantQuotaRequest(t, executionHost, r, "tenant")
	if _, err := f.host.Prepare(r.Context(), r, in); err != nil {
		t.Fatal(err)
	}
	putExecutionTenant(t, directory, "tenant", tenants.StatusActive)
	fresh, same := quotaHostTestInvocation(identity, "legacy-home-attempt", `{}`)
	fresh = tenantQuotaRequest(t, executionHost, fresh, "tenant")
	_, err := f.host.Prepare(fresh.Context(), fresh, same)
	quotaHostTestStatus(t, err, http.StatusConflict)
}

func TestTenantQuotaFenceMustMatchExecutionTenantAndContexts(t *testing.T) {
	for _, conflictingContexts := range []bool{false, true} {
		t.Run(fmt.Sprintf("conflicting-contexts=%v", conflictingContexts), func(t *testing.T) {
			f := quotaHostTestNew(t)
			directory, executionHost := tenantQuotaDirectory(t, true)
			identity := quotaHostTestIdentity(t, f.now, nil)
			r, in := quotaHostTestInvocation(identity, "context-conflict", `{}`)
			var callCtx context.Context
			wantStatus := http.StatusForbidden
			if conflictingContexts {
				r = tenantQuotaRequest(t, executionHost, r, "tenant")
				putExecutionTenant(t, directory, "tenant", tenants.StatusSuspended)
				putExecutionTenant(t, directory, "tenant", tenants.StatusActive)
				fresh, _ := quotaHostTestInvocation(identity, "context-conflict", `{}`)
				callCtx = tenantQuotaRequest(t, executionHost, fresh, "tenant").Context()
				wantStatus = http.StatusConflict
			} else {
				putExecutionTenant(t, directory, "other", tenants.StatusActive)
				r = tenantQuotaRequest(t, executionHost, r, "other")
				callCtx = r.Context()
			}
			_, err := f.host.Prepare(callCtx, r, in)
			quotaHostTestStatus(t, err, wantStatus)
			if len(quotaHostTestAttempts(t, f.store)) != 0 {
				t.Fatal("mismatched lifecycle context acquired quota")
			}
		})
	}
}

func TestTenantQuotaFenceKeepsStrictBoundsRevalidationStable(t *testing.T) {
	now := time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC)
	config := quotaHostTestConfig(now)
	for _, native := range []string{"uncached_input_tokens", "cached_tokens", "output_tokens", "thought_tokens"} {
		config.Tenants[0].Policy.Meters[native] = quotaplex.Meter{ID: native, Unit: "tokens"}
		config.Bindings[0].Meters[native] = native
	}
	config.Bindings[0].Profile = quotaProfileGemini
	authority := &quotaHostTestBounds{input: 100, expiry: now.Add(time.Hour)}
	host, err := NewQuotaHost(context.Background(), config, quotaplex.NewMemoryStore(), func() time.Time { return now }, nil, authority)
	if err != nil {
		t.Fatal(err)
	}
	_, executionHost := tenantQuotaDirectory(t, true)
	identity := quotaHostTestIdentity(t, now, nil)
	r, in := quotaHostTestInvocation(identity, "fenced-bounds-proof", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":2}}`)
	r = tenantQuotaRequest(t, executionHost, r, "tenant")
	lease, err := host.Prepare(r.Context(), r, in)
	if err != nil {
		t.Fatal(err)
	}
	// The authority returns the exact configuration digest it was asked to
	// attest. A second lifecycle wrapper at revalidation would change the
	// proof and falsely refuse this otherwise unchanged dispatch.
	if err := lease.BeforeDispatch(r.Context()); err != nil {
		t.Fatalf("stable lifecycle fence changed the bounds proof: %v", err)
	}
	if err := lease.Observe(r.Context(), execution.Observation{
		Source: "upstream", ModelVersion: "model-v1", Cumulative: true, Terminal: true,
		Counters: map[string]int64{"requests": 1, "uncached_input_tokens": 5, "cached_tokens": 0, "output_tokens": 1, "thought_tokens": 0},
	}); err != nil {
		t.Fatal(err)
	}
	if err := lease.Finish(r.Context(), execution.Result{StatusCode: http.StatusOK, ResponseComplete: true, Terminal: true}); err != nil {
		t.Fatal(err)
	}
}
