package envoylite

import (
	"fmt"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	bootstrapv3 "github.com/envoyproxy/go-control-plane/envoy/config/bootstrap/v3"
	clusterv3 "github.com/envoyproxy/go-control-plane/envoy/config/cluster/v3"
	mutationrulesv3 "github.com/envoyproxy/go-control-plane/envoy/config/common/mutation_rules/v3"
	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	listenerv3 "github.com/envoyproxy/go-control-plane/envoy/config/listener/v3"
	routev3 "github.com/envoyproxy/go-control-plane/envoy/config/route/v3"
	authzv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/ext_authz/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/ext_proc/v3"
	jwtauthnv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/jwt_authn/v3"
	hcmv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/network/http_connection_manager/v3"
	tlsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/transport_sockets/tls/v3"
	matcherv3 "github.com/envoyproxy/go-control-plane/envoy/type/matcher/v3"
	typev3 "github.com/envoyproxy/go-control-plane/envoy/type/v3"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/wrapperspb"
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

func renderEgressProxyBootstrap(req Request) (string, error) {
	cfg := *req.EgressProxy
	chain := &listenerv3.FilterChain{Filters: []*listenerv3.Filter{{
		Name:       filterHCM,
		ConfigType: &listenerv3.Filter_TypedConfig{TypedConfig: typedConfig(egressHCM(req, cfg))},
	}}}
	if cfg.DownstreamMTLS {
		// The only filter chain requires an authenticated client. No raw
		// downstream socket remains if a certificate or CA is missing.
		chain.TransportSocket = &corev3.TransportSocket{Name: transportTLS, ConfigType: &corev3.TransportSocket_TypedConfig{TypedConfig: typedConfig(downstreamMTLS())}}
	}
	b := &bootstrapv3.Bootstrap{
		Admin:           &bootstrapv3.Admin{Address: socketAddress("127.0.0.1", req.AdminPort)},
		OverloadManager: overloadManager(req.Limits),
		StaticResources: &bootstrapv3.Bootstrap_StaticResources{
			Listeners: []*listenerv3.Listener{{
				Name:                          "aiplex_egress",
				Address:                       socketAddress("0.0.0.0", req.ListenPort),
				PerConnectionBufferLimitBytes: wrapperspb.UInt32(connectionBufferBytes),
				FilterChains:                  []*listenerv3.FilterChain{chain},
			}},
			Clusters: egressClusters(req, cfg),
		},
	}
	return renderBootstrapYAML(fmt.Sprintf("# AIPlex EnvoyLite egress forward-proxy bootstrap (%s)", req.Name), b)
}

func downstreamMTLS() *tlsv3.DownstreamTlsContext {
	file := func(name string) *corev3.DataSource {
		return &corev3.DataSource{Specifier: &corev3.DataSource_Filename{Filename: "/etc/envoy/mtls/" + name}}
	}
	return &tlsv3.DownstreamTlsContext{
		RequireClientCertificate: wrapperspb.Bool(true),
		CommonTlsContext: &tlsv3.CommonTlsContext{
			TlsParams:       &tlsv3.TlsParameters{TlsMinimumProtocolVersion: tlsv3.TlsParameters_TLSv1_2},
			TlsCertificates: []*tlsv3.TlsCertificate{{CertificateChain: file("tls.crt"), PrivateKey: file("tls.key")}},
			ValidationContextType: &tlsv3.CommonTlsContext_ValidationContext{ValidationContext: &tlsv3.CertificateValidationContext{
				TrustedCa: file("ca.crt"),
			}},
		},
	}
}

func egressHCM(req Request, cfg EgressProxy) *hcmv3.HttpConnectionManager {
	vhosts := make([]*routev3.VirtualHost, 0, len(cfg.ExemptAuthHosts)+len(cfg.GovernedHosts)+1)
	for _, host := range cfg.ExemptAuthHosts {
		vhosts = append(vhosts, exemptAuthVirtualHost(req, host))
	}
	for _, host := range cfg.GovernedHosts {
		vhosts = append(vhosts, governedEgressVirtualHost(cfg, host))
	}
	vhosts = append(vhosts, egressCatchAllVirtualHost(cfg))
	hcm := &hcmv3.HttpConnectionManager{
		StatPrefix:                   "aiplex_egress",
		UseRemoteAddress:             wrapperspb.Bool(true),
		NormalizePath:                wrapperspb.Bool(true),
		MergeSlashes:                 true,
		PathWithEscapedSlashesAction: hcmv3.HttpConnectionManager_REJECT_REQUEST,
		StreamIdleTimeout:            seconds(cfg.StreamIdleTimeoutSeconds),
		AccessLog:                    accessLog(),
		RouteSpecifier: &hcmv3.HttpConnectionManager_RouteConfig{RouteConfig: &routev3.RouteConfiguration{
			Name:         "aiplex_egress_routes",
			VirtualHosts: vhosts,
		}},
		HttpFilters: egressHTTPFilters(req, cfg),
	}
	hardenHCM(hcm)
	return hcm
}

func exemptAuthVirtualHost(req Request, host string) *routev3.VirtualHost {
	skip := map[string]*anypb.Any{filterExtProc: disabledProcessor()}
	if req.EgressProxy.ExtAuthzUpstream != "" {
		skip[filterExtAuthz] = disabledAuthz()
	}
	if req.EnableIAP {
		skip[filterJWTAuthn] = disabledJWT()
	}
	return &routev3.VirtualHost{
		Name:    "exempt_" + egressVHostSuffix(host),
		Domains: []string{host, host + ":*"},
		// The identity header carries the caller's AIPlex token. A client that
		// sends it on every request must not leak it to a token endpoint.
		RequestHeadersToRemove: egressHeaderStripList(req.EgressProxy.IdentityHeader),
		RetryPolicy:            safeRetryPolicy(),
		Routes: []*routev3.Route{{
			Match:                prefixMatch("/"),
			Action:               clusterRoute(egressClusterName(host), seconds(30)),
			TypedPerFilterConfig: skip,
		}},
	}
}

func governedEgressVirtualHost(cfg EgressProxy, host string) *routev3.VirtualHost {
	action := clusterRoute(egressClusterName(host), seconds(0))
	action.Route.IdleTimeout = seconds(cfg.StreamIdleTimeoutSeconds)
	return &routev3.VirtualHost{
		Name:                   "governed_" + egressVHostSuffix(host),
		Domains:                []string{host, host + ":*"},
		RequestHeadersToRemove: egressHeaderStripList(cfg.IdentityHeader),
		// ext_proc buffers the whole request; responses stream.
		RequestBodyBufferLimit: bodyBufferLimit(cfg.MaxRequestBodyBytes),
		RetryPolicy:            safeRetryPolicy(),
		ResponseHeadersToAdd: []*corev3.HeaderValueOption{{
			Header:       &corev3.HeaderValue{Key: "X-Accel-Buffering", Value: "no"},
			AppendAction: corev3.HeaderValueOption_OVERWRITE_IF_EXISTS_OR_ADD,
		}},
		Routes: []*routev3.Route{{Match: prefixMatch("/"), Action: action}},
	}
}

func egressCatchAllVirtualHost(cfg EgressProxy) *routev3.VirtualHost {
	skip := map[string]*anypb.Any{filterExtProc: disabledProcessor()}
	if cfg.ExtAuthzUpstream != "" {
		skip[filterExtAuthz] = disabledAuthz()
	}
	return &routev3.VirtualHost{
		Name:    "deny_unknown_egress",
		Domains: []string{"*"},
		Routes: []*routev3.Route{{
			Match:                prefixMatch("/"),
			Action:               directResponse(403, "Outbound host is not permitted by EnvoyLite egress policy"),
			TypedPerFilterConfig: skip,
		}},
	}
}

func egressHeaderStripList(identityHeader string) []string {
	out := slices.Clone(egressStrippedIdentityHeaders)
	if identityHeader != "" && !slices.Contains(out, identityHeader) {
		out = append(out, identityHeader)
	}
	return out
}

func egressHTTPFilters(req Request, cfg EgressProxy) []*hcmv3.HttpFilter {
	var filters []*hcmv3.HttpFilter
	if req.EnableIAP {
		filters = append(filters, httpFilter(filterJWTAuthn, egressJWTAuthn(req, cfg)))
	}
	if cfg.ExtAuthzUpstream != "" {
		filters = append(filters, httpFilter(filterExtAuthz, egressExtAuthz(cfg)))
	}
	filters = append(filters, httpFilter(filterExtProc, egressExtProc(cfg)))
	return append(filters, routerFilter())
}

func egressJWTAuthn(req Request, cfg EgressProxy) *jwtauthnv3.JwtAuthentication {
	auth := &jwtauthnv3.JwtAuthentication{Providers: map[string]*jwtauthnv3.JwtProvider{iapProvider: {
		Issuer:              iapIssuer,
		Audiences:           []string{req.IAPAudience},
		FromHeaders:         []*jwtauthnv3.JwtHeader{{Name: iapJWTHeader}},
		Forward:             false,
		PayloadInMetadata:   iapProvider,
		JwksSourceSpecifier: iapRemoteJWKS(),
	}}}
	for _, host := range cfg.ExemptAuthHosts {
		match := prefixMatch("/")
		match.Headers = []*routev3.HeaderMatcher{headerMatch(":authority", regexMatcher("^"+regexp.QuoteMeta(host)+"(:[0-9]+)?$"))}
		auth.Rules = append(auth.Rules, &jwtauthnv3.RequirementRule{Match: match})
	}
	auth.Rules = append(auth.Rules, &jwtauthnv3.RequirementRule{Match: prefixMatch("/"), RequirementType: requireIAP()})
	return auth
}

func egressExtAuthz(cfg EgressProxy) *authzv3.ExtAuthz {
	return &authzv3.ExtAuthz{
		TransportApiVersion: corev3.ApiVersion_V3,
		FailureModeAllow:    false,
		ValidateMutations:   true,
		StatusOnError:       &typev3.HttpStatus{Code: typev3.StatusCode_ServiceUnavailable},
		DecoderHeaderMutationRules: &mutationrulesv3.HeaderMutationRules{
			DisallowAll:     wrapperspb.Bool(true),
			DisallowIsError: wrapperspb.Bool(true),
		},
		AllowedHeaders: exactList("authorization"),
		Services:       &authzv3.ExtAuthz_GrpcService{GrpcService: envoyGRPC("aiplex_egress_ext_authz", millis(cfg.TimeoutMS))},
	}
}

func egressExtProc(cfg EgressProxy) *extprocv3.ExternalProcessor {
	rules := &mutationrulesv3.HeaderMutationRules{
		DisallowSystem:  wrapperspb.Bool(true),
		DisallowIsError: wrapperspb.Bool(true),
	}
	if cfg.ExtAuthzUpstream != "" {
		rules.DisallowExpression = &matcherv3.RegexMatcher{Regex: "^(authorization|proxy-authorization)$"}
	}
	forwarded := slices.Clone(egressForwardedHeaders)
	if cfg.IdentityHeader != "" && !slices.Contains(forwarded, cfg.IdentityHeader) {
		forwarded = append(forwarded, cfg.IdentityHeader)
	}
	return &extprocv3.ExternalProcessor{
		GrpcService:            envoyGRPC("aiplex_egress_ext_proc", seconds(0)),
		MessageTimeout:         millis(cfg.TimeoutMS),
		FailureModeAllow:       false,
		ObservabilityMode:      false,
		AllowModeOverride:      false,
		DisableClearRouteCache: true,
		MutationRules:          rules,
		MetadataOptions: &extprocv3.MetadataOptions{
			ForwardingNamespaces: &extprocv3.MetadataOptions_MetadataNamespaces{Untyped: slices.Clone(cfg.MetadataNamespaces)},
			ReceivingNamespaces:  &extprocv3.MetadataOptions_MetadataNamespaces{Untyped: slices.Clone(cfg.MetadataNamespaces)},
		},
		ForwardRules: &extprocv3.HeaderForwardingRules{AllowedHeaders: exactList(forwarded...)},
		ProcessingMode: &extprocv3.ProcessingMode{
			RequestHeaderMode:   extprocv3.ProcessingMode_SEND,
			RequestBodyMode:     extprocv3.ProcessingMode_BUFFERED,
			RequestTrailerMode:  extprocv3.ProcessingMode_SKIP,
			ResponseHeaderMode:  extprocv3.ProcessingMode_SEND,
			ResponseBodyMode:    extprocv3.ProcessingMode_STREAMED,
			ResponseTrailerMode: extprocv3.ProcessingMode_SKIP,
		},
	}
}

func egressClusters(req Request, cfg EgressProxy) []*clusterv3.Cluster {
	grpcCluster := func(name, origin string) *clusterv3.Cluster {
		host, port, tls, _ := parseHostPort(origin)
		return upstreamCluster(name, host, port, tls, true)
	}
	clusters := []*clusterv3.Cluster{grpcCluster("aiplex_egress_ext_proc", cfg.ExtProcUpstream)}
	if cfg.ExtAuthzUpstream != "" {
		clusters = append(clusters, grpcCluster("aiplex_egress_ext_authz", cfg.ExtAuthzUpstream))
	}
	if req.EnableIAP {
		clusters = append(clusters, upstreamCluster(iapJWKSCluster, "www.gstatic.com", 443, true, false))
	}
	for _, host := range append(slices.Clone(cfg.ExemptAuthHosts), cfg.GovernedHosts...) {
		targetHost, targetPort, targetTLS := host, 443, true
		if override, ok := cfg.UpstreamOverrides[host]; ok {
			targetHost, targetPort, targetTLS, _ = parseHostPort(override)
		}
		clusters = append(clusters, upstreamCluster(egressClusterName(host), targetHost, targetPort, targetTLS, false))
	}
	return clusters
}

func renderEgressDockerCompose(req Request) string {
	var b strings.Builder
	b.WriteString("# AIPlex EnvoyLite egress forward-proxy single-VM / local stack (zero Kubernetes required)\n")
	_, _ = fmt.Fprintf(&b, "services:\n  envoy:\n    image: %s\n    command: [\"-c\", \"/etc/envoy/envoy.yaml\", \"--service-cluster\", \"aiplex-egress\"]\n    ports:\n", EnvoyImage)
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
