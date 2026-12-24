package tests

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/vamsiramakrishnan/aiplex/internal/config"
)

func readRepoFile(t *testing.T, path ...string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(append([]string{".."}, path...)...))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// internal/config defines the load-shedding defaults. The chart always sets the
// variables, so other numbers there would make an install with the chart behave
// differently from one without it.
func TestLoadSheddingDefaultsAgree(t *testing.T) {
	t.Parallel()
	var values struct {
		API struct {
			Concurrency map[string]any `yaml:"concurrency"`
		} `yaml:"api"`
	}
	if err := yaml.Unmarshal([]byte(readRepoFile(t, "deploy", "helm", "aiplex", "values.yaml")), &values); err != nil {
		t.Fatal(err)
	}
	template := readRepoFile(t, "deploy", "helm", "aiplex", "templates", "api.yaml")
	guide := readRepoFile(t, "docs", "high-availability.md")
	reference := documentedDefaults(readRepoFile(t, "docs-site", "docs", "operations", "configuration.md"))

	for _, d := range []struct{ env, value, want string }{
		{"AIPLEX_MAX_IN_FLIGHT", "maxInFlight", strconv.Itoa(config.DefaultMaxInFlight)},
		{"AIPLEX_MAX_QUEUED", "maxQueued", strconv.Itoa(config.DefaultMaxQueued)},
		{"AIPLEX_ADMIN_MAX_IN_FLIGHT", "adminMaxInFlight", strconv.Itoa(config.DefaultAdminMaxInFlight)},
		{"AIPLEX_ADMIN_MAX_QUEUED", "adminMaxQueued", strconv.Itoa(config.DefaultAdminMaxQueued)},
		{"AIPLEX_QUEUE_TIMEOUT", "queueTimeout", config.DefaultQueueTimeout.String()},
	} {
		if got := fmt.Sprint(values.API.Concurrency[d.value]); got != d.want {
			t.Errorf("values.yaml api.concurrency.%s = %s, want %s", d.value, got, d.want)
		}
		fallback := regexp.MustCompile(`ternary \$conc\.` + d.value + ` "?([^" ]+)"? \(hasKey`).FindStringSubmatch(template)
		if fallback == nil || fallback[1] != d.want {
			t.Errorf("templates/api.yaml falls back to %v for %s, want %s", fallback, d.value, d.want)
		}
		if row := fmt.Sprintf("| `%s` | `api.concurrency.%s` | `%s` |", d.env, d.value, d.want); !strings.Contains(guide, row) {
			t.Errorf("docs/high-availability.md has no row %s", row)
		}
		if reference[d.env] != d.want {
			t.Errorf("configuration.md documents %s = %q, want %s", d.env, reference[d.env], d.want)
		}
	}
}

// documentedDefaults reads rows such as "| `A`, `B` | `1`, `2` | meaning |".
func documentedDefaults(md string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(md, "\n") {
		cells := strings.Split(line, "|")
		if len(cells) < 4 {
			continue
		}
		names, defaults := strings.Split(cells[1], ","), strings.Split(cells[2], ",")
		if len(names) != len(defaults) {
			continue
		}
		for i := range names {
			out[strings.Trim(names[i], " `")] = strings.Trim(defaults[i], " `")
		}
	}
	return out
}

// Dashboards, alerts and autoscaling are written from the guides: every
// load-shedding metric they name must be one the API exports.
func TestDocumentedMetricsExist(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("../pkg/telemetry/*.go")
	if err != nil {
		t.Fatal(err)
	}
	exported := map[string]bool{}
	for _, file := range files {
		for _, m := range regexp.MustCompile(`Metric\w+\s*=\s*"([^"]+)"`).FindAllStringSubmatch(readRepoFile(t, "pkg", "telemetry", filepath.Base(file)), -1) {
			exported[m[1]] = true
			exported[strings.ReplaceAll(m[1], ".", "_")] = true
		}
	}
	guide := readRepoFile(t, "docs", "observability.md")
	metrics := guide[strings.Index(guide, "## Metrics"):]
	metrics = metrics[:strings.Index(metrics, "\n`GET /metrics` serves")]
	rows := regexp.MustCompile("(?m)^\\| `(aiplex\\.[a-z0-9_.]+)`").FindAllStringSubmatch(metrics, -1)
	if len(rows) < 20 {
		t.Fatalf("found only %d metric rows in docs/observability.md", len(rows))
	}
	for _, m := range rows {
		if !exported[m[1]] {
			t.Errorf("docs/observability.md documents %s, which the API does not export", m[1])
		}
	}
	prometheus := regexp.MustCompile(`aiplex_http_[a-z0-9_]+`)
	for _, doc := range [][]string{{"docs", "observability.md"}, {"docs", "high-availability.md"}, {"deploy", "helm", "aiplex", "values-ha.yaml"}} {
		for _, name := range prometheus.FindAllString(readRepoFile(t, doc...), -1) {
			if !exported[strings.TrimSuffix(strings.TrimSuffix(name, "_total"), "_seconds")] {
				t.Errorf("%s names %s, which the API does not export", filepath.Join(doc...), name)
			}
		}
	}
}
