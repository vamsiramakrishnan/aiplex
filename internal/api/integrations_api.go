package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/envoylite"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/identitydiscover"
	"github.com/vamsiramakrishnan/aiplex/pkg/mdm"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/tenants"
)

// EnvoyAuthorizationPath is the identity-only HTTP ext_authz endpoint. Envoy
// prepends it to the original request path and preserves the original method.
const EnvoyAuthorizationPath = "/internal/envoy/authorize"

// SubsystemProbe checks one platform subsystem for /api/v1/platform/posture and /readyz?verbose.
type SubsystemProbe struct {
	Name    string `json:"name"`
	Healthy bool   `json:"healthy"`
	Status  string `json:"status,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

// IntegrationsHandler serves MDM fleet bundle export, EnvoyLite rendering,
// OIDC discovery + IaC export, platform posture, and unified Envoy ext_authz.
type IntegrationsHandler struct {
	PublicURL          string
	Development        bool
	WIF                *auth.WIFValidator
	Store              resources.Store
	Tenant             TenantResolver
	TenantGate         *tenants.Gate
	Posture            func(context.Context) models.PlatformPosture
	TenancyMode        func(context.Context) string
	EnabledModules     []string
	IAPAudienceHint    string
	Probes             func(context.Context) []SubsystemProbe
	ProjectAccessPoint func(ctx context.Context, tenant, apID string, group accesspolicy.GroupRef) (accesspolicy.GroupProjection, error)
}

// MountAPI mounts /api/v1/integrations/*, /api/v1/identity/discover, and /api/v1/platform/posture.
func (h *IntegrationsHandler) MountAPI(r chi.Router) {
	r.Route("/integrations", func(r chi.Router) {
		r.Get("/mdm/catalog", h.MDMCatalog)
		r.Post("/mdm/render", h.RenderMDM)
		r.Post("/envoylite/render", h.RenderEnvoyLite)
	})
	r.Post("/identity/discover", h.DiscoverOIDC)
	r.Get("/platform/posture", h.PlatformPosture)
}

// MDMCatalog returns supported MDM vendors, OS targets, and clients.
// GET /api/v1/integrations/mdm/catalog (authenticated/tenant)
func (h *IntegrationsHandler) MDMCatalog(w http.ResponseWriter, _ *http.Request) {
	JSON(w, http.StatusOK, mdm.Catalog())
}

// RenderMDM renders a zero-secret MDM fleet bundle.
// POST /api/v1/integrations/mdm/render (operator/tenant)
func (h *IntegrationsHandler) RenderMDM(w http.ResponseWriter, r *http.Request) {
	var req mdm.Request
	if err := decodeStrictJSON(r, &req); err != nil {
		Error(w, r, http.StatusBadRequest, "BAD_REQUEST", err.Error())
		return
	}
	if strings.TrimSpace(req.BaseURL) == "" {
		if h.PublicURL != "" {
			req.BaseURL = h.PublicURL
		} else {
			scheme := "https"
			if h.Development {
				scheme = "http"
			}
			req.BaseURL = scheme + "://" + r.Host
		}
	}
	var policyWarnings []string
	if group := strings.TrimSpace(req.Group); group != "" {
		if h.Tenant == nil {
			Error(w, r, http.StatusServiceUnavailable, "TENANT_UNAVAILABLE", "tenant resolver unavailable")
			return
		}
		tenant, err := h.Tenant(r)
		if err != nil || tenant == "" {
			Error(w, r, http.StatusForbidden, "TENANT_REQUIRED", "verified tenant binding required")
			return
		}
		if h.ProjectAccessPoint == nil {
			Error(w, r, http.StatusServiceUnavailable, "ACCESS_POLICY_UNAVAILABLE", "access policy projection unavailable")
			return
		}
		apID := strings.TrimSpace(req.AccessPointID)
		if apID == "" {
			Error(w, r, http.StatusBadRequest, "INVALID_MDM_REQUEST", "access_point_id is required when group is set")
			return
		}
		proj, err := h.ProjectAccessPoint(r.Context(), tenant, apID, accesspolicy.GroupRef{
			Source: strings.TrimSpace(req.GroupSource),
			ID:     group,
		})
		if err != nil {
			var statusErr *execution.StatusError
			if errors.As(err, &statusErr) && statusErr != nil {
				Error(w, r, statusErr.Status, statusErr.Code, statusErr.Message)
				return
			}
			Error(w, r, http.StatusServiceUnavailable, "ACCESS_POLICY_UNAVAILABLE", "access policy projection unavailable")
			return
		}
		agy := clientplex.ProjectAntigravityModels(proj)
		if def := strings.TrimSpace(req.DefaultModel); def != "" && !slices.Contains(agy.AllowedModels, def) {
			Error(w, r, http.StatusBadRequest, "INVALID_MDM_REQUEST", fmt.Sprintf("default_model %q is denied by access policy for group %q", def, group))
			return
		}
		if req.ModelTiers != nil && req.ModelTiers.FlashLite != "" {
			if fl := strings.TrimSpace(req.ModelTiers.FlashLite); fl == "" || !slices.Contains(agy.AllowedModels, fl) {
				Error(w, r, http.StatusBadRequest, "INVALID_MDM_REQUEST", fmt.Sprintf("model_tiers.flash_lite %q is denied by access policy for group %q", req.ModelTiers.FlashLite, group))
				return
			}
		}
		if missing := clientplex.MissingPinnedModels(agy.AllowedModels, req.PinnedClientModels); len(missing) > 0 {
			Error(w, r, http.StatusBadRequest, "PINNED_MODEL_DENIED", fmt.Sprintf("pinned_client_models %s are denied or missing by access policy for group %q; ensure lightweight/fast-tier client models remain permitted so background operations do not 403", strings.Join(missing, ", "), group))
			return
		}
		if len(req.AllowedModels) == 0 {
			req.AllowedModels = agy.AllowedModels
		}
		if strings.TrimSpace(req.DefaultModel) == "" {
			req.DefaultModel = agy.DefaultModel
		}
		policyWarnings = agy.Warnings
	}
	bundle, err := mdm.Render(req)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_MDM_REQUEST", err.Error())
		return
	}
	bundle.Warnings = append(bundle.Warnings, policyWarnings...)
	JSON(w, http.StatusOK, bundle)
}

// RenderEnvoyLite renders standalone Envoy bootstrap, Docker Compose sidecar, or Envoy Gateway manifests.
// POST /api/v1/integrations/envoylite/render (operator/tenant)
func (h *IntegrationsHandler) RenderEnvoyLite(w http.ResponseWriter, r *http.Request) {
	var req envoylite.Request
	if err := decodeStrictJSON(r, &req); err != nil {
		Error(w, r, http.StatusBadRequest, "BAD_REQUEST", err.Error())
		return
	}
	bundle, err := envoylite.Render(req)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_ENVOYLITE_REQUEST", err.Error())
		return
	}
	JSON(w, http.StatusOK, bundle)
}

// DiscoverOIDC performs SSRF-guarded OIDC discovery and emits reviewable IaC setup snippets.
// POST /api/v1/identity/discover (operator/tenant)
func (h *IntegrationsHandler) DiscoverOIDC(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Issuer           string `json:"issuer"`
		Audience         string `json:"audience,omitempty"`
		ProjectOrAccount string `json:"project_or_account,omitempty"`
		PoolID           string `json:"pool_id,omitempty"`
	}
	if err := decodeStrictJSON(r, &req); err != nil {
		Error(w, r, http.StatusBadRequest, "BAD_REQUEST", err.Error())
		return
	}
	res, err := identitydiscover.Discover(r.Context(), req.Issuer, h.Development)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "DISCOVERY_FAILED", err.Error())
		return
	}
	iac := identitydiscover.RenderWIFSetupIaC(res.SuggestedPreset, req.Audience, req.ProjectOrAccount, req.PoolID)
	JSON(w, http.StatusOK, map[string]any{
		"discovery": res,
		"iac":       iac,
	})
}

// PlatformPosture returns deployment-wide storage, OTel, IAP, and health probe status.
// GET /api/v1/platform/posture (operator/tenant)
func (h *IntegrationsHandler) PlatformPosture(w http.ResponseWriter, r *http.Request) {
	var posture models.PlatformPosture
	if h.Posture != nil {
		posture = h.Posture(r.Context())
	}
	mode := "single"
	if h.TenancyMode != nil {
		mode = h.TenancyMode(r.Context())
	}
	probes := []SubsystemProbe{}
	if h.Probes != nil {
		probes = h.Probes(r.Context())
	}
	JSON(w, http.StatusOK, map[string]any{
		"posture":           posture,
		"tenancy_mode":      mode,
		"enabled_modules":   h.EnabledModules,
		"iap_audience_hint": h.IAPAudienceHint,
		"public_url":        h.PublicURL,
		"license":           "Apache-2.0",
		"probes":            probes,
	})
}

// EnvoyAuthorize serves as a unified fail-closed HTTP ext_authz endpoint for
// EnvoyLite / Envoy Gateway (/internal/envoy/authorize), reusing AIPlex's full
// WIFValidator (RS256, ES256/IAP, ES384, EdDSA, STS introspection, dynamic
// federation) and emitting verified upstream identity headers. The original
// path suffix and body never select another handler or authorize execution:
// the downstream API still enforces route grants and access-point admission.
func (h *IntegrationsHandler) EnvoyAuthorize(w http.ResponseWriter, r *http.Request) {
	if h.WIF == nil {
		Error(w, r, http.StatusServiceUnavailable, "AUTH_UNAVAILABLE", "identity validator unavailable")
		return
	}
	if len(r.Header.Values("Authorization")) > 1 || len(r.Header.Values("X-Goog-Iap-Jwt-Assertion")) > 1 {
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "ambiguous credentials")
		return
	}
	identity, _, err := h.WIF.ExtractIdentityWithContext(r)
	if err != nil {
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "credential rejected")
		return
	}
	access, err := h.WIF.SyncUserScopes(r.Context(), identity)
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "AUTHZ_UNAVAILABLE", "access resolution unavailable")
		return
	}
	ctx := context.WithValue(r.Context(), keyWIFAccess, access)
	ctx = context.WithValue(ctx, keyWIFIdentity, identity)
	binding, err := TenantBindingFromContext(ctx)
	if err != nil && !errors.Is(err, auth.ErrTenantRequired) {
		code := "TENANT_REQUIRED"
		if errors.Is(err, auth.ErrAmbiguousTenant) {
			code = "TENANT_AMBIGUOUS"
		}
		Error(w, r, http.StatusForbidden, code, "verified tenant binding rejected")
		return
	}
	tenant := binding.ID
	if h.TenantGate != nil && tenant != "" {
		if _, err := h.TenantGate.Admit(ctx, tenant); err != nil {
			writeExecutionAdmissionError(w, r, tenantExecutionError(err))
			return
		}
	}
	if h.Store == nil {
		Error(w, r, http.StatusServiceUnavailable, "AUTHZ_UNAVAILABLE", "caller store unavailable")
		return
	}
	caller, err := resolveCallerIdentity(ctx, h.Store, tenant, identity)
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "AUTHZ_UNAVAILABLE", "caller resolution unavailable")
		return
	}
	callerKind := caller.Kind
	w.Header().Set("X-Jwt-Sub", identity.PrincipalID)
	w.Header().Set("X-Aiplex-Caller-Kind", callerKind)
	if tenant != "" {
		w.Header().Set("X-Aiplex-Tenant", tenant)
	}
	JSON(w, http.StatusOK, map[string]any{
		"allowed":      true,
		"principal_id": identity.PrincipalID,
		"caller_kind":  callerKind,
		"tenant_id":    tenant,
	})
}
