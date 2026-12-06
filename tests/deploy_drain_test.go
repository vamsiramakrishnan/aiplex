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
)

func TestDeploymentManifestsConfigureDrainGracePeriodAndPreStop(t *testing.T) {
	t.Parallel()

	// 1. Helm values.yaml defaults: terminationGracePeriodSeconds > drainTimeout + preStopSeconds.
	valuesRaw, err := os.ReadFile(filepath.Join("..", "deploy", "helm", "aiplex", "values.yaml"))
	if err != nil {
		t.Fatalf("read Helm values.yaml: %v", err)
	}
	var values struct {
		API struct {
			DrainTimeout                  string `yaml:"drainTimeout"`
			PreStopSeconds                int    `yaml:"preStopSeconds"`
			TerminationGracePeriodSeconds int    `yaml:"terminationGracePeriodSeconds"`
		} `yaml:"api"`
	}
	if err := yaml.Unmarshal(valuesRaw, &values); err != nil {
		t.Fatalf("parse Helm values.yaml: %v", err)
	}
	helmDrain, err := time.ParseDuration(values.API.DrainTimeout)
	if err != nil || helmDrain <= 0 {
		t.Fatalf("invalid Helm api.drainTimeout %q: %v", values.API.DrainTimeout, err)
	}
	if values.API.PreStopSeconds <= 0 {
		t.Fatalf("Helm api.preStopSeconds must be > 0, got %d", values.API.PreStopSeconds)
	}
	minHelmGrace := int(helmDrain/time.Second) + values.API.PreStopSeconds
	if values.API.TerminationGracePeriodSeconds <= minHelmGrace {
		t.Fatalf("Helm terminationGracePeriodSeconds (%d) must exceed drainTimeout+preStop (%d)",
			values.API.TerminationGracePeriodSeconds, minHelmGrace)
	}

	// 2. Helm api.yaml template wires terminationGracePeriodSeconds, AIPLEX_DRAIN_TIMEOUT, and preStop.
	tmplRaw, err := os.ReadFile(filepath.Join("..", "deploy", "helm", "aiplex", "templates", "api.yaml"))
	if err != nil {
		t.Fatalf("read Helm templates/api.yaml: %v", err)
	}
	tmplText := string(tmplRaw)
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
			t.Errorf("Helm templates/api.yaml missing %q", want)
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
		minGrace := int(k8sDrain/time.Second) + preStopSec
		if podSpec.TerminationGracePeriodSeconds <= minGrace {
			t.Fatalf("k8s Deployment terminationGracePeriodSeconds (%d) must exceed drain+preStop (%d)",
				podSpec.TerminationGracePeriodSeconds, minGrace)
		}
	}
	if !foundDeployment {
		t.Fatal("no Deployment found in deploy/k8s/aiplex-api.yaml")
	}
}
