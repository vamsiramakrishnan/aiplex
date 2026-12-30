package apiserver

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog/log"
	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/secrets"
	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/elevation"
	"github.com/vamsiramakrishnan/aiplex/pkg/memplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/modules"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/tenants"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolauth"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
)

type tenantResolution struct {
	homeTenant string
	policy     *auth.TenantPolicy
	gate       *tenants.Gate
	resolve    api.TenantResolver
}

func newTenantResolution(store resources.Store, cfg *config.Config) (tenantResolution, error) {
	homeTenant := cfg.TenantID
	if homeTenant == "" && cfg.DevelopmentMode {
		homeTenant = "development"
	}
	tenantPolicy, e := auth.NewTenantPolicy(homeTenant, os.Getenv("AIPLEX_DOMAIN_TENANT_MAP"))
	if e != nil {
		return tenantResolution{}, e
	}
	tenantGate, e := tenants.NewGate(store, tenants.Config{HomeTenantID: homeTenant, RequireRegistered: cfg.RequireRegisteredTenant})
	if e != nil {
		return tenantResolution{}, e
	}
	resolve := func(r *http.Request) (string, error) {
		access := api.GetWIFAccess(r.Context())
		if access == nil && cfg.DevelopmentMode {
			access = &models.ResolvedAccess{}
		}
		binding, err := tenantPolicy.Resolve(access)
		return binding.ID, err
	}
	return tenantResolution{
		homeTenant: homeTenant,
		policy:     tenantPolicy,
		gate:       tenantGate,
		resolve:    resolve,
	}, nil
}

type connectedDeps struct {
	Store         resources.Store
	Secrets       *secrets.Manager
	Config        *config.Config
	Tenants       tenantResolution
	ResolveAccess func(context.Context, *models.WIFIdentity) (*models.ResolvedAccess, error)
	AccessPoint   api.AccessPointOptions
	Drain         *api.DrainGate
	Alerts        alerts.EventSink
	MCPSessions   toolexec.SessionStore
	Elevations    *elevation.Store
	MemPlex       *memplex.Service
}

func loadConnectedConfig(path string, development bool) (cfg connections.Config, err error) {
	if path == "" {
		return cfg, nil
	}
	defer func() {
		if err != nil {
			err = fmt.Errorf("connections file %s: %w", path, err)
		}
	}()
	f, e := os.Open(path)
	if e != nil {
		return cfg, e
	}
	defer f.Close()
	data, e := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if e != nil {
		return cfg, e
	}
	if len(data) > 1<<20 {
		return cfg, fmt.Errorf("connection config exceeds 1MiB")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if e = decoder.Decode(&cfg); e != nil {
		return cfg, e
	}
	if e = decoder.Decode(new(any)); e != io.EOF {
		return cfg, fmt.Errorf("trailing connected config")
	}
	if cfg.Network.AllowLoopback && !development {
		return cfg, fmt.Errorf("loopback upstreams require development mode")
	}
	return cfg, nil
}

func validatePublicOrigin(publicURL string, developmentMode bool) error {
	if publicURL == "" {
		return nil
	}
	public, err := url.Parse(publicURL)
	if err != nil || public.User != nil || public.RawQuery != "" || public.Fragment != "" || public.Host == "" || (public.Path != "" && public.Path != "/") || (!developmentMode && public.Scheme != "https") {
		return fmt.Errorf("public URL must be a trusted HTTPS origin")
	}
	return nil
}

func buildToolAuthService(providerConfig connections.Config, sm *secrets.Manager, development bool) (*toolauth.Service, error) {
	if len(providerConfig.Network.AllowedOrigins) == 0 {
		return nil, nil
	}
	var credentials toolauth.CredentialStore = connections.SecretCredentials{Manager: sm}
	if development && sm == nil {
		credentials = toolauth.NewMemoryCredentials()
	}
	return toolauth.NewService(toolauth.Config{
		Network:           providerConfig.Network,
		Credentials:       credentials,
		PreRegistered:     providerConfig.PreRegistered,
		MetadataDocuments: providerConfig.MetadataDocuments,
	})
}

func buildToolSessionsRuntime(tools *toolauth.Service, store resources.Store, sm *secrets.Manager, development bool) (*toolauth.Runtime, error) {
	if tools == nil || (sm == nil && !development) {
		return nil, nil
	}
	var vault toolauth.SessionVault = connections.SecretToolSessions{Manager: sm}
	if sm == nil {
		vault = toolauth.NewMemorySessionVault()
	}
	return toolauth.NewRuntime(toolauth.RuntimeConfig{
		Registration: tools,
		Store:        store,
		Vault:        vault,
	})
}

func connectedHandlers(deps connectedDeps) (*api.ConnectedHandler, *api.ClientHandler, error) {
	cfg := deps.Config
	store := deps.Store
	sm := deps.Secrets
	if e := validatePublicOrigin(cfg.PublicURL, cfg.DevelopmentMode); e != nil {
		return nil, nil, e
	}
	baicProcess, e := api.LoadBAICProcessVerifier(cfg.BAICProcessVerifierFile, cfg.JWTIssuer)
	if e != nil {
		return nil, nil, e
	}
	if err := baicProcess.CheckStore(store); err != nil {
		return nil, nil, err
	}
	if baicProcess != nil && cfg.DevelopmentMode {
		return nil, nil, fmt.Errorf("BAIC process verification requires production authentication")
	}
	providerConfig, e := loadConnectedConfig(cfg.ConnectionsFile, cfg.DevelopmentMode)
	if e != nil {
		return nil, nil, e
	}
	runtime, e := connections.New(providerConfig, sm)
	if e != nil {
		return nil, nil, e
	}
	if runtime.Policy != nil {
		limits := runtime.Policy.Limits()
		log.Info().
			Int64("connect_timeout_ms", limits.Connect.Milliseconds()).
			Int64("response_header_timeout_ms", limits.ResponseHeader.Milliseconds()).
			Int64("request_timeout_ms", limits.Request.Milliseconds()).
			Msg("upstream limits")
	}
	tenantsRes := deps.Tenants
	if tenantsRes.resolve == nil {
		tenantsRes, e = newTenantResolution(store, cfg)
		if e != nil {
			return nil, nil, e
		}
	}
	tools, e := buildToolAuthService(providerConfig, sm, cfg.DevelopmentMode)
	if e != nil {
		return nil, nil, e
	}
	toolCredentials, e := toolCredentialProvider(runtime, sm, cfg.DevelopmentMode)
	if e != nil {
		return nil, nil, e
	}
	toolSessions, e := buildToolSessionsRuntime(tools, store, sm, cfg.DevelopmentMode)
	if e != nil {
		return nil, nil, e
	}
	connected := api.NewConnectedHandlerWithConfig(api.ConnectedHandlerConfig{
		Store:               store,
		Runtime:             runtime,
		Tenant:              tenantsRes.resolve,
		TenantPolicy:        tenantsRes.policy,
		TenantGate:          tenantsRes.gate,
		Tools:               tools,
		ToolCredentials:     toolCredentials,
		ToolSessions:        toolSessions,
		ResolveAccess:       deps.ResolveAccess,
		AccessPoint:         deps.AccessPoint,
		Drain:               deps.Drain,
		Alerts:              deps.Alerts,
		MCPSessions:         deps.MCPSessions,
		Elevations:          deps.Elevations,
		MemPlex:             deps.MemPlex,
		Development:         cfg.DevelopmentMode,
		PublicURL:           cfg.PublicURL,
		RequireAccessPoint:  cfg.RequireAccessPoint,
		BAICProcess:         baicProcess,
		MaxControlBodyBytes: cfg.EffectiveMaxControlBodyBytes(),
		MaxModelBodyBytes:   cfg.EffectiveMaxModelBodyBytes(),
		MaxAgentBodyBytes:   cfg.EffectiveMaxAgentBodyBytes(),
		EnabledModules:      cfg.EnabledModules,
	})
	if e := connected.ConfigureDeploymentProviders(); e != nil {
		return nil, nil, e
	}
	if e := connected.ConfigureNativeGovernance(); e != nil {
		return nil, nil, e
	}
	return connected, api.NewClientHandler(store, tenantsRes.resolve, connected), nil
}

func extendConnectedModules(available map[string]*httpModule, h *api.ConnectedHandler, clients *api.ClientHandler) {
	extendWorkloadConnectedModules(available, h)
	extendSharingConnectedModules(available, h)
	extendToolAndInfraModules(available, h, clients)
}

func extendWorkloadConnectedModules(available map[string]*httpModule, h *api.ConnectedHandler) {
	if m := available["inspectionplex"]; m != nil && h != nil {
		catalog := m.mount
		m.mount = func(r chi.Router) {
			catalog(r)
			r.Get("/inspection/preview", h.PreviewInspection)
			r.Get("/inspection/routes", h.InspectionRoutes)
		}
	}
	// Contributions remain attached to their owning Plex; invocation does not
	// acquire control-plane administrative authority.
	llm := available["llmplex"].mount
	available["llmplex"].mount = func(r chi.Router) {
		llm(r)
		r.Route("/llm/surfaces", func(r chi.Router) {
			resourceRoutes(r, h, "model-surface")
			r.Get("/{id}/capacity", h.SurfaceCapacity)
		})
		r.Get("/llm/operations", h.ModelOperations)
		r.Get("/llm/batches", h.ListModelBatches)
		r.Handle("/llm/native/{id}/*", http.HandlerFunc(h.NativeModel))
		r.Handle("/llm/gateway/{id}/*", http.HandlerFunc(h.ClientGateway))
	}
}

func extendSharingConnectedModules(available map[string]*httpModule, h *api.ConnectedHandler) {
	a2a := available["a2aplex"].mount
	available["a2aplex"].descriptor.Capabilities = append(available["a2aplex"].descriptor.Capabilities, "a2aplex.managed-delegation")
	available["a2aplex"].mount = func(r chi.Router) {
		a2a(r)
		r.Route("/a2a/connections", func(r chi.Router) {
			resourceRoutes(r, h, "agent-connection")
			r.Post("/{id}/invoke", h.InvokeAgent)
			r.Put("/{id}/shares", h.UpdateAgentConnectionShares)
			r.Get("/{id}/trust", h.GetAgentConnectionTrust)
			r.Post("/{id}/quarantine", h.QuarantineAgentConnection)
			r.Delete("/{id}/quarantine", h.ClearAgentConnectionQuarantine)
		})
		r.Get("/a2a/shared", h.ListSharedAgents)
		r.Post("/a2a/shared", h.CreateSharedAgent)
		r.Get("/a2a/shared/{id}", h.GetSharedAgent)
		r.Post("/a2a/shared/{id}/versions", h.PublishSharedAgentVersion)
		r.Put("/a2a/shared/{id}/shares", h.UpdateSharedAgentShares)
		r.Post("/a2a/shared/{id}/fork", h.ForkSharedAgent)
		r.Get("/a2a/shared/{id}/trust", h.GetSharedAgentTrust)
		r.Post("/a2a/shared/{id}/attest", h.AttestSharedAgent)
		r.Delete("/a2a/shared/{id}/attest", h.RevokeSharedAgentAttestation)
		r.Post("/a2a/shared/{id}/quarantine", h.QuarantineSharedAgent)
		r.Delete("/a2a/shared/{id}/quarantine", h.ClearSharedAgentQuarantine)
		r.Post("/a2a/shared/{id}/invoke", h.InvokeSharedAgent)
	}
	skills := available["skillsplex"].mount
	available["skillsplex"].mount = func(r chi.Router) {
		skills(r)
		r.Get("/skills", h.ListSharedSkills)
		r.Post("/skills", h.CreateSharedSkill)
		r.Get("/skills/{id}", h.GetSharedSkill)
		r.Post("/skills/{id}/versions", h.PublishSharedSkillVersion)
		r.Get("/skills/{id}/versions/{version}", h.GetSharedSkillBundle)
		r.Put("/skills/{id}/shares", h.UpdateSharedSkillShares)
		r.Post("/skills/{id}/fork", h.ForkSharedSkill)
		r.Get("/skills/{id}/trust", h.GetSharedSkillTrust)
		r.Post("/skills/{id}/attest", h.AttestSharedSkill)
		r.Delete("/skills/{id}/attest", h.RevokeSharedSkillAttestation)
		r.Post("/skills/{id}/quarantine", h.QuarantineSharedSkill)
		r.Delete("/skills/{id}/quarantine", h.ClearSharedSkillQuarantine)
	}
}

func extendToolAndInfraModules(available map[string]*httpModule, h *api.ConnectedHandler, clients *api.ClientHandler) {
	available["mcplex"].descriptor.APIPrefixes = []string{"/api/v1/mcp"}
	available["mcplex"].descriptor.Commands = []modules.Command{
		{Name: "mcp", Description: "Connect, test and call MCP tool servers"},
		{Name: "tools", Description: "Configure tool credentials and policy"},
		{Name: "tool-auth", Description: "Authorize a caller to use a tool connection"},
	}
	available["mcplex"].mount = func(r chi.Router) {
		r.Get("/mcp/auth-types", h.ToolAuthTypes)
		r.Route("/mcp/connections", func(r chi.Router) {
			resourceRoutes(r, h, "tool-connection")
			r.Post("/{id}/registration", h.RegisterTool)
			r.Post("/{id}/invoke", h.NativeTool)
			r.Post("/{id}/rules/test", h.TestToolRules)
			r.Get("/{id}/schema-quarantine", h.GetSchemaQuarantine)
			r.Post("/{id}/schema-quarantine/accept", h.AcceptSchemaDigest)
			r.Post("/{id}/authorization", h.StartToolAuthorization)
			r.Post("/{id}/authorization/complete", h.CompleteToolAuthorization)
			r.Get("/{id}/authorization", h.GetToolAuthorization)
			r.Delete("/{id}/authorization", h.RevokeToolAuthorization)
		})
	}
	available["clientplex"] = &httpModule{descriptor: modules.Descriptor{Name: "clientplex", Version: "1.0.0", ContractVersion: "v1", Capabilities: []string{"clientplex.manage"}, Dependencies: []modules.Dependency{{Name: "identity", ContractVersion: "v1"}}, APIPrefixes: []string{"/api/v1/clients"}, Navigation: []modules.Navigation{{Path: "/clientplex", Title: "ClientPlex"}}, Commands: []modules.Command{{Name: "clients", Description: "Register and configure developer clients"}}}, mount: func(r chi.Router) {
		r.Route("/clients", func(r chi.Router) {
			r.Get("/profiles", clients.Profiles)
			r.Get("/registrations", clients.List)
			r.Get("/registrations/{id}", clients.Get)
			r.Put("/registrations/{id}", clients.Put)
			r.Delete("/registrations/{id}", clients.Delete)
			r.Post("/registrations/{id}/plan", clients.Plan)
			r.Post("/registrations/{id}/verification", clients.Verify)
			r.Route("/destinations", func(r chi.Router) { resourceRoutes(r, h, "client-destination") })
		})
	}}
	available["networking"] = &httpModule{descriptor: modules.Descriptor{Name: "networking", Version: "1.0.0", ContractVersion: "v1", Capabilities: []string{"networking.plan"}, Dependencies: []modules.Dependency{{Name: "identity", ContractVersion: "v1"}}, APIPrefixes: []string{"/api/v1/network"}}, mount: func(r chi.Router) {
		h.MountDeploymentExecution(r)
		r.Get("/network/deployment-providers/{provider}/bindings", h.DeploymentBindings)
		r.Post("/network/deployment-providers/{provider}/bindings/{binding}/plan", h.PrepareDeployment)
		r.Route("/network/deployment-intents", func(r chi.Router) {
			resourceRoutes(r, h, "deployment-intent")
			r.Post("/{id}/plan", h.PlanDeploymentIntent)
		})
		r.Route("/network/plans", func(r chi.Router) {
			r.Get("/", h.Resources("deployment-plan"))
			r.Get("/{id}", h.Resources("deployment-plan"))
		})
		r.Route("/network/profiles", func(r chi.Router) { resourceRoutes(r, h, "network-profile"); r.Post("/{id}/plan", h.NetworkPlan) })
	}}
}

func resourceRoutes(r chi.Router, h *api.ConnectedHandler, kind string) {
	handler := h.Resources(kind)
	r.Get("/", handler)
	r.Get("/{id}", handler)
	r.Put("/{id}", handler)
	r.Delete("/{id}", handler)
}

func usesWorkloadRoutes(m *httpModule) bool {
	for _, c := range m.descriptor.Capabilities {
		if c == "workload.route" {
			return true
		}
	}
	return false
}

func serverTLS(cfg *config.Config) (*tls.Config, error) {
	if cfg.TLSCertFile == "" && cfg.TLSKeyFile == "" {
		if cfg.ClientCAFile != "" {
			return nil, fmt.Errorf("client CA requires TLS listener")
		}
		return nil, nil
	}
	if cfg.TLSCertFile == "" || cfg.TLSKeyFile == "" {
		return nil, fmt.Errorf("both TLS cert and key required")
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.ClientCAFile != "" {
		pem, e := os.ReadFile(cfg.ClientCAFile)
		if e != nil {
			return nil, e
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("client CA file contains no certificates")
		}
		tlsConfig.ClientCAs = pool
		tlsConfig.ClientAuth = tls.VerifyClientCertIfGiven
	}
	return tlsConfig, nil
}

// NativeInvocation bypasses only the administrative POST role test. The native
// handler must enforce its own per-resource action grant before credentials.
func nativeInvocation(r *http.Request) bool {
	if strings.HasPrefix(r.URL.Path, "/ap/") {
		return true // access points enforce per-request authorization themselves
	}
	if strings.HasPrefix(r.URL.Path, "/api/v1/mcp/connections/") {
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v1/mcp/connections/"), "/")
		if len(parts) >= 2 && parts[0] != "" && !strings.ContainsAny(parts[0], "%\\") && parts[1] == "authorization" {
			if len(parts) == 2 && (r.Method == http.MethodPost || r.Method == http.MethodGet || r.Method == http.MethodDelete) {
				return true
			}
			if len(parts) == 3 && parts[2] == "complete" && r.Method == http.MethodPost {
				return true
			}
		}
	}
	if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/v1/mcp/connections/") && strings.HasSuffix(r.URL.Path, "/invoke") {
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/mcp/connections/"), "/invoke")
		return id != "" && !strings.ContainsAny(id, "/%\\")
	}
	if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/v1/iam/native/bindings/") && strings.HasSuffix(r.URL.Path, "/read") {
		return true
	}
	return (strings.HasPrefix(r.URL.Path, "/api/v1/llm/native/") || strings.HasPrefix(r.URL.Path, "/api/v1/llm/gateway/")) || (strings.HasPrefix(r.URL.Path, "/api/v1/a2a/connections/") && strings.HasSuffix(r.URL.Path, "/invoke"))
}

func agentInvocation(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	if strings.HasPrefix(r.URL.Path, "/api/v1/a2a/connections/") && strings.HasSuffix(r.URL.Path, "/invoke") {
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/a2a/connections/"), "/invoke")
		return id != "" && !strings.ContainsAny(id, "/%\\")
	}
	if strings.HasPrefix(r.URL.Path, "/api/v1/a2a/shared/") && strings.HasSuffix(r.URL.Path, "/invoke") {
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/a2a/shared/"), "/invoke")
		return id != "" && !strings.ContainsAny(id, "/%\\")
	}
	if strings.HasPrefix(r.URL.Path, "/ap/") && strings.HasSuffix(r.URL.Path, "/invoke") {
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/ap/"), "/")
		return len(parts) == 4 && parts[0] != "" && parts[1] == "agents" && parts[2] != "" && parts[3] == "invoke"
	}
	return false
}

func skillBundleUpload(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	if r.URL.Path == "/api/v1/skills" {
		return true
	}
	if strings.HasPrefix(r.URL.Path, "/api/v1/skills/") && strings.HasSuffix(r.URL.Path, "/versions") {
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/skills/"), "/versions")
		return id != "" && !strings.ContainsAny(id, "/%\\")
	}
	if strings.HasPrefix(r.URL.Path, "/ap/") {
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/ap/"), "/")
		if len(parts) == 2 && parts[0] != "" && parts[1] == "skills" {
			return true
		}
		if len(parts) == 4 && parts[0] != "" && parts[1] == "skills" && parts[2] != "" && parts[3] == "versions" {
			return !strings.ContainsAny(parts[2], "/%\\")
		}
	}
	return false
}

func bulkControlUpload(r *http.Request) bool {
	if r.Method == http.MethodPut && r.URL.Path == "/api/v1/usage/licensed-seats" {
		return true
	}
	if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/v1/budgets/") && strings.HasSuffix(r.URL.Path, "/adjustments:bulk") {
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/budgets/"), "/adjustments:bulk")
		return id != "" && !strings.ContainsAny(id, "/%\\")
	}
	return false
}
