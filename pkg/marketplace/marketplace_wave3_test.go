package marketplace_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/agentplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/marketplace"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/skillsplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolcredential"
	"github.com/vamsiramakrishnan/aiplex/pkg/trust"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type failingListStore struct {
	resources.Store
	failKind string
	err      error
}

func (f failingListStore) List(ctx context.Context, tenantID, kind string) ([]resources.Record, error) {
	if kind == f.failKind {
		return nil, f.err
	}
	return f.Store.List(ctx, tenantID, kind)
}

func TestCatalogModelSurfaceDiscoverySanitizationAndCounts(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	store := resources.NewMemoryStore()
	ledger := usageledger.NewMemoryStore(usageledger.WithClock(func() time.Time { return now }))

	connOpenAI := modelapi.Connection{
		Surface: modelapi.Surface{
			ID:         "openai-prod",
			Protocol:   modelapi.ProtocolOpenAIChat,
			Origin:     "https://secret-origin.internal.example",
			APIVersion: "v1",
			Project:    "internal-gcp-project-secret",
			Location:   "us-east1",
			Publisher:  "openai",
			Models:     []string{"gpt-4o", "gpt-4o-mini"},
			Provider:   &modelapi.Provider{ID: modelapi.ProviderOpenAI, Organization: "org-secret", Project: "proj-secret"},
		},
		IdentityRef:       "secret-identity-ref-aws-role",
		NetworkProfileRef: "secret-egress-net",
		BillingProject:    "billing-project-secret",
		Auth:              &toolcredential.Auth{Type: toolcredential.Bearer, SecretRef: "secret-vault-ref"},
	}
	rawOpenAI, _ := json.Marshal(connOpenAI)
	if _, err := store.Put(ctx, resources.Record{TenantID: "t1", Kind: marketplace.KindModelSurface, ID: "openai-prod", Spec: rawOpenAI}, 0); err != nil {
		t.Fatal(err)
	}

	connForeign := connOpenAI
	connForeign.Surface.ID = "t2-surface"
	rawForeign, _ := json.Marshal(connForeign)
	if _, err := store.Put(ctx, resources.Record{TenantID: "t2", Kind: marketplace.KindModelSurface, ID: "t2-surface", Spec: rawForeign}, 0); err != nil {
		t.Fatal(err)
	}

	// Explicit private visibility model surface should be hidden from non-owners.
	rawPrivate, _ := json.Marshal(map[string]any{
		"name":        "Private Canary Surface",
		"visibility":  sharing.VisibilityPrivate,
		"owner":       sharing.Owner{PrincipalID: "p-owner"},
		"description": "internal canary",
		"tags":        map[string]string{"env": "canary", "secret_ref": "leaked-key"},
		"surface": map[string]any{
			"id":          "anth-priv",
			"protocol":    modelapi.ProtocolAnthropicMessages,
			"origin":      "https://private-origin.internal",
			"api_version": "2024-06-01",
			"location":    "global",
			"models":      []string{"claude-sonnet-4-5"},
			"provider":    map[string]any{"id": modelapi.ProviderAnthropic},
		},
	})
	if _, err := store.Put(ctx, resources.Record{TenantID: "t1", Kind: marketplace.KindModelSurface, ID: "anth-priv", Spec: rawPrivate}, 0); err != nil {
		t.Fatal(err)
	}

	// Publish a skill too to assert DistinctPrincipals & DistinctWorkforceUsers across planes.
	skillsSvc := skillsplex.NewService(store, skillsplex.WithTierRank(trust.TierRank), skillsplex.WithClock(func() time.Time { return now }))
	_, _, err := skillsSvc.Create(ctx, sharing.Caller{TenantID: "t1", PrincipalID: "p-owner", IsAdmin: true}, skillsplex.CreateInput{
		ID: "review-skill", Name: "review-skill", Version: "v1", Visibility: sharing.VisibilityTenant,
		Files: []skillsplex.SkillFile{{Path: "SKILL.md", Content: "# Review"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Seed managed LLM telemetry with distinct principals (including 2 workforce users and 1 agent).
	var modelDigest string
	{
		pageNoTrust, lErr := marketplace.NewCatalogService(store).List(ctx, marketplace.CatalogQuery{
			TenantID: "t1",
			Caller:   sharing.Caller{TenantID: "t1", PrincipalID: "p-alice", CallerKind: sharing.CallerUser},
			Plane:    marketplace.PlaneModel,
		})
		if lErr != nil {
			t.Fatal(lErr)
		}
		if len(pageNoTrust.Entries) != 1 {
			t.Fatalf("expected 1 tenant-visible model entry without trust service, got %d: %+v", len(pageNoTrust.Entries), pageNoTrust.Entries)
		}
		entry := pageNoTrust.Entries[0]
		modelDigest = entry.LatestDigest
		if entry.SampleCount != nil || entry.DistinctPrincipals != nil || entry.DistinctWorkforceUsers != nil || entry.DistinctGroups != nil {
			t.Fatalf("without trust evaluator, counts must remain nil (unknown), got %+v", entry)
		}
		rawBytes, _ := json.Marshal(entry)
		rawJSON := string(rawBytes)
		if strings.Contains(rawJSON, `"distinct_principals"`) || strings.Contains(rawJSON, `"distinct_workforce_users"`) || strings.Contains(rawJSON, `"sample_count"`) {
			t.Fatalf("nil count fields must be omitted in JSON: %s", rawJSON)
		}
		for _, leaked := range []string{"secret-origin", "secret-identity", "secret-egress", "billing-project-secret", "secret-vault-ref", "org-secret", "proj-secret", "internal-gcp-project-secret"} {
			if strings.Contains(rawJSON, leaked) {
				t.Fatalf("secret or restricted field %q leaked in catalog JSON: %s", leaked, rawJSON)
			}
		}
	}

	// Trust evaluator WITHOUT ledger must also leave DistinctPrincipals & DistinctWorkforceUsers nil.
	{
		trustNoLedger := trust.NewService(nil, store)
		catNoLedger := marketplace.NewCatalogService(store, marketplace.WithTrustService(trustNoLedger))
		page, lErr := catNoLedger.List(ctx, marketplace.CatalogQuery{
			TenantID: "t1",
			Caller:   sharing.Caller{TenantID: "t1", PrincipalID: "p-alice", CallerKind: sharing.CallerUser},
			Plane:    marketplace.PlaneModel,
		})
		if lErr != nil {
			t.Fatal(lErr)
		}
		if len(page.Entries) != 1 {
			t.Fatalf("expected 1 model entry, got %d", len(page.Entries))
		}
		e := page.Entries[0]
		if e.SampleCount != nil || e.DistinctPrincipals != nil || e.DistinctWorkforceUsers != nil {
			t.Fatalf("trust service without ledger must keep sample/principal/workforce counts nil: %+v", e)
		}
	}

	// Now record managed LLM calls for openai-prod with mixed workforce users & agent callers.
	for i, caller := range []struct {
		pid   string
		kind  string
		group string
	}{
		{"u-alice", sharing.CallerUser, "eng"},
		{"u-bob", sharing.CallerUser, "eng"},
		{"a-bot", sharing.CallerAgent, "bots"},
	} {
		if err := ledger.Append(ctx, usageledger.Record{
			ID:             "m_model_" + string(rune('a'+i)),
			TenantID:       "t1",
			StartedAt:      now,
			FinishedAt:     now.Add(10 * time.Millisecond),
			LatencyMS:      10,
			LatencyKnown:   true,
			Plane:          usageledger.PlaneLLM,
			ResourceID:     "openai-prod",
			ResourceDigest: modelDigest,
			ModelID:        "gpt-4o",
			PrincipalID:    caller.pid,
			CallerKind:     caller.kind,
			CallerGroups:   []string{caller.group},
			Status:         usageledger.StatusOK,
			Source:         usageledger.SourceManaged,
			Requests:       1,
			Cost:           usageledger.UnknownCost(),
		}); err != nil {
			t.Fatal(err)
		}
	}

	trustSvc := trust.NewService(ledger, store, trust.WithClock(func() time.Time { return now }))
	cat := marketplace.NewCatalogService(store, marketplace.WithTrustService(trustSvc), marketplace.WithSkillsService(skillsSvc))

	// Query by plane=model and query="gpt-4o-mini" + tag="provider=openai".
	page, err := cat.List(ctx, marketplace.CatalogQuery{
		TenantID: "t1",
		Caller:   sharing.Caller{TenantID: "t1", PrincipalID: "p-alice", CallerKind: sharing.CallerUser},
		Plane:    marketplace.PlaneModel,
		Query:    "gpt-4o-mini",
		Tag:      "provider=openai",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Entries) != 1 {
		t.Fatalf("expected 1 model entry matching search+tag, got %+v", page.Entries)
	}
	got := page.Entries[0]
	if got.Plane != marketplace.PlaneModel || got.ResourceKind != marketplace.KindModelSurface || got.ID != "openai-prod" {
		t.Fatalf("unexpected model entry metadata: %+v", got)
	}
	if got.DistinctPrincipals == nil || *got.DistinctPrincipals != 3 {
		t.Fatalf("DistinctPrincipals = %v, want 3", got.DistinctPrincipals)
	}
	if got.DistinctWorkforceUsers == nil || *got.DistinctWorkforceUsers != 2 {
		t.Fatalf("DistinctWorkforceUsers = %v, want 2", got.DistinctWorkforceUsers)
	}
	if got.SampleCount == nil || *got.SampleCount != 3 {
		t.Fatalf("SampleCount = %v, want 3", got.SampleCount)
	}

	// Owner can also list private model surface without leaking secret_ref tag.
	ownerPage, err := cat.List(ctx, marketplace.CatalogQuery{
		TenantID:   "t1",
		Caller:     sharing.Caller{TenantID: "t1", PrincipalID: "p-owner", CallerKind: sharing.CallerUser},
		Plane:      marketplace.PlaneModel,
		Visibility: string(sharing.VisibilityPrivate),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ownerPage.Entries) != 1 || ownerPage.Entries[0].ID != "anth-priv" {
		t.Fatalf("expected owner to see private model surface anth-priv, got %+v", ownerPage.Entries)
	}
	if _, leaked := ownerPage.Entries[0].Tags["secret_ref"]; leaked {
		t.Fatalf("secret_ref tag was not sanitized: %+v", ownerPage.Entries[0].Tags)
	}

	// Quarantine hides model surface unless operator passes IncludeUnadmitted=true.
	op := sharing.Caller{TenantID: "t1", PrincipalID: "p-admin", IsAdmin: true, CallerKind: sharing.CallerUser}
	if _, err := trustSvc.Quarantine(ctx, op, usageledger.PlaneLLM, "openai-prod", modelDigest, "bad upstream"); err != nil {
		t.Fatal(err)
	}
	hiddenPage, err := cat.List(ctx, marketplace.CatalogQuery{
		TenantID: "t1",
		Caller:   sharing.Caller{TenantID: "t1", PrincipalID: "p-alice", CallerKind: sharing.CallerUser},
		Plane:    marketplace.PlaneModel,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(hiddenPage.Entries) != 0 {
		t.Fatalf("quarantined model surface must be excluded for user: %+v", hiddenPage.Entries)
	}
	opPage, err := cat.List(ctx, marketplace.CatalogQuery{
		TenantID:          "t1",
		Caller:            sharing.Caller{TenantID: "t1", PrincipalID: "p-admin", IsAdmin: true, CallerKind: sharing.CallerUser},
		IsOperator:        true,
		IncludeUnadmitted: true,
		Plane:             marketplace.PlaneModel,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(opPage.Entries) != 2 {
		t.Fatalf("operator IncludeUnadmitted expected both model surfaces, got %d", len(opPage.Entries))
	}
}

func TestCatalogServicePropagatesStoreErrorsFailClosed(t *testing.T) {
	ctx := context.Background()
	baseStore := resources.NewMemoryStore()
	boom := errors.New("backing store read failure")
	caller := sharing.Caller{TenantID: "t1", PrincipalID: "p-admin", IsAdmin: true, CallerKind: sharing.CallerUser}

	for _, kind := range []string{
		skillsplex.KindSkill,
		agentplex.KindSharedAgent,
		agentplex.KindAgentConnection,
		marketplace.KindToolConnection,
		marketplace.KindModelSurface,
	} {
		t.Run("fail_"+kind, func(t *testing.T) {
			cat := marketplace.NewCatalogService(failingListStore{Store: baseStore, failKind: kind, err: boom})
			if _, err := cat.List(ctx, marketplace.CatalogQuery{
				TenantID:   "t1",
				Caller:     caller,
				IsOperator: true,
			}); !errors.Is(err, boom) {
				t.Fatalf("expected error %v for store failure on kind %s, got %v", boom, kind, err)
			}
		})
	}
}

func TestAnalyticsStatusOKPrincipalsEvidenceCostAndFilteredDeltas(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 5, 14, 0, 0, 0, time.UTC)
	ledger := usageledger.NewMemoryStore(usageledger.WithClock(func() time.Time { return now }))

	appendRec := func(r usageledger.Record) {
		t.Helper()
		if err := ledger.Append(ctx, r); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Model surface calls: 1 OK, 2 Denied probes with distinct spoofed principals/groups, 1 Error, 1 Cached hit.
	appendRec(usageledger.Record{
		ID: "llm_ok_1", TenantID: "t1", StartedAt: now, FinishedAt: now.Add(20 * time.Millisecond),
		LatencyMS: 20, LatencyKnown: true, Plane: usageledger.PlaneLLM, ResourceID: "model-alpha",
		PrincipalID: "p-ok", CallerGroups: []string{"grp-ok"}, Status: usageledger.StatusOK, Source: usageledger.SourceManaged, Requests: 1,
		Cost: usageledger.Cost{Basis: usageledger.BasisSettled, Currency: "USD", Amount: "150", Scale: 6},
	})
	appendRec(usageledger.Record{
		ID: "llm_denied_1", TenantID: "t1", StartedAt: now.Add(time.Second), FinishedAt: now.Add(2 * time.Second),
		Plane: usageledger.PlaneLLM, ResourceID: "model-alpha",
		PrincipalID: "attacker-1", CallerGroups: []string{"rogue-a"}, Status: usageledger.StatusDenied, Source: usageledger.SourceManaged, Requests: 1,
		Cost: usageledger.UnknownCost(),
	})
	appendRec(usageledger.Record{
		ID: "llm_denied_2", TenantID: "t1", StartedAt: now.Add(2 * time.Second), FinishedAt: now.Add(3 * time.Second),
		Plane: usageledger.PlaneLLM, ResourceID: "model-alpha",
		PrincipalID: "attacker-2", CallerGroups: []string{"rogue-b"}, Status: usageledger.StatusDenied, Source: usageledger.SourceManaged, Requests: 1,
		Cost: usageledger.UnknownCost(),
	})
	appendRec(usageledger.Record{
		ID: "llm_err_1", TenantID: "t1", StartedAt: now.Add(3 * time.Second), FinishedAt: now.Add(4 * time.Second),
		Plane: usageledger.PlaneLLM, ResourceID: "model-alpha",
		PrincipalID: "failed-user", CallerGroups: []string{"grp-err"}, Status: usageledger.StatusError, Source: usageledger.SourceManaged, Requests: 1,
		Cost: usageledger.Cost{Basis: usageledger.BasisEstimated, Currency: "EUR", Amount: "42", Scale: 6},
	})
	appendRec(usageledger.Record{
		ID: "llm_cached_1", TenantID: "t1", StartedAt: now.Add(4 * time.Second), FinishedAt: now.Add(4*time.Second + 5*time.Millisecond),
		LatencyMS: 5, LatencyKnown: true, Plane: usageledger.PlaneLLM, ResourceID: "model-alpha",
		PrincipalID: "p-ok", CallerGroups: []string{"grp-ok"}, Status: usageledger.StatusOK, Source: usageledger.SourceManaged, Requests: 1,
		Cost: usageledger.CachedCost(),
	})

	// 2. Skill with 3 versions for post-pagination delta filtering + MCP/A2A trace corroboration on Plane == "skill".
	traceMCP := "11111111111111111111111111111111"
	traceA2A := "22222222222222222222222222222222"
	appendRec(usageledger.Record{
		ID: "mcp_parent", TenantID: "t1", StartedAt: now.Add(-15 * time.Minute), FinishedAt: now.Add(-15*time.Minute + 30*time.Millisecond),
		LatencyMS: 30, LatencyKnown: true, Plane: usageledger.PlaneMCP, ResourceID: "docs-mcp", ToolName: "read_doc",
		PrincipalID: "p-skill-u1", TraceID: traceMCP, SpanID: "aaaa111111111111", CallerSpanID: "bbbb222222222222",
		Status: usageledger.StatusOK, Source: usageledger.SourceManaged, Requests: 1, Cost: usageledger.UnknownCost(),
	})
	appendRec(usageledger.Record{
		ID: "a2a_parent", TenantID: "t1", StartedAt: now.Add(time.Minute), FinishedAt: now.Add(time.Minute + 40*time.Millisecond),
		LatencyMS: 40, LatencyKnown: true, Plane: usageledger.PlaneA2A, ResourceID: "helper-agent",
		RequestID: "req-a2a-parent", PrincipalID: "p-skill-u2", TraceID: traceA2A,
		Status: usageledger.StatusOK, Source: usageledger.SourceManaged, Requests: 1, Cost: usageledger.UnknownCost(),
	})
	for _, ver := range []struct {
		v, d string
		ok   int64
	}{
		{"v1", "sha256:aaaa", 1},
		{"v2", "sha256:bbbb", 2},
		{"v3", "sha256:cccc", 3},
	} {
		appendRec(usageledger.Record{
			ID: "sk_a_" + ver.v, TenantID: "t1", StartedAt: now.Add(time.Duration(ver.ok) * time.Minute), FinishedAt: now.Add(time.Duration(ver.ok)*time.Minute + 15*time.Millisecond),
			LatencyMS: 15, LatencyKnown: true, Plane: usageledger.PlaneSkills, ResourceID: "skill-a",
			ResourceVersion: ver.v, ResourceDigest: ver.d, PrincipalID: "p-skill-u1",
			Status: usageledger.StatusOK, Source: usageledger.SourceManaged, Requests: 1, Cost: usageledger.UnknownCost(),
		})
	}
	// Reported skill activations corroborated strictly against MCP & A2A managed traces.
	appendRec(usageledger.Record{
		ID: "rep_sk_mcp", TenantID: "t1", StartedAt: now.Add(time.Minute), FinishedAt: now.Add(time.Minute),
		Plane: usageledger.PlaneSkills, ResourceID: "skill-a", SkillName: "skill-a",
		ResourceVersion: "v1", ResourceDigest: "sha256:aaaa",
		PrincipalID: "p-skill-u1", TraceID: traceMCP, SpanID: "cccc333333333333",
		Status: usageledger.StatusOK, Source: usageledger.SourceReported, Requests: 1,
		Cost:               usageledger.UnknownCost(),
		ReportedAttributes: map[string]string{"skill_event": "skill_activated", "trigger": "explicit"},
	})
	appendRec(usageledger.Record{
		ID: "rep_sk_a2a", TenantID: "t1", StartedAt: now.Add(2 * time.Minute), FinishedAt: now.Add(2 * time.Minute),
		Plane: usageledger.PlaneSkills, ResourceID: "skill-a", SkillName: "skill-a",
		ResourceVersion: "v1", ResourceDigest: "sha256:aaaa",
		PrincipalID: "p-skill-u2", ParentRequestID: "req-a2a-parent",
		Status: usageledger.StatusOK, Source: usageledger.SourceReported, Requests: 1,
		Cost:               usageledger.UnknownCost(),
		ReportedAttributes: map[string]string{"skill_event": "skill_activated", "trigger": "proactive"},
	})

	svc := marketplace.NewAnalyticsService(ledger)

	// A. Model plane query checks StatusOK-only principals/groups & multi-currency Cost slice.
	modelRep, err := svc.Report(ctx, marketplace.AnalyticsQuery{
		TenantID: "t1",
		Plane:    marketplace.PlaneModel,
		Since:    now.Add(-time.Hour),
		Until:    now.Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(modelRep.Rows) != 1 {
		t.Fatalf("expected 1 model row, got %+v", modelRep.Rows)
	}
	mr := modelRep.Rows[0]
	if mr.Invocations != 5 || mr.OKCount != 2 || mr.DeniedCount != 2 || mr.ErrorCount != 1 {
		t.Fatalf("unexpected model counts: %+v", mr)
	}
	if mr.UniquePrincipals != 1 || mr.UniqueGroups != 1 {
		t.Fatalf("denied/error callers inflated unique principals/groups: got (%d,%d), want (1,1)", mr.UniquePrincipals, mr.UniqueGroups)
	}
	if mr.Currency != "" || mr.KnownCostMinor != nil || mr.TotalCostMinor != nil || mr.UnknownCostCount != 2 {
		t.Fatalf("mixed-currency model cost fields unexpected: %+v", mr)
	}
	if len(mr.Cost) != 2 || mr.Cost[0].Currency != "EUR" || mr.Cost[0].Basis != usageledger.BasisEstimated || mr.Cost[0].Amount != "42" ||
		mr.Cost[1].Currency != "USD" || mr.Cost[1].Basis != usageledger.BasisSettled || mr.Cost[1].Amount != "150" {
		t.Fatalf("Cost totals mismatch: %+v", mr.Cost)
	}
	if mr.ReportedUniquePrincipals != nil {
		t.Fatalf("ReportedUniquePrincipals must be nil when IncludeReported=false, got %v", *mr.ReportedUniquePrincipals)
	}

	// B. Plane == "skill" with IncludeReported=true corroborates against BOTH MCP and A2A traces and counts ReportedUniquePrincipals.
	skillRep, err := svc.Report(ctx, marketplace.AnalyticsQuery{
		TenantID:        "t1",
		Plane:           marketplace.PlaneSkill,
		Since:           now.Add(-time.Minute),
		Until:           now.Add(time.Hour),
		IncludeReported: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(skillRep.Rows) != 3 {
		t.Fatalf("expected 3 skill rows, got %+v", skillRep.Rows)
	}
	v1 := skillRep.Rows[0]
	if v1.ReportedUniquePrincipals == nil || *v1.ReportedUniquePrincipals != 2 {
		t.Fatalf("ReportedUniquePrincipals = %v, want 2", v1.ReportedUniquePrincipals)
	}
	if v1.Activations == nil || v1.Activations.CorroboratedActivations != 2 ||
		v1.Activations.CorroboratedExplicit != 1 || v1.Activations.CorroboratedProactive != 1 ||
		v1.Activations.CorroboratedPrincipals != 2 || v1.Activations.CorroboratedTraces != 2 {
		t.Fatalf("expected both MCP and A2A trace corroboration under Plane==skill, got %+v", v1.Activations)
	}
	if len(skillRep.Deltas) != 2 {
		t.Fatalf("expected 2 full deltas (v1->v2, v2->v3), got %+v", skillRep.Deltas)
	}

	// C. Pagination Limit filters Deltas to only returned rows!
	limited2, err := svc.Report(ctx, marketplace.AnalyticsQuery{
		TenantID: "t1",
		Plane:    marketplace.PlaneSkill,
		Since:    now.Add(-time.Minute),
		Until:    now.Add(time.Hour),
		Limit:    2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !limited2.Truncated || len(limited2.Rows) != 2 {
		t.Fatalf("expected 2 truncated rows, got truncated=%v len=%d", limited2.Truncated, len(limited2.Rows))
	}
	if len(limited2.Deltas) != 1 || limited2.Deltas[0].FromVersion != "v1" || limited2.Deltas[0].ToVersion != "v2" {
		t.Fatalf("expected Deltas filtered strictly to returned [v1, v2] rows, got %+v", limited2.Deltas)
	}

	limited1, err := svc.Report(ctx, marketplace.AnalyticsQuery{
		TenantID: "t1",
		Plane:    marketplace.PlaneSkill,
		Since:    now.Add(-time.Minute),
		Until:    now.Add(time.Hour),
		Limit:    1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(limited1.Deltas) != 0 {
		t.Fatalf("expected 0 deltas when only 1 row returned, got %+v", limited1.Deltas)
	}
}
