package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/envoylite"
	"github.com/vamsiramakrishnan/aiplex/pkg/identitydiscover"
	"github.com/vamsiramakrishnan/aiplex/pkg/mdm"
)

// EnvoyAuthorizationPath is the identity-only HTTP ext_authz endpoint. Envoy
// prepends it to the original request path and preserves the original method.
const EnvoyAuthorizationPath = "/internal/envoy/authorize"

// SubsystemProbe checks one platform subsystem for /api/v1/platform/posture and /readyz?verbose.
type SubsystemProbe struct {
	Name    string `json:"name"`
	Healthy bool   `json:"healthy"`
	Detail  string `json:"detail,omitempty"`
}

// IntegrationsHandler serves MDM fleet bundle export, EnvoyLite rendering,
// OIDC discovery + IaC export, platform posture, and unified Envoy ext_authz.
type IntegrationsHandler struct {
	PublicURL       string
	Development     bool
	WIF             *auth.WIFValidator
	Tenant          TenantResolver
	Posture         func(context.Context) models.PlatformPosture
	TenancyMode     func(context.Context) string
	EnabledModules  []string
	IAPAudienceHint string
	Probes          func(context.Context) []SubsystemProbe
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
	bundle, err := mdm.Render(req)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_MDM_REQUEST", err.Error())
		return
	}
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
	callerKind := "agent"
	if identity.IsWorkforce {
		callerKind = "user"
	}
	if identity.AuthorizedParty != "" && identity.IsWorkforce {
		callerKind = "client"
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
