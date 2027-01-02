package envoylite

import (
	"fmt"

	bootstrapv3 "github.com/envoyproxy/go-control-plane/envoy/config/bootstrap/v3"
	clusterv3 "github.com/envoyproxy/go-control-plane/envoy/config/cluster/v3"
	mutationrulesv3 "github.com/envoyproxy/go-control-plane/envoy/config/common/mutation_rules/v3"
	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	listenerv3 "github.com/envoyproxy/go-control-plane/envoy/config/listener/v3"
	routev3 "github.com/envoyproxy/go-control-plane/envoy/config/route/v3"
	corsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/cors/v3"
	authzv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/ext_authz/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/ext_proc/v3"
	jwtauthnv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/jwt_authn/v3"
	hcmv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/network/http_connection_manager/v3"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

const (
	clusterAPI     = "aiplex_api"
	clusterAuthz   = "aiplex_authz"
	clusterExtProc = "aiplex_ext_proc"
)

func renderEnvoyBootstrap(req Request, upHost string, upPort int, upTLS bool, authzHost string, authzPort int, authzTLS bool) (string, error) {
	listener := &listenerv3.Listener{
		Name:                          "aiplex_edge",
		Address:                       socketAddress("0.0.0.0", req.ListenPort),
		PerConnectionBufferLimitBytes: wrapperspb.UInt32(connectionBufferBytes),
		FilterChains: []*listenerv3.FilterChain{{Filters: []*listenerv3.Filter{{
			Name:       filterHCM,
			ConfigType: &listenerv3.Filter_TypedConfig{TypedConfig: typedConfig(ingressHCM(req))},
		}}}},
	}
	b := &bootstrapv3.Bootstrap{
		Admin:           &bootstrapv3.Admin{Address: socketAddress("127.0.0.1", req.AdminPort)},
		OverloadManager: overloadManager(req.Limits),
		StaticResources: &bootstrapv3.Bootstrap_StaticResources{
			Listeners: []*listenerv3.Listener{listener},
			Clusters:  ingressClusters(req, upHost, upPort, upTLS, authzHost, authzPort, authzTLS),
		},
	}
	return renderBootstrapYAML(fmt.Sprintf("# AIPlex EnvoyLite standalone/sidecar bootstrap (%s)", req.Name), b)
}

func ingressHCM(req Request) *hcmv3.HttpConnectionManager {
	hcm := &hcmv3.HttpConnectionManager{
		StatPrefix:                   "aiplex_edge",
		UseRemoteAddress:             wrapperspb.Bool(true),
		NormalizePath:                wrapperspb.Bool(true),
		MergeSlashes:                 true,
		PathWithEscapedSlashesAction: hcmv3.HttpConnectionManager_REJECT_REQUEST,
		StreamIdleTimeout:            seconds(defaultIngressStreamIdleSeconds),
		AccessLog:                    accessLog(),
		RouteSpecifier: &hcmv3.HttpConnectionManager_RouteConfig{RouteConfig: &routev3.RouteConfiguration{
			Name:         "aiplex_routes",
			VirtualHosts: []*routev3.VirtualHost{edgeVirtualHost(req)},
		}},
		HttpFilters: ingressHTTPFilters(req),
	}
	hardenHCM(hcm)
	if req.ExternalProcessing == nil {
		hcm.UpgradeConfigs = []*hcmv3.HttpConnectionManager_UpgradeConfig{{UpgradeType: "websocket"}}
	}
	return hcm
}

func edgeVirtualHost(req Request) *routev3.VirtualHost {
	vh := &routev3.VirtualHost{
		Name:                   "aiplex",
		Domains:                []string{"*"},
		RequestHeadersToRemove: []string{"x-jwt-sub", "x-aiplex-caller-kind", "x-aiplex-tenant", "x-aiplex-auth-source"},
		ResponseHeadersToAdd: []*corev3.HeaderValueOption{{
			Header:       &corev3.HeaderValue{Key: "X-Accel-Buffering", Value: "no"},
			AppendAction: corev3.HeaderValueOption_OVERWRITE_IF_EXISTS_OR_ADD,
		}},
		RetryPolicy: safeRetryPolicy(),
	}
	if req.ExternalProcessing != nil {
		// ext_proc BUFFERED holds the whole request (and, in buffer response
		// mode, the whole response) per stream. This bound replaces the
		// connection buffer limit for those streams: larger bodies get 413
		// (request) or 500 (response) instead of reaching the provider or
		// caller uninspected.
		vh.RequestBodyBufferLimit = bodyBufferLimit(req.ExternalProcessing.MaxBodyBytes)
	}
	if len(req.BrowserOrigins) > 0 {
		vh.TypedPerFilterConfig = map[string]*anypb.Any{filterCORS: corsPolicy(req.BrowserOrigins)}
	}
	vh.Routes = append(vh.Routes, healthRoutes(req)...)
	if req.AccessPointID != "" {
		vh.Routes = append(vh.Routes, accessPointRoutes("/ap/"+req.AccessPointID+"/", req)...)
	}
	if req.AccessPointID == "" || !req.RequireAccessPoint {
		vh.Routes = append(vh.Routes, accessPointRoutes("/ap/", req)...)
	}
	if req.AllowEgressCallout {
		vh.Routes = append(vh.Routes, egressCalloutRoutes(req)...)
	}
	if req.RequireAccessPoint {
		deny := &routev3.Route{Match: prefixMatch("/"), Action: directResponse(403, "Use the configured AIPlex access point")}
		if req.ExternalProcessing != nil {
			deny.TypedPerFilterConfig = map[string]*anypb.Any{filterExtProc: disabledProcessor()}
		}
		vh.Routes = append(vh.Routes, deny)
		return vh
	}
	vh.Routes = append(vh.Routes, publicDiscoveryRoutes(req)...)
	for _, prefix := range []string{"/llm/", "/mcp/", "/a2a/", "/skills/", "/events/", "/api/v1/llm/", "/api/v1/mcp/", "/api/v1/a2a/"} {
		vh.Routes = append(vh.Routes, &routev3.Route{Match: prefixMatch(prefix), Action: clusterRoute(clusterAPI, seconds(0))})
	}
	otlp := &routev3.Route{Match: prefixMatch("/otlp/"), Action: clusterRoute(clusterAPI, seconds(30))}
	if req.AuthzMode == "aiplex-authz" {
		// OTLP telemetry batches up to 8 MiB bypass 64 KiB ext_authz body buffering.
		otlp.TypedPerFilterConfig = map[string]*anypb.Any{filterExtAuthz: authzWithoutBodyBuffering()}
	}
	vh.Routes = append(vh.Routes, otlp, &routev3.Route{Match: prefixMatch("/"), Action: clusterRoute(clusterAPI, seconds(60))})
	return vh
}

// skipChecks disables identity and content filters on a route that must stay
// reachable without them (health probes, public discovery, CORS preflight).
func skipChecks(req Request, jwt bool) map[string]*anypb.Any {
	out := map[string]*anypb.Any{}
	if jwt && req.EnableIAP {
		out[filterJWTAuthn] = disabledJWT()
	}
	if req.AuthzMode != "none" {
		out[filterExtAuthz] = disabledAuthz()
	}
	if req.ExternalProcessing != nil {
		out[filterExtProc] = disabledProcessor()
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func healthRoutes(req Request) []*routev3.Route {
	var routes []*routev3.Route
	for _, path := range []string{"/healthz", "/readyz"} {
		match := pathMatch(path)
		match.Headers = getOrHead()
		routes = append(routes, &routev3.Route{Match: match, Action: clusterRoute(clusterAPI, seconds(5)), TypedPerFilterConfig: skipChecks(req, false)})
	}
	return routes
}

func accessPointRoutes(prefix string, req Request) []*routev3.Route {
	var routes []*routev3.Route
	if len(req.BrowserOrigins) > 0 {
		routes = append(routes, corsPreflightRoute(prefix, req))
	}
	route := &routev3.Route{Match: prefixMatch(prefix), Action: clusterRoute(clusterAPI, seconds(0))}
	if req.AuthzMode == "aiplex-authz" {
		// Rust delegates AP resource authorization to the API after verifying
		// identity. Do not copy prompts into a body-independent edge check.
		route.TypedPerFilterConfig = map[string]*anypb.Any{filterExtAuthz: authzWithoutBodyBuffering()}
	}
	return append(routes, route)
}

func egressCalloutRoutes(req Request) []*routev3.Route {
	var routes []*routev3.Route
	if len(req.BrowserOrigins) > 0 {
		routes = append(routes, corsPreflightRoute("/api/v1/egress/", req))
	}
	route := &routev3.Route{Match: prefixMatch("/api/v1/egress/"), Action: clusterRoute(clusterAPI, seconds(30))}
	if req.AuthzMode == "aiplex-authz" {
		// Egress callout bodies up to 8 MiB are validated by aiplex-api after
		// ext_authz verifies caller identity without copying payloads into authz.
		route.TypedPerFilterConfig = map[string]*anypb.Any{filterExtAuthz: authzWithoutBodyBuffering()}
	}
	return append(routes, route)
}

func corsPolicy(origins []string) *anypb.Any {
	policy := &corsv3.CorsPolicy{
		AllowMethods:                 "GET, POST, PUT, PATCH, DELETE, OPTIONS",
		AllowHeaders:                 "Authorization, Content-Type, Accept, Cache-Control, Traceparent, X-Request-Id, Idempotency-Key, X-Goog-Api-Key, X-Api-Key, Api-Key, Anthropic-Version, Anthropic-Beta, X-Goog-Api-Client, X-Goog-User-Project",
		ExposeHeaders:                "X-Aiplex-Request-Id, X-Aiplex-Error-Code, X-Request-Id, Retry-After",
		AllowCredentials:             wrapperspb.Bool(false),
		MaxAge:                       "86400",
		ForwardNotMatchingPreflights: wrapperspb.Bool(false),
	}
	for _, origin := range origins {
		policy.AllowOriginStringMatch = append(policy.AllowOriginStringMatch, exactMatcher(origin))
	}
	return typedConfig(policy)
}

func corsPreflightRoute(prefix string, req Request) *routev3.Route {
	match := prefixMatch(prefix)
	match.Headers = []*routev3.HeaderMatcher{
		headerMatch(":method", exactMatcher("OPTIONS")),
		headerMatch("origin", regexMatcher(".+")),
		headerMatch("access-control-request-method", regexMatcher(".+")),
	}
	return &routev3.Route{Match: match, Action: clusterRoute(clusterAPI, seconds(10)), TypedPerFilterConfig: skipChecks(req, true)}
}

type publicDiscoveryMatcher struct {
	exactPath bool
	value     string
}

var publicDiscoveryMatchers = []publicDiscoveryMatcher{
	{exactPath: true, value: "/.well-known/aiplex-auth"},
	{value: "/.well-known/oauth-protected-resource/"},
	{value: "/mcp/client-metadata/"},
	{exactPath: true, value: "/join"}, // the page behind a join link
	{value: "/join/"},
}

func (m publicDiscoveryMatcher) routeMatch() *routev3.RouteMatch {
	match := prefixMatch(m.value)
	if m.exactPath {
		match = pathMatch(m.value)
	}
	match.Headers = getOrHead()
	return match
}

func publicDiscoveryRoutes(req Request) []*routev3.Route {
	var routes []*routev3.Route
	for _, m := range publicDiscoveryMatchers {
		routes = append(routes, &routev3.Route{Match: m.routeMatch(), Action: clusterRoute(clusterAPI, seconds(10)), TypedPerFilterConfig: skipChecks(req, false)})
	}
	return routes
}

func ingressHTTPFilters(req Request) []*hcmv3.HttpFilter {
	var filters []*hcmv3.HttpFilter
	if len(req.BrowserOrigins) > 0 {
		filters = append(filters, httpFilter(filterCORS, &corsv3.Cors{}))
	}
	if req.EnableIAP {
		filters = append(filters, httpFilter(filterJWTAuthn, ingressJWTAuthn(req)))
	}
	if req.AuthzMode != "none" {
		filters = append(filters, httpFilter(filterExtAuthz, ingressExtAuthz(req)))
	}
	if req.ExternalProcessing != nil {
		filters = append(filters, httpFilter(filterExtProc, ingressExtProc(*req.ExternalProcessing)))
	}
	return append(filters, routerFilter())
}

func ingressJWTAuthn(req Request) *jwtauthnv3.JwtAuthentication {
	cfg := &jwtauthnv3.JwtAuthentication{Providers: map[string]*jwtauthnv3.JwtProvider{iapProvider: {
		Issuer:              iapIssuer,
		Audiences:           []string{req.IAPAudience},
		FromHeaders:         []*jwtauthnv3.JwtHeader{{Name: iapJWTHeader}},
		Forward:             true,
		JwksSourceSpecifier: iapRemoteJWKS(),
	}}}
	for _, path := range []string{"/healthz", "/readyz"} {
		match := pathMatch(path)
		match.Headers = getOrHead()
		cfg.Rules = append(cfg.Rules, &jwtauthnv3.RequirementRule{Match: match})
	}
	if !req.RequireAccessPoint {
		for _, m := range publicDiscoveryMatchers {
			cfg.Rules = append(cfg.Rules, &jwtauthnv3.RequirementRule{Match: m.routeMatch()})
		}
	}
	cfg.Rules = append(cfg.Rules, &jwtauthnv3.RequirementRule{Match: prefixMatch("/"), RequirementType: requireIAP()})
	return cfg
}

func ingressExtAuthz(req Request) *authzv3.ExtAuthz {
	pathPrefix := "/authorize"
	if req.AuthzMode == "aiplex-api" {
		pathPrefix = "/internal/envoy/authorize"
	}
	// ExtAuthz.allowed_headers replaces the deprecated
	// http_service.authorization_request.allowed_headers with the same HTTP
	// semantics (Host, Method, Path, Content-Length and Authorization are
	// always added for an HTTP authorization server).
	allowed := []string{"authorization", "x-goog-iap-jwt-assertion", "traceparent", "x-request-id", "content-type"}
	if req.AuthzMode == "aiplex-api" {
		// Native SDKs carry the AIPlex caller token in their own key
		// header. The API applies the same path-bound normalization and
		// ambiguity checks to the original authorization-request suffix.
		allowed = append(allowed, "x-api-key", "x-goog-api-key", "api-key", "anthropic-version")
	}
	cfg := &authzv3.ExtAuthz{
		TransportApiVersion: corev3.ApiVersion_V3,
		FailureModeAllow:    false,
		AllowedHeaders:      exactList(allowed...),
		Services: &authzv3.ExtAuthz_HttpService{HttpService: &authzv3.HttpService{
			ServerUri: &corev3.HttpUri{
				Uri:              req.AuthzUpstream,
				HttpUpstreamType: &corev3.HttpUri_Cluster{Cluster: clusterAuthz},
				Timeout:          seconds(2),
			},
			PathPrefix: pathPrefix,
			AuthorizationResponse: &authzv3.AuthorizationResponse{
				AllowedUpstreamHeaders: exactList("x-jwt-sub", "x-aiplex-caller-kind", "x-aiplex-tenant"),
			},
		}},
	}
	if req.AuthzMode == "aiplex-authz" {
		cfg.WithRequestBody = &authzv3.BufferSettings{MaxRequestBytes: 65536, AllowPartialMessage: false, PackAsBytes: true}
	}
	return cfg
}

func ingressExtProc(c ExternalProcessing) *extprocv3.ExternalProcessor {
	// Neither caller credentials nor unsigned identity claims are sent to the
	// inspector. Omit :path too: its query can carry provider credentials or
	// signed upload tokens. Bind templates from operator configuration;
	// an arbitrary inbound tenant header must never select another policy.
	mode := &extprocv3.ProcessingMode{
		RequestHeaderMode:   extprocv3.ProcessingMode_SEND,
		RequestBodyMode:     extprocv3.ProcessingMode_BUFFERED,
		RequestTrailerMode:  extprocv3.ProcessingMode_SKIP,
		ResponseHeaderMode:  extprocv3.ProcessingMode_SKIP,
		ResponseBodyMode:    extprocv3.ProcessingMode_NONE,
		ResponseTrailerMode: extprocv3.ProcessingMode_SKIP,
	}
	if c.ResponseMode == ResponseBuffer {
		mode.ResponseHeaderMode = extprocv3.ProcessingMode_SEND
		mode.ResponseBodyMode = extprocv3.ProcessingMode_BUFFERED
	}
	return &extprocv3.ExternalProcessor{
		GrpcService:            envoyGRPC(clusterExtProc, seconds(0)),
		MessageTimeout:         millis(c.TimeoutMS),
		FailureModeAllow:       false,
		ObservabilityMode:      false,
		AllowModeOverride:      false,
		DisableClearRouteCache: true,
		MutationRules: &mutationrulesv3.HeaderMutationRules{
			DisallowAll:     wrapperspb.Bool(true),
			DisallowIsError: wrapperspb.Bool(true),
		},
		ForwardRules: &extprocv3.HeaderForwardingRules{
			AllowedHeaders: exactList(":method", ":status", "content-type", "content-encoding", "accept", "x-request-id"),
		},
		ProcessingMode: mode,
	}
}

func envoyGRPC(cluster string, timeout *durationpb.Duration) *corev3.GrpcService {
	return &corev3.GrpcService{
		TargetSpecifier: &corev3.GrpcService_EnvoyGrpc_{EnvoyGrpc: &corev3.GrpcService_EnvoyGrpc{ClusterName: cluster}},
		Timeout:         timeout,
	}
}

func ingressClusters(req Request, upHost string, upPort int, upTLS bool, authzHost string, authzPort int, authzTLS bool) []*clusterv3.Cluster {
	clusters := []*clusterv3.Cluster{upstreamCluster(clusterAPI, upHost, upPort, upTLS, false)}
	if req.AuthzMode != "none" {
		clusters = append(clusters, upstreamCluster(clusterAuthz, authzHost, authzPort, authzTLS, false))
	}
	if req.ExternalProcessing != nil {
		host, port, tls, _ := parseHostPort(req.ExternalProcessing.Upstream)
		clusters = append(clusters, upstreamCluster(clusterExtProc, host, port, tls, true))
	}
	if req.EnableIAP {
		clusters = append(clusters, upstreamCluster(iapJWKSCluster, "www.gstatic.com", 443, true, false))
	}
	return clusters
}
