package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolpolicy"
)

// MountAccessPointEndpoints mounts the client-facing access-point URLs at the
// server root: /ap/{id}/… and the RFC 9728 well-known metadata.
func (h *ConnectedHandler) MountAccessPointEndpoints(r chi.Router, apExt ...func(chi.Router)) {
	r.Route("/ap/{apid}", func(r chi.Router) {
		r.Use(h.accessPointBrowserCORS())
		r.Use(markUnservedRoutes(r))
		r.Post("/v1/chat/completions", h.AccessPointModel(WireOpenAIChat))
		r.Post("/v1/completions", h.AccessPointModel(WireOpenAICompletions))
		r.Post("/v1/responses", h.AccessPointModel(WireOpenAIResponses))
		r.Get("/v1/responses", h.AccessPointResponsesWebSocket)
		r.Post("/v1/messages", h.AccessPointModel(WireAnthropic))
		r.Post("/anthropic/v1/messages", h.AccessPointModel(WireAnthropic))
		r.Post("/v1beta/models/{target}", h.AccessPointModel(WireGenAI))
		r.Post("/v1beta1/projects/{gcpProject}/locations/{gcpLocation}/publishers/{gcpPublisher}/models/{target}", h.AccessPointModel(WireGenAI))
		r.Post("/v1/projects/{gcpProject}/locations/{gcpLocation}/publishers/{gcpPublisher}/models/{target}", h.AccessPointModel(WireGenAI))
		r.Post("/{baicVersion:^v[0-9][A-Za-z0-9._-]{0,31}$}/projects/{gcpProject}/locations/{baicTarget}", h.AccessPointBusinessAICode)
		r.Get("/{baicVersion:^v[0-9][A-Za-z0-9._-]{0,31}$}/projects/{gcpProject}/locations/{baicTarget}", h.AccessPointBusinessAICode)
		r.Get("/{baicGlobalMethod:^v[0-9][A-Za-z0-9._-]{0,31}:fetchLicenses$}", h.AccessPointBusinessAICodeGlobal)
		r.Post("/{v1betaMethod:^v[0-9][A-Za-z0-9._-]{0,31}:[A-Za-z0-9_]+$}", h.AccessPointGenAITelemetry)
		r.Post("/model/{target}/converse", h.AccessPointModel(WireBedrockConverse))
		r.Post("/model/{target}/converse-stream", h.AccessPointModel(WireBedrockConverse))
		r.Post("/model/{target}/invoke", h.AccessPointModel(WireBedrockInvoke))
		r.Post("/model/{target}/invoke-with-response-stream", h.AccessPointModel(WireBedrockInvoke))
		r.Post("/model/{arnPrefix}/{arnName}/converse", h.AccessPointModel(WireBedrockConverse))
		r.Post("/model/{arnPrefix}/{arnName}/converse-stream", h.AccessPointModel(WireBedrockConverse))
		r.Post("/model/{arnPrefix}/{arnName}/invoke", h.AccessPointModel(WireBedrockInvoke))
		r.Post("/model/{arnPrefix}/{arnName}/invoke-with-response-stream", h.AccessPointModel(WireBedrockInvoke))
		r.Get("/v1/realtime", h.AccessPointModel(WireOpenAIRealtime))
		r.Get(geminiLivePath, h.AccessPointModel(WireGeminiLive))
		h.mountAccessPointMedia(r)
		r.Get("/v1/models", h.AccessPointListModels)
		r.Get("/v1beta/models", h.AccessPointListGenAIModels)
		h.mountAccessPointUtility(r)
		h.mountAccessPointAzure(r)
		r.HandleFunc("/mcp", h.AccessPointMCP)
		r.HandleFunc("/mcp/{connection}", h.AccessPointMCP)
		r.Get("/v0.1/servers", h.AccessPointServers)
		r.Get("/skills", h.AccessPointSkills)
		r.Post("/skills", h.AccessPointCreateSkill)
		r.Get("/skills/{id}", h.AccessPointGetSkill)
		r.Post("/skills/{id}/versions", h.AccessPointPublishSkillVersion)
		r.Put("/skills/{id}/shares", h.AccessPointUpdateSkillShares)
		r.Post("/skills/{id}/fork", h.AccessPointForkSkill)
		r.Get("/skills/{id}/trust", h.AccessPointGetSkillTrust)
		r.Get("/skills/{id}/bundle", h.AccessPointGetSkillBundle)
		r.Get("/agents", h.AccessPointListAgents)
		r.Post("/agents/shared", h.AccessPointCreateSharedAgent)
		r.Get("/agents/shared/{id}", h.AccessPointGetSharedAgent)
		r.Post("/agents/shared/{id}/versions", h.AccessPointPublishSharedAgentVersion)
		r.Put("/agents/shared/{id}/shares", h.AccessPointUpdateSharedAgentShares)
		r.Post("/agents/shared/{id}/fork", h.AccessPointForkSharedAgent)
		r.Get("/agents/{agent}/trust", h.AccessPointGetAgentTrust)
		r.Post("/agents/{agent}/invoke", h.AccessPointInvokeAgent)
		r.Get("/usage/records/{id}/feedback", h.AccessPointListFeedback)
		r.Post("/usage/records/{id}/feedback", h.AccessPointPostFeedback)
		r.Get("/.well-known/oauth-protected-resource", h.AccessPointProtectedResource)
		r.Get("/.well-known/oauth-protected-resource/mcp", h.AccessPointProtectedResource)
		r.Get("/.well-known/oauth-protected-resource/mcp/{connection}", h.AccessPointProtectedResource)
		for _, ext := range apExt {
			if ext != nil {
				ext(r)
			}
		}
	})
	r.Get("/.well-known/oauth-protected-resource/ap/{apid}/mcp", h.AccessPointProtectedResource)
	r.Get("/.well-known/oauth-protected-resource/ap/{apid}/mcp/{connection}", h.AccessPointProtectedResource)
}

// AccessPointProtectedResource serves RFC 9728 metadata for the MCP resources
// of an access point. It is public and does not reveal whether the access
// point exists; the authorization server is operator configuration.
func (h *ConnectedHandler) AccessPointProtectedResource(w http.ResponseWriter, r *http.Request) {
	apID, connection := chi.URLParam(r, "apid"), chi.URLParam(r, "connection")
	if !accessPointIDPattern.MatchString(apID) || (connection != "" && !accessPointConnectionPattern.MatchString(connection)) {
		if accessPointRequest(r) {
			// The well-known aliases outside /ap/ carry no code.
			errorcode.Set(w.Header(), "NOT_FOUND")
		}
		http.NotFound(w, r)
		return
	}
	if h.PublicURL == "" || len(h.AccessPoint.AuthorizationServers) == 0 {
		Error(w, r, http.StatusNotFound, "NOT_CONFIGURED", "protected resource metadata requires a public URL and an authorization server")
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=300")
	JSON(w, http.StatusOK, map[string]any{
		"resource":                 h.publicBase() + accessPointResourcePath(apID, connection),
		"authorization_servers":    h.AccessPoint.AuthorizationServers,
		"bearer_methods_supported": []string{"header"},
		"resource_name":            "AIPlex access point " + apID,
	})
}

// accessPointServer extends a catalog template with the official MCP
// registry "remotes" member so catalog clients can connect.
type accessPointServer struct {
	models.Template
	Remotes []accessPointRemote `json:"remotes"`
}

type accessPointRemote struct {
	Type string `json:"type"`
	URL  string `json:"url"`
}

// AccessPointServers lists the access point's MCP endpoints in the catalog
// page shape served by /v0.1/servers.
func (h *ConnectedHandler) AccessPointServers(w http.ResponseWriter, r *http.Request) {
	_, ap, _, ok := h.accessPointGate(w, r, func(w http.ResponseWriter, r *http.Request, status int, code, message string) {
		Error(w, r, status, code, message)
	})
	if !ok {
		return
	}
	servers := []accessPointServer{}
	if h.moduleEnabled("mcplex") && len(ap.Tools) > 0 {
		base := h.publicBase()
		name := ap.DisplayName
		if name == "" {
			name = ap.ID
		}
		servers = append(servers, accessPointServer{Template: models.Template{ID: "ap-" + ap.ID, Source: "access-point", Plane: models.PlaneMCPlex, Name: name, Description: "Every tool exposed by access point " + ap.ID + "; tool names are {connection}__{tool}", Category: "access-point", Version: "1.0.0", Verified: true}, Remotes: []accessPointRemote{{Type: "streamable-http", URL: base + accessPointResourcePath(ap.ID, "")}}})
		for _, tool := range ap.Tools {
			servers = append(servers, accessPointServer{Template: models.Template{ID: "ap-" + ap.ID + "-" + tool.ConnectionRef, Source: "access-point", Plane: models.PlaneMCPlex, Name: tool.ConnectionRef, Description: "Tool connection " + tool.ConnectionRef + " through access point " + ap.ID, Category: "access-point", Version: "1.0.0", Verified: true}, Remotes: []accessPointRemote{{Type: "streamable-http", URL: base + accessPointResourcePath(ap.ID, tool.ConnectionRef)}}})
		}
	}
	entries := h.registryEntries(servers)
	JSON(w, http.StatusOK, map[string]any{
		"servers": entries, "metadata": map[string]any{"count": len(entries)},
		"templates": servers, "total": len(servers), "page": 0, "page_size": len(servers),
	})
}

// AccessPointSkills returns the manifests of the skill servers an access
// point exposes, reduced to the skills the caller may invoke, plus visible
// SkillsPlex shared skills passing access-point trust and CEL policy gates.
func (h *ConnectedHandler) AccessPointSkills(w http.ResponseWriter, r *http.Request) {
	tenant, ap, call, ok := h.accessPointGate(w, r, func(w http.ResponseWriter, r *http.Request, status int, code, message string) {
		Error(w, r, status, code, message)
	})
	if !ok {
		return
	}
	r = r.WithContext(withAccessPointCall(r.Context(), call))
	if !h.moduleEnabled("skillsplex") {
		Error(w, r, http.StatusNotFound, "MODULE_DISABLED", "skill endpoints are disabled")
		return
	}
	skillRules, err := toolpolicy.CompileCached(ap.SkillRules)
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "ACCESS_POINT_UNAVAILABLE", "access point skill policy rules are invalid")
		return
	}
	filter, createdByKind, minTrustTier, err := parseSkillListFilter(r)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_FILTER", err.Error())
		return
	}
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	compiledPolicies, err := h.compiledAccessPolicies(r.Context(), tenant)
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "ACCESS_POLICY_UNAVAILABLE", "access policy evaluation unavailable")
		return
	}
	sharedSkills, err := h.listVisibleSkillViews(r.Context(), tenant, caller, filter, createdByKind, minTrustTier, &ap, skillRules)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}

	access := GetWIFAccess(r.Context())
	var scopes []string
	if access != nil {
		var scopeErr error
		scopes, scopeErr = h.effectiveScopes(r.Context(), GetWIFIdentity(r.Context()), access.Scopes)
		if scopeErr != nil {
			Error(w, r, http.StatusServiceUnavailable, "IDENTITY_UNAVAILABLE", "delegated agent registry unavailable")
			return
		}
	}
	now := h.now()
	manifests := []map[string]any{}
	unavailable := []string{}
	for _, entry := range ap.Skills {
		instance, err := h.accessPointSkillInstance(r.Context(), tenant, entry.InstanceRef)
		if err != nil || instance.Status != models.StatusRunning {
			unavailable = append(unavailable, entry.InstanceRef)
			continue
		}
		template, err := h.AccessPoint.Skills.GetTemplate(r.Context(), instance.TemplateID)
		if err != nil || template == nil || template.Plane != models.PlaneSkillsPlex {
			unavailable = append(unavailable, entry.InstanceRef)
			continue
		}
		visible := []models.SkillInfo{}
		for _, skill := range deployedSkills(instance, template) {
			if !scopeAllowed(scopes, "skill:invoke:"+skill.Name) {
				continue
			}
			if !skillVisibleCompiledByAccessPolicy(r.Context(), compiledPolicies, tenant, caller, accesspolicy.SkillFacts{
				ID:       skill.Name,
				Name:     skill.Name,
				TenantID: tenant,
			}, &ap, now) {
				continue
			}
			visible = append(visible, skill)
		}
		manifests = append(manifests, skillsManifest(instance, template, visible))
	}
	JSON(w, http.StatusOK, map[string]any{
		"access_point_id": ap.ID,
		"servers":         manifests,
		"unavailable":     unavailable,
		"shared_skills":   sharedSkills,
	})
}

// markUnservedRoutes marks the router's own 404 and 405 below /ap/{id} as
// AIPlex's refusals (X-Aiplex-Error-Code NOT_FOUND or METHOD_NOT_ALLOWED).
// chi writes those answers itself, so the status, body and Allow header stay
// exactly chi's; the middleware only adds the header, before the router
// answers, when no route of this access point serves the method and path.
func markUnservedRoutes(routes chi.Routes) func(http.Handler) http.Handler {
	methods := []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead, http.MethodOptions}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rctx := chi.RouteContext(r.Context())
			if rctx != nil && rctx.RoutePath != "" && !routes.Match(chi.NewRouteContext(), r.Method, rctx.RoutePath) {
				code := "NOT_FOUND"
				for _, method := range methods {
					if routes.Match(chi.NewRouteContext(), method, rctx.RoutePath) {
						code = "METHOD_NOT_ALLOWED"
						break
					}
				}
				errorcode.Set(w.Header(), code)
			}
			next.ServeHTTP(w, r)
		})
	}
}
