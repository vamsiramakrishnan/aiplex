package envoylite

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	bootstrapv3 "github.com/envoyproxy/go-control-plane/envoy/config/bootstrap/v3"
	clusterv3 "github.com/envoyproxy/go-control-plane/envoy/config/cluster/v3"
	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	_ "github.com/envoyproxy/go-control-plane/envoy/extensions/access_loggers/stream/v3"
	_ "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/cors/v3"
	_ "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/ext_authz/v3"
	_ "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/ext_proc/v3"
	_ "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/jwt_authn/v3"
	_ "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/router/v3"
	hcmv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/network/http_connection_manager/v3"
	downstreamconnsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/resource_monitors/downstream_connections/v3"
	fixedheapv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/resource_monitors/fixed_heap/v3"
	_ "github.com/envoyproxy/go-control-plane/envoy/extensions/transport_sockets/tls/v3"
	upstreamshttpv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/upstreams/http/v3"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/anypb"
	"gopkg.in/yaml.v3"
)

// configVariant is one distinct shape the generator can produce. The list is
// enumerated from the branches in Render: every mode, authorization mode,
// identity option, route restriction, browser policy, inspection response
// mode, egress identity source, upstream override and listener TLS option.
type configVariant struct {
	name string
	req  Request
}

const variantIAPAudience = "/projects/123/global/backendServices/456"

func configVariants() []configVariant {
	ingress := []configVariant{
		{"ingress-standalone-defaults", Request{}},
		{"ingress-standalone-authz-api", Request{AuthzMode: "aiplex-api"}},
		{"ingress-standalone-authz-none", Request{AuthzMode: "none"}},
		{"ingress-standalone-https-dns-upstreams", Request{AIPlexUpstream: "https://api.example.com", AuthzUpstream: "https://authz.example.com:8443"}},
		{"ingress-standalone-https-ip-upstreams", Request{AIPlexUpstream: "https://10.0.0.7:8443", AuthzMode: "aiplex-api"}},
		{"ingress-standalone-iap", Request{EnableIAP: true, IAPAudience: variantIAPAudience}},
		{"ingress-standalone-iap-authz-none", Request{AuthzMode: "none", EnableIAP: true, IAPAudience: variantIAPAudience}},
		{"ingress-standalone-access-point", Request{AccessPointID: "engineering"}},
		{"ingress-standalone-require-access-point", Request{RequireAccessPoint: true, AccessPointID: "engineering"}},
		{"ingress-standalone-require-any-access-point", Request{RequireAccessPoint: true, AuthzMode: "aiplex-api"}},
		{"ingress-standalone-egress-callout", Request{AllowEgressCallout: true}},
		{"ingress-standalone-require-ap-egress-callout", Request{RequireAccessPoint: true, AllowEgressCallout: true, AccessPointID: "engineering"}},
		{"ingress-standalone-browser-origins", Request{BrowserOrigins: []string{"https://antigravity.google", "http://localhost:3000"}, AllowEgressCallout: true}},
		{"ingress-standalone-browser-origins-iap-require-ap", Request{
			BrowserOrigins: []string{"https://console.example.com"}, EnableIAP: true, IAPAudience: variantIAPAudience,
			RequireAccessPoint: true, AccessPointID: "engineering", AllowEgressCallout: true,
		}},
		{"ingress-standalone-ext-proc-buffer", Request{
			AuthzMode: "aiplex-api", RequireAccessPoint: true, AccessPointID: "engineering",
			ExternalProcessing: &ExternalProcessing{Upstream: "https://inspector.example:8443"},
		}},
		{"ingress-standalone-ext-proc-passthrough-iap-browser", Request{
			AuthzMode: "aiplex-authz", RequireAccessPoint: true, EnableIAP: true, IAPAudience: variantIAPAudience,
			BrowserOrigins: []string{"https://console.example.com"},
			ExternalProcessing: &ExternalProcessing{
				Upstream: "http://127.0.0.1:9002", TimeoutMS: 1500, MaxBodyBytes: 1 << 20, ResponseMode: ResponseUninspected,
			},
		}},
		{"ingress-compose", Request{Mode: ModeDockerSidecar, EnableIAP: true, IAPAudience: variantIAPAudience, EnableOTLP: true, AccessPointID: "eng"}},
		{"ingress-compose-authz-api-require-ap", Request{Mode: ModeDockerSidecar, AuthzMode: "aiplex-api", RequireAccessPoint: true}},
		{"ingress-envoy-gateway-authz", Request{Name: "edge-gateway", Mode: ModeEnvoyGateway}},
		{"ingress-envoy-gateway-api", Request{Name: "edge-gateway", Mode: ModeEnvoyGateway, AuthzMode: "aiplex-api", ListenPort: 8443}},
	}
	egress := []configVariant{
		{"egress-standalone-defaults", Request{EgressProxy: &EgressProxy{ExtProcUpstream: "https://egress-extproc.internal:9443"}}},
		{"egress-standalone-identity-header", Request{EgressProxy: &EgressProxy{
			ExtProcUpstream: "http://127.0.0.1:9090", IdentityHeader: "X-Aiplex-Workload-Id",
			MetadataNamespaces: []string{"envoy.filters.http.ext_authz", "aiplex.custom"},
		}}},
		{"egress-standalone-overrides", Request{EgressProxy: &EgressProxy{
			ExtProcUpstream: "http://127.0.0.1:9090",
			UpstreamOverrides: map[string]string{
				"api.openai.com":     "http://127.0.0.1:18080",
				"sts.googleapis.com": "https://mock-sts.internal:8443",
				"api.anthropic.com":  "https://10.1.2.3:8443",
			},
		}}},
		{"egress-standalone-iap", Request{EnableIAP: true, IAPAudience: variantIAPAudience, EgressProxy: &EgressProxy{
			ExtProcUpstream: "https://egress-extproc.internal:9443", StreamIdleTimeoutSeconds: 900, MaxRequestBodyBytes: 4 << 20,
		}}},
		{"egress-standalone-trusted-identity", Request{EgressProxy: &EgressProxy{
			ExtProcUpstream: "https://processor.example:9443", ExtAuthzUpstream: "https://identity.example:8443",
			GovernedHosts: []string{"businessaicode.googleapis.com", "businessaicode.us-central1.rep.googleapis.com"},
		}}},
		{"egress-standalone-downstream-mtls", Request{EgressProxy: &EgressProxy{
			ExtProcUpstream: "https://processor.example:9443", DownstreamMTLS: true,
		}}},
		// The Helm chart's default (deploy/helm/aiplex/templates/egress.yaml).
		{"egress-helm-chart-default", Request{
			Name: "aiplex-egress", ListenPort: 8080, AdminPort: 9901,
			AIPlexUpstream: "http://aiplex-api.aiplex-system.svc.cluster.local:8080",
			EgressProxy: &EgressProxy{
				ExtProcUpstream: "http://127.0.0.1:9443", IdentityHeader: "x-aiplex-caller-token",
				GovernedHosts: DefaultGovernedEgressHosts(), ExemptAuthHosts: DefaultExemptAuthHosts(),
			},
		}},
		{"egress-compose-iap", Request{Mode: ModeDockerSidecar, EnableIAP: true, IAPAudience: variantIAPAudience, EnableOTLP: true, AccessPointID: "eng",
			EgressProxy: &EgressProxy{ExtProcUpstream: "http://127.0.0.1:9090", TimeoutMS: 2500}}},
	}
	return append(ingress, egress...)
}

// TestEveryVariantIsAValidTypedEnvoyBootstrap decodes each generated
// bootstrap with Envoy's generated protobuf schema. Unknown fields, unresolved
// Any types, protoc-gen-validate constraint violations (including inside
// typed Any configs, which Bootstrap.ValidateAll does not descend into) and
// deprecated fields all fail.
func TestEveryVariantIsAValidTypedEnvoyBootstrap(t *testing.T) {
	seen := map[string]bool{}
	for _, v := range configVariants() {
		t.Run(v.name, func(t *testing.T) {
			bundle, err := Render(v.req)
			if err != nil {
				t.Fatalf("render: %v", err)
			}
			if bundle.Artifacts[0].Path != "envoy.yaml" {
				t.Fatalf("first artifact = %s", bundle.Artifacts[0].Path)
			}
			content := bundle.Artifacts[0].Content
			if seen[content] {
				t.Fatal("variant renders the same bootstrap as another variant; it covers no new branch")
			}
			seen[content] = true
			mustDecodeTypedBootstrap(t, content)
		})
	}
}

func mustDecodeTypedBootstrap(t *testing.T, content string) *bootstrapv3.Bootstrap {
	t.Helper()
	bootstrap, err := decodeTypedBootstrap(content)
	if err != nil {
		t.Fatalf("%v\n%s", err, content)
	}
	return bootstrap
}

func decodeTypedBootstrap(content string) (*bootstrapv3.Bootstrap, error) {
	var tree any
	if err := yaml.Unmarshal([]byte(content), &tree); err != nil {
		return nil, fmt.Errorf("invalid YAML: %w", err)
	}
	raw, err := json.Marshal(tree)
	if err != nil {
		return nil, fmt.Errorf("YAML is not representable as JSON: %w", err)
	}
	bootstrap := &bootstrapv3.Bootstrap{}
	// DiscardUnknown stays false: an unknown or misspelled field fails here.
	if err := (protojson.UnmarshalOptions{}).Unmarshal(raw, bootstrap); err != nil {
		return nil, fmt.Errorf("invalid Envoy bootstrap: %w", err)
	}
	if err := validateTypedMessage(bootstrap.ProtoReflect(), "bootstrap"); err != nil {
		return nil, err
	}
	return bootstrap, nil
}

func TestTypedValidationRejectsSchemaErrors(t *testing.T) {
	bundle, err := Render(Request{})
	if err != nil {
		t.Fatal(err)
	}
	valid := bundle.Artifacts[0].Content
	cases := map[string]string{
		"unknown field":         strings.Replace(valid, "stat_prefix:", "stat_prefixx:", 1),
		"unresolved typed Any":  strings.Replace(valid, "filters.http.router.v3.Router", "filters.http.router.v3.Nope", 1),
		"nested PGV constraint": strings.Replace(valid, "timeout: 2s", "timeout: -2s", 1),
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			if content == valid {
				t.Fatal("mutation did not apply; update the test")
			}
			if _, err := decodeTypedBootstrap(content); err == nil {
				t.Fatal("invalid bootstrap passed typed validation")
			}
		})
	}
}

// Render never emits a bootstrap that fails typed validation.
func TestRenderBootstrapYAMLRefusesInvalidConfig(t *testing.T) {
	invalid := &bootstrapv3.Bootstrap{StaticResources: &bootstrapv3.Bootstrap_StaticResources{
		Clusters: []*clusterv3.Cluster{upstreamCluster("", "api.example.com", 443, true, false)},
	}}
	if out, err := renderBootstrapYAML("# invalid", invalid); err == nil || out != "" {
		t.Fatalf("invalid cluster rendered: %q", out)
	}
	unresolved := &bootstrapv3.Bootstrap{StaticResources: &bootstrapv3.Bootstrap_StaticResources{
		Clusters: []*clusterv3.Cluster{upstreamCluster("c", "api.example.com", 443, true, false)},
	}}
	unresolved.StaticResources.Clusters[0].TransportSocket.GetTypedConfig().TypeUrl = ""
	if _, err := renderBootstrapYAML("# unresolved", unresolved); err == nil {
		t.Fatal("unresolved typed config rendered")
	}
}

// TestEveryVariantCarriesResourceLimits checks the hardening every generated
// bootstrap must carry, on the typed decode of the emitted YAML.
func TestEveryVariantCarriesResourceLimits(t *testing.T) {
	for _, v := range configVariants() {
		t.Run(v.name, func(t *testing.T) {
			bundle, err := Render(v.req)
			if err != nil {
				t.Fatal(err)
			}
			b := mustDecodeTypedBootstrap(t, bundle.Artifacts[0].Content)
			assertOverloadManager(t, b, defaultMaxHeapBytes, defaultMaxDownstreamConnections)
			listener := b.StaticResources.Listeners[0]
			if got := listener.GetPerConnectionBufferLimitBytes().GetValue(); got != connectionBufferBytes {
				t.Fatalf("listener per_connection_buffer_limit_bytes = %d", got)
			}
			hcm := &hcmv3.HttpConnectionManager{}
			if err := listener.FilterChains[0].Filters[0].GetTypedConfig().UnmarshalTo(hcm); err != nil {
				t.Fatal(err)
			}
			assertDownstreamLimits(t, hcm)
			for _, vh := range hcm.GetRouteConfig().GetVirtualHosts() {
				buffered := slices.ContainsFunc(hcm.HttpFilters, func(f *hcmv3.HttpFilter) bool { return f.Name == filterExtProc }) &&
					!(vh.Name == "deny_unknown_egress" || strings.HasPrefix(vh.Name, "exempt_"))
				limit := vh.GetRequestBodyBufferLimit().GetValue()
				if buffered != (limit != 0) {
					t.Fatalf("%s: ext_proc buffering=%v but request_body_buffer_limit=%d", vh.Name, buffered, limit)
				}
				if limit != 0 && limit < 1024 {
					t.Fatalf("%s: implausible body bound %d", vh.Name, limit)
				}
				if p := vh.GetRetryPolicy(); vh.Name != "deny_unknown_egress" && (p.GetRetryOn() != safeRetryOn || p.GetNumRetries().GetValue() != 1) {
					t.Fatalf("%s: retry policy %v may resend a delivered request", vh.Name, p)
				}
				for _, r := range vh.Routes {
					if r.GetRoute().GetRetryPolicy() != nil {
						t.Fatalf("%s: route-level retry policy overrides the safe policy", vh.Name)
					}
				}
			}
			for _, c := range b.StaticResources.Clusters {
				assertUpstreamLimits(t, c)
			}
		})
	}
}

func assertOverloadManager(t *testing.T, b *bootstrapv3.Bootstrap, heap uint64, conns int64) {
	t.Helper()
	om := b.GetOverloadManager()
	monitors := map[string]*anypb.Any{}
	for _, m := range om.GetResourceMonitors() {
		monitors[m.Name] = m.GetTypedConfig()
	}
	var fixed fixedheapv3.FixedHeapConfig
	if err := monitors["envoy.resource_monitors.fixed_heap"].UnmarshalTo(&fixed); err != nil || fixed.MaxHeapSizeBytes != heap {
		t.Fatalf("fixed_heap monitor = %v (%v), want %d", &fixed, err, heap)
	}
	var dc downstreamconnsv3.DownstreamConnectionsConfig
	if err := monitors["envoy.resource_monitors.global_downstream_max_connections"].UnmarshalTo(&dc); err != nil || dc.MaxActiveDownstreamConnections != conns {
		t.Fatalf("downstream connections monitor = %v (%v), want %d", &dc, err, conns)
	}
	actions := map[string]float64{}
	for _, a := range om.GetActions() {
		if len(a.Triggers) != 1 || a.Triggers[0].Name != "envoy.resource_monitors.fixed_heap" {
			t.Fatalf("action %s has unexpected triggers", a.Name)
		}
		actions[a.Name] = a.Triggers[0].GetThreshold().GetValue()
	}
	if actions["envoy.overload_actions.shrink_heap"] != shrinkHeapThreshold || actions["envoy.overload_actions.stop_accepting_requests"] != stopAcceptingRequestsThreshold {
		t.Fatalf("overload actions = %v", actions)
	}
}

func assertDownstreamLimits(t *testing.T, hcm *hcmv3.HttpConnectionManager) {
	t.Helper()
	common := hcm.GetCommonHttpProtocolOptions()
	h2 := hcm.GetHttp2ProtocolOptions()
	if hcm.GetMaxRequestHeadersKb().GetValue() != maxRequestHeadersKB ||
		hcm.GetRequestHeadersTimeout().AsDuration().Seconds() != requestHeadersTimeoutSecs ||
		common.GetHeadersWithUnderscoresAction() != corev3.HttpProtocolOptions_REJECT_REQUEST ||
		common.GetIdleTimeout().AsDuration().Seconds() != connectionIdleTimeoutSecs ||
		h2.GetMaxConcurrentStreams().GetValue() != http2MaxConcurrentStreams ||
		h2.GetInitialStreamWindowSize().GetValue() != http2InitialStreamWindow ||
		h2.GetInitialConnectionWindowSize().GetValue() != http2InitialConnectionWindow {
		t.Fatalf("downstream protocol limits missing: headers_kb=%v common=%v h2=%v", hcm.GetMaxRequestHeadersKb(), common, h2)
	}
	if !hcm.GetNormalizePath().GetValue() || !hcm.GetMergeSlashes() || hcm.GetPathWithEscapedSlashesAction() != hcmv3.HttpConnectionManager_REJECT_REQUEST {
		t.Fatal("path normalization missing")
	}
	if idle := hcm.GetStreamIdleTimeout().AsDuration().Seconds(); idle < 60 {
		t.Fatalf("stream_idle_timeout %vs would cut long model streams", idle)
	}
}

func assertUpstreamLimits(t *testing.T, c *clusterv3.Cluster) {
	t.Helper()
	if c.GetPerConnectionBufferLimitBytes().GetValue() != connectionBufferBytes {
		t.Fatalf("%s per_connection_buffer_limit_bytes = %v", c.Name, c.GetPerConnectionBufferLimitBytes())
	}
	od := c.GetOutlierDetection()
	if od.GetConsecutiveGatewayFailure().GetValue() == 0 || od.GetEnforcingConsecutiveGatewayFailure().GetValue() != 100 ||
		od.GetEnforcingConsecutive_5Xx().GetValue() != 0 || od.GetMaxEjectionPercent().GetValue() > 50 || od.GetMaxEjectionPercent() == nil {
		t.Fatalf("%s outlier detection = %v", c.Name, od)
	}
	if th := c.GetCircuitBreakers().GetThresholds(); len(th) != 1 || th[0].GetMaxConnections().GetValue() == 0 || th[0].GetMaxPendingRequests().GetValue() == 0 || th[0].GetMaxRequests().GetValue() == 0 {
		t.Fatalf("%s circuit breakers = %v", c.Name, th)
	}
	opts, ok := c.TypedExtensionProtocolOptions[http2OptionsKey]
	if !ok {
		return
	}
	var http upstreamshttpv3.HttpProtocolOptions
	if err := opts.UnmarshalTo(&http); err != nil {
		t.Fatal(err)
	}
	h2 := http.GetExplicitHttpConfig().GetHttp2ProtocolOptions()
	if h2.GetMaxConcurrentStreams().GetValue() != http2MaxConcurrentStreams || h2.GetInitialStreamWindowSize().GetValue() != http2InitialStreamWindow ||
		h2.GetInitialConnectionWindowSize().GetValue() != http2InitialConnectionWindow || h2.GetConnectionKeepalive().GetInterval().AsDuration().Seconds() != grpcKeepaliveIntervalSecs {
		t.Fatalf("%s upstream HTTP/2 limits = %v", c.Name, h2)
	}
}

func TestLimitsAreConfigurableAndBounded(t *testing.T) {
	for _, req := range []Request{
		{Limits: &Limits{MaxHeapBytes: 512 << 20, MaxDownstreamConnections: 2000}},
		{Limits: &Limits{MaxHeapBytes: 512 << 20, MaxDownstreamConnections: 2000}, EgressProxy: &EgressProxy{ExtProcUpstream: "http://127.0.0.1:9090"}},
	} {
		bundle, err := Render(req)
		if err != nil {
			t.Fatal(err)
		}
		assertOverloadManager(t, mustDecodeTypedBootstrap(t, bundle.Artifacts[0].Content), 512<<20, 2000)
	}
	for name, l := range map[string]Limits{
		"heap too small":       {MaxHeapBytes: 1 << 20},
		"heap too large":       {MaxHeapBytes: 1 << 40},
		"negative connections": {MaxDownstreamConnections: -1},
		"too many connections": {MaxDownstreamConnections: 1 << 30},
	} {
		t.Run(name, func(t *testing.T) {
			l := l
			if _, err := Render(Request{Limits: &l}); err == nil || !strings.Contains(err.Error(), "limits.") {
				t.Fatalf("accepted %+v: %v", l, err)
			}
		})
	}
}
