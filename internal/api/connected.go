package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/deployment"
	"github.com/vamsiramakrishnan/aiplex/pkg/elevation"
	"github.com/vamsiramakrishnan/aiplex/pkg/governance"
	"github.com/vamsiramakrishnan/aiplex/pkg/hooks"
	"github.com/vamsiramakrishnan/aiplex/pkg/mcpregistry"
	"github.com/vamsiramakrishnan/aiplex/pkg/memplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/pricecatalog"
	"github.com/vamsiramakrishnan/aiplex/pkg/providerlimits"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
	"github.com/vamsiramakrishnan/aiplex/pkg/skillsplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/tenants"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolauth"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolcredential"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
	"github.com/vamsiramakrishnan/aiplex/pkg/trust"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type TenantResolver func(*http.Request) (string, error)
type ModelConnection = modelapi.Connection

type ToolConnection struct {
	Execution             *toolexec.Connection   `json:"execution,omitempty"`
	ClientRegistrationRef string                 `json:"client_registration_ref,omitempty"`
	ID                    string                 `json:"id"`
	ResourceURL           string                 `json:"resource_url"`
	Issuer                string                 `json:"issuer,omitempty"`
	Client                toolauth.ClientProfile `json:"client"`
	NetworkProfileRef     string                 `json:"network_profile_ref,omitempty"`
	// Auth selects the upstream credential; nil keeps the execution
	// credential mode's existing behaviour. Tools is connection-level policy.
	Auth      *toolcredential.Auth      `json:"auth,omitempty"`
	Tools     *toolexec.ToolPolicy      `json:"tools,omitempty"`
	SchemaPin *toolexec.SchemaPinPolicy `json:"schema_pin,omitempty"`
	Sampling  *ToolSampling             `json:"sampling,omitempty"`
	// Provenance records the MCP Registry entry the connection was imported
	// from. It is informational and never read by authorization or dispatch.
	Provenance *mcpregistry.Provenance `json:"provenance,omitempty"`
}

type ConnectedHandler struct {
	ToolSessions     *toolauth.Runtime
	Quota            *QuotaHost
	QuotaDiagnostics func(context.Context, string) ([]OperatorWarning, error)
	// Setup supplies the deployment-wide facts of GET /api/v1/setup/checks.
	Setup         *SetupEnvironment
	ResolveAccess func(context.Context, *models.WIFIdentity) (*models.ResolvedAccess, error)
	// authorizationClock is independent of the quota accounting clock. Nil
	// uses wall time; an internal frozen-clock fixture may set it before use.
	authorizationClock   func() time.Time
	EnabledModules       map[string]bool
	Governance           *governance.Controller
	NativeProviders      map[string]NativeProviderInfo
	Deployments          map[string]*deployment.Anvil
	Store                resources.Store
	Runtime              *connections.Runtime
	Tenant               TenantResolver
	TenantPolicy         *auth.TenantPolicy
	TenantGate           *tenants.Gate
	Tools                *toolauth.Service
	ToolCredentials      *toolcredential.Provider
	Development          bool
	PublicURL            string
	Ledger               *usageledger.Recorder
	feedbackStore        usageledger.FeedbackStore
	FeedbackComments     bool
	SkillsPlex           *skillsplex.Service
	AgentPlex            *agentplex.Service
	Trust                *trust.Service
	Elevations           *elevation.Store
	MemPlex              *memplex.Service
	trustWiredWithLedger bool
	AccessPoint          AccessPointOptions
	// RequireAccessPoint refuses managed execution without admission from the
	// access-point gate. Caller-supplied headers and URL labels are not proof.
	RequireAccessPoint bool
	BAICProcess        *BAICProcessVerifier
	// Capacity holds the last provider limit observation per tenant+surface.
	Capacity *providerlimits.Store
	// CapacityGate acts on Capacity for surfaces with a capacity_policy.
	CapacityGate *providerlimits.Gate
	// Breakers are the circuit breakers of routed access-point models, and
	// ResponseCache their exact-match response cache. Both are per process
	// (created on first use). Only the time until which a breaker is open is
	// shared between replicas, and only with AccessPoint.SharedBreakers.
	Breakers      *routing.Breakers
	ResponseCache routing.CacheStore
	Alerts        alerts.EventSink
	MCPSessions   toolexec.SessionStore

	budgetMu            sync.Mutex
	budgetSrc           *BudgetCache
	adjustmentCache     *AdjustmentCache
	capacityMu          sync.Mutex
	routeMu             sync.Mutex
	observedBreakers    *routing.Breakers
	sharedBreakers      *sharedBreakers // guarded by routeMu; nil without a shared store
	toolCredentialsMu   sync.Mutex
	toolAnnotationClock func() time.Time
	toolDiscoveries     sync.Map // toolDiscoveryKey -> *toolDiscovery; in-flight only
	policyCacheMu       sync.RWMutex
	policyCache         map[string]compiledPolicySnapshot
	hookCache           kindCache[hooks.Policy]
	priceCache          kindCache[usageledger.Price]
	discountCache       kindCache[pricecatalog.ContractDiscount]
	apValidationMu      sync.RWMutex
	apValidationCache   map[apValidationKey]cachedAPValidation
	surfaces            surfaceCache
	apDecoded           apDecodeCache
	// Tags resolves record tags (access point labels and the allowlisted
	// X-AIPlex-Tags header). Nil allows no caller-supplied tags.
	Tags *TagPolicy

	// fleetClock and fleetRandom let tests control fleet time and presence
	// codes. Nil uses the wall clock and crypto/rand.
	fleetClock  func() time.Time
	fleetRandom io.Reader
	// clock overrides ConnectedHandler.now in standalone unit tests without Quota.
	clock func() time.Time

	// Request body bounds; <= 0 uses standard defaults (1 MiB control, 8 MiB model/agent).
	MaxControlBodyBytes int64
	MaxModelBodyBytes   int64
	MaxAgentBodyBytes   int64

	// Drain coordinates SIGTERM draining for metered admissions; nil disables
	// drain gating (used by standalone unit tests).
	Drain *DrainGate
}

// ConnectedHandlerConfig bundles the constructor-time dependencies of ConnectedHandler
// so server startup initializes it without scattered post-construction field mutation.
type ConnectedHandlerConfig struct {
	Store               resources.Store
	Runtime             *connections.Runtime
	Tenant              TenantResolver
	TenantPolicy        *auth.TenantPolicy
	TenantGate          *tenants.Gate
	Tools               *toolauth.Service
	ToolCredentials     *toolcredential.Provider
	ToolSessions        *toolauth.Runtime
	ResolveAccess       func(context.Context, *models.WIFIdentity) (*models.ResolvedAccess, error)
	AccessPoint         AccessPointOptions
	Drain               *DrainGate
	Alerts              alerts.EventSink
	MCPSessions         toolexec.SessionStore
	Elevations          *elevation.Store
	MemPlex             *memplex.Service
	Development         bool
	PublicURL           string
	RequireAccessPoint  bool
	BAICProcess         *BAICProcessVerifier
	MaxControlBodyBytes int64
	MaxModelBodyBytes   int64
	MaxAgentBodyBytes   int64
	EnabledModules      []string
}

func (h *ConnectedHandler) maxControlBodyBytes() int64 {
	if h != nil && h.MaxControlBodyBytes > 0 {
		return h.MaxControlBodyBytes
	}
	return 1 << 20
}

func (h *ConnectedHandler) maxModelBodyBytes() int64 {
	if h != nil && h.MaxModelBodyBytes > 0 {
		return h.MaxModelBodyBytes
	}
	return 8 << 20
}

func (h *ConnectedHandler) maxAgentBodyBytes() int64 {
	if h != nil && h.MaxAgentBodyBytes > 0 {
		return h.MaxAgentBodyBytes
	}
	return 8 << 20
}

func effectiveSurfaceMaxBody(s modelapi.Surface, fallback int64) int64 {
	if s.Limits != nil && s.Limits.MaxBodyBytes > 0 {
		return s.Limits.MaxBodyBytes
	}
	if fallback > 0 {
		return fallback
	}
	return 8 << 20
}

func formatBodyLimitMessage(maxBytes int64) string {
	if maxBytes > 0 && maxBytes%(1<<20) == 0 {
		return fmt.Sprintf("request body exceeds %d MiB", maxBytes>>20)
	}
	if maxBytes > 0 && maxBytes%(1<<10) == 0 {
		return fmt.Sprintf("request body exceeds %d KiB", maxBytes>>10)
	}
	return fmt.Sprintf("request body exceeds %d bytes", maxBytes)
}

// allowLoopback is the outbound endpoint policy's allow_loopback setting, false
// when the handler has no runtime (nothing is then approved to call).
func (h *ConnectedHandler) allowLoopback() bool {
	return h != nil && h.Runtime != nil && h.Runtime.Config.Network.AllowLoopback
}

func NewConnectedHandlerWithConfig(cfg ConnectedHandlerConfig) *ConnectedHandler {
	h := &ConnectedHandler{
		Store:               cfg.Store,
		Runtime:             cfg.Runtime,
		Tenant:              cfg.Tenant,
		TenantPolicy:        cfg.TenantPolicy,
		TenantGate:          cfg.TenantGate,
		Tools:               cfg.Tools,
		ToolCredentials:     cfg.ToolCredentials,
		ToolSessions:        cfg.ToolSessions,
		ResolveAccess:       cfg.ResolveAccess,
		AccessPoint:         cfg.AccessPoint,
		Drain:               cfg.Drain,
		Alerts:              cfg.Alerts,
		MCPSessions:         cfg.MCPSessions,
		Elevations:          cfg.Elevations,
		MemPlex:             cfg.MemPlex,
		Development:         cfg.Development,
		PublicURL:           cfg.PublicURL,
		RequireAccessPoint:  cfg.RequireAccessPoint,
		BAICProcess:         cfg.BAICProcess,
		MaxControlBodyBytes: cfg.MaxControlBodyBytes,
		MaxModelBodyBytes:   cfg.MaxModelBodyBytes,
		MaxAgentBodyBytes:   cfg.MaxAgentBodyBytes,
	}
	if cfg.EnabledModules != nil {
		h.WithEnabledModules(cfg.EnabledModules)
	}
	if cfg.Store != nil {
		h.SkillsPlex = skillsplex.NewService(cfg.Store, skillsplex.WithTierRank(trust.TierRank))
		h.AgentPlex = agentplex.NewService(
			cfg.Store,
			agentplex.WithTierRank(trust.TierRank),
			agentplex.WithConnectionAuthorizer(h.authorizeDelegateConnection),
			agentplex.WithSkillAuthorizer(h.authorizeAgentSkillPin),
		)
		h.Trust = trust.NewService(nil, cfg.Store)
	}
	return h
}

func NewConnectedHandler(store resources.Store, runtime *connections.Runtime, tenant TenantResolver, tools *toolauth.Service, development bool) *ConnectedHandler {
	return NewConnectedHandlerWithConfig(ConnectedHandlerConfig{
		Store:       store,
		Runtime:     runtime,
		Tenant:      tenant,
		Tools:       tools,
		Development: development,
	})
}

// WithEnabledModules binds cross-Plex plans to the same explicit module set as
// route mounting. Configure before serving; nil preserves standalone defaults.
func (h *ConnectedHandler) WithEnabledModules(names []string) *ConnectedHandler {
	if names == nil {
		h.EnabledModules = nil
		return h
	}
	h.EnabledModules = map[string]bool{}
	for _, name := range names {
		h.EnabledModules[name] = true
	}
	return h
}

func idParam(r *http.Request) string {
	id := chi.URLParam(r, "id")
	if id == "" {
		id = r.PathValue("id")
	}
	return id
}

func (h *ConnectedHandler) tenant(w http.ResponseWriter, r *http.Request) (string, bool) {
	t, e := h.Tenant(r)
	if e != nil || t == "" {
		Error(w, r, 403, "TENANT_REQUIRED", "verified tenant binding required")
		return "", false
	}
	return t, true
}

func resourceError(w http.ResponseWriter, r *http.Request, e error) {
	switch {
	case errors.Is(e, resources.ErrNotFound):
		Error(w, r, 404, "NOT_FOUND", "resource not found")
	case errors.Is(e, resources.ErrConflict):
		Error(w, r, 409, "REVISION_CONFLICT", "resource revision changed")
	default:
		Error(w, r, 500, "RESOURCE_ERROR", "resource store unavailable")
	}
}

func revision(r *http.Request) (uint64, error) {
	precondition, err := resources.ParseIfMatch(r.Header.Values("If-Match"))
	return precondition.ExpectedRevision(), err
}

func (h *ConnectedHandler) trusted(r *http.Request, resource string) (contracts.RequestContext, error) {
	tenant, e := h.Tenant(r)
	if e != nil {
		return contracts.RequestContext{}, e
	}
	identity := GetWIFIdentity(r.Context())
	if identity == nil {
		return contracts.RequestContext{}, fmt.Errorf("verified identity required")
	}
	return contracts.RequestContext{Version: contracts.Version, TenantID: tenant, RequestID: GetRequestID(r.Context()), PrincipalID: identity.PrincipalID, ActorID: identity.ActorID, ResourceID: resource}, nil
}

func scopeAllowed(scopes []string, required string) bool {
	for _, s := range scopes {
		if s == required {
			return true
		}
		if strings.HasSuffix(s, ":*") && strings.HasPrefix(required, strings.TrimSuffix(s, "*")) {
			return true
		}
	}
	return false
}

func (h *ConnectedHandler) authorize(r *http.Request, required string) error {
	access := GetWIFAccess(r.Context())
	if access == nil {
		return fmt.Errorf("action grant required")
	}
	scopes, err := h.effectiveScopes(r.Context(), GetWIFIdentity(r.Context()), access.Scopes)
	if err != nil {
		return err
	}
	if !scopeAllowed(scopes, required) {
		return fmt.Errorf("action grant required")
	}
	return nil
}

// AuthorizeCurrent re-resolves the caller's grants and requires scope.
func (h *ConnectedHandler) AuthorizeCurrent(r *http.Request, scope string) error {
	return h.authorizeCurrent(r.Context(), r, scope)
}

// authorizeCurrent re-resolves grants at the dispatch boundary. Quota-protected
// hosts must supply their authoritative resolver rather than reuse ingress grants.
func (h *ConnectedHandler) authorizeCurrent(ctx context.Context, r *http.Request, required string) error {
	return h.authorizeAllCurrent(ctx, r, required)
}

// Resolve one coherent authority snapshot for an intersection of required
// grants. Separate refreshes could combine permissions that never coexisted.
func (h *ConnectedHandler) authorizeAllCurrent(ctx context.Context, r *http.Request, required ...string) error {
	if h.ResolveAccess == nil {
		if h.Quota != nil {
			return fmt.Errorf("current access resolver unavailable")
		}
		for _, scope := range required {
			if err := h.authorize(r, scope); err != nil {
				return err
			}
		}
		return nil
	}
	identity := GetWIFIdentity(r.Context())
	if identity == nil {
		return fmt.Errorf("verified identity required")
	}
	access, err := h.resolveCurrentAccess(ctx, r)
	if err != nil {
		return err
	}
	scopes, err := h.effectiveScopes(ctx, identity, access.Scopes)
	if err != nil {
		return err
	}
	for _, scope := range required {
		if !scopeAllowed(scopes, scope) {
			return fmt.Errorf("current execution grant required")
		}
	}
	return nil
}

func (h *ConnectedHandler) budgetAdjustmentCache() *AdjustmentCache {
	if h == nil {
		return nil
	}
	h.budgetMu.Lock()
	defer h.budgetMu.Unlock()
	if h.adjustmentCache == nil && h.Store != nil {
		c := NewAdjustmentCache(h.Store)
		c.Now = h.now
		h.adjustmentCache = c
	}
	return h.adjustmentCache
}

// AttachBudgetAdjustments initializes the handler's AdjustmentCache once when
// Store is configured and attaches it to QuotaHost.
func (h *ConnectedHandler) AttachBudgetAdjustments() {
	if h == nil {
		return
	}
	cache := h.budgetAdjustmentCache()
	if h.Quota != nil && cache != nil {
		h.Quota.SetBudgetAdjustments(cache)
	}
}

func decodeSpec(raw []byte, value any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if e := decoder.Decode(value); e != nil {
		return e
	}
	if e := decoder.Decode(new(any)); e != io.EOF {
		return fmt.Errorf("trailing resource specification")
	}
	return nil
}

func (h *ConnectedHandler) checkNetworkRef(ctx context.Context, tenant, ref string) error {
	if ref == "" {
		return nil
	}
	_, e := h.Store.Get(ctx, tenant, "network-profile", ref)
	return e
}
