package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func TestClientHandlerPlanWithGroupPolicyProjection(t *testing.T) {
	f := newAPFixture(t)
	f.h.PublicURL = "https://gateway.internal.example"

	antOps, _ := modelapi.SelectOperations("models.rawPredict", "models.streamRawPredict")
	antSurf := modelapi.Surface{
		ID:         "claude",
		Origin:     f.upstream.URL,
		APIVersion: "v1",
		Project:    "project",
		Location:   "global",
		Protocol:   clientplex.Messages,
		Publisher:  "anthropic",
		Models:     []string{"claude-opus-4-6", "claude-sonnet-4-5"},
		Operations: antOps,
	}
	if rec, err := f.store.Get(context.Background(), "tenant", "model-surface", "claude"); err == nil {
		raw, _ := json.Marshal(ModelConnection{Surface: antSurf, IdentityRef: "host"})
		if _, err := f.store.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: "model-surface", ID: "claude", Spec: raw}, rec.Revision); err != nil {
			t.Fatal(err)
		}
	}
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
		Subjects: AccessPointSubjects{
			Groups: []quotaplex.GroupRef{
				{Source: groupSrc, ID: "interns"},
				{Source: groupSrc, ID: "eng"},
			},
		},
		Models: []AccessPointModel{
			{Name: "claude-opus-4-6", SurfaceRef: "claude", NativeModel: "claude-opus-4-6"},
			{Name: "claude-sonnet-4-5", SurfaceRef: "claude", NativeModel: "claude-sonnet-4-5"},
			{Name: "gemini-2.5-pro", SurfaceRef: "genai", NativeModel: "gemini-2.5-pro"},
			{Name: "gemini-2.5-flash", SurfaceRef: "genai", NativeModel: "gemini-2.5-flash"},
		},
	})
	putAccessPolicy(t, f.store, accesspolicy.Policy{
		ID:            "interns-restrictions",
		Scope:         accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes:        []string{accesspolicy.PlaneModel},
		Mode:          accesspolicy.ModeEnforce,
		DefaultEffect: accesspolicy.EffectAllow,
		Rules: []accesspolicy.Rule{
			{
				ID:       "deny-pro-and-opus",
				Planes:   []string{accesspolicy.PlaneModel},
				Effect:   accesspolicy.EffectDeny,
				Subjects: accesspolicy.SubjectSpec{Groups: []accesspolicy.GroupRef{{Source: groupSrc, ID: "interns"}}},
				Targets:  accesspolicy.TargetSpec{Models: []string{"claude-opus-*", "gemini-2.5-pro"}},
			},
		},
	})

	ch := NewClientHandler(f.store, f.h.Tenant, f.h)

	// Register Antigravity client targeting team-ap (no preset model_id).
	agyReg := clientplex.Registration{
		ID:               "agy-team",
		ProfileID:        "antigravity",
		Mode:             "gateway",
		Protocol:         clientplex.GenAI,
		DestinationRef:   "team-ap",
		PrincipalBinding: "principal:dev",
		AuthMode:         "gateway-key",
		CredentialEnv:    "AGY_LLM_GATEWAY_API_KEY",
		CredentialRef:    "credentials/agy",
	}
	agySpec, _ := json.Marshal(agyReg)
	if _, err := f.store.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: clientplex.Kind, ID: agyReg.ID, Spec: agySpec}, 0); err != nil {
		t.Fatal(err)
	}

	// 1. Empty body still preserves backwards-compatible plan.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/clients/registrations/agy-team/plan", nil)
	req.SetPathValue("id", "agy-team")
	w := httptest.NewRecorder()
	ch.Plan(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("empty body Plan failed: %d %s", w.Code, w.Body.String())
	}

	// 2. Plan for interns projects only gemini-2.5-flash into Antigravity admin_settings.json (omitting gemini-2.5-pro).
	planBody, _ := json.Marshal(ClientPlanRequest{
		Group: &accesspolicy.GroupRef{Source: groupSrc, ID: "interns"},
	})
	req = httptest.NewRequest(http.MethodPost, "/api/v1/clients/registrations/agy-team/plan", strings.NewReader(string(planBody)))
	req.SetPathValue("id", "agy-team")
	w = httptest.NewRecorder()
	ch.Plan(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("group Plan failed: %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "gemini-2.5-flash") || strings.Contains(w.Body.String(), "gemini-2.5-pro") {
		t.Fatalf("unexpected Antigravity group plan artifacts:\n%s", w.Body.String())
	}

	// 3. Claude GatewayServer registration projects policies for [interns, eng], intersecting GatewayServer.Models cleanly.
	f.put("client-destination", "claude-gw-dest", clientplex.Destination{
		ID:           "claude-gw-dest",
		Provider:     "anthropic",
		Endpoint:     "https://gateway.internal.example",
		Protocols:    []string{clientplex.ClaudeApps},
		Availability: "configured",
	})
	gwReg := clientplex.Registration{
		ID:               "claude-gw",
		ProfileID:        "claude-desktop",
		Mode:             "claude-apps-gateway",
		Protocol:         clientplex.ClaudeApps,
		DestinationRef:   "claude-gw-dest",
		PrincipalBinding: "principal:dev",
		AuthMode:         "oidc",
		GatewayServer: &clientplex.GatewayServerSpec{
			PublicURL:        "https://gateway.internal.example",
			ProjectID:        "example-project",
			Location:         "us-east5",
			OIDCIssuer:       "https://idp.example/tenant/v2.0",
			OIDCClientID:     "app-id",
			GroupsClaim:      "groups",
			OIDCScopes:       []string{"openid", "profile", "email"},
			OIDCClientSecret: clientplex.CredentialBinding{Reference: "secrets/oidc", Environment: "OIDC_SECRET"},
			SessionSecret:    clientplex.CredentialBinding{Reference: "secrets/session", Environment: "SESSION_SECRET"},
			PostgresURL:      clientplex.CredentialBinding{Reference: "secrets/postgres", Environment: "POSTGRES_URL"},
			PostgresHost:     "postgres.internal.example",
			AllowedCIDRs:     []string{"10.0.0.0/8"},
			Models: []clientplex.GatewayModel{
				{ID: "claude-opus-4-6", VertexModelID: "claude-opus-4-6@default"},
				{ID: "claude-sonnet-4-5", VertexModelID: "claude-sonnet-4-5@20250929"},
			},
			Policies: []clientplex.GroupModelRule{
				{Groups: []string{"placeholder"}, Models: []string{"claude-sonnet-4-5"}},
			},
			TelemetryURL: "https://otel.internal.example:4318",
		},
	}
	gwSpec, _ := json.Marshal(gwReg)
	if _, err := f.store.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: clientplex.Kind, ID: gwReg.ID, Spec: gwSpec}, 0); err != nil {
		t.Fatal(err)
	}
	gwBody, _ := json.Marshal(ClientPlanRequest{
		AccessPointID: "team-ap",
		Groups: []accesspolicy.GroupRef{
			{Source: groupSrc, ID: "interns"},
			{Source: groupSrc, ID: "eng"},
		},
		Desktop: true,
	})
	req = httptest.NewRequest(http.MethodPost, "/api/v1/clients/registrations/claude-gw/plan", strings.NewReader(string(gwBody)))
	req.SetPathValue("id", "claude-gw")
	w = httptest.NewRecorder()
	ch.Plan(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GatewayServer group Plan failed: %d %s", w.Code, w.Body.String())
	}
	resp := w.Body.String()
	if strings.Contains(resp, `"placeholder"`) {
		t.Fatalf("expected GatewayServer policies to replace placeholder rule:\n%s", resp)
	}
	if !strings.Contains(resp, "interns") || !strings.Contains(resp, "eng") || !strings.Contains(resp, "claude-opus-4-6") {
		t.Fatalf("expected projected interns + eng rules in GatewayServer plan:\n%s", resp)
	}

	// 4. Pinned model_id denied for group fails closed with 409 CLIENT_PLAN_UNAVAILABLE.
	pinnedReg := clientplex.Registration{
		ID:               "agy-opus",
		ProfileID:        "claude-code",
		Mode:             "gateway",
		Protocol:         clientplex.Messages,
		DestinationRef:   "team-ap",
		PrincipalBinding: "principal:dev",
		ModelID:          "claude-opus-4-6",
		AuthMode:         "token-helper",
		TokenHelper:      &clientplex.TokenHelper{Command: "/usr/local/bin/aiplex", Args: []string{"auth", "print-token"}},
	}
	pinnedSpec, _ := json.Marshal(pinnedReg)
	if _, err := f.store.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: clientplex.Kind, ID: pinnedReg.ID, Spec: pinnedSpec}, 0); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/v1/clients/registrations/agy-opus/plan", strings.NewReader(string(planBody)))
	req.SetPathValue("id", "agy-opus")
	w = httptest.NewRecorder()
	ch.Plan(w, req)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "denied") {
		t.Fatalf("expected 409 for denied pinned model_id, got %d %s", w.Code, w.Body.String())
	}
}
