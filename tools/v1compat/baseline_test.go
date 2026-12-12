//go:build v1compat

package v1compat

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"testing"
)

// Pin the artifact independently of the checkout and the current generator.
// The SDK CI job checks out full history. A source archive can supply the
// exact same release file via AIPLEX_V1_BASELINE. Neither path fetches data.
const (
	release  = "8bda9049e5dbf530cbaa654378b303397f46d8fb" // AIPlex v0.9.0
	contract = "schemas/control-plane/openapi.json"
	digest   = "dcc7ae26f186bd29e5c0d366f2a7d7703afd10104bc824dfde76cd56dca8438a"
)

func TestReleasedControlPlane(t *testing.T) {
	var baseline []byte
	var err error
	if file, ok := os.LookupEnv("AIPLEX_V1_BASELINE"); ok {
		baseline, err = os.ReadFile(file)
	} else {
		cmd := exec.Command("git", "--no-lazy-fetch", "show", release+":"+contract)
		baseline, err = cmd.Output()
	}
	if err != nil {
		t.Fatalf("cannot read the release contract (%v). Use a full checkout or set AIPLEX_V1_BASELINE to a copy of git show %s:%s", err, release, contract)
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(baseline)); got != digest {
		t.Fatalf("unexpected v0.9.0 OpenAPI SHA-256 %s, expected %s", got, digest)
	}
	current, err := os.ReadFile("../../" + contract)
	if err != nil {
		t.Fatal(err)
	}
	before := document(t, baseline)
	t.Logf("v0.9.0 baseline covers %d paths and %d named schemas", len(obj(before["paths"])), len(schemas(before)))
	for _, problem := range incompatibilities(before, document(t, current)) {
		t.Errorf("%s. Preserve the v1 contract or publish a versioned replacement.", problem)
	}
}
