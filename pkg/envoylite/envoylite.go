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

// EnvoyImage is the exact Envoy release the generated Compose stacks run and
// CI validates every generated bootstrap with: a release tag plus the digest
// of its multi-architecture image index (linux/amd64 and linux/arm64), so a
// re-tagged or replaced image cannot change what runs. Update the tag, digest,
// the workflows that reference it and the docs together;
// TestEnvoyImageIsPinnedEverywhere enforces that.
const EnvoyImage = "envoyproxy/envoy:v1.40.2@sha256:8de97e654644827d62afdbf7e1d3dc9fee01a8690d410dd1c63a30dc6b6cecbb"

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
	// Limits bounds proxy memory and connections; zero values take defaults.
	Limits *Limits `json:"limits,omitempty"`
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
		return renderEgressProxyBundle(req)
	}
	bundle := Bundle{
		Name:  req.Name,
		Mode:  req.Mode,
		Notes: buildIngressNotes(req),
	}
	envoyYAML, err := renderEnvoyBootstrap(req, upHost, upPort, upTLS, authzHost, authzPort, authzTLS)
	if err != nil {
		return Bundle{}, err
	}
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
	limits, err := req.Limits.normalized()
	if err != nil {
		return err
	}
	req.Limits = &limits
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

func renderEgressProxyBundle(req Request) (Bundle, error) {
	envoyYAML, err := renderEgressProxyBootstrap(req)
	if err != nil {
		return Bundle{}, err
	}
	bundle := Bundle{
		Name:  req.Name,
		Mode:  req.Mode,
		Notes: buildEgressProxyNotes(req),
		Artifacts: []Artifact{
			{
				Path:        "envoy.yaml",
				Format:      "yaml",
				Description: "Hardened standalone/sidecar Envoy v3 egress forward-proxy bootstrap wired to aiplex-egress-extproc.",
				Content:     envoyYAML,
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
	return bundle, nil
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

func renderDockerCompose(req Request) string {
	var b strings.Builder
	b.WriteString("# AIPlex EnvoyLite single-VM / local stack (zero Kubernetes required)\n")
	fmt.Fprintf(&b, "services:\n  envoy:\n    image: %s\n    command: [\"-c\", \"/etc/envoy/envoy.yaml\", \"--service-cluster\", \"aiplex-edge\"]\n    ports:\n", EnvoyImage)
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
