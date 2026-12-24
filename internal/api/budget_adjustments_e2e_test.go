package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

type e2eDirectoryResolver struct {
	mu      sync.Mutex
	groups  map[string][]quotaplex.GroupRef
	fail    bool
	clockFn func() time.Time
	digest  string
}

func newE2EDirectoryResolver(clockFn func() time.Time) *e2eDirectoryResolver {
	sum := sha256.Sum256([]byte("e2e-directory-resolver-v1"))
	return &e2eDirectoryResolver{
		groups:  make(map[string][]quotaplex.GroupRef),
		clockFn: clockFn,
		digest:  hex.EncodeToString(sum[:]),
	}
}

func (r *e2eDirectoryResolver) ConfigurationDigest() string { return r.digest }

func (r *e2eDirectoryResolver) SetGroups(principalID string, groups ...quotaplex.GroupRef) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.groups[principalID] = append([]quotaplex.GroupRef(nil), groups...)
}

func (r *e2eDirectoryResolver) SetFail(fail bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fail = fail
}

func (r *e2eDirectoryResolver) ResolveQuotaSubject(ctx context.Context, tenant string, id *models.WIFIdentity, subjectKind string, now time.Time) (quotaplex.Subject, error) {
	if err := ctx.Err(); err != nil {
		return quotaplex.Subject{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail {
		return quotaplex.Subject{}, errors.New("directory unavailable")
	}
	if id == nil {
		return quotaplex.Subject{}, errors.New("identity required")
	}
	if r.clockFn != nil {
		now = r.clockFn().UTC()
	}
	subID := id.PrincipalID
	kind := "agent"
	if subjectKind == "actor" {
		subID = id.ActorID
	} else if id.IsWorkforce {
		kind = "human"
	}
	groups := []quotaplex.GroupRef{}
	if subjectKind == "principal" {
		if g, ok := r.groups[subID]; ok {
			groups = append(groups, g...)
		}
	}
	return quotaplex.Subject{
		ID:   subID,
		Kind: kind,
		Membership: quotaplex.Membership{
			Ref:       contracts.SnapshotRef{ID: "dir-snap-1", Version: "1"},
			TenantID:  tenant,
			SubjectID: subID,
			Groups:    groups,
			IssuedAt:  now,
			ExpiresAt: now.Add(5 * time.Minute),
		},
	}, nil
}

type e2eBudgetHarness struct {
	t         *testing.T
	clockMu   sync.Mutex
	now       time.Time
	store     *resources.MemoryStore
	qStore    *quotaplex.MemoryStore
	host      *QuotaHost
	handler   *ConnectedHandler
	router    chi.Router
	directory *e2eDirectoryResolver
}

func newE2EBudgetHarness(t *testing.T, withDirectory bool) *e2eBudgetHarness {
	t.Helper()
	h := &e2eBudgetHarness{
		t:      t,
		now:    time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC),
		store:  resources.NewMemoryStore(),
		qStore: quotaplex.NewMemoryStore(),
	}
	clockFn := func() time.Time {
		h.clockMu.Lock()
		defer h.clockMu.Unlock()
		return h.now
	}
	policy := quotaplex.Policy{
		Version:     quotaplex.Version,
		TenantID:    "tenant",
		ID:          "e2e-policy",
		Revision:    1,
		EffectiveAt: h.now.Add(-time.Hour),
		Meters: map[string]quotaplex.Meter{
			"requests": {ID: "requests", Unit: "requests"},
		},
		Accounts: []quotaplex.Account{
			{ID: "team", Priority: 10, TenantWide: true},
		},
		Rates: []quotaplex.RateRule{
			{ID: "request-rate", Scope: quotaplex.Scope{Kind: "tenant"}, MeterID: "requests", Rate: 1000, Interval: time.Second, Burst: 1000, Basis: "admitted"},
		},
		Concurrency: []quotaplex.ConcurrencyRule{
			{ID: "active", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 10},
		},
	}
	cfg := QuotaHostConfig{
		MaxMembershipAge: 5 * time.Minute,
		Tenants: []QuotaTenantConfig{
			{Policy: policy, Activate: true},
		},
		Bindings: []QuotaBinding{
			{
				ID:           "flash-call",
				TenantID:     "tenant",
				Plane:        "llmplex",
				ResourceID:   "surface",
				OperationID:  "models.generateContent",
				Model:        "gemini-2.5-flash",
				Profile:      "request-count",
				Provider:     "google",
				ModelVersion: "gemini-2.5-flash",
				Meters:       map[string]string{"requests": "requests"},
			},
			{
				ID:           "pro-call",
				TenantID:     "tenant",
				Plane:        "llmplex",
				ResourceID:   "surface",
				OperationID:  "models.generateContent",
				Model:        "gemini-2.5-pro",
				Profile:      "request-count",
				Provider:     "google",
				ModelVersion: "gemini-2.5-pro",
				Meters:       map[string]string{"requests": "requests"},
			},
		},
	}
	var opts []QuotaHostOption
	if withDirectory {
		h.directory = newE2EDirectoryResolver(clockFn)
		opts = append(opts, WithQuotaMembershipResolver(h.directory))
	}
	host, err := NewQuotaHost(context.Background(), cfg, h.qStore, clockFn, nil, nil, opts...)
	if err != nil {
		t.Fatalf("NewQuotaHost: %v", err)
	}
	h.host = host
	h.handler = NewConnectedHandler(h.store, nil, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
	h.handler.Quota = host
	r := chi.NewRouter()
	r.Route("/api/v1", func(r chi.Router) {
		h.handler.MountBudgets(r)
	})
	h.router = r
	return h
}

func (h *e2eBudgetHarness) advance(d time.Duration) {
	h.clockMu.Lock()
	defer h.clockMu.Unlock()
	h.now = h.now.Add(d)
}

func (h *e2eBudgetHarness) currentTime() time.Time {
	h.clockMu.Lock()
	defer h.clockMu.Unlock()
	return h.now
}

func (h *e2eBudgetHarness) identity(subject string, groups ...string) *models.WIFIdentity {
	return h.buildIdentity(subject, true, groups...)
}

func (h *e2eBudgetHarness) identityWithoutJWTGroups(subject string) *models.WIFIdentity {
	return h.buildIdentity(subject, false)
}

func (h *e2eBudgetHarness) buildIdentity(subject string, includeGroupsClaim bool, groups ...string) *models.WIFIdentity {
	h.t.Helper()
	now := h.currentTime()
	claims := map[string]any{
		"iss": "https://accounts.google.com",
		"sub": subject,
		"iat": json.Number(strconv.FormatInt(now.Add(-time.Minute).Unix(), 10)),
		"exp": json.Number(strconv.FormatInt(now.Add(time.Hour).Unix(), 10)),
	}
	if includeGroupsClaim {
		rawGroups := make([]any, 0, len(groups))
		for _, g := range groups {
			rawGroups = append(rawGroups, g)
		}
		claims["groups"] = rawGroups
	}
	validator := auth.NewWIFValidator(registry.NewMemoryStore(), auth.WIFConfig{
		WorkforcePoolID: "people",
		IsWorkforce:     true,
		TrustedIssuers:  []string{"https://accounts.google.com"},
		Verifier:        quotaHostTestVerifier{claims: claims},
		Now:             h.currentTime,
	})
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.Header.Set("Authorization", "Bearer e2e-test-token")
	id, err := validator.ExtractIdentity(req)
	if err != nil {
		h.t.Fatalf("ExtractIdentity(%s): %v", subject, err)
	}
	return id
}

func (h *e2eBudgetHarness) callAPI(id *models.WIFIdentity, roles []models.IAMRole, method, path string, body any) *httptest.ResponseRecorder {
	h.t.Helper()
	var bodyReader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			h.t.Fatalf("marshal %s %s: %v", method, path, err)
		}
		bodyReader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, bodyReader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if id != nil {
		ctx := context.WithValue(req.Context(), keyWIFIdentity, id)
		ctx = context.WithValue(ctx, keyWIFAccess, &models.ResolvedAccess{
			Identity: *id,
			Roles:    roles,
			Scopes:   []string{"llm:surface:surface:models.generateContent", "llm:model:gemini-2.5-flash", "llm:model:gemini-2.5-pro"},
		})
		req = req.WithContext(ctx)
	}
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	return rec
}

func (h *e2eBudgetHarness) putBudget(b budgets.Budget) {
	h.t.Helper()
	rec := h.callAPI(h.identity("admin-user"), []models.IAMRole{models.RoleAdmin}, http.MethodPut, "/api/v1/budgets/"+b.ID, b)
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		h.t.Fatalf("PUT /api/v1/budgets/%s -> %d: %s", b.ID, rec.Code, rec.Body.String())
	}
}

func (h *e2eBudgetHarness) executeRequest(id *models.WIFIdentity, model, key string) error {
	r := httptest.NewRequest(http.MethodPost, "/native/surface/generate", strings.NewReader(`{}`))
	ctx := context.WithValue(r.Context(), keyWIFIdentity, id)
	ctx = context.WithValue(ctx, keyWIFAccess, &models.ResolvedAccess{
		Identity: *id,
		Scopes:   []string{"llm:surface:surface:models.generateContent", "llm:model:" + model},
	})
	r = r.WithContext(ctx)
	r.Header.Set("Idempotency-Key", key)
	inv := QuotaInvocation{
		Context: contracts.RequestContext{
			Version:     contracts.Version,
			TenantID:    "tenant",
			RequestID:   "req-" + key,
			PrincipalID: id.PrincipalID,
			ActorID:     id.ActorID,
			ResourceID:  "surface",
		},
		Plane:         "llmplex",
		ResourceID:    "surface",
		OperationID:   "models.generateContent",
		Model:         model,
		Target:        quotaplex.Target{Provider: "google", ResourceID: "surface", Operation: "models.generateContent", BillingAccount: "project", Region: "us-central1"},
		Body:          []byte(`{}`),
		Method:        http.MethodPost,
		Path:          "/v1/models/" + model + ":generateContent",
		Headers:       r.Header.Clone(),
		Configuration: map[string]any{"connection_revision": 1, "identity": "operator-credential"},
		Reauthorize:   func(context.Context) error { return nil },
	}
	lease, err := h.host.Prepare(r.Context(), r, inv)
	if err != nil {
		return err
	}
	if err := lease.BeforeDispatch(r.Context()); err != nil {
		return err
	}
	if err := lease.Observe(r.Context(), execution.Observation{
		Source:     "upstream",
		ResourceID: "resp-" + key,
		Counters:   map[string]int64{"requests": 1},
		Cumulative: true,
		Terminal:   true,
	}); err != nil {
		return err
	}
	return lease.Finish(r.Context(), execution.Result{StatusCode: 200, ResponseComplete: true, Terminal: true})
}

func (h *e2eBudgetHarness) getStatus(id *models.WIFIdentity, roles []models.IAMRole, budgetID, query string) (int, BudgetStatus) {
	h.t.Helper()
	path := "/api/v1/budgets/" + budgetID + "/status"
	if query != "" {
		path += "?" + query
	}
	rec := h.callAPI(id, roles, http.MethodGet, path, nil)
	var st BudgetStatus
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
			h.t.Fatalf("decode status: %v (%s)", err, rec.Body.String())
		}
	}
	return rec.Code, st
}

func TestE2EBudgetAdjustmentsTierSwitchPreservesSpent(t *testing.T) {
	h := newE2EBudgetHarness(t, true)
	alice := h.identity("alice", "engineering")
	source := auth.MembershipSource("https://accounts.google.com", "people")
	proGroup := quotaplex.GroupRef{Source: source, ID: "pro-users"}
	h.directory.SetGroups(alice.PrincipalID, quotaplex.GroupRef{Source: source, ID: "engineering"})

	h.putBudget(budgets.Budget{
		ID:            "tier-standard",
		DisplayName:   "Standard Tier",
		OverrideGroup: "tiers",
		Precedence:    10,
		CounterScope:  budgets.CounterScopeOverrideGroup,
		Partition:     budgets.PartitionPerPrincipal,
		Limit:         budgets.Limit{Unit: budgets.UnitRequests, Amount: "3"},
		Window:        budgets.Window{Kind: budgets.WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Members:       budgets.Members{Principals: []string{alice.PrincipalID}},
	})
	h.putBudget(budgets.Budget{
		ID:            "tier-pro",
		DisplayName:   "Pro Tier",
		OverrideGroup: "tiers",
		Precedence:    20,
		CounterScope:  budgets.CounterScopeOverrideGroup,
		Partition:     budgets.PartitionPerPrincipal,
		Limit:         budgets.Limit{Unit: budgets.UnitRequests, Amount: "10"},
		Window:        budgets.Window{Kind: budgets.WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Members:       budgets.Members{Groups: []quotaplex.GroupRef{proGroup}},
	})

	for i := 1; i <= 2; i++ {
		if err := h.executeRequest(alice, "gemini-2.5-flash", fmt.Sprintf("std-%d", i)); err != nil {
			t.Fatalf("standard request %d failed: %v", i, err)
		}
	}

	code, st := h.getStatus(alice, nil, "tier-standard", "")
	if code != http.StatusOK || st.Limit != "3" || st.Spent != "2" || st.Remaining != "1" {
		t.Fatalf("unexpected tier-standard status (%d): %+v", code, st)
	}

	// Switch Alice to pro-users tier; higher precedence tier-pro wins OverrideGroup "tiers".
	h.directory.SetGroups(alice.PrincipalID, quotaplex.GroupRef{Source: source, ID: "engineering"}, proGroup)

	code, st = h.getStatus(alice, nil, "tier-pro", "")
	if code != http.StatusOK || st.Limit != "10" || st.Spent != "2" || st.Remaining != "8" {
		t.Fatalf("tier-pro did not preserve spent counter (%d): %+v", code, st)
	}

	if err := h.executeRequest(alice, "gemini-2.5-flash", "pro-3"); err != nil {
		t.Fatalf("pro request failed: %v", err)
	}

	code, st = h.getStatus(alice, nil, "tier-pro", "")
	if code != http.StatusOK || st.Limit != "10" || st.Spent != "3" || st.Remaining != "7" {
		t.Fatalf("unexpected tier-pro status after charge (%d): %+v", code, st)
	}
	code, stStd := h.getStatus(h.identity("admin"), []models.IAMRole{models.RoleAdmin}, "tier-standard", "scope_key="+url.QueryEscape("principal:"+alice.PrincipalID))
	if code != http.StatusOK || stStd.Spent != "3" {
		t.Fatalf("expected shared override_group spent=3 on tier-standard (%d): %+v", code, stStd)
	}
}

func TestE2EBudgetAdjustmentsPerUserPerModelOverrideLimit(t *testing.T) {
	h := newE2EBudgetHarness(t, false)
	alice := h.identity("alice")
	bob := h.identity("bob")

	h.putBudget(budgets.Budget{
		ID:        "team-seat",
		Partition: budgets.PartitionPerPrincipal,
		Limit:     budgets.Limit{Unit: budgets.UnitRequests, Amount: "2"},
		Window:    budgets.Window{Kind: budgets.WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Members:   budgets.Members{Principals: []string{alice.PrincipalID, bob.PrincipalID}},
	})

	scopeAlice := "principal:" + alice.PrincipalID
	adjSpec := budgets.Adjustment{
		ID:         budgets.AdjustmentResourceID(budgets.AdjustmentTargetBudget, "team-seat", scopeAlice),
		TargetKind: budgets.AdjustmentTargetBudget,
		TargetID:   "team-seat",
		ScopeKey:   scopeAlice,
		Entries: []budgets.AdjustmentEntry{
			{
				ID:     "alice-pro-override",
				Mode:   budgets.AdjustmentModeOverrideLimit,
				Unit:   budgets.UnitRequests,
				Amount: "5",
				Model:  "gemini-2.5-pro",
				Reason: "launch quota",
			},
		},
	}
	putRec := h.callAPI(h.identity("admin"), []models.IAMRole{models.RoleAdmin}, http.MethodPut, "/api/v1/budgets/team-seat/adjustments", adjSpec)
	if putRec.Code != http.StatusCreated && putRec.Code != http.StatusOK {
		t.Fatalf("PUT adjustment -> %d: %s", putRec.Code, putRec.Body.String())
	}

	if code, st := h.getStatus(alice, nil, "team-seat", ""); code != http.StatusOK || st.Limit != "2" {
		t.Fatalf("default alice status (%d): %+v", code, st)
	}
	if code, st := h.getStatus(alice, nil, "team-seat", "model=gemini-2.5-flash"); code != http.StatusOK || st.Limit != "2" {
		t.Fatalf("flash alice status (%d): %+v", code, st)
	}
	if code, st := h.getStatus(alice, nil, "team-seat", "model=gemini-2.5-pro"); code != http.StatusOK || st.Limit != "5" {
		t.Fatalf("pro alice status (%d): %+v", code, st)
	}
	if code, st := h.getStatus(h.identity("admin"), []models.IAMRole{models.RoleAdmin}, "team-seat", "scope_key="+url.QueryEscape("principal:"+bob.PrincipalID)+"&model=gemini-2.5-pro"); code != http.StatusOK || st.Limit != "2" {
		t.Fatalf("bob pro status should stay default 2 (%d): %+v", code, st)
	}

	// Alice gets 2 flash requests; 3rd flash request fails even though pro override is 5.
	for i := 1; i <= 2; i++ {
		if err := h.executeRequest(alice, "gemini-2.5-flash", fmt.Sprintf("a-flash-%d", i)); err != nil {
			t.Fatalf("alice flash %d failed: %v", i, err)
		}
	}
	err := h.executeRequest(alice, "gemini-2.5-flash", "a-flash-3")
	statusErr := quotaHostTestStatus(t, err, http.StatusTooManyRequests)
	if !strings.Contains(statusErr.Message, "remaining 0 requests") {
		t.Fatalf("expected remaining 0 requests in refusal, got %q", statusErr.Message)
	}

	// Alice can still execute 3 more pro requests (total 5 against partition counter).
	for i := 1; i <= 3; i++ {
		if err := h.executeRequest(alice, "gemini-2.5-pro", fmt.Sprintf("a-pro-%d", i)); err != nil {
			t.Fatalf("alice pro %d failed: %v", i, err)
		}
	}
	err = h.executeRequest(alice, "gemini-2.5-pro", "a-pro-4")
	quotaHostTestStatus(t, err, http.StatusTooManyRequests)

	// Bob only has base limit 2 on gemini-2.5-pro.
	for i := 1; i <= 2; i++ {
		if err := h.executeRequest(bob, "gemini-2.5-pro", fmt.Sprintf("b-pro-%d", i)); err != nil {
			t.Fatalf("bob pro %d failed: %v", i, err)
		}
	}
	err = h.executeRequest(bob, "gemini-2.5-pro", "b-pro-3")
	quotaHostTestStatus(t, err, http.StatusTooManyRequests)
}

func TestE2EBudgetAdjustmentsExpiringMidWindowTopUp(t *testing.T) {
	h := newE2EBudgetHarness(t, false)
	alice := h.identity("alice")

	h.putBudget(budgets.Budget{
		ID:        "monthly-seat",
		Partition: budgets.PartitionPerPrincipal,
		Limit:     budgets.Limit{Unit: budgets.UnitRequests, Amount: "2"},
		Window:    budgets.Window{Kind: budgets.WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Members:   budgets.Members{Principals: []string{alice.PrincipalID}},
	})

	for i := 1; i <= 2; i++ {
		if err := h.executeRequest(alice, "gemini-2.5-flash", fmt.Sprintf("base-%d", i)); err != nil {
			t.Fatalf("base request %d failed: %v", i, err)
		}
	}
	quotaHostTestStatus(t, h.executeRequest(alice, "gemini-2.5-flash", "base-3"), http.StatusTooManyRequests)

	expiresAt := h.currentTime().Add(10 * time.Minute)
	topUpRec := h.callAPI(h.identity("admin"), []models.IAMRole{models.RoleAdmin}, http.MethodPost, "/api/v1/budgets/monthly-seat/top-ups", map[string]any{
		"scope_key":  "principal:" + alice.PrincipalID,
		"amount":     "3",
		"expires_at": expiresAt,
		"reason":     "incident boost",
	})
	if topUpRec.Code != http.StatusCreated && topUpRec.Code != http.StatusOK {
		t.Fatalf("POST top-up -> %d: %s", topUpRec.Code, topUpRec.Body.String())
	}

	// Before expiry (now + 5m): limit=5, spent=2, remaining=3.
	h.advance(5 * time.Minute)
	alice = h.identity("alice")
	code, st := h.getStatus(alice, nil, "monthly-seat", "")
	if code != http.StatusOK || st.Limit != "5" || st.Spent != "2" || st.Remaining != "3" || st.OverLimit {
		t.Fatalf("expected active top-up limit 5 (%d): %+v", code, st)
	}
	if err := h.executeRequest(alice, "gemini-2.5-flash", "boost-1"); err != nil {
		t.Fatalf("request during active top-up failed: %v", err)
	}
	code, st = h.getStatus(alice, nil, "monthly-seat", "")
	if code != http.StatusOK || st.Limit != "5" || st.Spent != "3" || st.Remaining != "2" {
		t.Fatalf("expected spent 3 remaining 2 (%d): %+v", code, st)
	}

	// Exactly at ExpiresAt (now + 10m): top-up expires immediately.
	h.advance(5 * time.Minute)
	alice = h.identity("alice")
	code, st = h.getStatus(alice, nil, "monthly-seat", "")
	if code != http.StatusOK || st.Limit != "2" || st.Spent != "3" || st.Remaining != "0" || !st.OverLimit {
		t.Fatalf("expected expired top-up to revert limit to 2 (%d): %+v", code, st)
	}
	quotaHostTestStatus(t, h.executeRequest(alice, "gemini-2.5-flash", "after-expiry"), http.StatusTooManyRequests)
}

func TestE2EBudgetAdjustmentsUnpartitionedParentCapsChildWithLargeTopUp(t *testing.T) {
	h := newE2EBudgetHarness(t, false)
	alice := h.identity("alice")

	h.putBudget(budgets.Budget{
		ID:     "org-cap",
		Limit:  budgets.Limit{Unit: budgets.UnitRequests, Amount: "3"},
		Window: budgets.Window{Kind: budgets.WindowCalendar, Unit: "month", TimeZone: "UTC"},
	})
	h.putBudget(budgets.Budget{
		ID:        "seat-child",
		Parent:    "org-cap",
		Partition: budgets.PartitionPerPrincipal,
		Limit:     budgets.Limit{Unit: budgets.UnitRequests, Amount: "2"},
		Window:    budgets.Window{Kind: budgets.WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Members:   budgets.Members{Principals: []string{alice.PrincipalID}},
	})

	// Unpartitioned parent cannot receive adjustments.
	parentAdj := h.callAPI(h.identity("admin"), []models.IAMRole{models.RoleAdmin}, http.MethodPost, "/api/v1/budgets/org-cap/top-ups", map[string]any{
		"scope_key":  "principal:" + alice.PrincipalID,
		"amount":     "50",
		"expires_at": h.currentTime().Add(time.Hour),
	})
	if parentAdj.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when adjusting unpartitioned parent, got %d: %s", parentAdj.Code, parentAdj.Body.String())
	}

	// Give child a large top-up (+100).
	childTopUp := h.callAPI(h.identity("admin"), []models.IAMRole{models.RoleAdmin}, http.MethodPost, "/api/v1/budgets/seat-child/top-ups", map[string]any{
		"scope_key":  "principal:" + alice.PrincipalID,
		"amount":     "100",
		"expires_at": h.currentTime().Add(time.Hour),
		"reason":     "large child top-up",
	})
	if childTopUp.Code != http.StatusCreated && childTopUp.Code != http.StatusOK {
		t.Fatalf("child top-up -> %d: %s", childTopUp.Code, childTopUp.Body.String())
	}

	for i := 1; i <= 3; i++ {
		if err := h.executeRequest(alice, "gemini-2.5-flash", fmt.Sprintf("capped-%d", i)); err != nil {
			t.Fatalf("request %d within parent cap failed: %v", i, err)
		}
	}
	err := h.executeRequest(alice, "gemini-2.5-flash", "capped-4")
	statusErr := quotaHostTestStatus(t, err, http.StatusTooManyRequests)
	if !strings.Contains(statusErr.Message, "seat-child") {
		t.Fatalf("expected parent denial referencing child seat-child, got %q", statusErr.Message)
	}
	code, st := h.getStatus(alice, nil, "seat-child", "")
	if code != http.StatusOK || st.Limit != "102" || st.Spent != "3" || st.Remaining != "99" {
		t.Fatalf("unexpected child status (%d): %+v", code, st)
	}
}

func TestE2EBudgetAdjustmentsDirectoryBackedCallerFacts(t *testing.T) {
	h := newE2EBudgetHarness(t, true)
	source := auth.MembershipSource("https://accounts.google.com", "people")
	engGroup := quotaplex.GroupRef{Source: source, ID: "cloud-eng"}

	h.putBudget(budgets.Budget{
		ID:        "eng-budget",
		Partition: budgets.PartitionPerPrincipal,
		Limit:     budgets.Limit{Unit: budgets.UnitRequests, Amount: "5"},
		Window:    budgets.Window{Kind: budgets.WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Members:   budgets.Members{Groups: []quotaplex.GroupRef{engGroup}},
	})

	// Alice has NO JWT groups claim, only directory membership.
	aliceNoJWTGroups := h.identityWithoutJWTGroups("alice")
	h.directory.SetGroups(aliceNoJWTGroups.PrincipalID, engGroup)
	code, st := h.getStatus(aliceNoJWTGroups, nil, "eng-budget", "")
	if code != http.StatusOK || st.Limit != "5" {
		t.Fatalf("expected directory group to authorize /budgets/{id}/status (%d): %+v", code, st)
	}

	// Removing Alice from the directory group revokes access (404 non-member).
	h.directory.SetGroups(aliceNoJWTGroups.PrincipalID)
	code, _ = h.getStatus(aliceNoJWTGroups, nil, "eng-budget", "")
	if code != http.StatusNotFound {
		t.Fatalf("expected 404 after directory group removal, got %d", code)
	}

	// Directory outage must fail closed (503) even when JWT claim carries cloud-eng.
	h.directory.SetFail(true)
	aliceWithJWTGroups := h.identity("alice", "cloud-eng")
	code, _ = h.getStatus(aliceWithJWTGroups, nil, "eng-budget", "")
	if code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 fail-closed on directory outage, got %d", code)
	}
}

type e2eStaticSecretResolver map[string]string

func (s e2eStaticSecretResolver) Resolve(_ context.Context, tenant, ref string) (string, error) {
	v, ok := s[tenant+"/"+ref]
	if !ok {
		return "", errors.New("secret not found")
	}
	return v, nil
}

func TestE2EConnectedHandlerDelegatedOAuthFlow(t *testing.T) {
	const (
		clientSecret  = "super-secret-oauth-client-value"
		accessSecret  = "delegated-access-token-secret-xyz"
		refreshSecret = "delegated-refresh-token-secret-xyz"
		idSecret      = "delegated-id-token-secret-xyz"
	)

	var (
		mu                sync.Mutex
		expectedChallenge string
		now               = time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	)
	clockFn := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}

	var sessionPolicy atomic.Bool
	oauthSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/token" || r.ParseForm() != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.PostForm.Get("grant_type") == "refresh_token" {
			w.Header().Set("Content-Type", "application/json")
			if sessionPolicy.Load() {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = fmt.Fprintf(w, `{"error":"invalid_grant","error_subtype":"invalid_rapt","error_description":%q}`, refreshSecret)
			} else {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = fmt.Fprintf(w, `{"error":"invalid_client","error_description":%q}`, clientSecret)
			}
			return
		}
		if r.PostForm.Get("grant_type") != "authorization_code" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		verifier := r.PostForm.Get("code_verifier")
		sum := sha256.Sum256([]byte(verifier))
		gotChal := base64.RawURLEncoding.EncodeToString(sum[:])
		mu.Lock()
		wantChal := expectedChallenge
		mu.Unlock()
		if verifier == "" || gotChal != wantChal || r.PostForm.Get("client_secret") != clientSecret {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"access_token":%q,"refresh_token":%q,"id_token":%q,"token_type":"Bearer","expires_in":300,"scope":"https://www.googleapis.com/auth/drive.readonly"}`,
			accessSecret, refreshSecret, idSecret)
	}))
	t.Cleanup(oauthSrv.Close)

	var upstreamModelAuth atomic.Value
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamModelAuth.Store(r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"candidates":[{"content":{"parts":[{"text":"ok"}]}}]}`)
	}))
	t.Cleanup(modelSrv.Close)

	var upstreamAgentAuth atomic.Value
	agentSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamAgentAuth.Store(r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"text\":\"ok\"}\n\n")
	}))
	t.Cleanup(agentSrv.Close)

	brokerConfig := identityplex.OAuthBrokerConfig{
		HTTP: oauthSrv.Client(),
		Secrets: e2eStaticSecretResolver{
			"tenant-a/ws-client-secret": clientSecret,
		},
		Sessions: identityplex.NewMemorySessionSecretStore(),
		Clock:    clockFn,
	}
	newReplica := func() *identityplex.OAuthBroker {
		broker, err := identityplex.NewOAuthBroker(brokerConfig)
		if err != nil {
			t.Fatalf("NewOAuthBroker: %v", err)
		}
		t.Cleanup(broker.Close)
		return broker
	}
	broker := newReplica()
	prof := identityplex.OAuthProfile{
		ID:                    "google-ws",
		DisplayName:           "Google Workspace",
		Preset:                identityplex.OAuthPresetGoogleWorkspace,
		Issuer:                oauthSrv.URL,
		AuthorizationEndpoint: oauthSrv.URL + "/auth",
		TokenEndpoint:         oauthSrv.URL + "/token",
		ClientID:              "client-a",
		ClientSecretRef:       "ws-client-secret",
		Scopes:                []string{"https://www.googleapis.com/auth/drive.readonly"},
		RedirectURIs:          []string{"http://127.0.0.1:9000/cb"},
		PKCERequired:          true,
		HostedDomain:          "example.com",
		AccessTypeOffline:     true,
	}

	rt, err := connections.New(connections.Config{
		Network: endpointpolicy.Config{
			AllowLoopback:  true,
			AllowedOrigins: []string{modelSrv.URL, agentSrv.URL},
		},
		Identities: []connections.Identity{
			{
				ID:              "delegated-id",
				TenantID:        "tenant-a",
				Type:            "delegated-oauth",
				OAuthProfileRef: "google-ws",
				AllowedOrigins:  []string{modelSrv.URL, agentSrv.URL},
			},
		},
	}, nil)
	if err != nil {
		t.Fatalf("connections.New: %v", err)
	}
	rt.OAuthBroker = broker
	rt.OAuthProfiles = func(_ context.Context, tenant, profileRef string) (identityplex.OAuthProfile, error) {
		if tenant == "tenant-a" && profileRef == "google-ws" {
			return prof, nil
		}
		return identityplex.OAuthProfile{}, errors.New("profile not found")
	}

	store := resources.NewMemoryStore()
	var genOp modelapi.Operation
	for _, op := range modelapi.GoogleOperations() {
		if op.ID == "models.generateContent" {
			genOp = op
			break
		}
	}
	surfSpec, err := json.Marshal(ModelConnection{
		Surface: modelapi.Surface{
			ID:         "surf-oauth",
			Protocol:   "google-gemini",
			Origin:     modelSrv.URL,
			APIVersion: "v1beta1",
			Project:    "proj-1",
			Location:   "us-central1",
			Publisher:  "google",
			Models:     []string{"gemini-2.5-flash"},
			Operations: []modelapi.Operation{genOp},
		},
		IdentityRef: "delegated-id",
	})
	if err != nil {
		t.Fatalf("marshal model connection: %v", err)
	}
	if _, err := store.Put(context.Background(), resources.Record{
		TenantID: "tenant-a",
		Kind:     "model-surface",
		ID:       "surf-oauth",
		Spec:     surfSpec,
	}, 0); err != nil {
		t.Fatalf("put model-surface: %v", err)
	}

	agentSpec, err := json.Marshal(cloudagents.Connection{
		ID:             "agent-oauth",
		TenantID:       "tenant-a",
		Provider:       cloudagents.GoogleRuntime,
		Endpoint:       agentSrv.URL,
		IdentityRef:    "delegated-id",
		ResourceID:     "projects/proj-1/locations/us-central1/reasoningEngines/re-1",
		GovernanceMode: "invocation",
	})
	if err != nil {
		t.Fatalf("marshal agent connection: %v", err)
	}
	if _, err := store.Put(context.Background(), resources.Record{
		TenantID: "tenant-a",
		Kind:     "agent-connection",
		ID:       "agent-oauth",
		Spec:     agentSpec,
	}, 0); err != nil {
		t.Fatalf("put agent-connection: %v", err)
	}

	handler := NewConnectedHandler(store, rt, func(*http.Request) (string, error) { return "tenant-a", nil }, nil, true)
	handler.authorizationClock = clockFn
	r := chi.NewRouter()
	r.Use(RequestID)
	r.Handle("/api/v1/llm/native/{id}/*", http.HandlerFunc(handler.NativeModel))
	r.Post("/api/v1/agents/{id}/invoke", handler.InvokeAgent)

	// Extract an IAP identity with NO raw Bearer token in context and NO TenantBinding in context.
	iapValidator := auth.NewWIFValidator(registry.NewMemoryStore(), auth.WIFConfig{
		AcceptIAPHeader:     true,
		RequiredIAPAudience: "/projects/1/apps/app",
		Sources: []auth.IdentitySource{
			{
				Issuer:      "https://cloud.google.com/iap",
				Audience:    "/projects/1/apps/app",
				PoolID:      "people",
				IsWorkforce: true,
				Verifier: quotaHostTestVerifier{claims: map[string]any{
					"iss": "https://cloud.google.com/iap",
					"aud": "/projects/1/apps/app",
					"sub": "alice-iap",
					"iat": json.Number(strconv.FormatInt(now.Add(-time.Minute).Unix(), 10)),
					"exp": json.Number(strconv.FormatInt(now.Add(time.Hour).Unix(), 10)),
				}},
			},
		},
		Now: clockFn,
	})
	iapHeader := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"ES256"}`))
	iapPayload := base64.RawURLEncoding.EncodeToString([]byte(`{"iss":"https://cloud.google.com/iap","aud":"/projects/1/apps/app","sub":"alice-iap"}`))
	iapJWT := iapHeader + "." + iapPayload + ".sig"
	iapReq := httptest.NewRequest(http.MethodPost, "/", nil)
	iapReq.Header.Set("X-Goog-IAP-JWT-Assertion", iapJWT)
	iapIdentity, iapCtx, err := iapValidator.ExtractIdentityWithContext(iapReq)
	if err != nil {
		t.Fatalf("ExtractIdentityWithContext: %v", err)
	}
	if _, _, hasRaw := auth.RawBearerFromContext(iapCtx); hasRaw {
		t.Fatal("expected IAP mode to exclude raw inbound bearer token from context")
	}
	iapAccess := &models.ResolvedAccess{
		Identity: *iapIdentity,
		Scopes: []string{
			"llm:surface:surf-oauth:models.generateContent",
			"llm:model:gemini-2.5-flash",
			"a2a:agent:agent-oauth:stream-query",
		},
	}

	callHandler := func(method, path string, body []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		ctx := context.WithValue(iapCtx, keyWIFIdentity, iapIdentity)
		ctx = context.WithValue(ctx, keyWIFAccess, iapAccess)
		req = req.WithContext(ctx)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	modelPath := "/api/v1/llm/native/surf-oauth/v1beta1/projects/proj-1/locations/us-central1/publishers/google/models/gemini-2.5-flash:generateContent"
	modelBody := []byte(`{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`)
	agentPath := "/api/v1/agents/agent-oauth/invoke"
	agentBody := []byte(`{"operation":"stream-query","payload":{"input":"hello"}}`)

	assertOAuth401 := func(label string, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: expected 401 DELEGATED_OAUTH_REQUIRED, got %d: %s", label, rec.Code, rec.Body.String())
		}
		www := rec.Header().Get("WWW-Authenticate")
		if !strings.Contains(www, `error="delegated_oauth_required"`) ||
			!strings.Contains(www, `oauth_profile_ref="google-ws"`) ||
			!strings.Contains(www, `authorize_path="/api/v1/identity/oauth-profiles/google-ws/authorize"`) {
			t.Fatalf("%s: unexpected WWW-Authenticate header %q (body=%s)", label, www, rec.Body.String())
		}
		var apiErr models.APIError
		if err := json.Unmarshal(rec.Body.Bytes(), &apiErr); err != nil {
			t.Fatalf("%s: decode 401 APIError: %v (%s)", label, err, rec.Body.String())
		}
		if apiErr.Code != "DELEGATED_OAUTH_REQUIRED" {
			t.Fatalf("%s: unexpected code %q", label, apiErr.Code)
		}
		if apiErr.Details["oauth_profile_ref"] != "google-ws" || apiErr.Details["authorize_path"] != "/api/v1/identity/oauth-profiles/google-ws/authorize" {
			t.Fatalf("%s: missing discovery details: %#v", label, apiErr.Details)
		}
		rawAll := rec.Body.String() + www
		for _, secret := range []string{clientSecret, accessSecret, refreshSecret, idSecret} {
			if strings.Contains(rawAll, secret) {
				t.Fatalf("%s: leaked secret in 401 response", label)
			}
		}
	}

	// Step A: without OAuth grant, both NativeModel and InvokeAgent fail with 401 DELEGATED_OAUTH_REQUIRED.
	assertOAuth401("NativeModel pre-auth", callHandler(http.MethodPost, modelPath, modelBody))
	assertOAuth401("InvokeAgent pre-auth", callHandler(http.MethodPost, agentPath, agentBody))

	// Step B: authorize principal via OAuthBroker PKCE flow.
	start, err := broker.StartAuthorization(context.Background(), "tenant-a", iapIdentity.PrincipalID, prof, "http://127.0.0.1:9000/cb")
	if err != nil {
		t.Fatalf("StartAuthorization: %v", err)
	}
	u, err := url.Parse(start.AuthorizationURL)
	if err != nil {
		t.Fatalf("parse AuthorizationURL: %v", err)
	}
	mu.Lock()
	expectedChallenge = u.Query().Get("code_challenge")
	mu.Unlock()
	if _, err := broker.CompleteAuthorization(context.Background(), "tenant-a", iapIdentity.PrincipalID, prof, "auth-code-1", start.State); err != nil {
		t.Fatalf("CompleteAuthorization: %v", err)
	}

	// Step C: with user OAuth grant, both NativeModel and InvokeAgent succeed without a raw inbound Bearer token.
	mRec := callHandler(http.MethodPost, modelPath, modelBody)
	if mRec.Code != http.StatusOK {
		t.Fatalf("NativeModel post-auth -> %d: %s", mRec.Code, mRec.Body.String())
	}
	if got := upstreamModelAuth.Load(); got != "Bearer "+accessSecret {
		t.Fatalf("NativeModel upstream auth = %v, want Bearer %s", got, accessSecret)
	}

	aRec := callHandler(http.MethodPost, agentPath, agentBody)
	if aRec.Code != http.StatusOK {
		t.Fatalf("InvokeAgent post-auth -> %d: %s", aRec.Code, aRec.Body.String())
	}
	if got := upstreamAgentAuth.Load(); got != "Bearer "+accessSecret {
		t.Fatalf("InvokeAgent upstream auth = %v, want Bearer %s", got, accessSecret)
	}

	// Client configuration errors preserve the grant. The next refresh can
	// therefore identify a session policy refusal for this same principal. It
	// runs on another replica, because this one leaves the provider alone now.
	mu.Lock()
	now = now.Add(5 * time.Minute)
	mu.Unlock()
	failed := callHandler(http.MethodPost, modelPath, modelBody)
	if failed.Code != http.StatusServiceUnavailable || failed.Header().Get("WWW-Authenticate") != "" || strings.Contains(failed.Body.String(), clientSecret) {
		t.Fatalf("client failure returned %d, expected 503 without a user challenge", failed.Code)
	}
	sessionPolicy.Store(true)
	rt.OAuthBroker = newReplica()
	denied := callHandler(http.MethodPost, modelPath, modelBody)
	assertOAuth401("session policy", denied)
	var problem models.APIError
	if err := json.Unmarshal(denied.Body.Bytes(), &problem); err != nil || problem.Details["reason"] != "invalid_rapt" {
		t.Fatal("missing session policy reason")
	}
	for _, field := range []string{"session policy", "aiplex identity authorize google-ws", "POST /api/v1/identity/oauth-profiles/google-ws/authorize"} {
		if !strings.Contains(problem.Message, field) {
			t.Errorf("missing %q in consent guidance", field)
		}
	}
	if !strings.Contains(denied.Header().Get("WWW-Authenticate"), "invalid_rapt") {
		t.Error("challenge lost policy reason")
	}
	// Access points translate APIError to the native wire format while
	// preserving both actionable message text and structured ErrorInfo details.
	rec := httptest.NewRecorder()
	rec.Header().Set("Content-Type", "application/json")
	wire := &nativeErrorWriter{ResponseWriter: rec, protocol: WireGenAI}
	wire.WriteHeader(denied.Code)
	_, _ = wire.Write(denied.Body.Bytes())
	wire.finish()
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "invalid_rapt") || !strings.Contains(rec.Body.String(), "aiplex identity authorize google-ws") {
		t.Fatal("native consent response lost the recovery action")
	}
	var nativeResp struct {
		Error struct {
			Details []struct {
				Type     string            `json:"@type"`
				Reason   string            `json:"reason"`
				Domain   string            `json:"domain"`
				Metadata map[string]string `json:"metadata"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &nativeResp); err != nil {
		t.Fatalf("decode native consent response: %v", err)
	}
	if len(nativeResp.Error.Details) != 1 {
		t.Fatalf("native consent details = %+v, want 1 ErrorInfo entry", nativeResp.Error.Details)
	}
	info := nativeResp.Error.Details[0]
	if info.Reason != "DELEGATED_OAUTH_REQUIRED" || info.Domain != "aiplex" ||
		info.Metadata["reason"] != "invalid_rapt" ||
		info.Metadata["reauth_cause"] != "session_policy" ||
		info.Metadata["oauth_profile_ref"] != "google-ws" ||
		info.Metadata["authorize_path"] != "/api/v1/identity/oauth-profiles/google-ws/authorize" ||
		info.Metadata["retryable"] != "false" {
		t.Fatalf("native consent ErrorInfo = %+v, want structured invalid_rapt metadata", info)
	}
}
