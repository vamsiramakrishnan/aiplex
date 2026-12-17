package envoylite

import (
	"encoding/json"
	"strings"
	"testing"

	bootstrapv3 "github.com/envoyproxy/go-control-plane/envoy/config/bootstrap/v3"
	_ "github.com/envoyproxy/go-control-plane/envoy/extensions/access_loggers/stream/v3"
	authzv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/ext_authz/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/ext_proc/v3"
	_ "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/jwt_authn/v3"
	_ "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/router/v3"
	hcmv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/network/http_connection_manager/v3"
	tlsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/transport_sockets/tls/v3"
	_ "github.com/envoyproxy/go-control-plane/envoy/extensions/upstreams/http/v3"
	"google.golang.org/protobuf/encoding/protojson"
	"gopkg.in/yaml.v3"
)

// Decode the whole emitted bootstrap with Envoy's generated schema. A valid
// YAML string containing the right substrings can still be an invalid Envoy
// configuration (wrong nesting, unknown fields, or unresolved Any types).
func decodeBootstrap(t *testing.T, req Request) (*bootstrapv3.Bootstrap, *hcmv3.HttpConnectionManager, Bundle) {
	t.Helper()
	bundle, err := Render(req)
	if err != nil {
		t.Fatal(err)
	}
	var tree map[string]any
	if err := yaml.Unmarshal([]byte(bundle.Artifacts[0].Content), &tree); err != nil {
		t.Fatalf("invalid YAML: %v", err)
	}
	raw, err := json.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	bootstrap := &bootstrapv3.Bootstrap{}
	if err := protojson.Unmarshal(raw, bootstrap); err != nil {
		t.Fatalf("invalid Envoy bootstrap: %v", err)
	}
	if err := bootstrap.ValidateAll(); err != nil {
		t.Fatalf("invalid Envoy constraints: %v", err)
	}
	hcm := &hcmv3.HttpConnectionManager{}
	if err := bootstrap.StaticResources.Listeners[0].FilterChains[0].Filters[0].GetTypedConfig().UnmarshalTo(hcm); err != nil {
		t.Fatal(err)
	}
	if err := hcm.ValidateAll(); err != nil {
		t.Fatal(err)
	}
	return bootstrap, hcm, bundle
}

func TestEnforcedIngressRoutesAndAuthzBodyCoverage(t *testing.T) {
	for _, mode := range []string{"aiplex-api", "aiplex-authz"} {
		t.Run(mode, func(t *testing.T) {
			_, hcm, _ := decodeBootstrap(t, Request{AuthzMode: mode, RequireAccessPoint: true, AccessPointID: "engineering"})
			routes := hcm.GetRouteConfig().VirtualHosts[0].Routes
			if len(routes) != 4 || routes[0].Match.GetPath() != "/healthz" || routes[1].Match.GetPath() != "/readyz" || routes[2].Match.GetPrefix() != "/ap/engineering/" || routes[3].GetDirectResponse().GetStatus() != 403 {
				t.Fatalf("unexpected enforced routes: %v", routes)
			}
			for _, route := range routes[:2] {
				if len(route.Match.Headers) != 1 || route.Match.Headers[0].Name != ":method" {
					t.Fatal("health exception must be limited to GET/HEAD")
				}
			}
			for _, f := range hcm.HttpFilters {
				if f.Name != "envoy.filters.http.ext_authz" {
					continue
				}
				authz := &authzv3.ExtAuthz{}
				if err := f.GetTypedConfig().UnmarshalTo(authz); err != nil {
					t.Fatal(err)
				}
				if mode == "aiplex-api" && authz.WithRequestBody != nil {
					t.Fatal("body-independent API authorization must not cap prompts at 64KiB")
				}
				if mode == "aiplex-api" {
					headers := map[string]bool{}
					for _, h := range authz.GetAllowedHeaders().GetPatterns() {
						headers[h.GetExact()] = true
					}
					for _, name := range []string{"authorization", "x-api-key", "x-goog-api-key", "api-key", "anthropic-version"} {
						if !headers[name] {
							t.Fatalf("native caller credential cannot reach API authorization: %s", name)
						}
					}
				}
				if mode == "aiplex-authz" {
					if authz.GetWithRequestBody().GetMaxRequestBytes() != 65536 {
						t.Fatal("legacy body-dependent authorization must retain its bound")
					}
					perRoute := &authzv3.ExtAuthzPerRoute{}
					if err := routes[2].TypedPerFilterConfig[f.Name].UnmarshalTo(perRoute); err != nil {
						t.Fatal(err)
					}
					if !perRoute.GetCheckSettings().GetDisableRequestBodyBuffering() {
						t.Fatal("AP requests must authenticate without copying large prompts into Rust authz")
					}
				}
			}
		})
	}
}

func TestExternalProcessingFailClosedAndCredentialIsolation(t *testing.T) {
	for _, responseMode := range []string{"", ResponseUninspected} {
		t.Run("response_"+responseMode, func(t *testing.T) {
			bootstrap, hcm, _ := decodeBootstrap(t, Request{
				AuthzMode: "aiplex-api", RequireAccessPoint: true, EnableIAP: true,
				IAPAudience:        "/projects/123/global/backendServices/456",
				ExternalProcessing: &ExternalProcessing{Upstream: "https://inspector.example:8443", ResponseMode: responseMode},
			})
			if len(hcm.UpgradeConfigs) != 0 {
				t.Fatal("HTTP message inspection cannot claim WebSocket message coverage")
			}
			wantOrder := []string{"envoy.filters.http.jwt_authn", "envoy.filters.http.ext_authz", "envoy.filters.http.ext_proc", "envoy.filters.http.router"}
			if len(hcm.HttpFilters) != len(wantOrder) {
				t.Fatalf("unexpected filter count: %d", len(hcm.HttpFilters))
			}
			for i, f := range hcm.HttpFilters {
				if f.Name != wantOrder[i] {
					t.Fatalf("inspection must follow authentication: %v", hcm.HttpFilters)
				}
			}
			processor := &extprocv3.ExternalProcessor{}
			if err := hcm.HttpFilters[2].GetTypedConfig().UnmarshalTo(processor); err != nil {
				t.Fatal(err)
			}
			if err := processor.ValidateAll(); err != nil {
				t.Fatal(err)
			}
			if processor.FailureModeAllow || processor.ObservabilityMode || processor.AllowModeOverride || !processor.DisableClearRouteCache || processor.DisableImmediateResponse {
				t.Fatal("processor must enforce synchronous decisions without route or mode bypass")
			}
			if processor.MessageTimeout.AsDuration().Milliseconds() != 2000 || processor.ProcessingMode.RequestBodyMode != extprocv3.ProcessingMode_BUFFERED {
				t.Fatal("request must be bounded and fully inspected")
			}
			if !processor.MutationRules.GetDisallowAll().GetValue() || !processor.MutationRules.GetDisallowIsError().GetValue() {
				t.Fatal("processor may not rewrite credentials or routing headers")
			}
			for _, p := range processor.ForwardRules.AllowedHeaders.Patterns {
				switch p.GetExact() {
				case ":method", ":status", "content-type", "content-encoding", "accept", "x-request-id":
				default:
					t.Fatalf("credential or unverified identity header forwarded: %v", p)
				}
			}
			wantBody := extprocv3.ProcessingMode_BUFFERED
			if responseMode == ResponseUninspected {
				wantBody = extprocv3.ProcessingMode_NONE
			}
			if processor.ProcessingMode.ResponseBodyMode != wantBody {
				t.Fatal("response coverage differs from explicit policy")
			}
			// The body bound is per stream on the virtual host; connection
			// buffers stay at 1 MiB instead of the body limit.
			if hcm.GetRouteConfig().VirtualHosts[0].GetRequestBodyBufferLimit().GetValue() != 8<<20 ||
				bootstrap.StaticResources.Listeners[0].GetPerConnectionBufferLimitBytes().GetValue() != 1<<20 {
				t.Fatal("missing inspection buffer bound")
			}
			for _, c := range bootstrap.StaticResources.Clusters {
				if c.Name == "aiplex_ext_proc" {
					if c.TypedExtensionProtocolOptions["envoy.extensions.upstreams.http.v3.HttpProtocolOptions"] == nil {
						t.Fatal("gRPC processor requires HTTP/2")
					}
					tls := &tlsv3.UpstreamTlsContext{}
					if err := c.TransportSocket.GetTypedConfig().UnmarshalTo(tls); err != nil {
						t.Fatal(err)
					}
					v := tls.CommonTlsContext.GetValidationContext()
					if v.GetTrustedCa().GetFilename() == "" || len(v.MatchTypedSubjectAltNames) != 1 || v.MatchTypedSubjectAltNames[0].Matcher.GetExact() != "inspector.example" {
						t.Fatal("HTTPS processor needs chain and destination-name verification")
					}
				}
			}
		})
	}
}

func TestRenderRefusesIncompleteEnforcementAndMalformedOrigins(t *testing.T) {
	for _, upstream := range []string{"https://user:secret@processor.example", "https://processor.example/rest", "https://processor.example?token=secret", "https://processor.example#fragment", "https://processor.example:", "https://processor.example:443oops", "http://processor.example:8080", "https://processor.example\nmalicious: value"} {
		t.Run(upstream, func(t *testing.T) {
			_, err := Render(Request{AuthzMode: "aiplex-api", RequireAccessPoint: true, ExternalProcessing: &ExternalProcessing{Upstream: upstream}})
			if err == nil {
				t.Fatal("unsafe or ambiguous processor origin accepted")
			}
			if strings.Contains(err.Error(), "secret") {
				t.Fatal("configuration error exposed credentials")
			}
		})
	}
	for name, req := range map[string]Request{
		"unrestricted ingress": {ExternalProcessing: &ExternalProcessing{Upstream: "https://processor.example"}},
		"no authorization":     {AuthzMode: "none", RequireAccessPoint: true, ExternalProcessing: &ExternalProcessing{Upstream: "https://processor.example"}},
		"unsupported gateway":  {Mode: ModeEnvoyGateway, RequireAccessPoint: true, ExternalProcessing: &ExternalProcessing{Upstream: "https://processor.example"}},
		"partial response":     {RequireAccessPoint: true, ExternalProcessing: &ExternalProcessing{Upstream: "https://processor.example", ResponseMode: "buffer_partial"}},
		"negative deadline":    {RequireAccessPoint: true, ExternalProcessing: &ExternalProcessing{Upstream: "https://processor.example", TimeoutMS: -1}},
		"unbounded body":       {RequireAccessPoint: true, ExternalProcessing: &ExternalProcessing{Upstream: "https://processor.example", MaxBodyBytes: 1 << 30}},
		"injected AP":          {AccessPointID: "eng/../other"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Render(req); err == nil {
				t.Fatal("incomplete enforcement accepted")
			}
		})
	}
}

func TestGatewayAPIAuthzDoesNotBufferBodies(t *testing.T) {
	b, err := Render(Request{Mode: ModeEnvoyGateway, AuthzMode: "aiplex-api"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.Artifacts[1].Content, "bodyToExtAuth") {
		t.Fatal("body-independent Gateway authorization must not reject large prompts")
	}
}

func TestComposeCarriesBackendEnforcement(t *testing.T) {
	_, _, bundle := decodeBootstrap(t, Request{Mode: ModeDockerSidecar, AuthzMode: "aiplex-api", RequireAccessPoint: true, EnableIAP: true, IAPAudience: "/projects/123/global/backendServices/456"})
	for _, setting := range []string{"AIPLEX_REQUIRE_ACCESS_POINT: \"true\"", "AIPLEX_IAP_REQUIRED: \"true\""} {
		if !strings.Contains(bundle.Artifacts[1].Content, setting) {
			t.Fatalf("edge restrictions omitted backend control %s", setting)
		}
	}
}

func TestComposeUsesContainerServiceOriginsAndConfiguredPorts(t *testing.T) {
	_, _, bundle := decodeBootstrap(t, Request{Mode: ModeDockerSidecar})
	for _, want := range []string{"address: \"aiplex-api\"", "address: \"aiplex-authz\"", "uri: \"http://aiplex-authz:9191\""} {
		if !strings.Contains(bundle.Artifacts[0].Content, want) {
			t.Fatalf("Compose must use service DNS, not another container's loopback: missing %s", want)
		}
	}
	_, _, custom := decodeBootstrap(t, Request{Mode: ModeDockerSidecar, AIPlexUpstream: "http://aiplex-api:8081", AuthzUpstream: "http://aiplex-authz:9192"})
	for _, want := range []string{"PORT: \"8081\"", "PORT: \"9192\""} {
		if !strings.Contains(custom.Artifacts[1].Content, want) {
			t.Fatalf("Compose service listen port must match the generated cluster: missing %s", want)
		}
	}
}
