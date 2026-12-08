package mdm

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
)

var (
	chromeExtensionIDRe = regexp.MustCompile(`^[a-p]{32}$`)
	workspaceDomainRe   = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)+$`)
	secretMarkers       = []string{
		"sk-ant-",
		"sk-proj-",
		"aiza",
		"ghp_",
		"gho_",
		"glpat-",
		"xoxb-",
		"eyjhbgci",
		"bearer ",
		"basic ",
		"-----begin ",
	}
)

// BrowserMDMPolicy defines zero-secret enterprise browser policies for Chrome
// and Microsoft Edge (e.g. for Antigravity Web workspace sign-in restriction,
// Secure Web Proxy PAC routing, and managed companion extension storage).
type BrowserMDMPolicy struct {
	AllowedWorkspaceDomains      []string `json:"allowed_workspace_domains,omitempty"`
	ProxyPacURL                  string   `json:"proxy_pac_url,omitempty"`
	BlockUnmanagedAntigravityWeb bool     `json:"block_unmanaged_antigravity_web,omitempty"`
	ExtensionID                  string   `json:"extension_id,omitempty"`
	ExtensionUpdateURL           string   `json:"extension_update_url,omitempty"`
	EgressCalloutURL             string   `json:"egress_callout_url,omitempty"`
	ManagedOrigins               []string `json:"managed_origins,omitempty"`
}

const defaultChromeWebStoreUpdateURL = "https://clients2.google.com/service/update2/crx"

// Validate checks every BrowserMDMPolicy field strictly and fails closed on
// invalid domains, unsafe URLs, wildcard origins, invalid extension IDs, or
// secret-like tokens.
func (p BrowserMDMPolicy) Validate() error {
	if _, err := p.normalize(""); err != nil {
		return err
	}
	return nil
}

type resolvedBrowserPolicy struct {
	AllowedWorkspaceDomains      []string
	RestrictSigninPattern        string
	ProxyPacURL                  string
	BlockUnmanagedAntigravityWeb bool
	ExtensionID                  string
	ExtensionUpdateURL           string
	EgressCalloutURL             string
	ManagedOrigins               []string
	RuntimeAllowedHosts          []string
	CompanionActive              bool
	Mode                         string
}

func (p BrowserMDMPolicy) normalize(baseURL string) (resolvedBrowserPolicy, error) {
	var out resolvedBrowserPolicy
	if len(p.AllowedWorkspaceDomains) > 64 {
		return out, fmt.Errorf("browser_policy.allowed_workspace_domains exceeds maximum count of 64")
	}
	seenDomains := make(map[string]bool, len(p.AllowedWorkspaceDomains))
	for _, raw := range p.AllowedWorkspaceDomains {
		if raw == "" || strings.TrimSpace(raw) != raw {
			return out, fmt.Errorf("browser_policy.allowed_workspace_domains entries must be non-empty DNS domains without surrounding whitespace")
		}
		if err := rejectSecretOrControl("allowed_workspace_domains", raw); err != nil {
			return out, err
		}
		d := strings.ToLower(raw)
		if len(d) > 253 || strings.Contains(d, "*") || net.ParseIP(d) != nil || !workspaceDomainRe.MatchString(d) {
			return out, fmt.Errorf("invalid browser_policy.allowed_workspace_domains entry %q", raw)
		}
		if seenDomains[d] {
			return out, fmt.Errorf("duplicate browser_policy.allowed_workspace_domains entry %q", raw)
		}
		seenDomains[d] = true
		out.AllowedWorkspaceDomains = append(out.AllowedWorkspaceDomains, d)
	}
	if len(out.AllowedWorkspaceDomains) > 0 {
		out.RestrictSigninPattern = buildRestrictSigninPattern(out.AllowedWorkspaceDomains)
	}

	if p.ProxyPacURL != "" {
		if strings.TrimSpace(p.ProxyPacURL) != p.ProxyPacURL {
			return out, fmt.Errorf("browser_policy.proxy_pac_url must not have surrounding whitespace")
		}
		if err := rejectSecretOrControl("proxy_pac_url", p.ProxyPacURL); err != nil {
			return out, err
		}
		if err := validateBaseURL(p.ProxyPacURL); err != nil {
			return out, fmt.Errorf("invalid browser_policy.proxy_pac_url: %w", err)
		}
		out.ProxyPacURL = p.ProxyPacURL
	}

	if p.ExtensionID != "" {
		if !chromeExtensionIDRe.MatchString(p.ExtensionID) {
			return out, fmt.Errorf("browser_policy.extension_id must be a 32-character lowercase [a-p] Chrome extension ID")
		}
		out.ExtensionID = p.ExtensionID
	}

	if p.ExtensionUpdateURL != "" {
		if out.ExtensionID == "" {
			return out, fmt.Errorf("browser_policy.extension_update_url requires extension_id")
		}
		if strings.TrimSpace(p.ExtensionUpdateURL) != p.ExtensionUpdateURL {
			return out, fmt.Errorf("browser_policy.extension_update_url must not have surrounding whitespace")
		}
		if err := rejectSecretOrControl("extension_update_url", p.ExtensionUpdateURL); err != nil {
			return out, err
		}
		if err := validateBaseURL(p.ExtensionUpdateURL); err != nil {
			return out, fmt.Errorf("invalid browser_policy.extension_update_url: %w", err)
		}
		u, _ := url.Parse(p.ExtensionUpdateURL)
		if u.Scheme != "https" {
			return out, fmt.Errorf("browser_policy.extension_update_url requires HTTPS")
		}
		out.ExtensionUpdateURL = p.ExtensionUpdateURL
	} else if out.ExtensionID != "" {
		out.ExtensionUpdateURL = defaultChromeWebStoreUpdateURL
	}

	if p.EgressCalloutURL != "" {
		if strings.TrimSpace(p.EgressCalloutURL) != p.EgressCalloutURL {
			return out, fmt.Errorf("browser_policy.egress_callout_url must not have surrounding whitespace")
		}
		if err := rejectSecretOrControl("egress_callout_url", p.EgressCalloutURL); err != nil {
			return out, err
		}
		if err := validateBaseURL(p.EgressCalloutURL); err != nil {
			return out, fmt.Errorf("invalid browser_policy.egress_callout_url: %w", err)
		}
		out.EgressCalloutURL = strings.TrimRight(p.EgressCalloutURL, "/")
	} else if baseURL != "" {
		out.EgressCalloutURL = strings.TrimRight(baseURL, "/") + "/api/v1/egress"
	}

	if len(p.ManagedOrigins) > 64 {
		return out, fmt.Errorf("browser_policy.managed_origins exceeds maximum count of 64")
	}
	seenOrigins := make(map[string]bool, len(p.ManagedOrigins))
	for _, raw := range p.ManagedOrigins {
		if raw == "" || strings.TrimSpace(raw) != raw {
			return out, fmt.Errorf("browser_policy.managed_origins entries must not be empty or have surrounding whitespace")
		}
		if strings.Contains(raw, "*") {
			return out, fmt.Errorf("browser_policy.managed_origins must not contain wildcards: %q", raw)
		}
		if err := rejectSecretOrControl("managed_origins", raw); err != nil {
			return out, err
		}
		if err := validateBaseURL(raw); err != nil {
			return out, fmt.Errorf("invalid browser_policy.managed_origins entry %q: %w", raw, err)
		}
		u, _ := url.Parse(raw)
		if u.Path != "" && u.Path != "/" {
			return out, fmt.Errorf("browser_policy.managed_origins entry %q must be an origin without a path", raw)
		}
		origin := strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
		if seenOrigins[origin] {
			return out, fmt.Errorf("duplicate browser_policy.managed_origins entry %q", raw)
		}
		seenOrigins[origin] = true
		out.ManagedOrigins = append(out.ManagedOrigins, origin)
	}

	out.BlockUnmanagedAntigravityWeb = p.BlockUnmanagedAntigravityWeb
	out.CompanionActive = out.ExtensionID != "" || out.ProxyPacURL != ""
	if out.ProxyPacURL == "" && out.ExtensionID != "" {
		out.Mode = "gateway-bridge"
	} else {
		out.Mode = "managed-egress"
	}

	if len(out.ManagedOrigins) > 0 {
		out.RuntimeAllowedHosts = slices.Clone(out.ManagedOrigins)
	} else if out.ExtensionID != "" {
		hosts := []string{"https://antigravity.google"}
		for _, candidate := range []string{baseURL, out.EgressCalloutURL} {
			if origin := extractOrigin(candidate); origin != "" && !slices.Contains(hosts, origin) {
				hosts = append(hosts, origin)
			}
		}
		sort.Strings(hosts)
		out.RuntimeAllowedHosts = hosts
	}

	return out, nil
}

func rejectSecretOrControl(field, value string) error {
	if strings.ContainsAny(value, "\x00\r\n\t") {
		return fmt.Errorf("browser_policy.%s contains forbidden control characters", field)
	}
	lower := strings.ToLower(value)
	for _, marker := range secretMarkers {
		if strings.Contains(lower, marker) {
			return fmt.Errorf("browser_policy.%s appears to embed a credential or secret; secrets are forbidden in MDM bundles", field)
		}
	}
	return nil
}

func extractOrigin(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
}

func buildRestrictSigninPattern(domains []string) string {
	escaped := make([]string, len(domains))
	for i, d := range domains {
		escaped[i] = strings.ReplaceAll(d, ".", `\.`)
	}
	if len(escaped) == 1 {
		return `.*@` + escaped[0] + `$`
	}
	return `.*@(` + strings.Join(escaped, `|`) + `)$`
}

func browserSelection(req Request, seen map[string]bool) (wantChrome, wantEdge bool) {
	explicitBrowser := seen[ClientChromeEnterprise] || seen[ClientEdgeEnterprise]
	wantChrome = seen[ClientChromeEnterprise] || ((seen[ClientAntigravityWeb] || req.BrowserPolicy != nil) && !explicitBrowser)
	wantEdge = seen[ClientEdgeEnterprise] || ((seen[ClientAntigravityWeb] || req.BrowserPolicy != nil) && !explicitBrowser)
	return wantChrome, wantEdge
}

func resolveRequestBrowserPolicy(req Request) (resolvedBrowserPolicy, error) {
	var bp BrowserMDMPolicy
	if req.BrowserPolicy != nil {
		bp = *req.BrowserPolicy
	}
	return bp.normalize(req.BaseURL)
}

func appendBrowserArtifacts(bundle *Bundle, req Request, wantChrome, wantEdge bool) error {
	resolved, err := resolveRequestBrowserPolicy(req)
	if err != nil {
		return err
	}

	if req.OS == OSWindows {
		if wantChrome {
			bundle.Artifacts = append(bundle.Artifacts, Artifact{
				Path:        "managed/chrome-enterprise-policy.reg",
				TargetPath:  `C:\ProgramData\aiplex\browser\chrome-policy.reg`,
				Format:      "reg",
				Description: "Chrome Enterprise Windows Registry policy (.reg) for Antigravity Web & AIPlex browser governance (zero secrets).",
				Content:     buildWindowsBrowserReg(`HKEY_LOCAL_MACHINE\SOFTWARE\Policies\Google\Chrome`, req, resolved),
			})
		}
		if wantEdge {
			bundle.Artifacts = append(bundle.Artifacts, Artifact{
				Path:        "managed/edge-enterprise-policy.reg",
				TargetPath:  `C:\ProgramData\aiplex\browser\edge-policy.reg`,
				Format:      "reg",
				Description: "Microsoft Edge Enterprise Windows Registry policy (.reg) for Antigravity Web & AIPlex browser governance (zero secrets).",
				Content:     buildWindowsBrowserReg(`HKEY_LOCAL_MACHINE\SOFTWARE\Policies\Microsoft\Edge`, req, resolved),
			})
		}
	} else {
		policyDoc := buildBrowserPolicyJSON(req, resolved)
		content := mustJSON(policyDoc)
		if wantChrome {
			target := "/etc/opt/chrome/policies/managed/aiplex-browser-policy.json"
			if req.OS == OSMacOS {
				target = "/Library/Application Support/aiplex/browser/chrome-managed-policy.json"
			}
			bundle.Artifacts = append(bundle.Artifacts, Artifact{
				Path:        "managed/chrome-enterprise-policy.json",
				TargetPath:  target,
				Format:      "json",
				Description: "Chrome Enterprise managed policy JSON for Antigravity Web & AIPlex browser governance (zero secrets).",
				Content:     content,
			})
		}
		if wantEdge {
			target := "/etc/opt/edge/policies/managed/aiplex-browser-policy.json"
			if req.OS == OSMacOS {
				target = "/Library/Application Support/aiplex/browser/edge-managed-policy.json"
			}
			bundle.Artifacts = append(bundle.Artifacts, Artifact{
				Path:        "managed/edge-enterprise-policy.json",
				TargetPath:  target,
				Format:      "json",
				Description: "Microsoft Edge Enterprise managed policy JSON for Antigravity Web & AIPlex browser governance (zero secrets).",
				Content:     content,
			})
		}
	}

	bundle.Warnings = append(bundle.Warnings,
		"Hosted antigravity.google uses interactive Google Workspace sign-in and has no native gateway URL setting (`gateway.enabled` does not apply to Antigravity Web). Managed Chrome/Edge policies contain zero credentials.",
		"Managed browser proxy and extension policies do not inspect payloads on their own or prevent unproxied OS/CLI egress; pair `ProxyPacUrl` with a corporate forward proxy or Secure Web Proxy (SWP) calling `/api/v1/egress/evaluate` and enforce firewall egress separately.",
	)
	if resolved.BlockUnmanagedAntigravityWeb {
		if resolved.CompanionActive {
			bundle.Warnings = append(bundle.Warnings, "block_unmanaged_antigravity_web disabled Guest/Incognito profiles and omitted \"antigravity.google\" from URLBlocklist because proxy_pac_url or companion extension_id is active. Caveat: Chrome/Edge URLBlocklist is static and cannot gate on proxy or extension health; enforce direct-egress blocking at your corporate forward proxy / SWP.")
		} else {
			bundle.Warnings = append(bundle.Warnings, "block_unmanaged_antigravity_web added \"antigravity.google\" to URLBlocklist because neither proxy_pac_url nor extension_id is active. Caveat: URLBlocklist blocks antigravity.google only in managed profiles of Chrome/Edge and does not restrict other browsers or workstations outside MDM.")
		}
	}
	if len(resolved.AllowedWorkspaceDomains) == 0 && resolved.ProxyPacURL == "" && resolved.ExtensionID == "" && !resolved.BlockUnmanagedAntigravityWeb {
		bundle.Warnings = append(bundle.Warnings, "No browser_policy restrictions (allowed_workspace_domains, proxy_pac_url, extension_id, or block_unmanaged_antigravity_web) were specified; supply browser_policy fields to enforce domain sign-in locks, PAC egress routing, or companion extension managed storage.")
	}

	if req.OS == OSWindows {
		bundle.NextSteps = append(bundle.NextSteps, "Import the staged Windows .reg policy files under C:\\ProgramData\\aiplex\\browser\\ via Group Policy/SCCM or apply the Intune OMA-URI ADMX policy descriptors, then inspect chrome://policy or edge://policy.")
	} else if req.OS == OSMacOS {
		bundle.NextSteps = append(bundle.NextSteps, "For macOS, push the generated .mobileconfig via Jamf/Kandji/Intune so com.google.Chrome / com.microsoft.Edge MCX preferences apply (macOS reads MDM profiles rather than raw JSON files), then verify in chrome://policy or edge://policy.")
	} else {
		bundle.NextSteps = append(bundle.NextSteps, "Verify Linux managed browser policies in chrome://policy or edge://policy after running `aiplex mdm apply --bundle enrollment.json`.")
	}

	return nil
}

func buildManagedExtensionStorage(req Request, r resolvedBrowserPolicy) map[string]any {
	storage := map[string]any{
		"aiplex_base_url":    req.BaseURL,
		"access_point_id":    req.AccessPointID,
		"egress_callout_url": r.EgressCalloutURL,
		"mode":               r.Mode,
	}
	if len(r.AllowedWorkspaceDomains) > 0 {
		storage["allowed_workspace_domains"] = r.AllowedWorkspaceDomains
	}
	return storage
}

func buildExtensionSettingsMap(r resolvedBrowserPolicy) map[string]any {
	extSettings := map[string]any{}
	if r.ExtensionID != "" {
		entry := map[string]any{
			"installation_mode":     "force_installed",
			"update_url":            r.ExtensionUpdateURL,
			"runtime_allowed_hosts": r.RuntimeAllowedHosts,
		}
		extSettings[r.ExtensionID] = entry
	} else if len(r.ManagedOrigins) > 0 {
		extSettings["*"] = map[string]any{
			"runtime_allowed_hosts": r.ManagedOrigins,
		}
	}
	return extSettings
}

func buildBrowserPolicyJSON(req Request, r resolvedBrowserPolicy) map[string]any {
	doc := map[string]any{}
	if len(r.AllowedWorkspaceDomains) > 0 {
		doc["AllowedDomainsForApps"] = strings.Join(r.AllowedWorkspaceDomains, ",")
		doc["RestrictSigninToPattern"] = r.RestrictSigninPattern
	}
	if r.ProxyPacURL != "" {
		doc["ProxyMode"] = "pac_script"
		doc["ProxyPacUrl"] = r.ProxyPacURL
	}
	if r.BlockUnmanagedAntigravityWeb {
		doc["BrowserGuestModeEnabled"] = false
		doc["IncognitoModeAvailability"] = 1
		if !r.CompanionActive {
			doc["URLBlocklist"] = []string{"antigravity.google"}
		}
	}
	if extSettings := buildExtensionSettingsMap(r); len(extSettings) > 0 {
		doc["ExtensionSettings"] = extSettings
	}
	if r.ExtensionID != "" {
		doc["ExtensionInstallForcelist"] = []string{r.ExtensionID + ";" + r.ExtensionUpdateURL}
		doc["3rdparty"] = map[string]any{
			"extensions": map[string]any{
				r.ExtensionID: buildManagedExtensionStorage(req, r),
			},
		}
	}
	if len(doc) == 0 {
		doc["_aiplex_egress_callout_url"] = r.EgressCalloutURL
		doc["_aiplex_notice"] = "Configure browser_policy (allowed_workspace_domains, proxy_pac_url, extension_id) to enforce browser domain restrictions, SWP PAC routing, or companion extension managed storage."
	}
	return doc
}

func regEscapeString(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return s
}

func buildWindowsBrowserReg(rootKey string, req Request, r resolvedBrowserPolicy) string {
	var b strings.Builder
	b.WriteString("Windows Registry Editor Version 5.00\r\n\r\n")
	fmt.Fprintf(&b, "; Managed by AIPlex MDM — zero-secret browser policy (%s)\r\n", req.AccessPointID)
	fmt.Fprintf(&b, "[%s]\r\n", rootKey)

	if len(r.AllowedWorkspaceDomains) > 0 {
		fmt.Fprintf(&b, "\"AllowedDomainsForApps\"=\"%s\"\r\n", regEscapeString(strings.Join(r.AllowedWorkspaceDomains, ",")))
		fmt.Fprintf(&b, "\"RestrictSigninToPattern\"=\"%s\"\r\n", regEscapeString(r.RestrictSigninPattern))
	}
	if r.ProxyPacURL != "" {
		b.WriteString("\"ProxyMode\"=\"pac_script\"\r\n")
		fmt.Fprintf(&b, "\"ProxyPacUrl\"=\"%s\"\r\n", regEscapeString(r.ProxyPacURL))
	}
	if r.BlockUnmanagedAntigravityWeb {
		b.WriteString("\"BrowserGuestModeEnabled\"=dword:00000000\r\n")
		b.WriteString("\"IncognitoModeAvailability\"=dword:00000001\r\n")
	}
	if extSettings := buildExtensionSettingsMap(r); len(extSettings) > 0 {
		raw, _ := json.Marshal(extSettings)
		fmt.Fprintf(&b, "\"ExtensionSettings\"=\"%s\"\r\n", regEscapeString(string(raw)))
	}

	if r.BlockUnmanagedAntigravityWeb && !r.CompanionActive {
		fmt.Fprintf(&b, "\r\n[%s\\URLBlocklist]\r\n", rootKey)
		b.WriteString("\"1\"=\"antigravity.google\"\r\n")
	}
	if r.ExtensionID != "" {
		fmt.Fprintf(&b, "\r\n[%s\\ExtensionInstallForcelist]\r\n", rootKey)
		fmt.Fprintf(&b, "\"1\"=\"%s\"\r\n", regEscapeString(r.ExtensionID+";"+r.ExtensionUpdateURL))

		storage := buildManagedExtensionStorage(req, r)
		fmt.Fprintf(&b, "\r\n[%s\\3rdparty\\extensions\\%s\\policy]\r\n", rootKey, r.ExtensionID)
		for _, k := range []string{"aiplex_base_url", "access_point_id", "egress_callout_url", "mode"} {
			if v, ok := storage[k].(string); ok {
				fmt.Fprintf(&b, "\"%s\"=\"%s\"\r\n", k, regEscapeString(v))
			}
		}
		if len(r.AllowedWorkspaceDomains) > 0 {
			fmt.Fprintf(&b, "\r\n[%s\\3rdparty\\extensions\\%s\\policy\\allowed_workspace_domains]\r\n", rootKey, r.ExtensionID)
			for i, d := range r.AllowedWorkspaceDomains {
				fmt.Fprintf(&b, "\"%d\"=\"%s\"\r\n", i+1, regEscapeString(d))
			}
		}
	}

	return b.String()
}

func buildIntuneBrowserOMAUri(req Request, r resolvedBrowserPolicy, wantChrome, wantEdge bool) Artifact {
	type omaEntry struct {
		Browser  string `json:"browser"`
		OMAURI   string `json:"oma_uri"`
		DataType string `json:"data_type"`
		Value    any    `json:"value"`
	}
	var entries []omaEntry
	addBrowser := func(browserName, vendorPrefix string) {
		if len(r.AllowedWorkspaceDomains) > 0 {
			entries = append(entries,
				omaEntry{
					Browser:  browserName,
					OMAURI:   vendorPrefix + "/AllowedDomainsForApps",
					DataType: "string",
					Value:    fmt.Sprintf(`<enabled/><data id="AllowedDomainsForApps" value="%s"/>`, xmlEscape(strings.Join(r.AllowedWorkspaceDomains, ","))),
				},
				omaEntry{
					Browser:  browserName,
					OMAURI:   vendorPrefix + "/RestrictSigninToPattern",
					DataType: "string",
					Value:    fmt.Sprintf(`<enabled/><data id="RestrictSigninToPattern" value="%s"/>`, xmlEscape(r.RestrictSigninPattern)),
				},
			)
		}
		if r.ProxyPacURL != "" {
			entries = append(entries,
				omaEntry{
					Browser:  browserName,
					OMAURI:   vendorPrefix + "/ProxyMode",
					DataType: "string",
					Value:    `<enabled/><data id="ProxyMode" value="pac_script"/>`,
				},
				omaEntry{
					Browser:  browserName,
					OMAURI:   vendorPrefix + "/ProxyPacUrl",
					DataType: "string",
					Value:    fmt.Sprintf(`<enabled/><data id="ProxyPacUrl" value="%s"/>`, xmlEscape(r.ProxyPacURL)),
				},
			)
		}
		if r.BlockUnmanagedAntigravityWeb {
			entries = append(entries,
				omaEntry{
					Browser:  browserName,
					OMAURI:   vendorPrefix + "/BrowserGuestModeEnabled",
					DataType: "string",
					Value:    `<disabled/>`,
				},
				omaEntry{
					Browser:  browserName,
					OMAURI:   vendorPrefix + "/IncognitoModeAvailability",
					DataType: "string",
					Value:    `<enabled/><data id="IncognitoModeAvailability" value="1"/>`,
				},
			)
			if !r.CompanionActive {
				entries = append(entries, omaEntry{
					Browser:  browserName,
					OMAURI:   vendorPrefix + "/URLBlocklist",
					DataType: "string",
					Value:    `<enabled/><data id="URLBlocklistDesc" value="1&#xF000;antigravity.google"/>`,
				})
			}
		}
		if r.ExtensionID != "" {
			entries = append(entries, omaEntry{
				Browser:  browserName,
				OMAURI:   vendorPrefix + "/ExtensionInstallForcelist",
				DataType: "string",
				Value:    fmt.Sprintf(`<enabled/><data id="ExtensionInstallForcelistDesc" value="1&#xF000;%s"/>`, xmlEscape(r.ExtensionID+";"+r.ExtensionUpdateURL)),
			})
		}
		if extSettings := buildExtensionSettingsMap(r); len(extSettings) > 0 {
			raw, _ := json.Marshal(extSettings)
			entries = append(entries, omaEntry{
				Browser:  browserName,
				OMAURI:   vendorPrefix + "/ExtensionSettings",
				DataType: "string",
				Value:    fmt.Sprintf(`<enabled/><data id="ExtensionSettings" value="%s"/>`, xmlEscape(string(raw))),
			})
		}
	}
	if wantChrome {
		addBrowser("chrome", "./Device/Vendor/MSFT/Policy/Config/Chrome~Policy~googlechrome")
	}
	if wantEdge {
		addBrowser("edge", "./Device/Vendor/MSFT/Policy/Config/Edge~Policy~microsoft_edge")
	}
	payload := map[string]any{
		"schema":          "aiplex.intune.browser-oma-uri/v1",
		"access_point_id": req.AccessPointID,
		"admx_ingestion": map[string]string{
			"chrome": "./Device/Vendor/MSFT/Policy/ConfigOperations/ADMXInstall/Chrome/Policy/ChromeAdmx",
			"edge":   "./Device/Vendor/MSFT/Policy/ConfigOperations/ADMXInstall/Edge/Policy/EdgeAdmx",
		},
		"managed_storage": buildManagedExtensionStorage(req, r),
		"oma_uris":        entries,
	}
	return Artifact{
		Path:        fmt.Sprintf("mdm/intune-browser-oma-uri-%s.json", req.AccessPointID),
		Format:      "json",
		Description: "Microsoft Intune ADMX-backed OMA-URI browser policy descriptor for Chrome/Edge Enterprise (zero secrets).",
		Content:     mustJSON(payload),
	}
}

func buildAppleBrowserPayloads(req Request, wantChrome, wantEdge bool) string {
	if !wantChrome && !wantEdge {
		return ""
	}
	resolved, err := resolveRequestBrowserPolicy(req)
	if err != nil {
		return ""
	}
	var out strings.Builder
	renderDomainPayload := func(displayName, identSuffix, domain string, settings map[string]any) {
		if len(settings) == 0 {
			return
		}
		uuid := deterministicUUID(identSuffix + ":" + req.MDMTarget + ":" + req.AccessPointID)
		fmt.Fprintf(&out, `    <dict>
      <key>PayloadDisplayName</key>
      <string>%s (%s)</string>
      <key>PayloadIdentifier</key>
      <string>com.aiplex.managed.%s.%s</string>
      <key>PayloadType</key>
      <string>com.apple.ManagedClient.preferences</string>
      <key>PayloadUUID</key>
      <string>%s</string>
      <key>PayloadVersion</key>
      <integer>1</integer>
      <key>PayloadContent</key>
      <dict>
        <key>%s</key>
        <dict>
          <key>Forced</key>
          <array>
            <dict>
              <key>mcx_preference_settings</key>
%s
            </dict>
          </array>
        </dict>
      </dict>
    </dict>
`, xmlEscape(displayName), xmlEscape(req.AccessPointID), xmlEscape(identSuffix), xmlEscape(req.AccessPointID), uuid, xmlEscape(domain), plistDict(settings, 14))
	}

	baseDoc := buildBrowserPolicyJSON(req, resolved)
	// Strip Linux/Windows-only "3rdparty" and metadata keys from top-level macOS
	// com.google.Chrome / com.microsoft.Edge preference dict; macOS uses a
	// dedicated preference domain for extension managed storage.
	browserPrefs := make(map[string]any, len(baseDoc))
	for k, v := range baseDoc {
		if k == "3rdparty" || strings.HasPrefix(k, "_") {
			continue
		}
		browserPrefs[k] = v
	}
	extStorage := buildManagedExtensionStorage(req, resolved)

	if wantChrome {
		if len(browserPrefs) > 0 {
			renderDomainPayload("AIPlex Chrome Enterprise Policy", "chrome", "com.google.Chrome", browserPrefs)
		}
		if resolved.ExtensionID != "" {
			renderDomainPayload("AIPlex Chrome Extension Managed Storage", "chrome-ext", "com.google.Chrome.extensions."+resolved.ExtensionID, extStorage)
		}
	}
	if wantEdge {
		if len(browserPrefs) > 0 {
			renderDomainPayload("AIPlex Edge Enterprise Policy", "edge", "com.microsoft.Edge", browserPrefs)
		}
		if resolved.ExtensionID != "" {
			renderDomainPayload("AIPlex Edge Extension Managed Storage", "edge-ext", "com.microsoft.Edge.extensions."+resolved.ExtensionID, extStorage)
		}
	}
	return out.String()
}

func plistDict(m map[string]any, indent int) string {
	pad := strings.Repeat(" ", indent)
	var b strings.Builder
	fmt.Fprintf(&b, "%s<dict>\n", pad)
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(&b, "%s  <key>%s</key>\n", pad, xmlEscape(k))
		b.WriteString(plistValue(m[k], indent+2))
	}
	fmt.Fprintf(&b, "%s</dict>", pad)
	return b.String()
}

func plistValue(v any, indent int) string {
	pad := strings.Repeat(" ", indent)
	switch val := v.(type) {
	case string:
		return fmt.Sprintf("%s<string>%s</string>\n", pad, xmlEscape(val))
	case bool:
		if val {
			return fmt.Sprintf("%s<true/>\n", pad)
		}
		return fmt.Sprintf("%s<false/>\n", pad)
	case int:
		return fmt.Sprintf("%s<integer>%d</integer>\n", pad, val)
	case []string:
		var b strings.Builder
		fmt.Fprintf(&b, "%s<array>\n", pad)
		for _, item := range val {
			fmt.Fprintf(&b, "%s  <string>%s</string>\n", pad, xmlEscape(item))
		}
		fmt.Fprintf(&b, "%s</array>\n", pad)
		return b.String()
	case map[string]any:
		return plistDict(val, indent) + "\n"
	default:
		raw, _ := json.Marshal(val)
		return fmt.Sprintf("%s<string>%s</string>\n", pad, xmlEscape(string(raw)))
	}
}
