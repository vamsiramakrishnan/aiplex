// Package extproc implements an Envoy External Processing (ext_proc v3) gRPC
// bridge that enforces AIPlex pre-dispatch egress evaluation and post-response
// usage settlement in O(1) memory for SSE streams.
package extproc

import (
	"context"
	"fmt"
	"log/slog"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
)

// Default bridge settings.
const (
	DefaultProxyID             = "envoy-ext-proc"
	DefaultMaxRequestBodyBytes = egresscallout.MaxBodyBytes
	DefaultMaxUnaryUsageBytes  = 1 << 20
	DefaultEvaluateTimeout     = 5 * time.Second
	DefaultSettleTimeout       = 5 * time.Second

	maxConfigBodyBytes = 64 << 20
	minConfigBodyBytes = 1024
)

var (
	accessPointIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	dnsLabelRe      = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
)

// DefaultExemptAuthHosts returns Google identity/token-exchange hosts exempt
// from LLM body inspection and callout enforcement.
func DefaultExemptAuthHosts() []string {
	return []string{
		"sts.googleapis.com",
		"oauth2.googleapis.com",
		"accounts.google.com",
		"iamcredentials.googleapis.com",
	}
}

// DefaultMetadataNamespaces returns Envoy dynamic metadata namespaces inspected
// in order for verified caller identity.
func DefaultMetadataNamespaces() []string {
	return []string{
		"envoy.filters.http.ext_authz",
		"envoy.filters.http.jwt_authn",
	}
}

// Client calls AIPlex egress evaluate and settle endpoints on behalf of a
// verified caller.
type Client interface {
	Evaluate(ctx context.Context, caller CallerIdentity, req egresscallout.EvaluateRequest) (egresscallout.EvaluateResponse, error)
	Settle(ctx context.Context, caller CallerIdentity, req egresscallout.SettleRequest) (egresscallout.SettleResponse, error)
}

// PreDispatchAborter optionally releases a reservation when the bridge fails to
// dispatch the request upstream (for example, local Envoy 503 or stream send error).
type PreDispatchAborter interface {
	AbortPreDispatch(ctx context.Context, caller CallerIdentity, reservationID string) error
}

// Config configures the Envoy ext_proc bridge server.
type Config struct {
	ProxyID                   string
	AccessPointID             string
	MetadataNamespaces        []string
	IdentityHeader            string
	ProxyServiceAccount       string
	AllowNonHumanWorkloadMode bool
	AllowRequestTransform     bool
	RequireBAICTokenBudget    bool
	ExemptAuthHosts           []string
	HostWireOverrides         map[string]string
	MaxRequestBodyBytes       int
	MaxUnaryUsageBytes        int
	EvaluateTimeout           time.Duration
	SettleTimeout             time.Duration
	Logger                    *slog.Logger
	Now                       func() time.Time
}

// DefaultConfig returns a Config populated with production defaults.
func DefaultConfig() Config {
	return Config{
		ProxyID:               DefaultProxyID,
		MetadataNamespaces:    DefaultMetadataNamespaces(),
		AllowRequestTransform: true,
		ExemptAuthHosts:       DefaultExemptAuthHosts(),
		MaxRequestBodyBytes:   DefaultMaxRequestBodyBytes,
		MaxUnaryUsageBytes:    DefaultMaxUnaryUsageBytes,
		EvaluateTimeout:       DefaultEvaluateTimeout,
		SettleTimeout:         DefaultSettleTimeout,
	}
}

// Validate checks configuration bounds and security invariants.
func (c Config) Validate() error {
	_, err := c.validateAndNormalize()
	return err
}

func (c Config) normalized() Config {
	out := c
	out.ProxyID = strings.TrimSpace(out.ProxyID)
	if out.ProxyID == "" {
		out.ProxyID = DefaultProxyID
	}
	out.AccessPointID = strings.TrimSpace(out.AccessPointID)
	out.IdentityHeader = strings.ToLower(strings.TrimSpace(out.IdentityHeader))
	out.ProxyServiceAccount = strings.TrimSpace(out.ProxyServiceAccount)
	out.MetadataNamespaces = normalizeNamespaces(out.MetadataNamespaces)
	out.ExemptAuthHosts = normalizeHostSlice(out.ExemptAuthHosts)
	out.HostWireOverrides = normalizeWireOverrides(out.HostWireOverrides)
	if out.MaxRequestBodyBytes == 0 {
		out.MaxRequestBodyBytes = DefaultMaxRequestBodyBytes
	}
	if out.MaxUnaryUsageBytes == 0 {
		out.MaxUnaryUsageBytes = DefaultMaxUnaryUsageBytes
	}
	if out.EvaluateTimeout == 0 {
		out.EvaluateTimeout = DefaultEvaluateTimeout
	}
	if out.SettleTimeout == 0 {
		out.SettleTimeout = DefaultSettleTimeout
	}
	if out.Logger == nil {
		out.Logger = slog.Default()
	}
	if out.Now == nil {
		out.Now = time.Now
	}
	return out
}

func (c Config) validateAndNormalize() (Config, error) {
	n := c.normalized()
	if err := validateProxyID(n.ProxyID); err != nil {
		return Config{}, err
	}
	if n.AccessPointID != "" && !accessPointIDRe.MatchString(n.AccessPointID) {
		return Config{}, fmt.Errorf("invalid access_point_id %q", n.AccessPointID)
	}
	if len(n.MetadataNamespaces) == 0 {
		return Config{}, fmt.Errorf("metadata_namespaces must contain at least one namespace")
	}
	for _, ns := range n.MetadataNamespaces {
		if !isBoundedToken(ns, 256) {
			return Config{}, fmt.Errorf("invalid metadata namespace %q", ns)
		}
	}
	if n.IdentityHeader != "" {
		if err := validateIdentityHeader(n.IdentityHeader); err != nil {
			return Config{}, err
		}
	}
	if err := validateNormalizedHosts(&n); err != nil {
		return Config{}, err
	}
	if n.MaxRequestBodyBytes < minConfigBodyBytes || n.MaxRequestBodyBytes > maxConfigBodyBytes {
		return Config{}, fmt.Errorf("max_request_body_bytes must be between %d and %d", minConfigBodyBytes, maxConfigBodyBytes)
	}
	if n.MaxUnaryUsageBytes < 1 || n.MaxUnaryUsageBytes > maxConfigBodyBytes {
		return Config{}, fmt.Errorf("max_unary_usage_bytes must be between 1 and %d", maxConfigBodyBytes)
	}
	if n.EvaluateTimeout <= 0 {
		return Config{}, fmt.Errorf("evaluate_timeout must be positive")
	}
	if n.SettleTimeout <= 0 {
		return Config{}, fmt.Errorf("settle_timeout must be positive")
	}
	return n, nil
}

func validateProxyID(id string) error {
	if len(id) > egresscallout.MaxProxyIDBytes || !isBoundedToken(id, egresscallout.MaxProxyIDBytes) ||
		strings.Contains(id, "..") || strings.ContainsAny(id, "?#\\") {
		return fmt.Errorf("invalid proxy_id %q", id)
	}
	return nil
}

func validateNormalizedHosts(n *Config) error {
	for i, raw := range n.ExemptAuthHosts {
		norm, err := NormalizeHost(raw)
		if err != nil {
			return fmt.Errorf("invalid exempt_auth_host %q: %w", raw, err)
		}
		if n.RequireBAICTokenBudget && (isBusinessAICodeHost(norm) || isAntigravityWebHost(norm)) {
			return fmt.Errorf("require_baic_token_budget forbids exempting Business AI Code host %q", norm)
		}
		n.ExemptAuthHosts[i] = norm
	}
	if len(n.HostWireOverrides) == 0 {
		return nil
	}
	normOverrides := make(map[string]string, len(n.HostWireOverrides))
	for host, wf := range n.HostWireOverrides {
		norm, err := NormalizeHost(host)
		if err != nil {
			return fmt.Errorf("invalid host_wire_overrides key %q: %w", host, err)
		}
		if !egresscallout.ValidWireFormat(wf) {
			return fmt.Errorf("invalid wire format %q for host %q", wf, host)
		}
		if n.RequireBAICTokenBudget {
			if (isBusinessAICodeHost(norm) && wf != egresscallout.WireBusinessAICode) || (isAntigravityWebHost(norm) && wf != egresscallout.WireAntigravityWeb) {
				return fmt.Errorf("require_baic_token_budget forbids changing the wire format for Business AI Code host %q", norm)
			}
			if (wf == egresscallout.WireBusinessAICode || wf == egresscallout.WireAntigravityWeb) && n.isExemptAuthHost(norm) {
				return fmt.Errorf("require_baic_token_budget forbids exempting Business AI Code host %q", norm)
			}
		}
		normOverrides[norm] = wf
	}
	n.HostWireOverrides = normOverrides
	return nil
}

func normalizeNamespaces(in []string) []string {
	if in == nil {
		return DefaultMetadataNamespaces()
	}
	out := make([]string, 0, len(in))
	for _, s := range in {
		trimmed := strings.TrimSpace(s)
		if trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func normalizeHostSlice(in []string) []string {
	if in == nil {
		return DefaultExemptAuthHosts()
	}
	out := make([]string, 0, len(in))
	for _, s := range in {
		trimmed := strings.ToLower(strings.TrimSpace(s))
		if trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func normalizeWireOverrides(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
	}
	return out
}

func validateIdentityHeader(h string) error {
	if strings.HasPrefix(h, ":") {
		return fmt.Errorf("identity_header %q must not be a pseudo-header", h)
	}
	switch h {
	case "authorization", "proxy-authorization", "x-api-key", "x-goog-api-key", "api-key",
		"cookie", "set-cookie", "host", "content-length", "transfer-encoding",
		"x-aiplex-process-assertion", "x-aiplex-destination-query-sha256":
		return fmt.Errorf("identity_header %q is forbidden", h)
	}
	for i := 0; i < len(h); i++ {
		if !isHTTPTokenByte(h[i]) {
			return fmt.Errorf("identity_header %q contains invalid header character", h)
		}
	}
	return nil
}

func isHTTPTokenByte(b byte) bool {
	if (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') {
		return true
	}
	switch b {
	case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
		return true
	}
	return false
}

// NormalizeHost lowercases a host/authority value, strips any valid port
// suffix, and validates that it is a clean DNS hostname or IP literal without
// scheme, userinfo, path, or query.
func NormalizeHost(raw string) (string, error) {
	if raw == "" || len(raw) > egresscallout.MaxDestinationHostBytes+6 || !isBoundedToken(raw, egresscallout.MaxDestinationHostBytes+6) {
		return "", fmt.Errorf("invalid destination host")
	}
	if strings.ContainsAny(raw, "@/\\?#%") {
		return "", fmt.Errorf("destination host must not contain userinfo, path, or query")
	}
	hostPart, err := stripOptionalPort(raw)
	if err != nil {
		return "", err
	}
	if addr, err := netip.ParseAddr(hostPart); err == nil {
		if addr.Zone() != "" {
			return "", fmt.Errorf("IP literal must not include a zone")
		}
		return strings.ToLower(addr.String()), nil
	}
	lower := strings.ToLower(hostPart)
	if !validDNSName(lower) {
		return "", fmt.Errorf("invalid DNS host %q", raw)
	}
	return lower, nil
}

func stripOptionalPort(raw string) (string, error) {
	if strings.HasPrefix(raw, "[") {
		end := strings.IndexByte(raw, ']')
		if end < 0 {
			return "", fmt.Errorf("malformed IPv6 host")
		}
		inner := raw[1:end]
		rest := raw[end+1:]
		if rest != "" {
			if !strings.HasPrefix(rest, ":") || !validPortString(rest[1:]) {
				return "", fmt.Errorf("invalid port on IPv6 host")
			}
		}
		addr, err := netip.ParseAddr(inner)
		if err != nil || !addr.Is6() || addr.Zone() != "" {
			return "", fmt.Errorf("malformed IPv6 literal")
		}
		return inner, nil
	}
	if strings.Contains(raw, "]") {
		return "", fmt.Errorf("malformed host brackets")
	}
	if strings.Count(raw, ":") == 1 {
		host, port, _ := strings.Cut(raw, ":")
		if host == "" || !validPortString(port) {
			return "", fmt.Errorf("invalid host:port")
		}
		return host, nil
	}
	if strings.Contains(raw, ":") {
		addr, err := netip.ParseAddr(raw)
		if err != nil || !addr.Is6() || addr.Zone() != "" {
			return "", fmt.Errorf("malformed host colon")
		}
		return raw, nil
	}
	return raw, nil
}

func validPortString(p string) bool {
	if p == "" || len(p) > 5 {
		return false
	}
	n, err := strconv.Atoi(p)
	return err == nil && n >= 1 && n <= 65535
}

func validDNSName(lower string) bool {
	if lower == "" || len(lower) > egresscallout.MaxDestinationHostBytes {
		return false
	}
	if strings.HasPrefix(lower, ".") || strings.HasSuffix(lower, ".") || strings.Contains(lower, "..") {
		return false
	}
	labels := strings.Split(lower, ".")
	for _, label := range labels {
		if !dnsLabelRe.MatchString(label) {
			return false
		}
	}
	return !isAllDigits(labels[len(labels)-1])
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isBoundedToken(s string, maxLen int) bool {
	if s == "" || len(s) > maxLen || !utf8.ValidString(s) || strings.TrimSpace(s) != s {
		return false
	}
	for _, r := range s {
		if r <= 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return false
		}
	}
	return true
}

// ResolveWireFormat resolves an HTTP authority/host and path to a supported
// egress callout wire format, consulting overrides before built-in provider hosts.
func ResolveWireFormat(host, path string, overrides map[string]string) (string, bool) {
	normHost, err := NormalizeHost(host)
	if err != nil {
		return "", false
	}
	if path != "" && !validPathPrefix(path) {
		return "", false
	}
	if wf, ok := lookupWireOverride(normHost, overrides); ok {
		return wf, egresscallout.ValidWireFormat(wf)
	}
	pathOnly, _, _ := strings.Cut(path, "?")
	return resolveBuiltinWire(normHost, pathOnly)
}

func lookupWireOverride(normHost string, overrides map[string]string) (string, bool) {
	if len(overrides) == 0 {
		return "", false
	}
	if wf, ok := overrides[normHost]; ok {
		return wf, true
	}
	for rawKey, wf := range overrides {
		nk, err := NormalizeHost(rawKey)
		if err == nil && nk == normHost {
			return wf, true
		}
	}
	return "", false
}

func resolveBuiltinWire(host, pathOnly string) (string, bool) {
	switch {
	case isBusinessAICodeHost(host):
		return egresscallout.WireBusinessAICode, true
	case isAntigravityWebHost(host):
		return egresscallout.WireAntigravityWeb, true
	case isCloudCodePAHost(host):
		return egresscallout.WireCloudCodePA, true
	case host == "generativelanguage.googleapis.com":
		return egresscallout.WireGenAI, true
	case isVertexAIHost(host):
		if strings.Contains(pathOnly, ":rawPredict") || strings.Contains(pathOnly, ":streamRawPredict") {
			return egresscallout.WireAnthropic, true
		}
		return egresscallout.WireGenAI, true
	case host == "api.anthropic.com":
		return egresscallout.WireAnthropic, true
	case host == "api.openai.com" || isAzureOpenAIHost(host):
		return egresscallout.WireOpenAI, true
	default:
		return "", false
	}
}

func validPathPrefix(path string) bool {
	if len(path) > egresscallout.MaxDestinationPathBytes || !strings.HasPrefix(path, "/") || !utf8.ValidString(path) {
		return false
	}
	for _, r := range path {
		if r <= 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return false
		}
	}
	return !strings.ContainsAny(path, "\\#") && !strings.Contains(path, "..")
}

func isBusinessAICodeHost(host string) bool {
	if host == "businessaicode.googleapis.com" {
		return true
	}
	const prefix = "businessaicode."
	const suffix = ".rep.googleapis.com"
	return strings.HasPrefix(host, prefix) && strings.HasSuffix(host, suffix) && len(host) > len(prefix+suffix)
}

func isCloudCodePAHost(host string) bool {
	const suffix = "-cloudcode-pa.googleapis.com"
	return host == "cloudcode-pa.googleapis.com" || (strings.HasSuffix(host, suffix) && len(host) > len(suffix))
}

func isVertexAIHost(host string) bool {
	const suffix = "-aiplatform.googleapis.com"
	return host == "aiplatform.googleapis.com" || (strings.HasSuffix(host, suffix) && len(host) > len(suffix))
}

func isAzureOpenAIHost(host string) bool {
	const suffix = ".openai.azure.com"
	return strings.HasSuffix(host, suffix) && len(host) > len(suffix)
}

func isAntigravityWebHost(host string) bool {
	if host == "antigravity.google" || (strings.HasSuffix(host, ".antigravity.google") && len(host) > len(".antigravity.google")) {
		return true
	}
	const sandboxSuffix = "-cloudcode-pa.sandbox.googleapis.com"
	return host == "daily-cloudcode-pa.sandbox.googleapis.com" ||
		(strings.HasSuffix(host, sandboxSuffix) && len(host) > len(sandboxSuffix))
}

func (c Config) isExemptAuthHost(host string) bool {
	for _, exempt := range c.ExemptAuthHosts {
		if exempt == host {
			return true
		}
	}
	return false
}
