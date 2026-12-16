package mdm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/vamsiramakrishnan/aiplex/pkg/harnessfragment"
)

// HubVoiceReport describes configuration intent. It cannot establish what a
// running desktop process inherited, the signed-in account, or a voice route.
type HubVoiceReport struct {
	Mode             string `json:"mode"`
	Source           string `json:"source"`
	NativeVoice      string `json:"native_voice"`
	EnterprisePinned bool   `json:"enterprise_pinned"`
	Next             string `json:"next"`
}

// InspectHubVoice checks the Antigravity desktop configuration locally. Only
// the presence of a gateway URL in this process is observed. A desktop launch
// from the Dock or Start menu can have a different environment.
func InspectHubVoice() HubVoiceReport {
	var user string
	if home, err := os.UserHomeDir(); err == nil && filepath.IsAbs(home) {
		user = filepath.Join(home, filepath.FromSlash(harnessfragment.AntigravityUserConfig))
	}
	return inspectHubVoice(systemPath(nativeOS(), ClientAntigravity), user,
		strings.TrimSpace(os.Getenv("AGY_LLM_GATEWAY_URL")) != "")
}

type hubSettings struct {
	enabled *bool
	urlSet  bool
	pinned  bool
}

// Google documents per-field precedence for the App. The environment URL
// itself opts in when the administrator hasn't pinned that field or switch.
// https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools/connect-enterprise-gateway
func inspectHubVoice(adminPath, userPath string, envURL bool) HubVoiceReport {
	r := HubVoiceReport{Mode: "unknown", Source: "admin", NativeVoice: "unknown",
		Next: "Check the managed Hub settings for unreadable, ambiguous or incomplete configuration."}
	admin, ok := readHubSettings(adminPath, true)
	if !ok {
		return r
	}
	r.EnterprisePinned = admin.pinned
	enabled, urlSet := admin.enabled, admin.urlSet
	if !urlSet && envURL {
		urlSet = true
		if enabled == nil {
			r.Source = "environment"
			enabled = &envURL
		}
	}
	if enabled == nil || (*enabled && !urlSet) {
		user, ok := readHubSettings(userPath, false)
		if !ok {
			r.Source = "user"
			r.Next = "Check the Hub user configuration for unreadable or ambiguous settings."
			return r
		}
		if enabled == nil && user.enabled != nil {
			r.Source, enabled = "user", user.enabled
		}
		if !urlSet && user.urlSet {
			urlSet = true
			if enabled == nil {
				r.Source = "user"
			}
		}
	}
	switch {
	case enabled != nil && *enabled && urlSet:
		r.Mode, r.NativeVoice = "gateway", "unsupported"
		r.Next = "Enterprise Gateway disables native voice and dictation. Keep the approved route and ask your administrator about a separate voice access point."
		if r.Source == "environment" {
			r.Next = "This shell selects Enterprise Gateway, which disables native voice. Confirm how the Hub was launched."
		}
	case (enabled == nil && urlSet) || (enabled != nil && *enabled):
		r.Next = "The gateway switch and URL are incomplete. Confirm the approved Hub configuration with your administrator."
	default:
		switch {
		case enabled != nil:
			r.Mode = "gateway_disabled"
		case r.EnterprisePinned:
			r.Mode = "enterprise_pinned"
		default:
			r.Source = "none"
		}
		r.Next = "Confirm the business account in Hub. Verify text, dictation and two-way voice separately in a local conversation."
	}
	return r
}

const maxHubSettings = 1 << 20

func readHubSettings(path string, admin bool) (hubSettings, bool) {
	var s hubSettings
	if path == "" {
		return s, false
	}
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return s, true
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxHubSettings {
		return s, false
	}
	file, err := os.Open(path)
	if err != nil {
		return s, false
	}
	defer func() { _ = file.Close() }()
	if opened, err := file.Stat(); err != nil || !os.SameFile(info, opened) {
		return s, false
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxHubSettings+1))
	if err != nil || len(raw) > maxHubSettings || !utf8.Valid(raw) || !json.Valid(raw) {
		return s, false
	}
	var gateway, controls json.RawMessage
	if !hubFields(raw, map[string]any{"gateway": &gateway, "authControls": &controls}) {
		return s, false
	}
	var endpoint *string
	if gateway != nil && !hubFields(gateway, map[string]any{"enabled": &s.enabled, "url": &endpoint}) {
		return s, false
	}
	if endpoint != nil {
		if validateBaseURL(*endpoint) != nil {
			return s, false
		}
		s.urlSet = true
	}
	if admin && controls != nil {
		var ok bool
		s.pinned, ok = hubEnterprisePin(controls)
		return s, ok
	}
	return s, true
}

// A license type can stand alone. Project and location must be pinned together
// with the license type, and only administrator settings can impose a pin.
func hubEnterprisePin(controls json.RawMessage) (pinned, valid bool) {
	var license, project, location *string
	if !hubFields(controls, map[string]any{"licenseType": &license, "gcpProjectId": &project, "gcpLocation": &location}) {
		return false, false
	}
	if license != nil && *license != "enterprise" && *license != "paygo" {
		return false, false
	}
	if project != nil || location != nil {
		if license == nil || project == nil || strings.TrimSpace(*project) == "" || location == nil ||
			!validHubLocation(*location) {
			return false, false
		}
	}
	return license != nil && *license == "enterprise", true
}

// Decode just the fields relevant to the decision. encoding/json by itself
// accepts duplicate keys, case variants and nulls. Never emit parse errors
// or carry the settings (which can include API keys) into the report.
func hubFields(raw []byte, fields map[string]any) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		if err != nil || !ok || seen[strings.ToLower(name)] {
			return false
		}
		seen[strings.ToLower(name)] = true
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return false
		}
		for field, target := range fields {
			if strings.EqualFold(name, field) && (name != field || bytes.Equal(value, []byte("null")) || json.Unmarshal(value, target) != nil) {
				return false
			}
		}
	}
	return true
}

var hubProjectID = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)

func validHubLocation(location string) bool {
	return location == "global" || location == "us" || location == "eu"
}

// HubEnterpriseEnrollment renders only the administrator's business sign-in
// controls. Never change a gateway switch, select an egress route or grant a
// licence. Existing system policy requires review by its owner before rollout.
// https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools/restrict-account-and-project-access
func HubEnterpriseEnrollment(osName, project, location string) (Enrollment, error) {
	switch {
	case !validOS[osName]:
		return Enrollment{}, fmt.Errorf("choose --os macos, windows or linux")
	case !hubProjectID.MatchString(project):
		return Enrollment{}, fmt.Errorf("give --project a Google Cloud project ID (6–30 lowercase letters, digits or hyphens, starting with a letter and ending with a letter or digit)")
	case !validHubLocation(location):
		return Enrollment{}, fmt.Errorf("set --location to the licence location (global, us or eu)")
	}
	policy := mustJSON(map[string]any{"authControls": map[string]any{
		"disableConsumerLogin": true, "licenseType": "enterprise",
		"gcpProjectId": project, "gcpLocation": location,
	}})
	return Enrollment{Version: "v1", OS: osName, Files: []ManagedFile{
		{Path: systemPath(osName, ClientAntigravity), Content: policy},
	}}, nil
}
