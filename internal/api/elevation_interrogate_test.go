package api

import (
	"bytes"
	"context"
	"encoding/json"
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
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/elevation"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func TestElevationInterrogateAdversarialBoundaries(t *testing.T) {
	store := resources.NewMemoryStore()
	elevStore := elevation.NewStore(store, elevation.WithRequestTTL(5*time.Minute))

	llmUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer llmUp.Close()

	t.Setenv("ELEV_INTERROGATE_TOKEN", "test-tok")
	rt, err := connections.New(connections.Config{
		Network: endpointpolicy.Config{AllowedOrigins: []string{llmUp.URL}, AllowLoopback: true},
		Identities: []connections.Identity{{
			ID: "host", TenantID: "acme", Type: "bearer-env", TokenEnv: "ELEV_INTERROGATE_TOKEN", AllowedOrigins: []string{llmUp.URL},
		}},
	}, nil)
	if err != nil {
		t.Fatalf("connections.New: %v", err)
	}

	nowMu := &sync.Mutex{}
	nowVal := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return nowVal
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		nowVal = nowVal.Add(d)
		nowMu.Unlock()
	}

	tenantFn := func(r *http.Request) (string, error) {
		if t := r.Header.Get("X-Test-Tenant"); t != "" {
			return t, nil
		}
		return "acme", nil
	}
	h := NewConnectedHandler(store, rt, tenantFn, nil, true)
	h.EnabledModules = map[string]bool{"llmplex": true}
	h.Elevations = elevStore
	h.clock = clock

	elevH := NewElevationHandler(elevStore, tenantFn, nil, "https://aiplex.example.com", false)
	elevH.Now = clock

	ops, err := modelapi.SelectOperations("openai.chat-completions")
	if err != nil {
		t.Fatalf("SelectOperations: %v", err)
	}
	surfSpec, _ := json.Marshal(ModelConnection{
		Surface: modelapi.Surface{
			ID: "prod-llm", Protocol: "openai-chat", APIVersion: "v1", Project: "p", Location: "global",
			Publisher: "google", Endpoint: "openapi", Origin: llmUp.URL, Models: []string{"gpt-4o", "gpt-4o-mini"}, Operations: ops,
		},
		IdentityRef: "host",
	})
	if _, err := store.Put(context.Background(), resources.Record{TenantID: "acme", Kind: "model-surface", ID: "prod-llm", Spec: surfSpec}, 0); err != nil {
		t.Fatalf("put model-surface: %v", err)
	}
	apSpec, _ := json.Marshal(map[string]any{
		"id":           "local",
		"caller_kinds": []string{"user"},
		"subjects":     map[string]any{},
		"models": []map[string]any{
			{"name": "gpt-4o", "surface_ref": "prod-llm", "native_model": "gpt-4o"},
			{"name": "gpt-4o-mini", "surface_ref": "prod-llm", "native_model": "gpt-4o-mini"},
		},
	})
	if _, err := store.Put(context.Background(), resources.Record{TenantID: "acme", Kind: AccessPointKind, ID: "local", Spec: apSpec}, 0); err != nil {
		t.Fatalf("put access-point: %v", err)
	}
	polSpec, _ := json.Marshal(accesspolicy.Policy{
		ID:     "stepup-adversarial",
		Mode:   accesspolicy.ModeEnforce,
		Scope:  accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes: []string{accesspolicy.PlaneModel},
		Rules: []accesspolicy.Rule{
			{
				ID:     "single-use-model",
				Planes: []string{accesspolicy.PlaneModel},
				Effect: accesspolicy.EffectRequireApproval,
				When:   `model.id == "gpt-4o"`,
				Approval: &accesspolicy.ApprovalSpec{
					ApproverRoles:        []string{string(models.RoleAdmin)},
					ApproverGroups:       []accesspolicy.GroupRef{{ID: "secops"}},
					RequireJustification: true,
					TTLSeconds:           120,
					MaxUses:              1,
				},
			},
			{
				ID:     "multi-use-model",
				Planes: []string{accesspolicy.PlaneModel},
				Effect: accesspolicy.EffectRequireApproval,
				When:   `model.id == "gpt-4o-mini"`,
				Approval: &accesspolicy.ApprovalSpec{
					ApproverRoles:        []string{string(models.RoleAdmin)},
					RequireJustification: true,
					TTLSeconds:           120,
					MaxUses:              3,
				},
			},
		},
	})
	if _, err := store.Put(context.Background(), resources.Record{TenantID: "acme", Kind: AccessPolicyKind, ID: "stepup-adversarial", Spec: polSpec}, 0); err != nil {
		t.Fatalf("put policy: %v", err)
	}

	withCaller := func(principal string, roles []models.IAMRole, groups []string, next http.HandlerFunc) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := &models.WIFIdentity{
				PrincipalID: principal,
				IsWorkforce: true,
				Groups:      groups,
				GroupsKnown: len(groups) > 0,
			}
			acc := &models.ResolvedAccess{
				Identity: *id,
				Roles:    roles,
				Scopes:   []string{"llm:surface:prod-llm:openai.chat-completions", "llm:model:gpt-4o", "llm:model:gpt-4o-mini"},
			}
			ctx := context.WithValue(context.WithValue(r.Context(), keyWIFIdentity, id), keyWIFAccess, acc)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}

	r := chi.NewRouter()
	r.Post("/approvals/{id}/approve-alice", withCaller("alice@acme.test", []models.IAMRole{models.RoleAdmin}, []string{"secops"}, elevH.Approve).ServeHTTP)
	r.Post("/approvals/{id}/approve-wrong-group", withCaller("bob@acme.test", []models.IAMRole{models.RoleDeployer}, []string{"dev"}, elevH.Approve).ServeHTTP)
	r.Post("/approvals/{id}/approve-secops", withCaller("secops@acme.test", []models.IAMRole{models.RoleAdmin}, []string{"secops"}, elevH.Approve).ServeHTTP)
	r.Post("/approvals/{id}/revoke-secops", withCaller("secops@acme.test", []models.IAMRole{models.RoleAdmin}, []string{"secops"}, elevH.Revoke).ServeHTTP)
	r.Get("/approvals/{id}/foreign-tenant", withCaller("secops@acme.test", []models.IAMRole{models.RoleAdmin}, []string{"secops"}, elevH.Get).ServeHTTP)
	r.Group(func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler {
			return withCaller("alice@acme.test", nil, []string{"eng"}, next.ServeHTTP)
		})
		h.MountAccessPointEndpoints(r)
	})

	callChat := func(body string, elevID string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/ap/local/v1/chat/completions", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		if elevID != "" {
			req.Header.Set(elevationHeaderID, elevID)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	bodyA := `{"model":"gpt-4o","messages":[{"role":"user","content":"payload-A"}]}`
	bodyB := `{"model":"gpt-4o-mini","messages":[{"role":"user","content":"payload-B"}]}`

	// 1. Trigger pending request + verify missing justification + self-approval + wrong approver group.
	ch := callChat(bodyA, "")
	if ch.Code != http.StatusForbidden {
		t.Fatalf("expected 403 challenge, got %d body=%s", ch.Code, ch.Body.String())
	}
	elevID := ch.Header().Get(elevationHeaderID)
	if elevID == "" {
		t.Fatalf("missing elevation header on challenge; body=%s headers=%v", ch.Body.String(), ch.Header())
	}

	// Self-approval denied (even if Alice has admin+secops role/group!).
	selfRec := httptest.NewRecorder()
	r.ServeHTTP(selfRec, httptest.NewRequest(http.MethodPost, "/approvals/"+elevID+"/approve-alice", strings.NewReader(`{"reason":"self"}`)))
	if selfRec.Code != http.StatusForbidden {
		t.Fatalf("self-approval = %d, want 403 body=%s", selfRec.Code, selfRec.Body.String())
	}

	// Wrong approver group denied.
	wrongGrpRec := httptest.NewRecorder()
	r.ServeHTTP(wrongGrpRec, httptest.NewRequest(http.MethodPost, "/approvals/"+elevID+"/approve-wrong-group", strings.NewReader(`{"reason":"INC-1"}`)))
	if wrongGrpRec.Code != http.StatusForbidden {
		t.Fatalf("wrong approver group = %d, want 403 body=%s", wrongGrpRec.Code, wrongGrpRec.Body.String())
	}

	// Missing justification denied with 400.
	noJustRec := httptest.NewRecorder()
	r.ServeHTTP(noJustRec, httptest.NewRequest(http.MethodPost, "/approvals/"+elevID+"/approve-secops", strings.NewReader(`{}`)))
	if noJustRec.Code != http.StatusBadRequest {
		t.Fatalf("missing justification = %d, want 400 body=%s", noJustRec.Code, noJustRec.Body.String())
	}

	// Cross-tenant isolation: foreign tenant cannot read acme's elevation.
	foreignReq := httptest.NewRequest(http.MethodGet, "/approvals/"+elevID+"/foreign-tenant", nil)
	foreignReq.Header.Set("X-Test-Tenant", "other-tenant")
	foreignRec := httptest.NewRecorder()
	r.ServeHTTP(foreignRec, foreignReq)
	if foreignRec.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant GET = %d, want 404 body=%s", foreignRec.Code, foreignRec.Body.String())
	}

	// Approve valid request.
	okApp := httptest.NewRecorder()
	r.ServeHTTP(okApp, httptest.NewRequest(http.MethodPost, "/approvals/"+elevID+"/approve-secops", strings.NewReader(`{"reason":"INC-42"}`)))
	if okApp.Code != http.StatusOK {
		t.Fatalf("approve = %d, want 200 body=%s", okApp.Code, okApp.Body.String())
	}

	// 2. Resource/args-digest mismatch replay (gpt-4o-mini != approved gpt-4o) fails closed without consuming the grant.
	mismatchRec := callChat(bodyB, elevID)
	if mismatchRec.Code != http.StatusForbidden {
		t.Fatalf("args mismatch replay = %d, want 403 body=%s", mismatchRec.Code, mismatchRec.Body.String())
	}

	// 3. Concurrent max_uses=1 race under -race: 8 goroutines replay bodyA simultaneously; strictly 1 wins!
	const racers = 8
	var wins atomic.Int32
	var denied atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			rec := callChat(bodyA, elevID)
			if rec.Code == http.StatusOK {
				wins.Add(1)
			} else {
				denied.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if wins.Load() != 1 || denied.Load() != racers-1 {
		t.Fatalf("concurrent max_uses=1 race wins=%d denied=%d, want 1 and %d", wins.Load(), denied.Load(), racers-1)
	}

	// 4. Revoked grant rejected on subsequent execution (before max_uses exhausted).
	miniBody := `{"model":"gpt-4o-mini","messages":[{"role":"user","content":"mini"}]}`
	miniCh := callChat(miniBody, "")
	miniID := miniCh.Header().Get(elevationHeaderID)
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/approvals/"+miniID+"/approve-secops", strings.NewReader(`{"reason":"INC-43"}`)))
	if use1 := callChat(miniBody, miniID); use1.Code != http.StatusOK {
		t.Fatalf("first mini use = %d body=%s", use1.Code, use1.Body.String())
	}
	revRec := httptest.NewRecorder()
	r.ServeHTTP(revRec, httptest.NewRequest(http.MethodPost, "/approvals/"+miniID+"/revoke-secops", strings.NewReader(`{"reason":"revoked"}`)))
	if revRec.Code != http.StatusOK {
		t.Fatalf("revoke = %d body=%s", revRec.Code, revRec.Body.String())
	}
	if afterRev := callChat(miniBody, miniID); afterRev.Code != http.StatusForbidden {
		t.Fatalf("use after revoke = %d, want 403 body=%s", afterRev.Code, afterRev.Body.String())
	}

	// 5. Expired grant and expired pending request fail closed with deterministic clock advancement.
	expGrantCh := callChat(`{"model":"gpt-4o-mini","messages":[{"role":"user","content":"exp-grant"}]}`, "")
	expGrantID := expGrantCh.Header().Get(elevationHeaderID)
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/approvals/"+expGrantID+"/approve-secops", strings.NewReader(`{"reason":"INC-44"}`)))

	expPendingCh := callChat(`{"model":"gpt-4o-mini","messages":[{"role":"user","content":"exp-pending"}]}`, "")
	expPendingID := expPendingCh.Header().Get(elevationHeaderID)

	advance(10 * time.Minute)
	if afterGrantExp := callChat(`{"model":"gpt-4o-mini","messages":[{"role":"user","content":"exp-grant"}]}`, expGrantID); afterGrantExp.Code != http.StatusForbidden {
		t.Fatalf("expired grant execution = %d, want 403 body=%s", afterGrantExp.Code, afterGrantExp.Body.String())
	}
	lateApp := httptest.NewRecorder()
	r.ServeHTTP(lateApp, httptest.NewRequest(http.MethodPost, "/approvals/"+expPendingID+"/approve-secops", strings.NewReader(`{"reason":"late"}`)))
	if lateApp.Code == http.StatusOK {
		t.Fatalf("expected approving expired pending request to fail, got 200 body=%s", lateApp.Body.String())
	}
}

type hardenTestHarness struct {
	store     resources.Store
	elevStore *elevation.Store
	h         *ConnectedHandler
	elevH     *ElevationHandler
	router    chi.Router
	advance   func(time.Duration)
}

func newHardenTestHarness(t *testing.T, upstreamHits *atomic.Int32) *hardenTestHarness {
	t.Helper()
	store := resources.NewMemoryStore()
	elevStore := elevation.NewStore(store, elevation.WithRequestTTL(5*time.Minute))

	llmUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if upstreamHits != nil {
			upstreamHits.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
	}))
	t.Cleanup(llmUp.Close)

	t.Setenv("ELEV_HARDEN_TOKEN", "test-tok")
	rt, err := connections.New(connections.Config{
		Network: endpointpolicy.Config{AllowedOrigins: []string{llmUp.URL}, AllowLoopback: true},
		Identities: []connections.Identity{{
			ID: "host", TenantID: "acme", Type: "bearer-env", TokenEnv: "ELEV_HARDEN_TOKEN", AllowedOrigins: []string{llmUp.URL},
		}},
	}, nil)
	if err != nil {
		t.Fatalf("connections.New: %v", err)
	}

	nowMu := &sync.Mutex{}
	nowVal := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return nowVal
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		nowVal = nowVal.Add(d)
		nowMu.Unlock()
	}

	tenantFn := func(r *http.Request) (string, error) {
		if tv := r.Header.Get("X-Test-Tenant"); tv != "" {
			return tv, nil
		}
		return "acme", nil
	}
	h := NewConnectedHandler(store, rt, tenantFn, nil, true)
	h.EnabledModules = map[string]bool{"llmplex": true}
	h.Elevations = elevStore
	h.clock = clock

	elevH := NewElevationHandler(elevStore, tenantFn, nil, "https://aiplex.example.com", false)
	elevH.Now = clock

	ops, err := modelapi.SelectOperations("openai.chat-completions")
	if err != nil {
		t.Fatalf("SelectOperations: %v", err)
	}
	surfSpec, _ := json.Marshal(ModelConnection{
		Surface: modelapi.Surface{
			ID: "prod-llm", Protocol: "openai-chat", APIVersion: "v1", Project: "p", Location: "global",
			Publisher: "google", Endpoint: "openapi", Origin: llmUp.URL, Models: []string{"gpt-4o"}, Operations: ops,
		},
		IdentityRef: "host",
	})
	if _, err := store.Put(context.Background(), resources.Record{TenantID: "acme", Kind: "model-surface", ID: "prod-llm", Spec: surfSpec}, 0); err != nil {
		t.Fatalf("put model-surface: %v", err)
	}
	for _, apID := range []string{"ap-strict", "ap-relaxed"} {
		apSpec, _ := json.Marshal(map[string]any{
			"id":           apID,
			"caller_kinds": []string{"user"},
			"subjects":     map[string]any{},
			"models":       []map[string]any{{"name": "gpt-4o", "surface_ref": "prod-llm", "native_model": "gpt-4o"}},
		})
		if _, err := store.Put(context.Background(), resources.Record{TenantID: "acme", Kind: AccessPointKind, ID: apID, Spec: apSpec}, 0); err != nil {
			t.Fatalf("put ap %s: %v", apID, err)
		}
	}

	headerAuth := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			principal := r.Header.Get("X-Test-Principal")
			if principal == "" {
				principal = "alice@acme.test"
			}
			var roles []models.IAMRole
			if raw := r.Header.Get("X-Test-Roles"); raw != "" {
				for _, part := range strings.Split(raw, ",") {
					roles = append(roles, models.IAMRole(part))
				}
			}
			var groups []string
			if raw := r.Header.Get("X-Test-Groups"); raw != "" {
				groups = strings.Split(raw, ",")
			}
			id := &models.WIFIdentity{
				PrincipalID: principal,
				ActorID:     r.Header.Get("X-Test-Actor"),
				IsWorkforce: true,
				Groups:      groups,
				GroupsKnown: true,
			}
			acc := &models.ResolvedAccess{
				Identity: *id,
				Roles:    roles,
				Scopes:   []string{"llm:surface:prod-llm:openai.chat-completions", "llm:model:gpt-4o"},
			}
			ctx := context.WithValue(context.WithValue(r.Context(), keyWIFIdentity, id), keyWIFAccess, acc)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}

	r := chi.NewRouter()
	r.Group(func(r chi.Router) {
		r.Use(headerAuth)
		r.Route("/api/v1", func(r chi.Router) {
			elevH.Mount(r)
		})
		h.MountAccessPointEndpoints(r)
	})

	return &hardenTestHarness{
		store:     store,
		elevStore: elevStore,
		h:         h,
		elevH:     elevH,
		router:    r,
		advance:   advance,
	}
}

func (ht *hardenTestHarness) do(method, path, body, principal, roles, groups, actor string, extraHeaders ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if principal != "" {
		req.Header.Set("X-Test-Principal", principal)
	}
	if roles != "" {
		req.Header.Set("X-Test-Roles", roles)
	}
	if groups != "" {
		req.Header.Set("X-Test-Groups", groups)
	}
	if actor != "" {
		req.Header.Set("X-Test-Actor", actor)
	}
	for i := 0; i+1 < len(extraHeaders); i += 2 {
		req.Header.Set(extraHeaders[i], extraHeaders[i+1])
	}
	rec := httptest.NewRecorder()
	ht.router.ServeHTTP(rec, req)
	return rec
}

func putPolicyJSON(t *testing.T, store resources.Store, id string, pol accesspolicy.Policy) uint64 {
	t.Helper()
	raw, err := json.Marshal(pol)
	if err != nil {
		t.Fatalf("marshal policy %s: %v", id, err)
	}
	var rev uint64
	if existing, err := store.Get(context.Background(), "acme", AccessPolicyKind, id); err == nil {
		rev = existing.Revision
	}
	rec, err := store.Put(context.Background(), resources.Record{TenantID: "acme", Kind: AccessPolicyKind, ID: id, Spec: raw}, rev)
	if err != nil {
		t.Fatalf("put policy %s: %v", id, err)
	}
	return rec.Revision
}

func TestElevationStackedApproverAndCrossAPIsolation(t *testing.T) {
	ht := newHardenTestHarness(t, nil)

	putPolicyJSON(t, ht.store, "tenant-model-approval", accesspolicy.Policy{
		ID:     "tenant-model-approval",
		Mode:   accesspolicy.ModeEnforce,
		Scope:  accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes: []string{accesspolicy.PlaneModel},
		Rules: []accesspolicy.Rule{{
			ID:     "tenant-rule",
			Effect: accesspolicy.EffectRequireApproval,
			When:   `model.id == "gpt-4o"`,
			Approval: &accesspolicy.ApprovalSpec{
				TTLSeconds:    300,
				MaxUses:       3,
				ApproverRoles: []string{string(models.RoleAdmin)},
			},
		}},
	})
	putPolicyJSON(t, ht.store, "ap-strict-approval", accesspolicy.Policy{
		ID:     "ap-strict-approval",
		Mode:   accesspolicy.ModeEnforce,
		Scope:  accesspolicy.Scope{Kind: accesspolicy.ScopeAccessPoint, ID: "ap-strict"},
		Planes: []string{accesspolicy.PlaneModel},
		Rules: []accesspolicy.Rule{{
			ID:     "strict-secops",
			Effect: accesspolicy.EffectRequireApproval,
			When:   `model.id == "gpt-4o"`,
			Approval: &accesspolicy.ApprovalSpec{
				TTLSeconds:           60,
				MaxUses:              1,
				ApproverGroups:       []accesspolicy.GroupRef{{ID: "secops"}},
				RequireJustification: true,
			},
		}},
	})

	chatBody := `{"model":"gpt-4o","messages":[{"role":"user","content":"deploy"}]}`
	chStrict := ht.do(http.MethodPost, "/ap/ap-strict/v1/chat/completions", chatBody, "alice@acme.test", "", "eng", "")
	if chStrict.Code != http.StatusForbidden {
		t.Fatalf("expected 403 challenge on ap-strict, got %d body=%s", chStrict.Code, chStrict.Body.String())
	}
	strictElevID := chStrict.Header().Get(elevationHeaderID)
	if strictElevID == "" {
		t.Fatalf("missing elevation header on ap-strict")
	}

	// Admin without secops group fails conjunctive check; viewer in secops fails admin role & gets 404.
	if rec := ht.do(http.MethodPost, "/api/v1/approvals/"+strictElevID+"/approve", `{"reason":"INC-1"}`, "bob@acme.test", "admin", "eng", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("admin outside secops approve = %d, want 403 body=%s", rec.Code, rec.Body.String())
	}
	if rec := ht.do(http.MethodGet, "/api/v1/approvals/"+strictElevID, "", "carol@acme.test", "viewer", "secops", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("viewer in secops lacking admin role Get = %d, want 404 body=%s", rec.Code, rec.Body.String())
	}
	if rec := ht.do(http.MethodPost, "/api/v1/approvals/"+strictElevID+"/approve", `{"reason":"INC-1"}`, "carol@acme.test", "viewer", "secops", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer in secops lacking admin role Approve = %d, want 403 body=%s", rec.Code, rec.Body.String())
	}

	// Admin in secops without justification fails; with reason succeeds.
	if rec := ht.do(http.MethodPost, "/api/v1/approvals/"+strictElevID+"/approve", `{}`, "secops-admin@acme.test", "admin", "secops", ""); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "JUSTIFICATION_REQUIRED") {
		t.Fatalf("missing justification expected 400 JUSTIFICATION_REQUIRED, got %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := ht.do(http.MethodPost, "/api/v1/approvals/"+strictElevID+"/approve", `{"reason":"INC-1"}`, "secops-admin@acme.test", "admin", "secops", ""); rec.Code != http.StatusOK {
		t.Fatalf("admin+secops approve = %d, want 200 body=%s", rec.Code, rec.Body.String())
	}

	// Grant approved for ap-strict CANNOT be replayed or auto-reused on ap-relaxed.
	if rec := ht.do(http.MethodPost, "/ap/ap-relaxed/v1/chat/completions", chatBody, "alice@acme.test", "", "eng", "", elevationHeaderID, strictElevID); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "does not match") {
		t.Fatalf("cross-AP explicit replay = %d body=%s", rec.Code, rec.Body.String())
	}
	autoOtherAP := ht.do(http.MethodPost, "/ap/ap-relaxed/v1/chat/completions", chatBody, "alice@acme.test", "", "eng", "")
	if autoOtherAP.Code != http.StatusForbidden || autoOtherAP.Header().Get(elevationHeaderID) == strictElevID {
		t.Fatalf("cross-AP auto-reuse leaked ap-strict grant: code=%d id=%q", autoOtherAP.Code, autoOtherAP.Header().Get(elevationHeaderID))
	}

	// Approve on ap-strict works once (MaxUses narrowed to 1), then second fails.
	if ok1 := ht.do(http.MethodPost, "/ap/ap-strict/v1/chat/completions", chatBody, "alice@acme.test", "", "eng", "", elevationHeaderID, strictElevID); ok1.Code != http.StatusOK {
		t.Fatalf("valid ap-strict retry = %d, want 200 body=%s", ok1.Code, ok1.Body.String())
	}
	if ok2 := ht.do(http.MethodPost, "/ap/ap-strict/v1/chat/completions", chatBody, "alice@acme.test", "", "eng", "", elevationHeaderID, strictElevID); ok2.Code != http.StatusForbidden {
		t.Fatalf("second use exceeded narrowed max_uses=1: code=%d body=%s", ok2.Code, ok2.Body.String())
	}

	// Policy update invalidates previously approved grant on ap-relaxed (PolicyContextHash binding).
	relaxedID := autoOtherAP.Header().Get(elevationHeaderID)
	if rec := ht.do(http.MethodPost, "/api/v1/approvals/"+relaxedID+"/approve", `{"reason":"ok"}`, "bob@acme.test", "admin", "eng", ""); rec.Code != http.StatusOK {
		t.Fatalf("approve ap-relaxed = %d body=%s", rec.Code, rec.Body.String())
	}
	putPolicyJSON(t, ht.store, "tenant-model-approval", accesspolicy.Policy{
		ID:     "tenant-model-approval",
		Mode:   accesspolicy.ModeEnforce,
		Scope:  accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes: []string{accesspolicy.PlaneModel},
		Rules: []accesspolicy.Rule{{
			ID:     "tenant-rule",
			Effect: accesspolicy.EffectRequireApproval,
			When:   `model.id == "gpt-4o"`,
			Approval: &accesspolicy.ApprovalSpec{
				TTLSeconds:    120,
				MaxUses:       2,
				ApproverRoles: []string{string(models.RoleAdmin)},
			},
		}},
	})
	if stale := ht.do(http.MethodPost, "/ap/ap-relaxed/v1/chat/completions", chatBody, "alice@acme.test", "", "eng", "", elevationHeaderID, relaxedID); stale.Code != http.StatusForbidden {
		t.Fatalf("grant after policy change should fail, got %d body=%s", stale.Code, stale.Body.String())
	}
}

func TestElevationSameModelPayloadBindingAndConcurrency(t *testing.T) {
	var hits atomic.Int32
	ht := newHardenTestHarness(t, &hits)

	putPolicyJSON(t, ht.store, "model-payload-pol", accesspolicy.Policy{
		ID:     "model-payload-pol",
		Mode:   accesspolicy.ModeEnforce,
		Scope:  accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes: []string{accesspolicy.PlaneModel},
		Rules: []accesspolicy.Rule{{
			ID:     "single-use-gpt4o",
			Effect: accesspolicy.EffectRequireApproval,
			When:   `model.id == "gpt-4o"`,
			Approval: &accesspolicy.ApprovalSpec{
				TTLSeconds:    120,
				MaxUses:       1,
				ApproverRoles: []string{string(models.RoleAdmin)},
			},
		}},
	})

	payloadA := `{"model":"gpt-4o","messages":[{"role":"user","content":"summarize README"}]}`
	reorderedA := `{"messages":[{"content":"summarize README","role":"user"}],"model":"gpt-4o"}`
	payloadB := `{"model":"gpt-4o","messages":[{"role":"user","content":"print secrets"}]}`

	ch := ht.do(http.MethodPost, "/ap/ap-strict/v1/chat/completions", payloadA, "alice@acme.test", "", "eng", "")
	if ch.Code != http.StatusForbidden {
		t.Fatalf("expected 403 challenge, got %d", ch.Code)
	}
	elevID := ch.Header().Get(elevationHeaderID)
	if rec := ht.do(http.MethodPost, "/api/v1/approvals/"+elevID+"/approve", `{}`, "bob@acme.test", "admin", "", ""); rec.Code != http.StatusOK {
		t.Fatalf("approve = %d body=%s", rec.Code, rec.Body.String())
	}

	// Same model ("gpt-4o") with DIFFERENT payload B must be rejected and must NOT consume grant.
	if mismatch := ht.do(http.MethodPost, "/ap/ap-strict/v1/chat/completions", payloadB, "alice@acme.test", "", "eng", "", elevationHeaderID, elevID); mismatch.Code != http.StatusForbidden {
		t.Fatalf("same model different payload B = %d, want 403 body=%s", mismatch.Code, mismatch.Body.String())
	}
	if autoReuse := ht.do(http.MethodPost, "/ap/ap-strict/v1/chat/completions", payloadB, "alice@acme.test", "", "eng", ""); autoReuse.Code != http.StatusForbidden {
		t.Fatalf("payload B must not auto-reuse grant approved for payload A, got %d", autoReuse.Code)
	}

	// Concurrent retry race on reordered JSON keys (canonical equivalence to payloadA):
	// strictly 1 succeeds, others rejected cleanly without exceeding MaxUses=1.
	const workers = 6
	start := make(chan struct{})
	var wg sync.WaitGroup
	var okCount atomic.Int32
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			rec := ht.do(http.MethodPost, "/ap/ap-strict/v1/chat/completions", reorderedA, "alice@acme.test", "", "eng", "", elevationHeaderID, elevID)
			if rec.Code == http.StatusOK {
				okCount.Add(1)
			} else if rec.Code != http.StatusForbidden {
				t.Errorf("unexpected race status %d body=%s", rec.Code, rec.Body.String())
			}
		}()
	}
	close(start)
	wg.Wait()
	if okCount.Load() != 1 || hits.Load() != 1 {
		t.Fatalf("expected exactly 1 execution for MaxUses=1 race, got okCount=%d upstreamHits=%d", okCount.Load(), hits.Load())
	}
}

func TestElevationApproverVisibilityAndAgentBoundaries(t *testing.T) {
	ht := newHardenTestHarness(t, nil)

	// Fill > 100 unrelated requests to verify List limit applies AFTER non-operator filtering.
	baseTime := time.Date(2026, 12, 10, 3, 56, 0, 0, time.UTC)
	for i := range 105 {
		_, _, err := ht.elevStore.CreateOrReusePending(context.Background(), elevation.Request{
			TenantID:        "acme",
			CanonicalURI:    "aiplex://acme/tool/conn/op-" + string(rune('a'+i%26)),
			Plane:           "tool",
			ArgsDigest:      elevation.ComputeArgsDigest([]byte{byte(i), byte(i >> 8)}),
			PrincipalID:     "other@acme.test",
			ApproverRoles:   []string{"admin"},
			GrantTTLSeconds: 300,
			MaxUses:         1,
		}, baseTime.Add(time.Duration(i)*time.Millisecond))
		if err != nil {
			t.Fatalf("seed filler %d: %v", i, err)
		}
	}

	// Group-approver request for secops reviewer (non-operator) + unrestricted operator-only request.
	secopsReq, _, err := ht.elevStore.CreateOrReusePending(context.Background(), elevation.Request{
		TenantID:       "acme",
		CanonicalURI:   "aiplex://acme/model/prod-llm/gpt-4o",
		Plane:          "model",
		ArgsDigest:     elevation.ComputeArgsDigest([]byte(`{"seq":1}`)),
		PrincipalID:    "alice@acme.test",
		ApproverGroups: []string{"secops"},
		ApproverRequirements: []elevation.ApproverRequirement{{
			PolicyID:       "group-pol",
			RuleID:         "secops-only",
			ApproverGroups: []string{"secops"},
		}},
		GrantTTLSeconds: 300,
		MaxUses:         2,
	}, baseTime.Add(time.Minute))
	if err != nil {
		t.Fatalf("create secopsReq: %v", err)
	}
	unrestrictedReq, _, err := ht.elevStore.CreateOrReusePending(context.Background(), elevation.Request{
		TenantID:        "acme",
		CanonicalURI:    "aiplex://acme/model/prod-llm/gpt-4o",
		Plane:           "model",
		ArgsDigest:      elevation.ComputeArgsDigest([]byte(`{"seq":2}`)),
		PrincipalID:     "alice@acme.test",
		GrantTTLSeconds: 300,
		MaxUses:         1,
	}, baseTime.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("create unrestrictedReq: %v", err)
	}

	// Non-operator secops reviewer discovers secopsReq in List & Get and approves/revokes it,
	// while unrestrictedReq remains invisible (404).
	listRec := ht.do(http.MethodGet, "/api/v1/approvals", "", "reviewer@acme.test", "viewer", "secops", "")
	if listRec.Code != http.StatusOK || !strings.Contains(listRec.Body.String(), secopsReq.ID) || strings.Contains(listRec.Body.String(), unrestrictedReq.ID) {
		t.Fatalf("secops reviewer list unexpected (code=%d): %s", listRec.Code, listRec.Body.String())
	}
	if getRec := ht.do(http.MethodGet, "/api/v1/approvals/"+secopsReq.ID, "", "reviewer@acme.test", "viewer", "secops", ""); getRec.Code != http.StatusOK {
		t.Fatalf("secops reviewer Get secopsReq = %d body=%s", getRec.Code, getRec.Body.String())
	}
	if getUnr := ht.do(http.MethodGet, "/api/v1/approvals/"+unrestrictedReq.ID, "", "reviewer@acme.test", "viewer", "secops", ""); getUnr.Code != http.StatusNotFound {
		t.Fatalf("secops reviewer Get unrestrictedReq = %d, want 404 body=%s", getUnr.Code, getUnr.Body.String())
	}

	// Unrelated non-operator gets empty list and 404 zero-oracle.
	strangerList := ht.do(http.MethodGet, "/api/v1/approvals", "", "stranger@acme.test", "viewer", "finance", "")
	if strangerList.Code != http.StatusOK || strings.Contains(strangerList.Body.String(), secopsReq.ID) {
		t.Fatalf("stranger saw secopsReq: %s", strangerList.Body.String())
	}
	if strangerGet := ht.do(http.MethodGet, "/api/v1/approvals/"+secopsReq.ID, "", "stranger@acme.test", "viewer", "finance", ""); strangerGet.Code != http.StatusNotFound {
		t.Fatalf("stranger Get = %d, want 404", strangerGet.Code)
	}

	// Workload/agent identity (ActorID != "") cannot see others' requests via List/Get or decide.
	agentList := ht.do(http.MethodGet, "/api/v1/approvals", "", "reviewer@acme.test", "viewer", "secops", "agent-worker-1")
	if agentList.Code != http.StatusOK || strings.Contains(agentList.Body.String(), secopsReq.ID) {
		t.Fatalf("agent identity saw other user's secopsReq: %s", agentList.Body.String())
	}
	if agentGet := ht.do(http.MethodGet, "/api/v1/approvals/"+secopsReq.ID, "", "reviewer@acme.test", "viewer", "secops", "agent-worker-1"); agentGet.Code != http.StatusNotFound {
		t.Fatalf("agent identity Get = %d, want 404", agentGet.Code)
	}
	if agentApprove := ht.do(http.MethodPost, "/api/v1/approvals/"+secopsReq.ID+"/approve", `{"reason":"bot"}`, "reviewer@acme.test", "viewer", "secops", "agent-worker-1"); agentApprove.Code != http.StatusForbidden {
		t.Fatalf("agent identity Approve = %d, want 403", agentApprove.Code)
	}

	// Configured non-operator reviewer approves and later revokes secopsReq.
	if appRec := ht.do(http.MethodPost, "/api/v1/approvals/"+secopsReq.ID+"/approve", `{"reason":"secops ok"}`, "reviewer@acme.test", "viewer", "secops", ""); appRec.Code != http.StatusOK {
		t.Fatalf("secops reviewer approve = %d body=%s", appRec.Code, appRec.Body.String())
	}
	if revRec := ht.do(http.MethodPost, "/api/v1/approvals/"+secopsReq.ID+"/revoke", `{"reason":"done"}`, "reviewer@acme.test", "viewer", "secops", ""); revRec.Code != http.StatusOK {
		t.Fatalf("secops reviewer revoke = %d body=%s", revRec.Code, revRec.Body.String())
	}
}
