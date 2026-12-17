//go:build e2e

package envoylite

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestEnvoyValidatesEveryVariant runs `envoy --mode validate` from the pinned
// image on every generated bootstrap variant. It is enabled by setting
// AIPLEX_TEST_ENVOY_IMAGE to a locally pulled image (CI uses EnvoyImage) and
// fails, rather than skips, when Docker or the image is unavailable. Envoy
// deprecation warnings fail the test too: a deprecated field is removed in a
// later release, so it is a configuration error waiting to happen.
func TestEnvoyValidatesEveryVariant(t *testing.T) {
	image := os.Getenv("AIPLEX_TEST_ENVOY_IMAGE")
	if image == "" {
		t.Skip("set AIPLEX_TEST_ENVOY_IMAGE to a locally pulled Envoy image to validate every generated variant with the Envoy binary")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Fatalf("AIPLEX_TEST_ENVOY_IMAGE was set but Docker is unavailable: %v", err)
	}
	mtlsDir := writeTestMTLSFiles(t)
	for _, v := range configVariants() {
		t.Run(v.name, func(t *testing.T) {
			bundle, err := Render(v.req)
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			file := filepath.Join(dir, "envoy.yaml")
			if err := os.WriteFile(file, []byte(bundle.Artifacts[0].Content), 0o644); err != nil {
				t.Fatal(err)
			}
			args := []string{"run", "--rm", "--network", "none", "--pull", "never",
				"--mount", "type=bind,source=" + file + ",target=/etc/envoy/envoy.yaml,readonly"}
			if v.req.EgressProxy != nil && v.req.EgressProxy.DownstreamMTLS {
				args = append(args, "--mount", "type=bind,source="+mtlsDir+",target=/etc/envoy/mtls,readonly")
			}
			args = append(args, image, "--mode", "validate", "-c", "/etc/envoy/envoy.yaml", "--log-level", "warning")
			output, err := dockerCommand(60*time.Second, args...)
			if err != nil {
				t.Fatalf("Envoy rejected the generated bootstrap: %v\n%s\n%s", err, output, bundle.Artifacts[0].Content)
			}
			if lower := strings.ToLower(string(output)); strings.Contains(lower, "deprecated") {
				t.Fatalf("Envoy reported a deprecated field or value:\n%s", output)
			}
		})
	}
}

// writeTestMTLSFiles creates a throwaway self-signed certificate that stands
// in for the operator-mounted listener certificate and client CA.
func writeTestMTLSFiles(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "envoylite-validate"},
		NotBefore:             time.Unix(0, 0),
		NotAfter:              time.Unix(0, 0).Add(100 * 365 * 24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:              []string{"envoylite-validate"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	files := map[string][]byte{
		"tls.crt": certPEM,
		"ca.crt":  certPEM,
		"tls.key": pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}),
	}
	for name, data := range files {
		// Envoy runs as a non-root user in the image; the key must be readable.
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}
