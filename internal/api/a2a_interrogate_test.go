package api

import (
	"context"
	"encoding/json"
	"errors"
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
	"github.com/vamsiramakrishnan/aiplex/pkg/a2aprotocol"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/trust"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func newA2AInterrogateReplica(
	t *testing.T,
	store resources.Store,
	tasks a2aprotocol.TaskOwnershipStore,
	rt *connections.Runtime,
	curTenant *string,
	getIdent func() *models.WIFIdentity,
	getAccess func() *models.ResolvedAccess,
) (*ConnectedHandler, *A2AGatewayHandler, chi.Router) {
	t.Helper()
	h := NewConnectedHandler(store, rt, func(*http.Request) (string, error) { return *curTenant, nil }, nil, true)
	h.PublicURL = "https://gateway.example"
	h.Trust = trust.NewService(usageledger.NewMemoryStore(), store)
	h.AccessPoint.AuthorizationServers = []string{"https://auth.example"}
	h.ResolveAccess = func(context.Context, *models.WIFIdentity) (*models.ResolvedAccess, error) { return getAccess(), nil }

	gw := NewA2AGatewayHandler(h, tasks)
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := context.WithValue(req.Context(), keyRequestID, "req-a2a-interrogate")
			if id := getIdent(); id != nil {
				ctx = context.WithValue(ctx, keyWIFIdentity, id)
				ctx = context.WithValue(ctx, keyWIFAccess, getAccess())
			}
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	r.Route("/ap/{apid}", func(sub chi.Router) {
		gw.MountAP(sub)
	})
	return h, gw, r
}

func seedA2AConn(t *testing.T, store resources.Store, tenant, id, endpoint, identRef, ownerPrincipal string, aclVis sharing.Visibility, maxPayload int64) resources.Record {
	t.Helper()
	conn := cloudagents.Connection{
		ID:                   id,
		TenantID:             tenant,
		Provider:             cloudagents.ProviderA2A,
		Endpoint:             endpoint,
		ResourceID:           "res-" + id,
		IdentityRef:          identRef,
		GovernanceBindingRef: "arn:aws:iam::999999999999:role/secret-" + id,
		NetworkProfileRef:    "vpc-secret-net-" + id,
		MaxPayloadBytes:      maxPayload,
		GovernanceMode:       "invocation",
	}
	raw, err := json.Marshal(conn)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := store.Put(context.Background(), resources.Record{TenantID: tenant, Kind: agentplex.KindAgentConnection, ID: id, Spec: raw}, 0)
	if err != nil {
		t.Fatal(err)
	}
	acl := AgentConnectionACL{
		ConnectionID: id,
		TenantID:     tenant,
		Owner:        sharing.Owner{PrincipalID: ownerPrincipal},
		Visibility:   aclVis,
	}
	aclRaw, _ := json.Marshal(acl)
	if _, err := store.Put(context.Background(), resources.Record{TenantID: tenant, Kind: KindAgentConnectionACL, ID: id, Spec: aclRaw}, 0); err != nil {
		t.Fatal(err)
	}
	return rec
}

func fullA2AScopes(connIDs ...string) []string {
	var out []string
	for _, id := range connIDs {
		for _, op := range []string{
			"invoke",
			cloudagents.A2AOperationSend,
			cloudagents.A2AOperationSendSubscribe,
			cloudagents.A2AOperationGet,
			cloudagents.A2AOperationCancel,
			cloudagents.A2AOperationCard,
		} {
			out = append(out, "a2a:agent:"+id+":"+op)
		}
	}
	return out
}

func TestA2AInterrogateTaskHijackMultiReplicaRaceAndZeroUpstream(t *testing.T) {
	var upstreamCalls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		body, _ := io.ReadAll(r.Body)
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				ID string `json:"id"`
			} `json:"params"`
		}
		_ = json.Unmarshal(body, &msg)
		state := "completed"
		if msg.Method == "tasks/cancel" {
			state = "canceled"
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(msg.ID)+`,"result":{"id":"`+msg.Params.ID+`","status":{"state":"`+state+`"}}}`)
	}))
	t.Cleanup(upstream.Close)

	store := resources.NewMemoryStore()
	now := time.Date(2026, 12, 8, 9, 30, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	tasks := a2aprotocol.NewResourceTaskStore(store, a2aprotocol.WithTaskClock(clock), a2aprotocol.WithTaskTTL(10*time.Minute))

	t.Setenv("A2A_HOST_CRED", "secret-a2a-upstream-token")
	rt, err := connections.New(connections.Config{
		Network: endpointpolicy.Config{AllowedOrigins: []string{upstream.URL}, AllowLoopback: true},
		Identities: []connections.Identity{
			{ID: "host", TenantID: "tenant-a", Type: "bearer-env", TokenEnv: "A2A_HOST_CRED", AllowedOrigins: []string{upstream.URL}},
			{ID: "host", TenantID: "tenant-b", Type: "bearer-env", TokenEnv: "A2A_HOST_CRED", AllowedOrigins: []string{upstream.URL}},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	tenantA, tenantB := "tenant-a", "tenant-b"
	var identA, identB *models.WIFIdentity
	var accA, accB *models.ResolvedAccess

	_, _, rA := newA2AInterrogateReplica(t, store, tasks, rt, &tenantA, func() *models.WIFIdentity { return identA }, func() *models.ResolvedAccess { return accA })
	_, _, rB := newA2AInterrogateReplica(t, store, tasks, rt, &tenantB, func() *models.WIFIdentity { return identB }, func() *models.ResolvedAccess { return accB })

	makeIdent := func(sub, actor string) (*models.WIFIdentity, *models.ResolvedAccess) {
		id := apUser(sub, "eng")
		id.PrincipalID = auth.CanonicalPrincipalID(apIssuer, "people", sub)
		id.ActorID = actor
		acc := &models.ResolvedAccess{
			Identity: *id,
			Scopes:   fullA2AScopes("a2a-worker", "a2a-other"),
			Roles:    []models.IAMRole{models.RoleAdmin},
		}
		return id, acc
	}

	aliceID, aliceAcc := makeIdent("alice", "actor-1")
	identA, accA = aliceID, aliceAcc
	identB, accB = aliceID, aliceAcc

	for _, ten := range []string{tenantA, tenantB} {
		seedA2AConn(t, store, ten, "a2a-worker", upstream.URL+"/a2a/worker", "host", aliceID.PrincipalID, sharing.VisibilityTenant, 16384)
		seedA2AConn(t, store, ten, "a2a-other", upstream.URL+"/a2a/other", "host", aliceID.PrincipalID, sharing.VisibilityTenant, 16384)
		ap := AccessPoint{
			ID:          "ap-a2a",
			CallerKinds: []string{CallerUser, CallerAgent},
			Agents: []AccessPointAgent{
				{Name: "worker", ConnectionRef: "a2a-worker"},
				{Name: "other", ConnectionRef: "a2a-other"},
			},
		}
		apRaw, _ := json.Marshal(ap)
		if _, err := store.Put(context.Background(), resources.Record{TenantID: ten, Kind: AccessPointKind, ID: "ap-a2a", Spec: apRaw}, 0); err != nil {
			t.Fatal(err)
		}
	}

	postRPC := func(r chi.Router, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	// Alice binds "task-owned-1" via replica A.
	wSend := postRPC(rA, "/ap/ap-a2a/a2a/worker", `{"jsonrpc":"2.0","id":"1","method":"tasks/send","params":{"id":"task-owned-1","message":{"role":"user","parts":[{"type":"text","text":"hello"}]}}}`)
	if wSend.Code != http.StatusOK || upstreamCalls.Load() != 1 {
		t.Fatalf("initial Alice tasks/send failed: code=%d calls=%d body=%s", wSend.Code, upstreamCalls.Load(), wSend.Body.String())
	}

	hijackPayloads := []struct {
		name string
		body string
	}{
		{"tasks_get", `{"jsonrpc":"2.0","id":"2","method":"tasks/get","params":{"id":"task-owned-1"}}`},
		{"tasks_cancel", `{"jsonrpc":"2.0","id":"3","method":"tasks/cancel","params":{"id":"task-owned-1"}}`},
		{"conflicting_tasks_send", `{"jsonrpc":"2.0","id":"4","method":"tasks/send","params":{"id":"task-owned-1","message":{"role":"user","parts":[{"type":"text","text":"hijack"}]}}}`},
		{"conflicting_sendSubscribe", `{"jsonrpc":"2.0","id":"5","method":"tasks/sendSubscribe","params":{"id":"task-owned-1","message":{"role":"user","parts":[{"type":"text","text":"hijack"}]}}}`},
	}

	// Same-tenant different-principal (bob) via replica B: all fail with 403 TASK_FORBIDDEN, 0 upstream hits.
	bobID, bobAcc := makeIdent("bob", "actor-1")
	tenantB = "tenant-a" // point replica B to tenant-a to test cross-replica same-tenant hijack
	identB, accB = bobID, bobAcc
	for _, p := range hijackPayloads {
		w := postRPC(rB, "/ap/ap-a2a/a2a/worker", p.body)
		if w.Code != http.StatusForbidden || w.Header().Get(errorcode.Header) != "TASK_FORBIDDEN" {
			t.Fatalf("bob same-tenant %s got %d (%s), want 403 TASK_FORBIDDEN: %s", p.name, w.Code, w.Header().Get(errorcode.Header), w.Body.String())
		}
	}

	// Same-tenant same-principal different-actor (actor-intruder) via replica B: all fail with 403 TASK_FORBIDDEN.
	aliceBadActorID, aliceBadActorAcc := makeIdent("alice", "actor-intruder")
	identB, accB = aliceBadActorID, aliceBadActorAcc
	for _, p := range hijackPayloads {
		w := postRPC(rB, "/ap/ap-a2a/a2a/worker", p.body)
		if w.Code != http.StatusForbidden || w.Header().Get(errorcode.Header) != "TASK_FORBIDDEN" {
			t.Fatalf("wrong-actor %s got %d (%s), want 403 TASK_FORBIDDEN: %s", p.name, w.Code, w.Header().Get(errorcode.Header), w.Body.String())
		}
	}

	// Same-tenant same-principal+actor wrong-agent (other) via replica B: all fail with 403 TASK_FORBIDDEN.
	identB, accB = aliceID, aliceAcc
	for _, p := range hijackPayloads {
		w := postRPC(rB, "/ap/ap-a2a/a2a/other", p.body)
		if w.Code != http.StatusForbidden || w.Header().Get(errorcode.Header) != "TASK_FORBIDDEN" {
			t.Fatalf("wrong-agent %s got %d (%s), want 403 TASK_FORBIDDEN: %s", p.name, w.Code, w.Header().Get(errorcode.Header), w.Body.String())
		}
	}

	// Cross-tenant (tenant-b) replay of Alice's task_id on tasks/get & tasks/cancel fails closed (404, 0 upstream hits),
	// and accessing an AP that only exists in tenant-a also fails closed (404, 0 upstream hits).
	tenantB = "tenant-b"
	apOnlyInA, _ := json.Marshal(AccessPoint{
		ID:          "ap-only-in-a",
		CallerKinds: []string{CallerUser},
		Agents:      []AccessPointAgent{{Name: "worker", ConnectionRef: "a2a-worker"}},
	})
	if _, err := store.Put(context.Background(), resources.Record{TenantID: tenantA, Kind: AccessPointKind, ID: "ap-only-in-a", Spec: apOnlyInA}, 0); err != nil {
		t.Fatal(err)
	}
	for _, p := range hijackPayloads[:2] { // tasks/get and tasks/cancel
		w := postRPC(rB, "/ap/ap-a2a/a2a/worker", p.body)
		if w.Code != http.StatusForbidden && w.Code != http.StatusNotFound {
			t.Fatalf("cross-tenant %s got %d (%s), want 403/404: %s", p.name, w.Code, w.Header().Get(errorcode.Header), w.Body.String())
		}
	}
	for _, p := range hijackPayloads {
		w := postRPC(rB, "/ap/ap-only-in-a/a2a/worker", p.body)
		if w.Code != http.StatusNotFound && w.Code != http.StatusForbidden {
			t.Fatalf("cross-tenant AP %s got %d (%s), want 404/403: %s", p.name, w.Code, w.Header().Get(errorcode.Header), w.Body.String())
		}
	}

	// MemoryTaskStore namespaces tasks by (TenantID, TaskID) to prevent cross-tenant
	// squatting and existence oracles, while cross-tenant VerifyOwner fails closed and
	// same-tenant hijack fails with ErrTaskForbidden.
	memTasks := a2aprotocol.NewMemoryTaskStore(a2aprotocol.WithTaskClock(clock))
	if err := memTasks.Bind(context.Background(), a2aprotocol.TaskOwner{TaskID: "task-mem-1", TenantID: "tenant-a", PrincipalID: "alice", ConnectionID: "a2a-worker"}); err != nil {
		t.Fatal(err)
	}
	if err := memTasks.Bind(context.Background(), a2aprotocol.TaskOwner{TaskID: "task-mem-1", TenantID: "tenant-b", PrincipalID: "alice", ConnectionID: "a2a-worker"}); err != nil {
		t.Fatalf("MemoryTaskStore cross-tenant Bind = %v, want isolated namespace nil", err)
	}
	if _, err := memTasks.VerifyOwner(context.Background(), "tenant-c", "alice", "", "a2a-worker", "task-mem-1"); !errors.Is(err, a2aprotocol.ErrTaskNotFound) {
		t.Fatalf("MemoryTaskStore unknown-tenant VerifyOwner = %v, want ErrTaskNotFound", err)
	}
	if err := memTasks.Bind(context.Background(), a2aprotocol.TaskOwner{TaskID: "task-mem-1", TenantID: "tenant-a", PrincipalID: "mallory", ConnectionID: "a2a-worker"}); !errors.Is(err, a2aprotocol.ErrTaskForbidden) {
		t.Fatalf("MemoryTaskStore same-tenant hijack Bind = %v, want ErrTaskForbidden", err)
	}

	if got := upstreamCalls.Load(); got != 1 {
		t.Fatalf("hijack probes caused upstream calls: got %d, want 1", got)
	}

	// Legitimate owner still succeeds on replica B (point replica B to tenant-a) with tasks/get and tasks/cancel.
	tenantB = "tenant-a"
	wGet := postRPC(rB, "/ap/ap-a2a/a2a/worker", `{"jsonrpc":"2.0","id":"10","method":"tasks/get","params":{"id":"task-owned-1"}}`)
	if wGet.Code != http.StatusOK || !strings.Contains(wGet.Body.String(), "completed") {
		t.Fatalf("legitimate replicaB tasks/get failed (%d): %s", wGet.Code, wGet.Body.String())
	}
	wCancel := postRPC(rB, "/ap/ap-a2a/a2a/worker", `{"jsonrpc":"2.0","id":"11","method":"tasks/cancel","params":{"id":"task-owned-1"}}`)
	if wCancel.Code != http.StatusOK || !strings.Contains(wCancel.Body.String(), "canceled") {
		t.Fatalf("legitimate replicaB tasks/cancel failed (%d): %s", wCancel.Code, wCancel.Body.String())
	}

	// Multi-replica 16-goroutine race across two replicas on fresh task_id: strictly one principal claims ownership.
	var raceAliceWins, raceBobWins, raceAliceForbidden, raceBobForbidden atomic.Int64
	raceStart := make(chan struct{})
	var wg sync.WaitGroup
	// Fixed identities passed per-request via dedicated test routers for race isolation.
	makeStaticRouter := func(id *models.WIFIdentity, acc *models.ResolvedAccess) chi.Router {
		h := NewConnectedHandler(store, rt, func(*http.Request) (string, error) { return "tenant-a", nil }, nil, true)
		h.PublicURL = "https://gateway.example"
		h.ResolveAccess = func(context.Context, *models.WIFIdentity) (*models.ResolvedAccess, error) { return acc, nil }
		gw := NewA2AGatewayHandler(h, tasks)
		r := chi.NewRouter()
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				ctx := context.WithValue(req.Context(), keyRequestID, "req-race")
				ctx = context.WithValue(ctx, keyWIFIdentity, id)
				ctx = context.WithValue(ctx, keyWIFAccess, acc)
				next.ServeHTTP(w, req.WithContext(ctx))
			})
		})
		r.Route("/ap/{apid}", func(sub chi.Router) {
			gw.MountAP(sub)
		})
		return r
	}
	rAlice := makeStaticRouter(aliceID, aliceAcc)
	rBob := makeStaticRouter(bobID, bobAcc)
	for i := 0; i < 16; i++ {
		isAlice := i%2 == 0
		wg.Add(1)
		go func(aliceTurn bool) {
			defer wg.Done()
			<-raceStart
			router := rBob
			if aliceTurn {
				router = rAlice
			}
			w := postRPC(router, "/ap/ap-a2a/a2a/worker", `{"jsonrpc":"2.0","id":"r1","method":"tasks/send","params":{"id":"task-raced-cas"}}`)
			switch {
			case w.Code == http.StatusOK && aliceTurn:
				raceAliceWins.Add(1)
			case w.Code == http.StatusOK && !aliceTurn:
				raceBobWins.Add(1)
			case w.Code == http.StatusForbidden && w.Header().Get(errorcode.Header) == "TASK_FORBIDDEN" && aliceTurn:
				raceAliceForbidden.Add(1)
			case w.Code == http.StatusForbidden && w.Header().Get(errorcode.Header) == "TASK_FORBIDDEN" && !aliceTurn:
				raceBobForbidden.Add(1)
			default:
				t.Errorf("unexpected race status=%d code=%s alice=%v body=%s", w.Code, w.Header().Get(errorcode.Header), aliceTurn, w.Body.String())
			}
		}(isAlice)
	}
	close(raceStart)
	wg.Wait()

	if !((raceAliceWins.Load() == 8 && raceBobWins.Load() == 0 && raceBobForbidden.Load() == 8) ||
		(raceBobWins.Load() == 8 && raceAliceWins.Load() == 0 && raceAliceForbidden.Load() == 8)) {
		t.Fatalf("multi-replica A2A task CAS race split ownership: aliceWins=%d aliceForb=%d bobWins=%d bobForb=%d",
			raceAliceWins.Load(), raceAliceForbidden.Load(), raceBobWins.Load(), raceBobForbidden.Load())
	}
}

func TestA2AInterrogateAgentCardZeroSecretsQuarantineAndPolicyStripping(t *testing.T) {
	store := resources.NewMemoryStore()
	tasks := a2aprotocol.NewResourceTaskStore(store)
	t.Setenv("A2A_HOST_CRED", "super-secret-bearer-val")

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(upstream.Close)

	rt, err := connections.New(connections.Config{
		Network:    endpointpolicy.Config{AllowedOrigins: []string{upstream.URL}, AllowLoopback: true},
		Identities: []connections.Identity{{ID: "host", TenantID: "tenant", Type: "bearer-env", TokenEnv: "A2A_HOST_CRED", AllowedOrigins: []string{upstream.URL}}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	tenant := "tenant"
	aliceID := apUser("alice", "eng")
	aliceID.PrincipalID = auth.CanonicalPrincipalID(apIssuer, "people", "alice")
	aliceAcc := &models.ResolvedAccess{
		Identity: *aliceID,
		Scopes:   fullA2AScopes("ag-ok", "ag-quarantined", "ag-blocked", "ag-private-bob"),
		Roles:    nil, // non-admin caller must not see Bob's private ACL connection
	}

	h, gw, router := newA2AInterrogateReplica(t, store, tasks, rt, &tenant, func() *models.WIFIdentity { return aliceID }, func() *models.ResolvedAccess { return aliceAcc })
	_ = gw

	bobPrincipal := auth.CanonicalPrincipalID(apIssuer, "people", "bob")
	seedA2AConn(t, store, tenant, "ag-ok", upstream.URL+"/internal-secret-vpc-path/ok", "secret-id-ref-abc", aliceID.PrincipalID, sharing.VisibilityTenant, 0)
	qRec := seedA2AConn(t, store, tenant, "ag-quarantined", upstream.URL+"/internal-secret-vpc-path/q", "secret-id-ref-q", aliceID.PrincipalID, sharing.VisibilityTenant, 0)
	seedA2AConn(t, store, tenant, "ag-blocked", upstream.URL+"/internal-secret-vpc-path/blk", "secret-id-ref-blk", aliceID.PrincipalID, sharing.VisibilityTenant, 0)
	seedA2AConn(t, store, tenant, "ag-private-bob", upstream.URL+"/internal-secret-vpc-path/priv", "secret-id-ref-priv", bobPrincipal, sharing.VisibilityPrivate, 0)

	// Quarantine ag-quarantined by its exact spec digest.
	opsCaller := sharing.Caller{TenantID: tenant, PrincipalID: "ops-admin", CallerKind: sharing.CallerUser, IsAdmin: true}
	if _, err := h.Trust.Quarantine(context.Background(), opsCaller, usageledger.PlaneA2A, "ag-quarantined", agentConnectionDigest(qRec.Spec), "operator quarantine"); err != nil {
		t.Fatalf("Quarantine failed: %v", err)
	}

	// Access policy blocking ag-blocked for Alice (PlaneAgent matches Targets.Agents).
	pol := accesspolicy.Policy{
		ID:            "deny-ag-blocked",
		Scope:         accesspolicy.Scope{Kind: "tenant"},
		Planes:        []string{accesspolicy.PlaneAgent},
		Mode:          accesspolicy.ModeEnforce,
		DefaultEffect: accesspolicy.EffectAllow,
		Rules: []accesspolicy.Rule{{
			ID:       "block-ag-blocked",
			Planes:   []string{accesspolicy.PlaneAgent},
			Effect:   "deny",
			Subjects: accesspolicy.SubjectSpec{Any: true},
			Targets:  accesspolicy.TargetSpec{Agents: []string{"ag-blocked", "blocked-skill"}},
		}},
	}
	polRaw, _ := json.Marshal(pol)
	if _, err := store.Put(context.Background(), resources.Record{TenantID: tenant, Kind: accesspolicy.Kind, ID: "pol-1", Spec: polRaw}, 0); err != nil {
		t.Fatal(err)
	}

	ap := AccessPoint{
		ID:          "ap-cards",
		CallerKinds: []string{CallerUser},
		Agents: []AccessPointAgent{
			{Name: "healthy-skill", ConnectionRef: "ag-ok"},
			{Name: "quarantined-skill", ConnectionRef: "ag-quarantined"},
			{Name: "blocked-skill", ConnectionRef: "ag-blocked"},
			{Name: "private-skill", ConnectionRef: "ag-private-bob"},
		},
	}
	apRaw, _ := json.Marshal(ap)
	if _, err := store.Put(context.Background(), resources.Record{TenantID: tenant, Kind: AccessPointKind, ID: "ap-cards", Spec: apRaw}, 0); err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ap/ap-cards/.well-known/agent.json", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("agent card GET failed (%d): %s", w.Code, w.Body.String())
	}

	raw := w.Body.String()
	for _, forbidden := range []string{
		"secret-id-ref-abc",
		"secret-id-ref-q",
		"secret-id-ref-blk",
		"secret-id-ref-priv",
		"identity_ref",
		"governance_binding_ref",
		"network_profile_ref",
		"arn:aws:iam",
		"internal-secret-vpc-path",
		upstream.URL,
		"super-secret-bearer-val",
		"quarantined-skill",
		"ag-quarantined",
		"blocked-skill",
		"ag-blocked",
		"private-skill",
		"ag-private-bob",
	} {
		if strings.Contains(raw, forbidden) {
			t.Fatalf("agent card leaked forbidden material %q: %s", forbidden, raw)
		}
	}

	var card a2aprotocol.AgentCard
	if err := json.Unmarshal(w.Body.Bytes(), &card); err != nil {
		t.Fatalf("unmarshal agent card failed: %v", err)
	}
	if card.URL != "https://gateway.example/ap/ap-cards/a2a" {
		t.Fatalf("card.URL = %q, want public gateway URL", card.URL)
	}
	if len(card.Skills) != 1 || card.Skills[0].ID != "healthy-skill" {
		t.Fatalf("expected strictly [healthy-skill], got %+v", card.Skills)
	}

	// Corrupt AccessPolicy record in store must fail closed (503) rather than serving open card.
	if _, err := store.Put(context.Background(), resources.Record{TenantID: tenant, Kind: accesspolicy.Kind, ID: "corrupt", Spec: json.RawMessage(`{"mode":"invalid-mode"}`)}, 0); err != nil {
		t.Fatal(err)
	}
	wCorrupt := httptest.NewRecorder()
	router.ServeHTTP(wCorrupt, httptest.NewRequest(http.MethodGet, "/ap/ap-cards/.well-known/agent.json", nil))
	if wCorrupt.Code != http.StatusServiceUnavailable {
		t.Fatalf("corrupt access policy on agent card got %d, want 503 fail-closed: %s", wCorrupt.Code, wCorrupt.Body.String())
	}
}

func TestA2AInterrogateSSEBoundsAndMalformedJSONRPCZeroUpstream(t *testing.T) {
	var upstreamCalls atomic.Int64
	var streamMode atomic.Value
	streamMode.Store("too-many-events")

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		switch streamMode.Load().(string) {
		case "too-many-events":
			for i := 0; i < 10; i++ {
				_, _ = io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"id\":\"1\",\"result\":{\"seq\":"+string(rune('0'+i))+"}}\n\n")
				if fl != nil {
					fl.Flush()
				}
			}
		case "too-many-bytes":
			big := strings.Repeat("x", 1024)
			_, _ = io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"id\":\"2\",\"result\":{\"blob\":\""+big+"\"}}\n\n")
			if fl != nil {
				fl.Flush()
			}
		}
	}))
	t.Cleanup(upstream.Close)

	store := resources.NewMemoryStore()
	tasks := a2aprotocol.NewResourceTaskStore(store)
	t.Setenv("A2A_HOST_CRED", "secret-token")
	rt, err := connections.New(connections.Config{
		Network:    endpointpolicy.Config{AllowedOrigins: []string{upstream.URL}, AllowLoopback: true},
		Identities: []connections.Identity{{ID: "host", TenantID: "tenant", Type: "bearer-env", TokenEnv: "A2A_HOST_CRED", AllowedOrigins: []string{upstream.URL}}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	tenant := "tenant"
	aliceID := apUser("alice", "eng")
	aliceID.PrincipalID = auth.CanonicalPrincipalID(apIssuer, "people", "alice")
	aliceAcc := &models.ResolvedAccess{
		Identity: *aliceID,
		Scopes:   fullA2AScopes("ag-sse"),
		Roles:    []models.IAMRole{models.RoleAdmin},
	}

	_, gw, router := newA2AInterrogateReplica(t, store, tasks, rt, &tenant, func() *models.WIFIdentity { return aliceID }, func() *models.ResolvedAccess { return aliceAcc })
	gw.deps.MaxStreamEvents = 3
	gw.deps.MaxStreamBytes = 256
	gw.deps.MaxStreamDuration = 2 * time.Second

	seedA2AConn(t, store, tenant, "ag-sse", upstream.URL+"/a2a", "host", aliceID.PrincipalID, sharing.VisibilityTenant, 1024)
	apRaw, _ := json.Marshal(AccessPoint{
		ID:          "ap-sse",
		CallerKinds: []string{CallerUser},
		Agents:      []AccessPointAgent{{Name: "streamer", ConnectionRef: "ag-sse"}},
	})
	if _, err := store.Put(context.Background(), resources.Record{TenantID: tenant, Kind: AccessPointKind, ID: "ap-sse", Spec: apRaw}, 0); err != nil {
		t.Fatal(err)
	}

	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/ap/ap-sse/a2a/streamer", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}

	// 1. Exceeding MaxStreamEvents -> 502 A2A_STREAM_INVALID.
	streamMode.Store("too-many-events")
	wEvents := post(`{"jsonrpc":"2.0","id":"1","method":"tasks/sendSubscribe","params":{"id":"task-sse-events"}}`)
	if wEvents.Code != http.StatusBadGateway || wEvents.Header().Get(errorcode.Header) != "A2A_STREAM_INVALID" {
		t.Fatalf("SSE too-many-events got %d (%s), want 502 A2A_STREAM_INVALID: %s", wEvents.Code, wEvents.Header().Get(errorcode.Header), wEvents.Body.String())
	}

	// 2. Exceeding MaxStreamBytes -> 502 A2A_STREAM_INVALID (no OOM).
	streamMode.Store("too-many-bytes")
	wBytes := post(`{"jsonrpc":"2.0","id":"2","method":"tasks/sendSubscribe","params":{"id":"task-sse-bytes"}}`)
	if wBytes.Code != http.StatusBadGateway || wBytes.Header().Get(errorcode.Header) != "A2A_STREAM_INVALID" {
		t.Fatalf("SSE too-many-bytes got %d (%s), want 502 A2A_STREAM_INVALID: %s", wBytes.Code, wBytes.Header().Get(errorcode.Header), wBytes.Body.String())
	}

	// 3. Malformed JSON-RPC batches, duplicate keys, oversized bodies, invalid task IDs fail closed with 0 upstream hits.
	callsBefore := upstreamCalls.Load()
	badRequests := []struct {
		name    string
		body    string
		want502 bool
	}{
		{name: "jsonrpc_batch_array", body: `[{"jsonrpc":"2.0","id":"1","method":"tasks/send","params":{"id":"t1"}}]`},
		{name: "duplicate_keys", body: `{"jsonrpc":"2.0","id":"1","id":"2","method":"tasks/send","params":{"id":"t1"}}`},
		{name: "wrong_jsonrpc_version", body: `{"jsonrpc":"1.0","id":"1","method":"tasks/send","params":{"id":"t1"}}`},
		{name: "path_traversal_task_id", body: `{"jsonrpc":"2.0","id":"1","method":"tasks/send","params":{"id":"../escape"}}`},
		{name: "conn_max_payload_exceeded", body: `{"jsonrpc":"2.0","id":"1","method":"tasks/send","params":{"id":"t1","pad":"` + strings.Repeat("A", 2048) + `"}}`, want502: true},
		{name: "gateway_body_limit_413", body: `{"jsonrpc":"2.0","id":"1","method":"tasks/send","params":{"id":"t1","pad":"` + strings.Repeat("A", int(a2aprotocol.MaxRequestBytes)+64) + `"}}`},
	}
	for _, tc := range badRequests {
		w := post(tc.body)
		if tc.want502 {
			if w.Code != http.StatusBadGateway {
				t.Fatalf("%s expected 502 AGENT_INVOKE_FAILED, got %d: %s", tc.name, w.Code, w.Body.String())
			}
		} else if w.Code < 400 || w.Code >= 500 {
			t.Fatalf("%s expected 4xx fail closed, got %d: %s", tc.name, w.Code, w.Body.String())
		}
	}
	if got := upstreamCalls.Load(); got != callsBefore {
		t.Fatalf("malformed/oversized requests dispatched upstream (%d -> %d)", callsBefore, got)
	}
}
