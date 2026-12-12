// Package connections binds public Plex contracts to host-owned credentials and
// tenant-scoped persistence. It never obtains credentials from request payloads.
package connections

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/vamsiramakrishnan/aiplex/internal/secrets"
	"github.com/vamsiramakrishnan/aiplex/pkg/deployment"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolauth"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

type Identity struct {
	AllowedOrigins      []string `json:"allowed_origins"`
	ID                  string   `json:"id"`
	TenantID            string   `json:"tenant_id"`
	Type                string   `json:"type"`
	Scopes              []string `json:"scopes,omitempty"`
	BaseScopes          []string `json:"base_scopes,omitempty"`
	TokenLifetime       string   `json:"token_lifetime,omitempty"`
	TokenEnv            string   `json:"token_env,omitempty"`
	Audience            string   `json:"audience,omitempty"`
	ServiceAccountEmail string   `json:"service_account_email,omitempty"`
	Delegates           []string `json:"delegates,omitempty"`
	TokenURL            string   `json:"token_url,omitempty"`
	IAMCredentialsURL   string   `json:"iam_credentials_url,omitempty"`
	SubjectTokenSource  string   `json:"subject_token_source,omitempty"`
	SubjectTokenFile    string   `json:"subject_token_file,omitempty"`
	MetadataAudience    string   `json:"metadata_audience,omitempty"`
	SubjectTokenType    string   `json:"subject_token_type,omitempty"`
	AWSRoleARN          string   `json:"aws_role_arn,omitempty"`
	AWSRegion           string   `json:"aws_region,omitempty"`
	AzureTenantID       string   `json:"azure_tenant_id,omitempty"`
	AzureClientID       string   `json:"azure_client_id,omitempty"`
	OAuthProfileRef     string   `json:"oauth_profile_ref,omitempty" yaml:"oauth_profile_ref,omitempty"`
}

// TokenCacheConfig bounds STS/WIF/impersonation token caches and exchange response sizes.
type TokenCacheConfig struct {
	MaxEntries       int           `json:"max_entries,omitempty"`
	RefreshLead      time.Duration `json:"refresh_lead,omitempty"`
	MaxResponseBytes int64         `json:"max_response_bytes,omitempty"`
}

type Config struct {
	GovernanceProviders []GovernanceProvider      `json:"governance_providers,omitempty"`
	DeploymentProviders []DeploymentProvider      `json:"deployment_providers,omitempty"`
	Network             endpointpolicy.Config     `json:"network"`
	Identities          []Identity                `json:"identities"`
	TokenCache          TokenCacheConfig          `json:"token_cache,omitempty"`
	MetadataDocuments   []toolauth.ClientMetadata `json:"metadata_documents,omitempty"`
	PreRegistered       []toolauth.Registration   `json:"pre_registered,omitempty"`
}
type Runtime struct {
	Policy             *endpointpolicy.Policy
	HTTP               *http.Client
	Streaming          *http.Client
	Config             Config
	Secrets            *secrets.Manager
	OAuthBroker        *identityplex.OAuthBroker
	OAuthProfiles      func(ctx context.Context, tenant, profileRef string) (identityplex.OAuthProfile, error)
	Now                func() time.Time
	mu                 sync.Mutex
	sources            map[string]oauth2.TokenSource
	azure              map[string]*azidentity.DefaultAzureCredential
	governanceAWS      map[string]aws.CredentialsProvider
	impersonatedTokens *boundedTokenCache[string]
	stsTokens          *boundedTokenCache[string]
	azureWIFTokens     *boundedTokenCache[string]
	awsSTSCreds        *boundedTokenCache[aws.Credentials]
}

var (
	awsRegionRe           = regexp.MustCompile(`^[a-z0-9-]+$`)
	azureTenantIDRe       = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	serviceAccountEmailRe = regexp.MustCompile(`^[A-Za-z0-9._+-]+@[A-Za-z0-9.-]+$`)
	tokenLifetimeRe       = regexp.MustCompile(`^[1-9][0-9]*s$`)
)

const maxAllowedTokenLifetimeSeconds = 43200

func validateTokenLifetime(raw string) (int64, error) {
	if raw == "" {
		return 0, nil
	}
	if !tokenLifetimeRe.MatchString(raw) {
		return 0, fmt.Errorf("invalid token_lifetime %q (expected positive whole seconds such as \"1800s\")", raw)
	}
	sec, err := strconv.ParseInt(strings.TrimSuffix(raw, "s"), 10, 64)
	if err != nil || sec < 1 || sec > maxAllowedTokenLifetimeSeconds {
		return 0, fmt.Errorf("token_lifetime %q must be between 1s and %ds", raw, maxAllowedTokenLifetimeSeconds)
	}
	return sec, nil
}

func validateScopeList(scopes []string, field string) error {
	for _, s := range scopes {
		if s == "" || len(s) > 512 || strings.TrimSpace(s) != s || strings.ContainsAny(s, " \t\r\n") {
			return fmt.Errorf("invalid %s entry %q", field, s)
		}
	}
	return nil
}

func validateAWSRegion(region string) error {
	if !awsRegionRe.MatchString(region) || strings.HasPrefix(region, "-") || strings.HasSuffix(region, "-") || strings.Contains(region, "--") {
		return fmt.Errorf("invalid aws_region %q", region)
	}
	return nil
}

func validateAzureTenantID(tenantID string) error {
	if tenantID == "." || tenantID == ".." || strings.Contains(tenantID, "..") || !azureTenantIDRe.MatchString(tenantID) {
		return fmt.Errorf("invalid azure_tenant_id %q", tenantID)
	}
	return nil
}

func validateServiceAccountEmail(email string) error {
	if strings.Contains(email, "..") || !serviceAccountEmailRe.MatchString(email) {
		return fmt.Errorf("invalid service_account_email %q", email)
	}
	return nil
}

func isMetadataPrefixIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	for _, block := range []string{"169.254.0.0/16", "100.100.100.200/32", "168.63.129.16/32", "fd00:ec2::254/128", "fd20:ce::254/128"} {
		if netip.MustParsePrefix(block).Contains(ip) {
			return true
		}
	}
	return false
}

func validateAdapterEndpointURL(raw string, netPolicy *endpointpolicy.Policy, allowLoopback bool) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || strings.ContainsAny(raw, "\r\n\\") || strings.Contains(u.Host, "%") {
		return fmt.Errorf("invalid adapter endpoint URL")
	}
	host := u.Hostname()
	ip, ipErr := netip.ParseAddr(host)
	if ipErr == nil {
		unmapped := ip.Unmap()
		if unmapped.IsLinkLocalUnicast() || unmapped.IsLinkLocalMulticast() || unmapped.IsMulticast() || unmapped.IsUnspecified() || isMetadataPrefixIP(unmapped) {
			return fmt.Errorf("adapter endpoint IP address is not allowed")
		}
	}
	if u.Scheme != "https" {
		isLoopback := host == "localhost" || (ipErr == nil && ip.Unmap().IsLoopback())
		if u.Scheme != "http" || !allowLoopback || !isLoopback {
			return fmt.Errorf("adapter endpoint URL requires HTTPS (loopback HTTP requires allow_loopback)")
		}
	}
	if netPolicy != nil {
		if err := netPolicy.ValidateURL(raw); err != nil {
			return fmt.Errorf("adapter endpoint URL rejected by network policy: %w", err)
		}
	}
	return nil
}

func validateSubjectTokenSource(id Identity) error {
	switch id.SubjectTokenSource {
	case "inbound_jwt":
		return nil
	case "token_env":
		if id.TokenEnv == "" {
			return fmt.Errorf("token_env subject_token_source requires token_env")
		}
		return nil
	case "token_file":
		if strings.TrimSpace(id.SubjectTokenFile) == "" || strings.Contains(id.SubjectTokenFile, "..") || !strings.HasPrefix(id.SubjectTokenFile, "/") {
			return fmt.Errorf("token_file subject_token_source requires an absolute subject_token_file path without '..'")
		}
		return nil
	case "gcp_metadata_id_token":
		if strings.TrimSpace(id.MetadataAudience) == "" && strings.TrimSpace(id.Audience) == "" {
			return fmt.Errorf("gcp_metadata_id_token subject_token_source requires metadata_audience or audience")
		}
		return nil
	default:
		return fmt.Errorf("identity adapter %q requires subject_token_source in {inbound_jwt, token_env, token_file, gcp_metadata_id_token}", id.Type)
	}
}

// Validate checks that id is a well-formed identity profile configuration under
// strict production rules (HTTPS endpoints and valid adapter-specific fields).
func (id Identity) Validate() error {
	return id.validateWith(nil, false)
}

func (id Identity) validateWith(netPolicy *endpointpolicy.Policy, allowLoopback bool) error {
	if id.ID == "" || id.TenantID == "" {
		return fmt.Errorf("identity id and tenant_id are required")
	}
	if _, err := validateTokenLifetime(id.TokenLifetime); err != nil {
		return err
	}
	if err := validateScopeList(id.Scopes, "scopes"); err != nil {
		return err
	}
	if err := validateScopeList(id.BaseScopes, "base_scopes"); err != nil {
		return err
	}
	if id.Type != "delegated-oauth" && id.OAuthProfileRef != "" {
		return fmt.Errorf("oauth_profile_ref is only supported for delegated-oauth identities")
	}
	switch id.Type {
	case projectedToken:
		return validateProjectedIdentity(id, netPolicy)
	case "gcp-adc", "azure-default":
	case "bearer-env":
		if id.TokenEnv == "" {
			return fmt.Errorf("bearer identity needs operator environment reference")
		}
	case "aws-default":
		if id.AWSRegion != "" {
			if err := validateAWSRegion(id.AWSRegion); err != nil {
				return err
			}
		}
	case "gcp-sa-impersonation":
		if id.ServiceAccountEmail == "" {
			return fmt.Errorf("gcp-sa-impersonation requires service_account_email")
		}
		if err := validateServiceAccountEmail(id.ServiceAccountEmail); err != nil {
			return err
		}
		if err := validateAdapterEndpointURL(id.IAMCredentialsURL, netPolicy, allowLoopback); err != nil {
			return err
		}
	case "gcp-wif-sts":
		if id.Audience == "" {
			return fmt.Errorf("gcp-wif-sts requires audience")
		}
		if id.ServiceAccountEmail != "" {
			if err := validateServiceAccountEmail(id.ServiceAccountEmail); err != nil {
				return err
			}
		}
		if err := validateSubjectTokenSource(id); err != nil {
			return err
		}
		if err := validateAdapterEndpointURL(id.TokenURL, netPolicy, allowLoopback); err != nil {
			return err
		}
		if err := validateAdapterEndpointURL(id.IAMCredentialsURL, netPolicy, allowLoopback); err != nil {
			return err
		}
	case "azure-wif":
		if id.AzureTenantID == "" || id.AzureClientID == "" {
			return fmt.Errorf("azure-wif requires azure_tenant_id and azure_client_id")
		}
		if err := validateAzureTenantID(id.AzureTenantID); err != nil {
			return err
		}
		if err := validateSubjectTokenSource(id); err != nil {
			return err
		}
		if err := validateAdapterEndpointURL(id.TokenURL, netPolicy, allowLoopback); err != nil {
			return err
		}
	case "aws-sts-web-identity":
		if id.AWSRoleARN == "" || id.AWSRegion == "" {
			return fmt.Errorf("aws-sts-web-identity requires aws_role_arn and aws_region")
		}
		if err := validateAWSRegion(id.AWSRegion); err != nil {
			return err
		}
		if err := validateSubjectTokenSource(id); err != nil {
			return err
		}
		if err := validateAdapterEndpointURL(id.TokenURL, netPolicy, allowLoopback); err != nil {
			return err
		}
	case "delegated-oauth":
		if err := validateOAuthProfileRef(id.OAuthProfileRef); err != nil {
			return err
		}
		if id.TokenLifetime != "" || id.TokenEnv != "" || id.Audience != "" ||
			id.ServiceAccountEmail != "" || len(id.Delegates) > 0 || len(id.BaseScopes) > 0 ||
			id.TokenURL != "" || id.IAMCredentialsURL != "" ||
			id.SubjectTokenSource != "" || id.SubjectTokenFile != "" ||
			id.MetadataAudience != "" || id.SubjectTokenType != "" ||
			id.AWSRoleARN != "" || id.AWSRegion != "" ||
			id.AzureTenantID != "" || id.AzureClientID != "" {
			return fmt.Errorf("delegated-oauth identity cannot set non-OAuth credential adapter fields")
		}
	default:
		return fmt.Errorf("unsupported credential adapter %q", id.Type)
	}
	return nil
}

func New(cfg Config, sm *secrets.Manager) (*Runtime, error) {
	if cfg.TokenCache.MaxEntries < 0 || cfg.TokenCache.RefreshLead < 0 || cfg.TokenCache.MaxResponseBytes < 0 || cfg.TokenCache.MaxResponseBytes > 16<<20 {
		return nil, fmt.Errorf("invalid token_cache bounds")
	}
	cfg.Identities = append([]Identity(nil), cfg.Identities...)
	for i := range cfg.Identities {
		cfg.Identities[i].Scopes = append([]string(nil), cfg.Identities[i].Scopes...)
		cfg.Identities[i].BaseScopes = append([]string(nil), cfg.Identities[i].BaseScopes...)
		cfg.Identities[i].AllowedOrigins = append([]string(nil), cfg.Identities[i].AllowedOrigins...)
		cfg.Identities[i].Delegates = append([]string(nil), cfg.Identities[i].Delegates...)
	}
	cfg.Network.AllowedOrigins = append([]string(nil), cfg.Network.AllowedOrigins...)
	cfg.Network.AllowPrivateCIDRs = append([]string(nil), cfg.Network.AllowPrivateCIDRs...)

	var netPolicy *endpointpolicy.Policy
	if len(cfg.Network.AllowedOrigins) > 0 {
		var e error
		netPolicy, e = endpointpolicy.New(cfg.Network)
		if e != nil {
			return nil, e
		}
	}
	seen := map[string]bool{}
	tokenFiles := map[string]string{}
	for _, id := range cfg.Identities {
		if id.Type == projectedToken && netPolicy == nil {
			return nil, fmt.Errorf("projected-token needs an approved network origin")
		}
		if id.SubjectTokenFile != "" {
			file := tokenFileKey(id.SubjectTokenFile)
			if prior, exists := tokenFiles[file]; exists && (prior == projectedToken || id.Type == projectedToken) {
				return nil, fmt.Errorf("projected-token needs a dedicated token file")
			}
			tokenFiles[file] = id.Type
		}
		k := id.TenantID + "\x00" + id.ID
		if id.ID == "" || id.TenantID == "" || seen[k] {
			return nil, fmt.Errorf("invalid duplicate identity profile")
		}
		seen[k] = true
		if err := id.validateWith(netPolicy, cfg.Network.AllowLoopback); err != nil {
			return nil, err
		}
	}
	runtime := &Runtime{
		Config:             cfg,
		Secrets:            sm,
		sources:            map[string]oauth2.TokenSource{},
		azure:              map[string]*azidentity.DefaultAzureCredential{},
		impersonatedTokens: newBoundedTokenCacheWithLead[string](cfg.TokenCache.MaxEntries, cfg.TokenCache.RefreshLead),
		stsTokens:          newBoundedTokenCacheWithLead[string](cfg.TokenCache.MaxEntries, cfg.TokenCache.RefreshLead),
		azureWIFTokens:     newBoundedTokenCacheWithLead[string](cfg.TokenCache.MaxEntries, cfg.TokenCache.RefreshLead),
		awsSTSCreds:        newBoundedTokenCacheWithLead[aws.Credentials](cfg.TokenCache.MaxEntries, cfg.TokenCache.RefreshLead),
	}
	if netPolicy != nil {
		runtime.Policy = netPolicy
		runtime.HTTP = netPolicy.Client()
		runtime.Streaming = netPolicy.StreamingClient()
	}
	return runtime, nil
}

func isAllowedAdapterDialIP(ip netip.Addr, allowLoopback bool, allowPrivate []netip.Prefix) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return false
	}
	for _, block := range []string{"169.254.0.0/16", "100.100.100.200/32", "168.63.129.16/32", "fd00:ec2::254/128", "fd20:ce::254/128"} {
		if netip.MustParsePrefix(block).Contains(ip) {
			return false
		}
	}
	if ip.IsLoopback() {
		return allowLoopback
	}
	if ip.IsPrivate() {
		for _, p := range allowPrivate {
			if p.Contains(ip) {
				return true
			}
		}
		return false
	}
	return ip.IsGlobalUnicast()
}

func (r *Runtime) httpClient() *http.Client {
	if r.HTTP != nil {
		return r.HTTP
	}
	var allowPrivate []netip.Prefix
	for _, raw := range r.Config.Network.AllowPrivateCIDRs {
		if p, err := netip.ParsePrefix(raw); err == nil {
			allowPrivate = append(allowPrivate, p)
		}
	}
	allowLoopback := r.Config.Network.AllowLoopback
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	tr.ResponseHeaderTimeout = 10 * time.Second
	tr.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		if strings.Contains(host, "%") {
			return nil, fmt.Errorf("scoped addresses unsupported")
		}
		var ips []netip.Addr
		if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
			ips = []netip.Addr{ip}
		} else {
			ips, err = net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			if err != nil {
				return nil, err
			}
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("empty DNS answer")
		}
		for _, ip := range ips {
			if !isAllowedAdapterDialIP(ip, allowLoopback, allowPrivate) {
				return nil, fmt.Errorf("DNS answer includes disallowed address")
			}
		}
		d := net.Dialer{Timeout: 10 * time.Second}
		var last error
		for _, ip := range ips {
			conn, dialErr := d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if dialErr == nil {
				return conn, nil
			}
			last = dialErr
		}
		return nil, last
	}
	return &http.Client{
		Transport:     tr,
		Timeout:       10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
func (r *Runtime) maxTokenResponseBytes() int64 {
	if r != nil && r.Config.TokenCache.MaxResponseBytes > 0 {
		return r.Config.TokenCache.MaxResponseBytes
	}
	return maxTokenResponseBytes
}

func (r *Runtime) now() time.Time {
	if r != nil && r.Now != nil {
		return r.Now().UTC()
	}
	return time.Now().UTC()
}

// Identity returns a defensive copy of the configured tenant identity profile.
func (r *Runtime) Identity(tenant, ref string) (Identity, error) {
	if r == nil {
		return Identity{}, fmt.Errorf("connections runtime is unavailable")
	}
	for _, id := range r.Config.Identities {
		if id.TenantID == tenant && id.ID == ref {
			id.Scopes = append([]string(nil), id.Scopes...)
			id.BaseScopes = append([]string(nil), id.BaseScopes...)
			id.AllowedOrigins = append([]string(nil), id.AllowedOrigins...)
			id.Delegates = append([]string(nil), id.Delegates...)
			return id, nil
		}
	}
	return Identity{}, fmt.Errorf("tenant identity profile not configured")
}

// Token acquires a bearer token for the tenant identity profile identified by ref.
func (r *Runtime) Token(ctx context.Context, tenant, ref string) (string, error) {
	if r == nil {
		return "", fmt.Errorf("connections runtime is unavailable")
	}
	id, e := r.Identity(tenant, ref)
	if e != nil {
		return "", e
	}
	return r.bearerToken(ctx, id)
}

func (r *Runtime) bearerToken(ctx context.Context, id Identity) (string, error) {
	tenant, ref := id.TenantID, id.ID
	switch id.Type {
	case "bearer-env":
		value := os.Getenv(id.TokenEnv)
		if value == "" {
			return "", fmt.Errorf("operator bearer credential unavailable")
		}
		return value, nil
	case "azure-default":
		if ctx == nil {
			ctx = context.Background()
		}
		key := tenant + "\x00" + ref
		r.mu.Lock()
		credential := r.azure[key]
		if credential == nil {
			var e error
			credential, e = azidentity.NewDefaultAzureCredential(nil)
			if e != nil {
				r.mu.Unlock()
				return "", fmt.Errorf("Azure default credential chain unavailable")
			}
			r.azure[key] = credential
		}
		r.mu.Unlock()
		scopes := id.Scopes
		if len(scopes) == 0 {
			scopes = []string{defaultAzureScope}
		}
		token, e := credential.GetToken(ctx, policy.TokenRequestOptions{Scopes: scopes})
		if e != nil {
			return "", fmt.Errorf("Azure token acquisition failed")
		}
		return token.Token, nil
	case "gcp-adc":
		return r.gcpADCToken(ctx, tenant, ref, id.Scopes)
	case "gcp-sa-impersonation":
		return r.gcpSAImpersonationToken(ctx, tenant, ref, id)
	case "gcp-wif-sts":
		return r.gcpWIFSTSToken(ctx, tenant, ref, id)
	case "azure-wif":
		return r.azureWIFToken(ctx, tenant, ref, id)
	case "delegated-oauth":
		return r.delegatedOAuthToken(ctx, tenant, ref, id)
	default:
		return "", fmt.Errorf("profile is not a bearer credential adapter")
	}
}

func (r *Runtime) gcpADCToken(_ context.Context, tenant, ref string, configuredScopes []string) (string, error) {
	// Each cache entry binds tenant/profile/scopes. ADC handles GCP attached
	// identities and external-account WIF exchanges without service-account keys.
	key := tenant + "\x00" + ref + "\x00" + fmt.Sprint(configuredScopes)
	r.mu.Lock()
	source := r.sources[key]
	if source == nil {
		scopes := append([]string(nil), configuredScopes...)
		if len(scopes) == 0 {
			scopes = []string{defaultGCPScope}
		}
		credentials, e := google.FindDefaultCredentials(context.WithValue(context.Background(), oauth2.HTTPClient, r.httpClient()), scopes...)
		if e != nil {
			r.mu.Unlock()
			return "", fmt.Errorf("Google ADC unavailable")
		}
		source = oauth2.ReuseTokenSource(nil, credentials.TokenSource)
		r.sources[key] = source
	}
	r.mu.Unlock()
	token, e := source.Token()
	if e != nil {
		return "", fmt.Errorf("Google token refresh failed")
	}
	return token.AccessToken, nil
}

type secretCredential struct {
	Tenant, Issuer, Profile, ClientID, ClientSecret, RegistrationAccessToken, TokenEndpointAuthMethod string
	SecretExpiresAt                                                                                   int64
	RedirectURIs                                                                                      []string
	GrantTypes                                                                                        []string
}
type SecretVersionStore interface {
	GetLatestVersion(context.Context, string) ([]byte, string, error)
	PutVersion(context.Context, string, []byte) (string, error)
}
type SecretCredentials struct{ Manager SecretVersionStore }

func credentialID(k toolauth.CredentialKey) string {
	b, _ := json.Marshal([]string{k.TenantID, k.Issuer, k.ProfileID})
	sum := sha256.Sum256(b)
	return SecretIDPrefix + "oauth-" + hex.EncodeToString(sum[:])
}
func (s SecretCredentials) Get(ctx context.Context, k toolauth.CredentialKey) (toolauth.Credential, string, error) {
	if s.Manager == nil {
		return toolauth.Credential{}, "", fmt.Errorf("secret storage not configured")
	}
	id := credentialID(k)
	payload, version, e := s.Manager.GetLatestVersion(ctx, id)
	if e != nil {
		if status.Code(e) == codes.NotFound {
			return toolauth.Credential{}, "", toolauth.ErrCredentialsNotFound
		}
		return toolauth.Credential{}, "", e
	}
	var doc secretCredential
	if e = json.Unmarshal(payload, &doc); e != nil {
		return toolauth.Credential{}, "", e
	}
	if doc.Tenant != k.TenantID || doc.Issuer != k.Issuer || doc.Profile != k.ProfileID {
		return toolauth.Credential{}, "", fmt.Errorf("credential namespace mismatch")
	}
	return toolauth.Credential{ClientID: doc.ClientID, ClientSecret: doc.ClientSecret, RegistrationAccessToken: doc.RegistrationAccessToken, SecretExpiresAt: doc.SecretExpiresAt, TokenEndpointAuthMethod: doc.TokenEndpointAuthMethod, RedirectURIs: doc.RedirectURIs, GrantTypes: doc.GrantTypes}, version, nil
}
func (s SecretCredentials) Put(ctx context.Context, k toolauth.CredentialKey, c toolauth.Credential) (string, error) {
	if s.Manager == nil {
		return "", fmt.Errorf("secret storage not configured")
	}
	if k.TenantID == "" || k.Issuer == "" || k.ProfileID == "" {
		return "", fmt.Errorf("credential namespace required")
	}
	id := credentialID(k)
	payload, e := json.Marshal(secretCredential{Tenant: k.TenantID, Issuer: k.Issuer, Profile: k.ProfileID, ClientID: c.ClientID, ClientSecret: c.ClientSecret, RegistrationAccessToken: c.RegistrationAccessToken, TokenEndpointAuthMethod: c.TokenEndpointAuthMethod, SecretExpiresAt: c.SecretExpiresAt, RedirectURIs: append([]string(nil), c.RedirectURIs...), GrantTypes: append([]string(nil), c.GrantTypes...)})
	if e != nil {
		return "", e
	}
	return s.Manager.PutVersion(ctx, id, payload)
}

// CheckDestination binds a tenant credential profile to its explicitly approved
// origins; the global transport allowlist alone is not credential authority.
func (r *Runtime) CheckDestination(tenant, ref, origin string) error {
	id, e := r.Identity(tenant, ref)
	if e != nil {
		return e
	}
	if id.Type == projectedToken {
		if len(id.AllowedOrigins) != 1 || origin != id.AllowedOrigins[0]+"/mcp" || r.Policy == nil {
			return fmt.Errorf("projected-token requires the pinned MCP endpoint")
		}
		return r.Policy.ValidateURL(origin)
	}
	if len(id.AllowedOrigins) == 0 {
		return fmt.Errorf("identity profile needs explicit allowed_origins")
	}
	p, e := endpointpolicy.New(endpointpolicy.Config{AllowedOrigins: id.AllowedOrigins, AllowLoopback: r.Config.Network.AllowLoopback})
	if e != nil {
		return e
	}
	return p.ValidateURL(origin)
}

// DeploymentProvider is operator-owned. EnvironmentRefs names host variables;
// their values never enter resource specs or public plan records.
type DeploymentProvider struct {
	Config          deployment.Config     `json:"config"`
	EnvironmentRefs []string              `json:"environment_refs,omitempty"`
	Readiness       []DeploymentReadiness `json:"readiness,omitempty"`
}

// DeploymentReadiness is an operator-owned read-only observation contract. Its
// target and native state fields must match the deployed binding's actual API.
type DeploymentReadiness struct {
	TenantID      string        `json:"tenant_id"`
	BindingID     string        `json:"binding_id"`
	IdentityRef   string        `json:"identity_ref"`
	URL           string        `json:"url"`
	TargetRef     string        `json:"target_ref"`
	ResourceField string        `json:"resource_field"`
	ReadyField    string        `json:"ready_field"`
	ReadyValue    string        `json:"ready_value"`
	TTL           time.Duration `json:"ttl,omitempty"`
}
