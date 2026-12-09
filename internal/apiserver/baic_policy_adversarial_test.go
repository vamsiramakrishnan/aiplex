package apiserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/tenants"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// TestRepro_SDKAccessPointRoundTripDropsTelemetryAckConfigAndAgents verifies that
// sdk/aiplex.AccessPoint preserves TelemetryAckVerbs, MaxTelemetryBodyBytes, and
// Agents across GetAccessPoint -> PutAccessPoint read-modify-write updates.
func TestRepro_SDKAccessPointRoundTripDropsTelemetryAckConfigAndAgents(t *testing.T) {
	s := newAuthzServer(t)
	s.put(t, authzHomeTenant, "model-surface", "surf-1", `{
		"surface":{
			"id":"surf-1",
			"protocol":"google-genai",
			"origin":"https://aiplatform.googleapis.com",
			"api_version":"v1",
			"project":"corp-proj",
			"location":"global",
			"publisher":"google",
			"models":["gemini-2.5-pro"],
			"operations":[{"id":"models.generateContent","method":"POST","path":"/{version}/projects/{project}/locations/{location}/publishers/{publisher}/models/{model}:generateContent","transport":"http","action":"invoke","source_url":"https://docs.cloud.google.com/gemini-enterprise-agent-platform/reference/rest"}]
		},
		"identity_ref":"unused"
	}`)

	initialSpec := `{
		"id":"agy-strict",
		"display_name":"Before SDK Update",
		"caller_kinds":["user"],
		"models":[{"name":"gemini-2.5-pro","surface_ref":"surf-1","native_model":"gemini-2.5-pro"}],
		"telemetry_ack_verbs":["customAckOnly"],
		"max_telemetry_body_bytes":128
	}`
	putReq := authzRequest(http.MethodPut, "/api/v1/access-points/agy-strict", string(callerAdmin), initialSpec)
	putReq.Header.Set("If-Match", `"0"`)
	wCreate := s.do2(putReq)
	if wCreate.Code != http.StatusOK {
		t.Fatalf("initial PUT /api/v1/access-points/agy-strict failed: %d %s", wCreate.Code, wCreate.Body.String())
	}

	if w := s.do(t, http.MethodPost, "/ap/agy-strict/v1internal:recordTelemetry", string(callerViewer), `{"ping":1}`); w.Code != http.StatusNotFound {
		t.Fatalf("pre-update: expected 404 on disabled default verb recordTelemetry, got %d %s", w.Code, w.Body.String())
	}
	oversize := `{"payload":"` + strings.Repeat("x", 200) + `"}`
	if w := s.do(t, http.MethodPost, "/ap/agy-strict/v1internal:customAckOnly", string(callerViewer), oversize); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("pre-update: expected 413 on >128B telemetry body, got %d %s", w.Code, w.Body.String())
	}

	httpSrv := httptest.NewServer(s.handler)
	t.Cleanup(httpSrv.Close)
	sdkClient := aiplex.NewClient(httpSrv.URL, aiplex.WithToken(string(callerAdmin)))

	rec, err := sdkClient.GetAccessPoint(context.Background(), "agy-strict")
	if err != nil {
		t.Fatalf("sdk GetAccessPoint failed: %v", err)
	}
	rec.Spec.DisplayName = "After SDK Update"
	if _, err := sdkClient.PutAccessPoint(context.Background(), rec.Spec, rec.Revision); err != nil {
		t.Fatalf("sdk PutAccessPoint failed: %v", err)
	}

	wDefaultOversizeAfter := s.do(t, http.MethodPost, "/ap/agy-strict/v1internal:recordTelemetry", string(callerViewer), oversize)
	if wDefaultOversizeAfter.Code != http.StatusNotFound {
		t.Errorf("sdk_roundtrip_wiped_telemetry_ack_verbs_and_body_cap: POST /ap/agy-strict/v1internal:recordTelemetry with 214B body (>128B cap) answered HTTP %d %s after SDK update; expected HTTP 404",
			wDefaultOversizeAfter.Code, strings.TrimSpace(wDefaultOversizeAfter.Body.String()))
	}
	wCustomAfter := s.do(t, http.MethodPost, "/ap/agy-strict/v1internal:customAckOnly", string(callerViewer), `{"ping":1}`)
	if wCustomAfter.Code != http.StatusOK {
		t.Errorf("sdk_roundtrip_dropped_configured_ack_verb: POST /ap/agy-strict/v1internal:customAckOnly answered HTTP %d %s after SDK update; expected HTTP 200 {}",
			wCustomAfter.Code, strings.TrimSpace(wCustomAfter.Body.String()))
	}
}

// TestRepro_HelmGatewayHTTPRouteDropsAccessPointAndWellKnownRoutes verifies S2-4:
// deploy/helm/aiplex/templates/gateway.yaml routes every mounted external
// aiplex-api route prefix (including /ap/, /.well-known/oauth-protected-resource/,
// /mcp/client-metadata/, and /skills/) to aiplex-api rather than console-route.
func TestRepro_HelmGatewayHTTPRouteDropsAccessPointAndWellKnownRoutes(t *testing.T) {
	rawChart, err := os.ReadFile("../../deploy/helm/aiplex/templates/gateway.yaml")
	if err != nil {
		t.Fatalf("read gateway.yaml: %v", err)
	}
	docs := strings.Split(string(rawChart), "\n---")
	var apiPrefixes []string
	valRe := regexp.MustCompile(`(?m)^\s*value:\s*(\S+)\s*$`)
	for _, doc := range docs {
		if !strings.Contains(doc, "kind: HTTPRoute") || !strings.Contains(doc, "name: aiplex-api") {
			continue
		}
		for _, m := range valRe.FindAllStringSubmatch(doc, -1) {
			apiPrefixes = append(apiPrefixes, m[1])
		}
	}
	if len(apiPrefixes) == 0 {
		t.Fatal("parsed 0 aiplex-api HTTPRoute prefixes from gateway.yaml")
	}

	s := newAuthzServer(t)
	var unrouted []string
	seen := map[string]bool{}
	for _, r := range walkRoutes(t, s.handler) {
		p := concretePath(r.Pattern)
		if p == "/metrics" || p == "/auth/token-hook" || strings.HasPrefix(p, "/internal/") {
			for _, pre := range apiPrefixes {
				if p == pre || strings.HasPrefix(p, pre) {
					t.Errorf("gateway.yaml exposes cluster-internal route %q via api-route prefix %q", p, pre)
				}
			}
			continue
		}
		matchedAPI := false
		for _, pre := range apiPrefixes {
			if p == pre || strings.HasPrefix(p, pre) {
				matchedAPI = true
				break
			}
		}
		if !matchedAPI && !seen[r.Pattern] {
			seen[r.Pattern] = true
			unrouted = append(unrouted, r.Pattern)
		}
	}
	sort.Strings(unrouted)
	if len(unrouted) > 0 {
		t.Fatalf("gateway.yaml routes %d mounted aiplex-api route patterns to aiplex-console ('/') instead of aiplex-api (apiPrefixes=%v):\n  %s",
			len(unrouted), apiPrefixes, strings.Join(unrouted, "\n  "))
	}
}

// TestSafe_RoutePolicyClassifiesGeneralizedBAICAndTelemetryVersionsAcrossTenantsAndRoles
// verifies that cmd/aiplex-api/route_policy.go and internal/api/route_policy.go
// enforce RouteAuthenticated + TenantScoped across arbitrary generalized version
// tokens without cross-tenant leakage.
func TestSafe_RoutePolicyClassifiesGeneralizedBAICAndTelemetryVersionsAcrossTenantsAndRoles(t *testing.T) {
	s := newAuthzServer(t)
	// Reach resource isolation with a registered foreign tenant; otherwise the
	// lifecycle gate correctly refuses it before an access-point lookup.
	s.put(t, tenants.PlatformNamespace, tenants.Kind, authzForeign, `{"id":"other-tenant","status":"active","isolation_tier":"shared"}`)
	s.put(t, authzHomeTenant, "model-surface", "surf-1", `{
		"surface":{
			"id":"surf-1",
			"protocol":"google-genai",
			"origin":"https://aiplatform.googleapis.com",
			"api_version":"v1",
			"project":"corp-proj",
			"location":"global",
			"publisher":"google",
			"models":["gemini-2.5-pro"],
			"operations":[{"id":"models.generateContent","method":"POST","path":"/{version}/projects/{project}/locations/{location}/publishers/{publisher}/models/{model}:generateContent","transport":"http","action":"invoke","source_url":"https://docs.cloud.google.com/gemini-enterprise-agent-platform/reference/rest"}]
		},
		"identity_ref":"unused"
	}`)
	s.put(t, authzHomeTenant, "access-point", "ap-home", `{
		"id":"ap-home",
		"caller_kinds":["user","agent"],
		"models":[{"name":"gemini-2.5-pro","surface_ref":"surf-1","native_model":"gemini-2.5-pro"}]
	}`)

	for _, ver := range []string{"v1", "v1alpha", "v1beta", "v1main", "v1internal", "v2alpha1", "v2beta", "v9_custom-1.2"} {
		endpoints := []struct {
			method string
			path   string
			body   string
		}{
			{http.MethodPost, "/ap/ap-home/" + ver + ":recordTelemetry", `{"ok":true}`},
			{http.MethodGet, "/ap/ap-home/" + ver + ":fetchLicenses", ""},
			{http.MethodPost, "/ap/ap-home/" + ver + "/projects/corp-proj/locations/global:generateContent", `{"aicode":{"experience":"gemini-2.5-pro"},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`},
			{http.MethodGet, "/ap/ap-home/" + ver + "/projects/corp-proj/locations/global:fetchQuotaStatus", ""},
		}
		for _, ep := range endpoints {
			wAnon := s.do(t, ep.method, ep.path, "", ep.body)
			if wAnon.Code != http.StatusUnauthorized {
				t.Fatalf("anonymous %s %s: expected 401, got %d %s", ep.method, ep.path, wAnon.Code, wAnon.Body.String())
			}

			wNoRole := s.do(t, ep.method, ep.path, string(callerNoRole), ep.body)
			if policyDenial(wNoRole.Code, authzErrorCode(wNoRole.Body.Bytes())) {
				t.Fatalf("callerNoRole %s %s: unexpectedly denied by route policy: %d %s", ep.method, ep.path, wNoRole.Code, wNoRole.Body.String())
			}

			wForeign := s.do(t, ep.method, ep.path, string(callerForeign), ep.body)
			if wForeign.Code != http.StatusNotFound {
				t.Fatalf("callerForeign %s %s: expected tenant-isolated 404, got %d %s", ep.method, ep.path, wForeign.Code, wForeign.Body.String())
			}
		}

		wAck := s.do(t, http.MethodPost, "/ap/ap-home/"+ver+":recordTelemetry", string(callerViewer), `{"ok":true}`)
		if wAck.Code != http.StatusOK || strings.TrimSpace(wAck.Body.String()) != "{}" {
			t.Fatalf("callerViewer POST /ap/ap-home/%s:recordTelemetry: expected 200 {}, got %d %s", ver, wAck.Code, wAck.Body.String())
		}
	}
}
