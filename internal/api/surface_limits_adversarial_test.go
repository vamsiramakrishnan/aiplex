package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/deploy"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

type adversarialAPEnv struct {
	t        *testing.T
	h        *ConnectedHandler
	store    resources.Store
	router   *chi.Mux
	upstream *httptest.Server

	mu    sync.Mutex
	calls []upstreamCall
}

func newAdversarialAPEnv(t *testing.T) *adversarialAPEnv {
	t.Helper()
	env := &adversarialAPEnv{t: t}
	env.upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		env.mu.Lock()
		env.calls = append(env.calls, upstreamCall{
			Path:          r.URL.Path,
			Query:         r.URL.RawQuery,
			Body:          string(body),
			Authorization: r.Header.Get("Authorization"),
			ContentType:   r.Header.Get("Content-Type"),
			ContentLength: r.ContentLength,
		})
		env.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, ":generateContent"):
			_, _ = io.WriteString(w, `{"response":{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"ok"}]}}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":1,"totalTokenCount":3}}}`)
		case strings.HasSuffix(r.URL.Path, ":rawPredict") || r.URL.Path == "/v1/messages":
			_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":2}}`)
		default:
			_, _ = io.WriteString(w, `{"id":"chatcmpl-1","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`)
		}
	}))
	t.Cleanup(env.upstream.Close)

	t.Setenv("COHESION_HOST_CREDENTIAL", "test-only-host-token")
	env.store = resources.NewMemoryStore()
	runtime, err := connections.New(connections.Config{
		Network: endpointpolicy.Config{AllowedOrigins: []string{env.upstream.URL}, AllowLoopback: true},
		Identities: []connections.Identity{{
			ID:             "host",
			TenantID:       "tenant",
			Type:           "bearer-env",
			TokenEnv:       "COHESION_HOST_CREDENTIAL",
			AllowedOrigins: []string{env.upstream.URL},
		}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	env.h = NewConnectedHandler(env.store, runtime, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
	installProviderCredentials(t, env.h)

	id := apUser("alice", "platform-eng")
	access := &models.ResolvedAccess{
		Identity: *id,
		Roles:    []models.IAMRole{models.RoleAdmin},
		Scopes: []string{
			"aiplex:tenant:tenant",
			"llm:model:*",
			"llm:surface:*",
		},
	}

	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := context.WithValue(r.Context(), keyRequestID, "req-adv-1")
			ctx = context.WithValue(ctx, keyWIFIdentity, id)
			ctx = context.WithValue(ctx, keyWIFAccess, access)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	})
	env.h.MountAccessPointEndpoints(router)
	router.Route("/api/v1", func(r chi.Router) {
		env.h.MountAccessPoints(r)
		r.Route("/llm/surfaces", func(r chi.Router) {
			h := env.h.Resources("model-surface")
			r.Get("/", h)
			r.Get("/{id}", h)
			r.Put("/{id}", h)
			r.Delete("/{id}", h)
		})
		r.Handle("/llm/gateway/{id}/*", http.HandlerFunc(env.h.ClientGateway))
		r.Handle("/llm/native/{id}/*", http.HandlerFunc(env.h.NativeModel))
	})
	env.router = router
	return env
}

func (e *adversarialAPEnv) putResource(kind, id string, spec any) {
	e.t.Helper()
	raw, err := json.Marshal(spec)
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.store.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: kind, ID: id, Spec: raw}, 0); err != nil {
		e.t.Fatal(err)
	}
}

func (e *adversarialAPEnv) do(method, path, body string, headers ...string) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec
}

func (e *adversarialAPEnv) resetCalls() {
	e.mu.Lock()
	e.calls = nil
	e.mu.Unlock()
}

func (e *adversarialAPEnv) callCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.calls)
}

// TestRepro_SurfaceLimitsMaxBodyBytesAboveDefaultRejectedAt8MiB verifies S1-2:
// when Surface.Limits.MaxBodyBytes is configured to 12 MiB (valid up to
// MaxMaxBodyBytes = 256 MiB) while MaxModelBodyBytes is at its default 8 MiB,
// a 9 MiB request succeeds across AccessPointModel, AccessPointBusinessAICode,
// ClientGateway, and NativeModel, while an unconfigured surface still enforces
// the 8 MiB default.
func TestRepro_SurfaceLimitsMaxBodyBytesAboveDefaultRejectedAt8MiB(t *testing.T) {
	env := newAdversarialAPEnv(t)

	baicOps, err := modelapi.SelectOperations(modelapi.BusinessAICodeGenerateOperation)
	if err != nil {
		t.Fatal(err)
	}
	baicSurface := modelapi.Surface{
		ID:         "baic-12m",
		Protocol:   modelapi.ProtocolBusinessAICode,
		Origin:     env.upstream.URL,
		APIVersion: "v1beta",
		Project:    "ge-prod",
		Location:   "global",
		Models:     []string{"gemini-2.5-pro"},
		Operations: baicOps,
		BusinessAICode: &modelapi.BusinessAICodeConfig{
			UserTier: "gcp-ge-plus-tier",
		},
		Limits: &modelapi.SurfaceLimits{MaxBodyBytes: 12 << 20},
	}
	env.putResource("model-surface", baicSurface.ID, ModelConnection{Surface: baicSurface, IdentityRef: "host"})

	baicDefault := baicSurface
	baicDefault.ID = "baic-default-8m"
	baicDefault.Limits = nil
	env.putResource("model-surface", baicDefault.ID, ModelConnection{Surface: baicDefault, IdentityRef: "host"})

	oaiOps, err := modelapi.SelectProviderOperations(modelapi.ProviderOpenAI, "openai.v1.chat-completions")
	if err != nil {
		t.Fatal(err)
	}
	oaiSurface := modelapi.Surface{
		ID:         "oai-12m",
		Protocol:   modelapi.ProtocolOpenAIChat,
		Origin:     env.upstream.URL,
		Models:     []string{"gpt-4o"},
		Operations: oaiOps,
		Provider:   &modelapi.Provider{ID: modelapi.ProviderOpenAI},
		Limits:     &modelapi.SurfaceLimits{MaxBodyBytes: 12 << 20},
	}
	env.putResource("model-surface", oaiSurface.ID, ModelConnection{Surface: oaiSurface, IdentityRef: "host"})

	oaiDefault := oaiSurface
	oaiDefault.ID = "oai-default-8m"
	oaiDefault.Models = []string{"gpt-4o-mini"}
	oaiDefault.Limits = nil
	env.putResource("model-surface", oaiDefault.ID, ModelConnection{Surface: oaiDefault, IdentityRef: "host"})

	env.putResource(AccessPointKind, "ap-12m", AccessPoint{
		ID:          "ap-12m",
		CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{
			{Name: "gemini-2.5-pro", SurfaceRef: "baic-12m", NativeModel: "gemini-2.5-pro"},
			{Name: "gpt-4o", SurfaceRef: "oai-12m", NativeModel: "gpt-4o"},
			{Name: "gpt-4o-mini", SurfaceRef: "oai-default-8m", NativeModel: "gpt-4o-mini"},
		},
	})

	nineMiBText := strings.Repeat("x", 9<<20)
	chatBody := `{"model":"gpt-4o","messages":[{"role":"user","content":"` + nineMiBText + `"}]}`
	chatDefaultBody := `{"model":"gpt-4o-mini","messages":[{"role":"user","content":"` + nineMiBText + `"}]}`
	baicBody := `{"aicode":{"experience":"gemini-2.5-pro"},"entitlement":{"userTier":"gcp-ge-plus-tier"},"contents":[{"role":"user","parts":[{"text":"` + nineMiBText + `"}]}]}`
	genaiBody := `{"contents":[{"role":"user","parts":[{"text":"` + nineMiBText + `"}]}]}`

	var failures []string

	if rec := env.do(http.MethodPost, "/ap/ap-12m/v1/chat/completions", chatBody); rec.Code != http.StatusOK {
		failures = append(failures, fmt.Sprintf("AccessPointModel(OpenAIChat): got HTTP %d (%s), want 200", rec.Code, strings.TrimSpace(rec.Body.String())))
	}
	if rec := env.do(http.MethodPost, "/ap/ap-12m/v1beta/projects/ge-prod/locations/global:generateContent", baicBody); rec.Code != http.StatusOK {
		failures = append(failures, fmt.Sprintf("AccessPointBusinessAICode: got HTTP %d (%s), want 200", rec.Code, strings.TrimSpace(rec.Body.String())))
	}
	if rec := env.do(http.MethodPost, "/api/v1/llm/gateway/baic-12m/v1beta/models/gemini-2.5-pro:generateContent", genaiBody); rec.Code != http.StatusOK {
		failures = append(failures, fmt.Sprintf("ClientGateway(GenAI->BAIC): got HTTP %d (%s), want 200", rec.Code, strings.TrimSpace(rec.Body.String())))
	}

	// Simulate cmd/aiplex-api/server.go:358-360 wrapping native invocations with max(EffectiveMaxModelBodyBytes, MaxMaxBodyBytes).
	serverWrapped := MaxBody(max(env.h.maxModelBodyBytes(), modelapi.MaxMaxBodyBytes))(env.router)
	recNative := httptest.NewRecorder()
	reqNative := httptest.NewRequest(http.MethodPost, "/api/v1/llm/native/baic-12m/v1beta/projects/ge-prod/locations/global:generateContent", strings.NewReader(baicBody))
	reqNative.Header.Set("Content-Type", "application/json")
	serverWrapped.ServeHTTP(recNative, reqNative)
	if recNative.Code != http.StatusOK {
		failures = append(failures, fmt.Sprintf("ServerMaxBodyMiddleware+NativeModel(12m): got HTTP %d (%s), want 200", recNative.Code, strings.TrimSpace(recNative.Body.String())))
	}

	// Unconfigured surface on the same access point and NativeModel still enforces 8 MiB!
	if rec := env.do(http.MethodPost, "/ap/ap-12m/v1/chat/completions", chatDefaultBody); rec.Code != http.StatusRequestEntityTooLarge {
		failures = append(failures, fmt.Sprintf("AccessPointModel(default 8m sibling): got HTTP %d (%s), want 413", rec.Code, strings.TrimSpace(rec.Body.String())))
	}
	recNativeDefault := httptest.NewRecorder()
	reqNativeDefault := httptest.NewRequest(http.MethodPost, "/api/v1/llm/native/baic-default-8m/v1beta/projects/ge-prod/locations/global:generateContent", strings.NewReader(baicBody))
	reqNativeDefault.Header.Set("Content-Type", "application/json")
	serverWrapped.ServeHTTP(recNativeDefault, reqNativeDefault)
	if recNativeDefault.Code < 400 {
		failures = append(failures, fmt.Sprintf("ServerMaxBodyMiddleware+NativeModel(default 8m): got HTTP %d, want >=400", recNativeDefault.Code))
	}

	if len(failures) > 0 {
		t.Fatalf("Surface.Limits.MaxBodyBytes=12 MiB / default 8 MiB regressions:\n  - %s", strings.Join(failures, "\n  - "))
	}
}

// TestRepro_SurfaceLimitsSmallerMaxBodyBytesBypassedViaClientGatewayCompaction
// verifies S1-3: when Surface.Limits.MaxBodyBytes = 1024 (1 KiB) while
// MaxModelBodyBytes = 8 MiB (or alongside a 12 MiB sibling surface), a 64 KiB
// caller request body is rejected before wire translation / JSON compaction.
func TestRepro_SurfaceLimitsSmallerMaxBodyBytesBypassedViaClientGatewayCompaction(t *testing.T) {
	env := newAdversarialAPEnv(t)

	baicOps, err := modelapi.SelectOperations(modelapi.BusinessAICodeGenerateOperation)
	if err != nil {
		t.Fatal(err)
	}
	baicSmall := modelapi.Surface{
		ID:         "baic-1k",
		Protocol:   modelapi.ProtocolBusinessAICode,
		Origin:     env.upstream.URL,
		APIVersion: "v1beta",
		Project:    "ge-prod",
		Location:   "global",
		Models:     []string{"gemini-2.5-pro"},
		Operations: baicOps,
		BusinessAICode: &modelapi.BusinessAICodeConfig{
			UserTier: "gcp-ge-plus-tier",
		},
		Limits: &modelapi.SurfaceLimits{MaxBodyBytes: 1024},
	}
	env.putResource("model-surface", baicSmall.ID, ModelConnection{Surface: baicSmall, IdentityRef: "host"})

	claudeOps, err := modelapi.SelectOperations("models.rawPredict", "models.streamRawPredict")
	if err != nil {
		t.Fatal(err)
	}
	claudeSmall := modelapi.Surface{
		ID:         "claude-1k",
		Protocol:   clientplex.Messages,
		Origin:     env.upstream.URL,
		APIVersion: "v1",
		Project:    "ge-prod",
		Location:   "global",
		Publisher:  "anthropic",
		Models:     []string{"claude-sonnet-4-5"},
		Operations: claudeOps,
		Limits:     &modelapi.SurfaceLimits{MaxBodyBytes: 1024},
	}
	env.putResource("model-surface", claudeSmall.ID, ModelConnection{Surface: claudeSmall, IdentityRef: "host"})

	oaiOps, err := modelapi.SelectProviderOperations(modelapi.ProviderOpenAI, "openai.v1.chat-completions")
	if err != nil {
		t.Fatal(err)
	}
	oaiLarge := modelapi.Surface{
		ID:         "oai-12m-sibling",
		Protocol:   modelapi.ProtocolOpenAIChat,
		Origin:     env.upstream.URL,
		Models:     []string{"gpt-4o"},
		Operations: oaiOps,
		Provider:   &modelapi.Provider{ID: modelapi.ProviderOpenAI},
		Limits:     &modelapi.SurfaceLimits{MaxBodyBytes: 12 << 20},
	}
	env.putResource("model-surface", oaiLarge.ID, ModelConnection{Surface: oaiLarge, IdentityRef: "host"})

	env.putResource(AccessPointKind, "ap-1k", AccessPoint{
		ID:          "ap-1k",
		CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{
			{Name: "gemini-2.5-pro", SurfaceRef: "baic-1k", NativeModel: "gemini-2.5-pro"},
			{Name: "claude-sonnet-4-5", SurfaceRef: "claude-1k", NativeModel: "claude-sonnet-4-5"},
		},
	})
	env.putResource(AccessPointKind, "ap-mixed", AccessPoint{
		ID:          "ap-mixed",
		CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{
			{Name: "gemini-2.5-pro", SurfaceRef: "baic-1k", NativeModel: "gemini-2.5-pro"},
			{Name: "claude-sonnet-4-5", SurfaceRef: "claude-1k", NativeModel: "claude-sonnet-4-5"},
			{Name: "gpt-4o", SurfaceRef: "oai-12m-sibling", NativeModel: "gpt-4o"},
		},
	})

	padding := strings.Repeat(" ", 64<<10)
	oversizedGenAI := `{` + padding + `"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`
	oversizedAnthropic := `{` + padding + `"model":"claude-sonnet-4-5","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`

	var bypassed []string
	for _, tc := range []struct {
		name string
		path string
		body string
	}{
		{"AccessPoint_GenAI_to_BAIC", "/ap/ap-1k/v1beta/models/gemini-2.5-pro:generateContent", oversizedGenAI},
		{"AccessPointMixed_GenAI_to_BAIC", "/ap/ap-mixed/v1beta/models/gemini-2.5-pro:generateContent", oversizedGenAI},
		{"ClientGateway_GenAI_to_BAIC", "/api/v1/llm/gateway/baic-1k/v1beta/models/gemini-2.5-pro:generateContent", oversizedGenAI},
		{"AccessPoint_Vertex_Anthropic", "/ap/ap-1k/v1/messages", oversizedAnthropic},
		{"AccessPointMixed_Vertex_Anthropic", "/ap/ap-mixed/v1/messages", oversizedAnthropic},
		{"ClientGateway_Vertex_Anthropic", "/api/v1/llm/gateway/claude-1k/v1/messages", oversizedAnthropic},
	} {
		env.resetCalls()
		rec := env.do(http.MethodPost, tc.path, tc.body)
		if rec.Code != http.StatusRequestEntityTooLarge || env.callCount() > 0 {
			bypassed = append(bypassed, fmt.Sprintf("%s: %d-byte body (> MaxBodyBytes=1024) returned HTTP %d (%s) with upstreamCalls=%d, want 413",
				tc.name, len(tc.body), rec.Code, strings.TrimSpace(rec.Body.String()), env.callCount()))
		}
	}

	if len(bypassed) > 0 {
		t.Fatalf("Surface.Limits.MaxBodyBytes=1024 bypassed by 64 KiB caller bodies:\n  - %s", strings.Join(bypassed, "\n  - "))
	}
}

// TestRepro_LLMProviderPutAcceptsSSRFMetadataAndCleartextHTTPBaseURL verifies
// S1-5: (*LLMHandler).validateProvider rejects cloud metadata IPs, NAT64,
// IPv6 zone IDs, wildcard listeners, cleartext non-loopback HTTP, backslash
// confusion, path traversal, trailing dots, and invalid ports in BaseURL.
func TestRepro_LLMProviderPutAcceptsSSRFMetadataAndCleartextHTTPBaseURL(t *testing.T) {
	store := registry.NewMemoryStore()
	h := NewLLMHandler(store, deploy.NewNoOpK8sClient(), "gw", nil)
	r := chi.NewRouter()
	r.Put("/api/v1/llm/providers/{provider}", h.PutProvider)

	badURLs := []string{
		"http://169.254.169.254/latest/meta-data/",
		"https://169.254.169.254",
		"https://[::ffff:169.254.169.254]",
		"https://[64:ff9b::a9fe:a9fe]",
		"https://100.100.100.200",
		"https://168.63.129.16",
		"https://[fd00:ec2::254]",
		"https://[fd20:ce::254]",
		"https://100.64.0.1",
		"https://198.18.0.1",
		"https://240.0.0.1",
		"https://[fe80::1%25eth0]",
		"https://metadata.google.internal",
		"https://metadata.goog",
		"https://sub.localhost",
		"http://0.0.0.0:8080",
		"http://[::]:8080",
		"http://api.openai.com",
		"HTTPS://api.openai.com",
		"https://api.openai.com\\@evil.com",
		"https://api.openai.com/v1/../../admin",
		"https://api.openai.com/v1//chat",
		"https://localhost.",
		"https://api.openai.com:",
		"https://api.openai.com:99999",
	}

	var accepted []string
	for i, bad := range badURLs {
		name := fmt.Sprintf("prov-%d", i)
		payload, _ := json.Marshal(models.ProviderConfig{
			DisplayName: "Bad Provider",
			Enabled:     false,
			BaseURL:     bad,
		})
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/api/v1/llm/providers/"+name, strings.NewReader(string(payload)))
		r.ServeHTTP(rec, req)
		if rec.Code < 400 {
			accepted = append(accepted, fmt.Sprintf("%s (HTTP %d)", bad, rec.Code))
		}
	}

	if len(accepted) > 0 {
		t.Fatalf("PUT /api/v1/llm/providers/{provider} accepted %d unsafe base_url values: %s",
			len(accepted), strings.Join(accepted, ", "))
	}

	for i, good := range []string{
		"https://api.openai.com/v1",
		"http://127.0.0.1:8080/v1",
		"http://[::1]:8080/v1",
		"http://localhost:11434/v1",
	} {
		name := fmt.Sprintf("good-%d", i)
		payload, _ := json.Marshal(models.ProviderConfig{
			DisplayName: "Good Provider",
			Enabled:     false,
			BaseURL:     good,
		})
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/api/v1/llm/providers/"+name, strings.NewReader(string(payload)))
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected valid base_url %q to be accepted, got HTTP %d (%s)", good, rec.Code, rec.Body.String())
		}
	}
}

// TestRepro_GeminiDeveloperCustomAPIVersionBreaksClientGatewayAndAccessPoint
// verifies S1-8: configuring a supported non-default Provider.APIVersion
// ("v1alpha" or "v1") on a gemini-developer surface attaches cleanly to access
// points and dispatches through ClientGateway to /<api_version>/... upstream.
func TestRepro_GeminiDeveloperCustomAPIVersionBreaksClientGatewayAndAccessPoint(t *testing.T) {
	env := newAdversarialAPEnv(t)

	ops, err := modelapi.SelectProviderOperations(modelapi.ProviderGeminiDeveloper, "gemini.models.generateContent")
	if err != nil {
		t.Fatal(err)
	}
	for _, ver := range []string{"v1alpha", "v1"} {
		surfID := "gem-" + ver
		apID := "ap-gem-" + ver
		conn := ModelConnection{
			Surface: modelapi.Surface{
				ID:         surfID,
				Protocol:   modelapi.ProtocolGoogleGenAI,
				Origin:     env.upstream.URL,
				Models:     []string{"gemini-2.5-pro"},
				Operations: ops,
				Provider: &modelapi.Provider{
					ID:         modelapi.ProviderGeminiDeveloper,
					APIVersion: ver,
				},
			},
			Auth: geminiKeyRef,
		}

		rawSurf, _ := json.Marshal(conn)
		recPutSurf := env.do(http.MethodPut, "/api/v1/llm/surfaces/"+surfID, string(rawSurf))
		if recPutSurf.Code != http.StatusOK {
			t.Fatalf("PUT /api/v1/llm/surfaces/%s unexpectedly failed (%d): %s", surfID, recPutSurf.Code, recPutSurf.Body.String())
		}

		rawAP, _ := json.Marshal(AccessPoint{
			ID:          apID,
			CallerKinds: []string{CallerUser},
			Models: []AccessPointModel{
				{Name: "gemini-2.5-pro", SurfaceRef: surfID, NativeModel: "gemini-2.5-pro"},
			},
		})
		recPutAP := env.do(http.MethodPut, "/api/v1/access-points/"+apID, string(rawAP))
		env.resetCalls()
		recGW := env.do(http.MethodPost, "/api/v1/llm/gateway/"+surfID+"/v1beta/models/gemini-2.5-pro:generateContent",
			`{"contents":[{"parts":[{"text":"hi"}]}]}`)
		recGWVer := env.do(http.MethodPost, "/api/v1/llm/gateway/"+surfID+"/"+ver+"/models/gemini-2.5-pro:generateContent",
			`{"contents":[{"parts":[{"text":"hi"}]}]}`)
		recAP := env.do(http.MethodPost, "/ap/"+apID+"/v1beta/models/gemini-2.5-pro:generateContent",
			`{"contents":[{"parts":[{"text":"hi"}]}]}`)

		if recPutAP.Code != http.StatusOK || recGW.Code != http.StatusOK || recGWVer.Code != http.StatusOK || recAP.Code != http.StatusOK {
			t.Fatalf("gemini-developer surface with api_version=%q failed facade/access-point wiring:\n  PUT AP -> HTTP %d (%s)\n  POST gateway /v1beta -> HTTP %d (%s)\n  POST gateway /%s -> HTTP %d (%s)\n  POST AP /v1beta -> HTTP %d (%s)",
				ver,
				recPutAP.Code, strings.TrimSpace(recPutAP.Body.String()),
				recGW.Code, strings.TrimSpace(recGW.Body.String()),
				ver, recGWVer.Code, strings.TrimSpace(recGWVer.Body.String()),
				recAP.Code, strings.TrimSpace(recAP.Body.String()))
		}
		env.mu.Lock()
		gotPath := env.calls[len(env.calls)-1].Path
		env.mu.Unlock()
		wantPath := "/" + ver + "/models/gemini-2.5-pro:generateContent"
		if gotPath != wantPath {
			t.Fatalf("expected upstream path %q for api_version=%q, got %q", wantPath, ver, gotPath)
		}
	}
}

// TestRepro_OverviewBranchyardSnippetsSanitizesDottedAndLongAccessPointIDs
// verifies S3-5 (overview_connect.go half): Branchyard backend names emitted
// by overviewBranchyardSnippets always match ^[A-Za-z0-9_-]{1,64}$.
func TestRepro_OverviewBranchyardSnippetsSanitizesDottedAndLongAccessPointIDs(t *testing.T) {
	validName := regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	headerRe := regexp.MustCompile(`(?m)^\[models\.backends\."([^"]+)"\]$`)

	for _, tc := range []struct {
		name string
		apID string
		wire string
		want string
	}{
		{
			name: "dotted_access_point_id",
			apID: "eng.prod",
			wire: WireOpenAIChat,
			want: branchyardBackendName("eng.prod", "openai"),
		},
		{
			name: "underscore_access_point_id_distinct_from_dotted",
			apID: "eng_prod",
			wire: WireOpenAIChat,
			want: "aiplex-eng_prod-openai",
		},
		{
			name: "40_char_ap_id_exceeds_64_char_backend_name_limit",
			apID: "team-platform-engineering-production-ap1",
			wire: WireBusinessAICode,
			want: branchyardBackendName("team-platform-engineering-production-ap1", "google-businessaicode"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snippets, _, status, msg := overviewBranchyardSnippets(OverviewConnect{
				AccessPointID: tc.apID,
				Models:        []OverviewConnectModel{{Name: "m1", Protocols: []string{tc.wire}}},
			}, "https://aiplex.example.com/ap/"+tc.apID)
			if status != 0 || len(snippets) != 1 {
				t.Fatalf("overviewBranchyardSnippets(%q) failed: status=%d msg=%s", tc.apID, status, msg)
			}
			matches := headerRe.FindAllStringSubmatch(snippets[0].Content, -1)
			if len(matches) != 1 {
				t.Fatalf("expected 1 backend table in:\n%s", snippets[0].Content)
			}
			got := matches[0][1]
			if !validName.MatchString(got) || got != tc.want {
				t.Fatalf("emitted backend name %q (len=%d), want %q matching ^[A-Za-z0-9_-]{1,64}$", got, len(got), tc.want)
			}
			if !strings.Contains(snippets[0].Content, fmt.Sprintf("backends = [%q]", got)) {
				t.Fatalf("route backends did not match backend header %q:\n%s", got, snippets[0].Content)
			}
		})
	}
}

// ── Verified-Safe Attack Surface Tests ───────────────────────────────────

func TestSafe_SurfaceSmallerMaxBodyBytesEnforcedOnVerbatimWires(t *testing.T) {
	env := newAdversarialAPEnv(t)

	oaiOps, _ := modelapi.SelectProviderOperations(modelapi.ProviderOpenAI, "openai.v1.chat-completions", "openai.v1.responses", "openai.v1.embeddings")
	oaiChat := modelapi.Surface{
		ID:         "oai-verbatim-1k",
		Protocol:   modelapi.ProtocolOpenAIChat,
		Origin:     env.upstream.URL,
		Models:     []string{"gpt-4o"},
		Operations: oaiOps[:1],
		Provider:   &modelapi.Provider{ID: modelapi.ProviderOpenAI},
		Limits:     &modelapi.SurfaceLimits{MaxBodyBytes: 1024},
	}
	env.putResource("model-surface", oaiChat.ID, ModelConnection{Surface: oaiChat, IdentityRef: "host"})

	baicOps, _ := modelapi.SelectOperations(modelapi.BusinessAICodeGenerateOperation)
	baicSurf := modelapi.Surface{
		ID:             "baic-verbatim-1k",
		Protocol:       modelapi.ProtocolBusinessAICode,
		Origin:         env.upstream.URL,
		APIVersion:     "v1beta",
		Project:        "ge-prod",
		Location:       "global",
		Models:         []string{"gemini-2.5-pro"},
		Operations:     baicOps,
		BusinessAICode: &modelapi.BusinessAICodeConfig{UserTier: "gcp-ge-plus-tier"},
		Limits:         &modelapi.SurfaceLimits{MaxBodyBytes: 1024},
	}
	env.putResource("model-surface", baicSurf.ID, ModelConnection{Surface: baicSurf, IdentityRef: "host"})

	genaiOps, _ := modelapi.SelectOperations("models.generateContent")
	genaiSurf := modelapi.Surface{
		ID:         "genai-verbatim-1k",
		Protocol:   clientplex.GenAI,
		Origin:     env.upstream.URL,
		APIVersion: "v1",
		Project:    "ge-prod",
		Location:   "global",
		Publisher:  "google",
		Models:     []string{"gemini-2.5-flash"},
		Operations: genaiOps,
		Limits:     &modelapi.SurfaceLimits{MaxBodyBytes: 1024},
	}
	env.putResource("model-surface", genaiSurf.ID, ModelConnection{Surface: genaiSurf, IdentityRef: "host"})

	env.putResource(AccessPointKind, "ap-safe-1k", AccessPoint{
		ID:          "ap-safe-1k",
		CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{
			{Name: "gpt-4o", SurfaceRef: "oai-verbatim-1k", NativeModel: "gpt-4o"},
			{Name: "gemini-2.5-pro", SurfaceRef: "baic-verbatim-1k", NativeModel: "gemini-2.5-pro"},
			{Name: "gemini-2.5-flash", SurfaceRef: "genai-verbatim-1k", NativeModel: "gemini-2.5-flash"},
		},
	})

	big := strings.Repeat("z", 2048)
	cases := []struct {
		name string
		path string
		body string
	}{
		{"ap_openai_chat", "/ap/ap-safe-1k/v1/chat/completions", `{"model":"gpt-4o","messages":[{"role":"user","content":"` + big + `"}]}`},
		{"ap_baic_native", "/ap/ap-safe-1k/v1beta/projects/ge-prod/locations/global:generateContent", `{"aicode":{"experience":"gemini-2.5-pro"},"contents":[{"role":"user","parts":[{"text":"` + big + `"}]}]}`},
		{"ap_genai_vertex", "/ap/ap-safe-1k/v1beta/models/gemini-2.5-flash:generateContent", `{"contents":[{"role":"user","parts":[{"text":"` + big + `"}]}]}`},
		{"gw_openai_chat", "/api/v1/llm/gateway/oai-verbatim-1k/v1/chat/completions", `{"model":"gpt-4o","messages":[{"role":"user","content":"` + big + `"}]}`},
	}
	for _, tc := range cases {
		env.resetCalls()
		rec := env.do(http.MethodPost, tc.path, tc.body)
		if rec.Code < 400 || env.callCount() != 0 {
			t.Fatalf("%s: expected >1024B body to be rejected with zero upstream calls, got HTTP %d (calls=%d)",
				tc.name, rec.Code, env.callCount())
		}
	}
}

func TestSafe_AccessPointAndClientGatewayRejectPathTraversalAndPinSurfaceCoordinates(t *testing.T) {
	env := newAdversarialAPEnv(t)

	baicOps, _ := modelapi.SelectOperations(modelapi.BusinessAICodeGenerateOperation)
	baicSurf := modelapi.Surface{
		ID:             "baic-pin",
		Protocol:       modelapi.ProtocolBusinessAICode,
		Origin:         env.upstream.URL,
		APIVersion:     "v1beta",
		Project:        "pinned-proj",
		Location:       "us-central1",
		Models:         []string{"gemini-2.5-pro"},
		Operations:     baicOps,
		BusinessAICode: &modelapi.BusinessAICodeConfig{UserTier: "gcp-ge-plus-tier"},
	}
	env.putResource("model-surface", baicSurf.ID, ModelConnection{Surface: baicSurf, IdentityRef: "host"})
	env.putResource(AccessPointKind, "ap-pin", AccessPoint{
		ID:          "ap-pin",
		CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{
			{Name: "gemini-2.5-pro", SurfaceRef: "baic-pin", NativeModel: "gemini-2.5-pro"},
		},
	})

	// Path traversal and query-credential injection on BAIC fail closed.
	for _, badPath := range []string{
		"/ap/ap-pin/v1beta/projects/attacker-proj/locations/us-central1/../../admin:generateContent",
		"/ap/ap-pin/v1beta/projects/%2e%2e/locations/us-central1:generateContent",
		"/ap/ap-pin/v1beta/projects/pinned-proj/locations/us-central1:generateContent?key=leaked",
		"/api/v1/llm/gateway/baic-pin/v1beta/models/%2e%2e:generateContent",
	} {
		env.resetCalls()
		rec := env.do(http.MethodPost, badPath, `{"aicode":{"experience":"gemini-2.5-pro"},"contents":[{"parts":[{"text":"hi"}]}]}`)
		if rec.Code < 400 || env.callCount() != 0 {
			t.Fatalf("expected bad path %q to be rejected before upstream, got HTTP %d (calls=%d)",
				badPath, rec.Code, env.callCount())
		}
	}

	// Caller-supplied project/location/version in BAIC wire URL are overwritten by pinned surface coordinates.
	env.resetCalls()
	rec := env.do(http.MethodPost, "/ap/ap-pin/v1alpha/projects/caller-override-proj/locations/eu:generateContent",
		`{"aicode":{"experience":"gemini-2.5-pro"},"entitlement":{"userTier":"gcp-ge-plus-tier"},"contents":[{"parts":[{"text":"hi"}]}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected pinned BAIC request to succeed, got HTTP %d: %s", rec.Code, rec.Body.String())
	}
	env.mu.Lock()
	gotPath := env.calls[0].Path
	env.mu.Unlock()
	const wantPath = "/v1beta/projects/pinned-proj/locations/us-central1:generateContent"
	if gotPath != wantPath {
		t.Fatalf("caller overrode pinned BAIC coordinates: upstream got %q, want %q", gotPath, wantPath)
	}
}
