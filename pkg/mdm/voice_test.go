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

func TestHubEnterpriseEnrollment(t *testing.T) {
	for _, system := range []string{OSMacOS, OSLinux, OSWindows} {
		for _, location := range []string{"global", "us", "eu"} {
			spec, err := HubEnterpriseEnrollment(system, "example-project", location)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(spec)
			if err != nil {
				t.Fatal(err)
			}
			got, err := DecodeEnrollment(strings.NewReader(string(raw)))
			if err != nil || got.OS != system || len(got.Files) != 1 || got.Files[0].Path != systemPath(system, ClientAntigravity) {
				t.Fatalf("invalid %s policy %s: %v", system, raw, err)
			}
			dir := t.TempDir()
			path := filepath.Join(dir, "admin_settings.json")
			hubTestFile(t, path, got.Files[0].Content)
			user := filepath.Join(dir, "config.json")
			r := inspectHubVoice(path, user, false)
			if !r.EnterprisePinned || r.Mode != "enterprise_pinned" || r.NativeVoice != "unknown" {
				t.Fatalf("policy must not claim native capability: %+v", r)
			}
			if r := inspectHubVoice(path, user, true); r.NativeVoice != "unsupported" || r.Mode != "gateway" {
				t.Fatalf("a project pin must not hide gateway routing: %+v", r)
			}
		}
	}
	for _, input := range [][3]string{
		{"ios", "example-project", "us"}, {OSLinux, "", "us"}, {OSLinux, "example-project", ""},
		{OSLinux, "example-project", "us-central1"}, {OSLinux, "wrong-id-", "eu"},
		{OSLinux, "example/project", "eu"}, {OSLinux, "12345678", "global"},
	} {
		if e, err := HubEnterpriseEnrollment(input[0], input[1], input[2]); err == nil || len(e.Files) > 0 {
			t.Fatalf("rendered incomplete business policy for %q", input)
		}
	}
	// A first enrollment cannot overwrite the organization's existing gateway.
	root := t.TempDir()
	business, err := HubEnterpriseEnrollment(OSLinux, "example-project", "us")
	if err != nil {
		t.Fatal(err)
	}
	existing := Enrollment{Version: "v1", OS: OSLinux, Files: []ManagedFile{
		{Path: business.Files[0].Path, Content: `{"gateway":{"enabled":true,"url":"https://ai.example.com"}}`},
	}}
	if _, err := reconcile(t.Context(), existing, nil, true, OSLinux, root); err != nil {
		t.Fatal(err)
	}
	if plan, err := reconcile(t.Context(), business, nil, true, OSLinux, root); err != nil || !plan.Has("conflict") {
		t.Fatalf("must refuse policy replacement: %+v %v", plan, err)
	}
	if plan, err := reconcile(t.Context(), existing, nil, false, OSLinux, root); err != nil || !plan.Has("current") {
		t.Fatalf("gateway changed: %+v %v", plan, err)
	}
}
