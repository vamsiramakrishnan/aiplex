package apiserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/catalog"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/deploy"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/internal/secrets"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
	"github.com/vamsiramakrishnan/aiplex/pkg/elevation"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/memplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/receipts"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
	"github.com/vamsiramakrishnan/aiplex/pkg/userfederation"
)

type serverInfra struct {
	k8sClient    deploy.K8sClient
	deployOpts   deploy.Options
	engine       *deploy.Engine
	hydraClient  *auth.HydraClient
	wifValidator *auth.WIFValidator
	sm           *secrets.Manager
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
	billingH        *api.BillingHandler
	integrationsH   *api.IntegrationsHandler
	sseH            *api.SSEHandler
	runsH           *api.RunsHandler
	elevationH      *api.ElevationHandler
	memplexH        *api.MemPlexHandler
	attestationH    *api.AttestationHandler
	meH             *api.MeHandler
	topUpH          *api.TopUpRequestsHandler
}

type handlerBundleInput struct {
	cfg             *config.Config
	opts            serverOptions
	st              serverStorage
	infra           serverInfra
	tenantsRes      tenantResolution
	aggregator      *catalog.Aggregator
	llmH            *api.LLMHandler
	usageH          *api.UsageHandler
	otlpH           *api.OTLPHandler
	dashH           *api.DashboardHandler
	connectedH      *api.ConnectedHandler
	clientH         *api.ClientHandler
	federationH     *api.AgentFederationHandler
	userFederationH *api.UserIdentityProviderHandler
	identityH       *api.IdentityPlexHandler
	alertsH         *api.AlertsHandler
	auditSigner     *receipts.Ed25519Signer
	agentHydra      *auth.HydraClient
	s               *server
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
		s.closers = append(s.closers, func() {
			if err := sm.Close(); err != nil {
				log.Warn().Err(err).Msg("secret manager close failed")
			}
		})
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
	s.sendAlerts = alertsDispatcher.Shutdown
	return alertsH, alerts.NewDeduplicatingSink(alertsDispatcher, 30*time.Second)
}

func configureDelegatedOAuth(cfg *config.Config, resourceStore resources.Store, sm *secrets.Manager, connectedH *api.ConnectedHandler) (*identityplex.OAuthBroker, error) {
	loadProfile := func(ctx context.Context, tenant, profileRef string) (identityplex.OAuthProfile, error) {
		rec, err := resourceStore.Get(ctx, tenant, identityplex.KindOAuthProfile, profileRef)
		if err != nil {
			return identityplex.OAuthProfile{}, err
		}
		var prof identityplex.OAuthProfile
		if err := json.Unmarshal(rec.Spec, &prof); err != nil {
			return identityplex.OAuthProfile{}, err
		}
		if prof.ID == "" {
			prof.ID = rec.ID
		}
		return identityplex.NormalizeOAuthProfileWithOptions(rec.ID, prof, cfg.DevelopmentMode)
	}
	sessionManager, err := sm.WithVersionPolicy(cfg.OAuthSessionLocation, cfg.OAuthSessionKMSKey)
	if err != nil {
		return nil, fmt.Errorf("delegated OAuth session storage policy: %w", err)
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
		sessionStore, sErr := connections.NewDelegatedOAuthSessionStore(sessionManager, resourceStore, cfg.DevelopmentMode)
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
			SessionCacheTTL:      cfg.OAuthSessionCacheTTL,
			CurrentProfile:       loadProfile,
			AllowLoopback:        cfg.DevelopmentMode,
		})
		if err != nil {
			return nil, fmt.Errorf("delegated OAuth broker configuration failed: %w", err)
		}
	}
	if connectedH.Runtime != nil {
		connectedH.Runtime.OAuthBroker = oauthBroker
		connectedH.Runtime.OAuthProfiles = loadProfile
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
	elevations := elevation.NewStore(st.resources)
	memPlex := memplex.NewService(st.resources, memplex.WithHook(api.DefaultMemPlexHook()))

	apOptions := accessPointOptions(cfg, st.store)
	apOptions.SharedBreakers = st.breakers
	connectedH, clientH, err := connectedHandlers(connectedDeps{
		Store:         st.resources,
		Secrets:       infra.sm,
		Config:        cfg,
		Tenants:       tenantsRes,
		ResolveAccess: infra.wifValidator.SyncUserScopes,
		AccessPoint:   apOptions,
		Drain:         s.drain,
		Alerts:        alertsSink,
		MCPSessions:   toolexec.NewResourceSessionStore(st.resources),
		Elevations:    elevations,
		MemPlex:       memPlex,
	})
	if err != nil {
		return serverHandlers{}, serverModules{}, fmt.Errorf("connected module configuration failed: %w", err)
	}

	federationH, userFederationH, identityH, err := initFederationAndIdentity(cfg, st, infra, tenantsRes, connectedH)
	if err != nil {
		return serverHandlers{}, serverModules{}, err
	}
	// A refresh in progress may still have to store a rotated grant.
	s.finish = append(s.finish, identityH.Broker.Shutdown)

	agentHydra := infra.hydraClient
	if cfg.DevelopmentMode && os.Getenv("HYDRA_ADMIN_URL") == "" {
		agentHydra = nil
		log.Info().Msg("development mode without HYDRA_ADMIN_URL: agent registrations are local only")
	}
	llmH := api.NewLLMHandler(st.store, infra.k8sClient, cfg.GatewayName, infra.sm).WithGatewayNamespace(cfg.GatewayNamespace)
	usageH, err := configureUsageLedger(ctx, st.store, cfg, connectedH, llmH, s)
	if err != nil {
		return serverHandlers{}, serverModules{}, fmt.Errorf("usage ledger configuration failed: %w", err)
	}
	clientH.WithLedger(usageH.Ledger)
	otlpH, err := configureUsageTelemetry(st.store, cfg, usageH, connectedH, s)
	if err != nil {
		return serverHandlers{}, serverModules{}, fmt.Errorf("usage telemetry configuration failed: %w", err)
	}
	dashH := api.NewDashboardHandler(st.store)
	dashH.Ledger, dashH.Tenant = usageH.Ledger, connectedH.Tenant

	quotaRuntime, err := configureQuota(ctx, cfg, st.store, connectedH)
	if err != nil {
		return serverHandlers{}, serverModules{}, fmt.Errorf("quota module configuration failed: %w", err)
	}
	attachQuotaFinOpsConfig(cfg, st, connectedH, usageH)
	startQuotaAlerts(quotaRuntime, alertsH.Dispatcher, st.resources, s)
	connectedH.AttachBudgetAdjustments()
	attStore, err := buildAttestationStore(cfg, st.resources)
	if err != nil {
		return serverHandlers{}, serverModules{}, fmt.Errorf("attestation configuration failed: %w", err)
	}
	usageH.Attestations = attStore
	auditSigner, err := buildAuditSigner(cfg)
	if err != nil {
		return serverHandlers{}, serverModules{}, fmt.Errorf("audit signer configuration failed: %w", err)
	}

	h, err := buildServerHandlersChecked(handlerBundleInput{
		cfg:             cfg,
		opts:            opts,
		st:              st,
		infra:           infra,
		tenantsRes:      tenantsRes,
		aggregator:      aggregator,
		llmH:            llmH,
		usageH:          usageH,
		otlpH:           otlpH,
		dashH:           dashH,
		connectedH:      connectedH,
		clientH:         clientH,
		federationH:     federationH,
		userFederationH: userFederationH,
		identityH:       identityH,
		alertsH:         alertsH,
		auditSigner:     auditSigner,
		agentHydra:      agentHydra,
		s:               s,
	})
	if err != nil {
		return serverHandlers{}, serverModules{}, err
	}
	mods, err := initServerModules(ctx, cfg, infra.engine, infra.deployOpts, h, quotaRuntime, s)
	if err != nil {
		return serverHandlers{}, serverModules{}, err
	}
	return h, mods, nil
}

func buildHandlerBundle(in handlerBundleInput) serverHandlers {
	instanceH := api.NewInstanceHandler(in.st.store, in.infra.engine)
	instanceH.Tenant = in.connectedH.Tenant
	tenantsH := &api.TenantsHandler{
		Store: in.st.resources, Ledger: in.usageH.Ledger, Audit: in.st.audit,
		Tenant: in.connectedH.Tenant, HomeTenant: in.tenantsRes.homeTenant, Development: in.cfg.DevelopmentMode,
	}
	iamH := api.NewIAMHandler(in.st.store, in.infra.wifValidator)
	iamH.Tenant = in.connectedH.Tenant
	iamH.HomeTenant = in.tenantsRes.homeTenant
	iamH.DeploymentScoped = deploymentScope(in.cfg)
	iamH.TenancyMode = func() string { return tenantsH.TenancyMode(context.Background()) }

	agentH := api.NewAgentHandler(in.st.store, in.agentHydra)
	agentH.Tenant = in.connectedH.Tenant
	agentH.HomeTenant = in.tenantsRes.homeTenant
	authH := api.NewAuthHandler(in.infra.hydraClient, in.st.store)
	authH.Tenant = in.connectedH.Tenant
	sseH := api.NewSSEHandler(in.st.store)
	sseH.Drain = in.s.drain
	authH.HomeTenant = in.tenantsRes.homeTenant

	return serverHandlers{
		homeTenant: in.tenantsRes.homeTenant,
		store:      in.st.store, auditStore: in.st.audit, k8sClient: in.infra.k8sClient,
		catalogH: api.NewCatalogHandler(in.aggregator, in.st.store), instanceH: instanceH,
		agentH: agentH, authH: authH,
		llmH: in.llmH, a2aH: api.NewA2AHandler(in.st.store), skillsH: api.NewSkillsHandler(in.st.store),
		dashH: in.dashH, iamH: iamH, connectedH: in.connectedH, clientH: in.clientH,
		federationH: in.federationH, userFederationH: in.userFederationH, identityH: in.identityH,
		egressH: api.NewEgressCalloutHandlerWithBackend(in.connectedH, egresscallout.NewResourceReservationStore(in.st.resources)),
		usageH:  in.usageH, otlpH: in.otlpH, tenantsH: tenantsH,
		auditH: &api.AuditHandler{Store: in.st.audit, Tenant: in.connectedH.Tenant, Signer: in.auditSigner}, alertsH: in.alertsH,
		a2aGatewayH:   api.NewA2AGatewayHandler(in.connectedH),
		marketplaceH:  api.NewMarketplaceHandler(in.connectedH, in.usageH.Ledger),
		priceCatalogH: &api.PriceCatalogHandler{Store: in.st.resources, Tenant: in.connectedH.Tenant},
		billingH:      newBillingHandler(in.cfg, in.st, in.usageH, in.connectedH),
		integrationsH: &api.IntegrationsHandler{
			PublicURL: in.cfg.PublicURL, Development: in.cfg.DevelopmentMode, WIF: in.infra.wifValidator,
			Store: in.st.resources, Tenant: in.connectedH.Tenant, TenantGate: in.connectedH.TenantGate, TenancyMode: tenantsH.TenancyMode,
			IAPAudienceHint: in.cfg.IAPAudience,
			ProjectAccessPoint: func(ctx context.Context, tenant, apID string, group accesspolicy.GroupRef) (accesspolicy.GroupProjection, error) {
				return in.connectedH.ProjectAccessPointForGroup(ctx, tenant, apID, group, time.Now().UTC())
			},
		},
		sseH:         sseH,
		runsH:        configureRunsHandler(in.st.store, in.opts, in.s),
		elevationH:   api.NewElevationHandler(in.connectedH.Elevations, in.connectedH.Tenant, in.connectedH.Alerts, in.cfg.PublicURL, in.cfg.DevelopmentMode),
		memplexH:     api.NewMemPlexHandler(in.connectedH),
		attestationH: api.NewAttestationHandler(in.usageH.Attestations, in.connectedH.Tenant, in.cfg.DevelopmentMode),
	}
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
		ctx, stop := context.WithCancel(context.Background())
		retention.Start(ctx)
		s.finish = append(s.finish, func(context.Context) {
			stop()
			retention.Close()
		})
		log.Info().Dur("interval", interval).Msg("retention reactor started")
	}
	return runsH
}
