package tests

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestOPAPolicyManifestsInSyncWithPoliciesDir(t *testing.T) {
	t.Parallel()

	repoRoot := filepath.Join("..")
	canonicalPath := filepath.Join(repoRoot, "policies", "aiplex_authz.rego")
	canonicalBytes, err := os.ReadFile(canonicalPath)
	if err != nil {
		t.Fatalf("read canonical policy %s: %v", canonicalPath, err)
	}
	canonical := strings.ReplaceAll(string(canonicalBytes), "\r\n", "\n")

	// Extract directly from both manifests without requiring the helm CLI so
	// go test ./... enforces policy parity in every environment.
	targets := []struct {
		name      string
		relPath   string
		parseYAML bool
	}{
		{
			name:      "helm template",
			relPath:   filepath.Join("deploy", "helm", "aiplex", "templates", "opa.yaml"),
			parseYAML: false, // contains Go template directives outside data.aiplex_authz.rego
		},
		{
			name:      "k8s manifest",
			relPath:   filepath.Join("deploy", "k8s", "opa-config.yaml"),
			parseYAML: true,
		},
	}

	for _, tc := range targets {
		t.Run(tc.name, func(t *testing.T) {
			rawBytes, err := os.ReadFile(filepath.Join(repoRoot, tc.relPath))
			if err != nil {
				t.Fatalf("read %s: %v", tc.relPath, err)
			}
			raw := strings.ReplaceAll(string(rawBytes), "\r\n", "\n")

			extracted, err := extractConfigMapRegoBlock(raw, "aiplex_authz.rego")
			if err != nil {
				t.Fatalf("extract aiplex_authz.rego from %s: %v", tc.relPath, err)
			}
			if extracted != canonical {
				t.Fatalf("%s aiplex_authz.rego drifted from policies/aiplex_authz.rego\n--- want ---\n%s\n--- got ---\n%s",
					tc.relPath, canonical, extracted)
			}

			if tc.parseYAML {
				fromYAML, err := extractK8sConfigMapKey(raw, "opa-policy", "aiplex_authz.rego")
				if err != nil {
					t.Fatalf("yaml decode %s: %v", tc.relPath, err)
				}
				if fromYAML != canonical {
					t.Fatalf("yaml decoded %s aiplex_authz.rego drifted from policies/aiplex_authz.rego", tc.relPath)
				}
			}
		})
	}
}

func TestOPAScopeVectorsAndDeviationsWellFormed(t *testing.T) {
	t.Parallel()

	repoRoot := filepath.Join("..")

	var vectorsFile struct {
		ScopeVectors []struct {
			ID      string            `json:"id"`
			Method  string            `json:"method"`
			Path    string            `json:"path"`
			Headers map[string]string `json:"headers"`
			Body    json.RawMessage   `json:"body"`
			Scopes  []string          `json:"scopes"`
			Expect  *bool             `json:"expect"`
			Reason  string            `json:"reason"`
		} `json:"scope_vectors"`
	}
	vecBytes, err := os.ReadFile(filepath.Join(repoRoot, "policies", "scope_vectors.json"))
	if err != nil {
		t.Fatalf("read scope_vectors.json: %v", err)
	}
	if err := json.Unmarshal(vecBytes, &vectorsFile); err != nil {
		t.Fatalf("parse scope_vectors.json: %v", err)
	}
	if len(vectorsFile.ScopeVectors) == 0 {
		t.Fatal("scope_vectors.json has no vectors")
	}

	expectByID := make(map[string]bool, len(vectorsFile.ScopeVectors))
	for i, v := range vectorsFile.ScopeVectors {
		if strings.TrimSpace(v.ID) == "" {
			t.Fatalf("vector[%d] has empty id", i)
		}
		if _, dup := expectByID[v.ID]; dup {
			t.Fatalf("duplicate vector id %q", v.ID)
		}
		if strings.TrimSpace(v.Method) == "" || strings.TrimSpace(v.Path) == "" || strings.TrimSpace(v.Reason) == "" {
			t.Fatalf("vector %q missing method, path, or reason", v.ID)
		}
		if v.Expect == nil {
			t.Fatalf("vector %q missing expect boolean", v.ID)
		}
		expectByID[v.ID] = *v.Expect
	}

	var devFile struct {
		KnownDeviations []struct {
			ID     string `json:"id"`
			Engine string `json:"engine"`
			Actual *bool  `json:"actual"`
			Reason string `json:"reason"`
		} `json:"known_deviations"`
	}
	devBytes, err := os.ReadFile(filepath.Join(repoRoot, "policies", "known_deviations.json"))
	if err != nil {
		t.Fatalf("read known_deviations.json: %v", err)
	}
	if err := json.Unmarshal(devBytes, &devFile); err != nil {
		t.Fatalf("parse known_deviations.json: %v", err)
	}

	seen := make(map[string]struct{}, len(devFile.KnownDeviations))
	for i, d := range devFile.KnownDeviations {
		if d.Engine != "opa" && d.Engine != "rust" {
			t.Fatalf("deviation[%d] (%q) has invalid engine %q", i, d.ID, d.Engine)
		}
		if d.Actual == nil || strings.TrimSpace(d.Reason) == "" {
			t.Fatalf("deviation %q (%s) missing actual or reason", d.ID, d.Engine)
		}
		key := d.Engine + ":" + d.ID
		if _, dup := seen[key]; dup {
			t.Fatalf("duplicate deviation %s", key)
		}
		seen[key] = struct{}{}

		exp, ok := expectByID[d.ID]
		if !ok {
			t.Fatalf("deviation %q (%s) references unknown vector id", d.ID, d.Engine)
		}
		if *d.Actual == exp {
			t.Fatalf("deviation %q (%s) has actual == expect (%v); remove stale deviation", d.ID, d.Engine, exp)
		}
	}
}

// extractConfigMapRegoBlock extracts a YAML literal block scalar ("<key>: |")
// directly from a manifest or Helm template without invoking helm.
func extractConfigMapRegoBlock(doc, key string) (string, error) {
	lines := strings.Split(doc, "\n")
	needle := key + ": |"
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed != needle {
			continue
		}
		keyIndent := countLeadingSpaces(line)
		var out []string
		blockIndent := -1
		for j := i + 1; j < len(lines); j++ {
			l := lines[j]
			if strings.TrimSpace(l) == "" {
				out = append(out, "")
				continue
			}
			indent := countLeadingSpaces(l)
			if indent <= keyIndent {
				break
			}
			if blockIndent == -1 {
				blockIndent = indent
			}
			if indent < blockIndent {
				break
			}
			out = append(out, l[blockIndent:])
		}
		// Trim trailing blank lines produced by document separators while
		// preserving the single trailing newline of YAML clip chomping ("|").
		for len(out) > 0 && out[len(out)-1] == "" {
			out = out[:len(out)-1]
		}
		return strings.Join(out, "\n") + "\n", nil
	}
	return "", os.ErrNotExist
}

func countLeadingSpaces(s string) int {
	n := 0
	for n < len(s) && s[n] == ' ' {
		n++
	}
	return n
}

func extractK8sConfigMapKey(doc, name, key string) (string, error) {
	dec := yaml.NewDecoder(strings.NewReader(doc))
	for {
		var cm struct {
			Kind     string `yaml:"kind"`
			Metadata struct {
				Name string `yaml:"name"`
			} `yaml:"metadata"`
			Data map[string]string `yaml:"data"`
		}
		err := dec.Decode(&cm)
		if err != nil {
			return "", err
		}
		if cm.Kind == "ConfigMap" && cm.Metadata.Name == name {
			if val, ok := cm.Data[key]; ok {
				return val, nil
			}
		}
	}
}
