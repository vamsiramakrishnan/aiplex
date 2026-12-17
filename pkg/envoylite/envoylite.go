// Package envoylite renders lightweight, zero-Kubernetes Envoy proxy bootstrap
// configurations, Docker Compose sidecar stacks, and Envoy Gateway manifests
// wired to AIPlex's fail-closed authorization, IAP/WIF headers, streaming-safe
// SSE/WebSocket timeouts, and OpenTelemetry tracing.
package envoylite

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	ModeStandalone    = "standalone"
	ModeDockerSidecar = "docker-compose"
	ModeEnvoyGateway  = "envoy-gateway"
)

var idRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// Request configures an EnvoyLite deployment bundle.
type Request struct {
	Name             string `json:"name"`
	Mode             string `json:"mode"`
	ListenPort       int    `json:"listen_port,omitempty"`
	AdminPort        int    `json:"admin_port,omitempty"`
	AIPlexUpstream   string `json:"aiplex_upstream"`
	AuthzMode        string `json:"authz_mode,omitempty"` // "aiplex-authz" (Rust sidecar) | "aiplex-api" (/internal/envoy/authorize) | "none"
	AuthzUpstream    string `json:"authz_upstream,omitempty"`
	EnableIAP        bool   `json:"enable_iap"`
	IAPAudience      string `json:"iap_audience,omitempty"`
	EnableOTLP       bool   `json:"enable_otlp"`
	OTLPEndpoint     string `json:"otlp_endpoint,omitempty"`
	AccessPointID    string `json:"access_point_id,omitempty"`
	Namespace        string `json:"namespace,omitempty"`
	GatewayClassName string `json:"gateway_class_name,omitempty"`
	// RequireAccessPoint exposes only access-point execution and exact health
	// paths. Also enable AIPLEX_REQUIRE_ACCESS_POINT on the API: an edge route
	// restriction alone cannot protect a directly reachable backend.
	RequireAccessPoint bool `json:"require_access_point,omitempty"`
	// AllowEgressCallout exposes /api/v1/egress/ alongside access points when
	// RequireAccessPoint is true in standalone or docker-compose mode, keeping
	// operator and other APIs unreachable at the edge.
	AllowEgressCallout bool `json:"allow_egress_callout,omitempty"`
	// BrowserOrigins enables explicit CORS enforcement and OPTIONS preflight
	// handling for exact canonical origins (https://host[:port], or loopback
	// http://localhost[:port] / http://127.0.0.1[:port] / http://[::1][:port]).
	BrowserOrigins []string `json:"browser_origins,omitempty"`
	// ExternalProcessing calls an operator-managed Envoy gRPC processor. This
	// is not a Model Armor REST endpoint or a deployment of the processor.
	ExternalProcessing *ExternalProcessing `json:"external_processing,omitempty"`
	// EgressProxy configures an additive forward-proxy topology preset that
	// inspects governed outbound AI provider calls via ext_proc while
	// bypassing auth/token endpoints without payload inspection.
	EgressProxy *EgressProxy `json:"egress_proxy,omitempty"`
}

// Artifact is one generated configuration file.
type Artifact struct {
	Path        string `json:"path"`
	Format      string `json:"format"`
	Description string `json:"description"`
	Content     string `json:"content"`
}

// Bundle is the complete reviewable EnvoyLite deployment bundle.
type Bundle struct {
	Name      string     `json:"name"`
	Mode      string     `json:"mode"`
	Artifacts []Artifact `json:"artifacts"`
	Notes     []string   `json:"notes"`
}

// Render validates req and emits complete EnvoyLite artifacts.
func Render(req Request) (Bundle, error) {
	if err := normalizeBaseRequest(&req); err != nil {
		return Bundle{}, err
	}
	upHost, upPort, upTLS, authzHost, authzPort, authzTLS, err := normalizeUpstreamsAndAuth(&req)
	if err != nil {
		return Bundle{}, err
	}
	if err := normalizeRequestPolicies(&req); err != nil {
		return Bundle{}, err
	}
	if req.EgressProxy != nil {
		return renderEgressProxyBundle(req), nil
	}
	bundle := Bundle{
		Name:  req.Name,
		Mode:  req.Mode,
		Notes: buildIngressNotes(req),
	}
	envoyYAML := renderEnvoyBootstrap(req, upHost, upPort, upTLS, authzHost, authzPort, authzTLS)
	bundle.Artifacts = append(bundle.Artifacts, Artifact{
		Path:        "envoy.yaml",
		Format:      "yaml",
		Description: "Hardened standalone/sidecar Envoy v3 static bootstrap fronting AIPlex access points and APIs.",
		Content:     envoyYAML,
	})
	if req.Mode == ModeDockerSidecar {
		bundle.Artifacts = append(bundle.Artifacts, Artifact{
			Path:        "docker-compose.envoylite.yaml",
			Format:      "yaml",
			Description: "Single-VM / local EnvoyLite stack running Envoy + aiplex-api (+ optional aiplex-authz) with zero Kubernetes overhead.",
			Content:     renderDockerCompose(req),
		})
	}
	if req.Mode == ModeEnvoyGateway {
		bundle.Artifacts = append(bundle.Artifacts, Artifact{
			Path:        "envoy-gateway-aiplex.yaml",
			Format:      "yaml",
			Description: "Kubernetes Gateway API + Envoy Gateway SecurityPolicy wired to HTTP ext_authz and x-jwt-sub rate limiting.",
			Content:     renderEnvoyGatewayManifest(req),
		})
	}
	return bundle, nil
}

func normalizeBaseRequest(req *Request) error {
	if req.Name == "" {
		req.Name = "aiplex-edge"
	}
	if !idRe.MatchString(req.Name) {
		return fmt.Errorf("invalid envoylite name %q", req.Name)
	}
	if req.Mode == "" {
		req.Mode = ModeStandalone
	}
	switch req.Mode {
	case ModeStandalone, ModeDockerSidecar, ModeEnvoyGateway:
	default:
		return fmt.Errorf("mode must be one of %s, %s, %s", ModeStandalone, ModeDockerSidecar, ModeEnvoyGateway)
	}
	if req.ListenPort == 0 {
		req.ListenPort = 10000
	}
	if req.ListenPort < 1 || req.ListenPort > 65535 {
		return fmt.Errorf("listen_port must be 1..65535")
	}
	if req.AdminPort == 0 {
		req.AdminPort = 9901
	}
	if req.AdminPort < 1 || req.AdminPort > 65535 {
		return fmt.Errorf("admin_port must be 1..65535")
	}
	if req.OTLPEndpoint == "" {
		req.OTLPEndpoint = "http://127.0.0.1:4318"
	}
	if req.Namespace == "" {
		req.Namespace = "aiplex-system"
	}
	if req.GatewayClassName == "" {
		req.GatewayClassName = "eg"
	}
	if req.AccessPointID != "" && !idRe.MatchString(req.AccessPointID) {
		return fmt.Errorf("invalid access_point_id")
	}
	return nil
}

func normalizeUpstreamsAndAuth(req *Request) (upHost string, upPort int, upTLS bool, authzHost string, authzPort int, authzTLS bool, err error) {
	req.AIPlexUpstream = strings.TrimSpace(req.AIPlexUpstream)
	if req.AIPlexUpstream == "" {
		req.AIPlexUpstream = "http://127.0.0.1:8080"
		if req.Mode == ModeDockerSidecar {
			req.AIPlexUpstream = "http://aiplex-api:8080"
		}
	}
	upHost, upPort, upTLS, err = parseHostPort(req.AIPlexUpstream)
	if err != nil {
		return "", 0, false, "", 0, false, fmt.Errorf("invalid aiplex_upstream: %w", err)
	}
	if req.AuthzMode == "" {
		if req.EgressProxy != nil {
			req.AuthzMode = "none"
		} else {
			req.AuthzMode = "aiplex-authz"
		}
	}
	switch req.AuthzMode {
	case "aiplex-authz", "aiplex-api", "none":
	default:
		return "", 0, false, "", 0, false, fmt.Errorf("authz_mode must be aiplex-authz, aiplex-api, or none")
	}
	if req.AuthzUpstream == "" {
		if req.AuthzMode == "aiplex-api" {
			req.AuthzUpstream = req.AIPlexUpstream
		} else {
			req.AuthzUpstream = "http://127.0.0.1:9191"
			if req.Mode == ModeDockerSidecar {
				req.AuthzUpstream = "http://aiplex-authz:9191"
			}
		}
	}
	authzHost, authzPort, authzTLS, err = parseHostPort(req.AuthzUpstream)
	if err != nil {
		return "", 0, false, "", 0, false, fmt.Errorf("invalid authz_upstream: %w", err)
	}
	if req.EnableIAP && strings.TrimSpace(req.IAPAudience) == "" {
		return "", 0, false, "", 0, false, fmt.Errorf("iap_audience is required when enable_iap is true")
	}
	return upHost, upPort, upTLS, authzHost, authzPort, authzTLS, nil
}

func normalizeRequestPolicies(req *Request) error {
	if req.RequireAccessPoint && req.Mode == ModeEnvoyGateway {
		return fmt.Errorf("require_access_point needs standalone or docker-compose mode; configure restricted HTTPRoutes and AIPLEX_REQUIRE_ACCESS_POINT for Envoy Gateway")
	}
	if req.AllowEgressCallout && req.Mode == ModeEnvoyGateway {
		return fmt.Errorf("allow_egress_callout needs standalone or docker-compose mode; configure restricted HTTPRoutes for Envoy Gateway")
	}
	if len(req.BrowserOrigins) > 0 {
		if req.Mode == ModeEnvoyGateway {
			return fmt.Errorf("browser_origins needs standalone or docker-compose mode; configure CORS filters on HTTPRoutes for Envoy Gateway")
		}
		origins, err := normalizeBrowserOrigins(req.BrowserOrigins)
		if err != nil {
			return err
		}
		req.BrowserOrigins = origins
	}
	if req.ExternalProcessing != nil {
		cfg, err := req.ExternalProcessing.normalized(*req)
		if err != nil {
			return err
		}
		req.ExternalProcessing = &cfg
	}
	if req.EgressProxy != nil {
		cfg, err := req.EgressProxy.normalized(*req)
		if err != nil {
			return err
		}
		req.EgressProxy = &cfg
	}
	return nil
}

func buildIngressNotes(req Request) []string {
	notes := []string{
		"Model routes have no total route timeout. Content hooks or an external processor can still buffer or refuse streamed responses; X-Accel-Buffering does not override their policy.",
		"ext_authz is configured fail-closed (failure_mode_allow: false); an authz outage refuses traffic rather than admitting unverified callers.",
		"No secrets or tokens are embedded in generated Envoy manifests; mount TLS certificates and shared authz tokens from your secret store.",
	}
	if req.RequireAccessPoint {
		if req.AllowEgressCallout {
			notes = append(notes, "This ingress exposes only access-point paths, /api/v1/egress/, and GET/HEAD health probes. Enable AIPLEX_REQUIRE_ACCESS_POINT on the API, restrict direct backend ingress, and serve operator APIs on a separate protected ingress.")
		} else {
			notes = append(notes, "This ingress exposes only access-point paths and GET/HEAD health probes. Enable AIPLEX_REQUIRE_ACCESS_POINT on the API, restrict direct backend ingress, and serve operator APIs on a separate protected ingress.")
		}
	} else if req.AllowEgressCallout {
		notes = append(notes, "Explicit /api/v1/egress/ routing is enabled for proxy and managed browser callouts.")
	}
	if len(req.BrowserOrigins) > 0 {
		notes = append(notes, "Browser CORS policy restricts cross-origin access to the exact configured browser_origins with allow_credentials: false; only :method == OPTIONS preflight requests on exposed paths bypass jwt_authn, ext_authz, and ext_proc.")
	}
	if req.ExternalProcessing != nil {
		notes = append(notes, "External processing is synchronous and fail-closed. Deploy and qualify the gRPC processor separately; a Model Armor REST URL cannot be used as its upstream. WebSocket upgrades are disabled.")
		if req.ExternalProcessing.ResponseMode == ResponseBuffer {
			notes = append(notes, "External processing buffers complete requests and responses within the configured limit. Streaming responses are released only after inspection; this does not preserve Antigravity's immediate SSE delivery contract.")
		} else {
			notes = append(notes, "Response bodies explicitly pass through without external inspection. This profile does not establish response DLP coverage.")
		}
	}
	return notes
}

func renderEgressProxyBundle(req Request) Bundle {
	bundle := Bundle{
		Name:  req.Name,
		Mode:  req.Mode,
		Notes: buildEgressProxyNotes(req),
		Artifacts: []Artifact{
			{
				Path:        "envoy.yaml",
				Format:      "yaml",
				Description: "Hardened standalone/sidecar Envoy v3 egress forward-proxy bootstrap wired to aiplex-egress-extproc.",
				Content:     renderEgressProxyBootstrap(req),
			},
		},
	}
	if req.Mode == ModeDockerSidecar {
		bundle.Artifacts = append(bundle.Artifacts, Artifact{
			Path:        "docker-compose.envoylite.yaml",
			Format:      "yaml",
			Description: "Single-VM / local EnvoyLite egress stack running Envoy + aiplex-egress-extproc + aiplex-api with zero Kubernetes overhead.",
			Content:     renderEgressDockerCompose(req),
		})
	}
	return bundle
}

func parseHostPort(raw string) (host string, port int, tls bool, err error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") || strings.ContainsAny(raw, "\\\r\n\t ") {
		return "", 0, false, fmt.Errorf("must be an http(s) origin without credentials, path, query or fragment")
	}
	host = u.Hostname()
	if host == "" || (net.ParseIP(host) == nil && !validDNSName(host)) {
		return "", 0, false, fmt.Errorf("invalid upstream host")
	}
	tls = u.Scheme == "https"
	if p := u.Port(); p != "" {
		port, err = strconv.Atoi(p)
		if err != nil || port < 1 || port > 65535 {
			return "", 0, false, fmt.Errorf("invalid port %q", p)
		}
	} else if tls {
		port = 443
	} else {
		port = 80
	}
	if strings.HasSuffix(u.Host, ":") {
		return "", 0, false, fmt.Errorf("empty upstream port")
	}
	return host, port, tls, nil
}

func validDNSName(host string) bool {
	if len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(strings.TrimSuffix(host, "."), ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, ch := range label {
			if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-') {
				return false
			}
		}
	}
	return true
}

const maxBrowserOrigins = 64

func normalizeBrowserOrigins(raw []string) ([]string, error) {
	if len(raw) > maxBrowserOrigins {
		return nil, fmt.Errorf("browser_origins exceeds maximum of %d origins", maxBrowserOrigins)
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		origin, err := validateBrowserOrigin(item)
		if err != nil {
			return nil, fmt.Errorf("invalid browser_origin %q: %w", item, err)
		}
		if _, dup := seen[origin]; dup {
			continue
		}
		seen[origin] = struct{}{}
		out = append(out, origin)
	}
	slices.Sort(out)
	return out, nil
}

func validateBrowserOrigin(raw string) (string, error) {
	u, err := parseBrowserOriginURL(raw)
	if err != nil {
		return "", err
	}
	scheme := strings.ToLower(u.Scheme)
	formattedHost, err := formatBrowserOriginHost(u, scheme)
	if err != nil {
		return "", err
	}
	port, err := parseBrowserOriginPort(u, scheme)
	if err != nil {
		return "", err
	}
	if port > 0 {
		return fmt.Sprintf("%s://%s:%d", scheme, formattedHost, port), nil
	}
	return fmt.Sprintf("%s://%s", scheme, formattedHost), nil
}

func parseBrowserOriginURL(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, fmt.Errorf("must not be empty")
	}
	for i := 0; i < len(raw); i++ {
		b := raw[i]
		if b <= 0x20 || b >= 0x7f || b == '\\' {
			return nil, fmt.Errorf("contains invalid whitespace, control, or non-ASCII characters")
		}
	}
	if !strings.HasPrefix(raw, "https://") && !strings.HasPrefix(raw, "http://") {
		return nil, fmt.Errorf("must start with https:// (or loopback http://)")
	}
	if strings.ContainsAny(raw, "?#@") {
		return nil, fmt.Errorf("must not contain credentials, query, or fragment")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Opaque != "" || u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, fmt.Errorf("must be a canonical origin without path, query, fragment, or credentials")
	}
	if strings.HasSuffix(u.Host, ":") {
		return nil, fmt.Errorf("empty port")
	}
	return u, nil
}

func formatBrowserOriginHost(u *url.URL, scheme string) (string, error) {
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", fmt.Errorf("empty host")
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Zone() != "" {
			return "", fmt.Errorf("IPv6 zone IDs are not allowed")
		}
		if scheme == "http" && addr != netip.MustParseAddr("127.0.0.1") && addr != netip.MustParseAddr("::1") {
			return "", fmt.Errorf("http:// origin is allowed only for loopback (localhost, 127.0.0.1, [::1])")
		}
		if addr.Is6() {
			if !strings.HasPrefix(u.Host, "[") {
				return "", fmt.Errorf("IPv6 origin host must be bracketed")
			}
			return "[" + addr.String() + "]", nil
		}
		return addr.String(), nil
	}
	if strings.HasSuffix(host, ".") || !validDNSName(host) || !hasAlphabeticFinalLabel(host) {
		return "", fmt.Errorf("invalid DNS host")
	}
	if scheme == "http" && host != "localhost" {
		return "", fmt.Errorf("http:// origin is allowed only for loopback (localhost, 127.0.0.1, [::1])")
	}
	return host, nil
}

func parseBrowserOriginPort(u *url.URL, scheme string) (int, error) {
	portStr := u.Port()
	if portStr == "" {
		return 0, nil
	}
	parsedPort, err := strconv.Atoi(portStr)
	if err != nil || parsedPort < 1 || parsedPort > 65535 || strconv.Itoa(parsedPort) != portStr {
		return 0, fmt.Errorf("invalid port %q", portStr)
	}
	if (scheme == "https" && parsedPort == 443) || (scheme == "http" && parsedPort == 80) {
		return 0, nil
	}
	return parsedPort, nil
}

func hasAlphabeticFinalLabel(host string) bool {
	parts := strings.Split(host, ".")
	last := parts[len(parts)-1]
	for i := 0; i < len(last); i++ {
		if last[i] >= 'a' && last[i] <= 'z' {
			return true
		}
	}
	return false
}

func renderEnvoyBootstrap(req Request, upHost string, upPort int, upTLS bool, authzHost string, authzPort int, authzTLS bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# AIPlex EnvoyLite standalone/sidecar bootstrap (%s)\n", req.Name)
	fmt.Fprintf(&b, "admin:\n  address:\n    socket_address:\n      address: 127.0.0.1\n      port_value: %d\n\n", req.AdminPort)
	b.WriteString("static_resources:\n  listeners:\n    - name: aiplex_edge\n      address:\n        socket_address:\n          address: 0.0.0.0\n")
	fmt.Fprintf(&b, "          port_value: %d\n", req.ListenPort)
	if req.ExternalProcessing != nil {
		fmt.Fprintf(&b, "      per_connection_buffer_limit_bytes: %d\n", req.ExternalProcessing.MaxBodyBytes)
	}
	b.WriteString("      filter_chains:\n        - filters:\n            - name: envoy.filters.network.http_connection_manager\n              typed_config:\n")
	b.WriteString("                \"@type\": type.googleapis.com/envoy.extensions.filters.network.http_connection_manager.v3.HttpConnectionManager\n")
	b.WriteString("                stat_prefix: aiplex_edge\n")
	b.WriteString("                use_remote_address: true\n")
	b.WriteString("                normalize_path: true\n")
	b.WriteString("                merge_slashes: true\n")
	b.WriteString("                path_with_escaped_slashes_action: REJECT_REQUEST\n")
	b.WriteString("                stream_idle_timeout: 300s\n")
	if req.ExternalProcessing == nil {
		b.WriteString("                upgrade_configs:\n                  - upgrade_type: websocket\n")
	}
	writeAccessLogConfig(&b)
	writeEdgeVirtualHost(&b, req)
	writeHTTPFilters(&b, req)
	writeClusters(&b, req, upHost, upPort, upTLS, authzHost, authzPort, authzTLS)
	return b.String()
}

func writeAccessLogConfig(b *strings.Builder) {
	b.WriteString("                access_log:\n                  - name: envoy.access_loggers.stdout\n                    typed_config:\n")
	b.WriteString("                      \"@type\": type.googleapis.com/envoy.extensions.access_loggers.stream.v3.StdoutAccessLog\n")
	b.WriteString("                      log_format:\n                        json_format:\n")
	// URLs can contain provider keys, signed upload parameters, or private
	// resource names. Correlate by request ID without logging the raw target.
	b.WriteString("                          ts: \"%START_TIME%\"\n                          method: \"%REQ(:METHOD)%\"\n                          upstream_cluster: \"%UPSTREAM_CLUSTER%\"\n")
	b.WriteString("                          status: \"%RESPONSE_CODE%\"\n                          duration_ms: \"%DURATION%\"\n                          request_id: \"%REQ(X-REQUEST-ID)%\"\n")
	b.WriteString("                          aiplex_request_id: \"%RESP(X-AIPLEX-REQUEST-ID)%\"\n                          traceparent: \"%REQ(TRACEPARENT)%\"\n")
}

func writeEdgeVirtualHost(b *strings.Builder, req Request) {
	b.WriteString("                route_config:\n                  name: aiplex_routes\n                  virtual_hosts:\n                    - name: aiplex\n                      domains: [\"*\"]\n")
	if len(req.BrowserOrigins) > 0 {
		writeCorsPolicy(b, req.BrowserOrigins)
	}
	b.WriteString("                      request_headers_to_remove:\n")
	for _, hdr := range []string{"x-jwt-sub", "x-aiplex-caller-kind", "x-aiplex-tenant", "x-aiplex-auth-source"} {
		_, _ = fmt.Fprintf(b, "                        - %q\n", hdr)
	}
	b.WriteString("                      response_headers_to_add:\n                        - header:\n                            key: X-Accel-Buffering\n                            value: \"no\"\n                          append_action: OVERWRITE_IF_EXISTS_OR_ADD\n")
	b.WriteString("                      routes:\n")
	writeHealthRoutes(b, req)
	if req.AccessPointID != "" {
		writeAccessPointRoute(b, "/ap/"+req.AccessPointID+"/", req)
	}
	if req.AccessPointID == "" || !req.RequireAccessPoint {
		writeAccessPointRoute(b, "/ap/", req)
	}
	if req.AllowEgressCallout {
		writeEgressCalloutRoute(b, req)
	}
	if req.RequireAccessPoint {
		b.WriteString("                        - match: { prefix: \"/\" }\n                          direct_response:\n                            status: 403\n                            body: { inline_string: \"Use the configured AIPlex access point\" }\n")
		if req.ExternalProcessing != nil {
			b.WriteString("                          typed_per_filter_config:\n")
			writeDisabledProcessor(b)
		}
		return
	}
	writePublicDiscoveryRoutes(b, req)
	for _, prefix := range []string{"/llm/", "/mcp/", "/a2a/", "/skills/", "/events/"} {
		_, _ = fmt.Fprintf(b, "                        - match: { prefix: %q }\n                          route: { cluster: aiplex_api, timeout: 0s }\n", prefix)
	}
	b.WriteString("                        - match: { prefix: \"/otlp/\" }\n                          route: { cluster: aiplex_api, timeout: 30s }\n")
	if req.AuthzMode == "aiplex-authz" {
		// OTLP telemetry batches up to 8 MiB bypass 64 KiB ext_authz body buffering.
		b.WriteString("                          typed_per_filter_config:\n                            envoy.filters.http.ext_authz:\n                              \"@type\": type.googleapis.com/envoy.extensions.filters.http.ext_authz.v3.ExtAuthzPerRoute\n                              check_settings:\n                                disable_request_body_buffering: true\n")
	}
	b.WriteString("                        - match: { prefix: \"/\" }\n                          route: { cluster: aiplex_api, timeout: 60s }\n")
}

func writeHTTPFilters(b *strings.Builder, req Request) {
	b.WriteString("                http_filters:\n")
	if len(req.BrowserOrigins) > 0 {
		b.WriteString("                  - name: envoy.filters.http.cors\n                    typed_config:\n")
		b.WriteString("                      \"@type\": type.googleapis.com/envoy.extensions.filters.http.cors.v3.Cors\n")
	}
	if req.EnableIAP {
		writeJWTAuthnFilter(b, req)
	}
	if req.AuthzMode != "none" {
		writeExtAuthzFilter(b, req)
	}
	if req.ExternalProcessing != nil {
		writeExternalProcessingFilter(b, *req.ExternalProcessing)
	}
	b.WriteString("                  - name: envoy.filters.http.router\n                    typed_config:\n                      \"@type\": type.googleapis.com/envoy.extensions.filters.http.router.v3.Router\n\n")
}

func writeJWTAuthnFilter(b *strings.Builder, req Request) {
	b.WriteString("                  - name: envoy.filters.http.jwt_authn\n                    typed_config:\n")
	b.WriteString("                      \"@type\": type.googleapis.com/envoy.extensions.filters.http.jwt_authn.v3.JwtAuthentication\n")
	b.WriteString("                      providers:\n                        google_iap:\n                          issuer: \"https://cloud.google.com/iap\"\n")
	_, _ = fmt.Fprintf(b, "                          audiences: [%q]\n", req.IAPAudience)
	b.WriteString("                          from_headers:\n                            - name: X-Goog-Iap-Jwt-Assertion\n")
	b.WriteString("                          forward: true\n                          remote_jwks:\n                            http_uri:\n                              uri: \"https://www.gstatic.com/iap/verify/public_key-jwk\"\n                              cluster: google_iap_jwks\n                              timeout: 5s\n                            cache_duration: 300s\n")
	b.WriteString("                      rules:\n")
	for _, path := range []string{"/healthz", "/readyz"} {
		_, _ = fmt.Fprintf(b, "                        - match:\n                            path: %q\n                            headers:\n                              - name: :method\n                                string_match: { safe_regex: { regex: \"GET|HEAD\" } }\n", path)
	}
	if !req.RequireAccessPoint {
		writePublicDiscoveryJWTExemptions(b)
	}
	b.WriteString("                        - match: { prefix: \"/\" }\n                          requires: { provider_name: google_iap }\n")
}

func writeExtAuthzFilter(b *strings.Builder, req Request) {
	pathPrefix := "/authorize"
	if req.AuthzMode == "aiplex-api" {
		pathPrefix = "/internal/envoy/authorize"
	}
	b.WriteString("                  - name: envoy.filters.http.ext_authz\n                    typed_config:\n")
	b.WriteString("                      \"@type\": type.googleapis.com/envoy.extensions.filters.http.ext_authz.v3.ExtAuthz\n")
	b.WriteString("                      transport_api_version: V3\n                      failure_mode_allow: false\n")
	if req.AuthzMode == "aiplex-authz" {
		b.WriteString("                      with_request_body:\n                        max_request_bytes: 65536\n                        allow_partial_message: false\n                        pack_as_bytes: true\n")
	}
	// ExtAuthz.allowed_headers replaces the deprecated
	// http_service.authorization_request.allowed_headers with the same HTTP
	// semantics (Host, Method, Path, Content-Length and Authorization are
	// always added for an HTTP authorization server).
	b.WriteString("                      allowed_headers:\n                        patterns:\n                          - exact: authorization\n                          - exact: x-goog-iap-jwt-assertion\n                          - exact: traceparent\n                          - exact: x-request-id\n                          - exact: content-type\n")
	if req.AuthzMode == "aiplex-api" {
		// Native SDKs carry the AIPlex caller token in their own key
		// header. The API applies the same path-bound normalization and
		// ambiguity checks to the original authorization-request suffix.
		b.WriteString("                          - exact: x-api-key\n                          - exact: x-goog-api-key\n                          - exact: api-key\n                          - exact: anthropic-version\n")
	}
	b.WriteString("                      http_service:\n                        server_uri:\n")
	_, _ = fmt.Fprintf(b, "                          uri: %q\n                          cluster: aiplex_authz\n                          timeout: 2s\n", req.AuthzUpstream)
	_, _ = fmt.Fprintf(b, "                        path_prefix: %q\n", pathPrefix)
	b.WriteString("                        authorization_response:\n                          allowed_upstream_headers:\n                            patterns:\n                              - exact: x-jwt-sub\n                              - exact: x-aiplex-caller-kind\n                              - exact: x-aiplex-tenant\n")
}

func writeClusters(b *strings.Builder, req Request, upHost string, upPort int, upTLS bool, authzHost string, authzPort int, authzTLS bool) {
	b.WriteString("  clusters:\n")
	writeCluster(b, "aiplex_api", upHost, upPort, upTLS)
	if req.AuthzMode != "none" {
		writeCluster(b, "aiplex_authz", authzHost, authzPort, authzTLS)
	}
	if req.ExternalProcessing != nil {
		host, port, tls, _ := parseHostPort(req.ExternalProcessing.Upstream)
		writeCluster(b, "aiplex_ext_proc", host, port, tls)
		b.WriteString("      typed_extension_protocol_options:\n        envoy.extensions.upstreams.http.v3.HttpProtocolOptions:\n          \"@type\": type.googleapis.com/envoy.extensions.upstreams.http.v3.HttpProtocolOptions\n          explicit_http_config:\n            http2_protocol_options: {}\n")
	}
	if req.EnableIAP {
		writeCluster(b, "google_iap_jwks", "www.gstatic.com", 443, true)
	}
}

func writeCluster(b *strings.Builder, name, host string, port int, tls bool) {
	fmt.Fprintf(b, "    - name: %s\n      type: LOGICAL_DNS\n      connect_timeout: 5s\n      lb_policy: ROUND_ROBIN\n", name)
	b.WriteString("      circuit_breakers:\n        thresholds:\n          - max_connections: 1024\n            max_pending_requests: 1024\n            max_requests: 2048\n")
	b.WriteString("      load_assignment:\n        cluster_name: " + name + "\n        endpoints:\n          - lb_endpoints:\n              - endpoint:\n                  address:\n                    socket_address:\n")
	fmt.Fprintf(b, "                      address: %q\n                      port_value: %d\n", host, port)
	if tls {
		b.WriteString("      transport_socket:\n        name: envoy.transport_sockets.tls\n        typed_config:\n")
		b.WriteString("          \"@type\": type.googleapis.com/envoy.extensions.transport_sockets.tls.v3.UpstreamTlsContext\n")
		if net.ParseIP(host) == nil {
			fmt.Fprintf(b, "          sni: %q\n", host)
		}
		b.WriteString("          common_tls_context:\n            validation_context:\n              trusted_ca:\n                filename: /etc/ssl/certs/ca-certificates.crt\n              match_typed_subject_alt_names:\n")
		sanType := "DNS"
		if net.ParseIP(host) != nil {
			sanType = "IP_ADDRESS"
		}
		fmt.Fprintf(b, "                - san_type: %s\n                  matcher: { exact: %q }\n", sanType, host)
	}
}

func renderDockerCompose(req Request) string {
	var b strings.Builder
	b.WriteString("# AIPlex EnvoyLite single-VM / local stack (zero Kubernetes required)\n")
	b.WriteString("services:\n  envoy:\n    image: envoyproxy/envoy:v1.34-latest\n    command: [\"-c\", \"/etc/envoy/envoy.yaml\", \"--service-cluster\", \"aiplex-edge\"]\n    ports:\n")
	fmt.Fprintf(&b, "      - \"%d:%d\"\n      - \"127.0.0.1:%d:%d\"\n", req.ListenPort, req.ListenPort, req.AdminPort, req.AdminPort)
	b.WriteString("    volumes:\n      - ./envoy.yaml:/etc/envoy/envoy.yaml:ro\n    depends_on:\n      - aiplex-api\n")
	if req.AuthzMode == "aiplex-authz" {
		b.WriteString("      - aiplex-authz\n")
	}
	b.WriteString("\n  aiplex-api:\n    image: ghcr.io/vamsiramakrishnan/aiplex-api:latest\n    environment:\n")
	b.WriteString("      AIPLEX_STORAGE_BACKEND: sqlite\n      AIPLEX_SQLITE_PATH: /data/aiplex.db\n      LOG_FORMAT: json\n")
	_, apiPort, _, _ := parseHostPort(req.AIPlexUpstream)
	fmt.Fprintf(&b, "      PORT: %q\n", strconv.Itoa(apiPort))
	if req.EnableIAP {
		fmt.Fprintf(&b, "      AIPLEX_IAP_ENABLED: \"true\"\n      AIPLEX_IAP_REQUIRED: \"true\"\n      AIPLEX_IAP_AUDIENCE: %q\n", req.IAPAudience)
	}
	if req.RequireAccessPoint {
		b.WriteString("      AIPLEX_REQUIRE_ACCESS_POINT: \"true\"\n")
	}
	if req.EnableOTLP {
		fmt.Fprintf(&b, "      OTEL_EXPORTER_OTLP_ENDPOINT: %q\n", req.OTLPEndpoint)
	}
	b.WriteString("    volumes:\n      - aiplex-data:/data\n")
	if req.AuthzMode == "aiplex-authz" {
		_, authzPort, _, _ := parseHostPort(req.AuthzUpstream)
		b.WriteString("\n  aiplex-authz:\n    image: ghcr.io/vamsiramakrishnan/aiplex-authz:latest\n    environment:\n      AUTHZ_BIND: 0.0.0.0\n")
		fmt.Fprintf(&b, "      PORT: %q\n", strconv.Itoa(authzPort))
		if req.EnableIAP {
			fmt.Fprintf(&b, "      IAP_ENABLED: \"true\"\n      IAP_AUDIENCE: %q\n", req.IAPAudience)
		}
	}
	b.WriteString("\nvolumes:\n  aiplex-data:\n")
	return b.String()
}

func renderEnvoyGatewayManifest(req Request) string {
	pathPrefix := "/authorize"
	serviceName := "aiplex-authz"
	servicePort := 9191
	if req.AuthzMode == "aiplex-api" {
		pathPrefix = "/internal/envoy/authorize"
		serviceName = "aiplex-api"
		servicePort = 8080
	}
	bodySetting := ""
	if req.AuthzMode == "aiplex-authz" {
		bodySetting = "    bodyToExtAuth:\n      maxRequestBytes: 65536\n"
	}
	return fmt.Sprintf(`apiVersion: gateway.networking.k8s.io/v1
kind: Gateway
metadata:
  name: %s
  namespace: %s
spec:
  gatewayClassName: %s
  listeners:
    - name: http
      protocol: HTTP
      port: %d
---
apiVersion: gateway.envoyproxy.io/v1alpha1
kind: SecurityPolicy
metadata:
  name: %s-ext-authz
  namespace: %s
spec:
  targetRefs:
    - group: gateway.networking.k8s.io
      kind: Gateway
      name: %s
  extAuth:
    failOpen: false
    http:
      backendRefs:
        - name: %s
          port: %d
      path: %q
      headersToBackend:
        - x-jwt-sub
        - x-aiplex-caller-kind
        - x-aiplex-tenant
%s`, req.Name, req.Namespace, req.GatewayClassName, req.ListenPort, req.Name, req.Namespace, req.Name, serviceName, servicePort, pathPrefix, bodySetting)
}
