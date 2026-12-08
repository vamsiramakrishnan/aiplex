// Package identityplex defines IdentityPlex domain contracts, delegated user OAuth
// brokering, and unified directory membership brokering.
//
// It imports only standard library packages and leaf pkg/* packages (never internal/).
package identityplex

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"
)

// IdentityShape classifies the verified authentication mechanism behind an
// identity or delegated credential session.
type IdentityShape string

const (
	ShapeGoogleWorkspace    IdentityShape = "google_workspace"
	ShapeGoogleWorkforceWIF IdentityShape = "google_workforce_wif"
	ShapeEntraID            IdentityShape = "entra_id"
	ShapeOkta               IdentityShape = "okta"
	ShapeOIDCJWT            IdentityShape = "oidc_jwt"
	ShapeIAPAssertion       IdentityShape = "iap_assertion"
	ShapeWorkloadSPIFFE     IdentityShape = "workload_spiffe"
	ShapeDelegatedOAuth     IdentityShape = "delegated_oauth_session"
	ShapeAPIKeyToken        IdentityShape = "api_key_token"
)

// ValidIdentityShape reports whether s is a known IdentityShape constant.
func ValidIdentityShape(s IdentityShape) bool {
	switch s {
	case ShapeGoogleWorkspace,
		ShapeGoogleWorkforceWIF,
		ShapeEntraID,
		ShapeOkta,
		ShapeOIDCJWT,
		ShapeIAPAssertion,
		ShapeWorkloadSPIFFE,
		ShapeDelegatedOAuth,
		ShapeAPIKeyToken:
		return true
	default:
		return false
	}
}

// ShapeForPreset maps a federation preset ID to its canonical IdentityShape.
func ShapeForPreset(preset string) IdentityShape {
	switch preset {
	case "google-workspace":
		return ShapeGoogleWorkspace
	case "google-workforce-pool":
		return ShapeGoogleWorkforceWIF
	case "google-iap":
		return ShapeIAPAssertion
	case "entra-id":
		return ShapeEntraID
	case "okta":
		return ShapeOkta
	case "oidc":
		return ShapeOIDCJWT
	case "spiffe-oidc":
		return ShapeWorkloadSPIFFE
	default:
		return ""
	}
}

// LoginDiscovery describes strictly public, secret-free login discovery
// metadata for a tenant.
type LoginDiscovery struct {
	Tenant         string                `json:"tenant"`
	HydraEnabled   bool                  `json:"hydra_enabled"`
	DeviceEndpoint string                `json:"device_endpoint,omitempty"`
	Providers      []LoginProviderMethod `json:"providers"`
}

// LoginProviderMethod describes one public OAuth/OIDC sign-in method for a
// configured identity provider. It never holds secrets or private credentials.
type LoginProviderMethod struct {
	ProviderID                  string        `json:"provider_id"`
	DisplayName                 string        `json:"display_name,omitempty"`
	Preset                      string        `json:"preset"`
	Shape                       IdentityShape `json:"shape"`
	Issuer                      string        `json:"issuer"`
	AuthorizationEndpoint       string        `json:"authorization_endpoint"`
	TokenEndpoint               string        `json:"token_endpoint"`
	DeviceAuthorizationEndpoint string        `json:"device_authorization_endpoint,omitempty"`
	ClientID                    string        `json:"client_id"`
	Scopes                      []string      `json:"scopes,omitempty"`
	TokenUse                    string        `json:"token_use"`
	PKCERequired                bool          `json:"pkce_required"`
	HostedDomain                string        `json:"hosted_domain,omitempty"`
}

var (
	dnsDomainPat = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)
	hostLabelPat = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
)

func boundedPrintable(v string, max int) bool {
	if v == "" || len(v) > max || strings.TrimSpace(v) != v || !utf8.ValidString(v) {
		return false
	}
	for _, r := range v {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func validateStrictHTTPSURL(raw, field string, allowLoopback bool) error {
	if raw == "" || len(raw) > 2048 || strings.ContainsAny(raw, "*\\ \t\r\n") {
		return fmt.Errorf("%s must be a clean https URL without wildcards", field)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return fmt.Errorf("%s must be a clean https URL without credentials, query or fragment", field)
	}
	if strings.Contains(u.Host, "%") || strings.HasSuffix(u.Host, ":") {
		return fmt.Errorf("%s has an invalid host", field)
	}
	host := u.Hostname()
	if host == "" || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") || strings.Contains(host, "..") {
		return fmt.Errorf("%s has an invalid hostname", field)
	}
	ip := net.ParseIP(host)
	if ip != nil {
		if ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
			return fmt.Errorf("%s IP address is not allowed", field)
		}
	} else {
		for _, label := range strings.Split(host, ".") {
			if !hostLabelPat.MatchString(label) {
				return fmt.Errorf("%s has an invalid hostname", field)
			}
		}
	}
	if u.Scheme == "https" {
		return nil
	}
	if allowLoopback && u.Scheme == "http" && (strings.EqualFold(host, "localhost") || host == "127.0.0.1" || host == "::1") {
		return nil
	}
	if allowLoopback {
		return fmt.Errorf("%s requires https (plain http allowed only on literal loopback)", field)
	}
	return fmt.Errorf("%s requires https", field)
}

// Validate checks that m is well-formed and strictly public.
func (m LoginProviderMethod) Validate() error {
	if !boundedPrintable(m.ProviderID, 128) {
		return fmt.Errorf("provider_id is required")
	}
	if m.DisplayName != "" && !boundedPrintable(m.DisplayName, 256) {
		return fmt.Errorf("display_name must be bounded printable text")
	}
	if !boundedPrintable(m.Preset, 64) {
		return fmt.Errorf("preset is required")
	}
	if !ValidIdentityShape(m.Shape) {
		return fmt.Errorf("invalid identity shape %q", m.Shape)
	}
	if err := validateStrictHTTPSURL(m.Issuer, "issuer", false); err != nil {
		return err
	}
	if err := validateStrictHTTPSURL(m.AuthorizationEndpoint, "authorization_endpoint", false); err != nil {
		return err
	}
	if err := validateStrictHTTPSURL(m.TokenEndpoint, "token_endpoint", false); err != nil {
		return err
	}
	if m.DeviceAuthorizationEndpoint != "" {
		if err := validateStrictHTTPSURL(m.DeviceAuthorizationEndpoint, "device_authorization_endpoint", false); err != nil {
			return err
		}
	}
	if !boundedPrintable(m.ClientID, 512) || strings.Contains(m.ClientID, "*") {
		return fmt.Errorf("client_id must be a bounded non-empty identifier without wildcards")
	}
	if m.TokenUse != "id_token" && m.TokenUse != "access_token" {
		return fmt.Errorf("token_use must be id_token or access_token")
	}
	if len(m.Scopes) > 64 {
		return fmt.Errorf("at most 64 scopes are allowed")
	}
	seen := make(map[string]bool, len(m.Scopes))
	for _, s := range m.Scopes {
		if !boundedPrintable(s, 256) || strings.ContainsAny(s, " \"\\") || seen[s] {
			return fmt.Errorf("invalid or duplicate scope %q", s)
		}
		seen[s] = true
	}
	if m.HostedDomain != "" && !dnsDomainPat.MatchString(m.HostedDomain) {
		return fmt.Errorf("hosted_domain must be a lower-case DNS domain")
	}
	return nil
}

// Validate checks that d is well-formed and contains only valid public methods.
func (d LoginDiscovery) Validate() error {
	if !boundedPrintable(d.Tenant, 512) {
		return fmt.Errorf("tenant is required")
	}
	if d.DeviceEndpoint != "" {
		if err := validateStrictHTTPSURL(d.DeviceEndpoint, "device_endpoint", false); err != nil {
			return err
		}
	}
	seen := make(map[string]bool, len(d.Providers))
	for _, p := range d.Providers {
		if err := p.Validate(); err != nil {
			return err
		}
		if seen[p.ProviderID] {
			return fmt.Errorf("duplicate login provider %q", p.ProviderID)
		}
		seen[p.ProviderID] = true
	}
	return nil
}
