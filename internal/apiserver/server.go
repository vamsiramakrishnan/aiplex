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
	"github.com/vamsiramakrishnan/aiplex/pkg/attestation"
	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
	"github.com/vamsiramakrishnan/aiplex/pkg/elevation"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/memplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/modules"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/receipts"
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

type serverStorage struct {
	store     registry.Store
	resources resources.Store
	audit     audit.Store
	backend   string
	projectID string
}

type serverInfra struct {
	k8sClient    deploy.K8sClient
	deployOpts   deploy.Options
	engine       *deploy.Engine
	hydraClient  *auth.HydraClient
	wifValidator *auth.WIFValidator
	sm           *secrets.Manager
}

type serverModules struct {
	registry     *modules.Registry
	runtime      *modules.Runtime
	available    map[string]*httpModule
	enabled      []*httpModule
	enabledNames []string
}

type serverHandlers struct {
	homeTenant      string
	store           registry.Store
	auditStore      audit.Store
	k8sClient       deploy.K8sClient
	catalogH        *api.CatalogHandler
	instanceH       *api.InstanceHandler
	agentH          *api.AgentHandler
	authH           *api.AuthHandler
	llmH            *api.LLMHandler
	a2aH            *api.A2AHandler
	skillsH         *api.SkillsHandler
	dashH           *api.DashboardHandler
	iamH            *api.IAMHandler
	connectedH      *api.ConnectedHandler
	clientH         *api.ClientHandler
	federationH     *api.AgentFederationHandler
	userFederationH *api.UserIdentityProviderHandler
	identityH       *api.IdentityPlexHandler
	egressH         *api.EgressCalloutHandler
	usageH          *api.UsageHandler
	otlpH           *api.OTLPHandler
	tenantsH        *api.TenantsHandler
	auditH          *api.AuditHandler
	alertsH         *api.AlertsHandler
	a2aGatewayH     *api.A2AGatewayHandler
	marketplaceH    *api.MarketplaceHandler
	priceCatalogH   *api.PriceCatalogHandler
	integrationsH   *api.IntegrationsHandler
	sseH            *api.SSEHandler
	runsH           *api.RunsHandler
	elevationH      *api.ElevationHandler
	memplexH        *api.MemPlexHandler
	attestationH    *api.AttestationHandler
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

	st, err := openServerStorage(ctx, cfg, opts, s)
	if err != nil {
		return nil, err
	}
	s.store = st.store

	aggregator, err := buildCatalogAggregator(ctx, cfg, opts, st.store)
	if err != nil {
		return nil, err
	}

	infra, err := initServerInfra(ctx, cfg, opts, st.store, st.projectID, s)
	if err != nil {
		return nil, err
	}

	h, mods, err := initServerHandlersAndModules(ctx, cfg, opts, st, infra, aggregator, s)
	if err != nil {
		return nil, err
	}

	platformPosture, subsystemProbes := buildPlatformProbes(cfg, opts, st, infra.wifValidator, mods)
	h.integrationsH.EnabledModules = mods.enabledNames
	h.integrationsH.Posture = func(context.Context) models.PlatformPosture { return platformPosture() }
	h.integrationsH.Probes = subsystemProbes
	h.iamH.PlatformPosture = platformPosture

	r := chi.NewRouter()
	mountServerMiddleware(r, cfg, h.connectedH, h.otlpH, infra.wifValidator, st.audit)
	mountHealthAndMetrics(r, cfg, opts, s, st.store, mods.runtime, h.identityH, subsystemProbes)
	mountAPIv1Routes(r, cfg, h, mods)
	if err := mountAuxiliaryRoutes(r, cfg, h, mods, &s.closers); err != nil {
		return nil, err
	}

	s.handler = r
	return s, nil
}

func openSQLStorage(ctx context.Context, dialect sqlstore.Dialect, dsn string, s *server) (registry.Store, resources.Store, audit.Store, error) {
	sq, err := sqlstore.Open(ctx, dialect, dsn)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%s store init failed: %w", dialect, err)
	}
	s.closers = append(s.closers, func() { _ = sq.Close() })
	return sq, sq.ModuleResources(), sq.AuditStore(), nil
}

func applyTestStoreOptions(src registry.Store, res resources.Store, aud audit.Store) (resources.Store, audit.Store, string) {
	backend := "memory"
	if withResources, ok := src.(interface{ ModuleResources() resources.Store }); ok {
		res = withResources.ModuleResources()
	}
	if withAudit, ok := src.(interface{ AuditStore() audit.Store }); ok {
		aud = withAudit.AuditStore()
	}
	if withDialect, ok := src.(interface{ Dialect() sqlstore.Dialect }); ok {
		backend = string(withDialect.Dialect())
	}
	return res, aud, backend
}

func openServerStorage(ctx context.Context, cfg *config.Config, opts serverOptions, s *server) (serverStorage, error) {
	st := serverStorage{
		resources: resources.NewMemoryStore(),
		audit:     audit.NewMemoryStore(0),
		backend:   "memory",
	}
	st.projectID, _ = firestoreConfiguration(cfg)
	_, databaseID := firestoreConfiguration(cfg)

	choice := strings.ToLower(strings.TrimSpace(cfg.StorageBackend))
	if choice == "" {
		choice = "auto"
	}
	if choice == "auto" {
		switch {
		case strings.TrimSpace(cfg.DatabaseURL) != "":
			choice = "postgres"
		case strings.TrimSpace(cfg.SQLitePath) != "":
			choice = "sqlite"
		case st.projectID != "":
			choice = "firestore"
		default:
			choice = "memory"
		}
	}

	var err error
	switch {
	case opts.store != nil:
		st.store = opts.store
		st.resources, st.audit, st.backend = applyTestStoreOptions(opts.store, st.resources, st.audit)
	case choice == "postgres":
		if strings.TrimSpace(cfg.DatabaseURL) == "" {
			return serverStorage{}, fmt.Errorf("AIPLEX_STORAGE_BACKEND=postgres requires AIPLEX_DATABASE_URL")
		}
		st.store, st.resources, st.audit, err = openSQLStorage(ctx, sqlstore.DialectPostgres, cfg.DatabaseURL, s)
		if err != nil {
			return serverStorage{}, err
		}
		st.backend = "postgres"
		log.Info().Msg("using PostgreSQL store")
	case choice == "sqlite":
		sqlitePath := strings.TrimSpace(cfg.SQLitePath)
		if sqlitePath == "" {
			return serverStorage{}, fmt.Errorf("AIPLEX_STORAGE_BACKEND=sqlite requires AIPLEX_SQLITE_PATH")
		}
		st.store, st.resources, st.audit, err = openSQLStorage(ctx, sqlstore.DialectSQLite, sqlitePath, s)
		if err != nil {
			return serverStorage{}, err
		}
		st.backend = "sqlite"
		log.Info().Str("path", sqlitePath).Msg("using SQLite WAL store")
	case choice == "firestore":
		if st.projectID == "" {
			return serverStorage{}, fmt.Errorf("AIPLEX_STORAGE_BACKEND=firestore requires GCP_PROJECT")
		}
		fs, ferr := registry.NewFirestoreStore(st.projectID, databaseID)
		if ferr != nil {
			return serverStorage{}, fmt.Errorf("firestore init failed: %w", ferr)
		}
		s.closers = append(s.closers, func() { fs.Close() })
		st.store, st.resources, st.audit, st.backend = fs, fs.ModuleResources(), fs.AuditStore(), "firestore"
		log.Info().Str("project", st.projectID).Str("database", databaseID).Msg("using Firestore store")
	case choice == "memory":
		st.store, st.backend = registry.NewMemoryStore(), "memory"
		log.Warn().Msg("using in-memory store — data will not persist across restarts")
	default:
		return serverStorage{}, fmt.Errorf("unsupported AIPLEX_STORAGE_BACKEND %q (expected auto, memory, sqlite, postgres, or firestore)", cfg.StorageBackend)
	}
	return st, nil
}

func buildCatalogAggregator(ctx context.Context, cfg *config.Config, opts serverOptions, store registry.Store) (*catalog.Aggregator, error) {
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

	sources := []catalog.Source{}
	switch {
	case strings.TrimSpace(opts.officialRegistryURL) != "":
		sources = append(sources, catalog.NewOfficialMCPSource(opts.officialRegistryURL))
	case strings.TrimSpace(cfg.MCPRegistryURL) != "":
		mcpClient, err := configuredMCPRegistryClient(cfg)
		if err != nil {
			return nil, err
		}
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
	return catalog.NewAggregator(sources), nil
}

func configuredMCPRegistryClient(cfg *config.Config) (*http.Client, error) {
	rawURL := strings.TrimSpace(cfg.MCPRegistryURL)
	mcpURL, err := url.Parse(rawURL)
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
	if err := mcpPolicy.ValidateURL(rawURL); err != nil {
		return nil, fmt.Errorf("validate AIPLEX_MCP_REGISTRY_URL: %w", err)
	}
	mcpClient, err := endpointpolicy.NewClient(mcpPolicyCfg)
	if err != nil {
		return nil, fmt.Errorf("configure MCP registry client: %w", err)
	}
	mcpClient.Timeout = 15 * time.Second
	return mcpClient, nil
}

func initServerInfra(ctx context.Context, cfg *config.Config, opts serverOptions, store registry.Store, projectID string, s *server) (serverInfra, error) {
	k8sClient := newDeploymentK8sClient(cfg.DevelopmentMode)
	deployOpts := deploy.Options{
		GatewayNamespace: cfg.GatewayNamespace,
		OAuthIssuer:      cfg.JWTIssuer,
		ClusterDomain:    cfg.ClusterDomain,
		WorkloadPort:     cfg.WorkloadPort,
	}
	engine := deploy.NewEngineWithK8s(store, k8sClient, cfg.TrustDomain, cfg.GatewayName).WithOptions(deployOpts)
	hydraClient := auth.NewHydraClient(cfg.HydraAdminURL)

	wifValidator := opts.identity
	if wifValidator == nil {
		var err error
		if wifValidator, err = identityValidator(store, cfg); err != nil {
			return serverInfra{}, fmt.Errorf("identity configuration failed: %w", err)
		}
	}
	if err := bootstrapRoleBindings(ctx, store, cfg.RoleBindingsFile); err != nil {
		return serverInfra{}, fmt.Errorf("operator role binding configuration failed: %w", err)
	}

	sm, err := secrets.NewManager(context.Background(), projectID)
	if err != nil {
		log.Warn().Err(err).Msg("secret manager init failed — secret validation disabled")
	}
	if sm != nil {
		s.closers = append(s.closers, func() { sm.Close() })
	}
	return serverInfra{
		k8sClient:    k8sClient,
		deployOpts:   deployOpts,
		engine:       engine,
		hydraClient:  hydraClient,
		wifValidator: wifValidator,
		sm:           sm,
	}, nil
}

func buildAlerting(resourceStore resources.Store, tenant api.TenantResolver, sm *secrets.Manager, development bool, s *server) (*api.AlertsHandler, alerts.EventSink) {
	alertsH := &api.AlertsHandler{
		Store:       resourceStore,
		Tenant:      tenant,
		Development: development,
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
	alertsDispatcher := alerts.NewDispatcher(alertsH.ListTenantWebhooks, alertSecretResolver, development)
	alertsH.Dispatcher = alertsDispatcher
	s.closers = append(s.closers, alertsDispatcher.Close)
	return alertsH, alerts.NewDeduplicatingSink(alertsDispatcher, 30*time.Second)
}

func configureDelegatedOAuth(cfg *config.Config, resourceStore resources.Store, sm *secrets.Manager, connectedH *api.ConnectedHandler) (*identityplex.OAuthBroker, error) {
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
		var err error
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
	return oauthBroker, nil
}

func initFederationAndIdentity(
	cfg *config.Config,
	st serverStorage,
	infra serverInfra,
	tenantsRes tenantResolution,
	connectedH *api.ConnectedHandler,
) (*api.AgentFederationHandler, *api.UserIdentityProviderHandler, *api.IdentityPlexHandler, error) {
	federationH, err := agentFederation(cfg, st.store, st.resources, connectedH.Runtime.Config.Network, connectedH.Tenant, infra.wifValidator)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("agent identity federation configuration failed: %w", err)
	}
	userDirectoriesR, secretName, err := userDirectories(connectedH.Runtime, infra.sm, cfg.DevelopmentMode)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("user identity directory configuration failed: %w", err)
	}
	userFederationH, err := userFederation(cfg, st.resources, connectedH.Runtime.Config.Network, connectedH.Tenant, infra.wifValidator, userDirectoriesR)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("user identity federation configuration failed: %w", err)
	}
	userFederationH.SecretName = secretName
	// Write-time and dry-run overlap detection between the two federation kinds.
	federationH.Providers = userFederationH.Providers
	userFederationH.Bindings = federationH.Bindings

	oauthBroker, err := configureDelegatedOAuth(cfg, st.resources, infra.sm, connectedH)
	if err != nil {
		return nil, nil, nil, err
	}
	identityH := &api.IdentityPlexHandler{
		Store:         st.resources,
		Broker:        oauthBroker,
		Tenant:        connectedH.Tenant,
		TenantGate:    connectedH.TenantGate,
		Development:   cfg.DevelopmentMode,
		DefaultTenant: tenantsRes.homeTenant,
		HydraEnabled:  cfg.HydraAdminURL != "" && !(cfg.DevelopmentMode && os.Getenv("HYDRA_ADMIN_URL") == ""),
		PublicURL:     cfg.PublicURL,
		ListUserProviders: func(lctx context.Context, tenant string) ([]userfederation.Provider, error) {
			return userFederationH.Providers.List(lctx, tenant)
		},
	}
	return federationH, userFederationH, identityH, nil
}

func initServerHandlersAndModules(
	ctx context.Context,
	cfg *config.Config,
	opts serverOptions,
	st serverStorage,
	infra serverInfra,
	aggregator *catalog.Aggregator,
	s *server,
) (serverHandlers, serverModules, error) {
	tenantsRes, err := newTenantResolution(st.resources, cfg)
	if err != nil {
		return serverHandlers{}, serverModules{}, fmt.Errorf("connected module configuration failed: %w", err)
	}
	alertsH, alertsSink := buildAlerting(st.resources, tenantsRes.resolve, infra.sm, cfg.DevelopmentMode, s)

	connectedH, clientH, err := connectedHandlers(connectedDeps{
		Store:         st.resources,
		Secrets:       infra.sm,
		Config:        cfg,
		Tenants:       tenantsRes,
		ResolveAccess: infra.wifValidator.SyncUserScopes,
		AccessPoint:   accessPointOptions(cfg, st.store),
		Drain:         s.drain,
		Alerts:        alertsSink,
		MCPSessions:   toolexec.NewResourceSessionStore(st.resources),
	})
	if err != nil {
		return serverHandlers{}, serverModules{}, fmt.Errorf("connected module configuration failed: %w", err)
	}

	federationH, userFederationH, identityH, err := initFederationAndIdentity(cfg, st, infra, tenantsRes, connectedH)
	if err != nil {
		return serverHandlers{}, serverModules{}, err
	}

	agentHydra := infra.hydraClient
	if cfg.DevelopmentMode && os.Getenv("HYDRA_ADMIN_URL") == "" {
		agentHydra = nil
		log.Info().Msg("development mode without HYDRA_ADMIN_URL: agent registrations are local only")
	}
	llmH := api.NewLLMHandler(st.store, infra.k8sClient, cfg.GatewayName, infra.sm).WithGatewayNamespace(cfg.GatewayNamespace)
	usageH := configureUsageLedger(st.store, cfg, connectedH, llmH)
	otlpH, err := configureUsageTelemetry(st.store, cfg, usageH, connectedH, &s.closers)
	if err != nil {
		return serverHandlers{}, serverModules{}, fmt.Errorf("usage telemetry configuration failed: %w", err)
	}
	dashH := api.NewDashboardHandler(st.store)
	dashH.Ledger, dashH.Tenant = usageH.Ledger, connectedH.Tenant

	quotaRuntime, err := configureQuota(ctx, cfg, st.store, connectedH)
	if err != nil {
		return serverHandlers{}, serverModules{}, fmt.Errorf("quota module configuration failed: %w", err)
	}
	wireQuotaUnknownExposureAlerts(quotaRuntime, alertsSink, &s.closers)
	connectedH.AttachBudgetAdjustments()
	connectedH.Elevations = elevation.NewStore(st.resources)
	connectedH.MemPlex = memplex.NewService(st.resources, memplex.WithHook(api.DefaultMemPlexHook()))
	attStore, err := buildAttestationStore(cfg, st.resources)
	if err != nil {
		return serverHandlers{}, serverModules{}, fmt.Errorf("attestation configuration failed: %w", err)
	}
	usageH.Attestations = attStore
	auditSigner, err := buildAuditSigner(cfg)
	if err != nil {
		return serverHandlers{}, serverModules{}, fmt.Errorf("audit signer configuration failed: %w", err)
	}

	h := buildHandlerBundle(cfg, opts, st, infra, tenantsRes, aggregator, llmH, usageH, otlpH, dashH, connectedH, clientH, federationH, userFederationH, identityH, alertsH, auditSigner, agentHydra, s)
	mods, err := initServerModules(ctx, cfg, infra.engine, infra.deployOpts, h, quotaRuntime, s)
	if err != nil {
		return serverHandlers{}, serverModules{}, err
	}
	return h, mods, nil
}

type quotaUnknownBreach struct {
	tenant string
	scan   quotaplex.UnknownExposure
}

func wireQuotaUnknownExposureAlerts(m *quotaRuntime, sink alerts.EventSink, closers *[]func()) {
	if m == nil || sink == nil || closers == nil {
		return
	}
	interval := m.interval
	if interval <= 0 {
		interval = 5 * time.Second
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	lastSeen := make(map[string]time.Time, len(m.workers))
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				emitQuotaUnknownExposureAlerts(m, sink, lastSeen)
			}
		}
	}()
	*closers = append(*closers, func() {
		cancel()
		<-done
	})
}

func emitQuotaUnknownExposureAlerts(m *quotaRuntime, sink alerts.EventSink, lastSeen map[string]time.Time) {
	if m == nil || sink == nil {
		return
	}
	var breaches []quotaUnknownBreach
	m.unknownMu.Lock()
	warnAfter := m.warnAfter
	for i := range m.workers {
		w := &m.workers[i]
		if w.unknown == nil || w.completedAt.IsZero() {
			continue
		}
		if prev, ok := lastSeen[w.tenant]; ok && !w.completedAt.After(prev) {
			continue
		}
		if lastSeen != nil {
			lastSeen[w.tenant] = w.completedAt
		}
		age, known := w.unknown.OldestAge()
		if w.unknown.Attempts > 0 && (!known || age > warnAfter) {
			cp := *w.unknown
			cp.Exposure = append([]quotaplex.HeldExposure(nil), w.unknown.Exposure...)
			breaches = append(breaches, quotaUnknownBreach{tenant: w.tenant, scan: cp})
		}
	}
	m.unknownMu.Unlock()
	for _, b := range breaches {
		api.EmitUnknownExposureAlert(sink, b.tenant, b.scan, warnAfter)
	}
}

func buildHandlerBundle(
	cfg *config.Config,
	opts serverOptions,
	st serverStorage,
	infra serverInfra,
	tenantsRes tenantResolution,
	aggregator *catalog.Aggregator,
	llmH *api.LLMHandler,
	usageH *api.UsageHandler,
	otlpH *api.OTLPHandler,
	dashH *api.DashboardHandler,
	connectedH *api.ConnectedHandler,
	clientH *api.ClientHandler,
	federationH *api.AgentFederationHandler,
	userFederationH *api.UserIdentityProviderHandler,
	identityH *api.IdentityPlexHandler,
	alertsH *api.AlertsHandler,
	auditSigner *receipts.Ed25519Signer,
	agentHydra *auth.HydraClient,
	s *server,
) serverHandlers {
	instanceH := api.NewInstanceHandler(st.store, infra.engine)
	instanceH.Tenant = connectedH.Tenant
	tenantsH := &api.TenantsHandler{
		Store: st.resources, Ledger: usageH.Ledger, Audit: st.audit,
		Tenant: connectedH.Tenant, HomeTenant: tenantsRes.homeTenant, Development: cfg.DevelopmentMode,
	}
	iamH := api.NewIAMHandler(st.store, infra.wifValidator)
	iamH.Tenant = connectedH.Tenant
	iamH.HomeTenant = tenantsRes.homeTenant
	iamH.DeploymentScoped = deploymentScope(cfg)
	iamH.TenancyMode = func() string { return tenantsH.TenancyMode(context.Background()) }

	agentH := api.NewAgentHandler(st.store, agentHydra)
	agentH.Tenant = connectedH.Tenant
	agentH.HomeTenant = tenantsRes.homeTenant
	authH := api.NewAuthHandler(infra.hydraClient, st.store)
	authH.Tenant = connectedH.Tenant
	authH.HomeTenant = tenantsRes.homeTenant

	return serverHandlers{
		homeTenant: tenantsRes.homeTenant,
		store:      st.store, auditStore: st.audit, k8sClient: infra.k8sClient,
		catalogH: api.NewCatalogHandler(aggregator, st.store), instanceH: instanceH,
		agentH: agentH, authH: authH,
		llmH: llmH, a2aH: api.NewA2AHandler(st.store), skillsH: api.NewSkillsHandler(st.store),
		dashH: dashH, iamH: iamH, connectedH: connectedH, clientH: clientH,
		federationH: federationH, userFederationH: userFederationH, identityH: identityH,
		egressH: api.NewEgressCalloutHandlerWithBackend(connectedH, egresscallout.NewResourceReservationStore(st.resources)),
		usageH:  usageH, otlpH: otlpH, tenantsH: tenantsH,
		auditH: &api.AuditHandler{Store: st.audit, Tenant: connectedH.Tenant, Signer: auditSigner}, alertsH: alertsH,
		a2aGatewayH:   api.NewA2AGatewayHandler(connectedH, a2aprotocol.NewResourceTaskStore(st.resources)),
		marketplaceH:  api.NewMarketplaceHandler(connectedH, usageH.Ledger),
		priceCatalogH: &api.PriceCatalogHandler{Store: st.resources, Tenant: connectedH.Tenant},
		integrationsH: &api.IntegrationsHandler{
			PublicURL: cfg.PublicURL, Development: cfg.DevelopmentMode, WIF: infra.wifValidator,
			Store: st.resources, Tenant: connectedH.Tenant, TenantGate: connectedH.TenantGate, TenancyMode: tenantsH.TenancyMode,
			IAPAudienceHint: cfg.IAPAudience,
			ProjectAccessPoint: func(ctx context.Context, tenant, apID string, group accesspolicy.GroupRef) (accesspolicy.GroupProjection, error) {
				return connectedH.ProjectAccessPointForGroup(ctx, tenant, apID, group, time.Now().UTC())
			},
		},
		sseH:         api.NewSSEHandler(st.store),
		runsH:        configureRunsHandler(st.store, opts, s),
		elevationH:   api.NewElevationHandler(connectedH.Elevations, connectedH.Tenant, connectedH.Alerts, cfg.PublicURL, cfg.DevelopmentMode),
		memplexH:     api.NewMemPlexHandler(connectedH),
		attestationH: api.NewAttestationHandler(usageH.Attestations, connectedH.Tenant, cfg.DevelopmentMode),
	}
}

func initServerModules(
	ctx context.Context,
	cfg *config.Config,
	engine *deploy.Engine,
	deployOpts deploy.Options,
	h serverHandlers,
	quotaRuntime *quotaRuntime,
	s *server,
) (serverModules, error) {
	moduleRegistry := modules.NewRegistry()
	identityMod := identityplex.NewModule()
	if err := moduleRegistry.Register(&httpModule{descriptor: identityMod.Descriptor(), mount: func(chi.Router) {}, lifecycle: identityMod}); err != nil {
		return serverModules{}, fmt.Errorf("register identity: %w", err)
	}
	availableModules := builtinModules(h.llmH, h.a2aH, h.skillsH)
	extendConnectedModules(availableModules, h.connectedH, h.clientH)
	if quotaRuntime != nil {
		h.usageH.VisibleQuotaState = func(r *http.Request, tenant, id string) string {
			attempt, status, _ := quotaRuntime.visibleAttempt(h.connectedH, r, tenant, id)
			if status == http.StatusOK {
				return attempt.Decision.State
			}
			return "unknown"
		}
		availableModules["quotaplex"] = &httpModule{descriptor: quotaRuntime.Descriptor(), mount: func(r chi.Router) { quotaRuntime.mount(r, h.connectedH) }, lifecycle: quotaRuntime}
	}
	enabledModules, err := selectModules(cfg.EnabledModules, availableModules)
	if err != nil {
		return serverModules{}, fmt.Errorf("invalid module configuration: %w", err)
	}
	enabledPlanes := make([]models.Plane, 0, len(enabledModules))
	for _, m := range enabledModules {
		if err := moduleRegistry.Register(m); err != nil {
			return serverModules{}, fmt.Errorf("register module: %w", err)
		}
		if usesWorkloadRoutes(m) {
			enabledPlanes = append(enabledPlanes, models.Plane(m.descriptor.Name))
		}
	}
	routes, err := deploy.NewRouteRegistryForPlanesWithOptions(deployOpts, enabledPlanes...)
	if err != nil {
		return serverModules{}, fmt.Errorf("configure module routes: %w", err)
	}
	engine.WithRouteRegistry(routes)
	h.catalogH.WithEnabledPlanes(enabledPlanes...)
	if err := registerExternalModules(moduleRegistry, cfg.ModuleManifest, cfg.DevelopmentMode); err != nil {
		return serverModules{}, fmt.Errorf("external module configuration failed: %w", err)
	}

	runtime := modules.NewRuntime(moduleRegistry)
	startCtx, startCancel := context.WithTimeout(ctx, 15*time.Second)
	err = runtime.Start(startCtx)
	startCancel()
	if err != nil {
		return serverModules{}, fmt.Errorf("module startup failed: %w", err)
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

	return serverModules{
		registry:     moduleRegistry,
		runtime:      runtime,
		available:    availableModules,
		enabled:      enabledModules,
		enabledNames: enabledModuleNames,
	}, nil
}

func buildPlatformProbes(
	cfg *config.Config,
	opts serverOptions,
	st serverStorage,
	wifValidator *auth.WIFValidator,
	mods serverModules,
) (func() models.PlatformPosture, func(context.Context) []api.SubsystemProbe) {
	platformPosture := func() models.PlatformPosture {
		return models.PlatformPosture{
			StorageBackend:          st.backend,
			IAPEnabled:              cfg.IAPEnabled,
			OTelTracesExported:      opts.tracesExported,
			OTelMetricsExported:     opts.metricsExported,
			OTelLogsExported:        opts.logsExported,
			DevelopmentMode:         cfg.DevelopmentMode,
			RoleBindingPinsRequired: wifValidator.RoleBindingPinsRequired(),
		}
	}
	otelDetail := "otlp receiver only"
	var signals []string
	if opts.tracesExported {
		signals = append(signals, "traces")
	}
	if opts.metricsExported {
		signals = append(signals, "metrics")
	}
	if opts.logsExported {
		signals = append(signals, "logs")
	}
	if len(signals) > 0 {
		otelDetail = "exporting " + strings.Join(signals, ",")
	}
	iapDetail := "disabled"
	if cfg.IAPEnabled {
		iapDetail = "enabled"
	}
	subsystemProbes := func(pctx context.Context) []api.SubsystemProbe {
		storeHealthy := true
		storeDetail := st.backend
		if pinger, ok := st.store.(interface{ Ping(context.Context) error }); ok {
			if err := pinger.Ping(pctx); err != nil {
				storeHealthy, storeDetail = false, st.backend+": unreachable"
			}
		} else if _, err := st.store.ListInstances(pctx, ""); err != nil {
			storeHealthy, storeDetail = false, st.backend+": unreachable"
		}
		modHealthy := true
		modDetail := fmt.Sprintf("%d enabled", len(mods.enabledNames))
		if err := mods.runtime.Ready(pctx); err != nil {
			modHealthy, modDetail = false, "module unavailable"
		}
		probeStatus := func(healthy bool) string {
			if healthy {
				return "healthy"
			}
			return "unhealthy"
		}
		return []api.SubsystemProbe{
			{Name: "storage", Healthy: storeHealthy, Status: probeStatus(storeHealthy), Detail: storeDetail},
			{Name: "modules", Healthy: modHealthy, Status: probeStatus(modHealthy), Detail: modDetail},
			{Name: "otel", Healthy: false, Status: "not_checked", Detail: otelDetail + " (connectivity not probed)"},
			{Name: "iap", Healthy: false, Status: "not_checked", Detail: iapDetail + " (edge assertion not probed)"},
			{Name: "audit", Healthy: st.audit != nil, Status: probeStatus(st.audit != nil), Detail: auditProbeDetail(st.audit, st.backend)},
		}
	}
	return platformPosture, subsystemProbes
}

func configureRunsHandler(store registry.Store, opts serverOptions, s *server) *api.RunsHandler {
	runsH := api.NewRunsHandler(store)
	if api.TenantOptional() {
		log.Warn().Msg(api.RequireTenantEnv + "=0 — callers with no tenant see every tenant's runs; use only on a single-tenant deployment")
	}
	if opts.tapeAdmin != nil {
		return runsH.WithTapeAdmin(opts.tapeAdmin)
	}
	tapeAdmin, ok := api.NewGRPCTapeAdmin()
	if !ok {
		runsH = runsH.WithTapeAdmin(api.UnavailableTapeAdmin{})
		log.Warn().Msg("TAPE_URL not set — operator actions are refused (503 TAPE_UNAVAILABLE)")
		if os.Getenv("AIPLEX_RETENTION_ENABLED") == "1" {
			log.Warn().Msg("AIPLEX_RETENTION_ENABLED is set but TAPE_URL is not: the retention reactor is not started")
		}
		return runsH
	}
	runsH = runsH.WithTapeAdmin(tapeAdmin)
	s.closers = append(s.closers, func() {
		if err := tapeAdmin.Close(); err != nil {
			log.Warn().Err(err).Msg("failed to close tape admin client")
		}
	})
	log.Info().Str("tape_url", os.Getenv("TAPE_URL")).Msg("Tape admin client wired (operator actions live)")
	if os.Getenv("AIPLEX_RETENTION_ENABLED") == "1" {
		interval := parseDurationEnv("TAPE_RETENTION_INTERVAL", 15*time.Minute)
		retention := api.NewRetentionReactor(store, tapeAdmin, interval)
		retention.Start(context.Background())
		s.closers = append(s.closers, func() { retention.Close() })
		log.Info().Dur("interval", interval).Msg("retention reactor started")
	}
	return runsH
}

func mountServerMiddleware(r chi.Router, cfg *config.Config, connectedH *api.ConnectedHandler, otlpH *api.OTLPHandler, wifValidator *auth.WIFValidator, auditStore audit.Store) {
	r.Use(api.Recover)
	r.Use(api.RequestID)
	r.Use(api.Tracing)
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
			case strings.HasPrefix(r.URL.Path, "/api/v1/egress/"):
				limit = max(cfg.EffectiveMaxControlBodyBytes(), int64(egresscallout.MaxEnvelopeBytes))
			case nativeInvocation(r):
				limit = max(cfg.EffectiveMaxModelBodyBytes(), modelapi.MaxMaxBodyBytes)
			}
			api.MaxBody(limit)(next).ServeHTTP(w, r)
		})
	})
	r.Use(api.NativeKeyHeaders)
	r.Use(api.WIFAuthMode(wifValidator, cfg.DevelopmentMode))
	r.Use(api.RefuseProxiedAnonymousInDevelopment(cfg.DevelopmentMode))
	r.Use(api.RefuseUntrustedHostOrOriginInDevelopment(cfg.DevelopmentMode, corsOrigins...))
	api.SetTrustedProxyHops(cfg.TrustedProxyHops)
	r.Use(api.AuditLogWithStore(auditStore, connectedH.Tenant))
	r.Use(api.RateLimit(cfg.EffectiveCallerRateLimitRPM()))
	r.Use(api.Compress)
	r.Use(api.RoutePolicy(r, routePolicy(cfg)))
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
		h.connectedH.MountBudgets(r)
		h.connectedH.MountFleet(r)
		h.egressH.MountAPI(r)
		h.tenantsH.Mount(r)
		h.auditH.Mount(r)
		h.elevationH.Mount(r)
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

func buildAuditSigner(cfg *config.Config) (*receipts.Ed25519Signer, error) {
	keyID := strings.TrimSpace(os.Getenv("AIPLEX_AUDIT_SIGNING_KEY_ID"))
	if keyID == "" {
		keyID = "aiplex-audit-primary"
	}
	pemText := strings.TrimSpace(os.Getenv("AIPLEX_AUDIT_SIGNING_KEY_PEM"))
	if pemText == "" {
		if path := strings.TrimSpace(os.Getenv("AIPLEX_AUDIT_SIGNING_KEY_FILE")); path != "" {
			raw, err := os.ReadFile(path)
			if err != nil {
				return nil, fmt.Errorf("read AIPLEX_AUDIT_SIGNING_KEY_FILE: %w", err)
			}
			pemText = strings.TrimSpace(string(raw))
			if pemText == "" {
				return nil, fmt.Errorf("AIPLEX_AUDIT_SIGNING_KEY_FILE is empty")
			}
		}
	}
	if pemText != "" {
		priv, err := receipts.ParseEd25519PrivateKeyPEM(pemText)
		if err != nil {
			return nil, fmt.Errorf("parse audit signing key: %w", err)
		}
		return receipts.NewEd25519Signer(keyID, priv)
	}
	if cfg != nil && cfg.DevelopmentMode {
		return receipts.NewEphemeralEd25519Signer(keyID)
	}
	if strings.TrimSpace(os.Getenv("AIPLEX_AUDIT_ALLOW_EPHEMERAL_SIGNER")) == "1" {
		log.Warn().Msg("AIPLEX_AUDIT_ALLOW_EPHEMERAL_SIGNER=1 enabled in production — ephemeral Ed25519 key rotates on restart")
		return receipts.NewEphemeralEd25519Signer(keyID)
	}
	log.Warn().Msg("audit signing key not configured; signed checkpoints disabled in production — set AIPLEX_AUDIT_SIGNING_KEY_PEM or AIPLEX_AUDIT_SIGNING_KEY_FILE")
	return nil, nil
}

func buildAttestationStore(cfg *config.Config, res resources.Store) (*attestation.Store, error) {
	var opts []attestation.Option
	devMode := cfg != nil && cfg.DevelopmentMode
	if pemText := strings.TrimSpace(os.Getenv("AIPLEX_ATTESTATION_RUNNER_PUBKEY_PEM")); pemText != "" {
		pub, err := attestation.ParseRunnerPublicKeyPEM(pemText)
		if err != nil {
			return nil, fmt.Errorf("parse AIPLEX_ATTESTATION_RUNNER_PUBKEY_PEM: %w", err)
		}
		opts = append(opts, attestation.WithPinnedPublicKey(pub), attestation.WithRequirePinnedKey(true))
	} else if !devMode && strings.TrimSpace(os.Getenv("AIPLEX_ATTESTATION_ALLOW_UNPINNED_KEY")) != "1" {
		opts = append(opts, attestation.WithRequirePinnedKey(true))
	}
	return attestation.NewStore(res, opts...), nil
}

// auditProbeDetail names where the audit log is kept. SQL and Firestore backends
// persist it; memory-only stays in memory and is lost on restart, so the probe reports "memory".
func auditProbeDetail(store audit.Store, storageBackend string) string {
	if _, inMemory := store.(*audit.MemoryStore); inMemory {
		return "memory"
	}
	return storageBackend
}
