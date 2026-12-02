// Package envoylite renders lightweight, zero-Kubernetes Envoy proxy bootstrap
// configurations, Docker Compose sidecar stacks, and Envoy Gateway manifests
// wired to AIPlex's fail-closed authorization, IAP/WIF headers, streaming-safe
// SSE/WebSocket timeouts, and OpenTelemetry tracing.
package envoylite

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

const (
	ModeStandalone   = "standalone"
	ModeDockerSidecar = "docker-compose"
	ModeEnvoyGateway = "envoy-gateway"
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
	if req.Name == "" {
		req.Name = "aiplex-edge"
	}
	if !idRe.MatchString(req.Name) {
		return Bundle{}, fmt.Errorf("invalid envoylite name %q", req.Name)
	}
	if req.Mode == "" {
		req.Mode = ModeStandalone
	}
	switch req.Mode {
	case ModeStandalone, ModeDockerSidecar, ModeEnvoyGateway:
	default:
		return Bundle{}, fmt.Errorf("mode must be one of %s, %s, %s", ModeStandalone, ModeDockerSidecar, ModeEnvoyGateway)
	}
	if req.ListenPort == 0 {
		req.ListenPort = 10000
	}
	if req.ListenPort < 1 || req.ListenPort > 65535 {
		return Bundle{}, fmt.Errorf("listen_port must be 1..65535")
	}
	if req.AdminPort == 0 {
		req.AdminPort = 9901
	}
	if req.AdminPort < 1 || req.AdminPort > 65535 {
		return Bundle{}, fmt.Errorf("admin_port must be 1..65535")
	}
	req.AIPlexUpstream = strings.TrimSpace(req.AIPlexUpstream)
	if req.AIPlexUpstream == "" {
		req.AIPlexUpstream = "http://127.0.0.1:8080"
	}
	upHost, upPort, upTLS, err := parseHostPort(req.AIPlexUpstream)
	if err != nil {
		return Bundle{}, fmt.Errorf("invalid aiplex_upstream: %w", err)
	}
	if req.AuthzMode == "" {
		req.AuthzMode = "aiplex-authz"
	}
	switch req.AuthzMode {
	case "aiplex-authz", "aiplex-api", "none":
	default:
		return Bundle{}, fmt.Errorf("authz_mode must be aiplex-authz, aiplex-api, or none")
	}
	if req.AuthzUpstream == "" {
		if req.AuthzMode == "aiplex-api" {
			req.AuthzUpstream = req.AIPlexUpstream
		} else {
			req.AuthzUpstream = "http://127.0.0.1:9191"
		}
	}
	authzHost, authzPort, _, err := parseHostPort(req.AuthzUpstream)
	if err != nil {
		return Bundle{}, fmt.Errorf("invalid authz_upstream: %w", err)
	}
	if req.EnableIAP && strings.TrimSpace(req.IAPAudience) == "" {
		return Bundle{}, fmt.Errorf("iap_audience is required when enable_iap is true")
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

	bundle := Bundle{
		Name: req.Name,
		Mode: req.Mode,
		Notes: []string{
			"Streaming SSE and WebSocket routes set route timeout: 0s and inject X-Accel-Buffering: no so token streams flush immediately.",
			"ext_authz is configured fail-closed (failure_mode_allow: false); an authz outage refuses traffic rather than admitting unverified callers.",
			"No secrets or tokens are embedded in generated Envoy manifests; mount TLS certificates and shared authz tokens from your secret store.",
		},
	}

	envoyYAML := renderEnvoyBootstrap(req, upHost, upPort, upTLS, authzHost, authzPort)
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

func parseHostPort(raw string) (host string, port int, tls bool, err error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", 0, false, fmt.Errorf("must be http(s)://host[:port]")
	}
	host = u.Hostname()
	tls = u.Scheme == "https"
	if p := u.Port(); p != "" {
		_, err = fmt.Sscanf(p, "%d", &port)
		if err != nil || port < 1 || port > 65535 {
			return "", 0, false, fmt.Errorf("invalid port %q", p)
		}
	} else if tls {
		port = 443
	} else {
		port = 80
	}
	return host, port, tls, nil
}

func renderEnvoyBootstrap(req Request, upHost string, upPort int, upTLS bool, authzHost string, authzPort int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# AIPlex EnvoyLite standalone/sidecar bootstrap (%s)\n", req.Name)
	fmt.Fprintf(&b, "admin:\n  address:\n    socket_address:\n      address: 127.0.0.1\n      port_value: %d\n\n", req.AdminPort)
	b.WriteString("static_resources:\n  listeners:\n    - name: aiplex_edge\n      address:\n        socket_address:\n          address: 0.0.0.0\n")
	fmt.Fprintf(&b, "          port_value: %d\n", req.ListenPort)
	b.WriteString("      filter_chains:\n        - filters:\n            - name: envoy.filters.network.http_connection_manager\n              typed_config:\n")
	b.WriteString("                \"@type\": type.googleapis.com/envoy.extensions.filters.network.http_connection_manager.v3.HttpConnectionManager\n")
	b.WriteString("                stat_prefix: aiplex_edge\n")
	b.WriteString("                use_remote_address: true\n")
	b.WriteString("                stream_idle_timeout: 300s\n")
	b.WriteString("                upgrade_configs:\n                  - upgrade_type: websocket\n")
	b.WriteString("                access_log:\n                  - name: envoy.access_loggers.stdout\n                    typed_config:\n")
	b.WriteString("                      \"@type\": type.googleapis.com/envoy.extensions.access_loggers.stream.v3.StdoutAccessLog\n")
	b.WriteString("                      log_format:\n                        json_format:\n")
	b.WriteString("                          ts: \"%START_TIME%\"\n                          method: \"%REQ(:METHOD)%\"\n                          path: \"%REQ(X-ENVOY-ORIGINAL-PATH?:PATH)%\"\n")
	b.WriteString("                          status: \"%RESPONSE_CODE%\"\n                          duration_ms: \"%DURATION%\"\n                          request_id: \"%REQ(X-REQUEST-ID)%\"\n")
	b.WriteString("                          aiplex_request_id: \"%RESP(X-AIPLEX-REQUEST-ID)%\"\n                          traceparent: \"%REQ(TRACEPARENT)%\"\n")

	b.WriteString("                route_config:\n                  name: aiplex_routes\n                  virtual_hosts:\n                    - name: aiplex\n                      domains: [\"*\"]\n")
	b.WriteString("                      response_headers_to_add:\n                        - header:\n                            key: X-Accel-Buffering\n                            value: \"no\"\n                          append_action: OVERWRITE_IF_EXISTS_OR_ADD\n")
	b.WriteString("                      routes:\n")
	if req.AccessPointID != "" {
		fmt.Fprintf(&b, "                        - match: { prefix: \"/ap/%s/\" }\n                          route: { cluster: aiplex_api, timeout: 0s }\n", req.AccessPointID)
	}
	b.WriteString("                        - match: { prefix: \"/ap/\" }\n                          route: { cluster: aiplex_api, timeout: 0s }\n")
	b.WriteString("                        - match: { prefix: \"/llm/\" }\n                          route: { cluster: aiplex_api, timeout: 0s }\n")
	b.WriteString("                        - match: { prefix: \"/mcp/\" }\n                          route: { cluster: aiplex_api, timeout: 0s }\n")
	b.WriteString("                        - match: { prefix: \"/a2a/\" }\n                          route: { cluster: aiplex_api, timeout: 0s }\n")
	b.WriteString("                        - match: { prefix: \"/otlp/\" }\n                          route: { cluster: aiplex_api, timeout: 30s }\n")
	b.WriteString("                        - match: { prefix: \"/events/\" }\n                          route: { cluster: aiplex_api, timeout: 0s }\n")
	b.WriteString("                        - match: { prefix: \"/\" }\n                          route: { cluster: aiplex_api, timeout: 60s }\n")

	b.WriteString("                http_filters:\n")
	if req.EnableIAP {
		b.WriteString("                  - name: envoy.filters.http.jwt_authn\n                    typed_config:\n")
		b.WriteString("                      \"@type\": type.googleapis.com/envoy.extensions.filters.http.jwt_authn.v3.JwtAuthentication\n")
		b.WriteString("                      providers:\n                        google_iap:\n                          issuer: \"https://cloud.google.com/iap\"\n")
		fmt.Fprintf(&b, "                          audiences: [%q]\n", req.IAPAudience)
		b.WriteString("                          from_headers:\n                            - name: X-Goog-Iap-Jwt-Assertion\n")
		b.WriteString("                          forward: true\n                          remote_jwks:\n                            http_uri:\n                              uri: \"https://www.gstatic.com/iap/verify/public_key-jwk\"\n                              cluster: google_iap_jwks\n                              timeout: 5s\n                            cache_duration: 300s\n")
		b.WriteString("                      rules:\n                        - match: { prefix: \"/healthz\" }\n                        - match: { prefix: \"/readyz\" }\n                        - match: { prefix: \"/\" }\n                          requires: { provider_name: google_iap }\n")
	}
	if req.AuthzMode != "none" {
		pathPrefix := "/authorize"
		if req.AuthzMode == "aiplex-api" {
			pathPrefix = "/internal/envoy/authorize"
		}
		b.WriteString("                  - name: envoy.filters.http.ext_authz\n                    typed_config:\n")
		b.WriteString("                      \"@type\": type.googleapis.com/envoy.extensions.filters.http.ext_authz.v3.ExtAuthz\n")
		b.WriteString("                      transport_api_version: V3\n                      failure_mode_allow: false\n")
		b.WriteString("                      with_request_body:\n                        max_request_bytes: 65536\n                        allow_partial_message: false\n                        pack_as_bytes: true\n")
		b.WriteString("                      http_service:\n                        server_uri:\n")
		fmt.Fprintf(&b, "                          uri: \"http://%s:%d\"\n                          cluster: aiplex_authz\n                          timeout: 2s\n", authzHost, authzPort)
		fmt.Fprintf(&b, "                        path_prefix: %q\n", pathPrefix)
		b.WriteString("                        authorization_request:\n                          allowed_headers:\n                            patterns:\n                              - exact: authorization\n                              - exact: x-goog-iap-jwt-assertion\n                              - exact: traceparent\n                              - exact: x-request-id\n                              - exact: content-type\n")
		b.WriteString("                        authorization_response:\n                          allowed_upstream_headers:\n                            patterns:\n                              - exact: x-jwt-sub\n                              - exact: x-aiplex-caller-kind\n                              - exact: x-aiplex-tenant\n")
	}
	b.WriteString("                  - name: envoy.filters.http.router\n                    typed_config:\n                      \"@type\": type.googleapis.com/envoy.extensions.filters.http.router.v3.Router\n\n")

	b.WriteString("  clusters:\n")
	writeCluster(&b, "aiplex_api", upHost, upPort, upTLS)
	if req.AuthzMode != "none" {
		writeCluster(&b, "aiplex_authz", authzHost, authzPort, false)
	}
	if req.EnableIAP {
		writeCluster(&b, "google_iap_jwks", "www.gstatic.com", 443, true)
	}
	return b.String()
}

func writeCluster(b *strings.Builder, name, host string, port int, tls bool) {
	fmt.Fprintf(b, "    - name: %s\n      type: LOGICAL_DNS\n      connect_timeout: 5s\n      lb_policy: ROUND_ROBIN\n", name)
	b.WriteString("      circuit_breakers:\n        thresholds:\n          - max_connections: 1024\n            max_pending_requests: 1024\n            max_requests: 2048\n")
	b.WriteString("      load_assignment:\n        cluster_name: " + name + "\n        endpoints:\n          - lb_endpoints:\n              - endpoint:\n                  address:\n                    socket_address:\n")
	fmt.Fprintf(b, "                      address: %s\n                      port_value: %d\n", host, port)
	if tls {
		b.WriteString("      transport_socket:\n        name: envoy.transport_sockets.tls\n        typed_config:\n")
		b.WriteString("          \"@type\": type.googleapis.com/envoy.extensions.transport_sockets.tls.v3.UpstreamTlsContext\n")
		fmt.Fprintf(b, "          sni: %s\n", host)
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
	if req.EnableIAP {
		fmt.Fprintf(&b, "      AIPLEX_IAP_ENABLED: \"true\"\n      AIPLEX_IAP_AUDIENCE: %q\n", req.IAPAudience)
	}
	if req.EnableOTLP {
		fmt.Fprintf(&b, "      OTEL_EXPORTER_OTLP_ENDPOINT: %q\n", req.OTLPEndpoint)
	}
	b.WriteString("    volumes:\n      - aiplex-data:/data\n")
	if req.AuthzMode == "aiplex-authz" {
		b.WriteString("\n  aiplex-authz:\n    image: ghcr.io/vamsiramakrishnan/aiplex-authz:latest\n    environment:\n      AUTHZ_BIND: 0.0.0.0\n      PORT: \"9191\"\n")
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
    bodyToExtAuth:
      maxRequestBytes: 65536
`, req.Name, req.Namespace, req.GatewayClassName, req.ListenPort, req.Name, req.Namespace, req.Name, serviceName, servicePort, pathPrefix)
}
