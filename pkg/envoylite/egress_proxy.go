package envoylite

import (
	"fmt"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	defaultEgressTimeoutMS           = 5000
	defaultEgressMaxRequestBodyBytes = 8 << 20
	defaultEgressStreamIdleSeconds   = 1800
	minEgressStreamIdleSeconds       = 60
	maxEgressStreamIdleSeconds       = 86400
	maxEgressIdentityHeaderBytes     = 128
	maxEgressMetadataNamespaceBytes  = 256
	egressAuthzNamespace             = "envoy.filters.http.ext_authz"
)

var egressStrippedIdentityHeaders = []string{
	"x-jwt-sub",
	"x-aiplex-caller-kind",
	"x-aiplex-tenant",
	"x-aiplex-auth-source",
	"x-aiplex-principal",
	"x-aiplex-groups",
	"x-goog-iap-jwt-assertion",
	"x-aiplex-process-assertion",
}

var egressForwardedHeaders = []string{
	":authority",
	":method",
	":path",
	":status",
	"content-type",
	"content-encoding",
	"accept",
	"x-request-id",
	"traceparent",
	"anthropic-version",
	"x-goog-api-client",
	"x-aiplex-process-assertion",
	"x-envoy-upstream-service-time",
}

// DefaultExemptAuthHosts returns the standard OAuth, STS, and IAM credential
// endpoints that bypass ext_proc payload inspection in forward-proxy egress mode.
func DefaultExemptAuthHosts() []string {
	return []string{
		"sts.googleapis.com",
		"oauth2.googleapis.com",
		"accounts.google.com",
		"iamcredentials.googleapis.com",
	}
}

// DefaultGovernedEgressHosts returns the standard outbound AI provider API
// hostnames governed by ext_proc in forward-proxy egress mode.
func DefaultGovernedEgressHosts() []string {
	return []string{
		"businessaicode.googleapis.com",
		"cloudcode-pa.googleapis.com",
		"generativelanguage.googleapis.com",
		"aiplatform.googleapis.com",
		"api.anthropic.com",
		"api.openai.com",
	}
}

func defaultEgressMetadataNamespaces() []string {
	return []string{
		egressAuthzNamespace,
		"envoy.filters.http.jwt_authn",
	}
}

// EgressProxy configures an additive EnvoyLite forward-proxy topology preset
// that routes outbound AI calls through an operator-managed gRPC ext_proc
// service while allowing auth/token hosts to pass without payload inspection.
type EgressProxy struct {
	DownstreamMTLS           bool              `json:"downstream_mtls,omitempty"`
	ExtProcUpstream          string            `json:"ext_proc_upstream"`
	ExtAuthzUpstream         string            `json:"ext_authz_upstream,omitempty"`
	TimeoutMS                int               `json:"timeout_ms,omitempty"`
	MaxRequestBodyBytes      int               `json:"max_request_body_bytes,omitempty"`
	StreamIdleTimeoutSeconds int               `json:"stream_idle_timeout_seconds,omitempty"`
	ExemptAuthHosts          []string          `json:"exempt_auth_hosts,omitempty"`
	GovernedHosts            []string          `json:"governed_hosts,omitempty"`
	UpstreamOverrides        map[string]string `json:"upstream_overrides,omitempty"`
	IdentityHeader           string            `json:"identity_header,omitempty"`
	MetadataNamespaces       []string          `json:"metadata_namespaces,omitempty"`
}

func (c EgressProxy) normalized(req Request) (EgressProxy, error) {
	if err := validateEgressModeAndUpstream(req, c.ExtProcUpstream); err != nil {
		return c, err
	}
	if c.DownstreamMTLS && req.Mode != ModeStandalone {
		return c, fmt.Errorf("egress_proxy.downstream_mtls requires standalone mode and mounted certificates")
	}
	if err := applyEgressNumericDefaults(&c); err != nil {
		return c, err
	}
	exempt, governed, err := normalizeEgressHostSets(c.ExemptAuthHosts, c.GovernedHosts)
	if err != nil {
		return c, err
	}
	c.ExemptAuthHosts = exempt
	c.GovernedHosts = governed

	overrides, err := normalizeUpstreamOverrides(c.UpstreamOverrides, exempt, governed)
	if err != nil {
		return c, err
	}
	c.UpstreamOverrides = overrides

	hdr, err := normalizeEgressIdentityHeader(c.IdentityHeader)
	if err != nil {
		return c, err
	}
	c.IdentityHeader = hdr

	if c.ExtAuthzUpstream != "" {
		if err := validateEgressIdentityService(req, c); err != nil {
			return c, err
		}
		c.MetadataNamespaces = []string{egressAuthzNamespace}
	}
	namespaces, err := normalizeEgressMetadataNamespaces(c.MetadataNamespaces)
	if err != nil {
		return c, err
	}
	c.MetadataNamespaces = namespaces
	return c, nil
}

// Only a deliberate, BAIC-only policy may disclose the provider bearer to
// another service. The normal multi-provider defaults must fail validation.
func validateEgressIdentityService(req Request, c EgressProxy) error {
	host, _, tls, err := parseHostPort(c.ExtAuthzUpstream)
	if err != nil {
		return fmt.Errorf("invalid egress_proxy.ext_authz_upstream: %w", err)
	}
	if !tls && !isLoopbackHost(host) {
		return fmt.Errorf("egress_proxy.ext_authz_upstream requires HTTPS except on loopback")
	}
	if req.EnableIAP || c.IdentityHeader != "" {
		return fmt.Errorf("egress_proxy.ext_authz_upstream cannot be combined with enable_iap or identity_header")
	}
	if len(c.MetadataNamespaces) > 0 && !slices.Equal(c.MetadataNamespaces, []string{egressAuthzNamespace}) {
		return fmt.Errorf("egress_proxy.ext_authz_upstream only accepts %s metadata", egressAuthzNamespace)
	}
	baic := regexp.MustCompile(`^businessaicode(\.[a-z0-9-]+\.rep)?\.googleapis\.com$`)
	for _, h := range c.GovernedHosts {
		if !baic.MatchString(h) {
			return fmt.Errorf("egress_proxy.ext_authz_upstream requires explicit governed_hosts containing only Business AI Code endpoints")
		}
	}
	for _, h := range c.ExemptAuthHosts {
		if !slices.Contains(DefaultExemptAuthHosts(), h) {
			return fmt.Errorf("egress_proxy.ext_authz_upstream supports only the standard exempt_auth_hosts")
		}
	}
	if len(c.UpstreamOverrides) != 0 {
		return fmt.Errorf("egress_proxy.ext_authz_upstream cannot be combined with upstream_overrides")
	}
	return nil
}

func validateEgressModeAndUpstream(req Request, upstream string) error {
	if req.ExternalProcessing != nil {
		return fmt.Errorf("egress_proxy and external_processing are mutually exclusive")
	}
	if req.Mode != ModeStandalone && req.Mode != ModeDockerSidecar {
		return fmt.Errorf("egress_proxy needs standalone or docker-compose mode; Envoy Gateway egress extensions must be configured separately")
	}
	if req.AuthzMode != "none" {
		return fmt.Errorf("egress_proxy requires authz_mode=none (HTTP ext_authz forwards provider credentials and does not populate ext_proc dynamic metadata; use enable_iap or a gRPC ext_authz filter)")
	}
	host, _, tls, err := parseHostPort(upstream)
	if err != nil {
		return fmt.Errorf("invalid egress_proxy.ext_proc_upstream: %w", err)
	}
	if !tls && !isLoopbackHost(host) {
		return fmt.Errorf("egress_proxy.ext_proc_upstream requires HTTPS except on loopback")
	}
	return nil
}

func applyEgressNumericDefaults(c *EgressProxy) error {
	if c.TimeoutMS == 0 {
		c.TimeoutMS = defaultEgressTimeoutMS
	}
	if c.TimeoutMS < 1 || c.TimeoutMS > 30000 {
		return fmt.Errorf("egress_proxy.timeout_ms must be 1..30000")
	}
	if c.MaxRequestBodyBytes == 0 {
		c.MaxRequestBodyBytes = defaultEgressMaxRequestBodyBytes
	}
	if c.MaxRequestBodyBytes < 1024 || c.MaxRequestBodyBytes > 64<<20 {
		return fmt.Errorf("egress_proxy.max_request_body_bytes must be 1024..67108864")
	}
	if c.StreamIdleTimeoutSeconds == 0 {
		c.StreamIdleTimeoutSeconds = defaultEgressStreamIdleSeconds
	}
	if c.StreamIdleTimeoutSeconds < minEgressStreamIdleSeconds || c.StreamIdleTimeoutSeconds > maxEgressStreamIdleSeconds {
		return fmt.Errorf("egress_proxy.stream_idle_timeout_seconds must be %d..%d", minEgressStreamIdleSeconds, maxEgressStreamIdleSeconds)
	}
	return nil
}

func normalizeEgressHostSets(rawExempt, rawGoverned []string) ([]string, []string, error) {
	if len(rawExempt) == 0 {
		rawExempt = DefaultExemptAuthHosts()
	}
	if len(rawGoverned) == 0 {
		rawGoverned = DefaultGovernedEgressHosts()
	}
	exempt, err := normalizeHostList("exempt_auth_hosts", rawExempt)
	if err != nil {
		return nil, nil, err
	}
	governed, err := normalizeHostList("governed_hosts", rawGoverned)
	if err != nil {
		return nil, nil, err
	}
	governedSet := make(map[string]bool, len(governed))
	for _, h := range governed {
		governedSet[h] = true
	}
	for _, h := range exempt {
		if governedSet[h] {
			return nil, nil, fmt.Errorf("host %s cannot be both exempt and governed", h)
		}
	}
	return exempt, governed, nil
}

func normalizeHostList(field string, raw []string) ([]string, error) {
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		host, err := validateEgressHostname(item)
		if err != nil {
			return nil, fmt.Errorf("invalid egress_proxy.%s entry %q: %w", field, item, err)
		}
		if seen[host] {
			continue
		}
		seen[host] = true
		out = append(out, host)
	}
	slices.Sort(out)
	return out, nil
}

func validateEgressHostname(raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("hostname must not be empty")
	}
	if strings.HasSuffix(raw, ".") || !validDNSName(raw) {
		return "", fmt.Errorf("must be a bare DNS hostname without schemes, ports, wildcards, or underscores")
	}
	host := strings.ToLower(raw)
	if !hasAlphabeticFinalLabel(host) {
		return "", fmt.Errorf("must be a DNS hostname with an alphabetic final label")
	}
	return host, nil
}

func normalizeUpstreamOverrides(raw map[string]string, exempt, governed []string) (map[string]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	allowed := make(map[string]bool, len(exempt)+len(governed))
	for _, h := range exempt {
		allowed[h] = true
	}
	for _, h := range governed {
		allowed[h] = true
	}
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	out := make(map[string]string, len(raw))
	for _, rawKey := range keys {
		key := strings.ToLower(rawKey)
		if !allowed[key] {
			return nil, fmt.Errorf("egress_proxy.upstream_overrides host %q must appear in exempt_auth_hosts or governed_hosts", rawKey)
		}
		if _, dup := out[key]; dup {
			return nil, fmt.Errorf("duplicate egress_proxy.upstream_overrides host %q", key)
		}
		origin := raw[rawKey]
		host, _, tls, err := parseHostPort(origin)
		if err != nil {
			return nil, fmt.Errorf("invalid egress_proxy.upstream_overrides[%q]: %w", key, err)
		}
		if !tls && !isLoopbackHost(host) {
			return nil, fmt.Errorf("egress_proxy.upstream_overrides[%q] requires HTTPS except on loopback", key)
		}
		out[key] = origin
	}
	return out, nil
}

func normalizeEgressIdentityHeader(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	if strings.ContainsAny(raw, "\r\n\x00") {
		return "", fmt.Errorf("egress_proxy.identity_header must not contain control characters")
	}
	hdr := strings.ToLower(strings.TrimSpace(raw))
	if hdr == "" {
		return "", fmt.Errorf("egress_proxy.identity_header must not be empty")
	}
	if strings.HasPrefix(hdr, ":") {
		return "", fmt.Errorf("egress_proxy.identity_header must not start with ':'")
	}
	if len(hdr) > maxEgressIdentityHeaderBytes {
		return "", fmt.Errorf("egress_proxy.identity_header exceeds %d bytes", maxEgressIdentityHeaderBytes)
	}
	for i := 0; i < len(hdr); i++ {
		if !isHeaderTokenChar(hdr[i]) {
			return "", fmt.Errorf("egress_proxy.identity_header contains invalid header character %q", hdr[i])
		}
	}
	switch hdr {
	case "authorization", "proxy-authorization", "x-api-key", "x-goog-api-key", "api-key",
		"cookie", "set-cookie", "host", "content-length", "transfer-encoding",
		"x-aiplex-process-assertion", "x-aiplex-destination-query-sha256":
		return "", fmt.Errorf("egress_proxy.identity_header %q cannot be a credential, cookie, or framing header", hdr)
	}
	return hdr, nil
}

func isHeaderTokenChar(b byte) bool {
	if (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') {
		return true
	}
	switch b {
	case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
		return true
	default:
		return false
	}
}

func normalizeEgressMetadataNamespaces(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return defaultEgressMetadataNamespaces(), nil
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, ns := range raw {
		if !validASCIIIdentifier(ns, maxEgressMetadataNamespaceBytes) {
			return nil, fmt.Errorf("invalid egress_proxy.metadata_namespaces entry %q: must be a non-empty printable ASCII string", ns)
		}
		if seen[ns] {
			continue
		}
		seen[ns] = true
		out = append(out, ns)
	}
	return out, nil
}

func validASCIIIdentifier(s string, maxLen int) bool {
	if s == "" || len(s) > maxLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b <= 0x20 || b >= 0x7f || b == '"' || b == '\\' {
			return false
		}
	}
	return true
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func egressClusterName(host string) string {
	return "egress_" + strings.ReplaceAll(host, ".", "_")
}

func egressVHostSuffix(host string) string {
	return strings.ReplaceAll(host, ".", "_")
}

func renderEgressProxyBootstrap(req Request) string {
	cfg := *req.EgressProxy
	var b strings.Builder
	_, _ = fmt.Fprintf(&b, "# AIPlex EnvoyLite egress forward-proxy bootstrap (%s)\n", req.Name)
	_, _ = fmt.Fprintf(&b, "admin:\n  address:\n    socket_address:\n      address: 127.0.0.1\n      port_value: %d\n\n", req.AdminPort)
	b.WriteString("static_resources:\n  listeners:\n    - name: aiplex_egress\n      address:\n        socket_address:\n          address: 0.0.0.0\n")
	_, _ = fmt.Fprintf(&b, "          port_value: %d\n", req.ListenPort)
	_, _ = fmt.Fprintf(&b, "      per_connection_buffer_limit_bytes: %d\n", cfg.MaxRequestBodyBytes)
	b.WriteString("      filter_chains:\n        - filters:\n            - name: envoy.filters.network.http_connection_manager\n              typed_config:\n")
	b.WriteString("                \"@type\": type.googleapis.com/envoy.extensions.filters.network.http_connection_manager.v3.HttpConnectionManager\n")
	b.WriteString("                stat_prefix: aiplex_egress\n                use_remote_address: true\n                normalize_path: true\n                merge_slashes: true\n")
	_, _ = fmt.Fprintf(&b, "                path_with_escaped_slashes_action: REJECT_REQUEST\n                stream_idle_timeout: %ds\n", cfg.StreamIdleTimeoutSeconds)
	writeAccessLogConfig(&b)
	writeEgressVirtualHosts(&b, req, cfg)
	writeEgressHTTPFilters(&b, req, cfg)
	if cfg.DownstreamMTLS {
		// The only filter chain requires an authenticated client. No raw
		// downstream socket remains if a certificate or CA is missing.
		b.WriteString(`          transport_socket:
            name: envoy.transport_sockets.tls
            typed_config:
              "@type": type.googleapis.com/envoy.extensions.transport_sockets.tls.v3.DownstreamTlsContext
              require_client_certificate: true
              common_tls_context:
                tls_params:
                  tls_minimum_protocol_version: TLSv1_2
                tls_certificates:
                  - certificate_chain: {filename: /etc/envoy/mtls/tls.crt}
                    private_key: {filename: /etc/envoy/mtls/tls.key}
                validation_context:
                  trusted_ca: {filename: /etc/envoy/mtls/ca.crt}
`)
	}
	writeEgressClusters(&b, req, cfg)
	return b.String()
}

func writeEgressVirtualHosts(b *strings.Builder, req Request, cfg EgressProxy) {
	b.WriteString("                route_config:\n                  name: aiplex_egress_routes\n                  virtual_hosts:\n")
	for _, host := range cfg.ExemptAuthHosts {
		writeExemptAuthVirtualHost(b, req, host)
	}
	for _, host := range cfg.GovernedHosts {
		writeGovernedEgressVirtualHost(b, cfg, host)
	}
	writeEgressCatchAllVirtualHost(b, cfg)
}

func writeExemptAuthVirtualHost(b *strings.Builder, req Request, host string) {
	_, _ = fmt.Fprintf(b, "                    - name: exempt_%s\n                      domains: [%q, %q]\n", egressVHostSuffix(host), host, host+":*")
	writeEgressHeaderStripList(b, "")
	b.WriteString("                      routes:\n")
	_, _ = fmt.Fprintf(b, "                        - match: { prefix: \"/\" }\n                          route: { cluster: %s, timeout: 30s }\n", egressClusterName(host))
	b.WriteString("                          typed_per_filter_config:\n")
	writeDisabledProcessor(b)
	if req.EgressProxy.ExtAuthzUpstream != "" {
		writeDisabledAuthz(b)
	}
	if req.EnableIAP {
		b.WriteString("                            envoy.filters.http.jwt_authn:\n                              \"@type\": type.googleapis.com/envoy.extensions.filters.http.jwt_authn.v3.PerRouteConfig\n                              disabled: true\n")
	}
}

func writeGovernedEgressVirtualHost(b *strings.Builder, cfg EgressProxy, host string) {
	_, _ = fmt.Fprintf(b, "                    - name: governed_%s\n                      domains: [%q, %q]\n", egressVHostSuffix(host), host, host+":*")
	writeEgressHeaderStripList(b, cfg.IdentityHeader)
	b.WriteString("                      response_headers_to_add:\n                        - header:\n                            key: X-Accel-Buffering\n                            value: \"no\"\n                          append_action: OVERWRITE_IF_EXISTS_OR_ADD\n")
	b.WriteString("                      routes:\n")
	_, _ = fmt.Fprintf(b, "                        - match: { prefix: \"/\" }\n                          route: { cluster: %s, timeout: 0s, idle_timeout: %ds }\n", egressClusterName(host), cfg.StreamIdleTimeoutSeconds)
}

func writeEgressCatchAllVirtualHost(b *strings.Builder, cfg EgressProxy) {
	b.WriteString("                    - name: deny_unknown_egress\n                      domains: [\"*\"]\n                      routes:\n")
	b.WriteString("                        - match: { prefix: \"/\" }\n                          direct_response:\n                            status: 403\n                            body: { inline_string: \"Outbound host is not permitted by EnvoyLite egress policy\" }\n")
	b.WriteString("                          typed_per_filter_config:\n")
	writeDisabledProcessor(b)
	if cfg.ExtAuthzUpstream != "" {
		writeDisabledAuthz(b)
	}
}

func writeEgressHeaderStripList(b *strings.Builder, identityHeader string) {
	b.WriteString("                      request_headers_to_remove:\n")
	for _, hdr := range egressStrippedIdentityHeaders {
		_, _ = fmt.Fprintf(b, "                        - %q\n", hdr)
	}
	if identityHeader != "" && !slices.Contains(egressStrippedIdentityHeaders, identityHeader) {
		_, _ = fmt.Fprintf(b, "                        - %q\n", identityHeader)
	}
}

func writeEgressHTTPFilters(b *strings.Builder, req Request, cfg EgressProxy) {
	b.WriteString("                http_filters:\n")
	if req.EnableIAP {
		writeEgressJWTAuthnFilter(b, req, cfg)
	}
	if cfg.ExtAuthzUpstream != "" {
		writeEgressExtAuthzFilter(b, cfg)
	}
	writeEgressExtProcFilter(b, cfg)
	b.WriteString("                  - name: envoy.filters.http.router\n                    typed_config:\n                      \"@type\": type.googleapis.com/envoy.extensions.filters.http.router.v3.Router\n\n")
}

func writeEgressJWTAuthnFilter(b *strings.Builder, req Request, cfg EgressProxy) {
	b.WriteString("                  - name: envoy.filters.http.jwt_authn\n                    typed_config:\n")
	b.WriteString("                      \"@type\": type.googleapis.com/envoy.extensions.filters.http.jwt_authn.v3.JwtAuthentication\n")
	b.WriteString("                      providers:\n                        google_iap:\n                          issuer: \"https://cloud.google.com/iap\"\n")
	_, _ = fmt.Fprintf(b, "                          audiences: [%q]\n", req.IAPAudience)
	b.WriteString("                          from_headers:\n                            - name: X-Goog-Iap-Jwt-Assertion\n")
	b.WriteString("                          forward: false\n                          payload_in_metadata: \"google_iap\"\n")
	b.WriteString("                          remote_jwks:\n                            http_uri:\n                              uri: \"https://www.gstatic.com/iap/verify/public_key-jwk\"\n                              cluster: google_iap_jwks\n                              timeout: 5s\n                            cache_duration: 300s\n")
	b.WriteString("                      rules:\n")
	for _, host := range cfg.ExemptAuthHosts {
		authorityRe := "^" + regexp.QuoteMeta(host) + "(:[0-9]+)?$"
		_, _ = fmt.Fprintf(b, "                        - match:\n                            prefix: \"/\"\n                            headers:\n                              - name: :authority\n                                string_match: { safe_regex: { regex: %q } }\n", authorityRe)
	}
	b.WriteString("                        - match: { prefix: \"/\" }\n                          requires: { provider_name: google_iap }\n")
}

func writeEgressExtAuthzFilter(b *strings.Builder, cfg EgressProxy) {
	_, _ = fmt.Fprintf(b, `                  - name: envoy.filters.http.ext_authz
                    typed_config:
                      "@type": type.googleapis.com/envoy.extensions.filters.http.ext_authz.v3.ExtAuthz
                      transport_api_version: V3
                      failure_mode_allow: false
                      validate_mutations: true
                      status_on_error: { code: ServiceUnavailable }
                      decoder_header_mutation_rules:
                        disallow_all: true
                        disallow_is_error: true
                      allowed_headers:
                        patterns:
                          - exact: authorization
                      grpc_service:
                        envoy_grpc:
                          cluster_name: aiplex_egress_ext_authz
                        timeout: %d.%03ds
`, cfg.TimeoutMS/1000, cfg.TimeoutMS%1000)
}

func writeEgressExtProcFilter(b *strings.Builder, cfg EgressProxy) {
	b.WriteString("                  - name: envoy.filters.http.ext_proc\n                    typed_config:\n")
	b.WriteString("                      \"@type\": type.googleapis.com/envoy.extensions.filters.http.ext_proc.v3.ExternalProcessor\n")
	b.WriteString("                      grpc_service:\n                        envoy_grpc:\n                          cluster_name: aiplex_egress_ext_proc\n                        timeout: 0s\n")
	_, _ = fmt.Fprintf(b, "                      message_timeout: %d.%03ds\n", cfg.TimeoutMS/1000, cfg.TimeoutMS%1000)
	b.WriteString("                      failure_mode_allow: false\n                      observability_mode: false\n                      allow_mode_override: false\n                      disable_clear_route_cache: true\n")
	b.WriteString("                      mutation_rules:\n                        disallow_system: true\n                        disallow_is_error: true\n")
	if cfg.ExtAuthzUpstream != "" {
		b.WriteString("                        disallow_expression: { regex: \"^(authorization|proxy-authorization)$\" }\n")
	}
	writeEgressMetadataOptions(b, cfg.MetadataNamespaces)
	writeEgressForwardRules(b, cfg.IdentityHeader)
	b.WriteString("                      processing_mode:\n                        request_header_mode: SEND\n                        request_body_mode: BUFFERED\n                        request_trailer_mode: SKIP\n                        response_header_mode: SEND\n                        response_body_mode: STREAMED\n                        response_trailer_mode: SKIP\n")
}

func writeEgressMetadataOptions(b *strings.Builder, namespaces []string) {
	b.WriteString("                      metadata_options:\n                        forwarding_namespaces:\n                          untyped:\n")
	for _, ns := range namespaces {
		_, _ = fmt.Fprintf(b, "                            - %q\n", ns)
	}
	b.WriteString("                        receiving_namespaces:\n                          untyped:\n")
	for _, ns := range namespaces {
		_, _ = fmt.Fprintf(b, "                            - %q\n", ns)
	}
}

func writeEgressForwardRules(b *strings.Builder, identityHeader string) {
	b.WriteString("                      forward_rules:\n                        allowed_headers:\n                          patterns:\n")
	for _, hdr := range egressForwardedHeaders {
		_, _ = fmt.Fprintf(b, "                            - exact: %q\n", hdr)
	}
	if identityHeader != "" && !slices.Contains(egressForwardedHeaders, identityHeader) {
		_, _ = fmt.Fprintf(b, "                            - exact: %q\n", identityHeader)
	}
}

func writeEgressClusters(b *strings.Builder, req Request, cfg EgressProxy) {
	b.WriteString("  clusters:\n")
	writeEgressGRPCCluster(b, "aiplex_egress_ext_proc", cfg.ExtProcUpstream)
	if cfg.ExtAuthzUpstream != "" {
		writeEgressGRPCCluster(b, "aiplex_egress_ext_authz", cfg.ExtAuthzUpstream)
	}
	if req.EnableIAP {
		writeEgressCluster(b, "google_iap_jwks", "www.gstatic.com", 443, true)
	}
	for _, host := range cfg.ExemptAuthHosts {
		writeEgressHostCluster(b, cfg, host)
	}
	for _, host := range cfg.GovernedHosts {
		writeEgressHostCluster(b, cfg, host)
	}
}

func writeEgressGRPCCluster(b *strings.Builder, name, origin string) {
	epHost, epPort, epTLS, _ := parseHostPort(origin)
	writeEgressCluster(b, name, epHost, epPort, epTLS)
	b.WriteString("      typed_extension_protocol_options:\n        envoy.extensions.upstreams.http.v3.HttpProtocolOptions:\n          \"@type\": type.googleapis.com/envoy.extensions.upstreams.http.v3.HttpProtocolOptions\n          explicit_http_config:\n            http2_protocol_options: {}\n")
}

func writeEgressHostCluster(b *strings.Builder, cfg EgressProxy, host string) {
	targetHost, targetPort, targetTLS := host, 443, true
	if override, ok := cfg.UpstreamOverrides[host]; ok {
		targetHost, targetPort, targetTLS, _ = parseHostPort(override)
	}
	writeEgressCluster(b, egressClusterName(host), targetHost, targetPort, targetTLS)
}

func writeEgressCluster(b *strings.Builder, name, host string, port int, tls bool) {
	_, _ = fmt.Fprintf(b, "    - name: %s\n      type: LOGICAL_DNS\n      connect_timeout: 5s\n      lb_policy: ROUND_ROBIN\n", name)
	b.WriteString("      circuit_breakers:\n        thresholds:\n          - max_connections: 1024\n            max_pending_requests: 1024\n            max_requests: 2048\n")
	_, _ = fmt.Fprintf(b, "      load_assignment:\n        cluster_name: %s\n        endpoints:\n          - lb_endpoints:\n              - endpoint:\n                  address:\n                    socket_address:\n", name)
	_, _ = fmt.Fprintf(b, "                      address: %q\n                      port_value: %d\n", host, port)
	if tls {
		b.WriteString("      transport_socket:\n        name: envoy.transport_sockets.tls\n        typed_config:\n")
		b.WriteString("          \"@type\": type.googleapis.com/envoy.extensions.transport_sockets.tls.v3.UpstreamTlsContext\n")
		if net.ParseIP(host) == nil {
			_, _ = fmt.Fprintf(b, "          sni: %q\n", host)
		}
		b.WriteString("          common_tls_context:\n            validation_context:\n              trusted_ca:\n                filename: /etc/ssl/certs/ca-certificates.crt\n              match_typed_subject_alt_names:\n")
		sanType := "DNS"
		if net.ParseIP(host) != nil {
			sanType = "IP_ADDRESS"
		}
		_, _ = fmt.Fprintf(b, "                - san_type: %s\n                  matcher: { exact: %q }\n", sanType, host)
	}
}

func renderEgressDockerCompose(req Request) string {
	var b strings.Builder
	b.WriteString("# AIPlex EnvoyLite egress forward-proxy single-VM / local stack (zero Kubernetes required)\n")
	b.WriteString("services:\n  envoy:\n    image: envoyproxy/envoy:v1.34-latest\n    command: [\"-c\", \"/etc/envoy/envoy.yaml\", \"--service-cluster\", \"aiplex-egress\"]\n    ports:\n")
	_, _ = fmt.Fprintf(&b, "      - \"%d:%d\"\n      - \"127.0.0.1:%d:%d\"\n", req.ListenPort, req.ListenPort, req.AdminPort, req.AdminPort)
	b.WriteString("    volumes:\n      - ./envoy.yaml:/etc/envoy/envoy.yaml:ro\n    depends_on:\n      - aiplex-egress-extproc\n")
	writeComposeExtProcService(&b, req)
	writeComposeAPIService(&b, req)
	b.WriteString("\nvolumes:\n  aiplex-data:\n")
	return b.String()
}

func writeComposeExtProcService(b *strings.Builder, req Request) {
	_, extProcPort, _, _ := parseHostPort(req.EgressProxy.ExtProcUpstream)
	healthPort := 9444
	if extProcPort == 9444 {
		healthPort = 9445
	}
	timeoutDur := (time.Duration(req.EgressProxy.TimeoutMS) * time.Millisecond).String()
	b.WriteString("\n  aiplex-egress-extproc:\n    image: ghcr.io/vamsiramakrishnan/aiplex-egress-extproc:latest\n    environment:\n")
	_, _ = fmt.Fprintf(b, "      AIPLEX_EGRESS_AIPLEX_URL: %q\n", req.AIPlexUpstream)
	_, _ = fmt.Fprintf(b, "      AIPLEX_EGRESS_LISTEN_ADDR: %q\n", fmt.Sprintf("0.0.0.0:%d", extProcPort))
	_, _ = fmt.Fprintf(b, "      AIPLEX_EGRESS_HEALTH_ADDR: %q\n", fmt.Sprintf("0.0.0.0:%d", healthPort))
	_, _ = fmt.Fprintf(b, "      AIPLEX_EGRESS_PROXY_ID: %q\n", req.Name)
	_, _ = fmt.Fprintf(b, "      AIPLEX_EGRESS_METADATA_NAMESPACES: %q\n", strings.Join(req.EgressProxy.MetadataNamespaces, ","))
	_, _ = fmt.Fprintf(b, "      AIPLEX_EGRESS_EXEMPT_AUTH_HOSTS: %q\n", strings.Join(req.EgressProxy.ExemptAuthHosts, ","))
	_, _ = fmt.Fprintf(b, "      AIPLEX_EGRESS_MAX_REQUEST_BODY_BYTES: %q\n", strconv.Itoa(req.EgressProxy.MaxRequestBodyBytes))
	_, _ = fmt.Fprintf(b, "      AIPLEX_EGRESS_EVALUATE_TIMEOUT: %q\n", timeoutDur)
	_, _ = fmt.Fprintf(b, "      AIPLEX_EGRESS_SETTLE_TIMEOUT: %q\n", timeoutDur)
	if req.EgressProxy.IdentityHeader != "" {
		_, _ = fmt.Fprintf(b, "      AIPLEX_EGRESS_IDENTITY_HEADER: %q\n", req.EgressProxy.IdentityHeader)
	}
	if req.AccessPointID != "" {
		_, _ = fmt.Fprintf(b, "      AIPLEX_EGRESS_ACCESS_POINT: %q\n", req.AccessPointID)
	}
	b.WriteString("      AIPLEX_EGRESS_LOG_LEVEL: \"info\"\n    depends_on:\n      - aiplex-api\n")
}

func writeComposeAPIService(b *strings.Builder, req Request) {
	b.WriteString("\n  aiplex-api:\n    image: ghcr.io/vamsiramakrishnan/aiplex-api:latest\n    environment:\n")
	b.WriteString("      AIPLEX_STORAGE_BACKEND: sqlite\n      AIPLEX_SQLITE_PATH: /data/aiplex.db\n      LOG_FORMAT: json\n")
	_, apiPort, _, _ := parseHostPort(req.AIPlexUpstream)
	_, _ = fmt.Fprintf(b, "      PORT: %q\n", strconv.Itoa(apiPort))
	if req.EnableIAP {
		_, _ = fmt.Fprintf(b, "      AIPLEX_IAP_ENABLED: \"true\"\n      AIPLEX_IAP_REQUIRED: \"true\"\n      AIPLEX_IAP_AUDIENCE: %q\n", req.IAPAudience)
	}
	if req.EnableOTLP {
		_, _ = fmt.Fprintf(b, "      OTEL_EXPORTER_OTLP_ENDPOINT: %q\n", req.OTLPEndpoint)
	}
	b.WriteString("    volumes:\n      - aiplex-data:/data\n")
}

func buildEgressProxyNotes(req Request) []string {
	notes := []string{
		"Egress forward-proxy mode enforces synchronous, fail-closed ext_proc inspection (failure_mode_allow: false, request_body_mode: BUFFERED, response_body_mode: STREAMED) on governed AI provider hosts and rejects unlisted hosts with HTTP 403.",
		"Configured exempt_auth_hosts bypass ext_proc and jwt_authn with zero payload inspection so OAuth/STS token exchanges pass untouched.",
		"Credential headers (authorization, x-api-key, x-goog-api-key, cookie, set-cookie) are never forwarded to ext_proc, and internal identity headers plus X-Goog-Iap-Jwt-Assertion are stripped before upstream dispatch.",
		"No secrets or tokens are embedded in generated Envoy or Compose manifests; mount TLS certificates and runtime tokens from your secret store.",
	}
	if req.EgressProxy.DownstreamMTLS {
		notes = append(notes, "Mount tls.crt, tls.key and a dedicated client CA ca.crt read-only under /etc/envoy/mtls. This listener requires a client certificate on every connection. Verify user identity independently.")
	}
	if req.EgressProxy.ExtAuthzUpstream != "" {
		notes = append(notes, "Governed Business AI Code requests disclose Authorization to the configured gRPC ext_authz identity service. It must verify the caller and return AIPlex credentials only in dynamic metadata. Exempt auth hosts skip this check.")
	} else if !req.EnableIAP {
		notes = append(notes, "Edge jwt_authn is disabled (authz_mode: none); supply identity_header or deploy behind an authenticated gRPC ext_authz boundary populating dynamic metadata so aiplex-egress-extproc fails closed on verified identity.")
	} else {
		notes = append(notes, "Edge Cloud IAP verification runs before ext_proc, forwards configured dynamic metadata namespaces to the processor, and strips X-Goog-Iap-Jwt-Assertion before upstream dispatch.")
	}
	return notes
}
