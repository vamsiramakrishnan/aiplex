package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// The wires that a model is served on decide which clients it is offered to,
// and not the protocol of the surface: backends can share the image wire alone.
func TestConnectClientProtocols(t *testing.T) {
	for _, test := range []struct{ wires, want []string }{
		{[]string{WireOpenAIResponses, WireOpenAIImages}, []string{clientplex.Responses, WireOpenAIImages}},
		{[]string{WireOpenAIImages}, []string{WireOpenAIImages}},
		{[]string{WireOpenAIChat, WireAnthropic}, []string{clientplex.OpenAIChat, clientplex.Messages}},
		{[]string{WireGeminiLive}, []string{clientplex.GenAI}},
		{[]string{WireGenAI, WireBusinessAICode}, []string{clientplex.GenAI, modelapi.ProtocolBusinessAICode}},
		// Gemini's wire is what Cloud Code shares with a Gemini surface. On its
		// own, it is set up as Cloud Code.
		{[]string{WireGenAI}, []string{clientplex.GenAI}},
		{[]string{WireGenAI, WireCloudCodePA}, []string{clientplex.CloudCodePA}},
		{nil, nil},
	} {
		if got := connectClientProtocols(test.wires); !slices.Equal(got, test.want) {
			t.Errorf("%v: %v, want %v", test.wires, got, test.want)
		}
	}
}

// A client is offered a model on the protocols that the access point serves it
// on. A bridge adds one, and a model with several backends has those that they
// share.
func TestOverviewConnectOffersBridgedModels(t *testing.T) {
	f := newAPFixture(t)
	claude := routing.Backend{SurfaceRef: "claude", NativeModel: "claude-opus-4-6"}
	bridged := routing.Backend{SurfaceRef: "chat", NativeModel: "chat-model", Bridge: "anthropic-to-openai-chat"}
	for id, model := range map[string]AccessPointModel{
		"gemini-wire": {Name: "m", SurfaceRef: "claude", NativeModel: "claude-opus-4-6", Bridge: "genai-to-anthropic"},
		"chat-wire":   {Name: "m", SurfaceRef: "claude", NativeModel: "claude-opus-4-6", Bridge: "openai-chat-to-anthropic"},
		"routed":      {Name: "m", Backends: []routing.Backend{bridged, claude}},
	} {
		f.put(AccessPointKind, id, AccessPoint{ID: id, CallerKinds: []string{CallerUser}, Models: []AccessPointModel{model}})
	}
	oh := NewOverviewHandler(f.h, usageledger.NewMemoryStore(), f.store, nil)
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := context.WithValue(r.Context(), keyWIFIdentity, f.identity)
			next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, keyWIFAccess, f.access)))
		})
	})
	router.Route("/api/v1", func(r chi.Router) { oh.Mount(r) })
	f.router = router
	f.as(apUser("carol", "admins"))
	for _, test := range []struct {
		ap, client string
		want       int
	}{
		{"gemini-wire", "antigravity", 200}, {"gemini-wire", "claude-code", 200}, {"gemini-wire", "codex", 422},
		{"chat-wire", "antigravity", 200}, {"chat-wire", "gemini-cli", 422},
		{"routed", "claude-code", 200}, {"routed", "codex", 422},
	} {
		w := f.do(http.MethodGet, "/api/v1/overview/access-points/"+test.ap+"/connect?client="+test.client, "")
		if w.Code != test.want || w.Code == 200 && (!strings.Contains(w.Body.String(), "Rendered by ClientPlex")) {
			t.Errorf("%s for %s: %d, want %d: %s", test.ap, test.client, w.Code, test.want, w.Body.String())
		}
	}
	// The chat protocol of the first backend is not one that both share.
	if w := f.do(http.MethodGet, "/api/v1/overview/access-points/routed/connect?client=codex", ""); strings.Contains(w.Body.String(), clientplex.OpenAIChat) {
		t.Errorf("routed: %s", w.Body.String())
	}
}

func TestOverviewConnectAccessPolicyFilteringAndPreview(t *testing.T) {
	f := newAPFixture(t)

	// Expose two Claude models and one Gemini model on "claude" and "genai" surfaces.
	claudeOps, _ := modelapi.SelectOperations("models.rawPredict", "models.streamRawPredict")
	claudeSurf := modelapi.Surface{
		ID:         "claude",
		Origin:     f.upstream.URL,
		APIVersion: "v1",
		Project:    "project",
		Location:   "global",
		Protocol:   clientplex.Messages,
		Publisher:  "anthropic",
		Models:     []string{"claude-opus-4-6", "claude-sonnet-4-5"},
		Operations: claudeOps,
	}
	if rec, err := f.store.Get(context.Background(), "tenant", "model-surface", "claude"); err == nil {
		raw, _ := json.Marshal(ModelConnection{Surface: claudeSurf, IdentityRef: "host"})
		if _, err := f.store.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: "model-surface", ID: "claude", Spec: raw}, rec.Revision); err != nil {
			t.Fatal(err)
		}
	}

	groupSrc := auth.MembershipSource(apIssuer, "people")
	f.put(AccessPointKind, "team-ide", AccessPoint{
		ID:          "team-ide",
		DisplayName: "IDE Access Point",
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
			{Name: "chat-model", SurfaceRef: "chat", NativeModel: "chat-model"},
		},
	})

	putAccessPolicy(t, f.store, accesspolicy.Policy{
		ID:            "interns-no-opus",
		Scope:         accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes:        []string{accesspolicy.PlaneModel},
		Mode:          accesspolicy.ModeEnforce,
		DefaultEffect: accesspolicy.EffectAllow,
		Rules: []accesspolicy.Rule{
			{
				ID:     "deny-opus-and-gemini",
				Planes: []string{accesspolicy.PlaneModel},
				Effect: accesspolicy.EffectDeny,
				Subjects: accesspolicy.SubjectSpec{
					Groups: []accesspolicy.GroupRef{{Source: groupSrc, ID: "interns"}},
				},
				Targets: accesspolicy.TargetSpec{
					Models: []string{"claude-opus-*", "gemini-*"},
				},
				Message: "restricted for interns",
			},
		},
	})

	oh := NewOverviewHandler(f.h, usageledger.NewMemoryStore(), f.store, nil)
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := context.WithValue(r.Context(), keyRequestID, "req-connect-policy")
			if f.identity != nil {
				ctx = context.WithValue(ctx, keyWIFIdentity, f.identity)
				ctx = context.WithValue(ctx, keyWIFAccess, f.access)
			}
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	})
	router.Route("/api/v1", func(r chi.Router) {
		oh.Mount(r)
	})
	f.router = router

	intern := apUser("alice", "interns")
	eng := apUser("bob", "eng")
	op := apUser("carol", "admins")

	setRestricted := func(u *models.WIFIdentity) {
		f.identity = u
		f.access = &models.ResolvedAccess{Identity: *u, Scopes: []string{"model:infer"}}
	}

	// 1. Restricted intern sees only claude-sonnet-4-5 in claude-code connect output & snippets.
	setRestricted(intern)
	w := f.do(http.MethodGet, "/api/v1/overview/access-points/team-ide/connect?client=claude-code", "")
	if w.Code != http.StatusOK {
		t.Fatalf("intern claude-code connect = %d: %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, "claude-sonnet-4-5") {
		t.Fatalf("expected claude-sonnet-4-5 in intern connect output:\n%s", body)
	}
	if strings.Contains(body, "claude-opus-4-6") || strings.Contains(body, "gemini-2.5-pro") {
		t.Fatalf("expected denied models to be omitted from intern claude-code connect:\n%s", body)
	}

	// 2. Restricted intern with antigravity client also filters denied models from models & snippets.
	w = f.do(http.MethodGet, "/api/v1/overview/access-points/team-ide/connect?client=antigravity", "")
	if w.Code != http.StatusOK {
		t.Fatalf("intern antigravity connect = %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "chat-model") {
		t.Fatalf("expected chat-model in intern antigravity connect:\n%s", w.Body.String())
	}
	if strings.Contains(w.Body.String(), "gemini-2.5-pro") || strings.Contains(w.Body.String(), "claude-opus-4-6") {
		t.Fatalf("expected denied models omitted from antigravity connect:\n%s", w.Body.String())
	}

	// 3. Restricted engineer sees all 3 models.
	setRestricted(eng)
	w = f.do(http.MethodGet, "/api/v1/overview/access-points/team-ide/connect?client=claude-code", "")
	if w.Code != http.StatusOK {
		t.Fatalf("eng connect = %d: %s", w.Code, w.Body.String())
	}
	for _, want := range []string{"claude-opus-4-6", "claude-sonnet-4-5", "gemini-2.5-pro"} {
		if !strings.Contains(w.Body.String(), want) {
			t.Fatalf("eng connect missing %q:\n%s", want, w.Body.String())
		}
	}

	// 4. Restricted caller passing ?group= is rejected with 403 FORBIDDEN.
	w = f.do(http.MethodGet, "/api/v1/overview/access-points/team-ide/connect?group=interns", "")
	if w.Code != http.StatusForbidden {
		t.Fatalf("restricted ?group= got %d, want 403: %s", w.Code, w.Body.String())
	}

	// 5. Operator passing ?group=interns&group_source=... previews intern's filtered models.
	f.as(op)
	q := url.Values{}
	q.Set("client", "claude-code")
	q.Set("group", "interns")
	q.Set("group_source", groupSrc)
	w = f.do(http.MethodGet, "/api/v1/overview/access-points/team-ide/connect?"+q.Encode(), "")
	if w.Code != http.StatusOK {
		t.Fatalf("operator ?group=interns connect = %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "claude-sonnet-4-5") || strings.Contains(w.Body.String(), "claude-opus-4-6") {
		t.Fatalf("operator ?group=interns preview mismatch:\n%s", w.Body.String())
	}

	// 6. Unfiltered operator still sees all models.
	w = f.do(http.MethodGet, "/api/v1/overview/access-points/team-ide/connect?client=claude-code", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "claude-opus-4-6") {
		t.Fatalf("operator unfiltered connect should include all models: %d %s", w.Code, w.Body.String())
	}

	// 7. Fail closed when policy store contains invalid stored policy data.
	if _, err := f.store.Put(context.Background(), resources.Record{
		TenantID: "tenant",
		Kind:     AccessPolicyKind,
		ID:       "corrupted-policy",
		Spec:     []byte(`{"id":"corrupted-policy","scope":{"kind":"tenant"},"mode":"invalid-mode"}`),
	}, 0); err != nil {
		t.Fatal(err)
	}
	setRestricted(intern)
	w = f.do(http.MethodGet, "/api/v1/overview/access-points/team-ide/connect?client=claude-code", "")
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("corrupted policy store got %d, want 503: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "ACCESS_POLICY_UNAVAILABLE") {
		t.Fatalf("expected ACCESS_POLICY_UNAVAILABLE code, got %s", w.Body.String())
	}
}
