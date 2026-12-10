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
