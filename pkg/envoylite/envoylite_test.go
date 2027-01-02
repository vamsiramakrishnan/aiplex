package envoylite

import (
	"fmt"
	"strings"
	"testing"

	routev3 "github.com/envoyproxy/go-control-plane/envoy/config/route/v3"
	corsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/cors/v3"
	authzv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/ext_authz/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/ext_proc/v3"
	jwtauthnv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/jwt_authn/v3"
)

func TestRenderModes(t *testing.T) {
	b, err := Render(Request{
		Name:           "edge-prod",
		Mode:           ModeDockerSidecar,
		AIPlexUpstream: "http://aiplex-api:8080",
		AuthzMode:      "aiplex-authz",
		AuthzUpstream:  "http://aiplex-authz:9191",
		EnableIAP:      true,
		IAPAudience:    "/projects/123/global/backendServices/456",
		EnableOTLP:     true,
		AccessPointID:  "eng",
	})
	if err != nil {
		t.Fatalf("render docker sidecar: %v", err)
	}
	if len(b.Artifacts) != 2 {
		t.Fatalf("expected 2 artifacts, got %d", len(b.Artifacts))
	}
	envoy := b.Artifacts[0].Content
	for _, want := range []string{
		"failure_mode_allow: false",
		"X-Accel-Buffering",
		"X-Goog-Iap-Jwt-Assertion",
		"/projects/123/global/backendServices/456",
		"x-jwt-sub",
		"timeout: 0s",
	} {
		if !strings.Contains(envoy, want) {
			t.Fatalf("envoy.yaml missing %q", want)
		}
	}

	gw, err := Render(Request{
		Name:           "edge-k8s",
		Mode:           ModeEnvoyGateway,
		AIPlexUpstream: "http://aiplex-api:8080",
		AuthzMode:      "aiplex-api",
	})
	if err != nil {
		t.Fatalf("render envoy gateway: %v", err)
	}
	if len(gw.Artifacts) != 2 || !strings.Contains(gw.Artifacts[1].Content, "/internal/envoy/authorize") {
		t.Fatalf("unexpected gateway artifact: %+v", gw.Artifacts)
	}

	if _, err := Render(Request{EnableIAP: true}); err == nil {
		t.Fatalf("expected error when enable_iap=true without iap_audience")
	}
}

func TestBrowserOriginsAndPreflightBypass(t *testing.T) {
	req := Request{
		Name:               "browser-egress",
		Mode:               ModeStandalone,
		AuthzMode:          "aiplex-authz",
		EnableIAP:          true,
		IAPAudience:        "/projects/123/global/backendServices/456",
		RequireAccessPoint: true,
		AccessPointID:      "eng",
		AllowEgressCallout: true,
		ExternalProcessing: &ExternalProcessing{
			Upstream: "https://dlp.example.com:8443",
		},
		BrowserOrigins: []string{
			"https://App.Example.Com:443",
			"https://app.example.com",
			"https://app.example.com:8443",
			"http://localhost:3000",
			"http://localhost:80",
			"http://127.0.0.1:8080",
			"http://[::1]:5173",
		},
	}

	_, hcm, bundle := decodeBootstrap(t, req)
	if len(bundle.Notes) == 0 {
		t.Fatalf("expected operational notes on bundle")
	}

	// Verify HTTP filter order: cors MUST run before jwt_authn, ext_authz, ext_proc, and router.
	gotFilters := make([]string, 0, len(hcm.HttpFilters))
	for _, f := range hcm.HttpFilters {
		gotFilters = append(gotFilters, f.Name)
	}
	wantFilters := []string{
		"envoy.filters.http.cors",
		"envoy.filters.http.jwt_authn",
		"envoy.filters.http.ext_authz",
		"envoy.filters.http.ext_proc",
		"envoy.filters.http.router",
	}
	if len(gotFilters) != len(wantFilters) {
		t.Fatalf("http_filters = %v, want %v", gotFilters, wantFilters)
	}
	for i := range wantFilters {
		if gotFilters[i] != wantFilters[i] {
			t.Fatalf("http_filters[%d] = %q, want %q (all: %v)", i, gotFilters[i], wantFilters[i], gotFilters)
		}
	}

	vh := hcm.GetRouteConfig().GetVirtualHosts()[0]
	rawCors, ok := vh.GetTypedPerFilterConfig()["envoy.filters.http.cors"]
	if !ok {
		t.Fatalf("missing virtual host envoy.filters.http.cors policy")
	}
	var corsPolicy corsv3.CorsPolicy
	if err := rawCors.UnmarshalTo(&corsPolicy); err != nil {
		t.Fatalf("unmarshal CorsPolicy: %v", err)
	}
	gotOrigins := make([]string, 0, len(corsPolicy.GetAllowOriginStringMatch()))
	for _, m := range corsPolicy.GetAllowOriginStringMatch() {
		if m.GetExact() == "" || m.GetExact() == "*" {
			t.Fatalf("origin matcher must be exact non-wildcard, got %+v", m)
		}
		gotOrigins = append(gotOrigins, m.GetExact())
	}
	wantOrigins := []string{
		"http://127.0.0.1:8080",
		"http://[::1]:5173",
		"http://localhost",
		"http://localhost:3000",
		"https://app.example.com",
		"https://app.example.com:8443",
	}
	if len(gotOrigins) != len(wantOrigins) {
		t.Fatalf("allow_origin_string_match = %v, want %v", gotOrigins, wantOrigins)
	}
	for i := range wantOrigins {
		if gotOrigins[i] != wantOrigins[i] {
			t.Fatalf("origin[%d] = %q, want %q (all: %v)", i, gotOrigins[i], wantOrigins[i], gotOrigins)
		}
	}
	if corsPolicy.GetAllowCredentials() == nil || corsPolicy.GetAllowCredentials().GetValue() {
		t.Fatalf("allow_credentials must be explicit false, got %v", corsPolicy.GetAllowCredentials())
	}
	if corsPolicy.GetForwardNotMatchingPreflights() == nil || corsPolicy.GetForwardNotMatchingPreflights().GetValue() {
		t.Fatalf("forward_not_matching_preflights must be explicit false, got %v", corsPolicy.GetForwardNotMatchingPreflights())
	}
	if corsPolicy.GetMaxAge() != "86400" {
		t.Fatalf("max_age = %q, want 86400", corsPolicy.GetMaxAge())
	}
	for _, method := range []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"} {
		if !strings.Contains(corsPolicy.GetAllowMethods(), method) {
			t.Fatalf("allow_methods %q missing %s", corsPolicy.GetAllowMethods(), method)
		}
	}
	for _, hdr := range []string{
		"Authorization",
		"Content-Type",
		"X-Request-Id",
		"Idempotency-Key",
		"X-Goog-Api-Key",
		"X-Api-Key",
		"Api-Key",
		"Anthropic-Version",
		"Anthropic-Beta",
		"X-Goog-Api-Client",
		"X-Goog-User-Project",
	} {
		if !strings.Contains(corsPolicy.GetAllowHeaders(), hdr) {
			t.Fatalf("allow_headers %q missing %q", corsPolicy.GetAllowHeaders(), hdr)
		}
	}

	routes := vh.GetRoutes()
	// Expected routes:
	// 0: /healthz (GET|HEAD)
	// 1: /readyz (GET|HEAD)
	// 2: /ap/eng/ (OPTIONS preflight bypass)
	// 3: /ap/eng/ (authenticated)
	// 4: /api/v1/egress/ (OPTIONS preflight bypass)
	// 5: /api/v1/egress/ (authenticated)
	// 6: / (403 direct_response)
	if len(routes) != 7 {
		t.Fatalf("got %d routes, want 7", len(routes))
	}

	assertPreflightRoute := func(r *routev3.Route, wantPrefix string) {
		t.Helper()
		if r.GetMatch().GetPrefix() != wantPrefix {
			t.Fatalf("preflight prefix = %q, want %q", r.GetMatch().GetPrefix(), wantPrefix)
		}
		hdrs := r.GetMatch().GetHeaders()
		if len(hdrs) != 3 ||
			hdrs[0].GetName() != ":method" || hdrs[0].GetStringMatch().GetExact() != "OPTIONS" ||
			hdrs[1].GetName() != "origin" || hdrs[1].GetStringMatch().GetSafeRegex().GetRegex() != ".+" ||
			hdrs[2].GetName() != "access-control-request-method" || hdrs[2].GetStringMatch().GetSafeRegex().GetRegex() != ".+" {
			t.Fatalf("preflight route %q must match :method=OPTIONS + non-empty Origin + Access-Control-Request-Method, got %+v", wantPrefix, hdrs)
		}
		perFilter := r.GetTypedPerFilterConfig()
		var jwtCfg jwtauthnv3.PerRouteConfig
		if err := perFilter["envoy.filters.http.jwt_authn"].UnmarshalTo(&jwtCfg); err != nil || !jwtCfg.GetDisabled() {
			t.Fatalf("preflight %q must disable jwt_authn: err=%v cfg=%+v", wantPrefix, err, &jwtCfg)
		}
		var authzCfg authzv3.ExtAuthzPerRoute
		if err := perFilter["envoy.filters.http.ext_authz"].UnmarshalTo(&authzCfg); err != nil || !authzCfg.GetDisabled() {
			t.Fatalf("preflight %q must disable ext_authz: err=%v cfg=%+v", wantPrefix, err, &authzCfg)
		}
		var procCfg extprocv3.ExtProcPerRoute
		if err := perFilter["envoy.filters.http.ext_proc"].UnmarshalTo(&procCfg); err != nil || !procCfg.GetDisabled() {
			t.Fatalf("preflight %q must disable ext_proc: err=%v cfg=%+v", wantPrefix, err, &procCfg)
		}
	}

	assertProtectedRoute := func(r *routev3.Route, wantPrefix string) {
		t.Helper()
		if r.GetMatch().GetPrefix() != wantPrefix {
			t.Fatalf("route prefix = %q, want %q", r.GetMatch().GetPrefix(), wantPrefix)
		}
		if len(r.GetMatch().GetHeaders()) != 0 {
			t.Fatalf("protected route %q unexpectedly restricts headers: %+v", wantPrefix, r.GetMatch().GetHeaders())
		}
		perFilter := r.GetTypedPerFilterConfig()
		if _, hasJWT := perFilter["envoy.filters.http.jwt_authn"]; hasJWT {
			t.Fatalf("protected route %q must NOT disable or override jwt_authn", wantPrefix)
		}
		if _, hasProc := perFilter["envoy.filters.http.ext_proc"]; hasProc {
			t.Fatalf("protected route %q must NOT disable ext_proc", wantPrefix)
		}
		var authzCfg authzv3.ExtAuthzPerRoute
		if err := perFilter["envoy.filters.http.ext_authz"].UnmarshalTo(&authzCfg); err != nil {
			t.Fatalf("unmarshal ext_authz on %q: %v", wantPrefix, err)
		}
		if authzCfg.GetDisabled() {
			t.Fatalf("protected route %q must NOT disable ext_authz", wantPrefix)
		}
		if !authzCfg.GetCheckSettings().GetDisableRequestBodyBuffering() {
			t.Fatalf("protected route %q under aiplex-authz must disable ext_authz body buffering", wantPrefix)
		}
	}

	assertPreflightRoute(routes[2], "/ap/eng/")
	assertProtectedRoute(routes[3], "/ap/eng/")
	assertPreflightRoute(routes[4], "/api/v1/egress/")
	assertProtectedRoute(routes[5], "/api/v1/egress/")
	if routes[5].GetRoute().GetTimeout().AsDuration().Seconds() != 30 {
		t.Fatalf("/api/v1/egress/ timeout = %v, want 30s", routes[5].GetRoute().GetTimeout())
	}
	if routes[6].GetDirectResponse().GetStatus() != 403 {
		t.Fatalf("catch-all status = %d, want 403", routes[6].GetDirectResponse().GetStatus())
	}
}

func TestBrowserOriginsValidationFailClosed(t *testing.T) {
	invalid := []string{
		"",
		"*",
		"null",
		"NULL",
		"http://evil.example.com",
		"http://192.168.1.10:8080",
		"http://[::2]:8080",
		"https://app.example.com/",
		"https://app.example.com/path",
		"https://app.example.com?a=1",
		"https://app.example.com?",
		"https://app.example.com#frag",
		"https://app.example.com#",
		"https://user@app.example.com",
		"https://",
		"https://*.example.com",
		"https://app.example.com.",
		"https://127.0.0.01",
		"https://app.example.com:0443",
		"https://app.example.com:0",
		"https://app.example.com:65536",
		"https://app.example.com:",
		" https://app.example.com",
		"https://app.example.com\n",
		"https://[::1%25eth0]:5173",
		"javascript:alert(1)",
		"file://localhost",
	}
	for _, origin := range invalid {
		_, err := Render(Request{
			Mode:           ModeStandalone,
			BrowserOrigins: []string{origin},
		})
		if err == nil {
			t.Errorf("expected error for invalid browser origin %q", origin)
		}
	}

	tooMany := make([]string, maxBrowserOrigins+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("https://app-%d.example.com", i)
	}
	if _, err := Render(Request{Mode: ModeStandalone, BrowserOrigins: tooMany}); err == nil {
		t.Fatalf("expected error when exceeding max browser origins")
	}

	if _, err := Render(Request{
		Mode:           ModeEnvoyGateway,
		BrowserOrigins: []string{"https://app.example.com"},
	}); err == nil {
		t.Fatalf("expected error for browser_origins in envoy-gateway mode")
	}
}

func TestAllowEgressCalloutRouting(t *testing.T) {
	_, hcm, _ := decodeBootstrap(t, Request{
		Mode:               ModeStandalone,
		AuthzMode:          "aiplex-api",
		RequireAccessPoint: true,
		AccessPointID:      "eng",
		AllowEgressCallout: true,
	})
	for _, f := range hcm.HttpFilters {
		if f.Name == "envoy.filters.http.cors" {
			t.Fatalf("cors filter must not be emitted when browser_origins is empty")
		}
	}
	routes := hcm.GetRouteConfig().GetVirtualHosts()[0].GetRoutes()
	if len(routes) != 5 {
		t.Fatalf("got %d routes, want 5 (/healthz, /readyz, /ap/eng/, /api/v1/egress/, / 403)", len(routes))
	}
	if routes[2].GetMatch().GetPrefix() != "/ap/eng/" {
		t.Fatalf("route[2] prefix = %q, want /ap/eng/", routes[2].GetMatch().GetPrefix())
	}
	if routes[3].GetMatch().GetPrefix() != "/api/v1/egress/" {
		t.Fatalf("route[3] prefix = %q, want /api/v1/egress/", routes[3].GetMatch().GetPrefix())
	}
	if routes[4].GetMatch().GetPrefix() != "/" || routes[4].GetDirectResponse().GetStatus() != 403 {
		t.Fatalf("expected catch-all 403 route so admin routes stay closed, got %+v", routes[4])
	}

	if _, err := Render(Request{
		Mode:               ModeEnvoyGateway,
		AllowEgressCallout: true,
	}); err == nil {
		t.Fatalf("expected error for allow_egress_callout in envoy-gateway mode")
	}
}

func TestPathNormalizationAndIdentityHeaderRemoval(t *testing.T) {
	_, hcm, _ := decodeBootstrap(t, Request{
		Mode:      ModeStandalone,
		AuthzMode: "aiplex-authz",
	})
	if !hcm.GetNormalizePath().GetValue() {
		t.Fatal("expected HttpConnectionManager.normalize_path = true")
	}
	if !hcm.GetMergeSlashes() {
		t.Fatal("expected HttpConnectionManager.merge_slashes = true")
	}
	if got := hcm.GetPathWithEscapedSlashesAction().String(); got != "REJECT_REQUEST" {
		t.Fatalf("path_with_escaped_slashes_action = %q, want REJECT_REQUEST", got)
	}
	vh := hcm.GetRouteConfig().GetVirtualHosts()[0]
	wantRemoved := map[string]bool{
		"x-jwt-sub":            false,
		"x-aiplex-caller-kind": false,
		"x-aiplex-tenant":      false,
		"x-aiplex-auth-source": false,
	}
	for _, hdr := range vh.GetRequestHeadersToRemove() {
		if _, ok := wantRemoved[hdr]; ok {
			wantRemoved[hdr] = true
		}
	}
	for hdr, seen := range wantRemoved {
		if !seen {
			t.Fatalf("virtual host request_headers_to_remove missing %q (got %v)", hdr, vh.GetRequestHeadersToRemove())
		}
	}
}

func TestPublicDiscoveryExemptionsAndStreamingTimeouts(t *testing.T) {
	_, hcm, _ := decodeBootstrap(t, Request{
		Mode:        ModeStandalone,
		AuthzMode:   "aiplex-authz",
		EnableIAP:   true,
		IAPAudience: "/projects/1/global/backendServices/2",
	})
	routes := hcm.GetRouteConfig().GetVirtualHosts()[0].GetRoutes()

	findRoute := func(matchFn func(*routev3.Route) bool) (int, *routev3.Route) {
		for i, r := range routes {
			if matchFn(r) {
				return i, r
			}
		}
		return -1, nil
	}

	for _, prefix := range []string{"/mcp/", "/api/v1/llm/", "/api/v1/mcp/", "/api/v1/a2a/"} {
		_, route := findRoute(func(r *routev3.Route) bool { return r.GetMatch().GetPrefix() == prefix })
		if route == nil || route.GetRoute().GetTimeout().AsDuration() != 0 {
			t.Fatalf("expected %s route with timeout=0s, got %+v", prefix, route)
		}
	}
	mcpIdx, _ := findRoute(func(r *routev3.Route) bool {
		return r.GetMatch().GetPrefix() == "/mcp/"
	})

	for _, spec := range []struct {
		name  string
		match func(*routev3.Route) bool
	}{
		{"aiplex-auth", func(r *routev3.Route) bool { return r.GetMatch().GetPath() == "/.well-known/aiplex-auth" }},
		{"oauth-protected-resource", func(r *routev3.Route) bool {
			return r.GetMatch().GetPrefix() == "/.well-known/oauth-protected-resource/"
		}},
		{"mcp-client-metadata", func(r *routev3.Route) bool { return r.GetMatch().GetPrefix() == "/mcp/client-metadata/" }},
		{"join link", func(r *routev3.Route) bool { return r.GetMatch().GetPath() == "/join" }},
		{"join link of an access point", func(r *routev3.Route) bool { return r.GetMatch().GetPrefix() == "/join/" }},
	} {
		idx, rt := findRoute(spec.match)
		if rt == nil {
			t.Fatalf("missing public discovery route %s when RequireAccessPoint=false", spec.name)
		}
		if spec.name == "mcp-client-metadata" && idx > mcpIdx {
			t.Fatalf("/mcp/client-metadata/ (%d) must appear before /mcp/ (%d)", idx, mcpIdx)
		}
		hdrs := rt.GetMatch().GetHeaders()
		if len(hdrs) != 1 || hdrs[0].GetName() != ":method" || hdrs[0].GetStringMatch().GetSafeRegex().GetRegex() != "GET|HEAD" {
			t.Fatalf("discovery route %s must restrict :method to GET|HEAD, got %+v", spec.name, hdrs)
		}
		var authzCfg authzv3.ExtAuthzPerRoute
		if err := rt.GetTypedPerFilterConfig()["envoy.filters.http.ext_authz"].UnmarshalTo(&authzCfg); err != nil || !authzCfg.GetDisabled() {
			t.Fatalf("discovery route %s must disable ext_authz: err=%v cfg=%+v", spec.name, err, &authzCfg)
		}
	}

	// Verify /skills/ has 0s streaming timeout and /otlp/ disables ext_authz body buffering.
	_, skillsRoute := findRoute(func(r *routev3.Route) bool { return r.GetMatch().GetPrefix() == "/skills/" })
	if skillsRoute == nil || skillsRoute.GetRoute().GetTimeout().AsDuration() != 0 {
		t.Fatalf("expected /skills/ route with timeout=0s, got %+v", skillsRoute)
	}
	_, otlpRoute := findRoute(func(r *routev3.Route) bool { return r.GetMatch().GetPrefix() == "/otlp/" })
	if otlpRoute == nil {
		t.Fatal("missing /otlp/ route")
	}
	var otlpAuthz authzv3.ExtAuthzPerRoute
	if err := otlpRoute.GetTypedPerFilterConfig()["envoy.filters.http.ext_authz"].UnmarshalTo(&otlpAuthz); err != nil || !otlpAuthz.GetCheckSettings().GetDisableRequestBodyBuffering() {
		t.Fatalf("/otlp/ must disable ext_authz body buffering: err=%v cfg=%+v", err, &otlpAuthz)
	}

	// Verify jwt_authn rules exempt the 3 public discovery routes before the catch-all "/" rule.
	var jwtCfg jwtauthnv3.JwtAuthentication
	if err := hcm.HttpFilters[0].GetTypedConfig().UnmarshalTo(&jwtCfg); err != nil {
		t.Fatal(err)
	}
	wantExempt := map[string]bool{
		"/.well-known/aiplex-auth":               false,
		"/.well-known/oauth-protected-resource/": false,
		"/mcp/client-metadata/":                  false,
		"/join":                                  false,
		"/join/":                                 false,
	}
	rules := jwtCfg.GetRules()
	if len(rules) < 6 || rules[len(rules)-1].GetMatch().GetPrefix() != "/" {
		t.Fatalf("unexpected jwt_authn rules: %+v", rules)
	}
	for _, r := range rules[:len(rules)-1] {
		p := r.GetMatch().GetPath()
		if p == "" {
			p = r.GetMatch().GetPrefix()
		}
		if _, ok := wantExempt[p]; ok {
			if r.GetRequires() != nil {
				t.Fatalf("discovery jwt_authn rule %q must not require IAP", p)
			}
			wantExempt[p] = true
		}
	}
	for p, seen := range wantExempt {
		if !seen {
			t.Fatalf("jwt_authn rules missing discovery exemption for %q", p)
		}
	}

	// When RequireAccessPoint=true, public discovery routes and JWT exemptions must NOT be emitted.
	_, enforcedHCM, _ := decodeBootstrap(t, Request{
		Mode:               ModeStandalone,
		AuthzMode:          "aiplex-authz",
		RequireAccessPoint: true,
		AccessPointID:      "eng",
		EnableIAP:          true,
		IAPAudience:        "/projects/1/global/backendServices/2",
	})
	for _, r := range enforcedHCM.GetRouteConfig().GetVirtualHosts()[0].GetRoutes() {
		p := r.GetMatch().GetPath() + r.GetMatch().GetPrefix()
		if p == "/.well-known/aiplex-auth" || p == "/.well-known/oauth-protected-resource/" || p == "/mcp/client-metadata/" || p == "/skills/" || strings.HasPrefix(p, "/join") {
			t.Fatalf("RequireAccessPoint=true leaked route %q", p)
		}
	}
	var enforcedJWT jwtauthnv3.JwtAuthentication
	if err := enforcedHCM.HttpFilters[0].GetTypedConfig().UnmarshalTo(&enforcedJWT); err != nil {
		t.Fatal(err)
	}
	if len(enforcedJWT.GetRules()) != 3 {
		t.Fatalf("RequireAccessPoint=true jwt_authn rules = %d, want 3 (/healthz, /readyz, /)", len(enforcedJWT.GetRules()))
	}
}
