package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog/log"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/tenants"
	"github.com/vamsiramakrishnan/aiplex/pkg/userfederation"
)

const maxIdentityPlexBodyBytes = 64 << 10

// IdentityPlexHandler serves public login discovery, tenant-scoped delegated
// OAuth profile administration, and per-principal delegated OAuth brokering.
type IdentityPlexHandler struct {
	Store             resources.Store
	Broker            *identityplex.OAuthBroker
	Tenant            TenantResolver
	TenantGate        *tenants.Gate
	Development       bool
	DefaultTenant     string
	HydraEnabled      bool
	DeviceEndpoint    string
	PublicURL         string
	ListUserProviders func(ctx context.Context, tenant string) ([]userfederation.Provider, error)
	ListOAuthProfiles func(ctx context.Context, tenant string) ([]identityplex.OAuthProfile, error)
}

// OAuthAuthorizationStartResponse is returned by POST /api/v1/identity/oauth-profiles/{id}/authorize.
// It NEVER returns the PKCE code_verifier.
type OAuthAuthorizationStartResponse struct {
	AuthorizationURL string    `json:"authorization_url"`
	State            string    `json:"state"`
	ExpiresAt        time.Time `json:"expires_at"`
	RedirectURI      string    `json:"redirect_uri"`
}

// MountRoot registers root-level public IdentityPlex endpoints.
func (h *IdentityPlexHandler) MountRoot(r chi.Router) {
	r.Get("/.well-known/aiplex-auth", h.DiscoverLogin)
}

// MountAPI registers IdentityPlex endpoints under /api/v1.
func (h *IdentityPlexHandler) MountAPI(r chi.Router) {
	r.Route("/identity/oauth-profiles", func(r chi.Router) {
		r.Get("/", h.ListOAuthProfilesHandler)
		r.Get("/{id}", h.GetOAuthProfile)
		r.Put("/{id}", h.PutOAuthProfile)
		r.Delete("/{id}", h.DeleteOAuthProfile)
		r.Post("/{id}/authorize", h.StartOAuthAuthorization)
		r.Post("/{id}/callback", h.CompleteOAuthAuthorization)
		r.Get("/{id}/status", h.GetOAuthStatus)
		r.Delete("/{id}/session", h.RevokeOAuthSession)
	})
}

func (h *IdentityPlexHandler) requireRole(w http.ResponseWriter, r *http.Request, roles ...models.IAMRole) bool {
	if h == nil {
		Error(w, r, http.StatusServiceUnavailable, "IDENTITYPLEX_UNAVAILABLE", "identity service unavailable")
		return false
	}
	if GetWIFAccess(r.Context()) == nil && GetWIFIdentity(r.Context()) == nil && !h.Development {
		if dev, _ := r.Context().Value(keyDevelopment).(bool); !dev {
			Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
			return false
		}
	}
	if !privilegedOrDevelopment(r, h.Development, roles...) {
		Error(w, r, http.StatusForbidden, "FORBIDDEN", "insufficient role; required one of: "+formatRoles(roles))
		return false
	}
	return true
}

func (h *IdentityPlexHandler) tenant(w http.ResponseWriter, r *http.Request) (string, bool) {
	if h == nil || h.Tenant == nil {
		Error(w, r, http.StatusForbidden, "TENANT_REQUIRED", "verified tenant binding required")
		return "", false
	}
	t, err := h.Tenant(r)
	if err != nil || strings.TrimSpace(t) == "" {
		Error(w, r, http.StatusForbidden, "TENANT_REQUIRED", "verified tenant binding required")
		return "", false
	}
	return t, true
}

func (h *IdentityPlexHandler) admitTenant(w http.ResponseWriter, r *http.Request, tenant string) bool {
	if h == nil || h.TenantGate == nil {
		return true
	}
	if _, err := h.TenantGate.Admit(r.Context(), tenant); err != nil {
		writeExecutionAdmissionError(w, r, tenantExecutionError(err))
		return false
	}
	return true
}

func (h *IdentityPlexHandler) authenticatedPrincipal(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	principal := GetWIFIdentity(r.Context())
	if principal == nil || strings.TrimSpace(principal.PrincipalID) == "" {
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified principal identity required")
		return "", "", false
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return "", "", false
	}
	return tenant, principal.PrincipalID, true
}

func decodeBoundedStrictJSON(r *http.Request, limit int64, allowEmpty bool, out any) error {
	if r.Body == nil {
		if allowEmpty {
			return nil
		}
		return fmt.Errorf("request body is required")
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil || int64(len(raw)) > limit {
		return fmt.Errorf("bounded JSON body required")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		if allowEmpty {
			return nil
		}
		return fmt.Errorf("request body is required")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("invalid JSON request body")
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("single JSON object required")
	}
	return nil
}

func (h *IdentityPlexHandler) normalizeProfile(id string, profile identityplex.OAuthProfile) (identityplex.OAuthProfile, error) {
	if h != nil && h.Development {
		return identityplex.NormalizeOAuthProfileWithOptions(id, profile, true)
	}
	return identityplex.NormalizeOAuthProfile(id, profile)
}

func (h *IdentityPlexHandler) loadNormalizedProfile(ctx context.Context, tenant, id string) (identityplex.OAuthProfile, error) {
	if h == nil || h.Store == nil {
		return identityplex.OAuthProfile{}, fmt.Errorf("resource store unavailable")
	}
	rec, err := h.Store.Get(ctx, tenant, identityplex.KindOAuthProfile, id)
	if err != nil {
		return identityplex.OAuthProfile{}, err
	}
	if rec.TenantID != tenant || rec.Kind != identityplex.KindOAuthProfile || rec.ID != id {
		return identityplex.OAuthProfile{}, resources.ErrNotFound
	}
	var prof identityplex.OAuthProfile
	if err := json.Unmarshal(rec.Spec, &prof); err != nil {
		return identityplex.OAuthProfile{}, fmt.Errorf("stored OAuth profile is invalid")
	}
	norm, err := h.normalizeProfile(id, prof)
	if err != nil {
		return identityplex.OAuthProfile{}, fmt.Errorf("stored OAuth profile is invalid")
	}
	return norm, nil
}

func (h *IdentityPlexHandler) resolveDiscoveryTenant(r *http.Request) (string, string, string) {
	q := r.URL.Query()
	if vals, has := q["tenant"]; has {
		if len(vals) != 1 || !tenants.ValidID(vals[0]) {
			return "", "INVALID_TENANT", "invalid tenant identifier"
		}
		return vals[0], "", ""
	}
	if h.DefaultTenant != "" {
		return h.DefaultTenant, "", ""
	}
	if h.Development {
		return "development", "", ""
	}
	return "", "TENANT_REQUIRED", "tenant query parameter is required"
}

// DiscoverLogin serves public, secret-free login discovery metadata.
// GET /.well-known/aiplex-auth
func (h *IdentityPlexHandler) DiscoverLogin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if h == nil {
		Error(w, r, http.StatusServiceUnavailable, "DISCOVERY_UNAVAILABLE", "login discovery is unavailable")
		return
	}
	tenant, errCode, errMsg := h.resolveDiscoveryTenant(r)
	if errCode != "" {
		Error(w, r, http.StatusBadRequest, errCode, errMsg)
		return
	}

	methods := []identityplex.LoginProviderMethod{}
	seen := map[string]bool{}

	if h.ListUserProviders != nil {
		providers, err := h.ListUserProviders(r.Context(), tenant)
		if err != nil {
			Error(w, r, http.StatusServiceUnavailable, "DISCOVERY_UNAVAILABLE", "login discovery is unavailable")
			return
		}
		sort.Slice(providers, func(i, j int) bool { return providers[i].ID < providers[j].ID })
		for _, p := range providers {
			if p.Disabled || p.Login == nil || !p.Login.Enabled || p.ID == "" || seen[p.ID] {
				continue
			}
			authEndpoint := p.Login.AuthorizationEndpoint
			tokenEndpoint := p.Login.TokenEndpoint
			clientID := p.Login.ClientID
			if p.Preset == userfederation.PresetGoogleWorkspace {
				if authEndpoint == "" {
					authEndpoint = userfederation.GoogleWorkspaceAuthorizationEndpoint
				}
				if tokenEndpoint == "" {
					tokenEndpoint = userfederation.GoogleWorkspaceTokenEndpoint
				}
				if clientID == "" {
					clientID = p.Audience
				}
			}
			if p.Issuer == "" || authEndpoint == "" || tokenEndpoint == "" || clientID == "" {
				continue
			}
			shape := identityplex.ShapeForPreset(p.Preset)
			if shape == "" {
				shape = identityplex.ShapeOIDCJWT
			}
			tokenUse := p.Login.TokenUse
			if tokenUse == "" {
				tokenUse = "id_token"
			}
			hd := p.RequiredClaims["hd"]
			if hd == "" {
				hd = p.Inputs["hosted_domain"]
			}
			seen[p.ID] = true
			methods = append(methods, identityplex.LoginProviderMethod{
				ProviderID:                  p.ID,
				DisplayName:                 p.DisplayName,
				Preset:                      p.Preset,
				Shape:                       shape,
				Issuer:                      p.Issuer,
				AuthorizationEndpoint:       authEndpoint,
				TokenEndpoint:               tokenEndpoint,
				DeviceAuthorizationEndpoint: p.Login.DeviceAuthorizationEndpoint,
				ClientID:                    clientID,
				Scopes:                      append([]string(nil), p.Login.Scopes...),
				TokenUse:                    tokenUse,
				PKCERequired:                true,
				HostedDomain:                hd,
			})
		}
	}

	var profiles []identityplex.OAuthProfile
	if h.ListOAuthProfiles != nil {
		listed, err := h.ListOAuthProfiles(r.Context(), tenant)
		if err != nil {
			Error(w, r, http.StatusServiceUnavailable, "DISCOVERY_UNAVAILABLE", "login discovery is unavailable")
			return
		}
		profiles = listed
	} else if h.Store != nil {
		recs, err := h.Store.List(r.Context(), tenant, identityplex.KindOAuthProfile)
		if err != nil {
			Error(w, r, http.StatusServiceUnavailable, "DISCOVERY_UNAVAILABLE", "login discovery is unavailable")
			return
		}
		for _, rec := range recs {
			var prof identityplex.OAuthProfile
			if json.Unmarshal(rec.Spec, &prof) != nil {
				continue
			}
			if prof.ID == "" {
				prof.ID = rec.ID
			}
			profiles = append(profiles, prof)
		}
	}
	sort.Slice(profiles, func(i, j int) bool { return profiles[i].ID < profiles[j].ID })
	for _, prof := range profiles {
		if prof.ID == "" || seen[prof.ID] {
			continue
		}
		norm, err := h.normalizeProfile(prof.ID, prof)
		if err != nil {
			continue
		}
		preset := norm.Preset
		if preset == "" {
			preset = identityplex.OAuthPresetOIDC
		}
		seen[norm.ID] = true
		methods = append(methods, identityplex.LoginProviderMethod{
			ProviderID:            norm.ID,
			DisplayName:           norm.DisplayName,
			Preset:                preset,
			Shape:                 identityplex.ShapeDelegatedOAuth,
			Issuer:                norm.Issuer,
			AuthorizationEndpoint: norm.AuthorizationEndpoint,
			TokenEndpoint:         norm.TokenEndpoint,
			ClientID:              norm.ClientID,
			Scopes:                append([]string(nil), norm.Scopes...),
			TokenUse:              "delegated_oauth",
			PKCERequired:          true,
			HostedDomain:          norm.HostedDomain,
		})
	}

	JSON(w, http.StatusOK, identityplex.LoginDiscovery{
		Tenant:         tenant,
		HydraEnabled:   h.HydraEnabled,
		DeviceEndpoint: h.DeviceEndpoint,
		Providers:      methods,
	})
}

// ListOAuthProfilesHandler lists OAuthProfile records for the verified tenant, as
// they are stored. A profile that this server refuses to use, such as one with a
// loopback endpoint outside development mode, can then be exported, corrected or
// deleted.
// GET /api/v1/identity/oauth-profiles (operator)
func (h *IdentityPlexHandler) ListOAuthProfilesHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.requireRole(w, r, models.RoleAdmin, models.RoleDeployer) {
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	if h.Store == nil {
		Error(w, r, http.StatusServiceUnavailable, "STORE_UNAVAILABLE", "resource store unavailable")
		return
	}
	records, err := h.Store.List(r.Context(), tenant, identityplex.KindOAuthProfile)
	if err != nil {
		resourceError(w, r, err)
		return
	}
	JSON(w, http.StatusOK, records)
}

// GetOAuthProfile returns a single OAuthProfile record as it is stored, and its
// ETag.
// GET /api/v1/identity/oauth-profiles/{id} (operator)
func (h *IdentityPlexHandler) GetOAuthProfile(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.requireRole(w, r, models.RoleAdmin, models.RoleDeployer) {
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	id := idParam(r)
	if id == "" {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", "oauth profile id is required")
		return
	}
	if h.Store == nil {
		Error(w, r, http.StatusServiceUnavailable, "STORE_UNAVAILABLE", "resource store unavailable")
		return
	}
	rec, err := h.Store.Get(r.Context(), tenant, identityplex.KindOAuthProfile, id)
	if err != nil {
		resourceError(w, r, err)
		return
	}
	w.Header().Set("ETag", `"`+strconv.FormatUint(rec.Revision, 10)+`"`)
	JSON(w, http.StatusOK, rec)
}

// PutOAuthProfile creates or replaces an OAuthProfile with CAS revision checking.
// PUT /api/v1/identity/oauth-profiles/{id} (admin)
func (h *IdentityPlexHandler) PutOAuthProfile(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.requireRole(w, r, models.RoleAdmin) {
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	if h.Store == nil {
		Error(w, r, http.StatusServiceUnavailable, "STORE_UNAVAILABLE", "resource store unavailable")
		return
	}
	id := idParam(r)
	if id == "" {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", "oauth profile id is required")
		return
	}
	expected, err := revision(r)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REVISION", "If-Match must be a single numeric revision")
		return
	}
	var profile identityplex.OAuthProfile
	if err := decodeBoundedStrictJSON(r, maxIdentityPlexBodyBytes, false, &profile); err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_OAUTH_PROFILE", err.Error())
		return
	}
	if profile.ID != "" && profile.ID != id {
		Error(w, r, http.StatusBadRequest, "INVALID_OAUTH_PROFILE", "body id must match URL id")
		return
	}
	profile.ID = id
	normalized, err := h.normalizeProfile(id, profile)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_OAUTH_PROFILE", err.Error())
		return
	}
	raw, err := json.Marshal(normalized)
	if err != nil {
		Error(w, r, http.StatusInternalServerError, "INTERNAL", "could not encode OAuth profile")
		return
	}
	saved, err := h.Store.Put(r.Context(), resources.Record{
		TenantID: tenant,
		Kind:     identityplex.KindOAuthProfile,
		ID:       id,
		Spec:     raw,
	}, expected)
	if err != nil {
		resourceError(w, r, err)
		return
	}
	w.Header().Set("ETag", `"`+strconv.FormatUint(saved.Revision, 10)+`"`)
	status := http.StatusOK
	if expected == 0 {
		status = http.StatusCreated
	}
	JSON(w, status, saved)
}

// DeleteOAuthProfile removes an OAuthProfile at its expected revision.
// DELETE /api/v1/identity/oauth-profiles/{id} (admin)
func (h *IdentityPlexHandler) DeleteOAuthProfile(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.requireRole(w, r, models.RoleAdmin) {
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	if h.Store == nil {
		Error(w, r, http.StatusServiceUnavailable, "STORE_UNAVAILABLE", "resource store unavailable")
		return
	}
	id := idParam(r)
	if id == "" {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", "oauth profile id is required")
		return
	}
	expected, err := revision(r)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REVISION", "If-Match must be a single numeric revision")
		return
	}
	if expected == 0 {
		Error(w, r, http.StatusPreconditionRequired, "REVISION_REQUIRED", "If-Match revision required")
		return
	}
	if err := h.Store.Delete(r.Context(), tenant, identityplex.KindOAuthProfile, id, expected); err != nil {
		resourceError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// StartOAuthAuthorization begins a PKCE S256 delegated OAuth authorization for
// the verified tenant and principal.
// POST /api/v1/identity/oauth-profiles/{id}/authorize (authenticated)
func (h *IdentityPlexHandler) StartOAuthAuthorization(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	tenant, principalID, ok := h.authenticatedPrincipal(w, r)
	if !ok || !h.admitTenant(w, r, tenant) {
		return
	}
	if h.Broker == nil || h.Store == nil {
		Error(w, r, http.StatusServiceUnavailable, "OAUTH_BROKER_UNAVAILABLE", "delegated OAuth broker is unavailable")
		return
	}
	id := idParam(r)
	if id == "" {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", "oauth profile id is required")
		return
	}
	var req struct {
		RedirectURI string `json:"redirect_uri"`
	}
	if err := decodeBoundedStrictJSON(r, maxIdentityPlexBodyBytes, true, &req); err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	profile, err := h.loadNormalizedProfile(r.Context(), tenant, id)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			resourceError(w, r, err)
			return
		}
		if strings.Contains(err.Error(), "stored OAuth profile") {
			Error(w, r, http.StatusConflict, "OAUTH_PROFILE_INVALID", "stored OAuth profile is invalid")
			return
		}
		resourceError(w, r, err)
		return
	}
	redirectURI := req.RedirectURI
	if redirectURI == "" {
		if len(profile.RedirectURIs) == 1 {
			redirectURI = profile.RedirectURIs[0]
		} else {
			Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", "redirect_uri is required when profile defines multiple redirect URIs")
			return
		}
	} else if !slices.Contains(profile.RedirectURIs, redirectURI) {
		Error(w, r, http.StatusBadRequest, "INVALID_REDIRECT_URI", "redirect_uri is not registered on this OAuth profile")
		return
	}
	start, err := h.Broker.StartAuthorization(r.Context(), tenant, principalID, profile, redirectURI)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "OAUTH_AUTHORIZATION_FAILED", err.Error())
		return
	}
	JSON(w, http.StatusOK, OAuthAuthorizationStartResponse{
		AuthorizationURL: start.AuthorizationURL,
		State:            start.State,
		ExpiresAt:        start.ExpiresAt,
		RedirectURI:      redirectURI,
	})
}

// CompleteOAuthAuthorization completes a PKCE S256 authorization callback for
// the verified tenant and principal.
// POST /api/v1/identity/oauth-profiles/{id}/callback (authenticated)
func (h *IdentityPlexHandler) CompleteOAuthAuthorization(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	tenant, principalID, ok := h.authenticatedPrincipal(w, r)
	if !ok || !h.admitTenant(w, r, tenant) {
		return
	}
	if h.Broker == nil || h.Store == nil {
		Error(w, r, http.StatusServiceUnavailable, "OAUTH_BROKER_UNAVAILABLE", "delegated OAuth broker is unavailable")
		return
	}
	id := idParam(r)
	if id == "" {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", "oauth profile id is required")
		return
	}
	var req struct {
		Code  string `json:"code"`
		State string `json:"state"`
	}
	if err := decodeBoundedStrictJSON(r, maxIdentityPlexBodyBytes, false, &req); err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	if req.Code == "" || req.State == "" {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", "code and state are required")
		return
	}
	profile, err := h.loadNormalizedProfile(r.Context(), tenant, id)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			resourceError(w, r, err)
			return
		}
		if strings.Contains(err.Error(), "stored OAuth profile") {
			Error(w, r, http.StatusConflict, "OAUTH_PROFILE_INVALID", "stored OAuth profile is invalid")
			return
		}
		resourceError(w, r, err)
		return
	}
	status, err := h.Broker.CompleteAuthorization(r.Context(), tenant, principalID, profile, req.Code, req.State)
	if err != nil {
		if errors.Is(err, identityplex.ErrInvalidOAuthState) {
			Error(w, r, http.StatusBadRequest, "INVALID_OAUTH_STATE", "invalid or expired OAuth state")
			return
		}
		h.writeCallbackFailure(w, r, profile.ID, err)
		return
	}
	JSON(w, http.StatusOK, status)
}

// writeCallbackFailure answers a sign-in that did not end in a stored session.
// The authorization code is spent, so the user has to start again.
func (h *IdentityPlexHandler) writeCallbackFailure(w http.ResponseWriter, r *http.Request, profileID string, err error) {
	log.Warn().Err(err).Str("event", "oauth_callback_failed").Str("oauth_profile_ref", profileID).Str("request_id", GetRequestID(r.Context())).
		Msg("delegated OAuth sign-in failed")
	details := map[string]any{
		"oauth_profile_ref": profileID,
		"authorize_path":    "/api/v1/identity/oauth-profiles/" + url.PathEscape(profileID) + "/authorize",
	}
	var unavailable *identityplex.SessionUnavailableError
	switch {
	case errors.Is(err, identityplex.ErrSessionStoragePolicyMismatch):
		details["reason"] = identityplex.OAuthReasonStoragePolicy
		ErrorWithDetails(w, r, http.StatusConflict, "OAUTH_SESSION_STORAGE_POLICY_MISMATCH",
			fmt.Sprintf("the session of profile %q cannot be stored in the configured location or key; an administrator has to compare the setting with the storage that the log names", profileID), details)
	case errors.As(err, &unavailable):
		details["reason"] = unavailable.Reason
		ErrorWithDetails(w, r, http.StatusBadGateway, "OAUTH_CALLBACK_FAILED", "the delegated OAuth session could not be stored ("+unavailable.Reason+"); sign in again", details)
	default:
		Error(w, r, http.StatusBadGateway, "OAUTH_CALLBACK_FAILED", "delegated OAuth authorization could not be completed")
	}
}

// GetOAuthStatus returns the caller's delegated OAuth session status without tokens.
// GET /api/v1/identity/oauth-profiles/{id}/status (authenticated)
func (h *IdentityPlexHandler) GetOAuthStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	tenant, principalID, ok := h.authenticatedPrincipal(w, r)
	if !ok {
		return
	}
	if h.Broker == nil || h.Store == nil {
		Error(w, r, http.StatusServiceUnavailable, "OAUTH_BROKER_UNAVAILABLE", "delegated OAuth broker is unavailable")
		return
	}
	id := idParam(r)
	if id == "" {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", "oauth profile id is required")
		return
	}
	profile, err := h.loadNormalizedProfile(r.Context(), tenant, id)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			resourceError(w, r, err)
			return
		}
		if strings.Contains(err.Error(), "stored OAuth profile") {
			Error(w, r, http.StatusConflict, "OAUTH_PROFILE_INVALID", "stored OAuth profile is invalid")
			return
		}
		resourceError(w, r, err)
		return
	}
	status, err := h.Broker.Status(r.Context(), tenant, principalID, profile)
	if err != nil {
		if writeDelegatedOAuthError(w, r, err) == "" {
			Error(w, r, http.StatusInternalServerError, "OAUTH_STATUS_ERROR", "could not inspect delegated OAuth session status")
		}
		return
	}
	JSON(w, http.StatusOK, status)
}

// RevokeOAuthSession signs the caller out and revokes the grant at the provider.
// DELETE /api/v1/identity/oauth-profiles/{id}/session (authenticated)
func (h *IdentityPlexHandler) RevokeOAuthSession(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	tenant, principalID, ok := h.authenticatedPrincipal(w, r)
	if !ok {
		return
	}
	if h.Broker == nil || h.Store == nil {
		Error(w, r, http.StatusServiceUnavailable, "OAUTH_BROKER_UNAVAILABLE", "delegated OAuth broker is unavailable")
		return
	}
	id := idParam(r)
	if id == "" {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", "oauth profile id is required")
		return
	}
	profile, err := h.loadNormalizedProfile(r.Context(), tenant, id)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			resourceError(w, r, err)
			return
		}
		if strings.Contains(err.Error(), "stored OAuth profile") {
			Error(w, r, http.StatusConflict, "OAUTH_PROFILE_INVALID", "stored OAuth profile is invalid")
			return
		}
		resourceError(w, r, err)
		return
	}
	if err := h.Broker.Revoke(r.Context(), tenant, principalID, profile); err != nil {
		log.Warn().Err(err).Str("event", "oauth_revoke_failed").Str("oauth_profile_ref", id).Str("request_id", GetRequestID(r.Context())).
			Msg("delegated OAuth sign-out is incomplete")
		message := "the sign-out could not be recorded, so the session may still be in use; repeat the request"
		switch {
		case errors.Is(err, identityplex.ErrGrantNotRevoked):
			message = "signed out in AIPlex, but the provider has not revoked the grant yet; repeat the request"
		case errors.Is(err, identityplex.ErrGrantNotRemoved):
			message = "signed out in AIPlex, but the stored grant has not been removed yet; repeat the request"
		}
		Error(w, r, http.StatusBadGateway, "OAUTH_REVOKE_FAILED", message)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
