package tests

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout/extproc"
	"github.com/vamsiramakrishnan/aiplex/pkg/envoylite"
	"gopkg.in/yaml.v3"
)

type chartEgress struct {
	Enabled         bool     `yaml:"enabled"`
	IdentityHeader  string   `yaml:"identityHeader"`
	GovernedHosts   []string `yaml:"governedHosts"`
	ExemptAuthHosts []string `yaml:"exemptAuthHosts"`
	TimeoutMs       int      `yaml:"timeoutMs"`
	MaxBody         int      `yaml:"maxRequestBodyBytes"`
	StreamIdle      int      `yaml:"streamIdleTimeoutSeconds"`
	Envoy           struct {
		Image struct {
			Repository string `yaml:"repository"`
			Tag        string `yaml:"tag"`
			Digest     string `yaml:"digest"`
		} `yaml:"image"`
	} `yaml:"envoy"`
}

// TestChartEgressBridgeMatchesRenderer keeps the chart's egress defaults on the
// renderer's: the same hosts, limits and Envoy release that pkg/envoylite is
// validated against, and the same exempt hosts on both sides of ext_proc.
func TestChartEgressBridgeMatchesRenderer(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "deploy", "helm", "aiplex", "values.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var values struct {
		Egress chartEgress `yaml:"egress"`
	}
	if err := yaml.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	e := values.Egress
	if !e.Enabled {
		t.Error("egress.enabled must default to true")
	}
	if e.IdentityHeader == "" {
		t.Error("egress.identityHeader is empty: the bridge would refuse every caller")
	}
	if !slices.Equal(e.GovernedHosts, envoylite.DefaultGovernedEgressHosts()) {
		t.Errorf("egress.governedHosts = %v, envoylite defaults %v", e.GovernedHosts, envoylite.DefaultGovernedEgressHosts())
	}
	if !slices.Equal(e.ExemptAuthHosts, envoylite.DefaultExemptAuthHosts()) || !slices.Equal(e.ExemptAuthHosts, extproc.DefaultExemptAuthHosts()) {
		t.Errorf("egress.exemptAuthHosts = %v, envoylite %v, bridge %v", e.ExemptAuthHosts, envoylite.DefaultExemptAuthHosts(), extproc.DefaultExemptAuthHosts())
	}
	if e.TimeoutMs != 5000 || e.MaxBody != 8<<20 || e.StreamIdle != 1800 {
		t.Errorf("egress limits %d/%d/%d differ from the envoylite defaults 5000/%d/1800", e.TimeoutMs, e.MaxBody, e.StreamIdle, 8<<20)
	}
	img := e.Envoy.Image
	if want := img.Repository + ":" + img.Tag + "@" + img.Digest; want != envoylite.EnvoyImage {
		t.Errorf("egress.envoy.image is %s; envoylite renders for %s", want, envoylite.EnvoyImage)
	}
}
