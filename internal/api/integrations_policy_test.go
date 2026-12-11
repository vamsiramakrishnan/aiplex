package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func TestRenderMDMProjectsGroupPolicies(t *testing.T) {
	f := newAPFixture(t)
	genaiOps, _ := modelapi.SelectOperations("models.generateContent", "models.streamGenerateContent")
	if rec, err := f.store.Get(context.Background(), "tenant", "model-surface", "genai"); err == nil {
		raw, _ := json.Marshal(ModelConnection{
			Surface: modelapi.Surface{
				ID:         "genai",
				Origin:     f.upstream.URL,
				APIVersion: "v1",
				Project:    "project",
				Location:   "global",
				Protocol:   clientplex.GenAI,
				Publisher:  "google",
				Models:     []string{"gemini-2.5-pro", "gemini-2.5-flash"},
				Operations: genaiOps,
			},
			IdentityRef: "host",
		})
		if _, err := f.store.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: "model-surface", ID: "genai", Spec: raw}, rec.Revision); err != nil {
			t.Fatal(err)
		}
	}

	groupSrc := auth.MembershipSource(apIssuer, "people")
	f.put(AccessPointKind, "team-ap", AccessPoint{
		ID:          "team-ap",
		CallerKinds: []string{CallerUser},
		Subjects:    AccessPointSubjects{Groups: []quotaplex.GroupRef{{Source: groupSrc, ID: "interns"}}},
		Models: []AccessPointModel{
			{Name: "gemini-2.5-pro", SurfaceRef: "genai", NativeModel: "gemini-2.5-pro"},
			{Name: "gemini-2.5-flash", SurfaceRef: "genai", NativeModel: "gemini-2.5-flash"},
		},
	})
	putAccessPolicy(t, f.store, accesspolicy.Policy{
		ID:            "interns-no-pro",
		Scope:         accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes:        []string{accesspolicy.PlaneModel},
		Mode:          accesspolicy.ModeEnforce,
		DefaultEffect: accesspolicy.EffectAllow,
		Rules: []accesspolicy.Rule{
			{
				ID:       "deny-pro",
				Planes:   []string{accesspolicy.PlaneModel},
				Effect:   accesspolicy.EffectDeny,
				Subjects: accesspolicy.SubjectSpec{Groups: []accesspolicy.GroupRef{{Source: groupSrc, ID: "interns"}}},
				Targets:  accesspolicy.TargetSpec{Models: []string{"gemini-2.5-pro"}},
			},
		},
	})

	ih := &IntegrationsHandler{
		PublicURL: "https://aiplex.example.com",
		Tenant:    f.h.Tenant,
		ProjectAccessPoint: func(ctx context.Context, tenant, apID string, group accesspolicy.GroupRef) (accesspolicy.GroupProjection, error) {
			return f.h.ProjectAccessPointForGroup(ctx, tenant, apID, group, time.Now().UTC())
		},
	}

	// 1. Project for interns -> admin_settings.json models.list has only gemini-2.5-flash; Branchyard allow=[gemini-2.5-flash].
	body := `{"access_point_id":"team-ap","mdm_target":"jamf","os":"macos","clients":["antigravity","branchyard"],"group":"interns","group_source":"` + groupSrc + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/integrations/mdm/render", bytes.NewBufferString(body))
	w := httptest.NewRecorder()
	ih.RenderMDM(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("RenderMDM with group failed: %d %s", w.Code, w.Body.String())
	}
	out := w.Body.String()
	if !strings.Contains(out, "gemini-2.5-flash") || strings.Contains(out, "gemini-2.5-pro") {
		t.Fatalf("unexpected RenderMDM projected bundle:\n%s", out)
	}
	if !strings.Contains(out, `allow = [\"gemini-2.5-flash\"]`) {
		t.Fatalf("expected Branchyard concrete allowlist in MDM output:\n%s", out)
	}

	// 2. Denied explicit default_model fails closed with 400 INVALID_MDM_REQUEST.
	deniedBody := `{"access_point_id":"team-ap","mdm_target":"jamf","os":"macos","clients":["antigravity"],"group":"interns","group_source":"` + groupSrc + `","default_model":"gemini-2.5-pro"}`
	w = httptest.NewRecorder()
	ih.RenderMDM(w, httptest.NewRequest(http.MethodPost, "/api/v1/integrations/mdm/render", bytes.NewBufferString(deniedBody)))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "denied") {
		t.Fatalf("expected 400 rejecting denied default_model, got %d %s", w.Code, w.Body.String())
	}

	// 3. Missing ProjectAccessPoint callback fails closed with 503 ACCESS_POLICY_UNAVAILABLE.
	unwired := &IntegrationsHandler{PublicURL: "https://aiplex.example.com", Tenant: f.h.Tenant}
	w = httptest.NewRecorder()
	unwired.RenderMDM(w, httptest.NewRequest(http.MethodPost, "/api/v1/integrations/mdm/render", bytes.NewBufferString(body)))
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "ACCESS_POLICY_UNAVAILABLE") {
		t.Fatalf("expected 503 ACCESS_POLICY_UNAVAILABLE, got %d %s", w.Code, w.Body.String())
	}
}

func TestRenderMDMModelTiersFlashLitePolicyCheck(t *testing.T) {
	f := newAPFixture(t)
	groupSrc := auth.MembershipSource(apIssuer, "people")
	genaiOps, _ := modelapi.SelectOperations("models.generateContent", "models.streamGenerateContent")
	if rec, err := f.store.Get(context.Background(), "tenant", "model-surface", "genai"); err == nil {
		raw, _ := json.Marshal(ModelConnection{
			Surface: modelapi.Surface{
				ID:         "genai",
				Origin:     f.upstream.URL,
				APIVersion: "v1",
				Project:    "project",
				Location:   "global",
				Protocol:   clientplex.GenAI,
				Publisher:  "google",
				Models:     []string{"gemini-2.5-pro", "gemini-2.5-flash-lite"},
				Operations: genaiOps,
			},
			IdentityRef: "host",
		})
		if _, err := f.store.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: "model-surface", ID: "genai", Spec: raw}, rec.Revision); err != nil {
			t.Fatal(err)
		}
	}
	f.put(AccessPointKind, "team-ap", AccessPoint{
		ID:          "team-ap",
		CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{
			{Name: "gemini-2.5-pro", SurfaceRef: "genai", NativeModel: "gemini-2.5-pro"},
			{Name: "gemini-2.5-flash-lite", SurfaceRef: "genai", NativeModel: "gemini-2.5-flash-lite"},
		},
	})
	putAccessPolicy(t, f.store, accesspolicy.Policy{
		ID:            "interns-no-flash-lite",
		Scope:         accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes:        []string{accesspolicy.PlaneModel},
		Mode:          accesspolicy.ModeEnforce,
		DefaultEffect: accesspolicy.EffectAllow,
		Rules: []accesspolicy.Rule{
			{
				ID:       "deny-flash-lite",
				Planes:   []string{accesspolicy.PlaneModel},
				Effect:   accesspolicy.EffectDeny,
				Subjects: accesspolicy.SubjectSpec{Groups: []accesspolicy.GroupRef{{Source: groupSrc, ID: "interns"}}},
				Targets:  accesspolicy.TargetSpec{Models: []string{"gemini-2.5-flash-lite"}},
			},
		},
	})

	ih := &IntegrationsHandler{
		PublicURL: "https://aiplex.example.com",
		Tenant:    f.h.Tenant,
		ProjectAccessPoint: func(ctx context.Context, tenant, apID string, group accesspolicy.GroupRef) (accesspolicy.GroupProjection, error) {
			return f.h.ProjectAccessPointForGroup(ctx, tenant, apID, group, time.Now().UTC())
		},
	}

	// Pinned flash_lite denied by group AccessPolicy -> fail closed 400 INVALID_MDM_REQUEST.
	denied := `{"access_point_id":"team-ap","mdm_target":"jamf","os":"macos","clients":["antigravity"],"group":"interns","group_source":"` + groupSrc + `","model_tiers":{"flash_lite":"gemini-2.5-flash-lite"}}`
	w := httptest.NewRecorder()
	ih.RenderMDM(w, httptest.NewRequest(http.MethodPost, "/api/v1/integrations/mdm/render", bytes.NewBufferString(denied)))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "INVALID_MDM_REQUEST") || !strings.Contains(w.Body.String(), "flash_lite") {
		t.Fatalf("expected 400 INVALID_MDM_REQUEST rejecting denied flash_lite, got %d %s", w.Code, w.Body.String())
	}

	// Whitespace-only flash_lite also fails closed 400.
	ws := `{"access_point_id":"team-ap","mdm_target":"jamf","os":"macos","clients":["antigravity"],"group":"interns","group_source":"` + groupSrc + `","model_tiers":{"flash_lite":"   "}}`
	w = httptest.NewRecorder()
	ih.RenderMDM(w, httptest.NewRequest(http.MethodPost, "/api/v1/integrations/mdm/render", bytes.NewBufferString(ws)))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting whitespace flash_lite, got %d %s", w.Code, w.Body.String())
	}

	// Allowed group renders pinned flash_lite into admin-settings tiers.
	allowed := `{"access_point_id":"team-ap","mdm_target":"jamf","os":"macos","clients":["antigravity"],"group":"staff","group_source":"` + groupSrc + `","model_tiers":{"flash_lite":"gemini-2.5-flash-lite"}}`
	w = httptest.NewRecorder()
	ih.RenderMDM(w, httptest.NewRequest(http.MethodPost, "/api/v1/integrations/mdm/render", bytes.NewBufferString(allowed)))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "gemini-2.5-flash-lite") || !strings.Contains(w.Body.String(), "flashLite") {
		t.Fatalf("expected 200 with pinned flash_lite for allowed group, got %d %s", w.Code, w.Body.String())
	}
}

func TestRenderMDMDynamicDiscoveryAndPinnedFastTierEnforcement(t *testing.T) {
	f := newAPFixture(t)
	genaiOps, _ := modelapi.SelectOperations("models.generateContent", "models.streamGenerateContent")
	if rec, err := f.store.Get(context.Background(), "tenant", "model-surface", "genai"); err == nil {
		raw, _ := json.Marshal(ModelConnection{
			Surface: modelapi.Surface{
				ID:         "genai",
				Origin:     f.upstream.URL,
				APIVersion: "v1",
				Project:    "project",
				Location:   "global",
				Protocol:   clientplex.GenAI,
				Publisher:  "google",
				Models:     []string{"gemini-2.5-pro", "gemini-2.5-flash", "gemini-2.5-flash-lite"},
				Operations: genaiOps,
			},
			IdentityRef: "host",
		})
		if _, err := f.store.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: "model-surface", ID: "genai", Spec: raw}, rec.Revision); err != nil {
			t.Fatal(err)
		}
	}

	groupSrc := auth.MembershipSource(apIssuer, "people")
	f.put(AccessPointKind, "team-ap", AccessPoint{
		ID:          "team-ap",
		CallerKinds: []string{CallerUser},
		Subjects:    AccessPointSubjects{Groups: []quotaplex.GroupRef{{Source: groupSrc, ID: "interns"}}},
		Models: []AccessPointModel{
			{Name: "gemini-2.5-pro", SurfaceRef: "genai", NativeModel: "gemini-2.5-pro"},
			{Name: "gemini-2.5-flash", SurfaceRef: "genai", NativeModel: "gemini-2.5-flash"},
			{Name: "gemini-2.5-flash-lite", SurfaceRef: "genai", NativeModel: "gemini-2.5-flash-lite"},
		},
	})
	// Policy denies gemini-2.5-pro and allows flash + flash-lite for interns.
	putAccessPolicy(t, f.store, accesspolicy.Policy{
		ID:            "interns-no-pro",
		Scope:         accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes:        []string{accesspolicy.PlaneModel},
		Mode:          accesspolicy.ModeEnforce,
		DefaultEffect: accesspolicy.EffectAllow,
		Rules: []accesspolicy.Rule{
			{
				ID:       "deny-pro",
				Planes:   []string{accesspolicy.PlaneModel},
				Effect:   accesspolicy.EffectDeny,
				Subjects: accesspolicy.SubjectSpec{Groups: []accesspolicy.GroupRef{{Source: groupSrc, ID: "interns"}}},
				Targets:  accesspolicy.TargetSpec{Models: []string{"gemini-2.5-pro"}},
			},
		},
	})

	ih := &IntegrationsHandler{
		PublicURL: "https://aiplex.example.com",
		Tenant:    f.h.Tenant,
		ProjectAccessPoint: func(ctx context.Context, tenant, apID string, group accesspolicy.GroupRef) (accesspolicy.GroupProjection, error) {
			return f.h.ProjectAccessPointForGroup(ctx, tenant, apID, group, time.Now().UTC())
		},
	}

	// 1. Dynamic discovery succeeds when pinned Flash-Lite model is permitted, and suppresses models.list.
	okBody := `{"access_point_id":"team-ap","mdm_target":"files","os":"macos","clients":["antigravity","branchyard"],"group":"interns","group_source":"` + groupSrc + `","model_discovery":"dynamic","default_model":"gemini-2.5-flash","pinned_client_models":["gemini-2.5-flash-lite"]}`
	w := httptest.NewRecorder()
	ih.RenderMDM(w, httptest.NewRequest(http.MethodPost, "/api/v1/integrations/mdm/render", bytes.NewBufferString(okBody)))
	if w.Code != http.StatusOK {
		t.Fatalf("RenderMDM dynamic failed: %d %s", w.Code, w.Body.String())
	}
	var bundle struct {
		Artifacts []struct {
			Path    string `json:"path"`
			Content string `json:"content"`
		} `json:"artifacts"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &bundle); err != nil {
		t.Fatal(err)
	}
	for _, a := range bundle.Artifacts {
		if a.Path == "managed/antigravity-admin-settings.json" {
			var cfg map[string]any
			if err := json.Unmarshal([]byte(a.Content), &cfg); err != nil {
				t.Fatal(err)
			}
			modelsCfg, _ := cfg["models"].(map[string]any)
			if _, hasList := modelsCfg["list"]; hasList {
				t.Fatalf("dynamic mode must suppress models.list, got %s", a.Content)
			}
			if modelsCfg["defaultModelId"] != "gemini-2.5-flash" {
				t.Fatalf("expected defaultModelId=gemini-2.5-flash, got %s", a.Content)
			}
		}
		if a.Path == "managed/branchyard-aiplex.toml" && !strings.Contains(a.Content, "gemini-2.5-flash-lite") {
			t.Fatalf("expected Branchyard allowlist to keep projected models, got %s", a.Content)
		}
	}

	// 2. Denied or missing pinned_client_models fails closed with 400 PINNED_MODEL_DENIED.
	deniedPinned := `{"access_point_id":"team-ap","mdm_target":"files","os":"macos","clients":["antigravity"],"group":"interns","group_source":"` + groupSrc + `","model_discovery":"dynamic","pinned_client_models":["gemini-2.5-pro"]}`
	w = httptest.NewRecorder()
	ih.RenderMDM(w, httptest.NewRequest(http.MethodPost, "/api/v1/integrations/mdm/render", bytes.NewBufferString(deniedPinned)))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "PINNED_MODEL_DENIED") {
		t.Fatalf("expected 400 PINNED_MODEL_DENIED, got %d %s", w.Code, w.Body.String())
	}

	// 3. Restricted caller discovers gemini-2.5-flash-lite via /v1beta/models and can call it without 403.
	f.as(apUser("intern-1", "interns"), "llm:surface:genai:models.generateContent", "llm:model:gemini-2.5-flash", "llm:model:gemini-2.5-flash-lite", "llm:model:gemini-2.5-pro")
	wList := f.do(http.MethodGet, "/ap/team-ap/v1beta/models", "")
	if wList.Code != http.StatusOK || !strings.Contains(wList.Body.String(), `"models/gemini-2.5-flash-lite"`) || strings.Contains(wList.Body.String(), `"models/gemini-2.5-pro"`) {
		t.Fatalf("unexpected restricted caller /v1beta/models: %d %s", wList.Code, wList.Body.String())
	}
	wCall := f.do(http.MethodPost, "/ap/team-ap/v1beta/models/gemini-2.5-flash-lite:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	if wCall.Code != http.StatusOK {
		t.Fatalf("expected pinned flash-lite call to succeed for restricted caller, got %d %s", wCall.Code, wCall.Body.String())
	}
}
