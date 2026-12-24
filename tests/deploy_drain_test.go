package tests

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/vamsiramakrishnan/aiplex/internal/apiserver"
)

func TestDeploymentManifestsConfigureDrainGracePeriodAndPreStop(t *testing.T) {
	t.Parallel()

	// 1. Helm values: terminationGracePeriodSeconds > drainTimeout + preStopSeconds
	// for the chart's defaults and for the overlay layered on them, with the time
	// the process may still need after the drain.
	const after = int(apiserver.ShutdownTime / time.Second)
	var values struct {
		API struct {
			DrainTimeout                  string `yaml:"drainTimeout"`
			PreStopSeconds                int    `yaml:"preStopSeconds"`
			TerminationGracePeriodSeconds int    `yaml:"terminationGracePeriodSeconds"`
		} `yaml:"api"`
	}
	for _, file := range []string{"values.yaml", "values-ha.yaml"} {
		raw, err := os.ReadFile(filepath.Join("..", "deploy", "helm", "aiplex", file))
		if err != nil {
			t.Fatal(err)
		}
		if err := yaml.Unmarshal(raw, &values); err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		drain, err := time.ParseDuration(values.API.DrainTimeout)
		if err != nil || drain <= 0 {
			t.Fatalf("%s: invalid api.drainTimeout %q: %v", file, values.API.DrainTimeout, err)
		}
		if values.API.PreStopSeconds <= 0 {
			t.Fatalf("%s: api.preStopSeconds must be > 0, got %d", file, values.API.PreStopSeconds)
		}
		if need := int(drain/time.Second) + values.API.PreStopSeconds + after; values.API.TerminationGracePeriodSeconds < need {
			t.Fatalf("%s: terminationGracePeriodSeconds is %d; drainTimeout, preStopSeconds and the %d seconds after the drain need %d",
				file, values.API.TerminationGracePeriodSeconds, after, need)
		}
	}

	// 2. The chart's templates wire terminationGracePeriodSeconds, AIPLEX_DRAIN_TIMEOUT, and preStop.
	var tmplText string
	for _, name := range []string{"api.yaml", "_api-env.tpl", "_helpers.tpl"} {
		raw, err := os.ReadFile(filepath.Join("..", "deploy", "helm", "aiplex", "templates", name))
		if err != nil {
			t.Fatal(err)
		}
		tmplText += string(raw)
	}
	for _, want := range []string{
		"terminationGracePeriodSeconds:",
		".Values.api.terminationGracePeriodSeconds",
		"AIPLEX_DRAIN_TIMEOUT",
		".Values.api.drainTimeout",
		"lifecycle:",
		"preStop:",
		".Values.api.preStopSeconds",
	} {
		if !strings.Contains(tmplText, want) {
			t.Errorf("the chart's API templates miss %q", want)
		}
	}

	// 3. Raw Kubernetes manifest deploy/k8s/aiplex-api.yaml Deployment spec.
	k8sRaw, err := os.ReadFile(filepath.Join("..", "deploy", "k8s", "aiplex-api.yaml"))
	if err != nil {
		t.Fatalf("read deploy/k8s/aiplex-api.yaml: %v", err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(k8sRaw))
	foundDeployment := false
	for {
		var doc struct {
			Kind string `yaml:"kind"`
			Spec struct {
				Template struct {
					Spec struct {
						TerminationGracePeriodSeconds int `yaml:"terminationGracePeriodSeconds"`
						Containers                    []struct {
							Name string `yaml:"name"`
							Env  []struct {
								Name  string `yaml:"name"`
								Value string `yaml:"value"`
							} `yaml:"env"`
							Lifecycle *struct {
								PreStop *struct {
									Sleep *struct {
										Seconds int `yaml:"seconds"`
									} `yaml:"sleep"`
									Exec *struct {
										Command []string `yaml:"command"`
									} `yaml:"exec"`
								} `yaml:"preStop"`
							} `yaml:"lifecycle"`
						} `yaml:"containers"`
					} `yaml:"spec"`
				} `yaml:"template"`
			} `yaml:"spec"`
		}
		err := dec.Decode(&doc)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("parse deploy/k8s/aiplex-api.yaml: %v", err)
		}
		if doc.Kind != "Deployment" {
			continue
		}
		foundDeployment = true
		podSpec := doc.Spec.Template.Spec
		if len(podSpec.Containers) == 0 {
			t.Fatal("Deployment in deploy/k8s/aiplex-api.yaml has no containers")
		}
		c := podSpec.Containers[0]
		var drainVal string
		for _, e := range c.Env {
			if e.Name == "AIPLEX_DRAIN_TIMEOUT" {
				drainVal = e.Value
			}
		}
		k8sDrain, err := time.ParseDuration(drainVal)
		if err != nil || k8sDrain <= 0 {
			t.Fatalf("k8s Deployment AIPLEX_DRAIN_TIMEOUT invalid or missing: %q (%v)", drainVal, err)
		}
		if c.Lifecycle == nil || c.Lifecycle.PreStop == nil || (c.Lifecycle.PreStop.Sleep == nil && c.Lifecycle.PreStop.Exec == nil) {
			t.Fatal("k8s Deployment missing lifecycle.preStop hook")
		}
		preStopSec := 0
		if c.Lifecycle.PreStop.Sleep != nil {
			preStopSec = c.Lifecycle.PreStop.Sleep.Seconds
		}
		if preStopSec <= 0 {
			t.Fatalf("k8s Deployment preStop sleep seconds must be > 0, got %d", preStopSec)
		}
		if need := int(k8sDrain/time.Second) + preStopSec + after; podSpec.TerminationGracePeriodSeconds < need {
			t.Fatalf("k8s Deployment terminationGracePeriodSeconds is %d; the drain, the pause before it and the %d seconds after it need %d",
				podSpec.TerminationGracePeriodSeconds, after, need)
		}
	}
	if !foundDeployment {
		t.Fatal("no Deployment found in deploy/k8s/aiplex-api.yaml")
	}
}
