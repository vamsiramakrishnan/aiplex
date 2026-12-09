package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentfederation"
	"github.com/vamsiramakrishnan/aiplex/pkg/membership"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/userfederation"
)

// UserIdentityProviderHandler serves workforce user identity presets, providers,
// setup plans and token dry-runs.
type UserIdentityProviderHandler struct {
	Providers *userfederation.Store
	Engine    *userfederation.Engine
	Tenant    TenantResolver
	// PublicURL is used in rendered plans.
	PublicURL string
	// LiveEnabled reports whether providers authenticate live requests.
	LiveEnabled bool
	// LiveForTenant optionally narrows LiveEnabled to tenants allowed to authenticate live requests.
	LiveForTenant func(context.Context, string) bool
	// ValidateJWKS optionally checks a JWKS URL against outbound policy at write time.
	ValidateJWKS func(string) error
	// Bindings are the tenant's agent identity bindings, consulted for overlap
	// at write time and in dry-runs (nil = not checked).
	Bindings *agentfederation.Store
	// StaticSources are statically configured identity sources, consulted for
	// issuer/audience overlap (H17) because static sources take precedence over
	// federated providers on live traffic.
	StaticSources []auth.IdentitySource
	// Directories resolve and cache directory group views (nil = directory
	// lookups unavailable; providers with a directory then report groups as unavailable).
	Directories *auth.UserDirectories
	// SecretName renders a tenant secret reference as a deployment secret name in plans.
	SecretName func(tenant, ref string) string
	// Now is the clock used for invalidation watermarks (default time.Now).
	Now func() time.Time
}

func (h *UserIdentityProviderHandler) liveForTenant(ctx context.Context, tenant string) bool {
	if h.LiveForTenant != nil {
		return tenant != "" && h.LiveForTenant(ctx, tenant)
	}
	return h.LiveEnabled
}

func (h *UserIdentityProviderHandler) liveForRequest(r *http.Request) bool {
	if h.LiveForTenant == nil {
		return h.LiveEnabled
	}
	if h.Tenant == nil {
		return false
	}
	tenant, err := h.Tenant(r)
	if err != nil || tenant == "" {
		return false
	}
	return h.LiveForTenant(r.Context(), tenant)
}

// Mount registers the routes under /api/v1. Writes require the admin role;
// reads, plans and dry-runs require admin or deployer.
func (h *UserIdentityProviderHandler) Mount(r chi.Router) {
	readers := RequireRole(models.RoleAdmin, models.RoleDeployer)
	r.Get("/identity/user-provider-presets", h.Presets)
	r.With(readers, RateLimit(VerifyDryRunsPerMinute)).Post("/identity/user-providers/verify", h.Verify)
	r.With(readers).Get("/identity/user-providers", h.List)
	r.With(readers).Get("/identity/user-providers/{id}", h.Get)
	r.With(RequireRole(models.RoleAdmin)).Put("/identity/user-providers/{id}", h.Put)
	r.With(RequireRole(models.RoleAdmin)).Delete("/identity/user-providers/{id}", h.Delete)
	r.With(readers).Post("/identity/user-providers/{id}/plan", h.Plan)
	r.With(RequireRole(models.RoleAdmin)).Post("/identity/user-providers/{id}/membership/invalidate", h.InvalidateMembership)
}

type userPresetCatalog struct {
	Presets     []userfederation.Preset `json:"presets"`
	LiveEnabled bool                    `json:"live_authentication"`
}

// Presets GET /api/v1/identity/user-provider-presets
func (h *UserIdentityProviderHandler) Presets(w http.ResponseWriter, r *http.Request) {
	JSON(w, http.StatusOK, userPresetCatalog{Presets: userfederation.Catalog(), LiveEnabled: h.liveForRequest(r)})
}

// ShadowedSourceView describes a statically configured identity source that
// takes dispatch precedence over a federated user provider for overlapping tokens.
type ShadowedSourceView struct {
	Issuer   string `json:"issuer"`
	Audience string `json:"audience,omitempty"`
	PoolID   string `json:"pool_id"`
}

// UserProviderView is the API representation of a provider with the identity
// pool its users authenticate in.
type UserProviderView struct {
	userfederation.Provider
	// PrincipalPool is the pool ID to scope role bindings to; principal IDs are
	// CanonicalPrincipalID(issuer, principal_pool, subject).
	PrincipalPool string `json:"principal_pool"`
	// ShadowedBy is populated when a static identity source matches the
	// provider's issuer and audience and therefore intercepts live tokens first.
	ShadowedBy *ShadowedSourceView `json:"shadowed_by,omitempty"`
	// Warnings are returned on writes that succeeded with an acknowledged risk.
	Warnings []string `json:"warnings,omitempty"`
}

// overlapConflict writes the 409 for an unacknowledged overlap, naming the
// conflicting resource in the message and in details.conflict.
func overlapConflict(w http.ResponseWriter, r *http.Request, code string, o *auth.OverlapError) {
	JSON(w, http.StatusConflict, models.APIError{Code: code, Message: o.Error(), RequestID: GetRequestID(r.Context()), Details: map[string]any{"conflict": map[string]string{"kind": o.Kind, "id": o.ID, "issuer": o.Issuer, "audience": o.Audience}, "acknowledge_with": "acknowledge_overlap"}})
}

// overlapCheck is the failing dry-run check for a token claimed by both kinds.
func overlapCheck(agent *agentfederation.Binding, user *userfederation.Provider, other string) agentfederation.Check {
	reason := fmt.Sprintf("token is also claimed by agent identity binding %q (agent %s); live authentication rejects tokens claimed by both an agent identity binding and a user identity provider", agent.ClientID+"/"+agent.ID, agent.ClientID)
	if other == "user" {
		reason = fmt.Sprintf("token is also claimed by user identity provider %q; live authentication rejects tokens claimed by both an agent identity binding and a user identity provider", user.ID)
	}
	return agentfederation.Check{Name: auth.CheckFederationOverlap, Status: agentfederation.StatusFail, Reason: reason}
}

func (h *UserIdentityProviderHandler) staticOverlap(p userfederation.Provider) *ShadowedSourceView {
	for _, src := range h.StaticSources {
		if src.Issuer == p.Issuer && (src.Audience == "" || p.Audience == "" || src.Audience == p.Audience) {
			return &ShadowedSourceView{Issuer: src.Issuer, Audience: src.Audience, PoolID: src.PoolID}
		}
	}
	return nil
}

func validUserProviderPoolID(tenant, poolID string) error {
	if poolID == "" {
		return nil
	}
	if strings.HasPrefix(poolID, "agent-federation/") {
		return fmt.Errorf("pool_id must not use reserved agent-federation/ prefix")
	}
	if strings.HasPrefix(poolID, "user-federation/") && poolID != auth.UserFederationPoolID(tenant) {
		return fmt.Errorf("pool_id must not spoof another tenant's user-federation/ prefix")
	}
	return nil
}

func (h *UserIdentityProviderHandler) view(tenant string, p userfederation.Provider) UserProviderView {
	return UserProviderView{
		Provider:      p,
		PrincipalPool: auth.EffectiveUserFederationPoolID(tenant, p),
		ShadowedBy:    h.staticOverlap(p),
	}
}

func (h *UserIdentityProviderHandler) tenant(w http.ResponseWriter, r *http.Request) (string, bool) {
	if h.Tenant == nil {
		Error(w, r, 403, "TENANT_REQUIRED", "verified tenant binding required")
		return "", false
	}
	t, err := h.Tenant(r)
	if err != nil || t == "" {
		Error(w, r, 403, "TENANT_REQUIRED", "verified tenant binding required")
		return "", false
	}
	return t, true
}

func (h *UserIdentityProviderHandler) providerError(w http.ResponseWriter, r *http.Request, err error) {
	var dup *userfederation.DuplicateSourceError
	switch {
	case errors.As(err, &dup):
		Error(w, r, http.StatusConflict, "SOURCE_ALREADY_CONFIGURED", dup.Error())
	case errors.Is(err, resources.ErrNotFound):
		Error(w, r, http.StatusNotFound, "NOT_FOUND", "user identity provider not found")
	case errors.Is(err, resources.ErrConflict):
		Error(w, r, http.StatusConflict, "REVISION_CONFLICT", "user identity provider revision changed; send the current revision in If-Match")
	default:
		Error(w, r, http.StatusInternalServerError, "RESOURCE_ERROR", "user identity provider store unavailable")
	}
}

// List GET /api/v1/identity/user-providers
func (h *UserIdentityProviderHandler) List(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	providers, err := h.Providers.List(r.Context(), tenant)
	if err != nil {
		h.providerError(w, r, err)
		return
	}
	out := make([]UserProviderView, 0, len(providers))
	for _, p := range providers {
		out = append(out, h.view(tenant, p))
	}
	JSON(w, http.StatusOK, out)
}

// Get GET /api/v1/identity/user-providers/{id}
func (h *UserIdentityProviderHandler) Get(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	p, err := h.Providers.Get(r.Context(), tenant, federationParam(r, "id"))
	if err != nil {
		h.providerError(w, r, err)
		return
	}
	setRevision(w, p.Revision)
	JSON(w, http.StatusOK, h.view(tenant, p))
}

// Put PUT /api/v1/identity/user-providers/{id}
// Without If-Match it creates; with If-Match it replaces that revision.
func (h *UserIdentityProviderHandler) Put(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	expected, err := revision(r)
	if err != nil {
		Error(w, r, 400, "INVALID_REVISION", "If-Match must be a revision")
		return
	}
	var req userfederation.ProviderRequest
	if err := strictJSON(r, 64<<10, &req); err != nil {
		Error(w, r, 400, "INVALID_PROVIDER", err.Error())
		return
	}
	provider, err := userfederation.NewProvider(federationParam(r, "id"), req)
	if err != nil {
		Error(w, r, 400, "INVALID_PROVIDER", err.Error())
		return
	}
	if err := validUserProviderPoolID(tenant, provider.PoolID); err != nil {
		Error(w, r, 400, "INVALID_PROVIDER", err.Error())
		return
	}
	if h.ValidateJWKS != nil {
		if err := h.ValidateJWKS(provider.JWKSURL); err != nil {
			Error(w, r, 400, "INVALID_PROVIDER", "JWKS URL rejected by outbound endpoint policy: "+err.Error())
			return
		}
	}
	shadowed := h.staticOverlap(provider)
	if shadowed != nil && !req.AcknowledgeOverlap {
		JSON(w, http.StatusConflict, models.APIError{
			Code:      "OVERLAPS_STATIC_SOURCE",
			Message:   fmt.Sprintf("user identity provider issuer %q overlaps statically configured identity source (pool %q); static sources take precedence on live tokens", shadowed.Issuer, shadowed.PoolID),
			RequestID: GetRequestID(r.Context()),
			Details: map[string]any{
				"shadowed_by":      shadowed,
				"acknowledge_with": "acknowledge_overlap",
			},
		})
		return
	}
	overlap, err := auth.ProviderOverlap(r.Context(), h.Bindings, tenant, provider)
	if err != nil {
		Error(w, r, http.StatusInternalServerError, "RESOURCE_ERROR", "agent identity binding store unavailable")
		return
	}
	if overlap != nil && !req.AcknowledgeOverlap {
		overlapConflict(w, r, auth.CodeOverlapsAgentBinding, overlap)
		return
	}
	saved, err := h.Providers.Put(r.Context(), tenant, provider, expected)
	if err != nil {
		h.providerError(w, r, err)
		return
	}
	setRevision(w, saved.Revision)
	status := http.StatusOK
	if expected == 0 {
		status = http.StatusCreated
	}
	view := h.view(tenant, saved)
	if overlap != nil {
		view.Warnings = append(view.Warnings, "acknowledged overlap: "+overlap.Error())
	}
	if shadowed != nil {
		view.Warnings = append(view.Warnings, fmt.Sprintf("acknowledged static source overlap: live tokens matching issuer %q are intercepted by static source pool %q", shadowed.Issuer, shadowed.PoolID))
	}
	JSON(w, status, view)
}

// InvalidateRequest names the user whose cached directory membership is dropped.
type InvalidateRequest struct {
	// Subject is the provider's verified subject claim value (oid for Entra, sub otherwise).
	Subject string `json:"subject"`
}

// InvalidateResponse reports the invalidated principal and watermark.
type InvalidateResponse struct {
	PrincipalID string    `json:"principal_id"`
	NotBefore   time.Time `json:"not_before"`
	// Scope reminds callers that the cache is per server process.
	Scope string `json:"scope"`
}

// InvalidateMembership POST /api/v1/identity/user-providers/{id}/membership/invalidate
//
// Forces the next request (or dry-run) of the subject to resolve its groups
// from the directory again, observed no earlier than now. Results of lookups
// already in flight cannot repopulate the cache. The cache is process-local:
// call every replica (or wait at most the cache TTL).
func (h *UserIdentityProviderHandler) InvalidateMembership(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	var req InvalidateRequest
	if err := strictJSON(r, 4<<10, &req); err != nil || !membership.Text(req.Subject) {
		Error(w, r, 400, "INVALID_REQUEST", "body must be {\"subject\": \"<verified subject claim value>\"}")
		return
	}
	p, err := h.Providers.Get(r.Context(), tenant, federationParam(r, "id"))
	if err != nil {
		h.providerError(w, r, err)
		return
	}
	if p.Directory == nil {
		Error(w, r, http.StatusConflict, "DIRECTORY_NOT_CONFIGURED", "user identity provider has no directory block; there is no cached directory membership to invalidate")
		return
	}
	if h.Directories == nil {
		Error(w, r, http.StatusServiceUnavailable, "DIRECTORY_UNAVAILABLE", "directory lookups are not configured on this server")
		return
	}
	now := time.Now()
	if h.Now != nil {
		now = h.Now()
	}
	principal, err := h.Directories.Invalidate(tenant, p, req.Subject, now)
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "INVALIDATION_FAILED", "membership cache invalidation failed; the cached view expires within the cache TTL")
		return
	}
	JSON(w, http.StatusOK, InvalidateResponse{PrincipalID: principal, NotBefore: now.UTC(), Scope: "this server process"})
}

// Delete DELETE /api/v1/identity/user-providers/{id} (If-Match required)
func (h *UserIdentityProviderHandler) Delete(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	expected, err := revision(r)
	if err != nil || expected == 0 {
		Error(w, r, 428, "REVISION_REQUIRED", "If-Match revision required")
		return
	}
	if err := h.Providers.Delete(r.Context(), tenant, federationParam(r, "id"), expected); err != nil {
		h.providerError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Plan POST /api/v1/identity/user-providers/{id}/plan
func (h *UserIdentityProviderHandler) Plan(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	p, err := h.Providers.Get(r.Context(), tenant, federationParam(r, "id"))
	if err != nil {
		h.providerError(w, r, err)
		return
	}
	pc := userfederation.PlanContext{APIBaseURL: h.PublicURL, PrincipalPool: auth.EffectiveUserFederationPoolID(tenant, p), FederationEnabled: h.liveForTenant(r.Context(), tenant)}
	if h.SecretName != nil {
		pc.SecretName = func(ref string) string { return h.SecretName(tenant, ref) }
	}
	if h.Directories != nil {
		ttl := h.Directories.CacheTTL
		if ttl == 0 {
			ttl = time.Minute
		}
		pc.DirectoryCacheTTL = ttl.String()
	}
	plan, err := userfederation.RenderPlan(p, pc)
	if err != nil {
		Error(w, r, 400, "INVALID_PLAN", err.Error())
		return
	}
	JSON(w, http.StatusOK, plan)
}

// UserVerifyRequest is the dry-run body. The token is used only in memory.
type UserVerifyRequest struct {
	Token      string `json:"token"`
	ProviderID string `json:"provider_id,omitempty"`
}

// UserVerifyResponse never contains the token.
type UserVerifyResponse struct {
	*userfederation.Result
	PrincipalID        string              `json:"principal_id,omitempty"`
	PrincipalPool      string              `json:"principal_pool,omitempty"`
	IsWorkforce        bool                `json:"is_workforce"`
	LiveAuthentication bool                `json:"live_authentication"`
	ShadowedBy         *ShadowedSourceView `json:"shadowed_by,omitempty"`
}

// Verify POST /api/v1/identity/user-providers/verify
func (h *UserIdentityProviderHandler) Verify(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	var req UserVerifyRequest
	if err := strictJSON(r, 80<<10, &req); err != nil {
		// Never echo the body: it may contain the token.
		Error(w, r, 400, "INVALID_REQUEST", "body must be {\"token\": \"...\", \"provider_id\"?: \"...\"}")
		return
	}
	input := userfederation.Input{Token: req.Token, Finder: h.Providers.Tenant(tenant), Tenant: tenant}
	if req.ProviderID != "" {
		p, err := h.Providers.Get(r.Context(), tenant, req.ProviderID)
		if err != nil {
			h.providerError(w, r, err)
			return
		}
		input.Pinned = &p
	}
	result := h.Engine.Evaluate(r.Context(), input)
	if agent, user, err := auth.TokenClaimants(r.Context(), tenant, req.Token, h.Bindings, h.Providers); err == nil && agent != nil && user != nil {
		result.Checks = append(result.Checks, overlapCheck(agent, user, "agent"))
		result.Valid, result.GroupsAvailable, result.Groups, result.ClientID = false, false, nil, ""
	}
	req.Token = ""
	response := UserVerifyResponse{Result: result, LiveAuthentication: h.liveForTenant(r.Context(), tenant)}
	if provider := result.MatchedProvider(); provider != nil {
		pool := auth.EffectiveUserFederationPoolID(tenant, *provider)
		response.PrincipalID = auth.CanonicalPrincipalID(provider.Issuer, pool, result.VerifiedSubject())
		response.PrincipalPool = pool
		response.IsWorkforce = true
		if shadowed := h.staticOverlap(*provider); shadowed != nil {
			response.ShadowedBy = shadowed
			result.Checks = append(result.Checks, agentfederation.Check{
				Name:   "static_source_overlap",
				Status: agentfederation.StatusFail,
				Reason: fmt.Sprintf("provider issuer %q is shadowed by statically configured identity source (pool %q); live authentication verifies against the static source instead", shadowed.Issuer, shadowed.PoolID),
			})
			result.Valid = false
		}
	}
	JSON(w, http.StatusOK, response)
}
