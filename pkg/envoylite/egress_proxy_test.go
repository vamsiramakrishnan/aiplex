package envoylite

import (
	"slices"
	"strings"
	"testing"

	clusterv3 "github.com/envoyproxy/go-control-plane/envoy/config/cluster/v3"
	routev3 "github.com/envoyproxy/go-control-plane/envoy/config/route/v3"
	authzv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/ext_authz/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/ext_proc/v3"
	jwtauthnv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/jwt_authn/v3"
	hcmv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/network/http_connection_manager/v3"
	tlsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/transport_sockets/tls/v3"
	upstreamshttpv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/upstreams/http/v3"
)

func TestEgressProxyDefaultsAreDefensiveCopies(t *testing.T) {
	exempt := DefaultExemptAuthHosts()
	wantExempt := []string{
		"sts.googleapis.com",
		"oauth2.googleapis.com",
		"accounts.google.com",
		"iamcredentials.googleapis.com",
	}
	if !slices.Equal(exempt, wantExempt) {
		t.Fatalf("DefaultExemptAuthHosts() = %v, want %v", exempt, wantExempt)
	}
	exempt[0] = "mutated.example.com"
	if DefaultExemptAuthHosts()[0] != "sts.googleapis.com" {
		t.Fatal("DefaultExemptAuthHosts leaked mutable backing slice")
	}

	governed := DefaultGovernedEgressHosts()
	wantGoverned := []string{
		"businessaicode.googleapis.com",
		"cloudcode-pa.googleapis.com",
		"generativelanguage.googleapis.com",
		"aiplatform.googleapis.com",
		"api.anthropic.com",
		"api.openai.com",
	}
	if !slices.Equal(governed, wantGoverned) {
		t.Fatalf("DefaultGovernedEgressHosts() = %v, want %v", governed, wantGoverned)
	}
	governed[0] = "mutated.example.com"
	if DefaultGovernedEgressHosts()[0] != "businessaicode.googleapis.com" {
		t.Fatal("DefaultGovernedEgressHosts leaked mutable backing slice")
	}
}

func TestEgressProxyBootstrapDefaultsAndProtobufValidation(t *testing.T) {
	bootstrap, hcm, bundle := decodeBootstrap(t, Request{
		Name:       "corp-egress",
		ListenPort: 10443,
		AdminPort:  9902,
		EgressProxy: &EgressProxy{
			ExtProcUpstream: "https://egress-extproc.internal:9443",
		},
	})
	if len(bundle.Artifacts) != 1 || bundle.Artifacts[0].Path != "envoy.yaml" {
		t.Fatalf("unexpected standalone artifacts: %+v", bundle.Artifacts)
	}
	if len(bundle.Notes) == 0 {
		t.Fatal("expected operational notes on EgressProxy bundle")
	}
	if len(hcm.UpgradeConfigs) != 0 {
		t.Fatal("EgressProxy must not enable WebSocket upgrades")
	}
	if got := bootstrap.StaticResources.Listeners[0].GetPerConnectionBufferLimitBytes().GetValue(); got != 1<<20 {
		t.Fatalf("per_connection_buffer_limit_bytes = %d, want %d", got, 1<<20)
	}
	for _, vh := range hcm.GetRouteConfig().GetVirtualHosts() {
		want := uint64(0)
		if strings.HasPrefix(vh.GetName(), "governed_") {
			want = 8 << 20
		}
		if got := vh.GetRequestBodyBufferLimit().GetValue(); got != want {
			t.Fatalf("%s request_body_buffer_limit = %d, want %d", vh.GetName(), got, want)
		}
	}
	if got := hcm.GetStreamIdleTimeout().AsDuration().Seconds(); got != 1800 {
		t.Fatalf("stream_idle_timeout = %v, want 1800s", got)
	}
	if !hcm.GetUseRemoteAddress().GetValue() || !hcm.GetNormalizePath().GetValue() || !hcm.GetMergeSlashes() || hcm.GetPathWithEscapedSlashesAction().String() != "REJECT_REQUEST" {
		t.Fatal("EgressProxy HCM missing hardened path/remote-address defaults")
	}

	wantFilters := []string{"envoy.filters.http.ext_proc", "envoy.filters.http.router"}
	if got := filterNames(hcm.HttpFilters); !slices.Equal(got, wantFilters) {
		t.Fatalf("http_filters = %v, want %v", got, wantFilters)
	}

	processor := unmarshalExtProc(t, hcm.HttpFilters[0])
	assertProcessorContract(t, processor, 5000, "", []string{"envoy.filters.http.ext_authz", "envoy.filters.http.jwt_authn"})

	vhosts := hcm.GetRouteConfig().GetVirtualHosts()
	wantVHCount := len(DefaultExemptAuthHosts()) + len(DefaultGovernedEgressHosts()) + 1
	if len(vhosts) != wantVHCount {
		t.Fatalf("virtual_hosts = %d, want %d", len(vhosts), wantVHCount)
	}
	catchAll := vhosts[len(vhosts)-1]
	if !slices.Equal(catchAll.GetDomains(), []string{"*"}) || catchAll.GetRoutes()[0].GetDirectResponse().GetStatus() != 403 {
		t.Fatalf("expected fail-closed catch-all 403 virtual host, got %+v", catchAll)
	}
	var catchAllProc extprocv3.ExtProcPerRoute
	if err := catchAll.GetRoutes()[0].GetTypedPerFilterConfig()["envoy.filters.http.ext_proc"].UnmarshalTo(&catchAllProc); err != nil || !catchAllProc.GetDisabled() {
		t.Fatalf("catch-all route must disable ext_proc: err=%v cfg=%+v", err, &catchAllProc)
	}

	clustersByName := map[string]*clusterv3.Cluster{}
	for _, c := range bootstrap.StaticResources.Clusters {
		clustersByName[c.Name] = c
	}
	if clustersByName["aiplex_api"] != nil || clustersByName["aiplex_authz"] != nil {
		t.Fatal("default EgressProxy with authz_mode=none must not emit unused ingress/authz clusters")
	}
	assertHTTP2TLSCluster(t, clustersByName["aiplex_egress_ext_proc"], "egress-extproc.internal", 9443, true)
	for _, host := range DefaultExemptAuthHosts() {
		assertHTTP2TLSCluster(t, clustersByName[egressClusterName(host)], host, 443, false)
	}
	for _, host := range DefaultGovernedEgressHosts() {
		assertHTTP2TLSCluster(t, clustersByName[egressClusterName(host)], host, 443, false)
	}
}

func TestEgressProxyWithIAPOverridesAndDockerCompose(t *testing.T) {
	req := Request{
		Name:         "egress-compose",
		Mode:         ModeDockerSidecar,
		ListenPort:   10001,
		AdminPort:    9903,
		AuthzMode:    "none",
		EnableIAP:    true,
		IAPAudience:  "/projects/123/global/backendServices/456",
		EnableOTLP:   true,
		OTLPEndpoint: "http://otel:4318",
		EgressProxy: &EgressProxy{
			ExtProcUpstream:          "http://127.0.0.1:9090",
			TimeoutMS:                2500,
			MaxRequestBodyBytes:      4 << 20,
			StreamIdleTimeoutSeconds: 900,
			ExemptAuthHosts:          []string{"STS.GoogleAPIs.com", "sts.googleapis.com"},
			GovernedHosts:            []string{"API.OpenAI.com", "api.anthropic.com", "api.openai.com"},
			UpstreamOverrides: map[string]string{
				"API.OpenAI.com":     "http://127.0.0.1:18080",
				"sts.googleapis.com": "https://mock-sts.internal:8443",
			},
			IdentityHeader:     "  X-Aiplex-Workload-Id  ",
			MetadataNamespaces: []string{"envoy.filters.http.ext_authz", "aiplex.custom"},
		},
	}

	bootstrap, hcm, bundle := decodeBootstrap(t, req)
	if len(bundle.Artifacts) != 2 || bundle.Artifacts[1].Path != "docker-compose.envoylite.yaml" {
		t.Fatalf("unexpected compose artifacts: %+v", bundle.Artifacts)
	}
	compose := bundle.Artifacts[1].Content
	for _, want := range []string{
		"aiplex-egress-extproc:",
		"ghcr.io/vamsiramakrishnan/aiplex-egress-extproc:latest",
		`AIPLEX_EGRESS_AIPLEX_URL: "http://aiplex-api:8080"`,
		`AIPLEX_EGRESS_LISTEN_ADDR: "0.0.0.0:9090"`,
		`AIPLEX_EGRESS_HEALTH_ADDR: "0.0.0.0:9444"`,
		`AIPLEX_EGRESS_EVALUATE_TIMEOUT: "2.5s"`,
		`AIPLEX_EGRESS_SETTLE_TIMEOUT: "2.5s"`,
		`AIPLEX_EGRESS_PROXY_ID: "egress-compose"`,
		`AIPLEX_EGRESS_IDENTITY_HEADER: "x-aiplex-workload-id"`,
		`AIPLEX_IAP_REQUIRED: "true"`,
	} {
		if !strings.Contains(compose, want) {
			t.Fatalf("docker-compose.envoylite.yaml missing %q:\n%s", want, compose)
		}
	}

	// Listening on default health port 9444 shifts health address to 9445 automatically.
	req9444 := req
	ep9444 := *req.EgressProxy
	ep9444.ExtProcUpstream = "http://127.0.0.1:9444"
	req9444.EgressProxy = &ep9444
	bundle9444, err := Render(req9444)
	if err != nil {
		t.Fatalf("Render port 9444 compose: %v", err)
	}
	if !strings.Contains(bundle9444.Artifacts[1].Content, `AIPLEX_EGRESS_HEALTH_ADDR: "0.0.0.0:9445"`) {
		t.Fatalf("expected port 9444 listener to shift health addr to 9445:\n%s", bundle9444.Artifacts[1].Content)
	}

	wantFilters := []string{
		"envoy.filters.http.jwt_authn",
		"envoy.filters.http.ext_proc",
		"envoy.filters.http.router",
	}
	if got := filterNames(hcm.HttpFilters); !slices.Equal(got, wantFilters) {
		t.Fatalf("http_filters = %v, want %v", got, wantFilters)
	}

	var jwtCfg jwtauthnv3.JwtAuthentication
	if err := hcm.HttpFilters[0].GetTypedConfig().UnmarshalTo(&jwtCfg); err != nil {
		t.Fatal(err)
	}
	if jwtCfg.GetProviders()["google_iap"].GetPayloadInMetadata() != "google_iap" {
		t.Fatal("expected google_iap JWT provider to populate dynamic metadata")
	}
	if jwtCfg.GetProviders()["google_iap"].GetForward() {
		t.Fatal("expected google_iap JWT forward=false so IAP assertion is not forwarded")
	}
	if len(jwtCfg.GetRules()) != 2 || jwtCfg.GetRules()[0].GetRequires() != nil || jwtCfg.GetRules()[1].GetRequires().GetProviderName() != "google_iap" {
		t.Fatalf("expected exempt auth rule before google_iap rule, got %+v", jwtCfg.GetRules())
	}

	processor := unmarshalExtProc(t, hcm.HttpFilters[1])
	assertProcessorContract(t, processor, 2500, "x-aiplex-workload-id", []string{"envoy.filters.http.ext_authz", "aiplex.custom"})

	vhosts := hcm.GetRouteConfig().GetVirtualHosts()
	if len(vhosts) != 4 {
		t.Fatalf("expected 4 virtual hosts (1 exempt + 2 governed + 1 catch-all), got %d", len(vhosts))
	}

	exemptVH := vhosts[0]
	assertVirtualHostExempt(t, exemptVH, "sts.googleapis.com", true, false)

	assertVirtualHostGoverned(t, vhosts[1], "api.anthropic.com", "x-aiplex-workload-id", 900)
	assertVirtualHostGoverned(t, vhosts[2], "api.openai.com", "x-aiplex-workload-id", 900)

	clustersByName := map[string]*clusterv3.Cluster{}
	for _, c := range bootstrap.StaticResources.Clusters {
		clustersByName[c.Name] = c
	}
	if clustersByName["aiplex_authz"] != nil || clustersByName["google_iap_jwks"] == nil {
		t.Fatalf("expected no aiplex_authz cluster and present google_iap_jwks cluster: authz=%v jwks=%v", clustersByName["aiplex_authz"], clustersByName["google_iap_jwks"])
	}
	openAI := clustersByName["egress_api_openai_com"]
	if openAI == nil || openAI.TransportSocket != nil {
		t.Fatalf("expected loopback HTTP override for api.openai.com without TLS, got %+v", openAI)
	}
	if addr := openAI.GetLoadAssignment().GetEndpoints()[0].GetLbEndpoints()[0].GetEndpoint().GetAddress().GetSocketAddress(); addr.GetAddress() != "127.0.0.1" || addr.GetPortValue() != 18080 {
		t.Fatalf("unexpected override socket address: %+v", addr)
	}
	assertHTTP2TLSCluster(t, clustersByName["egress_sts_googleapis_com"], "mock-sts.internal", 8443, false)
}

func TestEgressProxyValidationRejectsUnsafeAndInvalidConfigs(t *testing.T) {
	badRequests := map[string]Request{
		"mutually exclusive with external_processing": {
			RequireAccessPoint: true,
			ExternalProcessing: &ExternalProcessing{Upstream: "https://proc.example:8443"},
			EgressProxy:        &EgressProxy{ExtProcUpstream: "https://egress.example:8443"},
		},
		"rejects envoy gateway mode": {
			Mode:        ModeEnvoyGateway,
			EgressProxy: &EgressProxy{ExtProcUpstream: "https://egress.example:8443"},
		},
		"empty ext_proc_upstream": {
			EgressProxy: &EgressProxy{},
		},
		"credentials in ext_proc_upstream": {
			EgressProxy: &EgressProxy{ExtProcUpstream: "https://user:topsecret@egress.example:8443"},
		},
		"plain http non-loopback ext_proc_upstream": {
			EgressProxy: &EgressProxy{ExtProcUpstream: "http://egress.example:9090"},
		},
		"plain http docker service name ext_proc_upstream": {
			Mode:        ModeDockerSidecar,
			EgressProxy: &EgressProxy{ExtProcUpstream: "http://aiplex-egress-extproc:9090"},
		},
		"timeout too high": {
			EgressProxy: &EgressProxy{ExtProcUpstream: "https://egress.example:8443", TimeoutMS: 30001},
		},
		"timeout negative": {
			EgressProxy: &EgressProxy{ExtProcUpstream: "https://egress.example:8443", TimeoutMS: -1},
		},
		"body too small": {
			EgressProxy: &EgressProxy{ExtProcUpstream: "https://egress.example:8443", MaxRequestBodyBytes: 512},
		},
		"body too large": {
			EgressProxy: &EgressProxy{ExtProcUpstream: "https://egress.example:8443", MaxRequestBodyBytes: 64<<20 + 1},
		},
		"idle timeout too small": {
			EgressProxy: &EgressProxy{ExtProcUpstream: "https://egress.example:8443", StreamIdleTimeoutSeconds: 59},
		},
		"idle timeout too large": {
			EgressProxy: &EgressProxy{ExtProcUpstream: "https://egress.example:8443", StreamIdleTimeoutSeconds: 86401},
		},
		"overlap with default exempt host": {
			EgressProxy: &EgressProxy{
				ExtProcUpstream: "https://egress.example:8443",
				GovernedHosts:   []string{"STS.GOOGLEAPIS.COM"},
			},
		},
		"explicit overlap between exempt and governed": {
			EgressProxy: &EgressProxy{
				ExtProcUpstream: "https://egress.example:8443",
				ExemptAuthHosts: []string{"auth.example.com"},
				GovernedHosts:   []string{"auth.example.com"},
			},
		},
		"override host not in exempt or governed": {
			EgressProxy: &EgressProxy{
				ExtProcUpstream:   "https://egress.example:8443",
				UpstreamOverrides: map[string]string{"unknown.example.com": "https://127.0.0.1:8443"},
			},
		},
		"override non-loopback http": {
			EgressProxy: &EgressProxy{
				ExtProcUpstream:   "https://egress.example:8443",
				UpstreamOverrides: map[string]string{"api.openai.com": "http://remote.example.com:8080"},
			},
		},
		"override invalid url": {
			EgressProxy: &EgressProxy{
				ExtProcUpstream:   "https://egress.example:8443",
				UpstreamOverrides: map[string]string{"api.openai.com": "https://api.openai.com/v1"},
			},
		},
		"metadata namespace whitespace": {
			EgressProxy: &EgressProxy{
				ExtProcUpstream:    "https://egress.example:8443",
				MetadataNamespaces: []string{"envoy filters"},
			},
		},
		"metadata namespace empty": {
			EgressProxy: &EgressProxy{
				ExtProcUpstream:    "https://egress.example:8443",
				MetadataNamespaces: []string{""},
			},
		},
		"metadata namespace non-ascii": {
			EgressProxy: &EgressProxy{
				ExtProcUpstream:    "https://egress.example:8443",
				MetadataNamespaces: []string{"envoy.filters.http.\x80"},
			},
		},
	}
	for name, req := range badRequests {
		t.Run(name, func(t *testing.T) {
			_, err := Render(req)
			if err == nil {
				t.Fatalf("expected Render to reject %s", name)
			}
			if strings.Contains(err.Error(), "topsecret") {
				t.Fatalf("error leaked secret: %v", err)
			}
		})
	}

	_, overlapErr := Render(Request{
		EgressProxy: &EgressProxy{
			ExtProcUpstream: "https://egress.example:8443",
			ExemptAuthHosts: []string{"accounts.google.com"},
			GovernedHosts:   []string{"accounts.google.com"},
		},
	})
	if overlapErr == nil || !strings.Contains(overlapErr.Error(), "host accounts.google.com cannot be both exempt and governed") {
		t.Fatalf("expected explicit overlap error message, got %v", overlapErr)
	}
}

func TestEgressProxyValidationRejectsBadHostnamesAndIdentityHeaders(t *testing.T) {
	badHosts := []string{
		"",
		"https://api.openai.com",
		"api.openai.com:443",
		"*.openai.com",
		"bad_host.example.com",
		" api.openai.com",
		"api.openai.com\n",
		"api.openai.com.",
		"127.0.0.1",
		"-bad.example.com",
	}
	for _, host := range badHosts {
		t.Run("exempt_"+host, func(t *testing.T) {
			if _, err := Render(Request{EgressProxy: &EgressProxy{
				ExtProcUpstream: "https://egress.example:8443",
				ExemptAuthHosts: []string{host},
			}}); err == nil {
				t.Fatalf("expected invalid exempt host %q to be rejected", host)
			}
		})
		t.Run("governed_"+host, func(t *testing.T) {
			if _, err := Render(Request{EgressProxy: &EgressProxy{
				ExtProcUpstream: "https://egress.example:8443",
				GovernedHosts:   []string{host},
			}}); err == nil {
				t.Fatalf("expected invalid governed host %q to be rejected", host)
			}
		})
	}

	badHeaders := []string{
		"Authorization",
		"proxy-authorization",
		"x-api-key",
		"X-Goog-Api-Key",
		"api-key",
		"cookie",
		"set-cookie",
		"host",
		"content-length",
		"transfer-encoding",
		":authority",
		":method",
		"   ",
		"bad header",
		"x-bad\n",
		"x-bad:val",
	}
	for _, hdr := range badHeaders {
		t.Run("header_"+hdr, func(t *testing.T) {
			if _, err := Render(Request{EgressProxy: &EgressProxy{
				ExtProcUpstream: "https://egress.example:8443",
				IdentityHeader:  hdr,
			}}); err == nil {
				t.Fatalf("expected invalid identity header %q to be rejected", hdr)
			}
		})
	}
}

func TestEgressProxyRejectsHTTPExtAuthzModes(t *testing.T) {
	for _, mode := range []string{"aiplex-authz", "aiplex-api"} {
		t.Run(mode, func(t *testing.T) {
			_, err := Render(Request{
				AuthzMode: mode,
				EgressProxy: &EgressProxy{
					ExtProcUpstream: "http://localhost:9090",
					ExemptAuthHosts: []string{"sts.googleapis.com"},
					GovernedHosts:   []string{"api.openai.com"},
				},
			})
			if err == nil || !strings.Contains(err.Error(), "authz_mode=none") {
				t.Fatalf("expected EgressProxy with authz_mode=%s to fail closed requiring authz_mode=none, got err=%v", mode, err)
			}
		})
	}
}

func filterNames(filters []*hcmv3.HttpFilter) []string {
	names := make([]string, 0, len(filters))
	for _, f := range filters {
		names = append(names, f.Name)
	}
	return names
}

func unmarshalExtProc(t *testing.T, f *hcmv3.HttpFilter) *extprocv3.ExternalProcessor {
	t.Helper()
	var processor extprocv3.ExternalProcessor
	if err := f.GetTypedConfig().UnmarshalTo(&processor); err != nil {
		t.Fatalf("unmarshal ext_proc: %v", err)
	}
	if err := processor.ValidateAll(); err != nil {
		t.Fatalf("ext_proc ValidateAll failed: %v", err)
	}
	return &processor
}

func assertProcessorContract(t *testing.T, p *extprocv3.ExternalProcessor, wantTimeoutMS int64, identityHeader string, wantNamespaces []string) {
	t.Helper()
	if p.GetGrpcService().GetEnvoyGrpc().GetClusterName() != "aiplex_egress_ext_proc" {
		t.Fatalf("unexpected ext_proc cluster: %+v", p.GetGrpcService())
	}
	if p.FailureModeAllow || p.ObservabilityMode || p.AllowModeOverride || !p.DisableClearRouteCache || p.DisableImmediateResponse {
		t.Fatal("ext_proc must enforce fail-closed synchronous inspection without mode/route bypass")
	}
	if got := p.GetMessageTimeout().AsDuration().Milliseconds(); got != wantTimeoutMS {
		t.Fatalf("message_timeout = %dms, want %dms", got, wantTimeoutMS)
	}
	if !p.GetMutationRules().GetDisallowSystem().GetValue() || !p.GetMutationRules().GetDisallowIsError().GetValue() {
		t.Fatal("mutation_rules must set disallow_system=true and disallow_is_error=true")
	}
	if p.GetMutationRules().GetDisallowAll().GetValue() {
		t.Fatal("EgressProxy must not set disallow_all=true because allow may strip identity_header or transform bodies")
	}
	if got := p.GetMetadataOptions().GetReceivingNamespaces().GetUntyped(); !slices.Equal(got, wantNamespaces) {
		t.Fatalf("receiving_namespaces = %v, want %v", got, wantNamespaces)
	}
	if got := p.GetMetadataOptions().GetForwardingNamespaces().GetUntyped(); !slices.Equal(got, wantNamespaces) {
		t.Fatalf("forwarding_namespaces = %v, want %v", got, wantNamespaces)
	}
	wantHeaders := []string{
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
	if identityHeader != "" {
		wantHeaders = append(wantHeaders, identityHeader)
	}
	gotHeaders := make([]string, 0, len(p.GetForwardRules().GetAllowedHeaders().GetPatterns()))
	for _, pat := range p.GetForwardRules().GetAllowedHeaders().GetPatterns() {
		h := pat.GetExact()
		switch h {
		case "authorization", "x-api-key", "x-goog-api-key", "cookie", "set-cookie":
			t.Fatalf("credential header %q must never be forwarded to ext_proc", h)
		}
		gotHeaders = append(gotHeaders, h)
	}
	if !slices.Equal(gotHeaders, wantHeaders) {
		t.Fatalf("forward_rules allowed_headers = %v, want %v", gotHeaders, wantHeaders)
	}
	pm := p.GetProcessingMode()
	if pm.RequestHeaderMode != extprocv3.ProcessingMode_SEND ||
		pm.RequestBodyMode != extprocv3.ProcessingMode_BUFFERED ||
		pm.RequestTrailerMode != extprocv3.ProcessingMode_SKIP ||
		pm.ResponseHeaderMode != extprocv3.ProcessingMode_SEND ||
		pm.ResponseBodyMode != extprocv3.ProcessingMode_STREAMED ||
		pm.ResponseTrailerMode != extprocv3.ProcessingMode_SKIP {
		t.Fatalf("unexpected processing_mode: %+v", pm)
	}
}

func assertHTTP2TLSCluster(t *testing.T, c *clusterv3.Cluster, wantHost string, wantPort uint32, wantHTTP2 bool) {
	t.Helper()
	if c == nil {
		t.Fatalf("missing cluster for %s:%d", wantHost, wantPort)
	}
	if c.GetType() != clusterv3.Cluster_LOGICAL_DNS {
		t.Fatalf("cluster %s type = %v, want LOGICAL_DNS", c.Name, c.GetType())
	}
	addr := c.GetLoadAssignment().GetEndpoints()[0].GetLbEndpoints()[0].GetEndpoint().GetAddress().GetSocketAddress()
	if addr.GetAddress() != wantHost || addr.GetPortValue() != wantPort {
		t.Fatalf("cluster %s address = %s:%d, want %s:%d", c.Name, addr.GetAddress(), addr.GetPortValue(), wantHost, wantPort)
	}
	if wantHTTP2 {
		raw := c.TypedExtensionProtocolOptions["envoy.extensions.upstreams.http.v3.HttpProtocolOptions"]
		if raw == nil {
			t.Fatalf("cluster %s missing HttpProtocolOptions", c.Name)
		}
		var hpo upstreamshttpv3.HttpProtocolOptions
		if err := raw.UnmarshalTo(&hpo); err != nil || hpo.GetExplicitHttpConfig().GetHttp2ProtocolOptions() == nil {
			t.Fatalf("cluster %s requires http2_protocol_options: err=%v hpo=%+v", c.Name, err, &hpo)
		}
	}
	var tls tlsv3.UpstreamTlsContext
	if err := c.GetTransportSocket().GetTypedConfig().UnmarshalTo(&tls); err != nil {
		t.Fatalf("cluster %s missing TLS context: %v", c.Name, err)
	}
	if tls.Sni != wantHost {
		t.Fatalf("cluster %s sni = %q, want %q", c.Name, tls.Sni, wantHost)
	}
	vc := tls.CommonTlsContext.GetValidationContext()
	if vc.GetTrustedCa().GetFilename() == "" || len(vc.MatchTypedSubjectAltNames) != 1 || vc.MatchTypedSubjectAltNames[0].Matcher.GetExact() != wantHost {
		t.Fatalf("cluster %s missing SAN/CA validation for %q: %+v", c.Name, wantHost, vc)
	}
}

func assertVirtualHostExempt(t *testing.T, vh *routev3.VirtualHost, host string, expectJWT, expectAuthz bool) {
	t.Helper()
	wantDomains := []string{host, host + ":*"}
	if !slices.Equal(vh.GetDomains(), wantDomains) {
		t.Fatalf("exempt vhost domains = %v, want %v", vh.GetDomains(), wantDomains)
	}
	rt := vh.GetRoutes()[0]
	if rt.GetMatch().GetPrefix() != "/" || rt.GetRoute().GetCluster() != egressClusterName(host) || rt.GetRoute().GetTimeout().AsDuration().Seconds() != 30 {
		t.Fatalf("unexpected exempt route for %s: %+v", host, rt)
	}
	perFilter := rt.GetTypedPerFilterConfig()
	var procCfg extprocv3.ExtProcPerRoute
	if err := perFilter["envoy.filters.http.ext_proc"].UnmarshalTo(&procCfg); err != nil || !procCfg.GetDisabled() {
		t.Fatalf("exempt route %s must disable ext_proc: err=%v", host, err)
	}
	if expectJWT {
		var jwtCfg jwtauthnv3.PerRouteConfig
		if err := perFilter["envoy.filters.http.jwt_authn"].UnmarshalTo(&jwtCfg); err != nil || !jwtCfg.GetDisabled() {
			t.Fatalf("exempt route %s must disable jwt_authn: err=%v", host, err)
		}
	}
	if expectAuthz {
		var authzCfg authzv3.ExtAuthzPerRoute
		if err := perFilter["envoy.filters.http.ext_authz"].UnmarshalTo(&authzCfg); err != nil || !authzCfg.GetDisabled() {
			t.Fatalf("exempt route %s must disable ext_authz: err=%v", host, err)
		}
	}
}

func assertVirtualHostGoverned(t *testing.T, vh *routev3.VirtualHost, host, identityHeader string, idleSec float64) {
	t.Helper()
	wantDomains := []string{host, host + ":*"}
	if !slices.Equal(vh.GetDomains(), wantDomains) {
		t.Fatalf("governed vhost domains = %v, want %v", vh.GetDomains(), wantDomains)
	}
	for _, hdr := range append(slices.Clone(egressStrippedIdentityHeaders), identityHeader) {
		if hdr == "" {
			continue
		}
		if !slices.Contains(vh.GetRequestHeadersToRemove(), hdr) {
			t.Fatalf("governed vhost %s missing request_headers_to_remove %q (got %v)", host, hdr, vh.GetRequestHeadersToRemove())
		}
	}
	if len(vh.GetResponseHeadersToAdd()) != 1 || vh.GetResponseHeadersToAdd()[0].GetHeader().GetKey() != "X-Accel-Buffering" || vh.GetResponseHeadersToAdd()[0].GetHeader().GetValue() != "no" {
		t.Fatalf("governed vhost %s missing X-Accel-Buffering: no", host)
	}
	rt := vh.GetRoutes()[0]
	if rt.GetMatch().GetPrefix() != "/" || rt.GetRoute().GetCluster() != egressClusterName(host) {
		t.Fatalf("unexpected governed route for %s: %+v", host, rt)
	}
	if rt.GetRoute().GetTimeout().AsDuration() != 0 || rt.GetRoute().GetIdleTimeout().AsDuration().Seconds() != idleSec {
		t.Fatalf("governed route %s timeout/idle_timeout mismatch: timeout=%v idle=%v", host, rt.GetRoute().GetTimeout(), rt.GetRoute().GetIdleTimeout())
	}
}

func TestEgressProxyTrustedIdentity(t *testing.T) {
	const host = "businessaicode.us-central1.rep.googleapis.com"
	bootstrap, hcm, bundle := decodeBootstrap(t, Request{EgressProxy: &EgressProxy{
		ExtProcUpstream:  "https://processor.example:9443",
		ExtAuthzUpstream: "https://identity.example:8443",
		TimeoutMS:        1250,
		GovernedHosts:    []string{host},
	}})
	if !strings.Contains(strings.Join(bundle.Notes, " "), "disclose Authorization") {
		t.Fatal("render must explain credential disclosure")
	}
	if got := filterNames(hcm.HttpFilters); !slices.Equal(got, []string{"envoy.filters.http.ext_authz", "envoy.filters.http.ext_proc", "envoy.filters.http.router"}) {
		t.Fatalf("unexpected filter chain %v", got)
	}
	var authz authzv3.ExtAuthz
	if err := hcm.HttpFilters[0].GetTypedConfig().UnmarshalTo(&authz); err != nil {
		t.Fatal(err)
	}
	if err := authz.ValidateAll(); err != nil {
		t.Fatal(err)
	}
	if authz.FailureModeAllow || authz.GetStatusOnError().GetCode() != 503 || !authz.ValidateMutations ||
		!authz.GetDecoderHeaderMutationRules().GetDisallowAll().GetValue() || !authz.GetDecoderHeaderMutationRules().GetDisallowIsError().GetValue() {
		t.Fatal("identity check must fail closed and prohibit request header mutations")
	}
	if patterns := authz.GetAllowedHeaders().GetPatterns(); len(patterns) != 1 || patterns[0].GetExact() != "authorization" || authz.WithRequestBody != nil {
		t.Fatal("identity service must only receive the provider authorization header and no body")
	}
	service := authz.GetGrpcService()
	if service.GetEnvoyGrpc().GetClusterName() != "aiplex_egress_ext_authz" || service.GetTimeout().AsDuration().Milliseconds() != 1250 {
		t.Fatalf("invalid identity gRPC service %v", service)
	}
	var identityCluster *clusterv3.Cluster
	for _, c := range bootstrap.StaticResources.Clusters {
		if c.Name == service.GetEnvoyGrpc().GetClusterName() {
			identityCluster = c
		}
	}
	assertHTTP2TLSCluster(t, identityCluster, "identity.example", 8443, true)
	processor := unmarshalExtProc(t, hcm.HttpFilters[1])
	assertProcessorContract(t, processor, 1250, "", []string{"envoy.filters.http.ext_authz"})
	if processor.GetMutationRules().GetDisallowExpression().GetRegex() != "^(authorization|proxy-authorization)$" {
		t.Fatal("ext_proc must not mutate native OAuth credentials")
	}

	vhosts := hcm.GetRouteConfig().GetVirtualHosts()
	exempt := DefaultExemptAuthHosts()
	slices.Sort(exempt)
	for i, h := range exempt {
		assertVirtualHostExempt(t, vhosts[i], h, false, true)
	}
	baic := vhosts[len(exempt)]
	assertVirtualHostGoverned(t, baic, host, "", 1800)
	if len(baic.GetRoutes()[0].GetTypedPerFilterConfig()) != 0 || slices.Contains(baic.GetRequestHeadersToRemove(), "authorization") {
		t.Fatal("governed route must require both checks and preserve native OAuth")
	}
	unknown := vhosts[len(exempt)+1].GetRoutes()[0]
	var disabled authzv3.ExtAuthzPerRoute
	if err := unknown.GetTypedPerFilterConfig()["envoy.filters.http.ext_authz"].UnmarshalTo(&disabled); err != nil || !disabled.GetDisabled() || unknown.GetDirectResponse().GetStatus() != 403 {
		t.Fatalf("unknown hosts must be denied without an identity check: %v", err)
	}
}

func TestEgressProxyRejectsUnsafeIdentityService(t *testing.T) {
	const host = "businessaicode.googleapis.com"
	for name, change := range map[string]func(*EgressProxy){
		"plaintext":             func(c *EgressProxy) { c.ExtAuthzUpstream = "http://identity.example:8443" },
		"credentials":           func(c *EgressProxy) { c.ExtAuthzUpstream = "https://user:topsecret@identity.example" },
		"path":                  func(c *EgressProxy) { c.ExtAuthzUpstream = "https://identity.example/check" },
		"default provider set":  func(c *EgressProxy) { c.GovernedHosts = nil },
		"unrelated provider":    func(c *EgressProxy) { c.GovernedHosts = []string{host, "api.openai.com"} },
		"lookalike":             func(c *EgressProxy) { c.GovernedHosts = []string{host + ".invalid"} },
		"nonstandard exemption": func(c *EgressProxy) { c.ExemptAuthHosts = []string{"api.example"} },
		"identity header":       func(c *EgressProxy) { c.IdentityHeader = "x-other-identity" },
		"extra metadata":        func(c *EgressProxy) { c.MetadataNamespaces = defaultEgressMetadataNamespaces() },
		"upstream override":     func(c *EgressProxy) { c.UpstreamOverrides = map[string]string{host: "https://other.example"} },
		"IAP":                   func(*EgressProxy) {},
	} {
		t.Run(name, func(t *testing.T) {
			c := &EgressProxy{ExtProcUpstream: "https://processor.example", ExtAuthzUpstream: "https://identity.example", GovernedHosts: []string{host}}
			change(c)
			_, err := Render(Request{EgressProxy: c, EnableIAP: name == "IAP", IAPAudience: "/projects/123/global/backendServices/456"})
			if err == nil || !strings.Contains(err.Error(), "ext_authz_upstream") || strings.Contains(err.Error(), "topsecret") {
				t.Fatalf("expected redacted identity config rejection, got %v", err)
			}
		})
	}
}

func TestEgressProxyDownstreamMTLS(t *testing.T) {
	cfg := &EgressProxy{ExtProcUpstream: "https://processor.example:9443"}
	defaults, _, _ := decodeBootstrap(t, Request{EgressProxy: cfg})
	if defaults.StaticResources.Listeners[0].FilterChains[0].TransportSocket != nil {
		t.Fatal("unexpected downstream TLS on an existing deployment")
	}
	cfg.DownstreamMTLS = true
	if _, err := Render(Request{Mode: ModeDockerSidecar, EgressProxy: cfg}); err == nil {
		t.Fatal("accepted a compose deployment without certificate mounts")
	}
	bootstrap, _, _ := decodeBootstrap(t, Request{EgressProxy: cfg})
	listener := bootstrap.StaticResources.Listeners[0]
	if len(listener.FilterChains) != 1 || listener.DefaultFilterChain != nil {
		t.Fatal("unexpected alternate listener path")
	}
	socket := listener.FilterChains[0].TransportSocket
	var tls tlsv3.DownstreamTlsContext
	if err := socket.GetTypedConfig().UnmarshalTo(&tls); err != nil {
		t.Fatal(err)
	}
	if err := tls.ValidateAll(); err != nil {
		t.Fatal(err)
	}
	ctx := tls.GetCommonTlsContext()
	certs := ctx.GetTlsCertificates()
	if socket.GetName() != "envoy.transport_sockets.tls" || !tls.GetRequireClientCertificate().GetValue() ||
		ctx.GetValidationContext().GetTrustedCa().GetFilename() != "/etc/envoy/mtls/ca.crt" ||
		ctx.GetTlsParams().GetTlsMinimumProtocolVersion() != tlsv3.TlsParameters_TLSv1_2 ||
		len(certs) != 1 || certs[0].GetCertificateChain().GetFilename() != "/etc/envoy/mtls/tls.crt" ||
		certs[0].GetPrivateKey().GetFilename() != "/etc/envoy/mtls/tls.key" {
		t.Fatal("incomplete downstream TLS policy")
	}
}

// The identity header carries the caller's AIPlex token. Token endpoints skip
// ext_proc, so Envoy itself must remove the header before they see it.
func TestEgressProxyStripsIdentityHeaderOnExemptHosts(t *testing.T) {
	_, hcm, _ := decodeBootstrap(t, Request{
		Name: "egress-strip",
		EgressProxy: &EgressProxy{
			ExtProcUpstream: "http://127.0.0.1:9443",
			IdentityHeader:  "x-aiplex-caller-token",
		},
	})
	exempt := 0
	for _, vh := range hcm.GetRouteConfig().GetVirtualHosts() {
		if !strings.HasPrefix(vh.GetName(), "exempt_") {
			continue
		}
		exempt++
		if !slices.Contains(vh.GetRequestHeadersToRemove(), "x-aiplex-caller-token") {
			t.Fatalf("exempt vhost %s forwards the identity header: %v", vh.GetName(), vh.GetRequestHeadersToRemove())
		}
	}
	if exempt != len(DefaultExemptAuthHosts()) {
		t.Fatalf("exempt vhosts = %d, want %d", exempt, len(DefaultExemptAuthHosts()))
	}
}
