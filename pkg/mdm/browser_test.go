package mdm

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const testExtensionID = "abcdefghijklmnopabcdefghijklmnop"

func sampleBrowserPolicy() *BrowserMDMPolicy {
	return &BrowserMDMPolicy{
		AllowedWorkspaceDomains: []string{"Corp.Example.com", "eng.example.com"},
		ProxyPacURL:             "https://swp.corp.example/proxy.pac",
		ExtensionID:             testExtensionID,
		ExtensionUpdateURL:      "https://clients2.google.com/service/update2/crx",
		EgressCalloutURL:        "https://aiplex.example.com/api/v1/egress",
		ManagedOrigins:          []string{"https://antigravity.google", "https://aiplex.example.com"},
	}
}

func TestBrowserClientsRegisteredInCatalog(t *testing.T) {
	cat := Catalog()
	found := map[string]bool{}
	for _, c := range cat.Clients {
		found[c.ID] = true
	}
	for _, id := range []string{ClientAntigravityWeb, ClientChromeEnterprise, ClientEdgeEnterprise} {
		if !found[id] {
			t.Errorf("Catalog().Clients missing %q", id)
		}
	}
}

func TestBrowserMDMMacOSJamfAndKandjiMobileConfig(t *testing.T) {
	for _, target := range []string{TargetJamf, TargetKandji} {
		t.Run(target, func(t *testing.T) {
			b, err := Render(Request{
				AccessPointID: "eng-web",
				BaseURL:       "https://aiplex.example.com",
				ContextName:   "prod",
				Organization:  "Acme Corp",
				MDMTarget:     target,
				OS:            OSMacOS,
				Clients:       []string{ClientAntigravityWeb},
				BrowserPolicy: sampleBrowserPolicy(),
			})
			if err != nil {
				t.Fatalf("Render(%s): %v", target, err)
			}
			assertZeroSecretArtifacts(t, b)

			chromeJSON := findArtifact(t, b, "managed/chrome-enterprise-policy.json")
			edgeJSON := findArtifact(t, b, "managed/edge-enterprise-policy.json")
			if chromeJSON.TargetPath != "/Library/Application Support/aiplex/browser/chrome-managed-policy.json" ||
				edgeJSON.TargetPath != "/Library/Application Support/aiplex/browser/edge-managed-policy.json" {
				t.Fatalf("unexpected macOS browser TargetPaths: chrome=%q edge=%q", chromeJSON.TargetPath, edgeJSON.TargetPath)
			}

			enrollment, err := DecodeEnrollment(strings.NewReader(findArtifact(t, b, "enrollment.json").Content))
			if err != nil {
				t.Fatalf("DecodeEnrollment: %v", err)
			}
			enrolled := map[string]bool{}
			for _, f := range enrollment.Files {
				enrolled[f.Path] = true
			}
			if !enrolled[chromeJSON.TargetPath] || !enrolled[edgeJSON.TargetPath] {
				t.Fatalf("macOS browser paths missing from enrollment.json: %+v", enrollment.Files)
			}

			mc := findArtifact(t, b, "mdm/"+target+"-aiplex-eng-web.mobileconfig")
			var parsed any
			if err := xml.Unmarshal([]byte(mc.Content), &parsed); err != nil {
				t.Fatalf("invalid mobileconfig XML: %v\n%s", err, mc.Content)
			}
			for _, want := range []string{
				"<key>com.aiplex.cli</key>",
				"<key>com.google.Chrome</key>",
				"<key>com.microsoft.Edge</key>",
				"<key>com.google.Chrome.extensions." + testExtensionID + "</key>",
				"<key>com.microsoft.Edge.extensions." + testExtensionID + "</key>",
				"<string>corp.example.com,eng.example.com</string>",
				"<string>.*@(corp\\.example\\.com|eng\\.example\\.com)$</string>",
				"<string>pac_script</string>",
				"<string>https://swp.corp.example/proxy.pac</string>",
				"<string>https://aiplex.example.com/api/v1/egress</string>",
				"<string>eng-web</string>",
			} {
				if !strings.Contains(mc.Content, want) {
					t.Errorf("%s mobileconfig missing %s", target, want)
				}
			}
		})
	}
}

func TestBrowserMDMLinuxChromeAndEdge(t *testing.T) {
	// Selective Chrome-only bundle.
	chromeOnly, err := Render(Request{
		AccessPointID: "eng-web",
		BaseURL:       "https://aiplex.example.com",
		MDMTarget:     TargetFleet,
		OS:            OSLinux,
		Clients:       []string{ClientChromeEnterprise},
		BrowserPolicy: sampleBrowserPolicy(),
	})
	if err != nil {
		t.Fatalf("Render chrome-only linux: %v", err)
	}
	assertZeroSecretArtifacts(t, chromeOnly)
	chromeArt := findArtifact(t, chromeOnly, "managed/chrome-enterprise-policy.json")
	if chromeArt.TargetPath != "/etc/opt/chrome/policies/managed/aiplex-browser-policy.json" {
		t.Fatalf("unexpected Linux Chrome target: %q", chromeArt.TargetPath)
	}
	for _, a := range chromeOnly.Artifacts {
		if a.Path == "managed/edge-enterprise-policy.json" {
			t.Fatal("chrome-enterprise only request unexpectedly emitted edge policy")
		}
	}

	// Selective Edge-only bundle.
	edgeOnly, err := Render(Request{
		AccessPointID: "eng-web",
		BaseURL:       "https://aiplex.example.com",
		MDMTarget:     TargetFiles,
		OS:            OSLinux,
		Clients:       []string{ClientEdgeEnterprise},
		BrowserPolicy: sampleBrowserPolicy(),
	})
	if err != nil {
		t.Fatalf("Render edge-only linux: %v", err)
	}
	edgeArt := findArtifact(t, edgeOnly, "managed/edge-enterprise-policy.json")
	if edgeArt.TargetPath != "/etc/opt/edge/policies/managed/aiplex-browser-policy.json" {
		t.Fatalf("unexpected Linux Edge target: %q", edgeArt.TargetPath)
	}
	for _, a := range edgeOnly.Artifacts {
		if a.Path == "managed/chrome-enterprise-policy.json" {
			t.Fatal("edge-enterprise only request unexpectedly emitted chrome policy")
		}
	}

	// Validate parsed policy structure & reconcile on Linux root.
	var doc map[string]any
	if err := json.Unmarshal([]byte(chromeArt.Content), &doc); err != nil {
		t.Fatalf("invalid Chrome policy JSON: %v", err)
	}
	if doc["AllowedDomainsForApps"] != "corp.example.com,eng.example.com" ||
		doc["RestrictSigninToPattern"] != `.*@(corp\.example\.com|eng\.example\.com)$` ||
		doc["ProxyMode"] != "pac_script" ||
		doc["ProxyPacUrl"] != "https://swp.corp.example/proxy.pac" {
		t.Fatalf("unexpected policy fields: %+v", doc)
	}
	thirdParty := doc["3rdparty"].(map[string]any)["extensions"].(map[string]any)[testExtensionID].(map[string]any)
	if thirdParty["aiplex_base_url"] != "https://aiplex.example.com" ||
		thirdParty["access_point_id"] != "eng-web" ||
		thirdParty["egress_callout_url"] != "https://aiplex.example.com/api/v1/egress" ||
		thirdParty["mode"] != "managed-egress" {
		t.Fatalf("unexpected 3rdparty managed storage: %+v", thirdParty)
	}

	if runtime.GOOS != "windows" {
		enrollment, err := DecodeEnrollment(strings.NewReader(findArtifact(t, chromeOnly, "enrollment.json").Content))
		if err != nil {
			t.Fatalf("DecodeEnrollment: %v", err)
		}
		root := t.TempDir()
		plan, err := reconcile(context.Background(), enrollment, nil, true, OSLinux, root)
		if err != nil {
			t.Fatalf("reconcile linux browser policy: %v", err)
		}
		if !plan.Has("install") {
			t.Fatalf("expected install action, got %+v", plan)
		}
		installed, err := os.ReadFile(filepath.Join(root, "/etc/opt/chrome/policies/managed/aiplex-browser-policy.json"))
		if err != nil || string(installed) != chromeArt.Content {
			t.Fatalf("reconciled Chrome policy mismatch: err=%v", err)
		}
	}
}

func TestBrowserMDMWindowsIntuneAndFiles(t *testing.T) {
	b, err := Render(Request{
		AccessPointID: "eng-web",
		BaseURL:       "https://aiplex.example.com",
		MDMTarget:     TargetIntune,
		OS:            OSWindows,
		Clients:       []string{ClientAntigravityWeb},
		BrowserPolicy: sampleBrowserPolicy(),
	})
	if err != nil {
		t.Fatalf("Render Intune Windows browser policy: %v", err)
	}
	assertZeroSecretArtifacts(t, b)

	chromeReg := findArtifact(t, b, "managed/chrome-enterprise-policy.reg")
	edgeReg := findArtifact(t, b, "managed/edge-enterprise-policy.reg")
	if chromeReg.TargetPath != `C:\ProgramData\aiplex\browser\chrome-policy.reg` ||
		edgeReg.TargetPath != `C:\ProgramData\aiplex\browser\edge-policy.reg` {
		t.Fatalf("unexpected Windows .reg TargetPaths: chrome=%q edge=%q", chromeReg.TargetPath, edgeReg.TargetPath)
	}
	for _, tc := range []struct {
		name, content, rootKey string
	}{
		{"chrome", chromeReg.Content, `HKEY_LOCAL_MACHINE\SOFTWARE\Policies\Google\Chrome`},
		{"edge", edgeReg.Content, `HKEY_LOCAL_MACHINE\SOFTWARE\Policies\Microsoft\Edge`},
	} {
		for _, want := range []string{
			"Windows Registry Editor Version 5.00",
			"[" + tc.rootKey + "]",
			`"AllowedDomainsForApps"="corp.example.com,eng.example.com"`,
			`"ProxyMode"="pac_script"`,
			`"ProxyPacUrl"="https://swp.corp.example/proxy.pac"`,
			"[" + tc.rootKey + `\ExtensionInstallForcelist]`,
			"[" + tc.rootKey + `\3rdparty\extensions\` + testExtensionID + `\policy]`,
			`"aiplex_base_url"="https://aiplex.example.com"`,
			`"access_point_id"="eng-web"`,
			`"egress_callout_url"="https://aiplex.example.com/api/v1/egress"`,
		} {
			if !strings.Contains(tc.content, want) {
				t.Errorf("%s .reg missing %s:\n%s", tc.name, want, tc.content)
			}
		}
	}

	oma := findArtifact(t, b, "mdm/intune-browser-oma-uri-eng-web.json")
	var omaDoc struct {
		Schema  string `json:"schema"`
		OMAURIs []struct {
			Browser string `json:"browser"`
			OMAURI  string `json:"oma_uri"`
			Value   string `json:"value"`
		} `json:"oma_uris"`
	}
	if err := json.Unmarshal([]byte(oma.Content), &omaDoc); err != nil {
		t.Fatalf("invalid Intune OMA-URI JSON: %v", err)
	}
	if omaDoc.Schema != "aiplex.intune.browser-oma-uri/v1" || len(omaDoc.OMAURIs) == 0 {
		t.Fatalf("unexpected Intune OMA-URI doc: %+v", omaDoc)
	}
	var sawChromeURI, sawEdgeURI bool
	for _, e := range omaDoc.OMAURIs {
		if strings.HasPrefix(e.OMAURI, "./Device/Vendor/MSFT/Policy/Config/Chrome~Policy~googlechrome/") {
			sawChromeURI = true
		}
		if strings.HasPrefix(e.OMAURI, "./Device/Vendor/MSFT/Policy/Config/Edge~Policy~microsoft_edge/") {
			sawEdgeURI = true
		}
	}
	if !sawChromeURI || !sawEdgeURI {
		t.Fatalf("expected both Chrome and Edge Intune OMA-URI entries: %+v", omaDoc.OMAURIs)
	}

	enrollment, err := DecodeEnrollment(strings.NewReader(findArtifact(t, b, "enrollment.json").Content))
	if err != nil {
		t.Fatalf("DecodeEnrollment Windows: %v", err)
	}
	enrolled := map[string]bool{}
	for _, f := range enrollment.Files {
		enrolled[f.Path] = true
	}
	if !enrolled[`C:\ProgramData\aiplex\browser\chrome-policy.reg`] || !enrolled[`C:\ProgramData\aiplex\browser\edge-policy.reg`] {
		t.Fatalf("Windows browser .reg files missing from enrollment.json: %+v", enrollment.Files)
	}

	// TargetFiles on Windows also stages .reg files without Intune OMA-URI.
	filesBundle, err := Render(Request{
		AccessPointID: "eng-web",
		BaseURL:       "https://aiplex.example.com",
		MDMTarget:     TargetFiles,
		OS:            OSWindows,
		Clients:       []string{ClientChromeEnterprise},
		BrowserPolicy: sampleBrowserPolicy(),
	})
	if err != nil {
		t.Fatal(err)
	}
	findArtifact(t, filesBundle, "managed/chrome-enterprise-policy.reg")
}

func TestBlockUnmanagedAntigravityWebCaveatAndURLBlocklist(t *testing.T) {
	// Without companion extension or PAC proxy, URLBlocklist includes antigravity.google.
	staticBlock, err := Render(Request{
		AccessPointID: "eng-web",
		BaseURL:       "https://aiplex.example.com",
		MDMTarget:     TargetFiles,
		OS:            OSLinux,
		Clients:       []string{ClientChromeEnterprise},
		BrowserPolicy: &BrowserMDMPolicy{
			BlockUnmanagedAntigravityWeb: true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	content := findArtifact(t, staticBlock, "managed/chrome-enterprise-policy.json").Content
	if !strings.Contains(content, `"antigravity.google"`) || !strings.Contains(content, `"URLBlocklist"`) {
		t.Fatalf("expected URLBlocklist with antigravity.google when no companion/PAC active:\n%s", content)
	}
	if !strings.Contains(strings.Join(staticBlock.Warnings, "\n"), "Caveat:") {
		t.Fatalf("missing caveat warning for BlockUnmanagedAntigravityWeb: %v", staticBlock.Warnings)
	}

	// With active companion extension or PAC proxy, URLBlocklist omits antigravity.google and documents caveat.
	withCompanion, err := Render(Request{
		AccessPointID: "eng-web",
		BaseURL:       "https://aiplex.example.com",
		MDMTarget:     TargetFiles,
		OS:            OSLinux,
		Clients:       []string{ClientChromeEnterprise},
		BrowserPolicy: &BrowserMDMPolicy{
			ProxyPacURL:                  "https://swp.corp.example/proxy.pac",
			BlockUnmanagedAntigravityWeb: true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	companionContent := findArtifact(t, withCompanion, "managed/chrome-enterprise-policy.json").Content
	if strings.Contains(companionContent, `"URLBlocklist"`) {
		t.Fatalf("URLBlocklist should not block antigravity.google while PAC proxy is active:\n%s", companionContent)
	}
	if !strings.Contains(companionContent, `"IncognitoModeAvailability": 1`) || !strings.Contains(companionContent, `"BrowserGuestModeEnabled": false`) {
		t.Fatalf("expected Guest/Incognito lockdown in %s", companionContent)
	}
	if !strings.Contains(strings.Join(withCompanion.Warnings, "\n"), "Caveat:") {
		t.Fatalf("missing caveat warning when companion/PAC active: %v", withCompanion.Warnings)
	}
}

func TestEnrollmentAllowedTargetExactBrowserPaths(t *testing.T) {
	allowed := []struct{ os, path string }{
		{OSLinux, "/etc/opt/chrome/policies/managed/aiplex-browser-policy.json"},
		{OSLinux, "/etc/opt/edge/policies/managed/aiplex-browser-policy.json"},
		{OSMacOS, "/Library/Application Support/aiplex/browser/chrome-managed-policy.json"},
		{OSMacOS, "/Library/Application Support/aiplex/browser/edge-managed-policy.json"},
		{OSWindows, `C:\ProgramData\aiplex\browser\chrome-policy.reg`},
		{OSWindows, `C:\ProgramData\aiplex\browser\edge-policy.reg`},
	}
	for _, tc := range allowed {
		if !IsManagedPath(tc.os, tc.path) {
			t.Errorf("IsManagedPath(%q, %q) = false, want true", tc.os, tc.path)
		}
	}

	rejected := []struct{ os, path string }{
		{OSLinux, "~/.config/google-chrome/policy.json"},
		{OSLinux, "/etc/opt/chrome/policies/managed/other.json"},
		{OSLinux, "/tmp/aiplex-browser-policy.json"},
		{OSLinux, "/Library/Application Support/aiplex/browser/chrome-managed-policy.json"},
		{OSMacOS, "~/Library/Application Support/aiplex/browser/chrome-managed-policy.json"},
		{OSMacOS, "/etc/opt/chrome/policies/managed/aiplex-browser-policy.json"},
		{OSWindows, `~\AppData\Local\chrome-policy.reg`},
		{OSWindows, `C:\Users\dev\chrome-policy.reg`},
	}
	for _, tc := range rejected {
		if IsManagedPath(tc.os, tc.path) {
			t.Errorf("IsManagedPath(%q, %q) = true, want false", tc.os, tc.path)
		}
		raw, _ := json.Marshal(Enrollment{Version: "v1", OS: tc.os, Files: []ManagedFile{{Path: tc.path, Content: "{}"}}})
		if _, err := DecodeEnrollment(strings.NewReader(string(raw))); err == nil {
			t.Errorf("DecodeEnrollment accepted untrusted path %q on %s", tc.path, tc.os)
		}
	}
}

func TestBrowserMDMPolicyValidationRefusalsAndZeroSecrets(t *testing.T) {
	badPolicies := map[string]BrowserMDMPolicy{
		"short extension id":         {ExtensionID: "abcdef"},
		"uppercase extension id":     {ExtensionID: strings.ToUpper(testExtensionID)},
		"non a-p char extension id":  {ExtensionID: "abcdefghijklmnoqabcdefghijklmnop"},
		"update url without ext id":  {ExtensionUpdateURL: "https://clients2.google.com/service/update2/crx"},
		"http update url":            {ExtensionID: testExtensionID, ExtensionUpdateURL: "http://127.0.0.1:8080/update.xml"},
		"wildcard domain":            {AllowedWorkspaceDomains: []string{"*.corp.example"}},
		"ip domain":                  {AllowedWorkspaceDomains: []string{"127.0.0.1"}},
		"single-label domain":        {AllowedWorkspaceDomains: []string{"localhost"}},
		"duplicate domain":           {AllowedWorkspaceDomains: []string{"corp.example", "CORP.EXAMPLE"}},
		"http non-loopback pac":      {ProxyPacURL: "http://proxy.corp.example/proxy.pac"},
		"pac with userinfo":          {ProxyPacURL: "https://user:pass@proxy.corp.example/proxy.pac"},
		"pac with newline":           {ProxyPacURL: "https://proxy.corp.example/proxy.pac\nEvil=1"},
		"http non-loopback callout":  {EgressCalloutURL: "http://egress.corp.example/api/v1/egress"},
		"wildcard managed origin":    {ManagedOrigins: []string{"https://*.antigravity.google"}},
		"origin with path":           {ManagedOrigins: []string{"https://antigravity.google/app"}},
		"secret token in domain":     {AllowedWorkspaceDomains: []string{"sk-ant-secret.example.com"}},
		"secret jwt in pac url":      {ProxyPacURL: "https://eyJhbGciOiJIUzI1NiJ9.example.com/proxy.pac"},
	}
	for name, bp := range badPolicies {
		bpCopy := bp
		_, err := Render(Request{
			AccessPointID: "eng-web",
			BaseURL:       "https://aiplex.example.com",
			MDMTarget:     TargetFiles,
			OS:            OSLinux,
			Clients:       []string{ClientChromeEnterprise},
			BrowserPolicy: &bpCopy,
		})
		if err == nil {
			t.Errorf("%s: expected validation refusal, got nil", name)
		}
	}

	// Loopback HTTP PAC URL and EgressCalloutURL are allowed for local dev stacks.
	devBundle, err := Render(Request{
		AccessPointID: "local-web",
		BaseURL:       "http://127.0.0.1:8080",
		MDMTarget:     TargetFiles,
		OS:            OSLinux,
		Clients:       []string{ClientAntigravityWeb},
		BrowserPolicy: &BrowserMDMPolicy{
			ProxyPacURL:      "http://127.0.0.1:8888/proxy.pac",
			EgressCalloutURL: "http://localhost:8080/api/v1/egress",
			ExtensionID:      testExtensionID,
			ManagedOrigins:   []string{"https://antigravity.google", "http://127.0.0.1:8080"},
		},
	})
	if err != nil {
		t.Fatalf("expected loopback dev browser policy to succeed: %v", err)
	}
	assertZeroSecretArtifacts(t, devBundle)
}

func TestChromeEnterpriseScaffoldFilesMatchSchema(t *testing.T) {
	manifestRaw, err := os.ReadFile(filepath.Join("..", "..", "integrations", "chrome-enterprise", "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	var manifest map[string]any
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil {
		t.Fatalf("parse manifest.json: %v", err)
	}
	if manifest["manifest_version"] != float64(3) {
		t.Fatalf("manifest_version = %v, want 3", manifest["manifest_version"])
	}
	storageCfg, _ := manifest["storage"].(map[string]any)
	if storageCfg["managed_schema"] != "managed_schema.json" {
		t.Fatalf("unexpected storage.managed_schema: %v", storageCfg)
	}

	schemaRaw, err := os.ReadFile(filepath.Join("..", "..", "integrations", "chrome-enterprise", "managed_schema.json"))
	if err != nil {
		t.Fatalf("read managed_schema.json: %v", err)
	}
	var schema struct {
		Properties map[string]any `json:"properties"`
	}
	if err := json.Unmarshal(schemaRaw, &schema); err != nil {
		t.Fatalf("parse managed_schema.json: %v", err)
	}
	storage := buildManagedExtensionStorage(
		Request{AccessPointID: "eng-web", BaseURL: "https://aiplex.example.com"},
		resolvedBrowserPolicy{
			AllowedWorkspaceDomains: []string{"corp.example.com"},
			EgressCalloutURL:        "https://aiplex.example.com/api/v1/egress",
			Mode:                    "managed-egress",
		},
	)
	for k := range storage {
		if _, ok := schema.Properties[k]; !ok {
			t.Errorf("managed_schema.json missing property %q emitted by pkg/mdm", k)
		}
	}
}

func assertZeroSecretArtifacts(t *testing.T, b Bundle) {
	t.Helper()
	for _, a := range b.Artifacts {
		lower := strings.ToLower(a.Content)
		for _, marker := range []string{"sk-ant-", "sk-proj-", "eyjhbgci", "aiza", "ghp_", "gho_", "glpat-", "xoxb-", "-----begin "} {
			if strings.Contains(lower, marker) {
				t.Fatalf("artifact %s contains secret-like marker %q", a.Path, marker)
			}
		}
		if a.Path != "README.md" && strings.Contains(lower, "bearer ") {
			t.Fatalf("artifact %s contains bearer header/token marker", a.Path)
		}
	}
}

