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
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/vamsiramakrishnan/aiplex/internal/secrets"
	"github.com/vamsiramakrishnan/aiplex/pkg/deployment"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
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
	TokenEnv            string   `json:"token_env,omitempty"`
	Audience            string   `json:"audience,omitempty"`
	ServiceAccountEmail string   `json:"service_account_email,omitempty"`
	Delegates           []string `json:"delegates,omitempty"`
	TokenURL            string   `json:"token_url,omitempty"`
	IAMCredentialsURL   string   `json:"iam_credentials_url,omitempty"`
	SubjectTokenSource  string   `json:"subject_token_source,omitempty"`
	SubjectTokenType    string   `json:"subject_token_type,omitempty"`
	AWSRoleARN          string   `json:"aws_role_arn,omitempty"`
	AWSRegion           string   `json:"aws_region,omitempty"`
	AzureTenantID       string   `json:"azure_tenant_id,omitempty"`
	AzureClientID       string   `json:"azure_client_id,omitempty"`
}
type Config struct {
	GovernanceProviders []GovernanceProvider      `json:"governance_providers,omitempty"`
	DeploymentProviders []DeploymentProvider      `json:"deployment_providers,omitempty"`
	Network             endpointpolicy.Config     `json:"network"`
	Identities          []Identity                `json:"identities"`
	MetadataDocuments   []toolauth.ClientMetadata `json:"metadata_documents,omitempty"`
	PreRegistered       []toolauth.Registration   `json:"pre_registered,omitempty"`
}
type Runtime struct {
	Policy             *endpointpolicy.Policy
	HTTP               *http.Client
	Streaming          *http.Client
	Config             Config
	Secrets            *secrets.Manager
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
)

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
		if unmapped.IsLinkLocalUnicast() || unmapped.IsLinkLocalMulticast() || unmapped.IsMulticast() || unmapped.IsUnspecified() {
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
	default:
		return fmt.Errorf("identity adapter %q requires subject_token_source in {inbound_jwt, token_env}", id.Type)
	}
}

func New(cfg Config, sm *secrets.Manager) (*Runtime, error) {
	cfg.Identities = append([]Identity(nil), cfg.Identities...)
	for i := range cfg.Identities {
		cfg.Identities[i].Scopes = append([]string(nil), cfg.Identities[i].Scopes...)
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
	for _, id := range cfg.Identities {
		k := id.TenantID + "\x00" + id.ID
		if id.ID == "" || id.TenantID == "" || seen[k] {
			return nil, fmt.Errorf("invalid duplicate identity profile")
		}
		seen[k] = true
		switch id.Type {
		case "gcp-adc", "azure-default":
		case "bearer-env":
			if id.TokenEnv == "" {
				return nil, fmt.Errorf("bearer identity needs operator environment reference")
			}
		case "aws-default":
			if id.AWSRegion != "" {
				if err := validateAWSRegion(id.AWSRegion); err != nil {
					return nil, err
				}
			}
		case "gcp-sa-impersonation":
			if id.ServiceAccountEmail == "" {
				return nil, fmt.Errorf("gcp-sa-impersonation requires service_account_email")
			}
			if err := validateServiceAccountEmail(id.ServiceAccountEmail); err != nil {
				return nil, err
			}
			if err := validateAdapterEndpointURL(id.IAMCredentialsURL, netPolicy, cfg.Network.AllowLoopback); err != nil {
				return nil, err
			}
		case "gcp-wif-sts":
			if id.Audience == "" {
				return nil, fmt.Errorf("gcp-wif-sts requires audience")
			}
			if id.ServiceAccountEmail != "" {
				if err := validateServiceAccountEmail(id.ServiceAccountEmail); err != nil {
					return nil, err
				}
			}
			if err := validateSubjectTokenSource(id); err != nil {
				return nil, err
			}
			if err := validateAdapterEndpointURL(id.TokenURL, netPolicy, cfg.Network.AllowLoopback); err != nil {
				return nil, err
			}
			if err := validateAdapterEndpointURL(id.IAMCredentialsURL, netPolicy, cfg.Network.AllowLoopback); err != nil {
				return nil, err
			}
		case "azure-wif":
			if id.AzureTenantID == "" || id.AzureClientID == "" {
				return nil, fmt.Errorf("azure-wif requires azure_tenant_id and azure_client_id")
			}
			if err := validateAzureTenantID(id.AzureTenantID); err != nil {
				return nil, err
			}
			if err := validateSubjectTokenSource(id); err != nil {
				return nil, err
			}
			if err := validateAdapterEndpointURL(id.TokenURL, netPolicy, cfg.Network.AllowLoopback); err != nil {
				return nil, err
			}
		case "aws-sts-web-identity":
			if id.AWSRoleARN == "" || id.AWSRegion == "" {
				return nil, fmt.Errorf("aws-sts-web-identity requires aws_role_arn and aws_region")
			}
			if err := validateAWSRegion(id.AWSRegion); err != nil {
				return nil, err
			}
			if err := validateSubjectTokenSource(id); err != nil {
				return nil, err
			}
			if err := validateAdapterEndpointURL(id.TokenURL, netPolicy, cfg.Network.AllowLoopback); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("unsupported credential adapter %q", id.Type)
		}
	}
	runtime := &Runtime{
		Config:             cfg,
		Secrets:            sm,
		sources:            map[string]oauth2.TokenSource{},
		azure:              map[string]*azidentity.DefaultAzureCredential{},
		impersonatedTokens: newBoundedTokenCache[string](maxTokenCacheEntries),
		stsTokens:          newBoundedTokenCache[string](maxTokenCacheEntries),
		azureWIFTokens:     newBoundedTokenCache[string](maxTokenCacheEntries),
		awsSTSCreds:        newBoundedTokenCache[aws.Credentials](maxTokenCacheEntries),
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
func (r *Runtime) Identity(tenant, ref string) (Identity, error) {
	for _, id := range r.Config.Identities {
		if id.TenantID == tenant && id.ID == ref {
			id.Scopes = append([]string(nil), id.Scopes...)
			id.AllowedOrigins = append([]string(nil), id.AllowedOrigins...)
			id.Delegates = append([]string(nil), id.Delegates...)
			return id, nil
		}
	}
	return Identity{}, fmt.Errorf("tenant identity profile not configured")
}
func (r *Runtime) Token(ctx context.Context, tenant, ref string) (string, error) {
	id, e := r.Identity(tenant, ref)
	if e != nil {
		return "", e
	}
	switch id.Type {
	case "bearer-env":
		value := os.Getenv(id.TokenEnv)
		if value == "" {
			return "", fmt.Errorf("operator bearer credential unavailable")
		}
		return value, nil
	case "azure-default":
		key := tenant + "\x00" + ref
		r.mu.Lock()
		credential := r.azure[key]
		if credential == nil {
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
		credentials, e := google.FindDefaultCredentials(context.WithValue(context.Background(), oauth2.HTTPClient, &http.Client{Timeout: 10 * time.Second}), scopes...)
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
