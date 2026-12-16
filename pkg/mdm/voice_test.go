package mdm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func hubTestFile(t *testing.T, path, content string) {
	t.Helper()
	if content == "" {
		return // missing settings are distinct from unreadable settings
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestHubVoiceSettings(t *testing.T) {
	const (
		on         = `{"gateway":{"enabled":true,"url":"https://gateway.example/ap/team"}}`
		off        = `{"gateway":{"enabled":false}}`
		switchOnly = `{"gateway":{"enabled":true}}`
		urlOnly    = `{"gateway":{"url":"https://gateway.example"}}`
		pin        = `{"authControls":{"licenseType":"enterprise"}}`
	)
	for _, tc := range []struct {
		name, admin, user    string
		env                  bool
		mode, source, native string
		pin                  bool
	}{
		{"absent", "", "", false, "unknown", "none", "unknown", false},
		{"unrelated", `{"models":{}}`, `{"other":true}`, false, "unknown", "none", "unknown", false},
		{"managed gateway", on, off, false, "gateway", "admin", "unsupported", false},
		{"managed off overrides shell and user", off, on, true, "gateway_disabled", "admin", "unknown", false},
		{"shell beats user", "", off, true, "gateway", "environment", "unsupported", false},
		{"shell only", "", "", true, "gateway", "environment", "unsupported", false},
		{"user only", "", on, false, "gateway", "user", "unsupported", false},
		{"user off", "", off, false, "gateway_disabled", "user", "unknown", false},
		{"admin enabled with inherited URL", switchOnly, urlOnly, false, "gateway", "admin", "unsupported", false},
		{"admin enabled with shell URL", switchOnly, off, true, "gateway", "admin", "unsupported", false},
		{"admin URL with inherited switch", urlOnly, switchOnly, false, "gateway", "user", "unsupported", false},
		{"missing endpoint", switchOnly, "", false, "unknown", "admin", "unknown", false},
		{"no switch", "", urlOnly, false, "unknown", "user", "unknown", false},
		{"admin only enterprise pin", pin, "", false, "enterprise_pinned", "admin", "unknown", true},
		{"user cannot pin", "", pin, false, "unknown", "none", "unknown", false},
		{"enterprise pin with shell gateway", pin, "", true, "gateway", "environment", "unsupported", true},
		{"incomplete pin", `{"authControls":{"gcpProjectId":"my-team","licenseType":"enterprise"}}`, "", false, "unknown", "admin", "unknown", false},
		{"paygo", `{"authControls":{"licenseType":"paygo"}}`, "", false, "unknown", "none", "unknown", false},
		{"duplicate field", `{"gateway":{"enabled":true,"enabled":false}}`, on, true, "unknown", "admin", "unknown", false},
		{"case collision", `{"Gateway":{},"gateway":{"enabled":true}}`, on, true, "unknown", "admin", "unknown", false},
		{"case variant", `{"gateway":{"Enabled":true}}`, "", true, "unknown", "admin", "unknown", false},
		{"null switch", `{"gateway":{"enabled":null}}`, on, true, "unknown", "admin", "unknown", false},
		{"wrong type", "", `{"gateway":{"enabled":"true"}}`, false, "unknown", "user", "unknown", false},
		{"trailing JSON", on + "{}", "", true, "unknown", "admin", "unknown", false},
		{"nonobject settings", "null", on, true, "unknown", "admin", "unknown", false},
		{"invalid URL", `{"gateway":{"enabled":true,"url":"http://remote.example"}}`, on, false, "unknown", "admin", "unknown", false},
		{"oversized settings", strings.Repeat(" ", maxHubSettings) + on, "", true, "unknown", "admin", "unknown", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			admin, user := filepath.Join(dir, "admin.json"), filepath.Join(dir, "user.json")
			hubTestFile(t, admin, tc.admin)
			hubTestFile(t, user, tc.user)
			got := inspectHubVoice(admin, user, tc.env)
			if got.Mode != tc.mode || got.Source != tc.source || got.NativeVoice != tc.native || got.EnterprisePinned != tc.pin || got.Next == "" {
				t.Fatalf("unexpected voice report: %+v", got)
			}
		})
	}
}

func TestHubVoiceRedaction(t *testing.T) {
	dir := t.TempDir()
	admin := filepath.Join(dir, "private-admin.json")
	user := filepath.Join(dir, "private-user.json")
	check := func(r HubVoiceReport) {
		t.Helper()
		out, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(out), "private") || strings.Contains(string(out), dir) {
			t.Fatal("report leaked settings or a file path")
		}
	}
	hubTestFile(t, admin, `{"authControls":{"licenseType":"enterprise","gcpProjectId":"private-project","gcpLocation":"global"},"gateway":{"url":"https://private.example/ap/private","apiKey":"private-key","enabled":true}}`)
	hubTestFile(t, user, `{"gateway":{"headers":{"X-Secret":"private-credential"}}}`)
	got := inspectHubVoice(admin, user, false)
	if !got.EnterprisePinned || got.NativeVoice != "unsupported" {
		t.Fatalf("gateway and license evidence were conflated")
	}
	check(got)
	hubTestFile(t, admin, `{"gateway":{"enabled":true,"url":"https://private:private@invalid.example"}}`)
	check(inspectHubVoice(admin, user, true))
	hubTestFile(t, admin, `{"private-token":`)
	check(inspectHubVoice(admin, user, true))
	for _, r := range []HubVoiceReport{inspectHubVoice(dir, user, true), inspectHubVoice(filepath.Join(dir, "missing"), dir, false)} {
		if r.Mode != "unknown" || r.NativeVoice != "unknown" {
			t.Fatal("unreadable settings should be inconclusive")
		}
		check(r)
	}
}
