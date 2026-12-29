//go:build e2e

package e2e

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestChartEgressRequestRenders renders the chart and turns the ConfigMap's
// request into an Envoy bootstrap, as the init container does. It needs helm
// and PyYAML (tools/render-chart.sh) and is skipped without them. The default
// values are checked against the renderer in tests/helm_egress_test.go.
func TestChartEgressRequestRenders(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm is not installed")
	}
	if exec.Command("python3", "-c", "import yaml").Run() != nil {
		t.Skip("python3 with PyYAML is not installed")
	}
	cmd := exec.Command("bash", filepath.Join(repoDir, "tools", "render-chart.sh"),
		"--set", "hydra.enabled=false", "--set", "kratos.enabled=false")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("render chart: %v\n%s", err, stderr.String())
	}
	var request string
	dec := yaml.NewDecoder(bytes.NewReader(out))
	for {
		var doc struct {
			Kind     string `yaml:"kind"`
			Metadata struct {
				Name string `yaml:"name"`
			} `yaml:"metadata"`
			Data map[string]string `yaml:"data"`
		}
		if err := dec.Decode(&doc); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatal(err)
		}
		if doc.Kind == "ConfigMap" && doc.Metadata.Name == "aiplex-egress" {
			request = doc.Data["request.json"]
		}
	}
	if request == "" {
		t.Fatal("the default chart renders no aiplex-egress ConfigMap")
	}
	path := filepath.Join(t.TempDir(), "request.json")
	if err := os.WriteFile(path, []byte(request), 0o600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "envoy.yaml")
	render := exec.Command("go", "run", "./cmd/aiplex-egress-extproc", "render-envoy", "--request", path, "--out", dst)
	render.Dir = repoDir
	if msg, err := render.CombinedOutput(); err != nil {
		t.Fatalf("render-envoy refused the chart's request: %v\n%s", err, msg)
	}
	bootstrap, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"aiplex_egress_ext_proc", "deny_unknown_egress", "x-aiplex-caller-token"} {
		if !strings.Contains(string(bootstrap), want) {
			t.Errorf("bootstrap lacks %q", want)
		}
	}
}
