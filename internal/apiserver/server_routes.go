package apiserver

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog/log"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/modules"
	"github.com/vamsiramakrishnan/aiplex/pkg/skillsplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
)

func mountServerMiddleware(r chi.Router, cfg *config.Config, connectedH *api.ConnectedHandler, otlpH *api.OTLPHandler, wifValidator *auth.WIFValidator, auditLog *api.AuditWriter, callers api.SharedRequestCounter) {
	r.Use(api.Recover)
	r.Use(api.RequestID)
	r.Use(api.Tracing)
	r.Use(api.Logger)
	r.Use(api.RequestTarget)
	corsOrigins := cfg.AllowedOrigins
	switch {
	case len(corsOrigins) == 0 && cfg.DevelopmentMode:
		log.Info().Msg("CONSOLE_ORIGINS unset — allowing loopback HTTP browser origins only (development mode)")
	case len(corsOrigins) == 0:
		log.Warn().Msg("CONSOLE_ORIGINS unset — cross-origin browser access is disabled")
	default:
		log.Info().Strs("origins", corsOrigins).Msg("CORS restricted to configured origins")
	}
	r.Use(connectedH.AccessPointBrowserPreflight())
	if cfg.DevelopmentMode {
		r.Use(api.DevelopmentCORS(corsOrigins...))
	} else {
		r.Use(api.CORS(corsOrigins...))
	}
	// Load shedding sits after request ID, tracing, logging and CORS (so a
	// 503 is traced, logged and readable by a browser, and preflights never
	// take a slot) and before authentication and body reads (so refusing is
	// cheap). Operator probes are exempt.
	policy := routePolicy(cfg)
	ruleOf := func(req *http.Request) (rule api.RouteRule, ok bool) {
		pattern, ok := api.MatchedRoutePattern(r, req)
		if ok {
			rule = policy.Lookup(req.Method, pattern)
		}
		return rule, ok
	}
	shedder := newLoadShedder(cfg, func(req *http.Request) string {
		rule, ok := ruleOf(req)
		if !ok {
			return telemetry.LaneGateway // answered 404 or 405
		}
		return rule.Lane()
	})
	r.Use(shedder.admit)
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(api.WithTenantPolicy(r.Context(), connectedH.TenantPolicy)))
		})
	})
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			limit := cfg.EffectiveMaxControlBodyBytes()
			switch {
			case strings.HasPrefix(r.URL.Path, "/otlp/"):
				limit = cfg.EffectiveMaxOTLPBodyBytes()
				if otlpH != nil && otlpH.MaxWireBytes > limit {
					limit = otlpH.MaxWireBytes
				}
			case skillBundleUpload(r):
				limit = max(cfg.EffectiveMaxControlBodyBytes(), int64(skillsplex.MaxBundleJSONBytes))
			case bulkControlUpload(r):
				limit = max(cfg.EffectiveMaxControlBodyBytes(), int64(api.MaxBulkAdjustmentBodyBytes))
			case agentInvocation(r):
				limit = cfg.EffectiveMaxAgentBodyBytes()
			case strings.HasPrefix(r.URL.Path, "/api/v1/egress/"):
				limit = max(cfg.EffectiveMaxControlBodyBytes(), int64(egresscallout.MaxEnvelopeBytes))
			case r.Method == http.MethodPost && ((strings.HasPrefix(r.URL.Path, "/api/v1/budgets/") && strings.HasSuffix(r.URL.Path, "/adjustments:bulk")) || r.URL.Path == "/api/v1/usage/licensed-roster:sync"):
				limit = max(cfg.EffectiveMaxControlBodyBytes(), api.MaxBulkControlBodyBytes)
			case nativeInvocation(r):
				limit = max(cfg.EffectiveMaxModelBodyBytes(), modelapi.MaxMaxBodyBytes)
			}
			api.MaxBody(limit)(next).ServeHTTP(w, r)
		})
	})
	r.Use(api.NativeKeyHeaders)
	r.Use(api.VerifyCaller(wifValidator, cfg.DevelopmentMode))
	r.Use(api.RefuseProxiedAnonymousInDevelopment(cfg.DevelopmentMode))
	r.Use(api.RefuseUntrustedHostOrOriginInDevelopment(cfg.DevelopmentMode, corsOrigins...))
	// The limits per caller come before the roles are read and before the audit
	// log, so a caller that ignores its refusals takes no database connection
	// from the others.
	api.SetTrustedProxyHops(cfg.TrustedProxyHops)
	r.Use(shedder.share)
	r.Use(api.RateLimitWithConfig(api.RateLimitConfig{
		GatewayRPM:   cfg.EffectiveCallerRateLimitRPM(),
		AdminRPM:     cfg.EffectiveAdminRateLimitRPM(),
		ExemptProbes: true,
		Shared:       callers,
	}))
	r.Use(api.LoadAccess(wifValidator))
	r.Use(api.AuditLogWithStore(auditLog, connectedH.Tenant, ruleOf))
	r.Use(api.Compress)
	r.Use(api.RoutePolicy(r, policy))
	// Last, because only handlers read bodies.
	r.Use(api.LimitBodyWait(cfg.EffectiveReadHeaderTimeout()))
}

func mountHealthAndMetrics(r chi.Router, cfg *config.Config, opts serverOptions, s *server, store registry.Store, runtime *modules.Runtime, identityH *api.IdentityPlexHandler, subsystemProbes func(context.Context) []api.SubsystemProbe) {
	healthH := api.NewHealthHandler(store).WithProbes(subsystemProbes).WithDevelopment(cfg.DevelopmentMode)
	r.Get("/healthz", healthH.Liveness)
	r.Get("/readyz", func(w http.ResponseWriter, r *http.Request) {
		if s.drain.Draining() {
			w.Header().Set("Retry-After", "5")
			api.JSON(w, http.StatusServiceUnavailable, map[string]string{"status": "draining", "code": api.CodeServerDraining})
			return
		}
		probe, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		if err := runtime.Ready(probe); err != nil {
			api.JSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable", "error": "module unavailable"})
			return
		}
		healthH.Readiness(w, r.WithContext(probe))
	})
	identityH.MountRoot(r)
	api.JoinPage{PublicURL: strings.TrimSuffix(cfg.PublicURL, "/")}.Mount(r)
	metrics := opts.metrics
	if metrics == nil {
		metrics = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		})
	}
	r.With(api.MetricsAuth(cfg.DevelopmentMode)).Get("/metrics", metrics.ServeHTTP)
}

func mountAPIv1Routes(r chi.Router, cfg *config.Config, h serverHandlers, mods serverModules) {
	r.Route("/api/v1", func(r chi.Router) {
		r.Use(api.RequireIdentity(cfg.DevelopmentMode))
		r.Get("/catalog", h.catalogH.List)
		r.Get("/catalog/{id}", h.catalogH.Get)
		r.Get("/instances", h.instanceH.List)
		r.Post("/instances", h.instanceH.Deploy)
		r.Get("/instances/{id}", h.instanceH.Get)
		r.Delete("/instances/{id}", h.instanceH.Undeploy)
		r.Get("/instances/{id}/history", h.instanceH.History)
		r.Get("/agents", h.agentH.List)
		r.Post("/agents", h.agentH.Register)
		r.Get("/agents/{clientId}", h.agentH.Get)
		r.Delete("/agents/{clientId}", h.agentH.Delete)
		r.Get("/agents/{clientId}/permissions", h.agentH.GetPermissions)
		h.federationH.Mount(r)
		h.userFederationH.Mount(r)
		h.identityH.MountAPI(r)

		for _, module := range mods.enabled {
			module.mount(r)
		}
		r.Get("/modules", moduleDiscovery(mods.registry))
		r.Get("/modules/capabilities", capabilityDiscovery(mods.registry, mods.runtime, mods.available, h.k8sClient, h.runsH))
		mountUsageLedger(r, h.usageH, h.connectedH, h.priceCatalogH)
		mountHookPolicies(r, h.connectedH)
		mountAccessPolicies(r, h.connectedH)
		h.connectedH.MountAccessPoints(r)
		// Mounted with QuotaPlex off too: the first policy is rendered before it can boot.
		r.Get("/quota/deployment-plan", h.connectedH.QuotaDeploymentPlan)
		r.Get("/setup/checks", h.connectedH.SetupChecks)
		if h.billingH != nil {
			h.billingH.Mount(r)
		}
		h.connectedH.MountBudgets(r)
		h.connectedH.MountFleet(r)
		h.connectedH.MountSandboxes(r)
		h.egressH.MountAPI(r)
		h.tenantsH.Mount(r)
		h.auditH.Mount(r)
		h.elevationH.Mount(r)
		if h.meH != nil {
			h.meH.Mount(r)
		}
		if h.topUpH != nil {
			h.topUpH.Mount(r)
		}
		h.memplexH.MountControlPlane(r)
		h.attestationH.Mount(r)
		h.alertsH.Mount(r)
		h.integrationsH.MountAPI(r)
		overviewH := api.NewOverviewHandler(h.connectedH, h.usageH.Ledger, h.store, h.federationH.Bindings)
		overviewH.HomeTenant = h.homeTenant
		overviewH.Retention = cfg.EffectiveUsageRetention()
		overviewH.Mount(r)
		h.marketplaceH.MountAPI(r)
		r.Route("/dashboard", func(r chi.Router) {
			r.Get("/stats", h.dashH.GetStats)
			r.Get("/denials", h.dashH.ListPolicyDenials)
			r.Post("/denials", h.dashH.RecordPolicyDenial)
		})
		mountRunsRoutes(r, h.runsH)
		r.Route("/iam", func(r chi.Router) {
			h.connectedH.MountNativeGovernance(r)
			r.Get("/roles", h.iamH.ListRoles)
			r.Get("/whoami", h.iamH.ResolveIdentity)
			r.Post("/validate-principal", h.iamH.ValidateWIFPrincipal)
			r.Get("/role-bindings", h.iamH.ListRoleBindings)
			r.Post("/role-bindings", h.iamH.CreateRoleBinding)
			r.Get("/role-bindings/{id}", h.iamH.GetRoleBinding)
			r.Put("/role-bindings/{id}", h.iamH.UpdateRoleBinding)
			r.Delete("/role-bindings/{id}", h.iamH.DeleteRoleBinding)
		})
	})
}

func mountRunsRoutes(r chi.Router, runsH *api.RunsHandler) {
	r.Route("/runs", func(r chi.Router) {
		r.Use(api.RequireTenant)
		read := api.RequireRunsScope("read")
		r.With(read).Get("/", runsH.List)
		r.With(read).Get("/_health", runsH.Health)
		r.Group(func(r chi.Router) {
			r.Use(read, runsH.RunVisible)
			r.Get("/{run_id}", runsH.Get)
			r.Get("/{run_id}/events", runsH.Events)
			r.Get("/{run_id}/effects", runsH.Effects)
			r.Get("/{run_id}/obligations", runsH.Obligations)
			r.Get("/{run_id}/budgets", runsH.Budgets)
			r.Get("/{run_id}/operator-audit", runsH.ListOperatorAudit)
		})
		idempotent := api.Idempotency(runsActionFromPath)
		for action, handler := range map[string]http.HandlerFunc{"redrive": runsH.Redrive, "reconcile": runsH.Reconcile, "cancel": runsH.Cancel, "signal": runsH.Signal, "compensate": runsH.Compensate, "compact": runsH.Compact} {
			r.With(api.RequireRunsScope(action), runsH.RunVisible, idempotent).Post("/{run_id}/"+action, handler)
		}
	})
}

func mountAuxiliaryRoutes(r chi.Router, cfg *config.Config, h serverHandlers, mods serverModules, closers *[]func()) error {
	r.Route("/auth", func(r chi.Router) {
		r.With(api.RequireIdentity(cfg.DevelopmentMode)).Get("/consent", h.authH.ConsentGet)
		r.With(api.RequireIdentity(cfg.DevelopmentMode)).Post("/consent", h.authH.ConsentAccept)
		r.With(api.BearerToken("AUTH_HOOK_TOKEN")).Post("/token-hook", h.authH.TokenHook)
		r.Get("/login", h.authH.LoginRedirect)
		r.With(api.RequireIdentity(cfg.DevelopmentMode), api.RequireRole(models.RoleAdmin)).Get("/users/{userId}/scopes", h.authH.GetUserScopes)
		r.With(api.RequireIdentity(cfg.DevelopmentMode), api.RequireRole(models.RoleAdmin)).Put("/users/{userId}/scopes", h.authH.SetUserScopes)
	})
	runStream := api.RequireRunsScope("read")(h.runsH.RunVisible(http.HandlerFunc(h.sseH.Stream)))
	r.With(api.RequireIdentity(cfg.DevelopmentMode)).Get("/events/stream", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("run_id") {
			runStream.ServeHTTP(w, r)
			return
		}
		h.sseH.Stream(w, r)
	})
	addIPRateLimit := func(rps float64, burst int) func(http.Handler) http.Handler {
		mw, closeLimiter := api.IPRateLimitWithClose(rps, burst)
		if closers != nil {
			*closers = append(*closers, closeLimiter)
		}
		return mw
	}
	r.Group(func(r chi.Router) {
		r.Use(api.BearerToken("TAPE_INGEST_TOKEN"))
		r.Use(addIPRateLimit(parseFloatEnv("TAPE_INGEST_RPS", 1000), parseIntEnv("TAPE_INGEST_BURST", 1000)))
		r.Post("/internal/tape/events", h.runsH.Ingest)
		r.Post("/internal/projections/rebuild/{run_id}", h.runsH.RebuildProjection)
	})
	r.Group(func(r chi.Router) {
		r.Use(api.BearerToken(api.DenialTokenEnv))
		r.Use(addIPRateLimit(parseFloatEnv("AIPLEX_DENIAL_RPS", 20), parseIntEnv("AIPLEX_DENIAL_BURST", 100)))
		r.Post("/internal/policy-denials", h.dashH.RecordPolicyDenial)
	})
	r.Group(func(r chi.Router) {
		r.Use(addIPRateLimit(parseFloatEnv("ENVOY_AUTHZ_RPS", 500), parseIntEnv("ENVOY_AUTHZ_BURST", 1000)))
		r.Handle(api.EnvoyAuthorizationPath, http.HandlerFunc(h.integrationsH.EnvoyAuthorize))
		r.Handle(api.EnvoyAuthorizationPath+"/*", http.HandlerFunc(h.integrationsH.EnvoyAuthorize))
	})
	if moduleEnabled(mods.enabled, "mcplex") {
		r.With(api.RequireIdentity(cfg.DevelopmentMode)).Get("/v0.1/servers", h.catalogH.List)
	}
	h.connectedH.MountAccessPointEndpoints(r, h.a2aGatewayH.MountAP, h.memplexH.MountAccessPoint)
	h.otlpH.Mount(r.With(api.RequireIdentity(cfg.DevelopmentMode)))
	if moduleEnabled(mods.enabled, "a2aplex") {
		r.With(api.RequireIdentity(cfg.DevelopmentMode)).Get("/a2a/{instanceId}/.well-known/agent.json", h.a2aH.GetAgentCard)
	}
	if moduleEnabled(mods.enabled, "skillsplex") {
		r.With(api.RequireIdentity(cfg.DevelopmentMode)).Get("/skills/{instanceId}/.well-known/skills.json", h.skillsH.GetSkillsManifest)
	}
	if moduleEnabled(mods.enabled, "mcplex") && h.connectedH.Tools != nil && cfg.PublicURL != "" {
		metadata, e := h.connectedH.Tools.MetadataHandler(cfg.PublicURL)
		if e != nil {
			return fmt.Errorf("CIMD metadata configuration invalid: %w", e)
		}
		r.Handle("/mcp/client-metadata/*", metadata)
	}
	return nil
}
