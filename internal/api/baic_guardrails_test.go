package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolcredential"
)

func testBAICSurface(id string) modelapi.Surface {
	ops, _ := modelapi.SelectOperations(modelapi.BusinessAICodeGenerateOperation)
	return modelapi.Surface{
		ID:         id,
		Protocol:   modelapi.ProtocolBusinessAICode,
		Origin:     "https://cloudcode-pa.googleapis.com",
		APIVersion: "v1beta",
		Project:    "corp-proj",
		Location:   "global",
		Models:     []string{"gemini-2.5-pro", "gemini-2.5-flash"},
		Operations: ops,
		BusinessAICode: &modelapi.BusinessAICodeConfig{
			UserTier: "gcp-ge-standard-tier",
		},
	}
}

func testVertexSurface(id string) modelapi.Surface {
	ops, _ := modelapi.SelectOperations("models.generateContent")
	return modelapi.Surface{
		ID:         id,
		Protocol:   clientplex.GenAI,
		Origin:     "https://us-central1-aiplatform.googleapis.com",
		APIVersion: "v1",
		Project:    "corp-proj",
		Location:   "global",
		Publisher:  "google",
		Models:     []string{"gemini-2.5-pro"},
		Operations: ops,
	}
}

func testPerPrincipalBudget(id string, members budgets.Members) budgets.Budget {
	return budgets.Budget{
		ID:          id,
		DisplayName: id,
		Partition:   budgets.PartitionPerPrincipal,
		Limit: budgets.Limit{
			Unit:     budgets.UnitCost,
			Currency: "USD",
			Amount:   "50.00",
		},
		Window: budgets.Window{
			Kind:     budgets.WindowCalendar,
			Unit:     "day",
			TimeZone: "UTC",
		},
		Members: members,
	}
}

func mustPutResource(t *testing.T, store resources.Store, tenant, kind, id string, spec any) {
	t.Helper()
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatalf("marshal %s/%s: %v", kind, id, err)
	}
	if _, err := store.Put(t.Context(), resources.Record{
		TenantID: tenant,
		Kind:     kind,
		ID:       id,
		Spec:     raw,
	}, 0); err != nil {
		t.Fatalf("put %s/%s: %v", kind, id, err)
	}
}

func testConnectionsRuntime(t *testing.T, identities ...connections.Identity) *connections.Runtime {
	t.Helper()
	rt, err := connections.New(connections.Config{
		Network: endpointpolicy.Config{
			AllowedOrigins: []string{
				"https://cloudcode-pa.googleapis.com",
				"https://us-central1-aiplatform.googleapis.com",
				"https://sts.googleapis.com",
			},
			AllowLoopback: true,
		},
		Identities: identities,
	}, nil)
	if err != nil {
		t.Fatalf("connections.New: %v", err)
	}
	return rt
}

func TestBAICGuardrailSharedCredentialsEmitWarnings(t *testing.T) {
	identities := []connections.Identity{
		{ID: "id-adc", TenantID: "tenant", Type: "gcp-adc"},
		{ID: "id-impersonate", TenantID: "tenant", Type: "gcp-sa-impersonation", ServiceAccountEmail: "sa@proj.iam.gserviceaccount.com"},
		{ID: "id-bearer", TenantID: "tenant", Type: "bearer-env", TokenEnv: "BAIC_BEARER"},
		{ID: "id-wif-file", TenantID: "tenant", Type: "gcp-wif-sts", Audience: "//iam.googleapis.com/pool", TokenURL: "https://sts.googleapis.com/v1/token", SubjectTokenSource: "token_file", SubjectTokenFile: "/var/run/token"},
		{ID: "id-wif-sa", TenantID: "tenant", Type: "gcp-wif-sts", Audience: "//iam.googleapis.com/pool", TokenURL: "https://sts.googleapis.com/v1/token", SubjectTokenSource: "inbound_jwt", ServiceAccountEmail: "shared@proj.iam.gserviceaccount.com"},
	}

	t.Run("all shared credential types and selector matches", func(t *testing.T) {
		store := resources.NewMemoryStore()
		rt := testConnectionsRuntime(t, identities...)
		h := &ConnectedHandler{Store: store, Runtime: rt}

		mustPutResource(t, store, "tenant", "model-surface", "baic-adc", ModelConnection{Surface: testBAICSurface("baic-adc"), IdentityRef: "id-adc"})
		mustPutResource(t, store, "tenant", "model-surface", "baic-imp", ModelConnection{Surface: testBAICSurface("baic-imp"), IdentityRef: "id-impersonate"})
		mustPutResource(t, store, "tenant", "model-surface", "baic-bearer", ModelConnection{Surface: testBAICSurface("baic-bearer"), IdentityRef: "id-bearer"})
		mustPutResource(t, store, "tenant", "model-surface", "baic-wif-file", ModelConnection{Surface: testBAICSurface("baic-wif-file"), IdentityRef: "id-wif-file"})
		mustPutResource(t, store, "tenant", "model-surface", "baic-wif-sa", ModelConnection{Surface: testBAICSurface("baic-wif-sa"), IdentityRef: "id-wif-sa"})
		mustPutResource(t, store, "tenant", "model-surface", "baic-static-auth", ModelConnection{
			Surface: testBAICSurface("baic-static-auth"),
			Auth:    &toolcredential.Auth{Type: toolcredential.Bearer, SecretRef: "host-baic-secret"},
		})
		mustPutResource(t, store, "tenant", AccessPointKind, "ap-baic", AccessPoint{
			ID:      "ap-baic",
			Project: "eng-code",
			Models: []AccessPointModel{
				{Name: "gemini-pro", Backends: []routing.Backend{{SurfaceRef: "baic-adc", NativeModel: "gemini-2.5-pro"}}},
			},
		})
		mustPutResource(t, store, "tenant", budgets.Kind, "b-direct-surface", testPerPrincipalBudget("b-direct-surface", budgets.Members{
			Principals: []string{"alice"},
			Surfaces:   []string{"baic-imp"},
		}))
		mustPutResource(t, store, "tenant", budgets.Kind, "b-provider", testPerPrincipalBudget("b-provider", budgets.Members{
			Principals: []string{"alice"},
			Providers:  []string{modelapi.ProviderBusinessAICode},
		}))
		mustPutResource(t, store, "tenant", budgets.Kind, "b-ap", testPerPrincipalBudget("b-ap", budgets.Members{
			AccessPoints: []string{"ap-baic"},
		}))
		mustPutResource(t, store, "tenant", budgets.Kind, "b-wildcard", testPerPrincipalBudget("b-wildcard", budgets.Members{
			Principals: []string{"bob"},
		}))

		warnings, err := h.businessAICodeSharedSAWarnings(t.Context(), "tenant", nil)
		if err != nil {
			t.Fatalf("businessAICodeSharedSAWarnings: %v", err)
		}
		// Expect:
		// - b-direct-surface matches only baic-imp (1)
		// - b-ap matches only baic-adc via ap-baic (1)
		// - b-provider matches all 6 surfaces (6)
		// - b-wildcard matches all 6 surfaces (6)
		// Total = 14 warnings
		if len(warnings) != 14 {
			t.Fatalf("expected 14 warnings, got %d: %+v", len(warnings), warnings)
		}
		gotPairs := make(map[string]OperatorWarning, len(warnings))
		for i, w := range warnings {
			if w.Code != WarningCodeBAICSharedSAPerPrincipal || w.Severity != "warning" {
				t.Fatalf("unexpected code/severity at %d: %+v", i, w)
			}
			if w.Message == "" || !strings.Contains(w.Remediation, "delegated-oauth") || !strings.Contains(w.Remediation, "gcp-wif-sts") || !strings.Contains(w.Remediation, "ext_proc") {
				t.Fatalf("missing message or actionable remediation: %+v", w)
			}
			if i > 0 {
				prev := warnings[i-1]
				if prev.SurfaceID > w.SurfaceID || (prev.SurfaceID == w.SurfaceID && prev.BudgetID > w.BudgetID) {
					t.Fatalf("warnings not sorted deterministically: %+v before %+v", prev, w)
				}
			}
			gotPairs[w.SurfaceID+"|"+w.BudgetID] = w
		}
		for _, want := range []string{
			"baic-adc|b-ap",
			"baic-adc|b-provider",
			"baic-adc|b-wildcard",
			"baic-imp|b-direct-surface",
			"baic-bearer|b-provider",
			"baic-wif-file|b-provider",
			"baic-wif-sa|b-provider",
			"baic-static-auth|b-provider",
		} {
			if _, ok := gotPairs[want]; !ok {
				t.Fatalf("missing expected warning pair %q in %+v", want, gotPairs)
			}
		}
	})
}

func TestBAICGuardrailZeroFalsePositives(t *testing.T) {
	store := resources.NewMemoryStore()
	rt := testConnectionsRuntime(t,
		connections.Identity{ID: "id-delegated", TenantID: "tenant", Type: "delegated-oauth", OAuthProfileRef: "baic-oauth"},
		connections.Identity{ID: "id-wif-direct", TenantID: "tenant", Type: "gcp-wif-sts", Audience: "//iam.googleapis.com/pool", TokenURL: "https://sts.googleapis.com/v1/token", SubjectTokenSource: "inbound_jwt"},
		connections.Identity{ID: "id-adc", TenantID: "tenant", Type: "gcp-adc"},
	)
	h := &ConnectedHandler{Store: store, Runtime: rt}

	// Delegated and direct WIF identities on BAIC -> never flagged.
	mustPutResource(t, store, "tenant", "model-surface", "baic-delegated", ModelConnection{Surface: testBAICSurface("baic-delegated"), IdentityRef: "id-delegated"})
	mustPutResource(t, store, "tenant", "model-surface", "baic-wif-direct", ModelConnection{Surface: testBAICSurface("baic-wif-direct"), IdentityRef: "id-wif-direct"})
	mustPutResource(t, store, "tenant", "model-surface", "baic-oauth-user", ModelConnection{Surface: testBAICSurface("baic-oauth-user"), Auth: &toolcredential.Auth{Type: toolcredential.OAuthUser}})
	mustPutResource(t, store, "tenant", "model-surface", "baic-none", ModelConnection{Surface: testBAICSurface("baic-none")})
	// Non-BAIC Vertex surface with shared ADC -> never flagged.
	mustPutResource(t, store, "tenant", "model-surface", "vertex-shared", ModelConnection{Surface: testVertexSurface("vertex-shared"), IdentityRef: "id-adc"})
	// Shared BAIC surface only paired with shared/per_actor or non-matching budgets -> never flagged.
	mustPutResource(t, store, "tenant", "model-surface", "baic-shared", ModelConnection{Surface: testBAICSurface("baic-shared"), IdentityRef: "id-adc"})

	mustPutResource(t, store, "tenant", AccessPointKind, "ap-vertex-only", AccessPoint{
		ID:      "ap-vertex-only",
		Project: "proj-vertex",
		Models:  []AccessPointModel{{Name: "gemini", SurfaceRef: "vertex-shared"}},
	})
	mustPutResource(t, store, "tenant", AccessPointKind, "ap-baic", AccessPoint{
		ID:      "ap-baic",
		Project: "proj-baic",
		Models:  []AccessPointModel{{Name: "code", SurfaceRef: "baic-shared"}},
	})

	// Budgets that must NOT trigger warnings on baic-shared:
	sharedBudget := testPerPrincipalBudget("b-shared", budgets.Members{Principals: []string{"alice"}})
	sharedBudget.Partition = budgets.PartitionShared
	mustPutResource(t, store, "tenant", budgets.Kind, "b-shared", sharedBudget)

	perActorBudget := testPerPrincipalBudget("b-per-actor", budgets.Members{Principals: []string{"alice"}})
	perActorBudget.Partition = budgets.PartitionPerActor
	mustPutResource(t, store, "tenant", budgets.Kind, "b-per-actor", perActorBudget)

	mustPutResource(t, store, "tenant", budgets.Kind, "b-mcp-only", testPerPrincipalBudget("b-mcp-only", budgets.Members{
		Principals: []string{"alice"},
		Providers:  []string{"mcp"},
	}))
	mustPutResource(t, store, "tenant", budgets.Kind, "b-a2a-only", testPerPrincipalBudget("b-a2a-only", budgets.Members{
		Principals: []string{"alice"},
		Providers:  []string{"a2a"},
	}))
	mustPutResource(t, store, "tenant", budgets.Kind, "b-other-surface", testPerPrincipalBudget("b-other-surface", budgets.Members{
		Principals: []string{"alice"},
		Surfaces:   []string{"vertex-shared"},
	}))
	mustPutResource(t, store, "tenant", budgets.Kind, "b-other-ap", testPerPrincipalBudget("b-other-ap", budgets.Members{
		AccessPoints: []string{"ap-vertex-only"},
	}))
	mustPutResource(t, store, "tenant", budgets.Kind, "b-other-proj", testPerPrincipalBudget("b-other-proj", budgets.Members{
		Projects: []string{"proj-vertex"},
	}))
	mustPutResource(t, store, "tenant", budgets.Kind, "b-claude-only", testPerPrincipalBudget("b-claude-only", budgets.Members{
		Principals: []string{"alice"},
		Models:     []string{"claude-sonnet-4-5"},
	}))

	warnings, err := h.businessAICodeSharedSAWarnings(t.Context(), "tenant", nil)
	if err != nil {
		t.Fatalf("businessAICodeSharedSAWarnings: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("expected 0 warnings, got %d: %+v", len(warnings), warnings)
	}

	t.Run("OR semantics when non-AP identity selector accompanies mismatched AccessPoints", func(t *testing.T) {
		f := newOverviewFixture(t)
		f.roles = []models.IAMRole{models.RoleAdmin}
		f.h.Runtime = testConnectionsRuntime(t, connections.Identity{ID: "id-adc", TenantID: "tenant", Type: "gcp-adc"})
		mustPutResource(t, f.h.Store, "tenant", "model-surface", "baic-shared", ModelConnection{
			Surface:     testBAICSurface("baic-shared"),
			IdentityRef: "id-adc",
		})
		mustPutResource(t, f.h.Store, "tenant", AccessPointKind, "ap-baic", AccessPoint{
			ID:      "ap-baic",
			Project: "eng-code",
			Models: []AccessPointModel{
				{Name: "code", Backends: []routing.Backend{{SurfaceRef: "baic-shared", NativeModel: "gemini-2.5-pro"}}},
			},
		})
		// Matches runtime Budget.identityReasons OR semantics: Alice still matches baic-shared even when access_points lists ap-other.
		mustPutResource(t, f.h.Store, "tenant", budgets.Kind, "or-principal-ap", testPerPrincipalBudget("or-principal-ap", budgets.Members{
			Principals:   []string{"alice"},
			AccessPoints: []string{"ap-other"},
		}))
		// Mismatched AP + Project only (no non-AP identity selector) must NOT warn.
		mustPutResource(t, f.h.Store, "tenant", budgets.Kind, "mismatched-ap-proj", testPerPrincipalBudget("mismatched-ap-proj", budgets.Members{
			AccessPoints: []string{"ap-other"},
			Projects:     []string{"proj-other"},
		}))

		w := f.get("/api/v1/overview/diagnostics")
		if w.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/overview/diagnostics status=%d body=%s", w.Code, w.Body.String())
		}
		var diag OverviewDiagnostics
		if err := json.Unmarshal(w.Body.Bytes(), &diag); err != nil {
			t.Fatalf("unmarshal diagnostics: %v", err)
		}
		if len(diag.Warnings) != 1 || diag.Warnings[0].BudgetID != "or-principal-ap" || diag.Warnings[0].Code != WarningCodeBAICSharedSAPerPrincipal {
			t.Fatalf("expected only or-principal-ap warning, got %+v", diag.Warnings)
		}
	})
}

func TestOverviewDiagnosticsEndpointRBACAndIsolation(t *testing.T) {
	f := newOverviewFixture(t)
	f.h.Runtime = testConnectionsRuntime(t,
		connections.Identity{ID: "id-adc", TenantID: "tenant", Type: "gcp-adc"},
		connections.Identity{ID: "id-adc-other", TenantID: "other-tenant", Type: "gcp-adc"},
	)
	mustPutResource(t, f.h.Store, "tenant", "model-surface", "baic-shared", ModelConnection{
		Surface:     testBAICSurface("baic-shared"),
		IdentityRef: "id-adc",
	})
	mustPutResource(t, f.h.Store, "tenant", budgets.Kind, "seat-cap", testPerPrincipalBudget("seat-cap", budgets.Members{
		Principals: []string{"alice"},
		Providers:  []string{modelapi.ProviderBusinessAICode},
	}))

	// 1. Plain authenticated caller -> 403.
	f.roles = []models.IAMRole{}
	if w := f.get("/api/v1/overview/diagnostics"); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for plain caller, got %d: %s", w.Code, w.Body.String())
	}

	// 2. Unauthenticated caller without WIF access -> 401.
	r := chi.NewRouter()
	(&OverviewHandler{Connected: f.h, Now: func() time.Time { return f.now }}).Mount(r)
	unauthReq := httptest.NewRequest(http.MethodGet, "/overview/diagnostics", nil)
	unauthRec := httptest.NewRecorder()
	r.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated caller, got %d: %s", unauthRec.Code, unauthRec.Body.String())
	}

	// 3. Admin and deployer -> 200 with diagnostics warning.
	for _, role := range []models.IAMRole{models.RoleAdmin, models.RoleDeployer} {
		f.roles = []models.IAMRole{role}
		w := f.get("/api/v1/overview/diagnostics")
		if w.Code != http.StatusOK {
			t.Fatalf("expected 200 for %s, got %d: %s", role, w.Code, w.Body.String())
		}
		var diag OverviewDiagnostics
		if err := json.Unmarshal(w.Body.Bytes(), &diag); err != nil {
			t.Fatalf("unmarshal diagnostics: %v", err)
		}
		if len(diag.Warnings) != 1 || diag.Warnings[0].Code != WarningCodeBAICSharedSAPerPrincipal || diag.Warnings[0].SurfaceID != "baic-shared" || diag.Warnings[0].BudgetID != "seat-cap" {
			t.Fatalf("unexpected diagnostics for %s: %+v", role, diag)
		}
	}

	// 4. Unknown query param -> 400.
	f.roles = []models.IAMRole{models.RoleAdmin}
	if w := f.get("/api/v1/overview/diagnostics?bogus=1"); w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on unknown query param, got %d", w.Code)
	}

	// 5. Empty/clean tenant encodes [] (never null).
	hOther := &ConnectedHandler{
		Store:   f.h.Store,
		Runtime: f.h.Runtime,
		Tenant:  func(*http.Request) (string, error) { return "other-tenant", nil },
	}
	otherRouter := chi.NewRouter()
	(&OverviewHandler{Connected: hOther, Now: func() time.Time { return f.now }}).Mount(otherRouter)
	otherReq := httptest.NewRequest(http.MethodGet, "/overview/diagnostics", nil)
	otherIdentity := &models.WIFIdentity{PrincipalID: "admin-other"}
	otherCtx := context.WithValue(otherReq.Context(), keyWIFIdentity, otherIdentity)
	otherCtx = context.WithValue(otherCtx, keyWIFAccess, &models.ResolvedAccess{
		Identity: *otherIdentity,
		Roles:    []models.IAMRole{models.RoleAdmin},
	})
	otherReq = otherReq.WithContext(otherCtx)
	otherRec := httptest.NewRecorder()
	otherRouter.ServeHTTP(otherRec, otherReq)
	if otherRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for clean tenant, got %d: %s", otherRec.Code, otherRec.Body.String())
	}
	if !strings.Contains(otherRec.Body.String(), `"warnings":[]`) {
		t.Fatalf("expected empty JSON array warnings:[], got %s", otherRec.Body.String())
	}
}

func TestBAICGuardrailsInPreviewOverviewAndQuotaPlan(t *testing.T) {
	t.Run("budgets preview emits notes only when BAIC shared SA budget draws or is drafted", func(t *testing.T) {
		b := budgetAPINew(t, true)
		b.role(models.RoleAdmin)
		b.h.Runtime = testConnectionsRuntime(t, connections.Identity{ID: "id-adc", TenantID: "tenant", Type: "gcp-adc"})
		mustPutResource(t, b.h.Store, "tenant", "model-surface", "baic-shared", ModelConnection{Surface: testBAICSurface("baic-shared"), IdentityRef: "id-adc"})
		mustPutResource(t, b.h.Store, "tenant", "model-surface", "vertex-shared", ModelConnection{Surface: testVertexSurface("vertex-shared"), IdentityRef: "id-adc"})
		mustPutResource(t, b.h.Store, "tenant", AccessPointKind, "ap-baic", AccessPoint{
			ID:     "ap-baic",
			Models: []AccessPointModel{{Name: "code", SurfaceRef: "baic-shared"}},
		})
		mustPutResource(t, b.h.Store, "tenant", AccessPointKind, "ap-vertex", AccessPoint{
			ID:     "ap-vertex",
			Models: []AccessPointModel{{Name: "gen", SurfaceRef: "vertex-shared"}},
		})
		mustPutResource(t, b.h.Store, "tenant", budgets.Kind, "seat-cap", testPerPrincipalBudget("seat-cap", budgets.Members{
			Principals: []string{"alice"},
		}))

		// Preview targeting baic-shared surface directly.
		w := b.call(http.MethodPost, "/api/v1/budgets/preview", `{"subject":{"principal":"alice"},"surface":"baic-shared"}`)
		if w.Code != http.StatusOK {
			t.Fatalf("preview surface status=%d body=%s", w.Code, w.Body.String())
		}
		var prev BudgetPreview
		if err := json.Unmarshal(w.Body.Bytes(), &prev); err != nil {
			t.Fatalf("unmarshal preview: %v", err)
		}
		if !containsSubstring(prev.Notes, WarningCodeBAICSharedSAPerPrincipal) {
			t.Fatalf("expected guardrail warning in preview notes, got %v", prev.Notes)
		}

		// Preview targeting ap-baic without explicit surface.
		w = b.call(http.MethodPost, "/api/v1/budgets/preview", `{"subject":{"principal":"alice"},"access_point":"ap-baic"}`)
		if w.Code != http.StatusOK {
			t.Fatalf("preview ap-baic status=%d body=%s", w.Code, w.Body.String())
		}
		prev = BudgetPreview{}
		if err := json.Unmarshal(w.Body.Bytes(), &prev); err != nil {
			t.Fatalf("unmarshal preview ap: %v", err)
		}
		if !containsSubstring(prev.Notes, WarningCodeBAICSharedSAPerPrincipal) {
			t.Fatalf("expected guardrail warning in ap-baic preview notes, got %v", prev.Notes)
		}

		// Preview drafting a new per_principal budget targeting baic-shared.
		w = b.call(http.MethodPost, "/api/v1/budgets/preview", `{"subject":{"principal":"charlie"},"draft":{"id":"draft-seat","display_name":"draft","partition":"per_principal","limit":{"unit":"cost","currency":"USD","amount":"10.00"},"window":{"kind":"calendar","unit":"day","time_zone":"UTC"},"members":{"principals":["charlie"],"surfaces":["baic-shared"]}}}`)
		if w.Code != http.StatusOK {
			t.Fatalf("preview draft status=%d body=%s", w.Code, w.Body.String())
		}
		prev = BudgetPreview{}
		if err := json.Unmarshal(w.Body.Bytes(), &prev); err != nil {
			t.Fatalf("unmarshal draft preview: %v", err)
		}
		if !containsSubstring(prev.Notes, "draft-seat") || !containsSubstring(prev.Notes, WarningCodeBAICSharedSAPerPrincipal) {
			t.Fatalf("expected draft-seat guardrail warning in preview notes, got %v", prev.Notes)
		}

		// Preview targeting non-BAIC vertex surface or mcplex plane must NOT warn.
		for _, body := range []string{
			`{"subject":{"principal":"alice"},"surface":"vertex-shared"}`,
			`{"subject":{"principal":"alice"},"access_point":"ap-vertex"}`,
			`{"subject":{"principal":"alice"},"plane":"mcplex"}`,
		} {
			w = b.call(http.MethodPost, "/api/v1/budgets/preview", body)
			if w.Code != http.StatusOK {
				t.Fatalf("preview %s status=%d body=%s", body, w.Code, w.Body.String())
			}
			prev = BudgetPreview{}
			if err := json.Unmarshal(w.Body.Bytes(), &prev); err != nil {
				t.Fatalf("unmarshal clean preview: %v", err)
			}
			if containsSubstring(prev.Notes, WarningCodeBAICSharedSAPerPrincipal) {
				t.Fatalf("unexpected BAIC warning for %s: %v", body, prev.Notes)
			}
		}
	})

	t.Run("access point overview and quota plan include scoped BAIC warnings", func(t *testing.T) {
		f := newOverviewFixture(t)
		f.roles = []models.IAMRole{models.RoleAdmin}
		f.h.Runtime = testConnectionsRuntime(t, connections.Identity{ID: "id-adc", TenantID: "tenant", Type: "gcp-adc"})
		mustPutResource(t, f.h.Store, "tenant", "model-surface", "baic-shared", ModelConnection{Surface: testBAICSurface("baic-shared"), IdentityRef: "id-adc"})
		mustPutResource(t, f.h.Store, "tenant", "model-surface", "vertex-shared", ModelConnection{Surface: testVertexSurface("vertex-shared"), IdentityRef: "id-adc"})
		mustPutResource(t, f.h.Store, "tenant", AccessPointKind, "ap-baic", AccessPoint{
			ID:          "ap-baic",
			CallerKinds: []string{CallerUser},
			Models:      []AccessPointModel{{Name: "code", SurfaceRef: "baic-shared", NativeModel: "gemini-2.5-pro"}},
			QoS:         &AccessPointQoS{Class: "interactive", Weight: 2, Limits: &AccessPointLimit{RequestsPerMinute: 60}},
		})
		mustPutResource(t, f.h.Store, "tenant", AccessPointKind, "ap-baic-untargeted", AccessPoint{
			ID:          "ap-baic-untargeted",
			CallerKinds: []string{CallerUser},
			Models:      []AccessPointModel{{Name: "code", SurfaceRef: "baic-shared", NativeModel: "gemini-2.5-pro"}},
			QoS:         &AccessPointQoS{Class: "interactive", Weight: 2, Limits: &AccessPointLimit{RequestsPerMinute: 60}},
		})
		mustPutResource(t, f.h.Store, "tenant", AccessPointKind, "ap-vertex", AccessPoint{
			ID:          "ap-vertex",
			CallerKinds: []string{CallerUser},
			Models:      []AccessPointModel{{Name: "gen", SurfaceRef: "vertex-shared", NativeModel: "gemini-2.5-pro"}},
			QoS:         &AccessPointQoS{Class: "interactive", Weight: 2, Limits: &AccessPointLimit{RequestsPerMinute: 60}},
		})
		mustPutResource(t, f.h.Store, "tenant", budgets.Kind, "ap-seat", testPerPrincipalBudget("ap-seat", budgets.Members{
			AccessPoints: []string{"ap-baic"},
		}))

		// Overview for ap-baic includes guardrail note.
		w := f.get("/api/v1/overview/access-points/ap-baic")
		if w.Code != http.StatusOK {
			t.Fatalf("overview ap-baic status=%d body=%s", w.Code, w.Body.String())
		}
		var ov OverviewAccessPoint
		if err := json.Unmarshal(w.Body.Bytes(), &ov); err != nil {
			t.Fatalf("unmarshal overview ap-baic: %v", err)
		}
		if !containsSubstring(ov.Notes, WarningCodeBAICSharedSAPerPrincipal) {
			t.Fatalf("expected guardrail note in overview ap-baic: %v", ov.Notes)
		}

		// Overview for ap-baic-untargeted (shares baic-shared surface, but budget targets only ap-baic) and ap-vertex do not warn.
		for _, apID := range []string{"ap-baic-untargeted", "ap-vertex"} {
			w = f.get("/api/v1/overview/access-points/" + apID)
			if w.Code != http.StatusOK {
				t.Fatalf("overview %s status=%d body=%s", apID, w.Code, w.Body.String())
			}
			ov = OverviewAccessPoint{}
			if err := json.Unmarshal(w.Body.Bytes(), &ov); err != nil {
				t.Fatalf("unmarshal overview %s: %v", apID, err)
			}
			if containsSubstring(ov.Notes, WarningCodeBAICSharedSAPerPrincipal) {
				t.Fatalf("unexpected guardrail note for %s: %v", apID, ov.Notes)
			}
		}

		// Quota plan uses same store + runtime via ConnectedHandler.
		apf := newAPFixture(t)
		apf.access.Roles = []models.IAMRole{models.RoleAdmin}
		apf.h.Store = f.h.Store
		apf.h.Runtime = f.h.Runtime
		w = apf.do(http.MethodPost, "/api/v1/access-points/ap-baic/quota-plan", "")
		if w.Code != http.StatusOK {
			t.Fatalf("quota-plan ap-baic status=%d body=%s", w.Code, w.Body.String())
		}
		var plan AccessPointQuotaPlan
		if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil {
			t.Fatalf("unmarshal quota plan: %v", err)
		}
		if !containsSubstring(plan.Warnings, WarningCodeBAICSharedSAPerPrincipal) {
			t.Fatalf("expected guardrail warning in quota plan: %v", plan.Warnings)
		}

		for _, apID := range []string{"ap-baic-untargeted", "ap-vertex"} {
			w = apf.do(http.MethodPost, "/api/v1/access-points/"+apID+"/quota-plan", "")
			if w.Code != http.StatusOK {
				t.Fatalf("quota-plan %s status=%d body=%s", apID, w.Code, w.Body.String())
			}
			plan = AccessPointQuotaPlan{}
			if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil {
				t.Fatalf("unmarshal quota plan %s: %v", apID, err)
			}
			if containsSubstring(plan.Warnings, WarningCodeBAICSharedSAPerPrincipal) {
				t.Fatalf("unexpected guardrail warning in quota plan %s: %v", apID, plan.Warnings)
			}
		}
	})
}

func containsSubstring(items []string, sub string) bool {
	for _, item := range items {
		if strings.Contains(item, sub) {
			return true
		}
	}
	return false
}

func TestBAICOverageAndMixedBillingUnknownWarnings(t *testing.T) {
	f := newOverviewFixture(t)
	f.roles = []models.IAMRole{models.RoleAdmin}
	f.h.Runtime = testConnectionsRuntime(t,
		connections.Identity{ID: "id-oauth", TenantID: "tenant", Type: "delegated-oauth", OAuthProfileRef: "prof-google"},
		connections.Identity{ID: "id-wif-direct", TenantID: "tenant", Type: "gcp-wif-sts", SubjectTokenSource: "inbound_jwt", Audience: "//iam.googleapis.com/locations/global/workforcePools/corp/providers/oidc"},
	)

	overageSurf := testBAICSurface("baic-overage-delegated")
	overageSurf.Models = []string{"gemini-2.5-pro"}
	overageSurf.BusinessAICode.AllowOverage = true
	overageSurf.BusinessAICode.BillingMode = modelapi.BusinessAICodeBillingModeIncludedPool
	mustPutResource(t, f.h.Store, "tenant", "model-surface", overageSurf.ID, ModelConnection{
		Surface:     overageSurf,
		IdentityRef: "id-oauth",
	})

	mixedSurf := testBAICSurface("baic-mixed-wif")
	mixedSurf.Models = []string{"gemini-2.5-pro"}
	mixedSurf.BusinessAICode.BillingMode = modelapi.BusinessAICodeBillingModeMixed
	mustPutResource(t, f.h.Store, "tenant", "model-surface", mixedSurf.ID, ModelConnection{
		Surface:     mixedSurf,
		IdentityRef: "id-wif-direct",
	})

	mixedFamSurf := testBAICSurface("baic-mixed-families")
	mixedFamSurf.Models = []string{"gemini-2.5-pro", "claude-sonnet-4-5"}
	mixedFamSurf.BusinessAICode.BillingMode = modelapi.BusinessAICodeBillingModeIncludedPool
	mustPutResource(t, f.h.Store, "tenant", "model-surface", mixedFamSurf.ID, ModelConnection{
		Surface:     mixedFamSurf,
		IdentityRef: "id-oauth",
	})

	cleanSurf := testBAICSurface("baic-clean-pool")
	cleanSurf.Models = []string{"gemini-2.5-pro"}
	cleanSurf.BusinessAICode.BillingMode = modelapi.BusinessAICodeBillingModeIncludedPool
	mustPutResource(t, f.h.Store, "tenant", "model-surface", cleanSurf.ID, ModelConnection{
		Surface:     cleanSurf,
		IdentityRef: "id-oauth",
	})

	for apID, surfID := range map[string]string{
		"ap-overage":  overageSurf.ID,
		"ap-mixed":    mixedSurf.ID,
		"ap-clean":    cleanSurf.ID,
		"ap-families": mixedFamSurf.ID,
	} {
		mustPutResource(t, f.h.Store, "tenant", AccessPointKind, apID, AccessPoint{
			ID:          apID,
			CallerKinds: []string{CallerUser},
			Models:      []AccessPointModel{{Name: "code", SurfaceRef: surfID, NativeModel: "gemini-2.5-pro"}},
			QoS:         &AccessPointQoS{Class: "interactive", Weight: 2, Limits: &AccessPointLimit{RequestsPerMinute: 60}},
		})
	}

	// 1. Diagnostics endpoint includes BAIC_OVERAGE_BILLING_TIER_UNKNOWN for overage/mixed/mixed-family surfaces even on delegated OAuth & WIF STS, but excludes clean surface.
	w := f.get("/api/v1/overview/diagnostics")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/overview/diagnostics status=%d body=%s", w.Code, w.Body.String())
	}
	var diag OverviewDiagnostics
	if err := json.Unmarshal(w.Body.Bytes(), &diag); err != nil {
		t.Fatalf("unmarshal diagnostics: %v", err)
	}
	gotWarn := map[string]bool{}
	for _, warn := range diag.Warnings {
		if warn.Code == WarningCodeBAICOverageBillingTierUnknown {
			gotWarn[warn.SurfaceID] = true
		}
	}
	for _, wantID := range []string{overageSurf.ID, mixedSurf.ID, mixedFamSurf.ID} {
		if !gotWarn[wantID] {
			t.Fatalf("expected %s warning for %s, got %+v", WarningCodeBAICOverageBillingTierUnknown, wantID, diag.Warnings)
		}
	}
	if gotWarn[cleanSurf.ID] {
		t.Fatalf("did not expect overage warning for clean surface %s: %+v", cleanSurf.ID, diag.Warnings)
	}

	// 2. Access point overview Notes and quota-plan Warnings include the overage warning for ap-overage and exclude ap-clean.
	apf := newAPFixture(t)
	apf.access.Roles = []models.IAMRole{models.RoleAdmin}
	apf.h.Store = f.h.Store
	apf.h.Runtime = f.h.Runtime

	for _, apID := range []string{"ap-overage", "ap-mixed"} {
		ovW := f.get("/api/v1/overview/access-points/" + apID)
		if ovW.Code != http.StatusOK {
			t.Fatalf("overview %s = %d %s", apID, ovW.Code, ovW.Body.String())
		}
		var ov OverviewAccessPoint
		_ = json.Unmarshal(ovW.Body.Bytes(), &ov)
		if !containsSubstring(ov.Notes, WarningCodeBAICOverageBillingTierUnknown) {
			t.Fatalf("expected %s in overview notes for %s, got %v", WarningCodeBAICOverageBillingTierUnknown, apID, ov.Notes)
		}
		qpW := apf.do(http.MethodPost, "/api/v1/access-points/"+apID+"/quota-plan", "")
		if qpW.Code != http.StatusOK {
			t.Fatalf("quota-plan %s = %d %s", apID, qpW.Code, qpW.Body.String())
		}
		var plan AccessPointQuotaPlan
		_ = json.Unmarshal(qpW.Body.Bytes(), &plan)
		if !containsSubstring(plan.Warnings, WarningCodeBAICOverageBillingTierUnknown) {
			t.Fatalf("expected %s in quota-plan warnings for %s, got %v", WarningCodeBAICOverageBillingTierUnknown, apID, plan.Warnings)
		}
	}

	cleanOvW := f.get("/api/v1/overview/access-points/ap-clean")
	var cleanOv OverviewAccessPoint
	_ = json.Unmarshal(cleanOvW.Body.Bytes(), &cleanOv)
	if containsSubstring(cleanOv.Notes, WarningCodeBAICOverageBillingTierUnknown) {
		t.Fatalf("unexpected overage note on ap-clean: %v", cleanOv.Notes)
	}
	cleanQpW := apf.do(http.MethodPost, "/api/v1/access-points/ap-clean/quota-plan", "")
	var cleanPlan AccessPointQuotaPlan
	_ = json.Unmarshal(cleanQpW.Body.Bytes(), &cleanPlan)
	if containsSubstring(cleanPlan.Warnings, WarningCodeBAICOverageBillingTierUnknown) {
		t.Fatalf("unexpected overage warning on ap-clean quota plan: %v", cleanPlan.Warnings)
	}
}
