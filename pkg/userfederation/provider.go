package userfederation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vamsiramakrishnan/aiplex/pkg/agentfederation"
	"github.com/vamsiramakrishnan/aiplex/pkg/directory"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// Resource kinds. Providers are tenant-scoped records in the generic resource
// store; the source index enforces one provider per issuer+audience per tenant.
const (
	ProviderKind    = "user-identity-provider"
	SourceIndexKind = "user-identity-provider-source"
)

var (
	ErrDuplicateSource = errors.New("issuer and audience are already configured")
	ErrNotFound        = resources.ErrNotFound
	ErrConflict        = resources.ErrConflict
)

// DuplicateSourceError names the provider that already owns the issuer+audience.
type DuplicateSourceError struct{ ProviderID string }

func (e *DuplicateSourceError) Error() string {
	return fmt.Sprintf("issuer and audience are already trusted by user identity provider %q", e.ProviderID)
}
func (e *DuplicateSourceError) Unwrap() error { return ErrDuplicateSource }

var (
	providerID = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?$`)
	poolIDPat  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)
)

// ValidProviderID reports whether id is a lower-case DNS label of at most 64
// characters. "verify" is reserved for the dry-run route.
func ValidProviderID(id string) bool { return providerID.MatchString(id) && id != "verify" }

// LoginConfig holds public OAuth 2.0 / OIDC login discovery metadata for a user
// identity provider. It contains zero secrets.
type LoginConfig struct {
	Enabled                     bool     `json:"enabled"`
	AuthorizationEndpoint       string   `json:"authorization_endpoint,omitempty"`
	TokenEndpoint               string   `json:"token_endpoint,omitempty"`
	DeviceAuthorizationEndpoint string   `json:"device_authorization_endpoint,omitempty"`
	ClientID                    string   `json:"client_id,omitempty"`
	Scopes                      []string `json:"scopes,omitempty"`
	TokenUse                    string   `json:"token_use,omitempty"`
	PKCERequired                bool     `json:"pkce_required"`
}

// GoogleWorkspaceDefaultLogin returns the standard public OAuth 2.0 / OIDC
// login discovery configuration for a Google Workspace provider.
func GoogleWorkspaceDefaultLogin(audience string) *LoginConfig {
	return &LoginConfig{
		Enabled:               true,
		AuthorizationEndpoint: GoogleWorkspaceAuthorizationEndpoint,
		TokenEndpoint:         GoogleWorkspaceTokenEndpoint,
		ClientID:              audience,
		Scopes:                []string{"openid", "email", "profile"},
		TokenUse:              "id_token",
		PKCERequired:          true,
	}
}

// ProviderRequest is the operator-supplied part of a provider (PUT body).
type ProviderRequest struct {
	Preset         string            `json:"preset"`
	Inputs         map[string]string `json:"inputs"`
	RequiredClaims map[string]string `json:"required_claims,omitempty"`
	DisplayName    string            `json:"display_name,omitempty"`
	Disabled       bool              `json:"disabled,omitempty"`
	// PoolID optionally overrides the provider's workforce pool identifier.
	// Empty keeps the default user-federation/<tenant> behavior downstream.
	PoolID string `json:"pool_id,omitempty"`
	// Login optionally configures public OAuth/OIDC login discovery metadata.
	Login *LoginConfig `json:"login,omitempty"`
	// Directory optionally resolves groups from the IdP's directory.
	Directory *directory.Spec `json:"directory,omitempty"`
	// ClientClaim overrides the preset's default client claim; "none" disables it.
	ClientClaim string `json:"client_claim,omitempty"`
	// ClientIDs restricts accepted tokens to these client applications.
	ClientIDs []string `json:"client_ids,omitempty"`
	// AcknowledgeOverlap saves the provider even though an agent identity
	// binding of the tenant trusts the same issuer and audience. It is not
	// persisted: every write that keeps the overlap must acknowledge it again.
	AcknowledgeOverlap bool `json:"acknowledge_overlap,omitempty"`
}

// ClientClaimNone disables the preset's default client claim.
const ClientClaimNone = "none"

// Provider is the persisted user-identity-provider resource: request plus the
// derived trust tuple, which is always recomputed server-side.
type Provider struct {
	ID          string            `json:"id"`
	Preset      string            `json:"preset"`
	Inputs      map[string]string `json:"inputs"`
	DisplayName string            `json:"display_name,omitempty"`
	Disabled    bool              `json:"disabled"`
	PoolID      string            `json:"pool_id,omitempty"`
	Login       *LoginConfig      `json:"login,omitempty"`
	Trust
	// Directory resolves groups from the IdP's directory (see pkg/directory).
	Directory *directory.Spec `json:"directory,omitempty"`
	// ExtraClaims are the operator-added required claims (subset of RequiredClaims).
	ExtraClaims map[string]string `json:"extra_claims,omitempty"`
	Revision    uint64            `json:"revision"`
}

// DirectoryMode returns the effective directory mode ("" without a directory).
func (p Provider) DirectoryMode() string {
	if p.Directory == nil {
		return ""
	}
	return p.Directory.Mode
}

func validPoolID(id string) bool {
	return len(id) <= 128 && poolIDPat.MatchString(id) && !strings.Contains(id, "..")
}

func validLoginHTTPS(raw, label string) error {
	if err := agentfederation.ValidHTTPSURL(raw, label, true); err != nil {
		return err
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || strings.Contains(u.Host, "%") || strings.HasSuffix(u.Host, ":") {
		return fmt.Errorf("%s must be a clean https URL", label)
	}
	return nil
}

func normalizeLoginConfig(presetID string, trust Trust, raw *LoginConfig) (*LoginConfig, error) {
	if raw == nil {
		return nil, nil
	}
	cfg := *raw
	if raw.Scopes != nil {
		cfg.Scopes = append([]string(nil), raw.Scopes...)
	}
	if presetID == PresetGoogleWorkspace && cfg.Enabled {
		if cfg.AuthorizationEndpoint == "" {
			cfg.AuthorizationEndpoint = GoogleWorkspaceAuthorizationEndpoint
		}
		if cfg.TokenEndpoint == "" {
			cfg.TokenEndpoint = GoogleWorkspaceTokenEndpoint
		}
		if cfg.ClientID == "" {
			cfg.ClientID = trust.Audience
		}
		if len(cfg.Scopes) == 0 {
			cfg.Scopes = []string{"openid", "email", "profile"}
		}
		if cfg.TokenUse == "" {
			cfg.TokenUse = "id_token"
		}
	}
	switch cfg.TokenUse {
	case "", "id_token", "access_token":
	default:
		return nil, fmt.Errorf("login.token_use must be empty, id_token, or access_token")
	}
	if cfg.AuthorizationEndpoint != "" {
		if err := validLoginHTTPS(cfg.AuthorizationEndpoint, "login.authorization_endpoint"); err != nil {
			return nil, err
		}
	}
	if cfg.TokenEndpoint != "" {
		if err := validLoginHTTPS(cfg.TokenEndpoint, "login.token_endpoint"); err != nil {
			return nil, err
		}
	}
	if cfg.DeviceAuthorizationEndpoint != "" {
		if err := validLoginHTTPS(cfg.DeviceAuthorizationEndpoint, "login.device_authorization_endpoint"); err != nil {
			return nil, err
		}
	}
	if cfg.ClientID != "" {
		if err := agentfederation.ExactValue("login.client_id", cfg.ClientID); err != nil || strings.ContainsAny(cfg.ClientID, " \t\r\n") {
			return nil, fmt.Errorf("login.client_id must be a bounded exact identifier")
		}
	}
	if len(cfg.Scopes) > 64 {
		return nil, fmt.Errorf("login.scopes must contain at most 64 entries")
	}
	seenScopes := make(map[string]bool, len(cfg.Scopes))
	for _, s := range cfg.Scopes {
		if s == "" || len(s) > 256 || !utf8.ValidString(s) || strings.TrimSpace(s) != s || strings.ContainsAny(s, " \t\r\n\"\\") || seenScopes[s] {
			return nil, fmt.Errorf("login.scopes must contain unique clean non-empty strings")
		}
		for _, r := range s {
			if r < 0x20 || r == 0x7f {
				return nil, fmt.Errorf("login.scopes must contain printable strings")
			}
		}
		seenScopes[s] = true
	}
	if cfg.Enabled {
		if cfg.AuthorizationEndpoint == "" || cfg.TokenEndpoint == "" || cfg.ClientID == "" {
			return nil, fmt.Errorf("enabled login configuration requires authorization_endpoint, token_endpoint, and client_id")
		}
		if len(cfg.Scopes) == 0 {
			return nil, fmt.Errorf("enabled login configuration requires at least one scope")
		}
	}
	return &cfg, nil
}

// NewProvider derives and validates a provider from a request.
func NewProvider(id string, req ProviderRequest) (Provider, error) {
	if !ValidProviderID(id) {
		return Provider{}, fmt.Errorf("provider id must be a lower-case DNS label of at most 64 characters (and not \"verify\")")
	}
	if len(req.DisplayName) > 256 {
		return Provider{}, fmt.Errorf("display_name is too long")
	}
	if req.PoolID != "" && !validPoolID(req.PoolID) {
		return Provider{}, fmt.Errorf("pool_id must be a bounded identifier of at most 128 safe characters without '..'")
	}
	trust, err := Derive(req.Preset, req.Inputs, req.RequiredClaims)
	if err != nil {
		return Provider{}, err
	}
	preset, _ := Lookup(req.Preset)
	switch req.ClientClaim {
	case "":
	case ClientClaimNone:
		trust.ClientClaim = ""
	default:
		trust.ClientClaim = req.ClientClaim
	}
	if len(req.ClientIDs) > 0 {
		ids := append([]string(nil), req.ClientIDs...)
		sort.Strings(ids)
		trust.ClientIDs = slices.Compact(ids)
	}
	if err := trust.Validate(); err != nil {
		return Provider{}, err
	}
	login, err := normalizeLoginConfig(req.Preset, trust, req.Login)
	if err != nil {
		return Provider{}, err
	}
	dir, err := providerDirectory(preset, trust, req.Directory)
	if err != nil {
		return Provider{}, err
	}
	inputs := map[string]string{}
	for k, v := range req.Inputs {
		if v != "" {
			inputs[k] = v
		}
	}
	var extra map[string]string
	if len(req.RequiredClaims) > 0 {
		extra = map[string]string{}
		for k, v := range req.RequiredClaims {
			extra[k] = v
		}
	}
	return Provider{ID: id, Preset: req.Preset, Inputs: inputs, DisplayName: req.DisplayName, Disabled: req.Disabled, PoolID: req.PoolID, Login: login, Trust: trust, Directory: dir, ExtraClaims: extra}, nil
}

// providerDirectory validates the directory block against the preset and the
// group source:
//
//   - each preset accepts only its vendor's directory kind (entra-id:
//     entra-graph, google-workspace: google-cloud-identity, okta: okta);
//   - groups_from "membership-authority" with a directory means mode "always"
//     (the directory is then the provider's membership authority);
//   - groups_from "claim" defaults to mode "fallback";
//   - an okta directory in fallback mode must state group_id explicitly,
//     because Okta's groups claim carries group names while the directory's
//     default identifier is the immutable group ID: mixing them would make the
//     same binding match some users and not others.
func providerDirectory(preset Preset, trust Trust, raw *directory.Spec) (*directory.Spec, error) {
	if raw == nil {
		return nil, nil
	}
	if !agentfederation.Contains(preset.DirectoryKinds, raw.Kind) {
		if len(preset.DirectoryKinds) == 0 {
			return nil, fmt.Errorf("preset %s does not support a directory", preset.ID)
		}
		return nil, fmt.Errorf("preset %s accepts directory kind %s only", preset.ID, strings.Join(preset.DirectoryKinds, ", "))
	}
	spec := *raw
	if trust.GroupsFrom == GroupsFromMembershipAuthority {
		if spec.Mode == directory.ModeFallback {
			return nil, fmt.Errorf("directory.mode %q needs groups_from %q; with groups_from %q the directory is the only group authority (mode %q)", directory.ModeFallback, GroupsFromClaim, GroupsFromMembershipAuthority, directory.ModeAlways)
		}
		spec.Mode = directory.ModeAlways
	}
	explicitGroupID := spec.GroupID != ""
	spec, err := spec.Normalize()
	if err != nil {
		return nil, err
	}
	if spec.Kind == directory.KindOkta && spec.Mode == directory.ModeFallback && !explicitGroupID {
		return nil, fmt.Errorf("an okta directory in fallback mode must set directory.group_id: %q matches Okta's default groups claim (group names), %q uses immutable group IDs", directory.GroupIDName, directory.GroupIDObjectID)
	}
	switch spec.Kind {
	case directory.KindEntraGraph:
		if trust.RequiredClaims["tid"] == "" {
			return nil, fmt.Errorf("entra-graph directory requires the provider's pinned tid")
		}
	case directory.KindGoogleCloudIdentity:
		if trust.RequiredClaims["hd"] == "" {
			return nil, fmt.Errorf("google-cloud-identity directory requires the provider's pinned hd")
		}
	}
	return &spec, nil
}

// SourceKey identifies one issuer+audience within a tenant.
func SourceKey(issuer, audience string) string {
	sum := sha256.Sum256([]byte(issuer + "\x00" + audience))
	return hex.EncodeToString(sum[:])
}

func (p Provider) sourceKey() string { return SourceKey(p.Issuer, p.Audience) }

type sourceIndex struct {
	ProviderID string `json:"provider_id"`
	Issuer     string `json:"issuer"`
	Audience   string `json:"audience"`
	ReservedAt int64  `json:"reserved_at"`
}

// staleReservation bounds how long a reservation whose provider write has not
// landed blocks others; it separates an in-flight create from an orphan.
const staleReservation = time.Minute

// Store persists providers tenant-scoped in a resources.Store.
type Store struct{ resources resources.Store }

func NewStore(store resources.Store) *Store { return &Store{resources: store} }

func decodeProvider(rec resources.Record) (Provider, error) {
	var p Provider
	if err := json.Unmarshal(rec.Spec, &p); err != nil {
		return Provider{}, fmt.Errorf("invalid stored user identity provider")
	}
	p.Revision = rec.Revision
	return p, nil
}

// Get returns one provider.
func (s *Store) Get(ctx context.Context, tenant, id string) (Provider, error) {
	rec, err := s.resources.Get(ctx, tenant, ProviderKind, id)
	if err != nil {
		return Provider{}, err
	}
	p, err := decodeProvider(rec)
	if err != nil {
		return Provider{}, err
	}
	if p.ID != id {
		return Provider{}, ErrNotFound
	}
	return p, nil
}

// List returns the tenant's providers ordered by ID.
func (s *Store) List(ctx context.Context, tenant string) ([]Provider, error) {
	records, err := s.resources.List(ctx, tenant, ProviderKind)
	if err != nil {
		return nil, err
	}
	out := []Provider{}
	for _, rec := range records {
		if p, err := decodeProvider(rec); err == nil && p.ID == rec.ID {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// ByIssuer returns the tenant's providers that pin issuer.
func (s *Store) ByIssuer(ctx context.Context, tenant, issuer string) ([]Provider, error) {
	all, err := s.List(ctx, tenant)
	if err != nil {
		return nil, err
	}
	out := []Provider{}
	for _, p := range all {
		if p.Issuer == issuer {
			out = append(out, p)
		}
	}
	return out, nil
}

func (s *Store) claimSource(ctx context.Context, tenant string, p Provider) (created bool, err error) {
	key := p.sourceKey()
	payload, _ := json.Marshal(sourceIndex{ProviderID: p.ID, Issuer: p.Issuer, Audience: p.Audience, ReservedAt: time.Now().Unix()})
	for attempt := 0; attempt < 3; attempt++ {
		rec, err := s.resources.Get(ctx, tenant, SourceIndexKind, key)
		if errors.Is(err, resources.ErrNotFound) {
			_, err = s.resources.Put(ctx, resources.Record{TenantID: tenant, Kind: SourceIndexKind, ID: key, Spec: payload}, 0)
			if errors.Is(err, resources.ErrConflict) {
				continue
			}
			return err == nil, err
		}
		if err != nil {
			return false, err
		}
		var idx sourceIndex
		if json.Unmarshal(rec.Spec, &idx) != nil {
			return false, fmt.Errorf("invalid user identity source index")
		}
		if idx.ProviderID == p.ID {
			return false, nil
		}
		owner, err := s.Get(ctx, tenant, idx.ProviderID)
		if err == nil && owner.sourceKey() == key {
			return false, &DuplicateSourceError{ProviderID: idx.ProviderID}
		}
		if err != nil && !errors.Is(err, resources.ErrNotFound) {
			return false, err
		}
		if err != nil && time.Since(time.Unix(idx.ReservedAt, 0)) < staleReservation {
			return false, &DuplicateSourceError{ProviderID: idx.ProviderID}
		}
		if _, err = s.resources.Put(ctx, resources.Record{TenantID: tenant, Kind: SourceIndexKind, ID: key, Spec: payload}, rec.Revision); errors.Is(err, resources.ErrConflict) {
			continue
		} else if err != nil {
			return false, err
		}
		return true, nil
	}
	return false, fmt.Errorf("user identity source index is contended; retry")
}

func (s *Store) releaseSource(ctx context.Context, tenant, key, id string) {
	rec, err := s.resources.Get(ctx, tenant, SourceIndexKind, key)
	if err != nil {
		return
	}
	var idx sourceIndex
	if json.Unmarshal(rec.Spec, &idx) != nil || idx.ProviderID != id {
		return
	}
	if err := s.resources.Delete(ctx, tenant, SourceIndexKind, key, rec.Revision); err != nil {
		slog.Warn("userfederation: release stale source index", "tenant", tenant, "key", key, "provider_id", id, "err", err)
	}
}

// Put creates (expected=0) or replaces (expected=current revision) a provider,
// rejecting an issuer+audience already trusted by another provider in the tenant.
func (s *Store) Put(ctx context.Context, tenant string, p Provider, expected uint64) (Provider, error) {
	var previous *Provider
	if expected != 0 {
		current, err := s.Get(ctx, tenant, p.ID)
		if err != nil {
			if errors.Is(err, resources.ErrNotFound) {
				return Provider{}, resources.ErrConflict
			}
			return Provider{}, err
		}
		if current.Revision != expected {
			return Provider{}, resources.ErrConflict
		}
		previous = &current
	}
	created, err := s.claimSource(ctx, tenant, p)
	if err != nil {
		return Provider{}, err
	}
	stored := p
	stored.Revision = 0
	payload, err := json.Marshal(stored)
	if err != nil {
		return Provider{}, err
	}
	rec, err := s.resources.Put(ctx, resources.Record{TenantID: tenant, Kind: ProviderKind, ID: p.ID, Spec: payload}, expected)
	if err != nil {
		if created {
			s.releaseSource(ctx, tenant, p.sourceKey(), p.ID)
		}
		return Provider{}, err
	}
	if previous != nil && previous.sourceKey() != p.sourceKey() {
		s.releaseSource(ctx, tenant, previous.sourceKey(), p.ID)
	}
	return decodeProvider(rec)
}

// Delete removes a provider at an expected revision and releases its source.
func (s *Store) Delete(ctx context.Context, tenant, id string, expected uint64) error {
	current, err := s.Get(ctx, tenant, id)
	if err != nil {
		return err
	}
	if err := s.resources.Delete(ctx, tenant, ProviderKind, id, expected); err != nil {
		return err
	}
	s.releaseSource(ctx, tenant, current.sourceKey(), id)
	return nil
}

// Tenant returns a ProviderFinder scoped to one tenant.
func (s *Store) Tenant(tenant string) ProviderFinder { return tenantFinder{s, tenant} }

type tenantFinder struct {
	store  *Store
	tenant string
}

func (f tenantFinder) ByIssuer(ctx context.Context, issuer string) ([]Provider, error) {
	return f.store.ByIssuer(ctx, f.tenant, issuer)
}
