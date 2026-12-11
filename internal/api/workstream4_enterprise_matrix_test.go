package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi/bridge"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

type ws4UserSpec struct {
	sub    string
	groups []any
}

type ws4UpstreamCall struct {
	Method string
	Path   string
	Body   string
}

type ws4Harness struct {
	t        *testing.T
	router   http.Handler
	handler  *ConnectedHandler
	resStore resources.Store
	iamStore *registry.MemoryStore
	qStore   quotaplex.Store
	upstream *httptest.Server

	clockMu sync.Mutex
	curNow  time.Time

	callsMu sync.Mutex
	calls   []ws4UpstreamCall
	callCnt atomic.Int64
}

func (w *ws4Harness) now() time.Time {
	w.clockMu.Lock()
	defer w.clockMu.Unlock()
	return w.curNow
}

func (w *ws4Harness) advance(d time.Duration) {
	w.clockMu.Lock()
	w.curNow = w.curNow.Add(d)
	w.clockMu.Unlock()
}

func (w *ws4Harness) upstreamCalls() []ws4UpstreamCall {
	w.callsMu.Lock()
	defer w.callsMu.Unlock()
	out := make([]ws4UpstreamCall, len(w.calls))
	copy(out, w.calls)
	return out
}

func (w *ws4Harness) do(method, path, token, body string, extraHeaders ...string) *httptest.ResponseRecorder {
	w.t.Helper()
	var bodyReader io.Reader
	if body != "" {
		bodyReader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, bodyReader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(extraHeaders); i += 2 {
		req.Header.Set(extraHeaders[i], extraHeaders[i+1])
	}
	rec := httptest.NewRecorder()
	w.router.ServeHTTP(rec, req)
	return rec
}

func ws4PutResource(t *testing.T, store resources.Store, kind, id string, spec any) {
	t.Helper()
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatalf("marshal %s/%s: %v", kind, id, err)
	}
	if _, err := store.Put(context.Background(), resources.Record{
		TenantID: "tenant",
		Kind:     kind,
		ID:       id,
		Spec:     raw,
	}, 0); err != nil {
		t.Fatalf("put %s/%s: %v", kind, id, err)
	}
}

func ws4PutBudget(t *testing.T, h *ws4Harness, adminTok string, b budgets.Budget) {
	t.Helper()
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatalf("marshal budget %s: %v", b.ID, err)
	}
	rec := h.do(http.MethodPut, "/api/v1/budgets/"+b.ID, adminTok, string(raw))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/budgets/%s failed: status=%d body=%s", b.ID, rec.Code, rec.Body.String())
	}
}

func ws4GetBudgetStatus(t *testing.T, h *ws4Harness, adminTok, id, scopeKey string) BudgetStatus {
	t.Helper()
	path := "/api/v1/budgets/" + id + "/status"
	if scopeKey != "" {
		path += "?scope_key=" + scopeKey
	}
	rec := h.do(http.MethodGet, path, adminTok, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s failed: status=%d body=%s", path, rec.Code, rec.Body.String())
	}
	var status BudgetStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatalf("decode status %s: %v body=%s", path, err, rec.Body.String())
	}
	return status
}

func ws4PreviewBudget(t *testing.T, h *ws4Harness, adminTok string, req BudgetPreviewRequest) BudgetPreview {
	t.Helper()
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal preview request: %v", err)
	}
	rec := h.do(http.MethodPost, "/api/v1/budgets/preview", adminTok, string(raw))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/budgets/preview failed: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out BudgetPreview
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode preview: %v body=%s", err, rec.Body.String())
	}
	return out
}

func ws4NewHarness(
	t *testing.T,
	startNow time.Time,
	users map[string]ws4UserSpec,
	roles []*models.RoleBinding,
	policyFn func(upstreamURL string) (quotaplex.Policy, []QuotaBinding),
) *ws4Harness {
	t.Helper()
	h := &ws4Harness{
		t:        t,
		resStore: resources.NewMemoryStore(),
		iamStore: registry.NewMemoryStore(),
		qStore:   quotaplex.NewMemoryStore(),
		curNow:   startNow.UTC(),
	}
	h.upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		h.callsMu.Lock()
		h.calls = append(h.calls, ws4UpstreamCall{
			Method: r.Method,
			Path:   r.URL.Path,
			Body:   string(raw),
		})
		h.callsMu.Unlock()
		h.callCnt.Add(1)

		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, ":rawPredict"):
			_, _ = io.WriteString(w, `{"id":"msg_vertex_3p","type":"message","role":"assistant","content":[{"type":"text","text":"3p claude ok"}]}`)
		case strings.HasSuffix(r.URL.Path, ":countTokens"):
			_, _ = io.WriteString(w, `{"totalTokens":12}`)
		default:
			_, _ = io.WriteString(w, `{"candidates":[{"finishReason":"STOP","content":{"role":"model","parts":[{"text":"vertex ok"}]}}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":2,"totalTokenCount":6}}`)
		}
	}))
	t.Cleanup(h.upstream.Close)

	for _, rb := range roles {
		if err := h.iamStore.PutRoleBinding(context.Background(), rb); err != nil {
			t.Fatalf("PutRoleBinding %s: %v", rb.ID, err)
		}
	}

	verifier := multiCallerVerifier{
		now: h.now,
		users: func() map[string]struct {
			sub    string
			groups []any
		} {
			m := make(map[string]struct {
				sub    string
				groups []any
			}, len(users))
			for tok, u := range users {
				m[tok] = struct {
					sub    string
					groups []any
				}{sub: u.sub, groups: u.groups}
			}
			return m
		}(),
	}
	validator := auth.NewWIFValidator(h.iamStore, auth.WIFConfig{
		Verifier:        verifier,
		TrustedIssuers:  []string{apIssuer},
		WorkforcePoolID: "people",
		IsWorkforce:     true,
		Now:             h.now,
	})

	t.Setenv("WS4_UPSTREAM_BEARER", "ws4-upstream-operator-token")
	rt, err := connections.New(connections.Config{
		Network: endpointpolicy.Config{
			AllowedOrigins: []string{h.upstream.URL},
			AllowLoopback:  true,
		},
		Identities: []connections.Identity{
			{
				ID:             "vertex-sa",
				TenantID:       "tenant",
				Type:           "bearer-env",
				TokenEnv:       "WS4_UPSTREAM_BEARER",
				AllowedOrigins: []string{h.upstream.URL},
			},
		},
	}, nil)
	if err != nil {
		t.Fatalf("connections.New: %v", err)
	}

	policy, bindings := policyFn(h.upstream.URL)
	qHost, err := NewQuotaHost(context.Background(), QuotaHostConfig{
		Tenants:  []QuotaTenantConfig{{Policy: policy, Activate: true}},
		Bindings: bindings,
	}, h.qStore, h.now, nil, nil)
	if err != nil {
		t.Fatalf("NewQuotaHost: %v", err)
	}

	ch := NewConnectedHandler(h.resStore, rt, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
	ch.Quota = qHost
	ch.ResolveAccess = validator.SyncUserScopes
	ch.clock = h.now
	ch.authorizationClock = h.now
	ch.AttachBudgets()
	if cache := ch.budgetCache(); cache != nil {
		cache.Now = h.now
	}
	ch.AttachBudgetAdjustments()
	if adjCache := ch.budgetAdjustmentCache(); adjCache != nil {
		adjCache.Now = h.now
	}
	_ = attachLedger(t, ch)

	router := chi.NewRouter()
	router.Use(RequestID, NativeKeyHeaders, WIFAuthMode(validator, false))
	ch.MountAccessPointEndpoints(router)
	router.Route("/api/v1", func(r chi.Router) {
		r.Use(RequireIdentity(false))
		ch.MountBudgets(r)
		ch.MountAccessPoints(r)
	})
	h.handler = ch
	h.router = router
	return h
}

func TestWorkstream4NonUniformCustomGroupWindowsAndExpiringTopUp(t *testing.T) {
	// Start on 2026-06-10T10:00:00Z (= 2026-06-10T19:00:00+09:00 in Asia/Tokyo):
	// - 5h rolling:       [2026-06-10T05:00:00Z, 2026-06-10T10:00:00Z]
	// - 14d anchored:     [2026-06-01T00:00:00Z, 2026-06-15T00:00:00Z)
	// - day-15 JST month: [2026-05-14T15:00:00Z, 2026-06-14T15:00:00Z)
	startNow := time.Date(2026, 6, 10, 10, 0, 0, 0, time.UTC)

	tokAdmin := testSignedJWT("admin")
	tokAlice := testSignedJWT("alice") // multi-group: eng-burst (10) + partner-sprint (20) -> partner-sprint wins
	tokDave := testSignedJWT("dave")   // eng-burst only (10)
	tokTied := testSignedJWT("tied")   // partner-sprint (20) + partner-tie (20) -> 409 QUOTA_BUDGET_AMBIGUOUS

	allScopes := []string{
		"llm:model:gemini-2.5-pro",
		"llm:surface:vertex-matrix:*",
	}
	roles := []*models.RoleBinding{
		{ID: "admins", Group: "admins", Role: models.RoleAdmin, Scopes: append([]string{"aiplex:quota:*"}, allScopes...)},
		{ID: "eng-burst", Group: "eng-burst", Role: models.RoleViewer, Scopes: allScopes},
		{ID: "partner-sprint", Group: "partner-sprint", Role: models.RoleViewer, Scopes: allScopes},
		{ID: "ops-billing", Group: "ops-billing", Role: models.RoleViewer, Scopes: allScopes},
		{ID: "partner-tie", Group: "partner-tie", Role: models.RoleViewer, Scopes: allScopes},
	}
	users := map[string]ws4UserSpec{
		tokAdmin: {sub: "admin", groups: []any{"admins"}},
		tokAlice: {sub: "alice", groups: []any{"eng-burst", "partner-sprint"}},
		tokDave:  {sub: "dave", groups: []any{"eng-burst"}},
		tokTied:  {sub: "tied", groups: []any{"partner-sprint", "partner-tie"}},
	}

	h := ws4NewHarness(t, startNow, users, roles, func(string) (quotaplex.Policy, []QuotaBinding) {
		policy := quotaplex.Policy{
			Version:     quotaplex.Version,
			TenantID:    "tenant",
			ID:          "ws4-windows-policy",
			Revision:    1,
			EffectiveAt: startNow.Add(-48 * time.Hour),
			Meters: map[string]quotaplex.Meter{
				"requests": {ID: "requests", Unit: "requests", Billable: true},
				"usd":      {ID: "usd", Unit: "money", Currency: "USD", Scale: 6},
			},
			PriceBooks: []quotaplex.PriceBook{
				{
					ID:       "vertex-matrix-usd",
					Revision: 1,
					Match:    quotaplex.Match{ResourceID: "vertex-matrix"},
					Prices: []quotaplex.UnitPrice{
						// $1.00 per admitted call on vertex-matrix
						{MeterID: "requests", MoneyMeterID: "usd", Numerator: 1_000_000, Denominator: 1},
					},
				},
			},
			Accounts: []quotaplex.Account{{ID: "corp", TenantWide: true}},
			Concurrency: []quotaplex.ConcurrencyRule{
				{ID: "tenant-conc", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 16},
			},
		}
		bindings := []QuotaBinding{
			{
				ID:               "vertex-matrix-gen",
				TenantID:         "tenant",
				Plane:            "llmplex",
				ResourceID:       "vertex-matrix",
				OperationID:      "models.generateContent",
				Provider:         "google",
				Model:            "gemini-2.5-pro",
				ModelVersion:     "gemini-2.5-pro",
				Profile:          quotaProfileRequests,
				FundingAccountID: "corp",
				Meters:           map[string]string{"requests": "requests"},
			},
		}
		return policy, bindings
	})

	ops, err := modelapi.SelectOperations("models.generateContent")
	if err != nil {
		t.Fatalf("SelectOperations: %v", err)
	}
	ws4PutResource(t, h.resStore, "model-surface", "vertex-matrix", ModelConnection{
		Surface: modelapi.Surface{
			ID:         "vertex-matrix",
			Protocol:   "google-genai",
			Origin:     h.upstream.URL,
			APIVersion: "v1",
			Project:    "proj",
			Location:   "us-central1",
			Publisher:  "google",
			Models:     []string{"gemini-2.5-pro"},
			Operations: ops,
		},
		IdentityRef: "vertex-sa",
	})
	ws4PutResource(t, h.resStore, AccessPointKind, "ap-matrix", AccessPoint{
		ID:          "ap-matrix",
		DisplayName: "Enterprise Matrix AP",
		CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{
			{Name: "gemini-2.5-pro", SurfaceRef: "vertex-matrix", NativeModel: "gemini-2.5-pro"},
		},
	})

	groupSrc := auth.MembershipSource(apIssuer, "people")
	grpRef := func(id string) quotaplex.GroupRef { return quotaplex.GroupRef{Source: groupSrc, ID: id} }

	// Shared unpartitioned organizational ceiling + three non-uniform per_principal override_group tiers
	// sharing counter_scope="budget" so distinct window shapes coexist cleanly.
	orgParent := budgets.Budget{
		ID:            "org-cap",
		DisplayName:   "Organization Cap",
		Limit:         budgets.Limit{Unit: budgets.UnitCost, Currency: "USD", Amount: "100.00"},
		Window:        budgets.Window{Kind: budgets.WindowCalendar, Unit: "month", TimeZone: "UTC"},
		OnUnknownCost: budgets.OnUnknownCostDeny,
	}
	groupA := budgets.Budget{
		ID:            "eng-burst",
		DisplayName:   "Eng Burst (5h Rolling)",
		Parent:        "org-cap",
		Limit:         budgets.Limit{Unit: budgets.UnitCost, Currency: "USD", Amount: "5.00"},
		Window:        budgets.Window{Kind: budgets.WindowRolling, Hours: 5},
		Partition:     budgets.PartitionPerPrincipal,
		OverrideGroup: "dept-tier",
		CounterScope:  budgets.CounterScopeBudget,
		Precedence:    10,
		OnUnknownCost: budgets.OnUnknownCostDeny,
		Members:       budgets.Members{Groups: []quotaplex.GroupRef{grpRef("eng-burst")}},
	}
	groupB := budgets.Budget{
		ID:            "partner-sprint",
		DisplayName:   "Partner Sprint (14d Anchored)",
		Parent:        "org-cap",
		Limit:         budgets.Limit{Unit: budgets.UnitCost, Currency: "USD", Amount: "2.00"},
		Window:        budgets.Window{Kind: budgets.WindowTumbling, Hours: 14 * 24, Anchor: "2026-06-01T00:00:00Z"},
		Partition:     budgets.PartitionPerPrincipal,
		OverrideGroup: "dept-tier",
		CounterScope:  budgets.CounterScopeBudget,
		Precedence:    20,
		OnUnknownCost: budgets.OnUnknownCostDeny,
		Members:       budgets.Members{Groups: []quotaplex.GroupRef{grpRef("partner-sprint")}},
	}
	groupC := budgets.Budget{
		ID:            "ops-billing",
		DisplayName:   "Ops Billing (Day-15 JST)",
		Parent:        "org-cap",
		Limit:         budgets.Limit{Unit: budgets.UnitCost, Currency: "USD", Amount: "20.00"},
		Window:        budgets.Window{Kind: budgets.WindowCalendar, Unit: "month", TimeZone: "Asia/Tokyo", DayOfMonth: 15},
		Partition:     budgets.PartitionPerPrincipal,
		OverrideGroup: "dept-tier",
		CounterScope:  budgets.CounterScopeBudget,
		Precedence:    30,
		OnUnknownCost: budgets.OnUnknownCostDeny,
		Members:       budgets.Members{Groups: []quotaplex.GroupRef{grpRef("ops-billing")}},
	}
	for _, b := range []budgets.Budget{orgParent, groupA, groupB, groupC} {
		ws4PutBudget(t, h, tokAdmin, b)
	}

	// 1. Preview single-group window resolutions and window_start / window_end boundaries.
	findDraw := func(draws []BudgetPreviewDraw, id string) (BudgetPreviewDraw, bool) {
		for _, d := range draws {
			if d.ID == id {
				return d, true
			}
		}
		return BudgetPreviewDraw{}, false
	}

	prevA := ws4PreviewBudget(t, h, tokAdmin, BudgetPreviewRequest{
		Subject:     BudgetPreviewSubject{Groups: []quotaplex.GroupRef{grpRef("eng-burst")}},
		AccessPoint: "ap-matrix",
		Surface:     "vertex-matrix",
		Model:       "gemini-2.5-pro",
	})
	drawA, okA := findDraw(prevA.Draws, "eng-burst")
	if !okA || drawA.WindowStart == nil || drawA.WindowEnd == nil {
		t.Fatalf("missing rolling eng-burst draw/window: %+v", prevA)
	}
	wantAEnd := startNow.Truncate(10 * time.Minute).Add(10 * time.Minute)
	wantAStart := wantAEnd.Add(-5 * time.Hour)
	if !drawA.WindowStart.Equal(wantAStart) || !drawA.WindowEnd.Equal(wantAEnd) {
		t.Fatalf("eng-burst 5h rolling mismatch: got [%s, %s], want [%s, %s]", drawA.WindowStart, drawA.WindowEnd, wantAStart, wantAEnd)
	}

	prevB := ws4PreviewBudget(t, h, tokAdmin, BudgetPreviewRequest{
		Subject:     BudgetPreviewSubject{Groups: []quotaplex.GroupRef{grpRef("partner-sprint")}},
		AccessPoint: "ap-matrix",
		Surface:     "vertex-matrix",
		Model:       "gemini-2.5-pro",
	})
	drawB, okB := findDraw(prevB.Draws, "partner-sprint")
	if !okB || drawB.WindowStart == nil || drawB.WindowEnd == nil {
		t.Fatalf("missing 14d anchored partner-sprint draw/window: %+v", prevB)
	}
	wantBStart := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	wantBEnd := time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC)
	if !drawB.WindowStart.Equal(wantBStart) || !drawB.WindowEnd.Equal(wantBEnd) {
		t.Fatalf("partner-sprint 14d anchored mismatch: got [%s, %s], want [%s, %s]", drawB.WindowStart, drawB.WindowEnd, wantBStart, wantBEnd)
	}

	prevC := ws4PreviewBudget(t, h, tokAdmin, BudgetPreviewRequest{
		Subject:     BudgetPreviewSubject{Groups: []quotaplex.GroupRef{grpRef("ops-billing")}},
		AccessPoint: "ap-matrix",
		Surface:     "vertex-matrix",
		Model:       "gemini-2.5-pro",
	})
	drawC, okC := findDraw(prevC.Draws, "ops-billing")
	if !okC || drawC.WindowStart == nil || drawC.WindowEnd == nil {
		t.Fatalf("missing day-15 JST ops-billing draw/window: %+v", prevC)
	}
	tokyo := time.FixedZone("JST", 9*3600)
	wantCStart := time.Date(2026, 5, 15, 0, 0, 0, 0, tokyo).UTC()
	wantCEnd := time.Date(2026, 6, 15, 0, 0, 0, 0, tokyo).UTC()
	if !drawC.WindowStart.Equal(wantCStart) || !drawC.WindowEnd.Equal(wantCEnd) {
		t.Fatalf("ops-billing day-15 Asia/Tokyo mismatch: got [%s, %s], want [%s, %s]", drawC.WindowStart, drawC.WindowEnd, wantCStart, wantCEnd)
	}

	// 2. Preview multi-group precedence: partner-sprint (20) supersedes eng-burst (10) under dept-tier.
	prevAB := ws4PreviewBudget(t, h, tokAdmin, BudgetPreviewRequest{
		Subject:     BudgetPreviewSubject{Groups: []quotaplex.GroupRef{grpRef("eng-burst"), grpRef("partner-sprint")}},
		AccessPoint: "ap-matrix",
		Surface:     "vertex-matrix",
		Model:       "gemini-2.5-pro",
	})
	if len(prevAB.Conflicts) != 0 {
		t.Fatalf("unexpected conflicts on distinct precedences: %+v", prevAB.Conflicts)
	}
	if _, ok := findDraw(prevAB.Draws, "partner-sprint"); !ok {
		t.Fatalf("expected partner-sprint to win preview draws: %+v", prevAB.Draws)
	}
	if _, ok := findDraw(prevAB.Draws, "org-cap"); !ok {
		t.Fatalf("expected org-cap ancestor draw in preview: %+v", prevAB.Draws)
	}
	if _, ok := findDraw(prevAB.Draws, "eng-burst"); ok {
		t.Fatalf("superseded eng-burst must not appear in winning draws: %+v", prevAB.Draws)
	}
	if len(prevAB.Superseded) != 1 || prevAB.Superseded[0].ID != "eng-burst" || prevAB.Superseded[0].WinnerID != "partner-sprint" || prevAB.Superseded[0].WinnerPrecedence != 20 || prevAB.Superseded[0].Precedence != 10 {
		t.Fatalf("unexpected Superseded diagnostics: %+v", prevAB.Superseded)
	}
	if len(prevAB.OverrideGroups) != 1 || prevAB.OverrideGroups[0].OverrideGroup != "dept-tier" || prevAB.OverrideGroups[0].WinnerID != "partner-sprint" || prevAB.OverrideGroups[0].WinnerPrecedence != 20 {
		t.Fatalf("unexpected OverrideGroups outcome: %+v", prevAB.OverrideGroups)
	}

	// 3. Preview equal-precedence conflict detection via draft, plus runtime 409 QUOTA_BUDGET_AMBIGUOUS fail-closed enforcement.
	tieDraft := budgets.Budget{
		ID:            "partner-tie",
		DisplayName:   "Tied Sprint Tier",
		Parent:        "org-cap",
		Limit:         budgets.Limit{Unit: budgets.UnitCost, Currency: "USD", Amount: "4.00"},
		Window:        budgets.Window{Kind: budgets.WindowRolling, Hours: 5},
		Partition:     budgets.PartitionPerPrincipal,
		OverrideGroup: "dept-tier",
		CounterScope:  budgets.CounterScopeBudget,
		Precedence:    20,
		OnUnknownCost: budgets.OnUnknownCostDeny,
		Members:       budgets.Members{Groups: []quotaplex.GroupRef{grpRef("partner-tie")}},
	}
	prevTie := ws4PreviewBudget(t, h, tokAdmin, BudgetPreviewRequest{
		Subject:     BudgetPreviewSubject{Groups: []quotaplex.GroupRef{grpRef("partner-sprint"), grpRef("partner-tie")}},
		AccessPoint: "ap-matrix",
		Surface:     "vertex-matrix",
		Model:       "gemini-2.5-pro",
		Draft:       &tieDraft,
	})
	if len(prevTie.Conflicts) != 1 || prevTie.Conflicts[0].OverrideGroup != "dept-tier" || prevTie.Conflicts[0].Precedence != 20 {
		t.Fatalf("expected equal-precedence conflict in preview, got %+v", prevTie.Conflicts)
	}
	joinedIDs := strings.Join(prevTie.Conflicts[0].BudgetIDs, ",")
	if !strings.Contains(joinedIDs, "partner-sprint") || !strings.Contains(joinedIDs, "partner-tie") {
		t.Fatalf("conflict must list both tied budgets, got %v", prevTie.Conflicts[0].BudgetIDs)
	}

	// Persist partner-tie temporarily to prove runtime admission fails closed with 409 QUOTA_BUDGET_AMBIGUOUS and 0 upstream calls.
	ws4PutBudget(t, h, tokAdmin, tieDraft)
	reqBody := `{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`
	tieResp := h.do(http.MethodPost, "/ap/ap-matrix/v1beta/models/gemini-2.5-pro:generateContent", tokTied, reqBody)
	if tieResp.Code != http.StatusConflict || tieResp.Header().Get("X-Aiplex-Error-Code") != "QUOTA_BUDGET_AMBIGUOUS" || h.callCnt.Load() != 0 {
		t.Fatalf("expected 409 QUOTA_BUDGET_AMBIGUOUS with 0 upstream calls, got code=%d err=%q calls=%d body=%s",
			tieResp.Code, tieResp.Header().Get("X-Aiplex-Error-Code"), h.callCnt.Load(), tieResp.Body.String())
	}
	getTie := h.do(http.MethodGet, "/api/v1/budgets/partner-tie", tokAdmin, "")
	if getTie.Code != http.StatusOK {
		t.Fatalf("GET partner-tie failed: %d %s", getTie.Code, getTie.Body.String())
	}
	if delRec := h.do(http.MethodDelete, "/api/v1/budgets/partner-tie", tokAdmin, "", "If-Match", getTie.Header().Get("ETag")); delRec.Code != http.StatusOK && delRec.Code != http.StatusNoContent {
		t.Fatalf("cleanup partner-tie failed: %d %s", delRec.Code, delRec.Body.String())
	}

	// 4. Runtime execution: Alice belongs to [eng-burst (10), partner-sprint (20)].
	// Precedence sends spend strictly to partner-sprint ($2.00 cap @ $1.00/req).
	for i := 1; i <= 2; i++ {
		w := h.do(http.MethodPost, "/ap/ap-matrix/v1beta/models/gemini-2.5-pro:generateContent", tokAlice, reqBody)
		if w.Code != http.StatusOK {
			t.Fatalf("alice call %d failed: status=%d body=%s", i, w.Code, w.Body.String())
		}
	}
	if h.callCnt.Load() != 2 {
		t.Fatalf("expected 2 upstream calls after 2 alice hits, got %d", h.callCnt.Load())
	}

	aliceScope := "principal:" + auth.CanonicalPrincipalID(apIssuer, "people", "alice")
	aliceB := ws4GetBudgetStatus(t, h, tokAdmin, "partner-sprint", aliceScope)
	aliceA := ws4GetBudgetStatus(t, h, tokAdmin, "eng-burst", aliceScope)
	if aliceB.Spent != "2.000000" || aliceB.Remaining != "0.000000" || aliceB.Limit != "2.000000" {
		t.Fatalf("alice partner-sprint should be exhausted at 2.000000/2.000000, got %+v", aliceB)
	}
	if aliceA.Spent != "0.000000" || aliceA.Remaining != "5.000000" {
		t.Fatalf("superseded eng-burst must remain untouched at 0.000000 spent, got %+v", aliceA)
	}

	// 3rd call for Alice hits 429 QUOTA_BUDGET_EXHAUSTED with zero additional upstream calls.
	blockedB := h.do(http.MethodPost, "/ap/ap-matrix/v1beta/models/gemini-2.5-pro:generateContent", tokAlice, reqBody)
	if blockedB.Code != http.StatusTooManyRequests || blockedB.Header().Get("X-Aiplex-Error-Code") != "QUOTA_BUDGET_EXHAUSTED" || h.callCnt.Load() != 2 {
		t.Fatalf("expected 429 QUOTA_BUDGET_EXHAUSTED with no upstream call, got code=%d err=%q calls=%d body=%s",
			blockedB.Code, blockedB.Header().Get("X-Aiplex-Error-Code"), h.callCnt.Load(), blockedB.Body.String())
	}

	// Meanwhile, Dave (Group A eng-burst only) succeeds independently within org parent cap.
	daveResp := h.do(http.MethodPost, "/ap/ap-matrix/v1beta/models/gemini-2.5-pro:generateContent", tokDave, reqBody)
	if daveResp.Code != http.StatusOK || h.callCnt.Load() != 3 {
		t.Fatalf("expected Group A (dave) to succeed independently, got code=%d calls=%d body=%s",
			daveResp.Code, h.callCnt.Load(), daveResp.Body.String())
	}
	orgStatus := ws4GetBudgetStatus(t, h, tokAdmin, "org-cap", "")
	if orgStatus.Spent != "3.000000" {
		t.Fatalf("expected org-cap parent to record combined 3.000000 spend, got %+v", orgStatus)
	}

	// 5. Expiring top-up on partner-sprint lifts Alice's effective limit WITHOUT resetting spent counter.
	topUpBody := fmt.Sprintf(`{"scope_key":%q,"amount":"1.00","expires_in_seconds":3600,"reason":"sprint overrun"}`, aliceScope)
	topUpResp := h.do(http.MethodPost, "/api/v1/budgets/partner-sprint/top-ups", tokAdmin, topUpBody)
	if topUpResp.Code != http.StatusOK {
		t.Fatalf("POST top-up failed: status=%d body=%s", topUpResp.Code, topUpResp.Body.String())
	}

	afterTopUp := ws4GetBudgetStatus(t, h, tokAdmin, "partner-sprint", aliceScope)
	if afterTopUp.Limit != "3.000000" || afterTopUp.Spent != "2.000000" || afterTopUp.Remaining != "1.000000" {
		t.Fatalf("top-up must raise limit to 3.000000 while preserving spent=2.000000: %+v", afterTopUp)
	}

	// Next call for Alice succeeds up to base (2.00) + top_up (1.00) = 3.00, then denies again.
	allowedAfterTopUp := h.do(http.MethodPost, "/ap/ap-matrix/v1beta/models/gemini-2.5-pro:generateContent", tokAlice, reqBody)
	if allowedAfterTopUp.Code != http.StatusOK || h.callCnt.Load() != 4 {
		t.Fatalf("expected request to succeed after top-up, got code=%d calls=%d body=%s",
			allowedAfterTopUp.Code, h.callCnt.Load(), allowedAfterTopUp.Body.String())
	}
	afterSpend := ws4GetBudgetStatus(t, h, tokAdmin, "partner-sprint", aliceScope)
	if afterSpend.Limit != "3.000000" || afterSpend.Spent != "3.000000" || afterSpend.Remaining != "0.000000" {
		t.Fatalf("expected continuous counter spent=3.000000 / limit=3.000000, got %+v", afterSpend)
	}
	deniedAgain := h.do(http.MethodPost, "/ap/ap-matrix/v1beta/models/gemini-2.5-pro:generateContent", tokAlice, reqBody)
	if deniedAgain.Code != http.StatusTooManyRequests || h.callCnt.Load() != 4 {
		t.Fatalf("expected 429 once top-up ceiling reached, got code=%d calls=%d", deniedAgain.Code, h.callCnt.Load())
	}

	// Advancing deterministic clock past top-up expiry reverts limit back to 2.00 within the same 14d window.
	h.advance(2 * time.Hour)
	afterExpiry := ws4GetBudgetStatus(t, h, tokAdmin, "partner-sprint", aliceScope)
	if afterExpiry.Limit != "2.000000" || afterExpiry.Spent != "3.000000" || !afterExpiry.OverLimit {
		t.Fatalf("expected expired top-up to drop limit back to 2.000000 while retaining spent=3.000000, got %+v", afterExpiry)
	}
}

func TestWorkstream4OnePThreePIsolationOnSharedVertexSurfaceAndFailClosedPricing(t *testing.T) {
	startNow := time.Now().UTC().Truncate(time.Hour)

	tokAdmin := testSignedJWT("admin")
	tokEng := testSignedJWT("alice") // group "eng" -> denied on claude-restricted by CEL RBAC, allowed on others

	allScopes := []string{
		"llm:surface:vertex-shared:*",
		"llm:model:gemini-2.5-pro",
		"llm:model:gemini-2.5-flash-lite",
		"llm:model:gemini-unpriced",
		"llm:model:claude-sonnet-4-5",
		"llm:model:claude-restricted",
	}
	roles := []*models.RoleBinding{
		{ID: "admins", Group: "admins", Role: models.RoleAdmin, Scopes: append([]string{"aiplex:quota:*"}, allScopes...)},
		{ID: "eng", Group: "eng", Role: models.RoleViewer, Scopes: allScopes},
		{ID: "partner-lead", Group: "partner-lead", Role: models.RoleViewer, Scopes: allScopes},
	}
	users := map[string]ws4UserSpec{
		tokAdmin: {sub: "admin", groups: []any{"admins"}},
		tokEng:   {sub: "alice", groups: []any{"eng"}},
	}

	h := ws4NewHarness(t, startNow, users, roles, func(string) (quotaplex.Policy, []QuotaBinding) {
		policy := quotaplex.Policy{
			Version:     quotaplex.Version,
			TenantID:    "tenant",
			ID:          "ws4-1p3p-policy",
			Revision:    1,
			EffectiveAt: startNow.Add(-48 * time.Hour),
			Meters: map[string]quotaplex.Meter{
				"requests": {ID: "requests", Unit: "requests", Billable: true},
				"usd":      {ID: "usd", Unit: "money", Currency: "USD", Scale: 6},
			},
			// Operator price books cover the allowed 1P model, priced utility model,
			// allowed 3P model, and restricted 3P model — deliberately omitting gemini-unpriced.
			PriceBooks: []quotaplex.PriceBook{
				{
					ID:       "vertex-1p-gemini-pro",
					Revision: 1,
					Match:    quotaplex.Match{ResourceID: "vertex-shared", ModelVersion: "gemini-2.5-pro"},
					Prices:   []quotaplex.UnitPrice{{MeterID: "requests", MoneyMeterID: "usd", Numerator: 1_000_000, Denominator: 1}},
				},
				{
					ID:       "vertex-1p-utility-flash-lite",
					Revision: 1,
					Match:    quotaplex.Match{ResourceID: "vertex-shared", ModelVersion: "gemini-2.5-flash-lite"},
					Prices:   []quotaplex.UnitPrice{{MeterID: "requests", MoneyMeterID: "usd", Numerator: 100_000, Denominator: 1}},
				},
				{
					ID:       "vertex-3p-claude-sonnet",
					Revision: 1,
					Match:    quotaplex.Match{ResourceID: "vertex-shared", ModelVersion: "claude-sonnet-4-5"},
					Prices:   []quotaplex.UnitPrice{{MeterID: "requests", MoneyMeterID: "usd", Numerator: 1_000_000, Denominator: 1}},
				},
				{
					ID:       "vertex-3p-claude-restricted",
					Revision: 1,
					Match:    quotaplex.Match{ResourceID: "vertex-shared", ModelVersion: "claude-restricted"},
					Prices:   []quotaplex.UnitPrice{{MeterID: "requests", MoneyMeterID: "usd", Numerator: 2_000_000, Denominator: 1}},
				},
			},
			Accounts: []quotaplex.Account{{ID: "corp", TenantWide: true}},
			Concurrency: []quotaplex.ConcurrencyRule{
				{ID: "tenant-conc", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 16},
			},
		}
		mkBinding := func(id, opID, model string) QuotaBinding {
			return QuotaBinding{
				ID:               id,
				TenantID:         "tenant",
				Plane:            "llmplex",
				ResourceID:       "vertex-shared",
				OperationID:      opID,
				Provider:         "google",
				Model:            model,
				ModelVersion:     model,
				Profile:          quotaProfileRequests,
				FundingAccountID: "corp",
				Meters:           map[string]string{"requests": "requests"},
			}
		}
		bindings := []QuotaBinding{
			mkBinding("bind-1p-pro", "models.generateContent", "gemini-2.5-pro"),
			mkBinding("bind-1p-utility-gen", "models.generateContent", "gemini-2.5-flash-lite"),
			mkBinding("bind-1p-utility-count", "models.countTokens", "gemini-2.5-flash-lite"),
			mkBinding("bind-1p-unpriced", "models.generateContent", "gemini-unpriced"),
			mkBinding("bind-3p-claude", "models.generateContent", "claude-sonnet-4-5"),
			mkBinding("bind-3p-restricted", "models.generateContent", "claude-restricted"),
		}
		return policy, bindings
	})

	ops, err := modelapi.SelectOperations("models.generateContent", "models.countTokens")
	if err != nil {
		t.Fatalf("SelectOperations: %v", err)
	}
	ws4PutResource(t, h.resStore, "model-surface", "vertex-shared", ModelConnection{
		Surface: modelapi.Surface{
			ID:         "vertex-shared",
			Protocol:   "google-genai",
			Origin:     h.upstream.URL,
			APIVersion: "v1",
			Project:    "proj",
			Location:   "us-central1",
			Publisher:  "google",
			Models:     []string{"gemini-2.5-pro", "gemini-2.5-flash-lite", "gemini-unpriced", "claude-sonnet-4-5", "claude-restricted"},
			Operations: ops,
		},
		IdentityRef: "vertex-sa",
	})
	ws4PutResource(t, h.resStore, AccessPointKind, "ap-vertex", AccessPoint{
		ID:          "ap-vertex",
		DisplayName: "Shared Vertex 1P+3P AP",
		CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{
			{Name: "gemini-2.5-pro", SurfaceRef: "vertex-shared", NativeModel: "gemini-2.5-pro"},
			{Name: "gemini-2.5-flash-lite", SurfaceRef: "vertex-shared", NativeModel: "gemini-2.5-flash-lite"},
			{Name: "gemini-unpriced", SurfaceRef: "vertex-shared", NativeModel: "gemini-unpriced"},
			{Name: "claude-sonnet-4-5", SurfaceRef: "vertex-shared", NativeModel: "claude-sonnet-4-5", Bridge: bridge.AnthropicToGenAI},
			{Name: "claude-restricted", SurfaceRef: "vertex-shared", NativeModel: "claude-restricted", Bridge: bridge.AnthropicToGenAI},
		},
	})

	// AccessPolicy CEL model RBAC: deny claude-restricted unless caller holds partner-lead group.
	groupSrc := auth.MembershipSource(apIssuer, "people")
	putAccessPolicy(t, h.resStore, accesspolicy.Policy{
		ID:     "vertex-model-rbac",
		Scope:  accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes: []string{accesspolicy.PlaneModel},
		Mode:   accesspolicy.ModeEnforce,
		Rules: []accesspolicy.Rule{
			{
				ID:      "deny-restricted-3p-for-non-leads",
				Effect:  accesspolicy.EffectDeny,
				When:    fmt.Sprintf(`model.surface_id == "vertex-shared" && model.id == "claude-restricted" && !in_group(caller.group_refs, %q, "partner-lead")`, groupSrc),
				Message: "claude-restricted requires partner-lead membership",
			},
		},
	})

	// Two separate override_group tracks on the shared Vertex surface with on_unknown_cost="deny":
	// Track 1p: surfaces=["vertex-shared"], model_prefixes=["gemini-"]
	// Track 3p: surfaces=["vertex-shared"], model_prefixes=["claude-"]
	budget1P := budgets.Budget{
		ID:            "track-1p",
		DisplayName:   "Vertex 1P Gemini Track",
		Limit:         budgets.Limit{Unit: budgets.UnitCost, Currency: "USD", Amount: "5.00"},
		Window:        budgets.Window{Kind: budgets.WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Partition:     budgets.PartitionPerPrincipal,
		OverrideGroup: "1p",
		CounterScope:  budgets.CounterScopeBudget,
		Precedence:    10,
		OnUnknownCost: budgets.OnUnknownCostDeny,
		Members: budgets.Members{
			AccessPoints:  []string{"ap-vertex"},
			Surfaces:      []string{"vertex-shared"},
			ModelPrefixes: []string{"gemini-"},
		},
	}
	budget3P := budgets.Budget{
		ID:            "track-3p",
		DisplayName:   "Vertex 3P Claude Track",
		Limit:         budgets.Limit{Unit: budgets.UnitCost, Currency: "USD", Amount: "2.00"},
		Window:        budgets.Window{Kind: budgets.WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Partition:     budgets.PartitionPerPrincipal,
		OverrideGroup: "3p",
		CounterScope:  budgets.CounterScopeBudget,
		Precedence:    10,
		OnUnknownCost: budgets.OnUnknownCostDeny,
		Members: budgets.Members{
			AccessPoints:  []string{"ap-vertex"},
			Surfaces:      []string{"vertex-shared"},
			ModelPrefixes: []string{"claude-"},
		},
	}
	ws4PutBudget(t, h, tokAdmin, budget1P)
	ws4PutBudget(t, h, tokAdmin, budget3P)

	aliceScope := "principal:" + auth.CanonicalPrincipalID(apIssuer, "people", "alice")
	geminiBody := `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`
	claudeAllowedBody := `{"model":"claude-sonnet-4-5","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`
	claudeRestrictedBody := `{"model":"claude-restricted","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`

	// 1. AccessPolicy CEL model RBAC fails closed (403) with ZERO upstream calls on restricted model.
	rbacDenied := h.do(http.MethodPost, "/ap/ap-vertex/v1/messages", tokEng, claudeRestrictedBody)
	if rbacDenied.Code != http.StatusForbidden || rbacDenied.Header().Get("X-Aiplex-Error-Code") != "ACCESS_POLICY_DENIED" || h.callCnt.Load() != 0 {
		t.Fatalf("expected 403 ACCESS_POLICY_DENIED with 0 upstream calls, got code=%d err=%q calls=%d body=%s",
			rbacDenied.Code, rbacDenied.Header().Get("X-Aiplex-Error-Code"), h.callCnt.Load(), rbacDenied.Body.String())
	}

	// 2. Requesting unpriced model fails closed (on_unknown_cost="deny") with ZERO upstream calls.
	unpricedResp := h.do(http.MethodPost, "/ap/ap-vertex/v1beta/models/gemini-unpriced:generateContent", tokEng, geminiBody)
	if unpricedResp.Code != http.StatusForbidden || unpricedResp.Header().Get("X-Aiplex-Error-Code") != "QUOTA_BUDGET_COST_UNKNOWN" || h.callCnt.Load() != 0 {
		t.Fatalf("expected 403 QUOTA_BUDGET_COST_UNKNOWN with 0 upstream calls, got code=%d err=%q calls=%d body=%s",
			unpricedResp.Code, unpricedResp.Header().Get("X-Aiplex-Error-Code"), h.callCnt.Load(), unpricedResp.Body.String())
	}

	// 3. Priced utility model (gemini-2.5-flash-lite, $0.10) succeeds and charges only track-1p.
	utilResp := h.do(http.MethodPost, "/ap/ap-vertex/v1beta/models/gemini-2.5-flash-lite:countTokens", tokEng, geminiBody)
	if utilResp.Code != http.StatusOK || h.callCnt.Load() != 1 {
		t.Fatalf("expected priced utility model to succeed, got code=%d calls=%d body=%s",
			utilResp.Code, h.callCnt.Load(), utilResp.Body.String())
	}
	st1P := ws4GetBudgetStatus(t, h, tokAdmin, "track-1p", aliceScope)
	st3P := ws4GetBudgetStatus(t, h, tokAdmin, "track-3p", aliceScope)
	if st1P.Spent != "0.100000" || st3P.Spent != "0.000000" {
		t.Fatalf("utility model should charge 0.100000 to track-1p only, got 1p=%+v 3p=%+v", st1P, st3P)
	}

	// 4. Allowed 3P model (claude-sonnet-4-5, $1.00) charges track-3p ONLY; 2 calls exhaust track-3p ($2.00).
	for i := 1; i <= 2; i++ {
		w := h.do(http.MethodPost, "/ap/ap-vertex/v1/messages", tokEng, claudeAllowedBody)
		if w.Code != http.StatusOK {
			t.Fatalf("3p claude call %d failed: code=%d body=%s", i, w.Code, w.Body.String())
		}
	}
	if h.callCnt.Load() != 3 {
		t.Fatalf("expected 3 total upstream calls after 1 utility + 2 claude, got %d", h.callCnt.Load())
	}
	st1P = ws4GetBudgetStatus(t, h, tokAdmin, "track-1p", aliceScope)
	st3P = ws4GetBudgetStatus(t, h, tokAdmin, "track-3p", aliceScope)
	if st3P.Spent != "2.000000" || st3P.Remaining != "0.000000" {
		t.Fatalf("expected track-3p exhausted at 2.000000/2.000000, got %+v", st3P)
	}
	if st1P.Spent != "0.100000" || st1P.Remaining != "4.900000" {
		t.Fatalf("3p calls must NOT charge track-1p, got %+v", st1P)
	}

	// 5. Exhausted track-3p blocks subsequent 3P requests with 429 and 0 extra upstream calls.
	blocked3P := h.do(http.MethodPost, "/ap/ap-vertex/v1/messages", tokEng, claudeAllowedBody)
	if blocked3P.Code != http.StatusTooManyRequests || blocked3P.Header().Get("X-Aiplex-Error-Code") != "QUOTA_BUDGET_EXHAUSTED" || h.callCnt.Load() != 3 {
		t.Fatalf("expected exhausted 3p to deny with 429 and 0 upstream calls, got code=%d err=%q calls=%d body=%s",
			blocked3P.Code, blocked3P.Header().Get("X-Aiplex-Error-Code"), h.callCnt.Load(), blocked3P.Body.String())
	}

	// 6. Meanwhile, 1P gemini-2.5-pro through the EXACT SAME vertex-shared surface continues to succeed!
	allowed1P := h.do(http.MethodPost, "/ap/ap-vertex/v1beta/models/gemini-2.5-pro:generateContent", tokEng, geminiBody)
	if allowed1P.Code != http.StatusOK || h.callCnt.Load() != 4 {
		t.Fatalf("expected 1p gemini-2.5-pro on shared vertex-shared surface to succeed despite exhausted 3p track, got code=%d calls=%d body=%s",
			allowed1P.Code, h.callCnt.Load(), allowed1P.Body.String())
	}
	st1P = ws4GetBudgetStatus(t, h, tokAdmin, "track-1p", aliceScope)
	if st1P.Spent != "1.100000" || st1P.Remaining != "3.900000" {
		t.Fatalf("expected track-1p to advance to 1.100000 spent, got %+v", st1P)
	}

	// Confirm upstream saw both 1P and 3P paths on vertex-shared.
	recorded := h.upstreamCalls()
	if len(recorded) != 4 {
		t.Fatalf("expected 4 recorded upstream calls, got %d: %+v", len(recorded), recorded)
	}
	wantPaths := []string{
		"/v1/projects/proj/locations/us-central1/publishers/google/models/gemini-2.5-flash-lite:countTokens",
		"/v1/projects/proj/locations/us-central1/publishers/google/models/claude-sonnet-4-5:generateContent",
		"/v1/projects/proj/locations/us-central1/publishers/google/models/claude-sonnet-4-5:generateContent",
		"/v1/projects/proj/locations/us-central1/publishers/google/models/gemini-2.5-pro:generateContent",
	}
	for i, want := range wantPaths {
		if recorded[i].Path != want {
			t.Fatalf("upstream call[%d].Path = %q, want %q", i, recorded[i].Path, want)
		}
	}
}
