package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolcredential"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func putAccessPolicy(t *testing.T, store resources.Store, p accesspolicy.Policy) {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	rev := uint64(0)
	if existing, err := store.Get(context.Background(), "tenant", AccessPolicyKind, p.ID); err == nil {
		rev = existing.Revision
	}
	if _, err := store.Put(context.Background(), resources.Record{
		TenantID: "tenant",
		Kind:     AccessPolicyKind,
		ID:       p.ID,
		Spec:     raw,
	}, rev); err != nil {
		t.Fatalf("Put policy %q: %v", p.ID, err)
	}
}

func deleteAccessPolicy(t *testing.T, store resources.Store, id string) {
	t.Helper()
	if existing, err := store.Get(context.Background(), "tenant", AccessPolicyKind, id); err == nil {
		_ = store.Delete(context.Background(), "tenant", AccessPolicyKind, id, existing.Revision)
	}
}

func TestEveryModelWireEnforcesAccessPolicy(t *testing.T) {
	f := newAPFixture(t)
	ledger := usageledger.NewMemoryStore()
	f.h.Ledger = usageledger.NewRecorder(ledger, usageledger.WithErrorHandler(func(_ usageledger.Record, err error) {
		t.Errorf("unexpected ledger error: %v", err)
	}))

	// Separate regional upstreams so we can assert exact routing failover (US vs EU).
	var regionMu sync.Mutex
	var usCalls, euCalls int
	usUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		regionMu.Lock()
		usCalls++
		regionMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chat-us","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"us"},"finish_reason":"stop"}]}`))
	}))
	t.Cleanup(usUp.Close)
	euUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		regionMu.Lock()
		euCalls++
		regionMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chat-eu","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"eu"},"finish_reason":"stop"}]}`))
	}))
	t.Cleanup(euUp.Close)
	respUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp_test_1","model":"o3-pro","status":"completed","usage":{"input_tokens":4,"output_tokens":2,"total_tokens":6}}`))
	}))
	t.Cleanup(respUp.Close)

	rt, err := connections.New(connections.Config{
		Network: endpointpolicy.Config{
			AllowedOrigins: []string{f.upstream.URL, usUp.URL, euUp.URL, respUp.URL},
			AllowLoopback:  true,
		},
		Identities: []connections.Identity{
			{ID: "host", TenantID: "tenant", Type: "bearer-env", TokenEnv: "COHESION_HOST_CREDENTIAL", AllowedOrigins: []string{f.upstream.URL, usUp.URL, euUp.URL, respUp.URL}},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.h.Runtime = rt
	installProviderCredentials(t, f.h)

	// Mount /api/v1/policies alongside /ap/* on f.router.
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := context.WithValue(r.Context(), keyRequestID, "req-policy-test")
			if f.identity != nil {
				ctx = context.WithValue(ctx, keyWIFIdentity, f.identity)
				ctx = context.WithValue(ctx, keyWIFAccess, f.access)
			}
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	})
	f.h.MountAccessPointEndpoints(router)
	router.Route("/api/v1", func(r chi.Router) {
		f.h.MountAccessPoints(r)
		r.Route("/policies", func(pr chi.Router) {
			pr.Get("/", f.h.Resources(AccessPolicyKind))
			pr.Get("/{id}", f.h.Resources(AccessPolicyKind))
			pr.Put("/{id}", f.h.Resources(AccessPolicyKind))
			pr.Delete("/{id}", f.h.Resources(AccessPolicyKind))
			pr.Post("/explain", f.h.ExplainAccessPolicy)
			pr.Post("/project", f.h.ProjectAccessPolicy)
			pr.Post("/{id}/test", f.h.TestAccessPolicy)
		})
	})
	f.router = router

	// Register one surface for every supported provider + wire shape.
	mustProviderConn := func(id string, p modelapi.Provider, protocol string, origin string, models []string, authRef *toolcredential.Auth, modelLabels map[string]map[string]string, opIDs ...string) {
		t.Helper()
		ops, err := modelapi.SelectProviderOperations(p.ID, opIDs...)
		if err != nil {
			t.Fatalf("SelectProviderOperations(%s, %v): %v", p.ID, opIDs, err)
		}
		conn := ModelConnection{
			Surface: modelapi.Surface{
				ID:          id,
				Protocol:    protocol,
				Origin:      origin,
				Models:      models,
				ModelLabels: modelLabels,
				Operations:  ops,
				Provider:    &p,
			},
			IdentityRef: "host",
			Auth:        authRef,
		}
		putProviderSurface(t, f.store, conn)
	}

	mustProviderConn(
		"oai-us",
		modelapi.Provider{ID: modelapi.ProviderOpenAI},
		modelapi.ProtocolOpenAIChat,
		usUp.URL,
		[]string{"gpt-4o"},
		bearerRef,
		map[string]map[string]string{"gpt-4o": {"residency": "us", "tier": "standard"}},
		"openai.v1.chat-completions",
	)
	mustProviderConn(
		"oai-eu",
		modelapi.Provider{ID: modelapi.ProviderOpenAI},
		modelapi.ProtocolOpenAIChat,
		euUp.URL,
		[]string{"gpt-4o"},
		bearerRef,
		map[string]map[string]string{"gpt-4o": {"residency": "eu", "tier": "standard"}},
		"openai.v1.chat-completions",
	)
	mustProviderConn(
		"oai-resp",
		modelapi.Provider{ID: modelapi.ProviderOpenAI},
		modelapi.ProtocolOpenAIResponses,
		respUp.URL,
		[]string{"o3-pro"},
		bearerRef,
		nil,
		"openai.v1.responses",
	)
	mustProviderConn(
		"ant-direct",
		modelapi.Provider{ID: modelapi.ProviderAnthropic, AnthropicVersion: "2023-06-01"},
		modelapi.ProtocolAnthropicMessages,
		f.upstream.URL,
		[]string{"claude-opus-4-6"},
		anthropicRef,
		nil,
		"anthropic.messages",
	)
	mustProviderConn(
		"bedrock-main",
		modelapi.Provider{ID: modelapi.ProviderBedrock, Region: "us-east-1"},
		modelapi.ProtocolBedrockConverse,
		f.upstream.URL,
		[]string{"anthropic.claude-sonnet-4"},
		bearerRef,
		nil,
		"bedrock.converse",
	)
	mustProviderConn(
		"bedrock-inv",
		modelapi.Provider{ID: modelapi.ProviderBedrock, Region: "us-east-1"},
		modelapi.ProtocolBedrockInvoke,
		f.upstream.URL,
		[]string{"anthropic.claude-instant"},
		bearerRef,
		nil,
		"bedrock.invoke",
	)
	mustProviderConn(
		"bedrock-mantle",
		modelapi.Provider{ID: modelapi.ProviderBedrock, Region: "us-east-1"},
		modelapi.ProtocolAnthropicMessages,
		f.upstream.URL,
		[]string{"mantle-claude"},
		bearerRef,
		nil,
		modelapi.BedrockMantleMessagesOperation,
	)
	mustProviderConn(
		"azure-oai",
		modelapi.Provider{ID: modelapi.ProviderAzureOpenAI, APIVersion: "2024-10-21"},
		modelapi.ProtocolOpenAIChat,
		f.upstream.URL,
		[]string{"azure-gpt"},
		azureRef,
		nil,
		"azure.v1.chat-completions", "azure.deployments.chat-completions",
	)
	mustProviderConn(
		"azure-foundry",
		modelapi.Provider{ID: modelapi.ProviderAzureOpenAI, APIVersion: "2024-10-21"},
		modelapi.ProtocolAnthropicMessages,
		f.upstream.URL,
		[]string{"foundry-claude"},
		azureRef,
		nil,
		modelapi.AzureAnthropicMessagesOperation,
	)

	// BAIC surface.
	baicOps, err := modelapi.SelectOperations(
		modelapi.BusinessAICodeGenerateOperation,
		modelapi.BusinessAICodeStreamGenerateOperation,
	)
	if err != nil {
		t.Fatal(err)
	}
	putProviderSurface(t, f.store, ModelConnection{
		Surface: modelapi.Surface{
			ID:         "baic-surf",
			Protocol:   modelapi.ProtocolBusinessAICode,
			Origin:     f.upstream.URL,
			APIVersion: "v1beta",
			Project:    "ge-proj",
			Location:   "global",
			Models:     []string{"baic-pro"},
			Operations: baicOps,
			BusinessAICode: &modelapi.BusinessAICodeConfig{
				UserTier:         "gcp-ge-standard-tier",
				AllowedUserTiers: []string{"gcp-ge-standard-tier"},
			},
		},
		IdentityRef: "host",
	})

	// Google/Vertex GenAI surface already registered by newAPFixture as "genai";
	// ensure it also includes "gemini-2.5-flash" so allowed-flash uses a distinct native model.
	genaiRec, err := f.store.Get(context.Background(), "tenant", "model-surface", "genai")
	if err != nil {
		t.Fatal(err)
	}
	var genaiConn ModelConnection
	if err := json.Unmarshal(genaiRec.Spec, &genaiConn); err != nil {
		t.Fatal(err)
	}
	genaiConn.Surface.Models = append(genaiConn.Surface.Models, "gemini-2.5-flash")
	genaiSpec, _ := json.Marshal(genaiConn)
	if _, err := f.store.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: "model-surface", ID: "genai", Spec: genaiSpec}, genaiRec.Revision); err != nil {
		t.Fatal(err)
	}

	ap := AccessPoint{
		ID:          "enterprise",
		DisplayName: "Enterprise",
		CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{
			{
				Name: "residency-gpt",
				Backends: []routing.Backend{
					{SurfaceRef: "oai-us", NativeModel: "gpt-4o"},
					{SurfaceRef: "oai-eu", NativeModel: "gpt-4o"},
				},
			},
			{Name: "oai-chat", SurfaceRef: "oai-us", NativeModel: "gpt-4o"},
			{Name: "o3-pro", SurfaceRef: "oai-resp", NativeModel: "o3-pro"},
			{Name: "claude-opus-4-6", SurfaceRef: "ant-direct", NativeModel: "claude-opus-4-6"},
			{Name: "gemini-2.5-pro", SurfaceRef: "genai", NativeModel: "gemini-2.5-pro"},
			{Name: "baic-pro", SurfaceRef: "baic-surf", NativeModel: "baic-pro"},
			{Name: "bedrock-sonnet", SurfaceRef: "bedrock-main", NativeModel: "anthropic.claude-sonnet-4"},
			{Name: "bedrock-instant", SurfaceRef: "bedrock-inv", NativeModel: "anthropic.claude-instant"},
			{Name: "mantle-claude", SurfaceRef: "bedrock-mantle", NativeModel: "mantle-claude"},
			{Name: "azure-gpt", SurfaceRef: "azure-oai", NativeModel: "azure-gpt"},
			{Name: "foundry-claude", SurfaceRef: "azure-foundry", NativeModel: "foundry-claude"},
			{Name: "allowed-flash", SurfaceRef: "genai", NativeModel: "gemini-2.5-flash"},
		},
	}
	f.put(AccessPointKind, "enterprise", ap)

	allScopes := append([]string(nil), apAllScopes...)
	for _, s := range []string{"oai-us", "oai-eu", "oai-resp", "ant-direct", "bedrock-main", "bedrock-inv", "bedrock-mantle", "azure-oai", "azure-foundry", "baic-surf", "genai"} {
		allScopes = append(allScopes, "llm:surface:"+s+":*")
	}
	for _, m := range []string{"gpt-4o", "o3-pro", "claude-opus-4-6", "anthropic.claude-sonnet-4", "anthropic.claude-instant", "mantle-claude", "azure-gpt", "foundry-claude", "baic-pro", "gemini-2.5-pro", "gemini-2.5-flash"} {
		allScopes = append(allScopes, "llm:model:"+m)
	}

	source := auth.MembershipSource(apIssuer, "people")

	// Enforce policy: deny interns across EVERY wire except allowed-flash;
	// deny eu-staff on residency=us; also add audit-only policy on allowed-flash.
	putAccessPolicy(t, f.store, accesspolicy.Policy{
		ID:     "deny-interns-models",
		Scope:  accesspolicy.Scope{Kind: accesspolicy.ScopeAccessPoint, ID: "enterprise"},
		Planes: []string{accesspolicy.PlaneModel},
		Mode:   accesspolicy.ModeEnforce,
		Rules: []accesspolicy.Rule{{
			ID:       "deny-interns-all-except-flash",
			Effect:   accesspolicy.EffectDeny,
			Subjects: accesspolicy.SubjectSpec{Groups: []accesspolicy.GroupRef{{Source: source, ID: "interns"}}},
			Targets: accesspolicy.TargetSpec{
				Models: []string{"oai-chat", "gpt-4o", "o3-pro", "claude-opus-4-6", "gemini-2.5-pro", "baic-pro", "bedrock-sonnet", "anthropic.claude-sonnet-4", "bedrock-instant", "anthropic.claude-instant", "mantle-claude", "azure-gpt", "foundry-claude"},
			},
			Message: "model blocked for interns group",
		}},
	})

	wireCases := []struct {
		name      string
		path      string
		body      string
		wantError bool
	}{
		{"openai-chat", "/ap/enterprise/v1/chat/completions", `{"model":"oai-chat","messages":[{"role":"user","content":"hi"}]}`, true},
		{"openai-responses", "/ap/enterprise/v1/responses", `{"model":"o3-pro","input":"hi"}`, true},
		{"anthropic-messages", "/ap/enterprise/v1/messages", `{"model":"claude-opus-4-6","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`, true},
		{"google-genai", "/ap/enterprise/v1beta/models/gemini-2.5-pro:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, true},
		{"genai-to-baic", "/ap/enterprise/v1beta/models/baic-pro:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, true},
		{"native-baic", "/ap/enterprise/v1beta/projects/caller/locations/global:generateContent", `{"aicode":{"experience":"baic-pro"},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, true},
		{"bedrock-converse", "/ap/enterprise/model/bedrock-sonnet/converse", `{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`, true},
		{"bedrock-invoke", "/ap/enterprise/model/bedrock-instant/invoke", `{"prompt":"hi"}`, true},
		{"bedrock-mantle", "/ap/enterprise/v1/messages", `{"model":"mantle-claude","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`, true},
		{"azure-openai", "/ap/enterprise/openai/v1/chat/completions", `{"model":"azure-gpt","messages":[{"role":"user","content":"hi"}]}`, true},
		{"azure-foundry-anthropic", "/ap/enterprise/v1/messages", `{"model":"foundry-claude","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`, true},
	}

	// 1. Denied group (`interns`) blocked on EVERY model wire with 403 ACCESS_POLICY_DENIED and 0 upstream calls.
	f.as(apUser("intern-1", "interns"), allScopes...)
	for _, tc := range wireCases {
		t.Run("deny_intern/"+tc.name, func(t *testing.T) {
			beforeUp := len(f.upstreamCalls())
			regionMu.Lock()
			beforeUS := usCalls
			regionMu.Unlock()

			w := f.do(http.MethodPost, tc.path, tc.body, "Content-Type", "application/json")
			if w.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403 (body: %s)", w.Code, w.Body.String())
			}
			if got := w.Header().Get("X-Aiplex-Error-Code"); got != "ACCESS_POLICY_DENIED" {
				t.Fatalf("X-Aiplex-Error-Code = %q, want ACCESS_POLICY_DENIED (body: %s)", got, w.Body.String())
			}
			if !strings.Contains(w.Body.String(), "model blocked for interns group") {
				t.Fatalf("expected safe refusal message in native error body, got %s", w.Body.String())
			}
			regionMu.Lock()
			afterUS := usCalls
			regionMu.Unlock()
			if len(f.upstreamCalls()) != beforeUp || afterUS != beforeUS {
				t.Fatalf("upstream must not be called when policy denies")
			}
		})
	}

	// Verify ledger captured PolicyID & PolicyRule on refusals.
	f.h.flushLedger()
	page, err := ledger.List(context.Background(), "tenant", usageledger.Query{Limit: 50})
	if err != nil || len(page.Records) == 0 {
		t.Fatalf("expected denied ledger records, err=%v count=%d", err, len(page.Records))
	}
	for _, rec := range page.Records {
		if rec.Status != usageledger.StatusDenied || rec.PolicyID != "deny-interns-models" || rec.PolicyRule != "deny-interns-all-except-flash" {
			t.Fatalf("unexpected ledger refusal attribution: %+v", rec)
		}
	}

	// 2. Overlapping groups (`senior-eng` + `interns`): deny wins!
	f.as(apUser("dual-user", "senior-eng", "interns"), allScopes...)
	wDual := f.do(http.MethodPost, "/ap/enterprise/v1/messages", `{"model":"claude-opus-4-6","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`, "Content-Type", "application/json")
	if wDual.Code != http.StatusForbidden {
		t.Fatalf("expected overlapping interns+senior-eng to deny (deny wins), got %d %s", wDual.Code, wDual.Body.String())
	}

	// 3. Different identity source with same group ID "interns" must NOT match source-qualified rule.
	otherPoolUser := &models.WIFIdentity{
		PrincipalID: auth.CanonicalPrincipalID("https://other-idp.example", "pool-x", "bob"),
		Subject:     "bob",
		Provider:    "https://other-idp.example",
		PoolID:      "pool-x",
		IsWorkforce: true,
		Groups:      []string{"interns"},
	}
	f.as(otherPoolUser, allScopes...)
	wOther := f.do(http.MethodPost, "/ap/enterprise/v1/messages", `{"model":"claude-opus-4-6","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`, "Content-Type", "application/json")
	if wOther.Code != http.StatusOK {
		t.Fatalf("expected caller from other source to be allowed, got %d %s", wOther.Code, wOther.Body.String())
	}

	// 4. Allowed group (`senior-eng`) succeeds across ALL wires!
	f.as(apUser("alice-senior", "senior-eng"), allScopes...)
	for _, tc := range wireCases {
		t.Run("allow_senior/"+tc.name, func(t *testing.T) {
			w := f.do(http.MethodPost, tc.path, tc.body, "Content-Type", "application/json")
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (body: %s)", w.Code, w.Body.String())
			}
		})
	}

	// 5. Unknown groups (`Groups == nil` -> GroupsKnown=false):
	// fails closed with 503 ACCESS_POLICY_UNAVAILABLE on targeted model, passes on untargeted model alias.
	unknownUser := apUser("unknown-grp-user")
	unknownUser.Groups = nil
	f.as(unknownUser, allScopes...)
	wUnkTargeted := f.do(http.MethodPost, "/ap/enterprise/v1/messages", `{"model":"claude-opus-4-6","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`, "Content-Type", "application/json")
	if wUnkTargeted.Code != http.StatusServiceUnavailable || wUnkTargeted.Header().Get("X-Aiplex-Error-Code") != "ACCESS_POLICY_UNAVAILABLE" {
		t.Fatalf("expected 503 ACCESS_POLICY_UNAVAILABLE on unknown groups, got %d (%q) %s", wUnkTargeted.Code, wUnkTargeted.Header().Get("X-Aiplex-Error-Code"), wUnkTargeted.Body.String())
	}
	wUnkAllowed := f.do(http.MethodPost, "/ap/enterprise/v1beta/models/allowed-flash:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, "Content-Type", "application/json")
	if wUnkAllowed.Code != http.StatusOK {
		t.Fatalf("expected untargeted model allowed-flash to pass with unknown groups, got %d %s", wUnkAllowed.Code, wUnkAllowed.Body.String())
	}

	// 6. Routed EU/US failover via Surface.ModelLabels: deny residency=us for eu-staff -> skips US and serves EU!
	putAccessPolicy(t, f.store, accesspolicy.Policy{
		ID:     "eu-residency-enforcement",
		Scope:  accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes: []string{accesspolicy.PlaneModel},
		Mode:   accesspolicy.ModeEnforce,
		Rules: []accesspolicy.Rule{{
			ID:       "block-us-residency",
			Effect:   accesspolicy.EffectDeny,
			Subjects: accesspolicy.SubjectSpec{Groups: []accesspolicy.GroupRef{{Source: source, ID: "eu-staff"}}},
			Targets:  accesspolicy.TargetSpec{ModelLabels: map[string][]string{"residency": {"us"}}},
			Message:  "eu-staff requires EU data residency",
		}},
	})
	f.as(apUser("klaus", "eu-staff"), allScopes...)
	regionMu.Lock()
	usBefore, euBefore := usCalls, euCalls
	regionMu.Unlock()
	wRouted := f.do(http.MethodPost, "/ap/enterprise/v1/chat/completions", `{"model":"residency-gpt","messages":[{"role":"user","content":"hallo"}]}`, "Content-Type", "application/json")
	if wRouted.Code != http.StatusOK || !strings.Contains(wRouted.Body.String(), `"eu"`) {
		t.Fatalf("expected routed failover to EU backend, got %d %s", wRouted.Code, wRouted.Body.String())
	}
	regionMu.Lock()
	usAfter, euAfter := usCalls, euCalls
	regionMu.Unlock()
	if usAfter != usBefore || euAfter != euBefore+1 {
		t.Fatalf("expected US backend skipped and EU called once: us %d->%d eu %d->%d", usBefore, usAfter, euBefore, euAfter)
	}

	// 7. Discovery hiding on /v1/models and /v1beta/models:
	f.as(apUser("intern-1", "interns"), allScopes...)
	wListOAI := f.do(http.MethodGet, "/ap/enterprise/v1/models", "")
	if wListOAI.Code != http.StatusOK {
		t.Fatalf("list models failed: %d %s", wListOAI.Code, wListOAI.Body.String())
	}
	if strings.Contains(wListOAI.Body.String(), `"claude-opus-4-6"`) || !strings.Contains(wListOAI.Body.String(), `"allowed-flash"`) {
		t.Fatalf("expected intern /v1/models to hide claude-opus-4-6 and show allowed-flash, got %s", wListOAI.Body.String())
	}
	wListGenAI := f.do(http.MethodGet, "/ap/enterprise/v1beta/models", "")
	if wListGenAI.Code != http.StatusOK {
		t.Fatalf("list v1beta models failed: %d %s", wListGenAI.Code, wListGenAI.Body.String())
	}
	if strings.Contains(wListGenAI.Body.String(), `models/gemini-2.5-pro"`) || !strings.Contains(wListGenAI.Body.String(), `models/allowed-flash"`) {
		t.Fatalf("expected intern /v1beta/models to hide gemini-2.5-pro and show allowed-flash, got %s", wListGenAI.Body.String())
	}

	// 8. Audit mode records AuditPolicyRules without blocking execution.
	putAccessPolicy(t, f.store, accesspolicy.Policy{
		ID:     "audit-flash-usage",
		Scope:  accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes: []string{accesspolicy.PlaneModel},
		Mode:   accesspolicy.ModeAudit,
		Rules: []accesspolicy.Rule{{
			ID:       "audit-flash-interns",
			Effect:   accesspolicy.EffectDeny,
			Subjects: accesspolicy.SubjectSpec{Groups: []accesspolicy.GroupRef{{Source: source, ID: "interns"}}},
			Targets:  accesspolicy.TargetSpec{Models: []string{"allowed-flash"}},
		}},
	})
	wAudit := f.do(http.MethodPost, "/ap/enterprise/v1beta/models/allowed-flash:generateContent", `{"contents":[{"role":"user","parts":[{"text":"audit me"}]}]}`, "Content-Type", "application/json")
	if wAudit.Code != http.StatusOK {
		t.Fatalf("audit policy must not block request, got %d %s", wAudit.Code, wAudit.Body.String())
	}
	f.h.flushLedger()
	pageAudit, err := ledger.List(context.Background(), "tenant", usageledger.Query{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	foundAudit := false
	for _, rec := range pageAudit.Records {
		if rec.Status == usageledger.StatusOK && len(rec.AuditPolicyRules) == 1 && rec.AuditPolicyRules[0] == "audit-flash-usage/audit-flash-interns" {
			foundAudit = true
			break
		}
	}
	if !foundAudit {
		t.Fatalf("expected StatusOK record with AuditPolicyRules=[audit-flash-usage/audit-flash-interns]")
	}

	// 9. Dry-run endpoints (explain, project, test) write ZERO ledger records.
	countBeforeDryRun, _ := ledger.List(context.Background(), "tenant", usageledger.Query{Limit: 200})

	f.as(apUser("ops-admin", "platform-eng"), allScopes...)
	explainBody, _ := json.Marshal(AccessPolicyExplainRequest{
		Input: accesspolicy.EvalInput{
			Plane:       accesspolicy.PlaneModel,
			AccessPoint: accesspolicy.AccessPoint{ID: "enterprise"},
			Caller:      accesspolicy.Caller{GroupsKnown: true, GroupRefs: []accesspolicy.GroupRef{{Source: source, ID: "interns"}}},
			Model:       accesspolicy.ModelFacts{ID: "claude-opus-4-6"},
		},
	})
	wExplain := f.do(http.MethodPost, "/api/v1/policies/explain", string(explainBody), "Content-Type", "application/json")
	if wExplain.Code != http.StatusOK {
		t.Fatalf("explain failed: %d %s", wExplain.Code, wExplain.Body.String())
	}
	var explainDec accesspolicy.StackDecision
	if json.Unmarshal(wExplain.Body.Bytes(), &explainDec) != nil || explainDec.Allowed || explainDec.RuleID != "deny-interns-all-except-flash" {
		t.Fatalf("unexpected explain response: %+v", explainDec)
	}

	projectBody, _ := json.Marshal(AccessPolicyProjectRequest{
		AccessPointID: "enterprise",
		Group:         accesspolicy.GroupRef{Source: source, ID: "eu-staff"},
		Now:           func() *time.Time { now := time.Now().UTC(); return &now }(),
	})
	wProj := f.do(http.MethodPost, "/api/v1/policies/project", string(projectBody), "Content-Type", "application/json")
	if wProj.Code != http.StatusOK {
		t.Fatalf("project failed: %d %s", wProj.Code, wProj.Body.String())
	}
	var proj accesspolicy.GroupProjection
	if json.Unmarshal(wProj.Body.Bytes(), &proj) != nil {
		t.Fatalf("invalid project JSON: %s", wProj.Body.String())
	}
	residencyAllowed := false
	oaiChatDenied := false
	for _, m := range proj.Allowed {
		if m.Model.Alias == "residency-gpt" && m.Model.SurfaceID == "oai-eu" {
			residencyAllowed = true
		}
	}
	for _, m := range proj.Denied {
		if m.Model.Alias == "oai-chat" {
			oaiChatDenied = true
		}
	}
	if !residencyAllowed || !oaiChatDenied {
		t.Fatalf("unexpected group projection for eu-staff: allowed=%+v denied=%+v", proj.Allowed, proj.Denied)
	}

	testBody, _ := json.Marshal(AccessPolicyTestRequest{
		Input: accesspolicy.EvalInput{
			Plane:       accesspolicy.PlaneModel,
			AccessPoint: accesspolicy.AccessPoint{ID: "enterprise"},
			Caller:      accesspolicy.Caller{GroupsKnown: true, GroupRefs: []accesspolicy.GroupRef{{Source: source, ID: "interns"}}},
			Model:       accesspolicy.ModelFacts{ID: "gpt-4o"},
		},
	})
	wTest := f.do(http.MethodPost, "/api/v1/policies/deny-interns-models/test", string(testBody), "Content-Type", "application/json")
	if wTest.Code != http.StatusOK {
		t.Fatalf("policy test endpoint failed: %d %s", wTest.Code, wTest.Body.String())
	}
	var singleDec accesspolicy.Decision
	if json.Unmarshal(wTest.Body.Bytes(), &singleDec) != nil || singleDec.Allowed || singleDec.RuleID != "deny-interns-all-except-flash" {
		t.Fatalf("unexpected test endpoint response: %+v", singleDec)
	}

	countAfterDryRun, _ := ledger.List(context.Background(), "tenant", usageledger.Query{Limit: 200})
	if len(countAfterDryRun.Records) != len(countBeforeDryRun.Records) {
		t.Fatalf("dry-run endpoints wrote ledger records: before=%d after=%d", len(countBeforeDryRun.Records), len(countAfterDryRun.Records))
	}
	deleteAccessPolicy(t, f.store, "audit-flash-usage")
}
