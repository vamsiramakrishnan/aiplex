package apiserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog/log"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/catalog"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/deploy"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/internal/registry/sqlstore"
	"github.com/vamsiramakrishnan/aiplex/internal/secrets"
	"github.com/vamsiramakrishnan/aiplex/pkg/a2aprotocol"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/modules"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/skillsplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
	"github.com/vamsiramakrishnan/aiplex/pkg/userfederation"
)

// serverOptions are test seams. Production leaves every field zero and gets
// exactly the wiring main has always used.
type serverOptions struct {
	// store replaces the registry store chosen from configuration.
	store registry.Store
	// identity replaces the identity validator built from configuration.
	identity *auth.WIFValidator
	// tapeAdmin replaces the runtime admin client (tests inject stubs).
	tapeAdmin api.TapeAdmin
	// officialRegistryURL replaces the public MCP registry origin.
	officialRegistryURL string
	// metrics serves GET /metrics (main passes the telemetry exporter's
	// handler; nil serves an empty exposition).
	metrics http.Handler
	// OTel signal export flags reported in posture and whoami.
	tracesExported  bool
	metricsExported bool
	logsExported    bool
	// closers are extra cleanup functions seeded into server.closers for tests.
	closers []func()
	// drain replaces the default DrainGate when set by tests.
	drain *api.DrainGate
}

// server is the fully wired HTTP API. close releases resources acquired while
// building it, in reverse order.
type server struct {
	handler http.Handler
	store   registry.Store
	drain   *api.DrainGate
	closers []func()
}

func (s *server) close() {
	if s == nil {
		return
	}
	for i := len(s.closers) - 1; i >= 0; i-- {
		s.closers[i]()
	}
	s.closers = nil
}

// Development is an explicit mode, not an inference from where the API runs.
// The live client resolves credentials lazily, so API-only deployments can
// start without Kubernetes and report deployment failures when work is requested.
func newDeploymentK8sClient(developmentMode bool) deploy.K8sClient {
	if developmentMode {
		log.Info().Msg("using no-op K8s client (dev mode)")
		return deploy.NewNoOpK8sClient()
	}
	log.Info().Msg("using live K8s client (in-cluster or kubeconfig)")
	return deploy.NewLiveK8sClientConfigured()
}

// newServer builds the router exactly as the process serves it: the same
// middleware order, module selection and route mounts. Tests construct it to
// exercise authorization end to end.
func newServer(ctx context.Context, cfg *config.Config, opts serverOptions) (srv *server, err error) {
	drain := opts.drain
	if drain == nil {
		drain = api.NewDrainGate()
	}
	s := &server{drain: drain, closers: append([]func(){}, opts.closers...)}
	defer func() {
		if err != nil {
			s.close()
			srv = nil
		}
	}()

	// Store — explicit AIPLEX_STORAGE_BACKEND (auto | memory | sqlite | postgres | firestore)
	var store registry.Store
	var resourceStore resources.Store = resources.NewMemoryStore()
	var auditStore audit.Store = audit.NewMemoryStore(0)
	storageBackend := "memory"
	projectID, databaseID := firestoreConfiguration(cfg)

	backendChoice := strings.ToLower(strings.TrimSpace(cfg.StorageBackend))
	if backendChoice == "" {
		backendChoice = "auto"
	}

	switch {
	case opts.store != nil:
		store = opts.store
		if withResources, ok := opts.store.(interface{ ModuleResources() resources.Store }); ok {
			resourceStore = withResources.ModuleResources()
		}
		if withAudit, ok := opts.store.(interface{ AuditStore() audit.Store }); ok {
			auditStore = withAudit.AuditStore()
		}
		if withDialect, ok := opts.store.(interface{ Dialect() sqlstore.Dialect }); ok {
			storageBackend = string(withDialect.Dialect())
		}
	case backendChoice == "postgres" || (backendChoice == "auto" && strings.TrimSpace(cfg.DatabaseURL) != ""):
		if strings.TrimSpace(cfg.DatabaseURL) == "" {
			return nil, fmt.Errorf("AIPLEX_STORAGE_BACKEND=postgres requires AIPLEX_DATABASE_URL")
		}
		pg, perr := sqlstore.Open(ctx, sqlstore.DialectPostgres, cfg.DatabaseURL)
		if perr != nil {
			return nil, fmt.Errorf("postgres store init failed: %w", perr)
		}
		s.closers = append(s.closers, func() { _ = pg.Close() })
		store = pg
		resourceStore = pg.ModuleResources()
		auditStore = pg.AuditStore()
		storageBackend = "postgres"
		log.Info().Msg("using PostgreSQL store")
	case backendChoice == "sqlite" || (backendChoice == "auto" && strings.TrimSpace(cfg.SQLitePath) != ""):
		sqlitePath := strings.TrimSpace(cfg.SQLitePath)
		if sqlitePath == "" {
			return nil, fmt.Errorf("AIPLEX_STORAGE_BACKEND=sqlite requires AIPLEX_SQLITE_PATH")
		}
		sq, serr := sqlstore.Open(ctx, sqlstore.DialectSQLite, sqlitePath)
		if serr != nil {
			return nil, fmt.Errorf("sqlite store init failed: %w", serr)
		}
		s.closers = append(s.closers, func() { _ = sq.Close() })
		store = sq
		resourceStore = sq.ModuleResources()
		auditStore = sq.AuditStore()
		storageBackend = "sqlite"
		log.Info().Str("path", sqlitePath).Msg("using SQLite WAL store")
	case backendChoice == "firestore" || (backendChoice == "auto" && projectID != ""):
		if projectID == "" {
			return nil, fmt.Errorf("AIPLEX_STORAGE_BACKEND=firestore requires GCP_PROJECT")
		}
		fs, ferr := registry.NewFirestoreStore(projectID, databaseID)
		if ferr != nil {
			return nil, fmt.Errorf("firestore init failed: %w", ferr)
		}
		s.closers = append(s.closers, func() { fs.Close() })
		store = fs
		resourceStore = fs.ModuleResources()
		storageBackend = "firestore"
		log.Info().Str("project", projectID).Str("database", databaseID).Msg("using Firestore store")
	case backendChoice == "memory" || backendChoice == "auto":
		store = registry.NewMemoryStore()
		storageBackend = "memory"
		log.Warn().Msg("using in-memory store — data will not persist across restarts")
	default:
		return nil, fmt.Errorf("unsupported AIPLEX_STORAGE_BACKEND %q (expected auto, memory, sqlite, postgres, or firestore)", cfg.StorageBackend)
	}
	s.store = store

	// Seed built-in LLM provider + skill templates unless explicitly disabled,
	// plus any operator-supplied catalog seed file.
	providers := catalog.NewBuiltInProviders()
	builtinSkills := catalog.NewBuiltInSkills()
	if !cfg.CatalogSeedDisabled {
		llmTemplates, err := providers.Fetch(ctx)
		if err != nil {
			return nil, fmt.Errorf("built-in LLM catalog templates failed: %w", err)
		}
		for i := range llmTemplates {
			store.PutTemplate(ctx, &llmTemplates[i])
		}
		skillTemplates, _ := builtinSkills.Fetch(ctx)
		for i := range skillTemplates {
			store.PutTemplate(ctx, &skillTemplates[i])
		}
	}
	if strings.TrimSpace(cfg.CatalogSeedFile) != "" {
		seeded, err := catalog.LoadTemplatesFile(cfg.CatalogSeedFile)
		if err != nil {
			return nil, fmt.Errorf("catalog seed file failed: %w", err)
		}
		for i := range seeded {
			store.PutTemplate(ctx, &seeded[i])
		}
	}

	// Catalog aggregator — remote MCP registry is fetched only when explicitly
	// configured (test seam opts.officialRegistryURL, or cfg.MCPRegistryURL
	// validated and dialed via endpointpolicy).
	sources := []catalog.Source{}
	switch {
	case strings.TrimSpace(opts.officialRegistryURL) != "":
		sources = append(sources, catalog.NewOfficialMCPSource(opts.officialRegistryURL))
	case strings.TrimSpace(cfg.MCPRegistryURL) != "":
		mcpURL, err := url.Parse(strings.TrimSpace(cfg.MCPRegistryURL))
		if err != nil || mcpURL.Scheme == "" || mcpURL.Host == "" {
			return nil, fmt.Errorf("invalid AIPLEX_MCP_REGISTRY_URL %q", cfg.MCPRegistryURL)
		}
		mcpPolicyCfg := endpointpolicy.Config{
			AllowedOrigins: []string{mcpURL.Scheme + "://" + mcpURL.Host},
			AllowLoopback:  cfg.DevelopmentMode,
		}
		mcpPolicy, err := endpointpolicy.New(mcpPolicyCfg)
		if err != nil {
			return nil, fmt.Errorf("configure MCP registry endpoint policy: %w", err)
		}
		if err := mcpPolicy.ValidateURL(strings.TrimSpace(cfg.MCPRegistryURL)); err != nil {
			return nil, fmt.Errorf("validate AIPLEX_MCP_REGISTRY_URL: %w", err)
		}
		mcpClient, err := endpointpolicy.NewClient(mcpPolicyCfg)
		if err != nil {
			return nil, fmt.Errorf("configure MCP registry client: %w", err)
		}
		mcpClient.Timeout = 15 * time.Second
		sources = append(sources, catalog.NewOfficialMCPSourceWithClient(cfg.MCPRegistryURL, mcpClient))
	}
	sources = append(sources,
		catalog.NewLocalSource(store, models.PlaneMCPlex),
		catalog.NewLocalSource(store, models.PlaneA2APlex),
		catalog.NewLocalSource(store, models.PlaneLLMPlex),
		catalog.NewLocalSource(store, models.PlaneSkillsPlex),
	)
	if !cfg.CatalogSeedDisabled {
		sources = append(sources, providers, builtinSkills)
	}
	aggregator := catalog.NewAggregator(sources)

	k8sClient := newDeploymentK8sClient(cfg.DevelopmentMode)
	deployOpts := deploy.Options{
		GatewayNamespace: cfg.GatewayNamespace,
		OAuthIssuer:      cfg.JWTIssuer,
		ClusterDomain:    cfg.ClusterDomain,
		WorkloadPort:     cfg.WorkloadPort,
	}
	engine := deploy.NewEngineWithK8s(store, k8sClient, cfg.TrustDomain, cfg.GatewayName).WithOptions(deployOpts)

	// Auth (Ory Hydra)
	hydraClient := auth.NewHydraClient(cfg.HydraAdminURL)

	wifValidator := opts.identity
	if wifValidator == nil {
		if wifValidator, err = identityValidator(store, cfg); err != nil {
			return nil, fmt.Errorf("identity configuration failed: %w", err)
		}
	}

	if err := bootstrapRoleBindings(ctx, store, cfg.RoleBindingsFile); err != nil {
		return nil, fmt.Errorf("operator role binding configuration failed: %w", err)
	}

	// Secret Manager (optional — nil in local dev)
	sm, err := secrets.NewManager(context.Background(), projectID)
	if err != nil {
		log.Warn().Err(err).Msg("secret manager init failed — secret validation disabled")
	}
	if sm != nil {
		s.closers = append(s.closers, func() { sm.Close() })
	}

	// Handlers
	catalogH := api.NewCatalogHandler(aggregator, store)
	instanceH := api.NewInstanceHandler(store, engine)
	// Development mode without an explicitly configured Hydra keeps agent
	// registrations in the local registry only (no OAuth client is issued);
	// otherwise every registration fails against the default in-cluster URL.
	agentHydra := hydraClient
	if cfg.DevelopmentMode && os.Getenv("HYDRA_ADMIN_URL") == "" {
		agentHydra = nil
		log.Info().Msg("development mode without HYDRA_ADMIN_URL: agent registrations are local only")
	}
	agentH := api.NewAgentHandler(store, agentHydra)
	authH := api.NewAuthHandler(hydraClient, store)
	llmH := api.NewLLMHandler(store, k8sClient, cfg.GatewayName, sm).WithGatewayNamespace(cfg.GatewayNamespace)
	a2aH := api.NewA2AHandler(store)
	skillsH := api.NewSkillsHandler(store)
	dashH := api.NewDashboardHandler(store)
	iamH := api.NewIAMHandler(store, wifValidator)
	moduleRegistry := modules.NewRegistry()
	identityMod := identityplex.NewModule()
	if err := moduleRegistry.Register(&httpModule{descriptor: identityMod.Descriptor(), mount: func(chi.Router) {}, lifecycle: identityMod}); err != nil {
		return nil, fmt.Errorf("register identity: %w", err)
	}
	connectedH, clientH, err := connectedHandlers(resourceStore, sm, cfg)
	if err != nil {
		return nil, fmt.Errorf("connected module configuration failed: %w", err)
	}
	instanceH.Tenant = connectedH.Tenant
	connectedH.ResolveAccess = wifValidator.SyncUserScopes
	connectedH.AccessPoint = accessPointOptions(cfg, store)
	connectedH.Drain = s.drain
	federationH, err := agentFederation(cfg, store, resourceStore, connectedH.Runtime.Config.Network, connectedH.Tenant, wifValidator)
	if err != nil {
		return nil, fmt.Errorf("agent identity federation configuration failed: %w", err)
	}
	userDirectoriesR, secretName, err := userDirectories(connectedH.Runtime, sm, cfg.DevelopmentMode)
	if err != nil {
		return nil, fmt.Errorf("user identity directory configuration failed: %w", err)
	}
	userFederationH, err := userFederation(cfg, resourceStore, connectedH.Runtime.Config.Network, connectedH.Tenant, wifValidator, userDirectoriesR)
	if err != nil {
		return nil, fmt.Errorf("user identity federation configuration failed: %w", err)
	}
	userFederationH.SecretName = secretName
	// Write-time and dry-run overlap detection between the two federation kinds.
	federationH.Providers = userFederationH.Providers
	userFederationH.Bindings = federationH.Bindings

	homeTenant := cfg.TenantID
	if homeTenant == "" && cfg.DevelopmentMode {
		homeTenant = "development"
	}
	var oauthSecrets identityplex.SecretResolver
	switch {
	case sm != nil:
		oauthSecrets = connections.ToolSecrets{Manager: sm}
	case cfg.DevelopmentMode:
		oauthSecrets = connections.DevelopmentToolSecrets{}
	}
	var oauthBroker *identityplex.OAuthBroker
	if sm != nil || cfg.DevelopmentMode {
		sessionStore, sErr := connections.NewDelegatedOAuthSessionStore(sm, cfg.DevelopmentMode)
		if sErr != nil {
			return nil, fmt.Errorf("delegated OAuth session store configuration failed: %w", sErr)
		}
		var oauthHTTP *http.Client
		if connectedH.Runtime != nil && len(connectedH.Runtime.Config.Network.AllowedOrigins) > 0 {
			oauthHTTP = connectedH.Runtime.HTTP
		}
		oauthBroker, err = identityplex.NewOAuthBroker(identityplex.OAuthBrokerConfig{
			HTTP:                 oauthHTTP,
			Secrets:              oauthSecrets,
			Sessions:             sessionStore,
			PendingStatesBackend: identityplex.NewResourcePendingStateStore(resourceStore, 0, nil),
			AllowLoopback:        cfg.DevelopmentMode,
		})
		if err != nil {
			return nil, fmt.Errorf("delegated OAuth broker configuration failed: %w", err)
		}
	}
	if connectedH.Runtime != nil {
		connectedH.Runtime.OAuthBroker = oauthBroker
		connectedH.Runtime.OAuthProfiles = func(pctx context.Context, tenant, profileRef string) (identityplex.OAuthProfile, error) {
			rec, gErr := resourceStore.Get(pctx, tenant, identityplex.KindOAuthProfile, profileRef)
			if gErr != nil {
				return identityplex.OAuthProfile{}, gErr
			}
			var prof identityplex.OAuthProfile
			if uErr := json.Unmarshal(rec.Spec, &prof); uErr != nil {
				return identityplex.OAuthProfile{}, uErr
			}
			if prof.ID == "" {
				prof.ID = rec.ID
			}
			return identityplex.NormalizeOAuthProfileWithOptions(rec.ID, prof, cfg.DevelopmentMode)
		}
	}
	identityH := &api.IdentityPlexHandler{
		Store:         resourceStore,
		Broker:        oauthBroker,
		Tenant:        connectedH.Tenant,
		Development:   cfg.DevelopmentMode,
		DefaultTenant: homeTenant,
		HydraEnabled:  cfg.HydraAdminURL != "" && !(cfg.DevelopmentMode && os.Getenv("HYDRA_ADMIN_URL") == ""),
		PublicURL:     cfg.PublicURL,
		ListUserProviders: func(lctx context.Context, tenant string) ([]userfederation.Provider, error) {
			return userFederationH.Providers.List(lctx, tenant)
		},
	}
	egressH := api.NewEgressCalloutHandlerWithBackend(connectedH, egresscallout.NewResourceReservationStore(resourceStore))

	usageH := configureUsageLedger(store, cfg, connectedH, llmH)
	otlpH, err := configureUsageTelemetry(store, cfg, usageH, connectedH, &s.closers)
	if err != nil {
		return nil, fmt.Errorf("usage telemetry configuration failed: %w", err)
	}
	dashH.Ledger, dashH.Tenant = usageH.Ledger, connectedH.Tenant
	quotaRuntime, err := configureQuota(ctx, cfg, store, connectedH)
	if err != nil {
		return nil, fmt.Errorf("quota module configuration failed: %w", err)
	}
	connectedH.AttachBudgetAdjustments()
	availableModules := builtinModules(llmH, a2aH, skillsH)
	extendConnectedModules(availableModules, connectedH, clientH)
	if quotaRuntime != nil {
		usageH.VisibleQuotaState = func(r *http.Request, tenant, id string) string {
			attempt, status, _ := quotaRuntime.visibleAttempt(connectedH, r, tenant, id)
			if status == http.StatusOK {
				return attempt.Decision.State
			}
			return "unknown"
		}
		availableModules["quotaplex"] = &httpModule{descriptor: quotaRuntime.Descriptor(), mount: func(r chi.Router) { quotaRuntime.mount(r, connectedH) }, lifecycle: quotaRuntime}
	}
	enabledModules, err := selectModules(cfg.EnabledModules, availableModules)
	if err != nil {
		return nil, fmt.Errorf("invalid module configuration: %w", err)
	}
	enabledPlanes := make([]models.Plane, 0, len(enabledModules))
	for _, m := range enabledModules {
		if err := moduleRegistry.Register(m); err != nil {
			return nil, fmt.Errorf("register module: %w", err)
		}
		if usesWorkloadRoutes(m) {
			enabledPlanes = append(enabledPlanes, models.Plane(m.descriptor.Name))
		}
	}
	routes, err := deploy.NewRouteRegistryForPlanesWithOptions(deployOpts, enabledPlanes...)
	if err != nil {
		return nil, fmt.Errorf("configure module routes: %w", err)
	}
	engine.WithRouteRegistry(routes)
	catalogH.WithEnabledPlanes(enabledPlanes...)
	if err := registerExternalModules(moduleRegistry, cfg.ModuleManifest, cfg.DevelopmentMode); err != nil {
		return nil, fmt.Errorf("external module configuration failed: %w", err)
	}
	runtime := modules.NewRuntime(moduleRegistry)
	startCtx, startCancel := context.WithTimeout(ctx, 15*time.Second)
	err = runtime.Start(startCtx)
	startCancel()
	if err != nil {
		return nil, fmt.Errorf("module startup failed: %w", err)
	}
	s.closers = append(s.closers, func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := runtime.Stop(stopCtx); err != nil {
			log.Error().Err(err).Msg("module shutdown failed")
		}
	})

	enabledModuleNames := make([]string, 0, len(enabledModules))
	for _, m := range enabledModules {
		enabledModuleNames = append(enabledModuleNames, m.descriptor.Name)
	}
	sort.Strings(enabledModuleNames)

	platformPosture := func() models.PlatformPosture {
		return models.PlatformPosture{
			StorageBackend:      storageBackend,
			IAPEnabled:          cfg.IAPEnabled,
			OTelTracesExported:  opts.tracesExported,
			OTelMetricsExported: opts.metricsExported,
			OTelLogsExported:    opts.logsExported,
			DevelopmentMode:     cfg.DevelopmentMode,
			// Same rule the validator applies when it matches bindings;
			// read per call because federation is attached after construction.
			RoleBindingPinsRequired: wifValidator.RoleBindingPinsRequired(),
		}
	}
	subsystemProbes := func(pctx context.Context) []api.SubsystemProbe {
		storeHealthy := true
		storeDetail := storageBackend
		if pinger, ok := store.(interface{ Ping(context.Context) error }); ok {
			if err := pinger.Ping(pctx); err != nil {
				storeHealthy = false
				storeDetail = storageBackend + ": unreachable"
			}
		} else if _, err := store.ListInstances(pctx, ""); err != nil {
			storeHealthy = false
			storeDetail = storageBackend + ": unreachable"
		}
		modHealthy := true
		modDetail := fmt.Sprintf("%d enabled", len(enabledModuleNames))
		if err := runtime.Ready(pctx); err != nil {
			modHealthy = false
			modDetail = "module unavailable"
		}
		otelDetail := "otlp receiver only"
		if opts.tracesExported || opts.metricsExported || opts.logsExported {
			parts := []string{}
			if opts.tracesExported {
				parts = append(parts, "traces")
			}
			if opts.metricsExported {
				parts = append(parts, "metrics")
			}
			if opts.logsExported {
				parts = append(parts, "logs")
			}
			otelDetail = "exporting " + strings.Join(parts, ",")
		}
		iapDetail := "disabled"
		if cfg.IAPEnabled {
			iapDetail = "enabled"
		}
		return []api.SubsystemProbe{
			{Name: "storage", Healthy: storeHealthy, Detail: storeDetail},
			{Name: "modules", Healthy: modHealthy, Detail: modDetail},
			{Name: "otel", Healthy: true, Detail: otelDetail},
			{Name: "iap", Healthy: true, Detail: iapDetail},
			{Name: "audit", Healthy: auditStore != nil, Detail: auditProbeDetail(auditStore, storageBackend)},
		}
	}

	tenantsH := &api.TenantsHandler{
		Store:       resourceStore,
		Ledger:      usageH.Ledger,
		Audit:       auditStore,
		Tenant:      connectedH.Tenant,
		HomeTenant:  homeTenant,
		Development: cfg.DevelopmentMode,
	}
	auditH := &api.AuditHandler{
		Store:  auditStore,
		Tenant: connectedH.Tenant,
	}
	alertsH := &api.AlertsHandler{
		Store:       resourceStore,
		Tenant:      connectedH.Tenant,
		Development: cfg.DevelopmentMode,
	}
	alertSecretResolver := func(rctx context.Context, _, ref string) (string, error) {
		if sm == nil {
			return "", fmt.Errorf("secret manager not configured")
		}
		if !strings.HasPrefix(ref, secrets.IDPrefix) {
			return "", fmt.Errorf("secret reference must start with %s", secrets.IDPrefix)
		}
		val, err := sm.GetLatest(rctx, ref)
		if err != nil {
			return "", err
		}
		return string(val), nil
	}
	alertsDispatcher := alerts.NewDispatcher(alertsH.ListTenantWebhooks, alertSecretResolver, cfg.DevelopmentMode)
	alertsH.Dispatcher = alertsDispatcher
	s.closers = append(s.closers, alertsDispatcher.Close)

	alertsSink := alerts.NewDeduplicatingSink(alertsDispatcher, 30*time.Second)
	connectedH.Alerts = alertsSink
	connectedH.MCPSessions = toolexec.NewResourceSessionStore(resourceStore)
	a2aGatewayH := api.NewA2AGatewayHandler(connectedH, a2aprotocol.NewResourceTaskStore(resourceStore))
	marketplaceH := api.NewMarketplaceHandler(connectedH, usageH.Ledger)

	priceCatalogH := &api.PriceCatalogHandler{
		Store:  resourceStore,
		Tenant: connectedH.Tenant,
	}
	integrationsH := &api.IntegrationsHandler{
		PublicURL:       cfg.PublicURL,
		Development:     cfg.DevelopmentMode,
		WIF:             wifValidator,
		Tenant:          connectedH.Tenant,
		Posture:         func(context.Context) models.PlatformPosture { return platformPosture() },
		TenancyMode:     tenantsH.TenancyMode,
		EnabledModules:  enabledModuleNames,
		IAPAudienceHint: cfg.IAPAudience,
		Probes:          subsystemProbes,
		ProjectAccessPoint: func(ctx context.Context, tenant, apID string, group accesspolicy.GroupRef) (accesspolicy.GroupProjection, error) {
			return connectedH.ProjectAccessPointForGroup(ctx, tenant, apID, group, time.Now().UTC())
		},
	}
	iamH.Tenant = connectedH.Tenant
	iamH.HomeTenant = homeTenant
	iamH.DeploymentScoped = deploymentScope(cfg)
	iamH.TenancyMode = func() string { return tenantsH.TenancyMode(context.Background()) }
	iamH.PlatformPosture = platformPosture

	sseH := api.NewSSEHandler(store)
	runsH := api.NewRunsHandler(store)
	if api.TenantOptional() {
		log.Warn().Msg(api.RequireTenantEnv + "=0 — callers with no tenant see every tenant's runs; use only on a single-tenant deployment")
	}
	// Missing Tape configuration leaves run reads available. Operator actions are
	// refused with 503 TAPE_UNAVAILABLE in every mode, development included: the
	// API never answers success for an action it did not send to Tape.
	if opts.tapeAdmin != nil {
		runsH = runsH.WithTapeAdmin(opts.tapeAdmin)
	} else if tapeAdmin, ok := api.NewGRPCTapeAdmin(); ok {
		runsH = runsH.WithTapeAdmin(tapeAdmin)
		s.closers = append(s.closers, func() { tapeAdmin.Close() })
		log.Info().Str("tape_url", os.Getenv("TAPE_URL")).
			Msg("Tape admin client wired (operator actions live)")
		// retention reactor. Ticks every TAPE_RETENTION_INTERVAL
		// (default 15m). Compacts settled runs older than each
		// instance's runtime.retention.compact_after_days; surfaces
		// purge-eligible runs to the projection. Off by default —
		// AIPLEX_RETENTION_ENABLED=1 turns it on (so existing dev
		// stacks don't start compacting unexpectedly).
		if os.Getenv("AIPLEX_RETENTION_ENABLED") == "1" {
			interval := parseDurationEnv("TAPE_RETENTION_INTERVAL", 15*time.Minute)
			retention := api.NewRetentionReactor(store, tapeAdmin, interval)
			retention.Start(ctx)
			s.closers = append(s.closers, func() { retention.Close() })
			log.Info().Dur("interval", interval).Msg("retention reactor started")
		}
	} else {
		runsH = runsH.WithTapeAdmin(api.UnavailableTapeAdmin{})
		log.Warn().Msg("TAPE_URL not set — operator actions are refused (503 TAPE_UNAVAILABLE)")
		if os.Getenv("AIPLEX_RETENTION_ENABLED") == "1" {
			log.Warn().Msg("AIPLEX_RETENTION_ENABLED is set but TAPE_URL is not: the retention reactor is not started")
		}
	}

	// Router
	r := chi.NewRouter()
	r.Use(api.Recover)
	r.Use(api.RequestID)
	r.Use(api.Tracing) // SERVER span; continues a valid inbound traceparent
	r.Use(api.Logger)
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
			case agentInvocation(r):
				limit = cfg.EffectiveMaxAgentBodyBytes()
			case nativeInvocation(r):
				limit = max(cfg.EffectiveMaxModelBodyBytes(), modelapi.MaxMaxBodyBytes)
			}
			api.MaxBody(limit)(next).ServeHTTP(w, r)
		})
	})
	r.Use(api.NativeKeyHeaders)                               // provider-native key headers -> bearer, model routes only
	r.Use(api.WIFAuthMode(wifValidator, cfg.DevelopmentMode)) // Extract WIF identity + sync Dimension B
	// Development mode: refuse unauthenticated requests that came through a
	// proxy or carry non-loopback Host / disallowed Origin headers.
	r.Use(api.RefuseProxiedAnonymousInDevelopment(cfg.DevelopmentMode))
	r.Use(api.RefuseUntrustedHostOrOriginInDevelopment(cfg.DevelopmentMode, corsOrigins...))
	api.SetTrustedProxyHops(cfg.TrustedProxyHops)
	r.Use(api.AuditLogWithStore(auditStore, connectedH.Tenant)) // Log and persist all control-plane mutations
	r.Use(api.RateLimit(cfg.EffectiveCallerRateLimitRPM()))
	r.Use(api.Compress) // Response compression hints
	// Route authorization by mounted pattern (route_policy.go). It needs the
	// verified identity, so it runs after WIFAuthMode.
	r.Use(api.RoutePolicy(r, routePolicy(cfg)))

	// Health (readyz checks store connectivity; ?verbose=true adds subsystem probes)
	healthH := api.NewHealthHandler(store).WithProbes(subsystemProbes)
	r.Get("/healthz", healthH.Liveness)
	r.Get("/readyz", func(w http.ResponseWriter, r *http.Request) {
		if s.drain.Draining() {
			w.Header().Set("Retry-After", "5")
			api.JSON(w, http.StatusServiceUnavailable, map[string]string{
				"status": "draining",
				"code":   api.CodeServerDraining,
			})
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
	identityH.MountRoot(r) // public GET /.well-known/aiplex-auth
	// Prometheus text exposition for an in-cluster scraper: a shared-secret
	// internal route (route_policy.go) that the gateway does not publish.
	metrics := opts.metrics
	if metrics == nil {
		metrics = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		})
	}
	r.With(api.MetricsAuth(cfg.DevelopmentMode)).Get("/metrics", metrics.ServeHTTP)

	// API v1
	r.Route("/api/v1", func(r chi.Router) {
		// Role and tenant-scope checks for every route are in RoutePolicy.
		r.Use(api.RequireIdentity(cfg.DevelopmentMode))
		// Catalog
		r.Get("/catalog", catalogH.List)
		r.Get("/catalog/{id}", catalogH.Get)

		// Instances
		r.Get("/instances", instanceH.List)
		r.Post("/instances", instanceH.Deploy)
		r.Get("/instances/{id}", instanceH.Get)
		r.Delete("/instances/{id}", instanceH.Undeploy)
		r.Get("/instances/{id}/history", instanceH.History)

		// Agents
		r.Get("/agents", agentH.List)
		r.Post("/agents", agentH.Register)
		r.Get("/agents/{clientId}", agentH.Get)
		r.Delete("/agents/{clientId}", agentH.Delete)
		r.Get("/agents/{clientId}/permissions", agentH.GetPermissions)
		federationH.Mount(r)     // cross-cloud agent identity presets, bindings, plans, verify
		userFederationH.Mount(r) // workforce user identity providers, plans, verify
		identityH.MountAPI(r)    // IdentityPlex delegated OAuth profiles and sessions

		for _, module := range enabledModules {
			module.mount(r)
		}
		r.Get("/modules", moduleDiscovery(moduleRegistry))
		r.Get("/modules/capabilities", capabilityDiscovery(moduleRegistry, runtime, availableModules, k8sClient, runsH))
		mountUsageLedger(r, usageH, connectedH, priceCatalogH)
		mountHookPolicies(r, connectedH)   // /api/v1/hooks/policies
		mountAccessPolicies(r, connectedH) // /api/v1/policies
		connectedH.MountAccessPoints(r)    // /api/v1/access-points
		connectedH.MountBudgets(r)         // /api/v1/budgets
		connectedH.MountFleet(r)           // /api/v1/fleet/*
		egressH.MountAPI(r)                // /api/v1/egress/*
		tenantsH.Mount(r)                  // /api/v1/tenant, /api/v1/tenants*
		auditH.Mount(r)                    // /api/v1/audit, /api/v1/audit/export
		alertsH.Mount(r)                   // /api/v1/alerts/*
		integrationsH.MountAPI(r)          // /api/v1/integrations/*, /api/v1/identity/discover, /api/v1/platform/posture
		// Single-pane overview: /api/v1/overview
		overviewH := api.NewOverviewHandler(connectedH, usageH.Ledger, store, federationH.Bindings)
		overviewH.Retention = cfg.EffectiveUsageRetention()
		overviewH.Mount(r)
		marketplaceH.MountAPI(r) // /api/v1/marketplace, /api/v1/marketplace/analytics

		// Dashboard — unified observability
		r.Route("/dashboard", func(r chi.Router) {
			r.Get("/stats", dashH.GetStats)
			r.Get("/denials", dashH.ListPolicyDenials)
			r.Post("/denials", dashH.RecordPolicyDenial)
		})

		// Runs — AIPlex ↔ Tape run timeline.
		// Read-only projection of Tape's journal, indexed by tenant /
		// agent / actor / subject for the Console. Requires
		// aiplex:runs:read at the gateway authz layer; operator
		// actions (redrive / reconcile / cancel / signal / compensate)
		// are under aiplex:runs:* scopes.
		// Multi-tenant enforcement (api.RequireTenant): an identity naming
		// two tenants is always refused; a caller with neither a tenant nor
		// aiplex:runs:read:cross_tenant is refused unless the operator set
		// AIPLEX_REQUIRE_TENANT=0. Development mode serves the local
		// developer every run. List, Health and RunVisible repeat the same
		// decision, so the filter does not depend on this middleware alone.
		// Reads need aiplex:runs:read and each action aiplex:runs:{action},
		// enforced here as well as at the gateway; a run outside the caller's
		// tenant claim answers as missing (RunVisible).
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
			// Operator actions (with idempotency wrap). The
			// Idempotency middleware dedupes double-clicks for 5 minutes; it
			// runs after the grant and visibility checks so a cached reply is
			// never served to a caller who may not act on the run.
			idempotent := api.Idempotency(runsActionFromPath)
			for action, handler := range map[string]http.HandlerFunc{"redrive": runsH.Redrive, "reconcile": runsH.Reconcile, "cancel": runsH.Cancel, "signal": runsH.Signal, "compensate": runsH.Compensate, "compact": runsH.Compact} {
				r.With(api.RequireRunsScope(action), runsH.RunVisible, idempotent).Post("/{run_id}/"+action, handler)
			}
		})

		// IAM — role bindings, WIF identity resolution
		r.Route("/iam", func(r chi.Router) {
			connectedH.MountNativeGovernance(r)
			r.Get("/roles", iamH.ListRoles)
			r.Get("/whoami", iamH.ResolveIdentity)
			r.Post("/validate-principal", iamH.ValidateWIFPrincipal)
			r.Get("/role-bindings", iamH.ListRoleBindings)
			r.Post("/role-bindings", iamH.CreateRoleBinding)
			r.Get("/role-bindings/{id}", iamH.GetRoleBinding)
			r.Put("/role-bindings/{id}", iamH.UpdateRoleBinding)
			r.Delete("/role-bindings/{id}", iamH.DeleteRoleBinding)
		})
	})

	// Auth webhooks (Hydra consent + token hook)
	r.Route("/auth", func(r chi.Router) {
		r.With(api.RequireIdentity(cfg.DevelopmentMode)).Get("/consent", authH.ConsentGet)
		r.With(api.RequireIdentity(cfg.DevelopmentMode)).Post("/consent", authH.ConsentAccept)
		r.With(api.BearerToken("AUTH_HOOK_TOKEN")).Post("/token-hook", authH.TokenHook)
		r.Get("/login", authH.LoginRedirect)
		r.With(api.RequireIdentity(cfg.DevelopmentMode), api.RequireRole(models.RoleAdmin)).Get("/users/{userId}/scopes", authH.GetUserScopes)
		r.With(api.RequireIdentity(cfg.DevelopmentMode), api.RequireRole(models.RoleAdmin)).Put("/users/{userId}/scopes", authH.SetUserScopes)
	})

	// Server-Sent Events for live dashboard
	// Per-run mode (?run_id=) streams a run's journal: the same grant and
	// tenant visibility as GET /api/v1/runs/{run_id}/events.
	runStream := api.RequireRunsScope("read")(runsH.RunVisible(http.HandlerFunc(sseH.Stream)))
	r.With(api.RequireIdentity(cfg.DevelopmentMode)).Get("/events/stream", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("run_id") {
			runStream.ServeHTTP(w, r)
			return
		}
		sseH.Stream(w, r)
	})

	// AIPlex ↔ Tape audit ingestion. Tape's outbox relay POSTs
	// here; AIPlex dedupes on (run_id, seq), quarantines unknown
	// agents, and updates the ExecutionRun projection. See
	// internal/api/runs.go and docs/guides/tape-runtime.md.
	//
	// Layers: bearer token (TAPE_INGEST_TOKEN) + per-IP rate
	// limit (TAPE_INGEST_RPS, default 1000). Defence-in-depth so a
	// misbehaving outbox can't flood projection storage and an
	// unauthorized writer can't poison the audit trail.
	r.Group(func(r chi.Router) {
		r.Use(api.BearerToken("TAPE_INGEST_TOKEN"))
		r.Use(api.IPRateLimit(parseFloatEnv("TAPE_INGEST_RPS", 1000), parseIntEnv("TAPE_INGEST_BURST", 1000)))
		r.Post("/internal/tape/events", runsH.Ingest)
		r.Post("/internal/projections/rebuild/{run_id}", runsH.RebuildProjection)
	})

	// Authorization denials reported by the authz sidecar. Same guard style as
	// the Tape routes: a shared bearer secret (AIPLEX_DENIAL_TOKEN, a Secret
	// reference in the chart; 503 while unset) and a per-source rate limit. The
	// handler adds a body limit, a closed schema and a global limit.
	r.Group(func(r chi.Router) {
		r.Use(api.BearerToken(api.DenialTokenEnv))
		r.Use(api.IPRateLimit(parseFloatEnv("AIPLEX_DENIAL_RPS", 20), parseIntEnv("AIPLEX_DENIAL_BURST", 100)))
		r.Post("/internal/policy-denials", dashH.RecordPolicyDenial)
	})

	// Unified EnvoyLite / Envoy Gateway HTTP ext_authz endpoint.
	// The caller's verified identity authenticates this body-independent check;
	// a shared secret cannot occupy the same Authorization header. HTTP ext_authz
	// prepends its path_prefix to the original path and retains its method.
	// Every suffix reaches this one identity-only handler, never execution.
	r.Group(func(r chi.Router) {
		r.Use(api.IPRateLimit(parseFloatEnv("ENVOY_AUTHZ_RPS", 500), parseIntEnv("ENVOY_AUTHZ_BURST", 1000)))
		r.Handle(api.EnvoyAuthorizationPath, http.HandlerFunc(integrationsH.EnvoyAuthorize))
		r.Handle(api.EnvoyAuthorizationPath+"/*", http.HandlerFunc(integrationsH.EnvoyAuthorize))
	})

	// MCP sub-registry (v0.1 spec)
	if moduleEnabled(enabledModules, "mcplex") {
		r.With(api.RequireIdentity(cfg.DevelopmentMode)).Get("/v0.1/servers", catalogH.List)
	}

	// Access points: /ap/{id}/… model, MCP, catalog, skill, and A2A protocol endpoints.
	connectedH.MountAccessPointEndpoints(r, a2aGatewayH.MountAP)

	// OTLP receiver for harness telemetry: /otlp/v1/{logs,metrics,traces}.
	// Any verified caller may report its own telemetry (route_policy.go).
	otlpH.Mount(r.With(api.RequireIdentity(cfg.DevelopmentMode)))

	// A2A Agent Card discovery (per-instance)
	if moduleEnabled(enabledModules, "a2aplex") {
		r.With(api.RequireIdentity(cfg.DevelopmentMode)).Get("/a2a/{instanceId}/.well-known/agent.json", a2aH.GetAgentCard)
	}

	// SkillsPlex skills manifest (per-instance)
	if moduleEnabled(enabledModules, "skillsplex") {
		r.With(api.RequireIdentity(cfg.DevelopmentMode)).Get("/skills/{instanceId}/.well-known/skills.json", skillsH.GetSkillsManifest)
	}

	if moduleEnabled(enabledModules, "mcplex") && connectedH.Tools != nil && cfg.PublicURL != "" {
		metadata, e := connectedH.Tools.MetadataHandler(cfg.PublicURL)
		if e != nil {
			return nil, fmt.Errorf("CIMD metadata configuration invalid: %w", e)
		}
		r.Handle("/mcp/client-metadata/*", metadata)
	}

	s.handler = r
	return s, nil
}

// auditProbeDetail names where the audit log is kept. Only the SQL backends persist it; with any other backend,
// Firestore included, it stays in memory and is lost on restart, so the probe must not name the storage backend.
func auditProbeDetail(store audit.Store, storageBackend string) string {
	if _, inMemory := store.(*audit.MemoryStore); inMemory {
		return "memory"
	}
	return storageBackend
}
