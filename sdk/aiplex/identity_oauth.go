package aiplex

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/identitydiscover"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// IdentityPlex and OIDC discovery wire types alias pkg/identityplex and pkg/identitydiscover.
type (
	IdentityShape       = identityplex.IdentityShape
	LoginDiscovery      = identityplex.LoginDiscovery
	LoginProviderMethod = identityplex.LoginProviderMethod
	OAuthProfile        = identityplex.OAuthProfile
	OAuthSessionStatus  = identityplex.OAuthSessionStatus
	OIDCDiscoveryResult = identitydiscover.Result
	OIDCIaCArtifact     = identitydiscover.IaCArtifact
)

// OAuthProfileRecord is a stored delegated OAuth profile with its CAS revision.
type OAuthProfileRecord struct {
	ID       string       `json:"id"`
	TenantID string       `json:"tenant_id,omitempty"`
	Kind     string       `json:"kind,omitempty"`
	Revision uint64       `json:"revision"`
	Spec     OAuthProfile `json:"spec"`
}

// OAuthAuthorizationStart is returned by StartOAuthAuthorization (never carries PKCE verifier).
type OAuthAuthorizationStart struct {
	AuthorizationURL string    `json:"authorization_url"`
	State            string    `json:"state"`
	ExpiresAt        time.Time `json:"expires_at"`
	RedirectURI      string    `json:"redirect_uri"`
}

// OAuthAuthorizationCallbackRequest completes a PKCE S256 OAuth callback.
type OAuthAuthorizationCallbackRequest struct {
	Code  string `json:"code"`
	State string `json:"state"`
}

// OIDCDiscoveryRequest configures POST /api/v1/identity/discover.
type OIDCDiscoveryRequest struct {
	Issuer           string `json:"issuer"`
	Audience         string `json:"audience,omitempty"`
	ProjectOrAccount string `json:"project_or_account,omitempty"`
	PoolID           string `json:"pool_id,omitempty"`
}

// OIDCDiscoveryResponse is returned by POST /api/v1/identity/discover.
type OIDCDiscoveryResponse struct {
	Discovery OIDCDiscoveryResult `json:"discovery"`
	IaC       []OIDCIaCArtifact   `json:"iac"`
}

func oauthProfilePath(id string) (string, error) {
	if err := validateResourceID(id); err != nil {
		return "", err
	}
	return "/api/v1/identity/oauth-profiles/" + url.PathEscape(id), nil
}

func decodeOAuthProfileRecord(rec resources.Record) (OAuthProfileRecord, error) {
	var spec OAuthProfile
	if err := json.Unmarshal(rec.Spec, &spec); err != nil {
		return OAuthProfileRecord{}, fmt.Errorf("aiplex: decode oauth profile %q: %w", rec.ID, err)
	}
	if spec.ID == "" {
		spec.ID = rec.ID
	}
	return OAuthProfileRecord{
		ID:       rec.ID,
		TenantID: rec.TenantID,
		Kind:     rec.Kind,
		Revision: rec.Revision,
		Spec:     spec,
	}, nil
}

// DiscoverLogin fetches public login discovery metadata (GET /.well-known/aiplex-auth).
func (c *Client) DiscoverLogin(ctx context.Context, tenant string) (*LoginDiscovery, error) {
	q := url.Values{}
	if t := strings.TrimSpace(tenant); t != "" {
		q.Set("tenant", t)
	}
	var out LoginDiscovery
	if err := c.do(ctx, http.MethodGet, withQuery("/.well-known/aiplex-auth", q), nil, &out); err != nil {
		return nil, err
	}
	if out.Providers == nil {
		out.Providers = []LoginProviderMethod{}
	}
	return &out, nil
}

// DiscoverOIDC runs SSRF-guarded OIDC discovery and emits reviewable IaC setup snippets.
func (c *Client) DiscoverOIDC(ctx context.Context, req OIDCDiscoveryRequest) (*OIDCDiscoveryResponse, error) {
	if strings.TrimSpace(req.Issuer) == "" {
		return nil, inputErr("issuer is required")
	}
	var out OIDCDiscoveryResponse
	if err := c.do(ctx, http.MethodPost, "/api/v1/identity/discover", req, &out); err != nil {
		return nil, err
	}
	if out.IaC == nil {
		out.IaC = []OIDCIaCArtifact{}
	}
	return &out, nil
}

// ListOAuthProfiles lists delegated OAuth profiles for the caller's tenant.
func (c *Client) ListOAuthProfiles(ctx context.Context) ([]OAuthProfileRecord, error) {
	var raw []resources.Record
	if err := c.do(ctx, http.MethodGet, "/api/v1/identity/oauth-profiles", nil, &raw); err != nil {
		return nil, err
	}
	out := make([]OAuthProfileRecord, 0, len(raw))
	for _, rec := range raw {
		item, err := decodeOAuthProfileRecord(rec)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

// GetOAuthProfile returns one delegated OAuth profile and its current revision.
func (c *Client) GetOAuthProfile(ctx context.Context, id string) (*OAuthProfileRecord, error) {
	path, err := oauthProfilePath(id)
	if err != nil {
		return nil, err
	}
	var rec resources.Record
	if err := c.do(ctx, http.MethodGet, path, nil, &rec); err != nil {
		return nil, err
	}
	out, err := decodeOAuthProfileRecord(rec)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// PutOAuthProfile creates (expectedRevision 0) or replaces an OAuth profile.
func (c *Client) PutOAuthProfile(ctx context.Context, profile OAuthProfile, expectedRevision uint64) (*OAuthProfileRecord, error) {
	path, err := oauthProfilePath(profile.ID)
	if err != nil {
		return nil, err
	}
	var rec resources.Record
	headers := map[string]string{"If-Match": strconv.FormatUint(expectedRevision, 10)}
	if err := c.doWithHeaders(ctx, http.MethodPut, path, profile, &rec, headers); err != nil {
		return nil, err
	}
	out, err := decodeOAuthProfileRecord(rec)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteOAuthProfile deletes a delegated OAuth profile at expectedRevision (> 0).
func (c *Client) DeleteOAuthProfile(ctx context.Context, id string, expectedRevision uint64) error {
	path, err := oauthProfilePath(id)
	if err != nil {
		return err
	}
	if expectedRevision == 0 {
		return inputErr("positive expected revision required")
	}
	return c.doWithHeaders(ctx, http.MethodDelete, path, nil, nil, map[string]string{
		"If-Match": strconv.FormatUint(expectedRevision, 10),
	})
}

// StartOAuthAuthorization initiates PKCE S256 authorization for the verified caller.
func (c *Client) StartOAuthAuthorization(ctx context.Context, profileID, redirectURI string) (*OAuthAuthorizationStart, error) {
	path, err := oauthProfilePath(profileID)
	if err != nil {
		return nil, err
	}
	var body any = struct{}{}
	if strings.TrimSpace(redirectURI) != "" {
		body = map[string]string{"redirect_uri": redirectURI}
	}
	var out OAuthAuthorizationStart
	if err := c.do(ctx, http.MethodPost, path+"/authorize", body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CompleteOAuthAuthorization exchanges the callback code and state for a delegated session.
func (c *Client) CompleteOAuthAuthorization(ctx context.Context, profileID, code, state string) (*OAuthSessionStatus, error) {
	path, err := oauthProfilePath(profileID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(code) == "" || strings.TrimSpace(state) == "" {
		return nil, inputErr("code and state are required")
	}
	var out OAuthSessionStatus
	if err := c.do(ctx, http.MethodPost, path+"/callback", OAuthAuthorizationCallbackRequest{
		Code:  code,
		State: state,
	}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetOAuthStatus checks the caller's delegated OAuth session status for profileID.
func (c *Client) GetOAuthStatus(ctx context.Context, profileID string) (*OAuthSessionStatus, error) {
	path, err := oauthProfilePath(profileID)
	if err != nil {
		return nil, err
	}
	var out OAuthSessionStatus
	if err := c.do(ctx, http.MethodGet, path+"/status", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RevokeOAuthSession revokes the caller's delegated OAuth session for profileID.
func (c *Client) RevokeOAuthSession(ctx context.Context, profileID string) error {
	path, err := oauthProfilePath(profileID)
	if err != nil {
		return err
	}
	return c.do(ctx, http.MethodDelete, path+"/session", nil, nil)
}
