package api

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/attestation"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/pricecatalog"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

var finopsMaskRe = regexp.MustCompile(`^finops_[0-9a-f]{16}$`)

func finopsAccess(principal, actor string, workforce bool, roles ...models.IAMRole) *models.ResolvedAccess {
	id := models.WIFIdentity{
		PrincipalID: principal,
		Subject:     principal,
		Email:       principal,
		DisplayName: "Display " + principal,
		ActorID:     actor,
		ActorSubject: func() string {
			if actor != "" {
				return "actor-display-" + actor
			}
			return ""
		}(),
		IsWorkforce: workforce,
	}
	return &models.ResolvedAccess{Identity: id, Roles: roles}
}

func finopsRequest(method, target, body string, access *models.ResolvedAccess, headers ...string) *http.Request {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	if access != nil {
		id := access.Identity
		ctx := context.WithValue(r.Context(), keyWIFIdentity, &id)
		ctx = context.WithValue(ctx, keyWIFAccess, access)
		r = r.WithContext(ctx)
	}
	return r
}

func finopsMountRouter(h *UsageHandler) chi.Router {
	r := chi.NewRouter()
	r.Route("/api/v1/usage", func(r chi.Router) {
		r.Get("/records", h.ListRecords)
		r.Get("/records/{id}", h.GetRecord)
		r.Get("/records/{id}/feedback", h.ListFeedback)
		r.Post("/records/{id}/feedback", h.PostFeedback)
		r.Get("/requests/{id}/explanation", h.ExplainRequest)
		r.Get("/summary", h.Summary)
		r.Post("/backfill", h.Backfill)
		h.MountFinOps(r)
	})
	return r
}

func finopsDo(router http.Handler, method, target, body string, access *models.ResolvedAccess, headers ...string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	router.ServeHTTP(w, finopsRequest(method, target, body, access, headers...))
	return w
}

func finopsErrCode(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error JSON (%d): %v body=%q", w.Code, err, w.Body.String())
	}
	return body.Code
}

func TestFinOpsDeriveBillingTierWorkflowLoopAndActorOrigin(t *testing.T) {
	baicSurf := &modelapi.Surface{Protocol: modelapi.ProtocolBusinessAICode, Publisher: "google"}
	ccpaSurf := &modelapi.Surface{Protocol: modelapi.ProtocolCloudCodePA, Publisher: "google"}
	labeledSurf := &modelapi.Surface{
		Protocol:  clientplex.GenAI,
		Publisher: "google",
		ModelLabels: map[string]map[string]string{
			"gemini-2.5-pro": {"billing_tier": "included_pool"},
		},
	}
	googleSurf := &modelapi.Surface{Protocol: clientplex.GenAI, Publisher: "google"}
	vertexMetaSurf := &modelapi.Surface{Protocol: clientplex.GenAI, Publisher: "meta"}
	vertexAnthropicSurf := &modelapi.Surface{Protocol: modelapi.ProtocolVertexAnthropic, Publisher: "anthropic"}
	openaiSurf := &modelapi.Surface{Protocol: clientplex.OpenAIChat, Provider: &modelapi.Provider{ID: modelapi.ProviderOpenAI}}

	tierCases := []struct {
		name     string
		surface  *modelapi.Surface
		provider string
		modelID  string
		want     string
	}{
		{"baic surface", baicSurf, "google", "gemini-2.5-pro", usageledger.BillingTierIncludedPool},
		{"cloudcodepa surface", ccpaSurf, "google", "gemini-2.5-pro", usageledger.BillingTierIncludedPool},
		{"baic provider string", nil, modelapi.ProviderBusinessAICode, "gemini-2.5-pro", usageledger.BillingTierIncludedPool},
		{"cloudcodepa provider string", nil, modelapi.ProviderCloudCodePA, "gemini-2.5-pro", usageledger.BillingTierIncludedPool},
		{"surface label override", labeledSurf, "google", "gemini-2.5-pro", usageledger.BillingTierIncludedPool},
		{"google gemini 1p", googleSurf, "google", "gemini-2.5-pro", usageledger.BillingTier1PPAYG},
		{"google imagen 1p", googleSurf, "google", "imagen-3.0-generate-002", usageledger.BillingTier1PPAYG},
		{"google veo 1p", nil, "vertex", "veo-2.0-generate-001", usageledger.BillingTier1PPAYG},
		{"google embedding 1p", nil, "google", "text-embedding-004", usageledger.BillingTier1PPAYG},
		{"google prefixed model 1p", googleSurf, "google", "models/gemini-2.5-flash", usageledger.BillingTier1PPAYG},
		{"3p anthropic provider", nil, "anthropic", "claude-sonnet-4-5", usageledger.BillingTier3PPAYG},
		{"3p openai provider", openaiSurf, "openai", "gpt-4o", usageledger.BillingTier3PPAYG},
		{"3p bedrock provider", nil, "bedrock", "amazon.nova-pro-v1:0", usageledger.BillingTier3PPAYG},
		{"3p azure provider", nil, "azure-openai", "custom-deploy", usageledger.BillingTier3PPAYG},
		{"vertex non-google publisher", vertexMetaSurf, "google", "llama-3.3-70b", usageledger.BillingTier3PPAYG},
		{"vertex anthropic surface", vertexAnthropicSurf, "google", "claude-sonnet-4-5", usageledger.BillingTier3PPAYG},
		{"vertex claude model", googleSurf, "google", "claude-sonnet-4-5", usageledger.BillingTier3PPAYG},
		{"vertex gpt model", googleSurf, "google", "gpt-4o", usageledger.BillingTier3PPAYG},
		{"mcp unknown", nil, "mcp", "", usageledger.BillingTierUnknown},
		{"custom google unknown", googleSurf, "google", "custom-model", usageledger.BillingTierUnknown},
	}
	for _, tc := range tierCases {
		if got := deriveBillingTier(tc.surface, tc.provider, tc.modelID); got != tc.want {
			t.Errorf("deriveBillingTier(%s) = %q, want %q", tc.name, got, tc.want)
		}
	}

	loopCases := []struct {
		name     string
		apLabels map[string]string
		rec      usageledger.Record
		want     string
	}{
		{"verified ap label wins", map[string]string{"workflow_loop": "inner_loop"}, usageledger.Record{Batch: true, Tags: map[string]string{"by_dag": "dag-1"}}, usageledger.WorkflowLoopInner},
		{"allowlisted workflow_loop tag", nil, usageledger.Record{Tags: map[string]string{"workflow_loop": "outer_loop"}}, usageledger.WorkflowLoopOuter},
		{"by_dag tag outer", nil, usageledger.Record{Tags: map[string]string{"by_dag": "nightly-sweep"}}, usageledger.WorkflowLoopOuter},
		{"batch record outer", nil, usageledger.Record{Batch: true}, usageledger.WorkflowLoopOuter},
		{"interactive ide harness", nil, usageledger.Record{Harness: "claude-code"}, usageledger.WorkflowLoopInner},
		{"interactive client id", nil, usageledger.Record{ClientID: "gemini-cli"}, usageledger.WorkflowLoopInner},
		{"ci harness outer", nil, usageledger.Record{Harness: "github-actions"}, usageledger.WorkflowLoopOuter},
		{"branchyard harness outer", nil, usageledger.Record{Harness: "branchyard"}, usageledger.WorkflowLoopOuter},
		{"unclassified unknown", nil, usageledger.Record{Harness: "custom-tool"}, usageledger.WorkflowLoopUnknown},
	}
	for _, tc := range loopCases {
		if got := deriveWorkflowLoop(tc.apLabels, tc.rec); got != tc.want {
			t.Errorf("deriveWorkflowLoop(%s) = %q, want %q", tc.name, got, tc.want)
		}
	}

	originCases := []struct {
		callerKind, actorID, runID, want string
	}{
		{CallerAgent, "", "", usageledger.ActorOriginAgent},
		{CallerUser, "agent-1", "", usageledger.ActorOriginAgent},
		{CallerClient, "", "run-123", usageledger.ActorOriginAgent},
		{CallerUser, "", "", usageledger.ActorOriginHuman},
		{CallerClient, "", "", usageledger.ActorOriginHuman},
		{"", "", "", usageledger.ActorOriginUnknown},
	}
	for _, tc := range originCases {
		if got := deriveActorOrigin(tc.callerKind, tc.actorID, tc.runID); got != tc.want {
			t.Errorf("deriveActorOrigin(%q,%q,%q) = %q, want %q", tc.callerKind, tc.actorID, tc.runID, got, tc.want)
		}
	}
}

func TestFinOpsManagedUsageCaptureDiscountsAndUnknownCost(t *testing.T) {
	f := quotaHostModelNew(t, false, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, quotaHostModelTerminal)
	}, nil)
	f.handler.Quota = nil
	records := attachLedger(t, f.handler)
	putModelPrice(t, f.resources, usageTestPrice)

	// Store a 25% contract discount in f.resources (fallback path without QuotaHost).
	disc := pricecatalog.ContractDiscount{
		ID:            "ent-25",
		Provider:      "google",
		SurfaceID:     "surface",
		ModelPrefix:   "model-v1",
		EffectiveFrom: time.Now().UTC().Add(-time.Hour),
		DiscountPct:   "25",
	}
	rawDisc, err := json.Marshal(disc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.resources.Put(context.Background(), resources.Record{
		TenantID: "tenant",
		Kind:     pricecatalog.KindContractDiscount,
		ID:       disc.ID,
		Spec:     rawDisc,
	}, 0); err != nil {
		t.Fatal(err)
	}

	req := f.request("generateContent", "", quotaHostModelBody, false)
	// Hostile headers must never forge actor_origin or workflow_loop.
	req.Header.Set("X-Actor-Origin", "human")
	req.Header.Set("X-Workflow-Loop", "outer_loop")
	ctx := withAccessPointCall(req.Context(), &accessPointCall{
		ID:         "ide",
		CallerKind: CallerClient,
		labels:     map[string]string{"workflow_loop": "inner_loop"},
	})
	w := httptest.NewRecorder()
	f.serve(w, req.WithContext(ctx), false)
	if w.Code != http.StatusOK {
		t.Fatalf("unexpected status %d: %s", w.Code, w.Body.String())
	}

	rec := onlyRecord(t, records())
	// Gross = 14 micro-USD; 25% discount => 14 * 3/4 = 10.5 -> single ceil = 11 micro-USD.
	if rec.Cost.Basis != usageledger.BasisEstimated || rec.Cost.Amount != "11" {
		t.Fatalf("expected discounted net cost 11 micro-USD, got %+v", rec.Cost)
	}
	if rec.GrossCostUSD != "0.000014" || rec.NetCostUSD != "0.000011" {
		t.Fatalf("gross/net mismatch: gross=%q net=%q", rec.GrossCostUSD, rec.NetCostUSD)
	}
	if rec.DiscountID != "ent-25" || rec.DiscountPct != "25" {
		t.Fatalf("discount attribution mismatch: id=%q pct=%q", rec.DiscountID, rec.DiscountPct)
	}
	if rec.WorkflowLoop != usageledger.WorkflowLoopInner || rec.ActorOrigin != usageledger.ActorOriginHuman {
		t.Fatalf("FinOps dimensions mismatch: loop=%q origin=%q", rec.WorkflowLoop, rec.ActorOrigin)
	}

	// Ambiguous competing discount at same rank fails closed -> unknown cost, empty gross/net.
	tie := disc
	tie.ID = "ent-30"
	tie.DiscountPct = "30"
	rawTie, err := json.Marshal(tie)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.resources.Put(context.Background(), resources.Record{
		TenantID: "tenant",
		Kind:     pricecatalog.KindContractDiscount,
		ID:       tie.ID,
		Spec:     rawTie,
	}, 0); err != nil {
		t.Fatal(err)
	}
	records2 := attachLedger(t, f.handler)
	w2 := httptest.NewRecorder()
	f.serve(w2, f.request("generateContent", "", quotaHostModelBody, false), false)
	if w2.Code != http.StatusOK {
		t.Fatalf("unexpected status on tie test: %d", w2.Code)
	}
	recTie := onlyRecord(t, records2())
	if recTie.Cost.Basis != usageledger.BasisUnknown || recTie.GrossCostUSD != "" || recTie.NetCostUSD != "" || recTie.DiscountID != "" {
		t.Fatalf("ambiguous discount must fail closed to unknown/empty cost, got %+v", recTie)
	}
}

func TestFinOpsSettledQuotaCostWithContractDiscount(t *testing.T) {
	f := quotaHostModelNew(t, true, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, quotaHostModelTerminal)
	}, nil)
	discountStore := resources.NewMemoryStore()
	f.handler.Quota.SetContractDiscountsStore(discountStore)
	disc := pricecatalog.ContractDiscount{
		ID:            "quota-ent-25",
		Provider:      "google",
		SurfaceID:     "surface",
		ModelPrefix:   "model-v1",
		EffectiveFrom: f.now.Add(-time.Hour),
		DiscountPct:   "25",
	}
	rawDisc, err := json.Marshal(disc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := discountStore.Put(context.Background(), resources.Record{
		TenantID: "tenant",
		Kind:     pricecatalog.KindContractDiscount,
		ID:       disc.ID,
		Spec:     rawDisc,
	}, 0); err != nil {
		t.Fatal(err)
	}
	records := attachLedger(t, f.handler)
	w := httptest.NewRecorder()
	f.serve(w, f.request("generateContent", "finops-settled-disc", quotaHostModelBody, false), false)
	if w.Code != http.StatusOK {
		t.Fatalf("settled discounted request failed: %d %s", w.Code, w.Body.String())
	}
	rec := onlyRecord(t, records())
	// Quota fixture price book: gross = 14 micro-USD; 25% discount => ceil(14 * 3/4) = 11 micro-USD.
	if rec.Cost.Basis != usageledger.BasisSettled || rec.Cost.Amount != "11" {
		t.Fatalf("expected settled discounted cost 11 micro-USD, got %+v", rec.Cost)
	}
	if rec.GrossCostUSD != "0.000014" || rec.NetCostUSD != "0.000011" {
		t.Fatalf("settled gross/net USD mismatch: gross=%q net=%q", rec.GrossCostUSD, rec.NetCostUSD)
	}
	if rec.DiscountID != "quota-ent-25" || rec.DiscountPct != "25" {
		t.Fatalf("settled discount attribution mismatch: id=%q pct=%q", rec.DiscountID, rec.DiscountPct)
	}
}

func TestFinOpsScopeMaskingAndAdversarialEnforcement(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	ledger := usageledger.NewMemoryStore(usageledger.WithClock(func() time.Time { return now.Add(time.Hour) }))
	fbStore := usageledger.NewMemoryFeedbackStore(0)
	attStore := attestation.NewStore(resources.NewMemoryStore())

	recAlice := usageledger.Record{
		ID:                 "ul_alice_1",
		TenantID:           "tenant",
		StartedAt:          now,
		FinishedAt:         now.Add(50 * time.Millisecond),
		LatencyMS:          50,
		LatencyKnown:       true,
		Plane:              usageledger.PlaneLLM,
		Provider:           "google",
		ResourceID:         "public-surface",
		ModelID:            "gemini-2.5-pro",
		PrincipalID:        "alice@acme.com",
		PrincipalDisplay:   "Alice Example",
		ActorID:            "agent-helper",
		ActorDisplay:       "Helper Bot",
		CallerGroups:       []string{sharing.QualifyGroup("source-"+strings.Repeat("a", 64), "eng")},
		CallerKind:         CallerAgent,
		RequestID:          "req-explain-1",
		Status:             usageledger.StatusOK,
		Source:             usageledger.SourceManaged,
		Requests:           1,
		Usage:              &usageledger.Usage{InputTokens: usageledger.Int64(100), OutputTokens: usageledger.Int64(25), TotalTokens: usageledger.Int64(125)},
		Cost:               usageledger.Cost{Basis: usageledger.BasisEstimated, Currency: "USD", Amount: "1000", Scale: 6},
		GrossCostUSD:       "0.001000",
		NetCostUSD:         "0.000800",
		BillingTier:        usageledger.BillingTier1PPAYG,
		WorkflowLoop:       usageledger.WorkflowLoopInner,
		ActorOrigin:        usageledger.ActorOriginAgent,
		ReportedAttributes: map[string]string{"user_id": "alice-secret-attr"},
		Backend:            &usageledger.BackendRef{SurfaceRef: "surf-vertex-secret", NativeModel: "gemini-2.5-pro"},
		Attempts:           []usageledger.Attempt{{SurfaceRef: "surf-vertex-secret", NativeModel: "gemini-2.5-pro", Outcome: "ok", UpstreamStatus: 200}},
	}
	recBob := usageledger.Record{
		ID:               "ul_bob_1",
		TenantID:         "tenant",
		StartedAt:        now.Add(time.Minute),
		FinishedAt:       now.Add(time.Minute + 20*time.Millisecond),
		LatencyMS:        20,
		LatencyKnown:     true,
		Plane:            usageledger.PlaneLLM,
		Provider:         "anthropic",
		ModelID:          "claude-sonnet-4-5",
		PrincipalID:      "bob@acme.com",
		PrincipalDisplay: "Bob Example",
		CallerKind:       CallerUser,
		Status:           usageledger.StatusOK,
		Source:           usageledger.SourceManaged,
		Requests:         1,
		Cost:             usageledger.UnknownCost(),
		BillingTier:      usageledger.BillingTier3PPAYG,
		WorkflowLoop:     usageledger.WorkflowLoopOuter,
		ActorOrigin:      usageledger.ActorOriginHuman,
	}
	for _, r := range []usageledger.Record{recAlice, recBob} {
		if err := ledger.Append(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
	if err := fbStore.Append(context.Background(), usageledger.Feedback{
		ID:        usageledger.NewFeedbackID(),
		TenantID:  "tenant",
		RecordID:  recAlice.ID,
		By:        "alice@acme.com",
		CreatedAt: now.Add(2 * time.Minute),
		Score:     1,
		Label:     "helpful",
		Comment:   "private alice note",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := attStore.Create(context.Background(), attestation.WorkspaceAttestation{
		TenantID:    "tenant",
		RequestID:   recAlice.RequestID,
		PrincipalID: "alice@acme.com",
		ActorID:     "agent-helper",
		Workspace:   attestation.WorkspaceSnapshot{AfterTreeHash: "sha256:" + strings.Repeat("b", 64)},
		Sandbox:     attestation.SandboxPosture{Runtime: attestation.RuntimeContainer, IsolationLevel: attestation.IsolationContainer, NetworkPolicy: attestation.NetworkAllowlist},
		CreatedAt:   now,
	}); err != nil {
		t.Fatal(err)
	}

	h := NewUsageHandler(ledger, func(*http.Request) (string, error) { return "tenant", nil }, false)
	h.Feedback = fbStore
	h.FeedbackComments = true
	h.Attestations = attStore
	h.MaskSalt = "test-finops-salt-v1"
	h.Prices = func(context.Context, string) ([]usageledger.Price, error) { return nil, nil }
	h.Now = func() time.Time { return now }
	router := finopsMountRouter(h)

	admin := finopsAccess("admin@acme.com", "", true, models.RoleAdmin)
	finops := finopsAccess("finops@acme.com", "", true, models.RoleFinOpsViewer)
	both := finopsAccess("finops-admin@acme.com", "", true, models.RoleAdmin, models.RoleFinOpsViewer)
	delegatedFinops := finopsAccess("finops@acme.com", "agent-delegated", true, models.RoleFinOpsViewer)
	aliceUser := finopsAccess("alice@acme.com", "", true, models.RoleViewer)

	// 1. RoleFinOpsViewer sees all tenant records masked deterministically.
	wList := finopsDo(router, "GET", "/api/v1/usage/records", "", finops)
	if wList.Code != http.StatusOK {
		t.Fatalf("FinOps ListRecords = %d %s", wList.Code, wList.Body.String())
	}
	rawList := wList.Body.String()
	for _, secret := range []string{"alice@acme.com", "bob@acme.com", "Alice Example", "Bob Example", "Helper Bot", "alice-secret-attr", "surf-vertex-secret"} {
		if strings.Contains(rawList, secret) {
			t.Fatalf("FinOps ListRecords leaked %q in %s", secret, rawList)
		}
	}
	var listPage usageledger.Page
	if err := json.Unmarshal(wList.Body.Bytes(), &listPage); err != nil {
		t.Fatal(err)
	}
	if len(listPage.Records) != 2 {
		t.Fatalf("expected 2 tenant records for FinOpsViewer, got %d", len(listPage.Records))
	}
	var maskedAliceID string
	for _, r := range listPage.Records {
		if !finopsMaskRe.MatchString(r.PrincipalID) {
			t.Fatalf("expected finops_<16-hex> principal_id, got %q", r.PrincipalID)
		}
		if r.ID == recAlice.ID {
			maskedAliceID = r.PrincipalID
			if !finopsMaskRe.MatchString(r.ActorID) {
				t.Fatalf("expected masked actor_id, got %q", r.ActorID)
			}
			if r.Backend == nil || r.Backend.SurfaceRef != "backend-1" {
				t.Fatalf("expected redacted routing backend-1, got %+v", r.Backend)
			}
		}
	}

	// 2. GetRecord masks principal, routing, and embedded feedback.
	wGet := finopsDo(router, "GET", "/api/v1/usage/records/"+recAlice.ID, "", finops)
	if wGet.Code != http.StatusOK {
		t.Fatalf("FinOps GetRecord = %d %s", wGet.Code, wGet.Body.String())
	}
	var detail UsageRecordDetail
	if err := json.Unmarshal(wGet.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.PrincipalID != maskedAliceID || detail.PrincipalDisplay != "" || detail.ReportedAttributes != nil {
		t.Fatalf("GetRecord masking mismatch: %+v", detail)
	}
	if detail.Feedback == nil || detail.Feedback.By != maskedAliceID || detail.Feedback.Comment != "" {
		t.Fatalf("GetRecord feedback masking mismatch: %+v", detail.Feedback)
	}

	// 3. ListFeedback masks By and clears Comment for FinOpsViewer.
	wFbList := finopsDo(router, "GET", "/api/v1/usage/records/"+recAlice.ID+"/feedback", "", finops)
	if wFbList.Code != http.StatusOK || strings.Contains(wFbList.Body.String(), "alice@acme.com") || strings.Contains(wFbList.Body.String(), "private alice note") {
		t.Fatalf("ListFeedback leaked raw principal or comment: %d %s", wFbList.Code, wFbList.Body.String())
	}

	// 4. Summary masks principal_id/actor_id group keys, clears Labels, and re-sorts by masked key.
	wSum := finopsDo(router, "GET", "/api/v1/usage/summary?group_by=principal_id", "", finops)
	if wSum.Code != http.StatusOK {
		t.Fatalf("FinOps Summary = %d %s", wSum.Code, wSum.Body.String())
	}
	var sum usageledger.Summary
	if err := json.Unmarshal(wSum.Body.Bytes(), &sum); err != nil {
		t.Fatal(err)
	}
	if len(sum.Groups) != 2 {
		t.Fatalf("expected 2 summary groups, got %d", len(sum.Groups))
	}
	for _, g := range sum.Groups {
		if !finopsMaskRe.MatchString(g.Key["principal_id"]) || len(g.Labels) != 0 {
			t.Fatalf("Summary group not properly masked: %+v", g)
		}
	}
	if sum.Groups[0].Key["principal_id"] > sum.Groups[1].Key["principal_id"] {
		t.Fatalf("Summary groups not re-sorted by masked key: %q > %q", sum.Groups[0].Key["principal_id"], sum.Groups[1].Key["principal_id"])
	}

	// 5. ExplainRequest redacts routing and masks attestation identities.
	wExp := finopsDo(router, "GET", "/api/v1/usage/requests/"+recAlice.RequestID+"/explanation", "", finops)
	if wExp.Code != http.StatusOK {
		t.Fatalf("FinOps ExplainRequest = %d %s", wExp.Code, wExp.Body.String())
	}
	if strings.Contains(wExp.Body.String(), "alice@acme.com") || strings.Contains(wExp.Body.String(), "agent-helper") || strings.Contains(wExp.Body.String(), "surf-vertex-secret") {
		t.Fatalf("ExplainRequest leaked raw identity or backend: %s", wExp.Body.String())
	}
	var exp usageledger.Explanation
	if err := json.Unmarshal(wExp.Body.Bytes(), &exp); err != nil {
		t.Fatal(err)
	}
	if len(exp.Attestations) != 1 || exp.Attestations[0].PrincipalID != maskedAliceID {
		t.Fatalf("ExplainRequest attestation masking mismatch: %+v", exp.Attestations)
	}

	// 6. Anti-oracle: FinOpsViewer cannot filter by principal_id or actor_id (including empty params).
	for _, path := range []string{
		"/api/v1/usage/records?principal_id=alice@acme.com",
		"/api/v1/usage/records?actor_id=agent-helper",
		"/api/v1/usage/records?principal_id=",
		"/api/v1/usage/summary?principal_id=alice@acme.com",
		"/api/v1/usage/summary?actor_id=agent-helper",
		"/api/v1/usage/export?principal_id=alice@acme.com",
		"/api/v1/usage/export?actor_id=agent-helper",
	} {
		w := finopsDo(router, "GET", path, "", finops)
		if w.Code != http.StatusForbidden || finopsErrCode(t, w) != "FINOPS_FORBIDDEN" {
			t.Errorf("GET %s for FinOpsViewer = %d (%s), want 403 FINOPS_FORBIDDEN", path, w.Code, w.Body.String())
		}
	}

	// 7. PostFeedback and Backfill refuse FinOpsViewer-only with 403 FINOPS_FORBIDDEN (NEVER bare FORBIDDEN).
	wPostFb := finopsDo(router, "POST", "/api/v1/usage/records/"+recAlice.ID+"/feedback", `{"score":1}`, finops)
	if wPostFb.Code != http.StatusForbidden || finopsErrCode(t, wPostFb) != "FINOPS_FORBIDDEN" {
		t.Fatalf("FinOps PostFeedback = %d %s, want 403 FINOPS_FORBIDDEN", wPostFb.Code, wPostFb.Body.String())
	}
	wBackfill := finopsDo(router, "POST", "/api/v1/usage/backfill", `{"dry_run":true}`, finops)
	if wBackfill.Code != http.StatusForbidden || finopsErrCode(t, wBackfill) != "FINOPS_FORBIDDEN" {
		t.Fatalf("FinOps Backfill = %d %s, want 403 FINOPS_FORBIDDEN", wBackfill.Code, wBackfill.Body.String())
	}

	// 8. Admin and Admin+FinOpsViewer see unmasked records; delegated FinOpsViewer sees only own (0).
	for _, caller := range []*models.ResolvedAccess{admin, both} {
		w := finopsDo(router, "GET", "/api/v1/usage/records?principal_id=alice@acme.com", "", caller)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "alice@acme.com") {
			t.Fatalf("admin caller should see unmasked record: %d %s", w.Code, w.Body.String())
		}
	}
	wDel := finopsDo(router, "GET", "/api/v1/usage/records", "", delegatedFinops)
	if wDel.Code != http.StatusOK {
		t.Fatalf("delegated FinOpsViewer ListRecords = %d %s", wDel.Code, wDel.Body.String())
	}
	var delPage usageledger.Page
	if err := json.Unmarshal(wDel.Body.Bytes(), &delPage); err != nil {
		t.Fatal(err)
	}
	if len(delPage.Records) != 0 {
		t.Fatalf("delegated FinOpsViewer escalated to tenant-wide visibility: %+v", delPage.Records)
	}
	// Regular viewer sees only own records (Alice sees 1).
	wAlice := finopsDo(router, "GET", "/api/v1/usage/records", "", aliceUser)
	var alicePage usageledger.Page
	if err := json.Unmarshal(wAlice.Body.Bytes(), &alicePage); err != nil {
		t.Fatal(err)
	}
	if len(alicePage.Records) != 1 || alicePage.Records[0].ID != recAlice.ID {
		t.Fatalf("regular viewer visibility mismatch: %+v", alicePage.Records)
	}

	// 9. Dimension filtering (billing_tier, workflow_loop, actor_origin) and invalid enum rejection.
	wDim := finopsDo(router, "GET", "/api/v1/usage/records?billing_tier=3p_payg&workflow_loop=outer_loop&actor_origin=human", "", finops)
	if wDim.Code != http.StatusOK {
		t.Fatalf("dimension filter status %d: %s", wDim.Code, wDim.Body.String())
	}
	var dimPage usageledger.Page
	if err := json.Unmarshal(wDim.Body.Bytes(), &dimPage); err != nil {
		t.Fatal(err)
	}
	if len(dimPage.Records) != 1 || dimPage.Records[0].ID != recBob.ID {
		t.Fatalf("dimension filter mismatch: %+v", dimPage.Records)
	}
	for _, bad := range []string{
		"/api/v1/usage/records?billing_tier=free",
		"/api/v1/usage/records?workflow_loop=mid",
		"/api/v1/usage/records?actor_origin=cyborg",
	} {
		w := finopsDo(router, "GET", bad, "", admin)
		if w.Code != http.StatusBadRequest {
			t.Errorf("GET %s expected 400, got %d %s", bad, w.Code, w.Body.String())
		}
	}
}

type finopsTruncatingLedgerStore struct {
	pages int
	now   time.Time
}

func (s *finopsTruncatingLedgerStore) Append(context.Context, usageledger.Record) error {
	return errors.New("read-only")
}
func (s *finopsTruncatingLedgerStore) Get(context.Context, string, string) (usageledger.Record, error) {
	return usageledger.Record{}, usageledger.ErrNotFound
}
func (s *finopsTruncatingLedgerStore) List(_ context.Context, tenant string, q usageledger.Query) (usageledger.Page, error) {
	idx := 0
	if q.Cursor != "" {
		if _, err := fmt.Sscanf(q.Cursor, "p-%d", &idx); err != nil {
			idx = 0
		}
	}
	rec := usageledger.Record{
		ID:           fmt.Sprintf("ul_trunc_%d", idx),
		TenantID:     tenant,
		StartedAt:    s.now.Add(-time.Duration(idx) * time.Second),
		FinishedAt:   s.now.Add(-time.Duration(idx) * time.Second),
		Plane:        usageledger.PlaneLLM,
		Status:       usageledger.StatusOK,
		Source:       usageledger.SourceManaged,
		Requests:     1,
		Cost:         usageledger.UnknownCost(),
		BillingTier:  usageledger.BillingTier1PPAYG,
		WorkflowLoop: usageledger.WorkflowLoopInner,
		ActorOrigin:  usageledger.ActorOriginHuman,
	}
	next := ""
	if idx+1 < s.pages {
		next = fmt.Sprintf("p-%d", idx+1)
	}
	return usageledger.Page{Records: []usageledger.Record{rec}, NextCursor: next}, nil
}

func TestFinOpsExportCSVJSONLNeutralizationTruncationAndSeats(t *testing.T) {
	// Verify neutralizeCSVCell directly across all dangerous prefixes including control chars \t and \r.
	for _, tc := range []struct{ in, want string }{
		{"=1+1", "'=1+1"},
		{"+cmd", "'+cmd"},
		{"-2+3", "'-2+3"},
		{"@SUM(A1)", "'@SUM(A1)"},
		{"\t=2+2", "'\t=2+2"},
		{"\r=3+3", "'\r=3+3"},
		{"  =1+1", "'  =1+1"},
		{"safe-value", "safe-value"},
		{"", ""},
	} {
		if got := neutralizeCSVCell(tc.in); got != tc.want {
			t.Errorf("neutralizeCSVCell(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	ledger := usageledger.NewMemoryStore(usageledger.WithClock(func() time.Time { return now.Add(time.Hour) }))
	resStore := resources.NewMemoryStore()

	// Seed records with printable spreadsheet formula injection payloads.
	formulaTests := []struct {
		id      string
		tool    string
		display string
		pr      string
	}{
		{"ul_f1", "=CMD|' /C calc'!A0", "+Alice", "-1+1"},
		{"ul_f2", "@SUM(A1:A2)", " =2+2", "+org/repo#9"},
	}
	for i, ft := range formulaTests {
		rec := usageledger.Record{
			ID:               ft.id,
			TenantID:         "tenant",
			StartedAt:        now.Add(time.Duration(i) * time.Minute),
			FinishedAt:       now.Add(time.Duration(i)*time.Minute + time.Second),
			Plane:            usageledger.PlaneMCP,
			Provider:         "mcp",
			ToolName:         ft.tool,
			PrincipalID:      "alice@acme.com",
			PrincipalDisplay: ft.display,
			CallerGroups:     []string{"eng"},
			Status:           usageledger.StatusOK,
			Source:           usageledger.SourceManaged,
			Requests:         1,
			Cost:             usageledger.UnknownCost(),
			BillingTier:      usageledger.BillingTierUnknown,
			WorkflowLoop:     usageledger.WorkflowLoopInner,
			ActorOrigin:      usageledger.ActorOriginHuman,
			Productivity:     &usageledger.ProductivityMetrics{PRCorrelationID: ft.pr, PRState: usageledger.PRStateOpen},
		}
		if err := ledger.Append(context.Background(), rec); err != nil {
			t.Fatal(err)
		}
	}

	h := NewUsageHandler(ledger, func(*http.Request) (string, error) { return "tenant", nil }, false)
	h.Store = resStore
	h.MaskSalt = "export-salt-v1"
	router := finopsMountRouter(h)

	admin := finopsAccess("admin@acme.com", "", true, models.RoleAdmin)
	finops := finopsAccess("finops@acme.com", "", true, models.RoleFinOpsViewer)
	viewer := finopsAccess("alice@acme.com", "", true, models.RoleViewer)
	deployer := finopsAccess("dep@acme.com", "", true, models.RoleDeployer)
	delegatedAdmin := finopsAccess("admin@acme.com", "agent-1", true, models.RoleAdmin)

	// 1. Only undelegated admin and finops_viewer may export.
	for _, denied := range []*models.ResolvedAccess{viewer, deployer, delegatedAdmin} {
		w := finopsDo(router, "GET", "/api/v1/usage/export", "", denied)
		if w.Code != http.StatusForbidden || finopsErrCode(t, w) != "FINOPS_FORBIDDEN" {
			t.Fatalf("expected 403 FINOPS_FORBIDDEN for %+v, got %d %s", denied.Roles, w.Code, w.Body.String())
		}
	}

	// 2. CSV formula neutralization and roster_unconfigured header when no seats exist.
	wCSV := finopsDo(router, "GET", "/api/v1/usage/export?include_zero_usage_seats=true", "", admin)
	if wCSV.Code != http.StatusOK {
		t.Fatalf("Export CSV = %d %s", wCSV.Code, wCSV.Body.String())
	}
	if wCSV.Header().Get(exportHeaderStatus) != "complete" {
		t.Fatalf("expected complete export status, got %q", wCSV.Header().Get(exportHeaderStatus))
	}
	if wCSV.Header().Get(exportHeaderZeroSeats) != exportZeroSeatsMissing {
		t.Fatalf("expected roster_unconfigured header, got %q", wCSV.Header().Get(exportHeaderZeroSeats))
	}
	rows, err := csv.NewReader(strings.NewReader(wCSV.Body.String())).ReadAll()
	if err != nil {
		t.Fatalf("parse CSV: %v", err)
	}
	if len(rows) != 3 { // header + 2 records
		t.Fatalf("expected 3 CSV rows, got %d", len(rows))
	}
	colIdx := map[string]int{}
	for i, col := range rows[0] {
		colIdx[col] = i
	}
	// Newest first: ul_f2 at rows[1], ul_f1 at rows[2].
	if got := rows[2][colIdx["tool_name"]]; got != "'=CMD|' /C calc'!A0" {
		t.Fatalf("= formula not neutralized: %q", got)
	}
	if got := rows[2][colIdx["principal_display"]]; got != "'+Alice" {
		t.Fatalf("+ formula not neutralized: %q", got)
	}
	if got := rows[2][colIdx["pr_correlation_id"]]; got != "'-1+1" {
		t.Fatalf("- formula not neutralized: %q", got)
	}
	if got := rows[1][colIdx["tool_name"]]; got != "'@SUM(A1:A2)" {
		t.Fatalf("@ formula not neutralized: %q", got)
	}
	if got := rows[1][colIdx["principal_display"]]; got != "' =2+2" {
		t.Fatalf("leading-space formula not neutralized: %q", got)
	}
	if got := rows[1][colIdx["pr_correlation_id"]]; got != "'+org/repo#9" {
		t.Fatalf("+ PR id not neutralized: %q", got)
	}
	// Unknown token counters stay empty in CSV (never "0").
	if got := rows[1][colIdx["input_tokens"]]; got != "" {
		t.Fatalf("unknown input_tokens must be empty in CSV, got %q", got)
	}

	// 3. Add licensed seats (alice active with usage, bob active zero-usage, carol inactive).
	for _, seat := range []usageledger.LicensedSeat{
		{PrincipalID: "alice@acme.com", DisplayName: "Alice", Groups: []string{"eng"}, LicenseTier: "enterprise", Active: true},
		{PrincipalID: "bob@acme.com", DisplayName: "Bob Zero", Groups: []string{"eng"}, LicenseTier: "enterprise", Active: true},
		{PrincipalID: "carol@acme.com", DisplayName: "Carol Inactive", Groups: []string{"eng"}, LicenseTier: "starter", Active: false},
	} {
		raw, err := json.Marshal(seat)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := resStore.Put(context.Background(), resources.Record{
			TenantID: "tenant",
			Kind:     usageledger.KindLicensedSeat,
			ID:       usageledger.SeatResourceID(seat.PrincipalID),
			Spec:     raw,
		}, 0); err != nil {
			t.Fatal(err)
		}
	}

	// 4. JSONL export for FinOpsViewer with include_zero_usage_seats=true joins Bob masked, omits Carol, no roster_unconfigured.
	wJSONL := finopsDo(router, "GET", "/api/v1/usage/export?format=jsonl&include_zero_usage_seats=true&group=eng", "", finops)
	if wJSONL.Code != http.StatusOK {
		t.Fatalf("FinOps Export JSONL = %d %s", wJSONL.Code, wJSONL.Body.String())
	}
	if wJSONL.Header().Get(exportHeaderZeroSeats) != "" {
		t.Fatalf("unexpected zero-seats header when roster configured: %q", wJSONL.Header().Get(exportHeaderZeroSeats))
	}
	bodyStr := wJSONL.Body.String()
	for _, leak := range []string{"alice@acme.com", "bob@acme.com", "Bob Zero", "carol@acme.com", usageledger.SeatResourceID("bob@acme.com")} {
		if strings.Contains(bodyStr, leak) {
			t.Fatalf("FinOps JSONL export leaked %q: %s", leak, bodyStr)
		}
	}
	lines := strings.Split(strings.TrimSpace(bodyStr), "\n")
	if len(lines) != 3 { // 2 records + 1 active zero-usage seat (bob)
		t.Fatalf("expected 3 JSONL lines, got %d: %s", len(lines), bodyStr)
	}
	var seatRow exportRecordRow
	if err := json.Unmarshal([]byte(lines[2]), &seatRow); err != nil {
		t.Fatal(err)
	}
	if !seatRow.ZeroUsageSeat || seatRow.Requests != 0 || seatRow.LicenseTier != "enterprise" || !finopsMaskRe.MatchString(seatRow.PrincipalID) {
		t.Fatalf("zero-usage seat row mismatch: %+v", seatRow)
	}

	// 5. Grouped export by billing_tier with include_zero_usage_seats=true excludes active Alice and includes Bob only.
	wGrp := finopsDo(router, "GET", "/api/v1/usage/export?format=jsonl&group_by=billing_tier&include_zero_usage_seats=true", "", admin)
	if wGrp.Code != http.StatusOK {
		t.Fatalf("Grouped Export = %d %s", wGrp.Code, wGrp.Body.String())
	}
	grpLines := strings.Split(strings.TrimSpace(wGrp.Body.String()), "\n")
	if len(grpLines) != 2 { // 1 billing_tier group + 1 zero-usage seat (bob)
		t.Fatalf("expected 2 grouped JSONL lines (1 group + bob zero-usage), got %d: %s", len(grpLines), wGrp.Body.String())
	}
	var zeroGrp exportGroupRow
	if err := json.Unmarshal([]byte(grpLines[1]), &zeroGrp); err != nil {
		t.Fatal(err)
	}
	if !zeroGrp.ZeroUsageSeat || zeroGrp.Key["principal_id"] != "bob@acme.com" {
		t.Fatalf("grouped zero-usage seat mismatch: %+v", zeroGrp)
	}

	// 6. Truncated export sets X-Aiplex-Export-Status: truncated without mutating globals.
	hTrunc := NewUsageHandler(&finopsTruncatingLedgerStore{pages: usageledger.MaxSummaryPages + 2, now: now}, func(*http.Request) (string, error) { return "tenant", nil }, false)
	wTrunc := finopsDo(finopsMountRouter(hTrunc), "GET", "/api/v1/usage/export?format=jsonl", "", admin)
	if wTrunc.Code != http.StatusOK || wTrunc.Header().Get(exportHeaderStatus) != "truncated" {
		t.Fatalf("expected truncated status header, got %d %q", wTrunc.Code, wTrunc.Header().Get(exportHeaderStatus))
	}
}

func TestFinOpsContractDiscountsCRUDAndQuotaInvalidation(t *testing.T) {
	qf := quotaHostTestNew(t)
	resStore := resources.NewMemoryStore()
	qf.host.SetContractDiscountsStore(resStore)

	h := NewUsageHandler(usageledger.NewMemoryStore(), func(*http.Request) (string, error) { return "tenant", nil }, false)
	h.Store = resStore
	h.Quota = qf.host
	router := finopsMountRouter(h)

	admin := finopsAccess("admin@acme.com", "", true, models.RoleAdmin)
	finops := finopsAccess("finops@acme.com", "", true, models.RoleFinOpsViewer)
	viewer := finopsAccess("alice@acme.com", "", true, models.RoleViewer)

	eff := qf.now.Add(-time.Hour).UTC().Format(time.RFC3339)
	bodyV1 := fmt.Sprintf(`{"id":"ent-20","display_name":"Enterprise 20%%","provider":"google","effective_from":%q,"discount_pct":"20"}`, eff)

	// FinOpsViewer cannot write discounts (403 FINOPS_FORBIDDEN).
	if w := finopsDo(router, "PUT", "/api/v1/usage/discounts/ent-20", bodyV1, finops); w.Code != http.StatusForbidden || finopsErrCode(t, w) != "FINOPS_FORBIDDEN" {
		t.Fatalf("FinOps PutDiscount = %d %s", w.Code, w.Body.String())
	}
	// Regular viewer cannot even read discounts.
	if w := finopsDo(router, "GET", "/api/v1/usage/discounts", "", viewer); w.Code != http.StatusForbidden || finopsErrCode(t, w) != "FINOPS_FORBIDDEN" {
		t.Fatalf("Viewer ListDiscounts = %d %s", w.Code, w.Body.String())
	}

	// Prime QuotaHost cache with empty discounts first.
	if d, err := qf.host.ResolveContractDiscount(context.Background(), "tenant", "google", "surf", "gemini-2.5-pro", qf.now); err != nil || d != nil {
		t.Fatalf("expected nil initial discount, got %+v err=%v", d, err)
	}

	// Create via PUT.
	wCreate := finopsDo(router, "PUT", "/api/v1/usage/discounts/ent-20", bodyV1, admin)
	if wCreate.Code != http.StatusOK || wCreate.Header().Get("ETag") != `"1"` {
		t.Fatalf("PutDiscount create = %d ETag=%q body=%s", wCreate.Code, wCreate.Header().Get("ETag"), wCreate.Body.String())
	}
	// QuotaHost cache must have been invalidated immediately.
	if d, err := qf.host.ResolveContractDiscount(context.Background(), "tenant", "google", "surf", "gemini-2.5-pro", qf.now); err != nil || d == nil || d.DiscountPct != "20" {
		t.Fatalf("QuotaHost cache was not invalidated on PutDiscount: %+v err=%v", d, err)
	}

	// FinOpsViewer can read List and Get.
	if w := finopsDo(router, "GET", "/api/v1/usage/discounts", "", finops); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "ent-20") {
		t.Fatalf("FinOps ListDiscounts = %d %s", w.Code, w.Body.String())
	}
	if w := finopsDo(router, "GET", "/api/v1/usage/discounts/ent-20", "", finops); w.Code != http.StatusOK || w.Header().Get("ETag") != `"1"` {
		t.Fatalf("FinOps GetDiscount = %d ETag=%q %s", w.Code, w.Header().Get("ETag"), w.Body.String())
	}

	// CAS conflict on stale revision; update succeeds with If-Match: "1".
	bodyV2 := fmt.Sprintf(`{"id":"ent-20","display_name":"Enterprise 25%%","provider":"google","effective_from":%q,"discount_pct":"25"}`, eff)
	if w := finopsDo(router, "PUT", "/api/v1/usage/discounts/ent-20", bodyV2, admin); w.Code != http.StatusConflict {
		t.Fatalf("expected 409 on missing If-Match update, got %d %s", w.Code, w.Body.String())
	}
	wUpd := finopsDo(router, "PUT", "/api/v1/usage/discounts/ent-20", bodyV2, admin, "If-Match", `"1"`)
	if wUpd.Code != http.StatusOK || wUpd.Header().Get("ETag") != `"2"` {
		t.Fatalf("PutDiscount update = %d ETag=%q %s", wUpd.Code, wUpd.Header().Get("ETag"), wUpd.Body.String())
	}
	if d, err := qf.host.ResolveContractDiscount(context.Background(), "tenant", "google", "surf", "gemini-2.5-pro", qf.now); err != nil || d == nil || d.DiscountPct != "25" {
		t.Fatalf("QuotaHost cache not invalidated on update: %+v err=%v", d, err)
	}

	// Invalid spec rejected 400.
	if w := finopsDo(router, "PUT", "/api/v1/usage/discounts/bad", `{"id":"bad","discount_pct":"150"}`, admin); w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid discount, got %d %s", w.Code, w.Body.String())
	}

	// Delete requires If-Match (428), rejects stale (409), succeeds with "2" (204), and invalidates cache.
	if w := finopsDo(router, "DELETE", "/api/v1/usage/discounts/ent-20", "", finops, "If-Match", `"2"`); w.Code != http.StatusForbidden || finopsErrCode(t, w) != "FINOPS_FORBIDDEN" {
		t.Fatalf("FinOps DeleteDiscount = %d %s", w.Code, w.Body.String())
	}
	if w := finopsDo(router, "DELETE", "/api/v1/usage/discounts/ent-20", "", admin); w.Code != http.StatusPreconditionRequired {
		t.Fatalf("DeleteDiscount without If-Match = %d %s", w.Code, w.Body.String())
	}
	if w := finopsDo(router, "DELETE", "/api/v1/usage/discounts/ent-20", "", admin, "If-Match", `"1"`); w.Code != http.StatusConflict {
		t.Fatalf("DeleteDiscount stale If-Match = %d %s", w.Code, w.Body.String())
	}
	if w := finopsDo(router, "DELETE", "/api/v1/usage/discounts/ent-20", "", admin, "If-Match", `"2"`); w.Code != http.StatusNoContent {
		t.Fatalf("DeleteDiscount valid If-Match = %d %s", w.Code, w.Body.String())
	}
	if d, err := qf.host.ResolveContractDiscount(context.Background(), "tenant", "google", "surf", "gemini-2.5-pro", qf.now); err != nil || d != nil {
		t.Fatalf("QuotaHost cache not invalidated on delete: %+v err=%v", d, err)
	}
}

type finopsFailingAppendLedger struct {
	usageledger.Store
}

func (s finopsFailingAppendLedger) Append(context.Context, usageledger.Record) error {
	return errors.New("simulated ledger write outage")
}

func TestFinOpsPostProductivityAndWriteLoss(t *testing.T) {
	now := time.Date(2026, 12, 11, 14, 0, 0, 0, time.UTC)
	ledger := usageledger.NewMemoryStore(usageledger.WithClock(func() time.Time { return now.Add(time.Hour) }))
	writeLoss := usageledger.NewWriteLossTracker()
	recorder := usageledger.NewRecorder(ledger, usageledger.WithWriteLossTracker(writeLoss))

	h := NewUsageHandler(ledger, func(*http.Request) (string, error) { return "tenant", nil }, false)
	h.Recorder = recorder
	h.WriteLoss = writeLoss
	h.Now = func() time.Time { return now }
	router := finopsMountRouter(h)

	alice := finopsAccess("alice@acme.com", "", true, models.RoleViewer)
	finops := finopsAccess("finops@acme.com", "", true, models.RoleFinOpsViewer)

	// 1. FinOpsViewer cannot write productivity telemetry.
	if w := finopsDo(router, "POST", "/api/v1/usage/productivity", `{"tool_calls_accepted":1}`, finops); w.Code != http.StatusForbidden || finopsErrCode(t, w) != "FINOPS_FORBIDDEN" {
		t.Fatalf("FinOps PostProductivity = %d %s", w.Code, w.Body.String())
	}

	// 2. Unknown fields (prompt/code/tenant_id/principal_id) are strictly rejected.
	for _, bad := range []string{
		`{"tenant_id":"evil","tool_calls_accepted":1}`,
		`{"principal_id":"bob@acme.com","tool_calls_accepted":1}`,
		`{"prompt":"secret prompt","tool_calls_accepted":1}`,
		`{"productivity":{}}`,
		`{"tool_calls_accepted":-1}`,
		`{"pr_state":"draft","pr_correlation_id":"org/repo#1"}`,
		`{"productivity":{"tool_calls_accepted":1},"tool_calls_modified":1}`,
	} {
		if w := finopsDo(router, "POST", "/api/v1/usage/productivity", bad, alice); w.Code != http.StatusBadRequest {
			t.Errorf("PostProductivity(%s) = %d %s, want 400", bad, w.Code, w.Body.String())
		}
	}

	// 3. Valid productivity report via Recorder writes SourceReported attributed strictly to Alice & tenant.
	payload := `{"harness":"claude-code","provider":"anthropic","model_id":"claude-sonnet-4-5","productivity":{"tool_calls_accepted":4,"tool_calls_modified":1,"tool_calls_rejected":1,"pr_correlation_id":"acme/app#99","pr_state":"merged"}}`
	w := finopsDo(router, "POST", "/api/v1/usage/productivity", payload, alice)
	if w.Code != http.StatusCreated {
		t.Fatalf("PostProductivity = %d %s", w.Code, w.Body.String())
	}
	recorder.Flush()

	var created usageledger.Record
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.TenantID != "tenant" || created.PrincipalID != "alice@acme.com" || created.Source != usageledger.SourceReported || created.Requests != 0 || created.Cost.Basis != usageledger.BasisUnknown {
		t.Fatalf("unexpected created productivity record: %+v", created)
	}
	if created.WorkflowLoop != usageledger.WorkflowLoopInner || created.ActorOrigin != usageledger.ActorOriginHuman || created.BillingTier != usageledger.BillingTier3PPAYG {
		t.Fatalf("unexpected derived FinOps dimensions: %+v", created)
	}

	// Verify it aggregates cleanly in Summary.
	wSum := finopsDo(router, "GET", "/api/v1/usage/summary", "", alice)
	if wSum.Code != http.StatusOK {
		t.Fatalf("Summary after productivity = %d %s", wSum.Code, wSum.Body.String())
	}
	var sum usageledger.Summary
	if err := json.Unmarshal(wSum.Body.Bytes(), &sum); err != nil {
		t.Fatal(err)
	}
	if len(sum.Groups) != 1 || sum.Groups[0].Productivity == nil || sum.Groups[0].Productivity.ToolCallsAccepted != 4 || sum.Groups[0].Productivity.PRCorrelatedEvents != 1 {
		t.Fatalf("Summary productivity mismatch: %+v", sum.Groups)
	}

	// 4. Direct Ledger.Append fallback records WriteLoss on failure.
	failLoss := usageledger.NewWriteLossTracker()
	hFail := NewUsageHandler(finopsFailingAppendLedger{Store: ledger}, func(*http.Request) (string, error) { return "tenant", nil }, false)
	hFail.WriteLoss = failLoss
	hFail.Now = func() time.Time { return now }
	wFail := finopsDo(finopsMountRouter(hFail), "POST", "/api/v1/usage/productivity", `{"tool_calls_accepted":2}`, alice)
	if wFail.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on Append failure, got %d %s", wFail.Code, wFail.Body.String())
	}
	if failLoss.Count("tenant") != 1 {
		t.Fatalf("expected WriteLoss count 1, got %d", failLoss.Count("tenant"))
	}
}

type finopsNonBatchStore struct {
	inner *resources.MemoryStore
}

func (s finopsNonBatchStore) Get(ctx context.Context, t, k, id string) (resources.Record, error) {
	return s.inner.Get(ctx, t, k, id)
}
func (s finopsNonBatchStore) List(ctx context.Context, t, k string) ([]resources.Record, error) {
	return s.inner.List(ctx, t, k)
}
func (s finopsNonBatchStore) Put(ctx context.Context, r resources.Record, exp uint64) (resources.Record, error) {
	return s.inner.Put(ctx, r, exp)
}
func (s finopsNonBatchStore) Delete(ctx context.Context, t, k, id string, exp uint64) error {
	return s.inner.Delete(ctx, t, k, id, exp)
}

func TestFinOpsLicensedSeatsCRUDAndBulkSync(t *testing.T) {
	now := time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)
	memStore := resources.NewMemoryStore()
	h := NewUsageHandler(usageledger.NewMemoryStore(), func(*http.Request) (string, error) { return "tenant", nil }, false)
	h.Store = memStore
	h.Now = func() time.Time { return now }
	router := finopsMountRouter(h)

	admin := finopsAccess("admin@acme.com", "", true, models.RoleAdmin)
	finops := finopsAccess("finops@acme.com", "", true, models.RoleFinOpsViewer)

	aliceSeatID := usageledger.SeatResourceID("alice@acme.com")

	// 1. FinOpsViewer is denied on ALL licensed-seat endpoints (prevents unsalted seat_<sha256> oracle).
	for _, tc := range []struct{ method, path, body string }{
		{"GET", "/api/v1/usage/licensed-seats", ""},
		{"GET", "/api/v1/usage/licensed-seats/" + aliceSeatID, ""},
		{"PUT", "/api/v1/usage/licensed-seats", `{"seats":[{"principal_id":"alice@acme.com","active":true}]}`},
		{"PUT", "/api/v1/usage/licensed-seats/" + aliceSeatID, `{"principal_id":"alice@acme.com","active":true}`},
		{"DELETE", "/api/v1/usage/licensed-seats/" + aliceSeatID, ""},
	} {
		w := finopsDo(router, tc.method, tc.path, tc.body, finops, "If-Match", `"1"`)
		if w.Code != http.StatusForbidden || finopsErrCode(t, w) != "FINOPS_FORBIDDEN" {
			t.Errorf("FinOps %s %s = %d %s, want 403 FINOPS_FORBIDDEN", tc.method, tc.path, w.Code, w.Body.String())
		}
	}

	// 2. Bulk sync via BatchPutter creates 2 seats, then updates 1 + creates 1.
	bulk1 := `{"seats":[{"principal_id":"alice@acme.com","display_name":"Alice","groups":["eng"],"license_tier":"enterprise","active":true},{"principal_id":"bob@acme.com","display_name":"Bob","license_tier":"pro","active":false}]}`
	wBulk1 := finopsDo(router, "PUT", "/api/v1/usage/licensed-seats", bulk1, admin)
	if wBulk1.Code != http.StatusOK {
		t.Fatalf("Bulk PutLicensedSeats create = %d %s", wBulk1.Code, wBulk1.Body.String())
	}
	var resp1 bulkLicensedSeatsResponse
	if err := json.Unmarshal(wBulk1.Body.Bytes(), &resp1); err != nil {
		t.Fatal(err)
	}
	if resp1.Total != 2 || resp1.Created != 2 || resp1.Updated != 0 || resp1.Failed != 0 {
		t.Fatalf("bulk1 counts mismatch: %+v", resp1)
	}

	// Bulk validation rejects empty, duplicate principal_id, and unknown fields.
	for _, bad := range []string{
		`{"seats":[]}`,
		`{"seats":[{"principal_id":"dup@acme.com","active":true},{"principal_id":"dup@acme.com","active":false}]}`,
		`{"seats":[{"principal_id":"x@acme.com","active":true}],"extra":1}`,
	} {
		if w := finopsDo(router, "PUT", "/api/v1/usage/licensed-seats", bad, admin); w.Code != http.StatusBadRequest {
			t.Errorf("bulk bad payload %s = %d %s, want 400", bad, w.Code, w.Body.String())
		}
	}

	// 3. List with ?active=true filters cleanly; Get returns ETag.
	wActive := finopsDo(router, "GET", "/api/v1/usage/licensed-seats?active=true", "", admin)
	if wActive.Code != http.StatusOK {
		t.Fatalf("ListLicensedSeats active=true = %d %s", wActive.Code, wActive.Body.String())
	}
	var activeRecs []resources.Record
	if err := json.Unmarshal(wActive.Body.Bytes(), &activeRecs); err != nil {
		t.Fatal(err)
	}
	if len(activeRecs) != 1 || activeRecs[0].ID != aliceSeatID {
		t.Fatalf("expected only alice active seat, got %+v", activeRecs)
	}
	wGet := finopsDo(router, "GET", "/api/v1/usage/licensed-seats/"+aliceSeatID, "", admin)
	if wGet.Code != http.StatusOK || wGet.Header().Get("ETag") != `"1"` {
		t.Fatalf("GetLicensedSeat = %d ETag=%q %s", wGet.Code, wGet.Header().Get("ETag"), wGet.Body.String())
	}

	// 4. Single PUT /{id} rejects ID mismatch and enforces If-Match CAS.
	if w := finopsDo(router, "PUT", "/api/v1/usage/licensed-seats/wrong-id", `{"principal_id":"alice@acme.com","active":true}`, admin); w.Code != http.StatusBadRequest {
		t.Fatalf("single PUT id mismatch = %d %s", w.Code, w.Body.String())
	}
	if w := finopsDo(router, "PUT", "/api/v1/usage/licensed-seats/"+aliceSeatID, `{"principal_id":"alice@acme.com","license_tier":"enterprise-plus","active":true}`, admin, "If-Match", `"1"`); w.Code != http.StatusOK || w.Header().Get("ETag") != `"2"` {
		t.Fatalf("single PUT CAS update = %d ETag=%q %s", w.Code, w.Header().Get("ETag"), w.Body.String())
	}

	// 5. Fallback non-BatchPutter store works identically for bulk sync (1 update + 1 create).
	hFallback := NewUsageHandler(usageledger.NewMemoryStore(), func(*http.Request) (string, error) { return "tenant", nil }, false)
	hFallback.Store = finopsNonBatchStore{inner: memStore}
	hFallback.Now = func() time.Time { return now }
	bulk2 := `{"seats":[{"principal_id":"alice@acme.com","active":true},{"principal_id":"carol@acme.com","active":true}]}`
	wBulk2 := finopsDo(finopsMountRouter(hFallback), "PUT", "/api/v1/usage/licensed-seats", bulk2, admin)
	if wBulk2.Code != http.StatusOK {
		t.Fatalf("fallback bulk sync = %d %s", wBulk2.Code, wBulk2.Body.String())
	}
	var resp2 bulkLicensedSeatsResponse
	if err := json.Unmarshal(wBulk2.Body.Bytes(), &resp2); err != nil {
		t.Fatal(err)
	}
	if resp2.Total != 2 || resp2.Created != 1 || resp2.Updated != 1 || resp2.Failed != 0 {
		t.Fatalf("fallback bulk counts mismatch: %+v", resp2)
	}

	// 6. Delete requires If-Match (428), rejects stale (409), succeeds with current ("3" -> 204).
	if w := finopsDo(router, "DELETE", "/api/v1/usage/licensed-seats/"+aliceSeatID, "", admin); w.Code != http.StatusPreconditionRequired {
		t.Fatalf("Delete without If-Match = %d %s", w.Code, w.Body.String())
	}
	if w := finopsDo(router, "DELETE", "/api/v1/usage/licensed-seats/"+aliceSeatID, "", admin, "If-Match", `"2"`); w.Code != http.StatusConflict {
		t.Fatalf("Delete stale If-Match = %d %s", w.Code, w.Body.String())
	}
	if w := finopsDo(router, "DELETE", "/api/v1/usage/licensed-seats/"+aliceSeatID, "", admin, "If-Match", `"3"`); w.Code != http.StatusNoContent {
		t.Fatalf("Delete valid If-Match = %d %s", w.Code, w.Body.String())
	}
}
