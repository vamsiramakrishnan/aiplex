package envoylite

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestEnvoyImageIsPinnedEverywhere keeps every Envoy image reference in the
// workflows and guides equal to EnvoyImage, and EnvoyImage itself an exact
// release pinned by digest.
func TestEnvoyImageIsPinnedEverywhere(t *testing.T) {
	if !regexp.MustCompile(`^envoyproxy/envoy:v\d+\.\d+\.\d+@sha256:[0-9a-f]{64}$`).MatchString(EnvoyImage) {
		t.Fatalf("EnvoyImage %q must be an exact release tag pinned by digest", EnvoyImage)
	}
	for _, mode := range []Request{{Mode: ModeDockerSidecar}, {Mode: ModeDockerSidecar, EgressProxy: &EgressProxy{ExtProcUpstream: "http://127.0.0.1:9090"}}} {
		bundle, err := Render(mode)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(bundle.Artifacts[1].Content, "image: "+EnvoyImage+"\n") {
			t.Fatalf("Compose does not run EnvoyImage:\n%s", bundle.Artifacts[1].Content)
		}
	}
	root := filepath.Join("..", "..")
	var files []string
	for _, pattern := range []string{".github/workflows/*.yml", "docs/*.md", "docs-site/docs/*/*.md"} {
		matches, err := filepath.Glob(filepath.Join(root, pattern))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, matches...)
	}
	ref := regexp.MustCompile(`envoyproxy/envoy:[A-Za-z0-9._@:-]+`)
	found := 0
	for _, file := range files {
		// The dated audit records the state it found; it is not a pin.
		if strings.Contains(filepath.Base(file), "quality-audit-") {
			continue
		}
		// docs-site/docs/library is generated from docs/ at build time and
		// ignored by git; a stale local build must not fail the test.
		if filepath.Base(filepath.Dir(file)) == "library" {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range ref.FindAllString(string(data), -1) {
			found++
			if m != EnvoyImage {
				t.Errorf("%s references %s, want %s", file, m, EnvoyImage)
			}
		}
	}
	if found == 0 {
		t.Fatal("no workflow pins the Envoy image; the Docker-backed tests would not run in CI")
	}
}
