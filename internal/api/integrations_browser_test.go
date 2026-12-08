package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/envoylite"
	"github.com/vamsiramakrishnan/aiplex/pkg/mdm"
)

func TestIntegrationsMDMCatalogAndBrowserEnterpriseRender(t *testing.T) {
	ih := &IntegrationsHandler{
		PublicURL: "https://aiplex.example.com",
	}

	// 1. MDMCatalog lists antigravity-web, chrome-enterprise, edge-enterprise.
	w := httptest.NewRecorder()
	ih.MDMCatalog(w, httptest.NewRequest(http.MethodGet, "/api/v1/integrations/mdm/catalog", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("MDMCatalog status = %d %s", w.Code, w.Body.String())
	}
	var cat mdm.CatalogInfo
	if err := json.Unmarshal(w.Body.Bytes(), &cat); err != nil {
		t.Fatal(err)
	}
	seenClients := map[string]bool{}
	for _, c := range cat.Clients {
		seenClients[c.ID] = true
	}
	for _, want := range []string{mdm.ClientAntigravityWeb, mdm.ClientChromeEnterprise, mdm.ClientEdgeEnterprise} {
		if !seenClients[want] {
			t.Errorf("MDMCatalog missing client %q", want)
		}
	}

	// 2. RenderMDM with antigravity-web + browser_policy generates managed Chrome/Edge JSON
	// and defaults egress_callout_url from PublicURL without embedding secrets.
	validExtID := strings.Repeat("a", 32)
	body := `{
		"access_point_id": "eng-ap",
		"mdm_target": "files",
		"os": "linux",
		"clients": ["antigravity-web"],
		"browser_policy": {
			"allowed_workspace_domains": ["corp.example.com"],
			"proxy_pac_url": "https://pac.corp.example.com/proxy.pac",
			"block_unmanaged_antigravity_web": true,
			"extension_id": "` + validExtID + `",
			"managed_origins": ["https://antigravity.google", "https://aiplex.example.com"]
		}
	}`
	w = httptest.NewRecorder()
	ih.RenderMDM(w, httptest.NewRequest(http.MethodPost, "/api/v1/integrations/mdm/render", bytes.NewBufferString(body)))
	if w.Code != http.StatusOK {
		t.Fatalf("RenderMDM browser policy failed: %d %s", w.Code, w.Body.String())
	}
	var bundle mdm.Bundle
	if err := json.Unmarshal(w.Body.Bytes(), &bundle); err != nil {
		t.Fatal(err)
	}
	artifacts := map[string]string{}
	for _, a := range bundle.Artifacts {
		artifacts[a.Path] = a.Content
	}
	chromePolicy, ok := artifacts["managed/chrome-enterprise-policy.json"]
	if !ok {
		t.Fatalf("missing chrome-enterprise-policy.json in artifacts: %v", keysOf(artifacts))
	}
	if _, ok := artifacts["managed/edge-enterprise-policy.json"]; !ok {
		t.Fatalf("missing edge-enterprise-policy.json in artifacts: %v", keysOf(artifacts))
	}
	for _, want := range []string{
		`"AllowedDomainsForApps": "corp.example.com"`,
		`"ProxyPacUrl": "https://pac.corp.example.com/proxy.pac"`,
		`"egress_callout_url": "https://aiplex.example.com/api/v1/egress"`,
		validExtID,
	} {
		if !strings.Contains(chromePolicy, want) {
			t.Errorf("chrome policy missing %s:\n%s", want, chromePolicy)
		}
	}

	// 3. Rejects secrets, wildcard origins, and invalid extension IDs with 400 INVALID_MDM_REQUEST.
	for name, badBody := range map[string]string{
		"secret-marker": `{"access_point_id":"eng-ap","mdm_target":"files","os":"linux","clients":["chrome-enterprise"],"browser_policy":{"proxy_pac_url":"https://pac.example.com/?token=sk-ant-secret123"}}`,
		"wildcard-orig": `{"access_point_id":"eng-ap","mdm_target":"files","os":"linux","clients":["chrome-enterprise"],"browser_policy":{"managed_origins":["https://*.example.com"]}}`,
		"bad-ext-id":    `{"access_point_id":"eng-ap","mdm_target":"files","os":"linux","clients":["edge-enterprise"],"browser_policy":{"extension_id":"not-a-valid-id"}}`,
	} {
		w := httptest.NewRecorder()
		ih.RenderMDM(w, httptest.NewRequest(http.MethodPost, "/api/v1/integrations/mdm/render", bytes.NewBufferString(badBody)))
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "INVALID_MDM_REQUEST") {
			t.Errorf("%s: got %d %s, want 400 INVALID_MDM_REQUEST", name, w.Code, w.Body.String())
		}
	}
}

func TestIntegrationsRenderEnvoyLiteBrowserOriginsAndEgressCallout(t *testing.T) {
	ih := &IntegrationsHandler{}

	body := `{
		"name": "aiplex-browser-edge",
		"mode": "standalone",
		"aiplex_upstream": "https://aiplex-api.internal:8443",
		"require_access_point": true,
		"allow_egress_callout": true,
		"browser_origins": ["https://antigravity.google", "http://localhost:3000"]
	}`
	w := httptest.NewRecorder()
	ih.RenderEnvoyLite(w, httptest.NewRequest(http.MethodPost, "/api/v1/integrations/envoylite/render", bytes.NewBufferString(body)))
	if w.Code != http.StatusOK {
		t.Fatalf("RenderEnvoyLite failed: %d %s", w.Code, w.Body.String())
	}
	var bundle envoylite.Bundle
	if err := json.Unmarshal(w.Body.Bytes(), &bundle); err != nil {
		t.Fatal(err)
	}
	var envoyYAML string
	for _, a := range bundle.Artifacts {
		if a.Path == "envoy.yaml" {
			envoyYAML = a.Content
			break
		}
	}
	if envoyYAML == "" {
		t.Fatal("missing envoy.yaml artifact")
	}
	for _, want := range []string{"/api/v1/egress/", "https://antigravity.google", "http://localhost:3000", "envoy.filters.http.cors"} {
		if !strings.Contains(envoyYAML, want) {
			t.Errorf("envoy.yaml missing %q", want)
		}
	}

	// Rejects allow_egress_callout in envoy-gateway mode and wildcard browser_origins.
	for name, bad := range map[string]string{
		"gateway-callout": `{"mode":"envoy-gateway","aiplex_upstream":"https://aiplex-api.internal:8443","require_access_point":true,"allow_egress_callout":true}`,
		"wildcard-origin": `{"mode":"standalone","aiplex_upstream":"https://aiplex-api.internal:8443","browser_origins":["https://*.google.com"]}`,
	} {
		w := httptest.NewRecorder()
		ih.RenderEnvoyLite(w, httptest.NewRequest(http.MethodPost, "/api/v1/integrations/envoylite/render", bytes.NewBufferString(bad)))
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "INVALID_ENVOYLITE_REQUEST") {
			t.Errorf("%s: got %d %s, want 400 INVALID_ENVOYLITE_REQUEST", name, w.Code, w.Body.String())
		}
	}
}

func keysOf(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
