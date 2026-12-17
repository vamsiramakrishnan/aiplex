package envoylite

import (
	"net"
	"time"

	accesslogv3 "github.com/envoyproxy/go-control-plane/envoy/config/accesslog/v3"
	clusterv3 "github.com/envoyproxy/go-control-plane/envoy/config/cluster/v3"
	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	endpointv3 "github.com/envoyproxy/go-control-plane/envoy/config/endpoint/v3"
	routev3 "github.com/envoyproxy/go-control-plane/envoy/config/route/v3"
	streamv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/access_loggers/stream/v3"
	authzv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/ext_authz/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/ext_proc/v3"
	jwtauthnv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/jwt_authn/v3"
	routerv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/router/v3"
	hcmv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/network/http_connection_manager/v3"
	tlsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/transport_sockets/tls/v3"
	upstreamshttpv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/upstreams/http/v3"
	matcherv3 "github.com/envoyproxy/go-control-plane/envoy/type/matcher/v3"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// Envoy extension names used across the generated bootstraps.
const (
	filterHCM         = "envoy.filters.network.http_connection_manager"
	filterCORS        = "envoy.filters.http.cors"
	filterJWTAuthn    = "envoy.filters.http.jwt_authn"
	filterExtAuthz    = "envoy.filters.http.ext_authz"
	filterExtProc     = "envoy.filters.http.ext_proc"
	filterRouter      = "envoy.filters.http.router"
	transportTLS      = "envoy.transport_sockets.tls"
	accessLogStdout   = "envoy.access_loggers.stdout"
	http2OptionsKey   = "envoy.extensions.upstreams.http.v3.HttpProtocolOptions"
	systemTrustBundle = "/etc/ssl/certs/ca-certificates.crt"
	iapJWKSURI        = "https://www.gstatic.com/iap/verify/public_key-jwk"
	iapIssuer         = "https://cloud.google.com/iap"
	iapJWTHeader      = "X-Goog-Iap-Jwt-Assertion"
	iapProvider       = "google_iap"
	iapJWKSCluster    = "google_iap_jwks"
)

func seconds(n int) *durationpb.Duration { return durationpb.New(time.Duration(n) * time.Second) }

func millis(n int) *durationpb.Duration { return durationpb.New(time.Duration(n) * time.Millisecond) }

func socketAddress(host string, port int) *corev3.Address {
	return &corev3.Address{Address: &corev3.Address_SocketAddress{SocketAddress: &corev3.SocketAddress{
		Address:       host,
		PortSpecifier: &corev3.SocketAddress_PortValue{PortValue: uint32(port)},
	}}}
}

func exactMatcher(value string) *matcherv3.StringMatcher {
	return &matcherv3.StringMatcher{MatchPattern: &matcherv3.StringMatcher_Exact{Exact: value}}
}

func regexMatcher(regex string) *matcherv3.StringMatcher {
	return &matcherv3.StringMatcher{MatchPattern: &matcherv3.StringMatcher_SafeRegex{SafeRegex: &matcherv3.RegexMatcher{Regex: regex}}}
}

func exactList(values ...string) *matcherv3.ListStringMatcher {
	list := &matcherv3.ListStringMatcher{}
	for _, v := range values {
		list.Patterns = append(list.Patterns, exactMatcher(v))
	}
	return list
}

func headerMatch(name string, m *matcherv3.StringMatcher) *routev3.HeaderMatcher {
	return &routev3.HeaderMatcher{Name: name, HeaderMatchSpecifier: &routev3.HeaderMatcher_StringMatch{StringMatch: m}}
}

// methodMatch restricts a route or JWT rule to GET and HEAD.
func getOrHead() []*routev3.HeaderMatcher {
	return []*routev3.HeaderMatcher{headerMatch(":method", regexMatcher("GET|HEAD"))}
}

func prefixMatch(prefix string) *routev3.RouteMatch {
	return &routev3.RouteMatch{PathSpecifier: &routev3.RouteMatch_Prefix{Prefix: prefix}}
}

func pathMatch(path string) *routev3.RouteMatch {
	return &routev3.RouteMatch{PathSpecifier: &routev3.RouteMatch_Path{Path: path}}
}

func clusterRoute(cluster string, timeout *durationpb.Duration) *routev3.Route_Route {
	return &routev3.Route_Route{Route: &routev3.RouteAction{
		ClusterSpecifier: &routev3.RouteAction_Cluster{Cluster: cluster},
		Timeout:          timeout,
	}}
}

func directResponse(status uint32, body string) *routev3.Route_DirectResponse {
	return &routev3.Route_DirectResponse{DirectResponse: &routev3.DirectResponseAction{
		Status: status,
		Body:   &corev3.DataSource{Specifier: &corev3.DataSource_InlineString{InlineString: body}},
	}}
}

func httpFilter(name string, config proto.Message) *hcmv3.HttpFilter {
	return &hcmv3.HttpFilter{Name: name, ConfigType: &hcmv3.HttpFilter_TypedConfig{TypedConfig: typedConfig(config)}}
}

func routerFilter() *hcmv3.HttpFilter { return httpFilter(filterRouter, &routerv3.Router{}) }

func disabledAuthz() *anypb.Any {
	return typedConfig(&authzv3.ExtAuthzPerRoute{Override: &authzv3.ExtAuthzPerRoute_Disabled{Disabled: true}})
}

func disabledProcessor() *anypb.Any {
	return typedConfig(&extprocv3.ExtProcPerRoute{Override: &extprocv3.ExtProcPerRoute_Disabled{Disabled: true}})
}

func disabledJWT() *anypb.Any {
	return typedConfig(&jwtauthnv3.PerRouteConfig{RequirementSpecifier: &jwtauthnv3.PerRouteConfig_Disabled{Disabled: true}})
}

// authzWithoutBodyBuffering authenticates a route without copying its body
// into the HTTP authorization request.
func authzWithoutBodyBuffering() *anypb.Any {
	return typedConfig(&authzv3.ExtAuthzPerRoute{Override: &authzv3.ExtAuthzPerRoute_CheckSettings{
		CheckSettings: &authzv3.CheckSettings{DisableRequestBodyBuffering: true},
	}})
}

func accessLog() []*accesslogv3.AccessLog {
	// URLs can contain provider keys, signed upload parameters, or private
	// resource names. Correlate by request ID without logging the raw target.
	format, _ := structpb.NewStruct(map[string]any{
		"ts":                "%START_TIME%",
		"method":            "%REQ(:METHOD)%",
		"upstream_cluster":  "%UPSTREAM_CLUSTER%",
		"status":            "%RESPONSE_CODE%",
		"duration_ms":       "%DURATION%",
		"request_id":        "%REQ(X-REQUEST-ID)%",
		"aiplex_request_id": "%RESP(X-AIPLEX-REQUEST-ID)%",
		"traceparent":       "%REQ(TRACEPARENT)%",
	})
	return []*accesslogv3.AccessLog{{
		Name: accessLogStdout,
		ConfigType: &accesslogv3.AccessLog_TypedConfig{TypedConfig: typedConfig(&streamv3.StdoutAccessLog{
			AccessLogFormat: &streamv3.StdoutAccessLog_LogFormat{LogFormat: &corev3.SubstitutionFormatString{
				Format: &corev3.SubstitutionFormatString_JsonFormat{JsonFormat: format},
			}},
		})},
	}}
}

func iapRemoteJWKS() *jwtauthnv3.JwtProvider_RemoteJwks {
	return &jwtauthnv3.JwtProvider_RemoteJwks{RemoteJwks: &jwtauthnv3.RemoteJwks{
		HttpUri: &corev3.HttpUri{
			Uri:              iapJWKSURI,
			HttpUpstreamType: &corev3.HttpUri_Cluster{Cluster: iapJWKSCluster},
			Timeout:          seconds(5),
		},
		CacheDuration: seconds(300),
	}}
}

func requireIAP() *jwtauthnv3.RequirementRule_Requires {
	return &jwtauthnv3.RequirementRule_Requires{Requires: &jwtauthnv3.JwtRequirement{
		RequiresType: &jwtauthnv3.JwtRequirement_ProviderName{ProviderName: iapProvider},
	}}
}

// upstreamCluster is a single-endpoint LOGICAL_DNS cluster. TLS clusters
// verify the server against the system trust bundle and an exact SAN; gRPC
// clusters speak HTTP/2.
func upstreamCluster(name, host string, port int, tls, grpc bool) *clusterv3.Cluster {
	c := &clusterv3.Cluster{
		Name:                          name,
		ClusterDiscoveryType:          &clusterv3.Cluster_Type{Type: clusterv3.Cluster_LOGICAL_DNS},
		ConnectTimeout:                seconds(5),
		PerConnectionBufferLimitBytes: wrapperspb.UInt32(connectionBufferBytes),
		LbPolicy:                      clusterv3.Cluster_ROUND_ROBIN,
		CircuitBreakers: &clusterv3.CircuitBreakers{Thresholds: []*clusterv3.CircuitBreakers_Thresholds{{
			MaxConnections:     wrapperspb.UInt32(1024),
			MaxPendingRequests: wrapperspb.UInt32(1024),
			MaxRequests:        wrapperspb.UInt32(2048),
		}}},
		OutlierDetection: outlierDetection(),
		LoadAssignment: &endpointv3.ClusterLoadAssignment{
			ClusterName: name,
			Endpoints: []*endpointv3.LocalityLbEndpoints{{LbEndpoints: []*endpointv3.LbEndpoint{{
				HostIdentifier: &endpointv3.LbEndpoint_Endpoint{Endpoint: &endpointv3.Endpoint{Address: socketAddress(host, port)}},
			}}}},
		},
	}
	if tls {
		isIP := net.ParseIP(host) != nil
		san := &tlsv3.SubjectAltNameMatcher{SanType: tlsv3.SubjectAltNameMatcher_DNS, Matcher: exactMatcher(host)}
		ctx := &tlsv3.UpstreamTlsContext{CommonTlsContext: &tlsv3.CommonTlsContext{
			ValidationContextType: &tlsv3.CommonTlsContext_ValidationContext{ValidationContext: &tlsv3.CertificateValidationContext{
				TrustedCa:                 &corev3.DataSource{Specifier: &corev3.DataSource_Filename{Filename: systemTrustBundle}},
				MatchTypedSubjectAltNames: []*tlsv3.SubjectAltNameMatcher{san},
			}},
		}}
		if isIP {
			san.SanType = tlsv3.SubjectAltNameMatcher_IP_ADDRESS
		} else {
			ctx.Sni = host
		}
		c.TransportSocket = &corev3.TransportSocket{Name: transportTLS, ConfigType: &corev3.TransportSocket_TypedConfig{TypedConfig: typedConfig(ctx)}}
	}
	if grpc {
		c.TypedExtensionProtocolOptions = map[string]*anypb.Any{http2OptionsKey: typedConfig(&upstreamshttpv3.HttpProtocolOptions{
			UpstreamProtocolOptions: &upstreamshttpv3.HttpProtocolOptions_ExplicitHttpConfig_{ExplicitHttpConfig: &upstreamshttpv3.HttpProtocolOptions_ExplicitHttpConfig{
				ProtocolConfig: &upstreamshttpv3.HttpProtocolOptions_ExplicitHttpConfig_Http2ProtocolOptions{Http2ProtocolOptions: upstreamHTTP2Options()},
			}},
		})}
	}
	return c
}
