package envoylite

import (
	"strings"
	"testing"

	corsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/cors/v3"
)

func TestInterrogate_EnvoyliteOriginValidationAndFailClosedAuth(t *testing.T) {
	badOrigins := []string{
		"*",
		"https://*",
		"https://*.example.com",
		"null",
		"NULL",
		"https://app.example.com/foo",
		"https://app.example.com/?a=1",
		"https://app.example.com?a=1",
		"https://app.example.com#frag",
		"https://user:pass@app.example.com",
		"https://user@app.example.com",
		"http://app.example.com",
		"http://localhost.evil.com:3000",
		"http://127.0.0.2:8080",
		"http://0.0.0.0:8080",
		"http://169.254.169.254",
		"ftp://app.example.com",
		"https://app.example.com\nX-Injected: true",
		"https://app.example.com\\evil",
		"   ",
		"",
	}
	for _, origin := range badOrigins {
		t.Run("reject_"+origin, func(t *testing.T) {
			if _, err := Render(Request{
				Name:           "bad-cors",
				Mode:           ModeDockerSidecar,
				AIPlexUpstream: "http://aiplex-api:8080",
				AuthzMode:      "aiplex-api",
				BrowserOrigins: []string{origin},
			}); err == nil {
				t.Fatalf("expected Render to reject browser_origin %q", origin)
			}
		})
	}

	// Exceeding maxBrowserOrigins (64) must fail closed.
	tooMany := make([]string, 65)
	for i := range tooMany {
		tooMany[i] = "https://app" + string(rune('a'+i%26)) + string(rune('0'+i/26)) + ".example.com"
	}
	if _, err := Render(Request{
		Name:           "too-many",
		Mode:           ModeStandalone,
		AuthzMode:      "aiplex-api",
		BrowserOrigins: tooMany,
	}); err == nil {
		t.Fatal("expected Render to reject >64 browser_origins")
	}

	// Valid BrowserOrigins across supported modes must keep allow_credentials=false and never bypass auth for non-OPTIONS.
	for _, mode := range []string{ModeStandalone, ModeDockerSidecar, ModeEnvoyGateway} {
		t.Run("valid_"+mode, func(t *testing.T) {
			req := Request{
				Name:               "browser-safe",
				Mode:               mode,
				AIPlexUpstream:     "http://aiplex-api:8080",
				AuthzMode:          "aiplex-api",
				RequireAccessPoint: mode != ModeEnvoyGateway,
				AccessPointID:      "web-ap",
				BrowserOrigins: []string{
					"https://app.example.com",
					"http://127.0.0.1:3000",
					"http://[::1]:5173",
					"http://localhost:3000",
				},
			}
			if mode == ModeEnvoyGateway {
				req.AccessPointID = ""
				if _, err := Render(req); err == nil {
					t.Fatal("expected Render ModeEnvoyGateway with BrowserOrigins to fail closed")
				}
				return
			}
			_, hcm, bundle := decodeBootstrap(t, req)
			vh := hcm.GetRouteConfig().GetVirtualHosts()[0]
			rawCors, ok := vh.GetTypedPerFilterConfig()["envoy.filters.http.cors"]
			if !ok {
				t.Fatal("missing virtual host envoy.filters.http.cors")
			}
			var cp corsv3.CorsPolicy
			if err := rawCors.UnmarshalTo(&cp); err != nil {
				t.Fatalf("unmarshal CorsPolicy: %v", err)
			}
			if cp.GetAllowCredentials() == nil || cp.GetAllowCredentials().GetValue() {
				t.Fatalf("allow_credentials must be explicitly false, got %v", cp.GetAllowCredentials())
			}
			if cp.GetForwardNotMatchingPreflights() == nil || cp.GetForwardNotMatchingPreflights().GetValue() {
				t.Fatalf("forward_not_matching_preflights must be explicitly false, got %v", cp.GetForwardNotMatchingPreflights())
			}
			for _, m := range cp.GetAllowOriginStringMatch() {
				if m.GetExact() == "" || strings.Contains(m.GetExact(), "*") {
					t.Fatalf("non-exact or wildcard matcher emitted: %+v", m)
				}
			}

			// Verify preflight bypass route is STRICTLY OPTIONS-only; non-OPTIONS routes still run ext_authz.
			var sawOptionsBypass, sawAuthRoute bool
			for _, rt := range vh.GetRoutes() {
				if rt.GetMatch().GetPrefix() != "/ap/web-ap/" {
					continue
				}
				isOptionsOnly := false
				for _, hm := range rt.GetMatch().GetHeaders() {
					if hm.GetName() == ":method" && hm.GetStringMatch().GetExact() == "OPTIONS" {
						isOptionsOnly = true
					}
				}
				if isOptionsOnly {
					sawOptionsBypass = true
				} else {
					if _, disabled := rt.GetTypedPerFilterConfig()["envoy.filters.http.ext_authz"]; disabled {
						t.Fatalf("non-OPTIONS /ap/web-ap/ route must not disable ext_authz: %+v", rt.GetTypedPerFilterConfig())
					}
					sawAuthRoute = true
				}
			}
			if !sawOptionsBypass || !sawAuthRoute {
				t.Fatalf("expected both OPTIONS preflight bypass (%v) and authenticated non-OPTIONS route (%v)", sawOptionsBypass, sawAuthRoute)
			}
			if len(bundle.Artifacts) == 0 {
				t.Fatal("expected non-empty artifacts")
			}
		})
	}
}
