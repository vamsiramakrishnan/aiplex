package envoylite

import (
	"fmt"
	"net"
	"strings"
)

const (
	ResponseBuffer      = "buffer"
	ResponseUninspected = "passthrough_uninspected"
)

// ExternalProcessing configures the standard Envoy gRPC ext_proc protocol.
// The service is deployed separately and is responsible for understanding the
// model/tool wire format and refusing unsupported or incomplete inspection.
// All requests are fully buffered; there is deliberately no fail-open, partial
// body, observation-only, or processor-controlled mode override option.
type ExternalProcessing struct {
	Upstream     string `json:"upstream"`
	TimeoutMS    int    `json:"timeout_ms,omitempty"`
	MaxBodyBytes int    `json:"max_body_bytes,omitempty"`
	// ResponseMode is buffer (default) or passthrough_uninspected.
	ResponseMode string `json:"response_mode,omitempty"`
}

func (c ExternalProcessing) normalized(req Request) (ExternalProcessing, error) {
	if req.Mode == ModeEnvoyGateway {
		return c, fmt.Errorf("external_processing needs standalone or docker-compose mode; an Envoy Gateway extension policy must be configured separately")
	}
	if !req.RequireAccessPoint {
		return c, fmt.Errorf("external_processing requires require_access_point so operator APIs and unrelated payloads are not sent to the inspector")
	}
	if req.AuthzMode == "none" {
		return c, fmt.Errorf("external_processing requires ext_authz before paid or sensitive content inspection")
	}
	host, _, tls, err := parseHostPort(c.Upstream)
	if err != nil {
		return c, fmt.Errorf("invalid external_processing.upstream: %w", err)
	}
	if !tls && host != "localhost" && !net.ParseIP(host).IsLoopback() {
		return c, fmt.Errorf("external_processing.upstream requires HTTPS except on loopback")
	}
	if c.TimeoutMS == 0 {
		c.TimeoutMS = 2000
	}
	if c.TimeoutMS < 1 || c.TimeoutMS > 30000 {
		return c, fmt.Errorf("external_processing.timeout_ms must be 1..30000")
	}
	if c.MaxBodyBytes == 0 {
		c.MaxBodyBytes = 8 << 20
	}
	if c.MaxBodyBytes < 1024 || c.MaxBodyBytes > 64<<20 {
		return c, fmt.Errorf("external_processing.max_body_bytes must be 1024..67108864")
	}
	if c.ResponseMode == "" {
		c.ResponseMode = ResponseBuffer
	}
	if c.ResponseMode != ResponseBuffer && c.ResponseMode != ResponseUninspected {
		return c, fmt.Errorf("external_processing.response_mode must be buffer or passthrough_uninspected")
	}
	return c, nil
}

func writeAccessPointRoute(b *strings.Builder, prefix string, req Request) {
	if len(req.BrowserOrigins) > 0 {
		writeCorsPreflightRoute(b, prefix, req)
	}
	fmt.Fprintf(b, "                        - match: { prefix: %q }\n                          route: { cluster: aiplex_api, timeout: 0s }\n", prefix)
	if req.AuthzMode == "aiplex-authz" {
		// Rust delegates AP resource authorization to the API after verifying
		// identity. Do not copy prompts into a body-independent edge check.
		b.WriteString("                          typed_per_filter_config:\n                            envoy.filters.http.ext_authz:\n                              \"@type\": type.googleapis.com/envoy.extensions.filters.http.ext_authz.v3.ExtAuthzPerRoute\n                              check_settings:\n                                disable_request_body_buffering: true\n")
	}
}

func writeEgressCalloutRoute(b *strings.Builder, req Request) {
	if len(req.BrowserOrigins) > 0 {
		writeCorsPreflightRoute(b, "/api/v1/egress/", req)
	}
	b.WriteString("                        - match: { prefix: \"/api/v1/egress/\" }\n                          route: { cluster: aiplex_api, timeout: 30s }\n")
	if req.AuthzMode == "aiplex-authz" {
		// Egress callout bodies up to 8 MiB are validated by aiplex-api after
		// ext_authz verifies caller identity without copying payloads into authz.
		b.WriteString("                          typed_per_filter_config:\n                            envoy.filters.http.ext_authz:\n                              \"@type\": type.googleapis.com/envoy.extensions.filters.http.ext_authz.v3.ExtAuthzPerRoute\n                              check_settings:\n                                disable_request_body_buffering: true\n")
	}
}

func writeCorsPolicy(b *strings.Builder, origins []string) {
	b.WriteString("                      typed_per_filter_config:\n")
	b.WriteString("                        envoy.filters.http.cors:\n")
	b.WriteString("                          \"@type\": type.googleapis.com/envoy.extensions.filters.http.cors.v3.CorsPolicy\n")
	b.WriteString("                          allow_origin_string_match:\n")
	for _, origin := range origins {
		fmt.Fprintf(b, "                            - exact: %q\n", origin)
	}
	b.WriteString("                          allow_methods: \"GET, POST, PUT, PATCH, DELETE, OPTIONS\"\n")
	b.WriteString("                          allow_headers: \"Authorization, Content-Type, Accept, Cache-Control, Traceparent, X-Request-Id, Idempotency-Key, X-Goog-Api-Key, X-Api-Key, Api-Key, Anthropic-Version, Anthropic-Beta, X-Goog-Api-Client, X-Goog-User-Project\"\n")
	b.WriteString("                          expose_headers: \"X-Aiplex-Request-Id, X-Aiplex-Error-Code, X-Request-Id, Retry-After\"\n")
	b.WriteString("                          allow_credentials: false\n")
	b.WriteString("                          max_age: \"86400\"\n")
	b.WriteString("                          forward_not_matching_preflights: false\n")
}

func writeCorsPreflightRoute(b *strings.Builder, prefix string, req Request) {
	_, _ = fmt.Fprintf(b, "                        - match:\n                            prefix: %q\n                            headers:\n                              - name: :method\n                                string_match: { exact: \"OPTIONS\" }\n                              - name: origin\n                                string_match: { safe_regex: { regex: \".+\" } }\n                              - name: access-control-request-method\n                                string_match: { safe_regex: { regex: \".+\" } }\n                          route: { cluster: aiplex_api, timeout: 10s }\n", prefix)
	if req.EnableIAP || req.AuthzMode != "none" || req.ExternalProcessing != nil {
		b.WriteString("                          typed_per_filter_config:\n")
	}
	if req.EnableIAP {
		b.WriteString("                            envoy.filters.http.jwt_authn:\n                              \"@type\": type.googleapis.com/envoy.extensions.filters.http.jwt_authn.v3.PerRouteConfig\n                              disabled: true\n")
	}
	if req.AuthzMode != "none" {
		b.WriteString("                            envoy.filters.http.ext_authz:\n                              \"@type\": type.googleapis.com/envoy.extensions.filters.http.ext_authz.v3.ExtAuthzPerRoute\n                              disabled: true\n")
	}
	if req.ExternalProcessing != nil {
		writeDisabledProcessor(b)
	}
}

func writeHealthRoutes(b *strings.Builder, req Request) {
	for _, path := range []string{"/healthz", "/readyz"} {
		fmt.Fprintf(b, "                        - match:\n                            path: %q\n                            headers:\n                              - name: :method\n                                string_match: { safe_regex: { regex: \"GET|HEAD\" } }\n                          route: { cluster: aiplex_api, timeout: 5s }\n", path)
		if req.AuthzMode != "none" || req.ExternalProcessing != nil {
			b.WriteString("                          typed_per_filter_config:\n")
		}
		if req.AuthzMode != "none" {
			b.WriteString("                            envoy.filters.http.ext_authz:\n                              \"@type\": type.googleapis.com/envoy.extensions.filters.http.ext_authz.v3.ExtAuthzPerRoute\n                              disabled: true\n")
		}
		if req.ExternalProcessing != nil {
			writeDisabledProcessor(b)
		}
	}
}

type publicDiscoveryMatcher struct {
	key   string
	value string
}

var publicDiscoveryMatchers = []publicDiscoveryMatcher{
	{key: "path", value: "/.well-known/aiplex-auth"},
	{key: "prefix", value: "/.well-known/oauth-protected-resource/"},
	{key: "prefix", value: "/mcp/client-metadata/"},
}

func writePublicDiscoveryJWTExemptions(b *strings.Builder) {
	for _, m := range publicDiscoveryMatchers {
		_, _ = fmt.Fprintf(b, "                        - match:\n                            %s: %q\n                            headers:\n                              - name: :method\n                                string_match: { safe_regex: { regex: \"GET|HEAD\" } }\n", m.key, m.value)
	}
}

func writePublicDiscoveryRoutes(b *strings.Builder, req Request) {
	for _, m := range publicDiscoveryMatchers {
		_, _ = fmt.Fprintf(b, "                        - match:\n                            %s: %q\n                            headers:\n                              - name: :method\n                                string_match: { safe_regex: { regex: \"GET|HEAD\" } }\n                          route: { cluster: aiplex_api, timeout: 10s }\n", m.key, m.value)
		if req.AuthzMode != "none" || req.ExternalProcessing != nil {
			b.WriteString("                          typed_per_filter_config:\n")
		}
		if req.AuthzMode != "none" {
			b.WriteString("                            envoy.filters.http.ext_authz:\n                              \"@type\": type.googleapis.com/envoy.extensions.filters.http.ext_authz.v3.ExtAuthzPerRoute\n                              disabled: true\n")
		}
		if req.ExternalProcessing != nil {
			writeDisabledProcessor(b)
		}
	}
}

func writeDisabledProcessor(b *strings.Builder) {
	b.WriteString("                            envoy.filters.http.ext_proc:\n                              \"@type\": type.googleapis.com/envoy.extensions.filters.http.ext_proc.v3.ExtProcPerRoute\n                              disabled: true\n")
}

func writeExternalProcessingFilter(b *strings.Builder, c ExternalProcessing) {
	b.WriteString("                  - name: envoy.filters.http.ext_proc\n                    typed_config:\n                      \"@type\": type.googleapis.com/envoy.extensions.filters.http.ext_proc.v3.ExternalProcessor\n                      grpc_service:\n                        envoy_grpc:\n                          cluster_name: aiplex_ext_proc\n                        timeout: 0s\n")
	fmt.Fprintf(b, "                      message_timeout: %d.%03ds\n", c.TimeoutMS/1000, c.TimeoutMS%1000)
	b.WriteString("                      failure_mode_allow: false\n                      observability_mode: false\n                      allow_mode_override: false\n                      disable_clear_route_cache: true\n                      mutation_rules:\n                        disallow_all: true\n                        disallow_is_error: true\n")
	b.WriteString("                      forward_rules:\n                        allowed_headers:\n                          patterns:\n")
	// Neither caller credentials nor unsigned identity claims are sent to the
	// inspector. Omit :path too: its query can carry provider credentials or
	// signed upload tokens. Bind templates from operator configuration;
	// an arbitrary inbound tenant header must never select another policy.
	for _, header := range []string{":method", ":status", "content-type", "content-encoding", "accept", "x-request-id"} {
		fmt.Fprintf(b, "                            - exact: %q\n", header)
	}
	b.WriteString("                      processing_mode:\n                        request_header_mode: SEND\n                        request_body_mode: BUFFERED\n                        request_trailer_mode: SKIP\n")
	if c.ResponseMode == ResponseBuffer {
		b.WriteString("                        response_header_mode: SEND\n                        response_body_mode: BUFFERED\n")
	} else {
		b.WriteString("                        response_header_mode: SKIP\n                        response_body_mode: NONE\n")
	}
	b.WriteString("                        response_trailer_mode: SKIP\n")
}
