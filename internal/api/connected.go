package api

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/deployment"
	"github.com/vamsiramakrishnan/aiplex/pkg/elevation"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/governance"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/mcpregistry"
	"github.com/vamsiramakrishnan/aiplex/pkg/memplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/networking"
	"github.com/vamsiramakrishnan/aiplex/pkg/providerlimits"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
	"github.com/vamsiramakrishnan/aiplex/pkg/skillsplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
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
	// Provenance records the MCP Registry entry the connection was imported
	// from. It is informational and never read by authorization or dispatch.
	Provenance *mcpregistry.Provenance `json:"provenance,omitempty"`
}
type ConnectedHandler struct {
	ToolSessions  *toolauth.Runtime
	Quota         *QuotaHost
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
	// Capacity holds the last provider limit observation per tenant+surface.
	Capacity *providerlimits.Store
	// CapacityGate acts on Capacity for surfaces with a capacity_policy.
	CapacityGate *providerlimits.Gate
	// Breakers are the circuit breakers of routed access-point models, and
	// ResponseCache their exact-match response cache. Both are per process
	// (created on first use); nothing is shared between replicas.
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
	toolCredentialsMu   sync.Mutex
	toolAnnotationClock func() time.Time
	policyCacheMu       sync.RWMutex
	policyCache         map[string]compiledPolicySnapshot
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

func NewConnectedHandler(store resources.Store, runtime *connections.Runtime, tenant TenantResolver, tools *toolauth.Service, development bool) *ConnectedHandler {
	h := &ConnectedHandler{Store: store, Runtime: runtime, Tenant: tenant, Tools: tools, Development: development}
	if store != nil {
		h.SkillsPlex = skillsplex.NewService(store, skillsplex.WithTierRank(trust.TierRank))
		h.AgentPlex = agentplex.NewService(
			store,
			agentplex.WithTierRank(trust.TierRank),
			agentplex.WithConnectionAuthorizer(h.authorizeDelegateConnection),
			agentplex.WithSkillAuthorizer(h.authorizeAgentSkillPin),
		)
		h.Trust = trust.NewService(nil, store)
	}
	return h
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
func (h *ConnectedHandler) Resources(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tenant, ok := h.tenant(w, r)
		if !ok {
			return
		}
		id := idParam(r)
		if kind == governance.BindingKind && r.Method == http.MethodGet {
			resource := id
			if resource == "" {
				resource = "bindings"
			}
			if h.authorize(r, "aiplex:governance:read:"+resource) != nil {
				Error(w, r, 403, "ACTION_DENIED", "native binding read grant required")
				return
			}
		}
		if (kind == "deployment-intent" || kind == "deployment-plan") && r.Method == http.MethodGet {
			access := GetWIFAccess(r.Context())
			identity := GetWIFIdentity(r.Context())
			if (access != nil && (identity == nil || identity.ActorID != "")) || !privilegedOrDevelopment(r, h.Development, models.RoleAdmin, models.RoleDeployer) {
				Error(w, r, 403, "RESOURCE_FORBIDDEN", "deployment resource access requires an administrative role")
				return
			}
		}
		switch r.Method {
		case http.MethodGet:
			if id == "" {
				if h.resourcePage(w, r, tenant, kind) {
					return
				}
				records, e := h.Store.List(r.Context(), tenant, kind)
				if e != nil {
					resourceError(w, r, e)
					return
				}
				JSON(w, 200, records)
				return
			}
			rec, e := h.Store.Get(r.Context(), tenant, kind, id)
			if e != nil {
				resourceError(w, r, e)
				return
			}
			w.Header().Set("ETag", fmt.Sprintf("\"%d\"", rec.Revision))
			JSON(w, 200, rec)
		case http.MethodPut:
			expected, e := revision(r)
			if e != nil {
				Error(w, r, 400, "INVALID_REVISION", "If-Match must be a revision")
				return
			}
			maxBody := h.maxControlBodyBytes()
			payload, e := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
			if e != nil {
				Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "could not read JSON body")
				return
			}
			if int64(len(payload)) > maxBody {
				Error(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", formatBodyLimitMessage(maxBody))
				return
			}
			if e = h.validate(r.Context(), tenant, kind, id, payload); e != nil {
				if errors.Is(e, errAccessPointUnavailable) {
					Error(w, r, 503, "RESOURCE_STORE_UNAVAILABLE", "a referenced resource could not be read")
					return
				}
				if field, ok := specErrorField(e); ok {
					JSON(w, 400, models.APIError{Code: "INVALID_SPEC", Message: e.Error(), Details: map[string]any{"field": field}, RequestID: GetRequestID(r.Context())})
					return
				}
				Error(w, r, 400, "INVALID_SPEC", e.Error())
				return
			}
			rec, e := h.Store.Put(r.Context(), resources.Record{TenantID: tenant, Kind: kind, ID: id, Spec: payload}, expected)
			if e != nil {
				resourceError(w, r, e)
				return
			}
			if kind == AccessPolicyKind {
				h.invalidateAccessPolicyCache(tenant)
			}
			w.Header().Set("ETag", fmt.Sprintf("\"%d\"", rec.Revision))
			JSON(w, 200, rec)
		case http.MethodDelete:
			expected, e := revision(r)
			if e != nil || expected == 0 {
				Error(w, r, 428, "REVISION_REQUIRED", "If-Match revision required")
				return
			}
			if e = h.Store.Delete(r.Context(), tenant, kind, id, expected); e != nil {
				resourceError(w, r, e)
				return
			}
			if kind == AccessPolicyKind {
				h.invalidateAccessPolicyCache(tenant)
			}
			w.WriteHeader(204)
		default:
			w.WriteHeader(405)
		}
	}
}
func (h *ConnectedHandler) validate(ctx context.Context, tenant, kind, id string, raw []byte) error {
	if kind == governance.BindingKind {
		return h.validateAgentBinding(tenant, id, raw)
	}
	if kind == usageledger.PriceKind {
		_, e := usageledger.DecodePrice(id, raw)
		return e
	}
	if id == "" {
		return fmt.Errorf("resource id required")
	}
	if kind == AccessPointKind {
		_, e := h.validateAccessPoint(ctx, tenant, id, raw)
		return e
	}
	if kind == HookPolicyKind {
		return h.validateHookPolicy(ctx, tenant, id, raw)
	}
	if kind == AccessPolicyKind {
		return h.validateAccessPolicy(id, raw)
	}
	validateNetworkRef := func(ref string) error {
		if ref == "" {
			return nil
		}
		_, e := h.Store.Get(ctx, tenant, "network-profile", ref)
		return e
	}
	switch kind {
	case "model-surface":
		var c ModelConnection
		if e := decodeSpec(raw, &c); e != nil {
			return e
		}
		if strings.ContainsAny(c.BillingProject, "\r\n /?#") {
			return fmt.Errorf("invalid billing project")
		}
		if c.Surface.ID != id {
			return fmt.Errorf("surface id mismatch")
		}
		if e := c.Surface.Validate(); e != nil {
			return e
		}
		if e := h.Quota.checkSecondsSurface(tenant, c.Surface); e != nil {
			return e
		}
		if e := validateCapacityPolicy(c); e != nil {
			return e
		}
		if c.Surface.Provider != nil {
			return h.validateProviderConnection(ctx, tenant, c, validateNetworkRef)
		}
		if c.Auth != nil {
			return fmt.Errorf("auth applies only to provider surfaces; Google surfaces use identity_ref")
		}
		if e := h.Runtime.CheckDestination(tenant, c.IdentityRef, c.Surface.Origin); e != nil {
			return e
		}
		p, e := endpointpolicy.New(h.Runtime.Config.Network)
		if e != nil {
			return e
		}
		if e = p.ValidateURL(c.Surface.Origin); e != nil {
			return e
		}
		return validateNetworkRef(c.NetworkProfileRef)
	case "agent-connection":
		var c cloudagents.Connection
		if e := decodeSpec(raw, &c); e != nil {
			return e
		}
		if c.ID != id || c.TenantID != tenant {
			return fmt.Errorf("agent connection identity mismatch")
		}
		if e := c.ValidateWith(h.allowLoopback()); e != nil {
			return e
		}
		if e := h.checkAgentGovernanceRef(ctx, tenant, c); e != nil {
			return e
		}
		if e := h.Runtime.CheckDestination(tenant, c.IdentityRef, c.Endpoint); e != nil {
			return e
		}
		p, e := endpointpolicy.New(h.Runtime.Config.Network)
		if e != nil {
			return e
		}
		if e = p.ValidateURL(c.Endpoint); e != nil {
			return e
		}
		return validateNetworkRef(c.NetworkProfileRef)
	case "network-profile":
		var p networking.Profile
		if e := decodeSpec(raw, &p); e != nil {
			return e
		}
		if p.ID != id || p.TenantID != tenant {
			return fmt.Errorf("network profile identity mismatch")
		}
		return p.Validate()
	case "deployment-intent":
		var intent deployment.Intent
		if e := decodeSpec(raw, &intent); e != nil {
			return e
		}
		if intent.ID != id {
			return fmt.Errorf("intent id mismatch")
		}
		if e := intent.Validate(); e != nil {
			return e
		}
		provider := h.Deployments[intent.ProviderRef]
		if provider == nil {
			return fmt.Errorf("deployment provider not configured")
		}
		binding, bindingErr := provider.Binding(tenant, intent.BindingID)
		if bindingErr != nil || binding.ResourceID != id {
			return fmt.Errorf("deployment binding does not own this tenant intent")
		}
		return validateNetworkRef(intent.NetworkProfileRef)
	case "client-destination":
		var d clientplex.Destination
		if e := decodeSpec(raw, &d); e != nil {
			return e
		}
		if d.ID != id || len(d.Protocols) == 0 {
			return fmt.Errorf("destination identity and protocols required")
		}
		if d.Availability != "configured" && d.Availability != "unverified" && d.Availability != "unavailable" {
			return fmt.Errorf("destination availability must be configured/unverified/unavailable until probed")
		}
		p, e := endpointpolicy.New(h.Runtime.Config.Network)
		if e != nil {
			return e
		}
		return p.ValidateURL(d.Endpoint)
	case "tool-connection":
		var c ToolConnection
		if e := decodeSpec(raw, &c); e != nil {
			return e
		}
		if c.ID != id {
			return fmt.Errorf("tool connection id mismatch")
		}
		if e := h.validateToolAuth(ctx, tenant, c); e != nil {
			return e
		}
		if c.ClientRegistrationRef != "" {
			record, e := h.Store.Get(ctx, tenant, clientplex.Kind, c.ClientRegistrationRef)
			if e != nil {
				return e
			}
			var registration clientplex.Registration
			if json.Unmarshal(record.Spec, &registration) != nil || registration.ID != c.ClientRegistrationRef {
				return fmt.Errorf("invalid referenced developer-client registration")
			}
			// Developer application identity and issuer-scoped OAuth profile
			// identity are distinct. Linking them does not require equal IDs.
		}
		if c.Execution == nil || c.Issuer != "" || !reflect.DeepEqual(c.Client, toolauth.ClientProfile{}) || c.Execution.CredentialMode == toolexec.DelegatedOAuth {
			if e := toolauth.ValidateClientProfile(c.Client); e != nil {
				return e
			}
			if e := toolauth.ValidateConnection(toolauth.Connection{TenantID: tenant, ID: id, ResourceURL: c.ResourceURL, Issuer: c.Issuer}); e != nil {
				return e
			}
		}
		if c.Execution != nil {
			if c.Execution.CredentialMode == toolexec.DelegatedOAuth && c.Issuer == "" {
				return fmt.Errorf("delegated OAuth requires an exact issuer")
			}
			if c.Execution.ID != id || c.Execution.Endpoint != c.ResourceURL {
				return fmt.Errorf("execution identity and endpoint must match the saved connection")
			}
			if e := c.Execution.Validate(); e != nil {
				return e
			}
			if e := h.Quota.checkToolUsageConnection(tenant, c); e != nil {
				return e
			}
			if c.Execution.CredentialMode != toolexec.DelegatedOAuth && c.Execution.CredentialMode != toolexec.ConnectionAuth {
				if e := h.Runtime.CheckDestination(tenant, c.Execution.IdentityRef, c.ResourceURL); e != nil {
					return e
				}
				identity, e := h.Runtime.Identity(tenant, c.Execution.IdentityRef)
				if e != nil || identity.Type == "aws-default" || identity.Type == "aws-sts-web-identity" {
					return fmt.Errorf("managed tool execution requires an approved bearer credential adapter")
				}
			}
		}
		p, e := endpointpolicy.New(h.Runtime.Config.Network)
		if e != nil {
			return e
		}
		if e = p.ValidateURL(c.ResourceURL); e != nil {
			return e
		}
		return validateNetworkRef(c.NetworkProfileRef)
	}
	return fmt.Errorf("unknown resource kind")
}
func (h *ConnectedHandler) NetworkPlan(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	rec, e := h.Store.Get(r.Context(), tenant, "network-profile", idParam(r))
	if e != nil {
		resourceError(w, r, e)
		return
	}
	var p networking.Profile
	if e = json.Unmarshal(rec.Spec, &p); e != nil {
		resourceError(w, r, e)
		return
	}
	plan, e := networking.Plan(p)
	if e != nil {
		Error(w, r, 400, "INVALID_PLAN", e.Error())
		return
	}
	JSON(w, 200, plan)
}
func (h *ConnectedHandler) RegisterTool(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	if h.Tools == nil {
		Error(w, r, 503, "REGISTRATION_UNAVAILABLE", "configure outbound endpoint policy and secure credential storage")
		return
	}
	rec, e := h.Store.Get(r.Context(), tenant, "tool-connection", idParam(r))
	if e != nil {
		resourceError(w, r, e)
		return
	}
	var c ToolConnection
	if e = json.Unmarshal(rec.Spec, &c); e != nil {
		resourceError(w, r, e)
		return
	}
	if e = h.validate(r.Context(), tenant, "tool-connection", idParam(r), rec.Spec); e != nil {
		Error(w, r, 409, "CONNECTION_UNAVAILABLE", "saved tool connection references are unavailable")
		return
	}
	expected := uint64(0)
	prior, readErr := h.Store.Get(r.Context(), tenant, "oauth-registration", c.ID)
	if readErr == nil {
		expected = prior.Revision
	} else if !errors.Is(readErr, resources.ErrNotFound) {
		resourceError(w, r, readErr)
		return
	}
	registration, e := h.Tools.Prepare(r.Context(), toolauth.Connection{TenantID: tenant, ID: c.ID, ResourceURL: c.ResourceURL, Issuer: c.Issuer}, c.Client)
	if e != nil {
		Error(w, r, 502, "REGISTRATION_FAILED", e.Error())
		return
	}
	current, readErr := h.Store.Get(r.Context(), tenant, "tool-connection", c.ID)
	if readErr != nil || current.Revision != rec.Revision {
		Error(w, r, 409, "CONNECTION_CHANGED", "tool connection changed during OAuth registration; retry with its current revision")
		return
	}
	saved, e := h.Store.Put(r.Context(), resources.Record{TenantID: tenant, Kind: "oauth-registration", ID: c.ID, Spec: registration.CopyJSON()}, expected)
	if e != nil {
		resourceError(w, r, e)
		return
	}
	JSON(w, 200, saved)
}
func (h *ConnectedHandler) ModelOperations(w http.ResponseWriter, r *http.Request) {
	if provider := r.URL.Query().Get("provider"); provider != "" {
		descriptor, ok := modelapi.ProviderByID(provider)
		if !ok {
			Error(w, r, 404, "NOT_FOUND", "unknown model provider")
			return
		}
		JSON(w, 200, descriptor)
		return
	}
	JSON(w, 200, modelapi.Operations())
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

func outboundTokenContext(reqCtx context.Context, r *http.Request) context.Context {
	return outboundTokenContextWithTenant(reqCtx, r, "")
}

func outboundTokenContextWithTenant(reqCtx context.Context, r *http.Request, verifiedTenant string) context.Context {
	if reqCtx == nil {
		reqCtx = context.Background()
	}
	if r == nil {
		return reqCtx
	}
	id := GetWIFIdentity(r.Context())
	if id == nil || id.PrincipalID == "" {
		return reqCtx
	}
	if tok, exp, ok := auth.RawBearerFromContext(r.Context()); ok && tok != "" && connections.IsCompactSignedJWT(tok) {
		reqCtx = connections.WithSubjectToken(reqCtx, connections.SubjectToken{
			PrincipalID: id.PrincipalID,
			Token:       tok,
			ExpiresAt:   exp,
		})
	}
	tenant := ""
	if binding, err := TenantBindingFromContext(r.Context()); err == nil && binding.ID != "" {
		if verifiedTenant == "" || binding.ID == verifiedTenant {
			tenant = binding.ID
		}
	} else if errors.Is(err, auth.ErrTenantRequired) && verifiedTenant != "" {
		tenant = verifiedTenant
	}
	if tenant != "" {
		reqCtx = connections.WithDelegatedPrincipal(reqCtx, tenant, id.PrincipalID)
	}
	return reqCtx
}

type delegatedOAuthState struct {
	mu  sync.Mutex
	err *connections.DelegatedOAuthRequiredError
}

func (s *delegatedOAuthState) record(tenant, identityRef string, err error) {
	if s == nil || err == nil {
		return
	}
	var oauthErr *connections.DelegatedOAuthRequiredError
	if errors.As(err, &oauthErr) && oauthErr != nil {
		s.mu.Lock()
		s.err = oauthErr
		s.mu.Unlock()
		return
	}
	if errors.Is(err, identityplex.ErrDelegatedOAuthRequired) {
		s.mu.Lock()
		s.err = &connections.DelegatedOAuthRequiredError{
			TenantID:    tenant,
			IdentityRef: identityRef,
			Reason:      "delegated OAuth authorization required",
		}
		s.mu.Unlock()
	}
}

func (s *delegatedOAuthState) get() *connections.DelegatedOAuthRequiredError {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

type delegatedOAuthResponseWriter struct {
	http.ResponseWriter
	state       *delegatedOAuthState
	wrote       bool
	intercepted bool
}

func (w *delegatedOAuthResponseWriter) WriteHeader(status int) {
	if w.wrote || w.intercepted {
		return
	}
	if status == http.StatusServiceUnavailable && w.state.get() != nil {
		w.intercepted = true
		return
	}
	w.wrote = true
	w.ResponseWriter.WriteHeader(status)
}

func (w *delegatedOAuthResponseWriter) Write(p []byte) (int, error) {
	if !w.wrote && !w.intercepted {
		w.WriteHeader(http.StatusOK)
	}
	if w.intercepted {
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}

func (w *delegatedOAuthResponseWriter) Flush() {
	if w.intercepted {
		return
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *delegatedOAuthResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if w.intercepted || w.wrote {
		return nil, nil, fmt.Errorf("response already written")
	}
	h, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("hijack unsupported")
	}
	w.wrote = true
	return h.Hijack()
}

func (w *delegatedOAuthResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func sanitizeHeaderQuoted(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == '"' || r == '\\' {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func writeDelegatedOAuthRequired(w http.ResponseWriter, r *http.Request, err error) bool {
	var oauthErr *connections.DelegatedOAuthRequiredError
	hasTyped := errors.As(err, &oauthErr) && oauthErr != nil
	if !hasTyped && !errors.Is(err, identityplex.ErrDelegatedOAuthRequired) {
		return false
	}
	if !hasTyped {
		oauthErr = &connections.DelegatedOAuthRequiredError{
			Reason: "delegated OAuth authorization required",
		}
	}

	details := map[string]any{}
	if oauthErr.IdentityRef != "" {
		details["identity_ref"] = oauthErr.IdentityRef
	}
	authorizePath := ""
	if oauthErr.OAuthProfileRef != "" {
		escapedRef := url.PathEscape(oauthErr.OAuthProfileRef)
		authorizePath = "/api/v1/identity/oauth-profiles/" + escapedRef + "/authorize"
		details["oauth_profile_ref"] = oauthErr.OAuthProfileRef
		details["authorize_path"] = authorizePath
		details["callback_path"] = "/api/v1/identity/oauth-profiles/" + escapedRef + "/callback"
		details["status_path"] = "/api/v1/identity/oauth-profiles/" + escapedRef + "/status"
	}
	if oauthErr.Preset != "" {
		details["preset"] = oauthErr.Preset
	}
	if oauthErr.DisplayName != "" {
		details["display_name"] = oauthErr.DisplayName
	}
	if oauthErr.Issuer != "" {
		details["issuer"] = oauthErr.Issuer
	}
	if oauthErr.AuthorizationEndpoint != "" {
		details["authorization_endpoint"] = oauthErr.AuthorizationEndpoint
	}
	if oauthErr.TokenEndpoint != "" {
		details["token_endpoint"] = oauthErr.TokenEndpoint
	}
	if oauthErr.ClientID != "" {
		details["client_id"] = oauthErr.ClientID
	}
	if len(oauthErr.Scopes) > 0 {
		details["scopes"] = append([]string(nil), oauthErr.Scopes...)
	}
	if len(oauthErr.RedirectURIs) > 0 {
		details["redirect_uris"] = append([]string(nil), oauthErr.RedirectURIs...)
	}
	if oauthErr.PKCERequired {
		details["pkce_required"] = true
	}
	if oauthErr.HostedDomain != "" {
		details["hosted_domain"] = oauthErr.HostedDomain
	}
	if oauthErr.LoginMethod != nil {
		details["login_method"] = oauthErr.LoginMethod
	}
	if oauthErr.Reason != "" {
		details["reason"] = oauthErr.Reason
	}

	wwwAuth := `Bearer realm="aiplex", error="delegated_oauth_required", error_description="delegated OAuth authorization required"`
	if oauthErr.OAuthProfileRef != "" {
		wwwAuth += fmt.Sprintf(`, oauth_profile_ref="%s", authorize_path="%s"`,
			sanitizeHeaderQuoted(oauthErr.OAuthProfileRef),
			sanitizeHeaderQuoted(authorizePath))
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("WWW-Authenticate", wwwAuth)
	if r != nil && accessPointRequest(r) {
		errorcode.Set(w.Header(), "DELEGATED_OAUTH_REQUIRED")
	}

	msg := "delegated OAuth authorization required"
	if oauthErr.OAuthProfileRef != "" {
		msg = fmt.Sprintf("delegated OAuth authorization required for profile %q; authorize via POST %s", oauthErr.OAuthProfileRef, authorizePath)
	}
	var reqID, traceID string
	if r != nil {
		reqID = GetRequestID(r.Context())
		traceID = telemetry.TraceID(r.Context())
	}
	JSON(w, http.StatusUnauthorized, models.APIError{
		Code:      "DELEGATED_OAUTH_REQUIRED",
		Message:   msg,
		Details:   details,
		RequestID: reqID,
		TraceID:   traceID,
	})
	return true
}

func (h *ConnectedHandler) NativeModel(w http.ResponseWriter, r *http.Request) {
	w, r, _ = ensureDispatchResponseWriter(w, r)
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	r, release, ok := h.requireExecutionAdmission(w, r, tenant)
	if !ok {
		return
	}
	defer release()
	id := idParam(r)
	w, r, usage := h.beginUsage(w, r, tenant, usageledger.PlaneLLM, id)
	defer usage.finish()
	record, e := h.Store.Get(r.Context(), tenant, "model-surface", id)
	if e != nil {
		resourceError(w, r, e)
		return
	}
	var connection ModelConnection
	if e = json.Unmarshal(record.Spec, &connection); e != nil {
		resourceError(w, r, e)
		return
	}
	if e = h.checkNetworkRef(r.Context(), tenant, connection.NetworkProfileRef); e != nil {
		Error(w, r, 503, "NETWORK_PROFILE_UNAVAILABLE", "network profile unavailable")
		return
	}
	if e = h.checkModelDestination(tenant, connection); e != nil {
		Error(w, r, 503, "CREDENTIAL_DESTINATION_DENIED", e.Error())
		return
	}
	policy := h.Runtime.Policy
	if policy == nil {
		Error(w, r, 503, "NETWORK_UNAVAILABLE", "native outbound policy unavailable")
		return
	}
	liveDialer, e := modelapi.NewLiveDialer(policy, nil)
	if e != nil {
		Error(w, r, 503, "LIVE_UNAVAILABLE", e.Error())
		return
	}
	headers := http.Header{}
	if connection.BillingProject != "" {
		headers.Set("X-Goog-User-Project", connection.BillingProject)
	}
	oauthState := &delegatedOAuthState{}
	opts := modelapi.Options{MaxBodyBytes: min(effectiveSurfaceMaxBody(connection.Surface, h.maxModelBodyBytes()), modelapi.MaxMaxBodyBytes), UpstreamHeaders: headers, HTTPClient: telemetry.Client(h.Runtime.Streaming), TokenSource: modelapi.TokenSourceFunc(func(ctx context.Context) (string, error) {
		tok, err := h.Runtime.Token(outboundTokenContextWithTenant(ctx, r, tenant), tenant, connection.IdentityRef)
		if err != nil {
			oauthState.record(tenant, connection.IdentityRef, err)
		}
		return tok, err
	}), Context: func(req *http.Request) (contracts.RequestContext, error) { return h.trusted(req, id) }, Authorize: func(ctx context.Context, request contracts.RequestContext, s modelapi.Surface, op modelapi.Operation, m modelapi.Metadata) error {
		// Every required grant is checked (not just the first) so a refusal
		// through an access point can name all that are missing.
		required := []string{"llm:surface:" + id + ":" + op.ID}
		if m.Agent != "" {
			required = append(required, "llm:agent:"+m.Agent)
		}
		if m.Model != "" {
			model, e := s.ModelID(m.Model)
			if e != nil {
				return e
			}
			required = append(required, "llm:model:"+model)
		}
		var missing []string
		for _, scope := range required {
			if h.authorize(r, scope) != nil {
				missing = append(missing, scope)
			}
		}
		if len(missing) == 0 {
			return h.evaluateModelAccessPolicy(r, tenant, id, s, op, m, usage)
		}
		if call := accessPointCallFrom(r.Context()); call != nil {
			principal := ""
			if identity := GetWIFIdentity(r.Context()); identity != nil {
				principal = identity.PrincipalID
			}
			call.missingGrant = missingGrantMessage(principal, missing)
		}
		return fmt.Errorf("action grant required")
	}, AllowShared: func(ctx context.Context, request contracts.RequestContext, s modelapi.Surface, op modelapi.Operation) bool {
		return h.authorize(r, "llm:surface:"+id+":shared-admin") == nil
	}, Ownership: resourceOwnership{store: h.Store, namespace: strconv.FormatUint(record.Revision, 10)}, LiveDialer: tracingLiveDialer{liveDialer}, AllowHTTPForTests: h.Development}
	opts.BeforeDispatch = func(ctx context.Context) error {
		return h.executionAdmission(r.WithContext(ctx), tenant)
	}
	if h.Quota != nil {
		opts.Execution = h.ModelExecutionPreparer(r, record, connection)
	}
	if connection.Surface.Provider != nil {
		if e = h.configureProviderOptions(r, tenant, id, record, connection, &opts, usage); e != nil {
			Error(w, r, 503, "CREDENTIAL_UNAVAILABLE", "provider credential is unavailable")
			return
		}
	}
	opts.Batches = resourceBatchStore{store: h.Store}
	opts.BatchSettler = batchSettler{quota: h.Quota, capture: usage, tenant: tenant}
	usage.instrumentModel(&opts, connection)
	h.installModelHooks(r, tenant, id, &opts, usage)
	defer h.installCapacityGate(r, tenant, id, connection, &opts, usage)()
	if attempt := routeAttemptFrom(r.Context()); attempt != nil {
		// One attempt of a routed access-point model (access_point_routing.go).
		attempt.instrument(r, &opts, usage)
	}
	gateway, e := modelapi.NewGateway(connection.Surface, opts)
	if e != nil {
		Error(w, r, 503, "SURFACE_UNAVAILABLE", e.Error())
		return
	}
	prefix := "/api/v1/llm/native/" + id
	wrappedW := &delegatedOAuthResponseWriter{ResponseWriter: w, state: oauthState}
	http.StripPrefix(prefix, gateway).ServeHTTP(wrappedW, r)
	if oauthErr := oauthState.get(); oauthErr != nil && (wrappedW.intercepted || !wrappedW.wrote) {
		w.Header().Del("Content-Length")
		w.Header().Del("X-Content-Type-Options")
		w.Header().Del("Content-Type")
		w.Header().Del(errorcode.Header)
		usage.uncosted()
		usage.noteClass("delegated_oauth_required")
		writeDelegatedOAuthRequired(w, r, oauthErr)
		return
	}
}
func (h *ConnectedHandler) InvokeAgent(w http.ResponseWriter, r *http.Request) {
	w, r, _ = ensureDispatchResponseWriter(w, r)
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	r, release, ok := h.requireExecutionAdmission(w, r, tenant)
	if !ok {
		return
	}
	defer release()
	id := idParam(r)
	record, e := h.Store.Get(r.Context(), tenant, "agent-connection", id)
	if e != nil {
		resourceError(w, r, e)
		return
	}
	var c cloudagents.Connection
	if e = json.Unmarshal(record.Spec, &c); e != nil {
		resourceError(w, r, e)
		return
	}
	connDigest := agentConnectionDigest(record.Spec)
	r, _ = ensureRequestID(r)
	trusted, e := h.trusted(r, id)
	if e != nil {
		Error(w, r, 401, "IDENTITY_REQUIRED", e.Error())
		return
	}
	maxAgent := h.maxAgentBodyBytes()
	rawInv, e := io.ReadAll(io.LimitReader(r.Body, maxAgent+1))
	if e != nil || int64(len(rawInv)) > maxAgent {
		Error(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", "agent invocation body exceeds limit")
		return
	}
	if e = validateCanonicalAgentInvocationJSON(rawInv); e != nil {
		Error(w, r, 400, "INVALID_INVOCATION", e.Error())
		return
	}
	var in cloudagents.Invocation
	if e = json.NewDecoder(bytes.NewReader(rawInv)).Decode(&in); e != nil {
		Error(w, r, 400, "INVALID_INVOCATION", "invalid native invocation")
		return
	}
	if strings.TrimSpace(in.Operation) == "" || in.Operation != strings.TrimSpace(in.Operation) {
		// An empty operation would be checked as "a2a:agent:{id}:", which
		// wildcard grants match.
		Error(w, r, 400, "INVALID_INVOCATION", "operation required")
		return
	}
	if e = h.authorize(r, "a2a:agent:"+id+":"+in.Operation); e != nil {
		if !h.authorizeAgentConnectionShareRequest(r.Context(), r, tenant, id, connDigest) {
			Error(w, r, 403, "ACTION_DENIED", e.Error())
			return
		}
	}
	sum, tErr := h.evaluateConnectionTrust(r.Context(), tenant, id, connDigest)
	if tErr != nil {
		writeAgentPlexError(w, r, tErr)
		return
	}
	if sum.Quarantined || sum.Tier == trust.TierQuarantined {
		reason := sum.QuarantineReason
		if reason == "" {
			reason = "quarantined"
		}
		Error(w, r, http.StatusForbidden, "TRUST_POLICY_DENIED", fmt.Sprintf("agent %q (%s) is quarantined: %s", id, connDigest, reason))
		return
	}
	w, r, usage := h.beginUsage(w, r, tenant, usageledger.PlaneA2A, id)
	defer usage.finish()
	usage.set(func(rec *usageledger.Record) {
		rec.ResourceDigest = connDigest
	})
	usage.agent(c.Provider, in.Operation)
	if e = h.checkAgentGovernanceRef(r.Context(), tenant, c); e != nil {
		Error(w, r, 503, "GOVERNANCE_BINDING_UNAVAILABLE", "native governance binding is unavailable or targets another runtime")
		return
	}
	if e = h.checkNetworkRef(r.Context(), tenant, c.NetworkProfileRef); e != nil {
		Error(w, r, 503, "NETWORK_PROFILE_UNAVAILABLE", "network profile unavailable")
		return
	}
	if e = h.Runtime.CheckDestination(tenant, c.IdentityRef, c.Endpoint); e != nil {
		Error(w, r, 503, "CREDENTIAL_DESTINATION_DENIED", e.Error())
		return
	}
	policy := h.Runtime.Policy
	if policy == nil {
		Error(w, r, 503, "NETWORK_UNAVAILABLE", "native outbound policy unavailable")
		return
	}
	identity, e := h.Runtime.Identity(tenant, c.IdentityRef)
	if e != nil {
		Error(w, r, 503, "IDENTITY_UNAVAILABLE", e.Error())
		return
	}
	var credential cloudagents.Authenticator
	if identity.Type == "aws-default" || identity.Type == "aws-sts-web-identity" {
		service := "bedrock"
		if c.Provider == cloudagents.AgentCoreRuntime {
			service = "bedrock-agentcore"
		}
		credential = lazyAWSAgentCredentials{handler: h, request: r, tenant: tenant, connection: c, identityType: identity.Type, service: service}
	} else {
		credential = cloudagents.BearerCredentials{Token: func(ctx context.Context) (string, error) {
			return h.Runtime.Token(outboundTokenContextWithTenant(ctx, r, tenant), tenant, c.IdentityRef)
		}}
	}
	options := []cloudagents.Option{cloudagents.WithSessionStore(cloudSessions{h.Store}), cloudagents.AllowLoopbackHTTP(h.allowLoopback())}
	if h.Quota != nil {
		options = append(options, cloudagents.WithExecutionPreparer(usage.agentPreparer(h.AgentExecutionPreparer(w, r, record, c))))
	}
	invoker, e := cloudagents.NewInvoker(c, cloudagents.AuthorizeFunc(func(ctx context.Context, a cloudagents.Action) error {
		if err := h.executionAdmission(r.WithContext(ctx), tenant); err != nil {
			return err
		}
		if call := accessPointCallFrom(r.Context()); call != nil {
			if err := call.recheckCall(ctx); err != nil {
				return err
			}
		}
		if err := h.authorizeCurrent(ctx, r, "a2a:agent:"+id+":"+a.Operation); err != nil {
			if isExecutionAuthorityError(err) {
				return err
			}
			if !h.authorizeAgentConnectionShareRequest(ctx, r, tenant, id, connDigest) {
				return quotaStatus(403, "ACTION_DENIED", "current native agent action grant required")
			}
		}
		if err := h.evaluateDirectAgentAccessPolicy(ctx, r, tenant, id, "", a.Operation, string(c.Provider), sum, rawInv, usage); err != nil {
			return err
		}
		return nil
	}), telemetry.Client(h.Runtime.Streaming), credential, options...)
	if e != nil {
		Error(w, r, 503, "AGENT_UNAVAILABLE", e.Error())
		return
	}
	invokeCtx, cancel := context.WithTimeout(r.Context(), 30*time.Minute)
	defer cancel()
	response, e := invoker.Invoke(invokeCtx, trusted, in)
	if e != nil {
		usage.noteError(e)
		if writeDelegatedOAuthRequired(w, r, e) {
			usage.uncosted()
			usage.noteClass("delegated_oauth_required")
			return
		}
		var failure *execution.StatusError
		if errors.As(e, &failure) {
			if failure.RetryAfter > 0 {
				seconds := failure.RetryAfter / time.Second
				if failure.RetryAfter%time.Second != 0 {
					seconds++
				}
				w.Header().Set("Retry-After", strconv.FormatInt(int64(seconds), 10))
			}
			Error(w, r, failure.Status, failure.Code, failure.Message)
			return
		}
		Error(w, r, 502, "INVOCATION_FAILED", "agent connection "+id+": upstream agent invocation failed")
		return
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
		// The caller never supplies the credential the agent runtime sees: the
		// gateway presents the connection's own. So the runtime's 401 or 403
		// means that credential was refused, not the caller's. Answer 502 with a
		// code that says so, as the model path does, and relay none of the
		// runtime's body. The ledger notes the class upstream_auth.
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20))
		usage.noteClass("upstream_auth")
		Error(w, r, http.StatusBadGateway, AgentCredentialRejectedCode, "agent connection "+id+": the agent runtime refused the gateway's credential for it, so the request was not processed. This is not a problem with the credential you sent; ask the operator to check the connection's identity profile.")
		return
	}
	for _, name := range []string{"Content-Type", "Cache-Control", "Retry-After"} {
		if v := response.Header.Get(name); v != "" {
			w.Header().Set(name, v)
		}
	}
	if upstreamID := response.Header.Get("X-Request-Id"); upstreamID != "" {
		w.Header().Set(UpstreamRequestIDHeader, upstreamID)
	}
	w.WriteHeader(response.StatusCode)
	copyNativeStream(w, usage.agentBody(response.Body))
}

// AgentCredentialRejectedCode is the error code of an agent invocation whose
// runtime refused the gateway's credential for the connection.
const AgentCredentialRejectedCode = "AGENT_CREDENTIAL_REJECTED"

type resourceOwnership struct {
	store     resources.Store
	namespace string
}

func ownershipID(o modelapi.Owner, r modelapi.Resource) string {
	b, _ := json.Marshal([]string{o.SurfaceID, r.Kind, r.ID})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
func (s resourceOwnership) Bind(ctx context.Context, o modelapi.Owner, r modelapi.Resource) error {
	id := ownershipID(modelapi.Owner{TenantID: o.TenantID, PrincipalID: o.PrincipalID, SurfaceID: o.SurfaceID + "@" + s.namespace}, r)
	payload, _ := json.Marshal(o)
	_, e := s.store.Put(ctx, resources.Record{TenantID: o.TenantID, Kind: "model-resource-owner", ID: id, Spec: payload}, 0)
	if errors.Is(e, resources.ErrConflict) {
		return s.Check(ctx, o, r)
	}
	return e
}
func (s resourceOwnership) Check(ctx context.Context, o modelapi.Owner, r modelapi.Resource) error {
	rec, e := s.store.Get(ctx, o.TenantID, "model-resource-owner", ownershipID(modelapi.Owner{TenantID: o.TenantID, PrincipalID: o.PrincipalID, SurfaceID: o.SurfaceID + "@" + s.namespace}, r))
	if e != nil {
		return e
	}
	var owner modelapi.Owner
	if e = json.Unmarshal(rec.Spec, &owner); e != nil {
		return e
	}
	if owner != o {
		return fmt.Errorf("resource owner mismatch")
	}
	return nil
}

func (h *ConnectedHandler) ResolveDestination(ctx context.Context, tenant, ref string) (clientplex.Destination, error) {
	surfRec, surfErr := h.Store.Get(ctx, tenant, "model-surface", ref)
	if surfErr != nil && !errors.Is(surfErr, resources.ErrNotFound) {
		return clientplex.Destination{}, surfErr
	}
	destRec, destErr := h.Store.Get(ctx, tenant, "client-destination", ref)
	if destErr != nil && !errors.Is(destErr, resources.ErrNotFound) {
		return clientplex.Destination{}, destErr
	}
	apRec, apErr := h.Store.Get(ctx, tenant, AccessPointKind, ref)
	if apErr != nil && !errors.Is(apErr, resources.ErrNotFound) {
		return clientplex.Destination{}, apErr
	}

	found := 0
	if surfErr == nil {
		found++
	}
	if destErr == nil {
		found++
	}
	if apErr == nil {
		found++
	}
	if found == 0 {
		return clientplex.Destination{}, resources.ErrNotFound
	}
	if found > 1 {
		return clientplex.Destination{}, fmt.Errorf("destination reference is ambiguous across resource kinds")
	}

	if surfErr == nil {
		if h.EnabledModules != nil && !h.EnabledModules["llmplex"] {
			return clientplex.Destination{}, fmt.Errorf("destination LLMPlex module is disabled")
		}
		var c ModelConnection
		if e := json.Unmarshal(surfRec.Spec, &c); e != nil {
			return clientplex.Destination{}, e
		}
		if c.Surface.ID != ref {
			return clientplex.Destination{}, fmt.Errorf("surface identity mismatch")
		}
		if e := h.validate(ctx, tenant, "model-surface", ref, surfRec.Spec); e != nil {
			return clientplex.Destination{}, e
		}
		if h.PublicURL == "" {
			return clientplex.Destination{}, fmt.Errorf("trusted public gateway URL not configured")
		}
		if !clientSurfaceReady(c.Surface) {
			return clientplex.Destination{}, fmt.Errorf("surface has no enabled inference operation for its client protocol")
		}
		protocols := []string{c.Surface.Protocol}
		if c.Surface.IsBusinessAICode() {
			protocols = []string{string(modelapi.ProtocolBusinessAICode), clientplex.GenAI}
		}
		return clientplex.Destination{ID: ref, Provider: "aiplex", Endpoint: strings.TrimSuffix(h.PublicURL, "/") + "/api/v1/llm/gateway/" + ref, Protocols: protocols, ProjectID: c.Surface.Project, Location: c.Surface.Location, Availability: "configured", ModelIDs: c.Surface.Models}, nil
	}

	if apErr == nil {
		if h.EnabledModules != nil && !h.EnabledModules["llmplex"] {
			return clientplex.Destination{}, fmt.Errorf("destination LLMPlex module is disabled")
		}
		var ap AccessPoint
		if e := json.Unmarshal(apRec.Spec, &ap); e != nil {
			return clientplex.Destination{}, e
		}
		if ap.ID != "" && ap.ID != ref {
			return clientplex.Destination{}, fmt.Errorf("access point identity mismatch")
		}
		if h.PublicURL == "" {
			return clientplex.Destination{}, fmt.Errorf("trusted public gateway URL not configured")
		}
		protoSeen := map[string]bool{}
		modelSeen := map[string]bool{}
		var protocols, modelIDs []string
		addProto := func(p string) {
			if p != "" && !protoSeen[p] {
				protoSeen[p] = true
				protocols = append(protocols, p)
			}
		}
		for _, entry := range ap.Models {
			entryServed := false
			for _, backend := range entry.allBackends() {
				conn, err := h.accessPointSurface(ctx, tenant, backend.SurfaceRef)
				if err != nil {
					if !errors.Is(err, resources.ErrNotFound) {
						return clientplex.Destination{}, err
					}
					continue
				}
				wires := filterAliasServedWires(entry.Name, accessPointServedWires(conn.Surface, backend.NativeModel))
				if len(wires) == 0 && !conn.Surface.IsBusinessAICode() {
					continue
				}
				entryServed = true
				if conn.Surface.IsBusinessAICode() {
					addProto(string(modelapi.ProtocolBusinessAICode))
				}
				for _, w := range wires {
					addProto(w)
				}
			}
			if entryServed && entry.Name != "" && !modelSeen[entry.Name] {
				modelSeen[entry.Name] = true
				modelIDs = append(modelIDs, entry.Name)
			}
		}
		if len(protocols) == 0 {
			return clientplex.Destination{}, fmt.Errorf("access point exposes no enabled inference operation for any client protocol")
		}
		return clientplex.Destination{
			ID:           ref,
			Provider:     "aiplex",
			Endpoint:     strings.TrimSuffix(h.PublicURL, "/") + "/ap/" + ref,
			Protocols:    protocols,
			Availability: "configured",
			ModelIDs:     modelIDs,
		}, nil
	}

	var d clientplex.Destination
	if e := json.Unmarshal(destRec.Spec, &d); e != nil {
		return d, e
	}
	if d.ID != ref {
		return d, fmt.Errorf("destination id mismatch")
	}
	return d, nil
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

func copyNativeStream(w http.ResponseWriter, reader io.Reader) {
	buf := make([]byte, 32<<10)
	for {
		n, e := reader.Read(buf)
		if n > 0 {
			if _, writeErr := w.Write(buf[:n]); writeErr != nil {
				return
			}
			if flush, ok := w.(http.Flusher); ok {
				flush.Flush()
			}
		}
		if e != nil {
			return
		}
	}
}
