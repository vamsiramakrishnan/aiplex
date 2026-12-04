package mdm

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestTransitionCarriesApprovedBaselineThroughEachMDM(t *testing.T) {
	for _, tc := range []struct{ target, os string }{{TargetJamf, OSMacOS}, {TargetKandji, OSMacOS}, {TargetFleet, OSLinux}, {TargetIntune, OSWindows}} {
		t.Run(tc.target, func(t *testing.T) {
			req := Request{OS: tc.os, MDMTarget: tc.target, Clients: []string{ClientClaudeCode}, AccessPointID: "corp", BaseURL: "https://old.example.com"}
			first, err := Render(req)
			if err != nil {
				t.Fatal(err)
			}
			old, err := DecodeEnrollment(strings.NewReader(findArtifact(t, first, "enrollment.json").Content))
			if err != nil {
				t.Fatal(err)
			}
			req.PreviousEnrollment = &old
			req.BaseURL = "https://new.example.com"
			req.Clients = []string{ClientGeminiCLI}
			next, err := Render(req)
			if err != nil {
				t.Fatal(err)
			}
			payload := findArtifact(t, next, "transition.json").Content
			desired, baseline, err := DecodeDevicePayload(strings.NewReader(payload))
			if err != nil || baseline == nil {
				t.Fatalf("missing baseline: %v", err)
			}
			if mustJSON(old) != mustJSON(baseline) || mustJSON(desired) != findArtifact(t, next, "enrollment.json").Content {
				t.Fatal("envelope does not contain both approved profiles")
			}
			switch tc.target {
			case TargetIntune:
				encoded := base64.StdEncoding.EncodeToString([]byte(payload))
				for _, action := range []string{"detect", "remediate"} {
					if !strings.Contains(findArtifact(t, next, "mdm/intune-"+action+"-corp.ps1").Content, encoded) {
						t.Fatalf("missing transition in Intune %s", action)
					}
				}
			case TargetFleet:
				policy := findArtifact(t, next, "mdm/fleet-policy-corp-linux.yaml").Content
				if !strings.Contains(policy, "NOT EXISTS (SELECT 1 FROM file WHERE path = '"+systemPath(tc.os, ClientClaudeCode)+"')") {
					t.Fatal("drift query ignores a retired file")
				}
			default:
				if runtime.GOOS == "windows" {
					return
				}
				dir := t.TempDir()
				fake := "#!/bin/sh\n[ \"$#\" -eq 4 ] && [ \"$1 $2 $3 $4\" = 'mdm apply --bundle -' ] || exit 99\ncat\n"
				if err := os.WriteFile(filepath.Join(dir, "aiplex"), []byte(fake), 0755); err != nil {
					t.Fatal(err)
				}
				script := findArtifact(t, next, "mdm/deploy-corp-macos.sh").Content
				// Device-management agents may supply mount point, machine and user arguments.
				start := strings.Index(script, "exec \"$cli\" mdm apply")
				if start < 0 || !strings.Contains(script, "cli=/opt/aiplex/bin/aiplex") {
					t.Fatal("missing protected management executable")
				}
				// Substitute the preinstalled binary after its OS-specific ownership checks.
				script = "cli=\"$TEST_MDM_CLI\"\n" + script[start:]
				run := exec.Command("sh", "-s", "--", "/", "Laptop", "Developer")
				run.Stdin = strings.NewReader(script)
				run.Env = append(os.Environ(), "TEST_MDM_CLI="+filepath.Join(dir, "aiplex"))
				stdout, err := run.Output()
				if err != nil || !bytes.Equal(stdout, []byte(payload)) {
					t.Fatalf("installer changed the transition or command arguments: %v", err)
				}
			}
		})
	}
}

func TestTransitionRejectsMixedOSAndMalformedInput(t *testing.T) {
	enroll := func(osName string) json.RawMessage {
		return json.RawMessage(mustJSON(Enrollment{Version: "v1", OS: osName, Files: []ManagedFile{{Path: systemPath(osName, "aiplex"), Content: "example"}}}))
	}
	for _, raw := range []string{
		mustJSON(transition{"transition-v1", enroll(OSLinux), enroll(OSMacOS)}),
		mustJSON(transition{"transition-v1", enroll(OSLinux), nil}),
		string(enroll(OSLinux)) + "{}",
	} {
		if _, _, err := DecodeDevicePayload(strings.NewReader(raw)); err == nil {
			t.Fatal("accepted invalid transition")
		}
	}
}
