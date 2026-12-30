package telemetry

import (
	"context"
	"io/fs"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	otelprom "go.opentelemetry.io/otel/exporters/prometheus"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
)

// notMetrics are names in the guides that start with aiplex_ and are not on
// /metrics: SQL tables, wire fields, variables of other tools and the Cloud
// Billing labels AIPlex sets on Vertex AI calls.
var notMetrics = regexp.MustCompile(`^aiplex_(caller_windows|breaker_states|rate_limits|schema_versions|nonces|instance_id|steps|base_url|memory__.*|surface|access_point|tenant)$`)

// notLabels are lower-case words in the metric tables that name something else:
// a usage bound, and a field of a provider limit.
var notLabels = map[string]bool{"lower_bound": true, "ambiguous": true, "expires_at": true}

type instrument struct{ kind, unit string }

// inventory records the instruments a meter is asked for and records one value
// on each, so that the exporter shows the Prometheus names they get.
type inventory struct {
	metric.Meter
	instruments map[string]instrument
}

func (m inventory) Int64Counter(name string, o ...metric.Int64CounterOption) (metric.Int64Counter, error) {
	c, err := m.Meter.Int64Counter(name, o...)
	c.Add(context.Background(), 1)
	m.instruments[name] = instrument{"counter", metric.NewInt64CounterConfig(o...).Unit()}
	return c, err
}

func (m inventory) Float64Counter(name string, o ...metric.Float64CounterOption) (metric.Float64Counter, error) {
	c, err := m.Meter.Float64Counter(name, o...)
	c.Add(context.Background(), 1)
	m.instruments[name] = instrument{"counter", metric.NewFloat64CounterConfig(o...).Unit()}
	return c, err
}

func (m inventory) Int64UpDownCounter(name string, o ...metric.Int64UpDownCounterOption) (metric.Int64UpDownCounter, error) {
	c, err := m.Meter.Int64UpDownCounter(name, o...)
	c.Add(context.Background(), 1)
	m.instruments[name] = instrument{"up-down counter", metric.NewInt64UpDownCounterConfig(o...).Unit()}
	return c, err
}

func (m inventory) Float64Histogram(name string, o ...metric.Float64HistogramOption) (metric.Float64Histogram, error) {
	h, err := m.Meter.Float64Histogram(name, o...)
	h.Record(context.Background(), 1)
	m.instruments[name] = instrument{"histogram", metric.NewFloat64HistogramConfig(o...).Unit()}
	return h, err
}

func (m inventory) Int64ObservableGauge(name string, o ...metric.Int64ObservableGaugeOption) (metric.Int64ObservableGauge, error) {
	unit := metric.NewInt64ObservableGaugeConfig(o...).Unit()
	g, err := m.Meter.Int64Gauge(name, metric.WithUnit(unit))
	g.Record(context.Background(), 1)
	m.instruments[name] = instrument{"gauge", unit}
	return metricnoop.Int64ObservableGauge{}, err
}

func (m inventory) Float64ObservableGauge(name string, o ...metric.Float64ObservableGaugeOption) (metric.Float64ObservableGauge, error) {
	unit := metric.NewFloat64ObservableGaugeConfig(o...).Unit()
	g, err := m.Meter.Float64Gauge(name, metric.WithUnit(unit))
	g.Record(context.Background(), 1)
	m.instruments[name] = instrument{"gauge", unit}
	return metricnoop.Float64ObservableGauge{}, err
}

func (inventory) RegisterCallback(metric.Callback, ...metric.Observable) (metric.Registration, error) {
	return metricnoop.Registration{}, nil
}

// shippedInstruments returns every instrument by its OpenTelemetry name, and
// every name GET /metrics serves them under.
func shippedInstruments(t *testing.T) (map[string]instrument, map[string]bool) {
	t.Helper()
	registry := prometheus.NewRegistry()
	exporter, err := otelprom.New(otelprom.WithRegisterer(registry), otelprom.WithoutScopeInfo())
	if err != nil {
		t.Fatal(err)
	}
	meter := inventory{sdkmetric.NewMeterProvider(sdkmetric.WithReader(exporter)).Meter(InstrumentationName), map[string]instrument{}}
	in := newInstruments(meter)
	in.ObserveQuotaUnknown(func() (QuotaUnknown, bool) { return QuotaUnknown{}, false })
	in.ObserveQuotaHealth(func() (QuotaHealth, bool) { return QuotaHealth{}, false })
	in.ObserveBreakers(func() map[string]int64 { return nil })

	names := map[string]bool{}
	rec := httptest.NewRecorder()
	promhttp.HandlerFor(registry, promhttp.HandlerOpts{}).ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	for _, m := range regexp.MustCompile(`(?m)^# TYPE (\S+) (\S+)$`).FindAllStringSubmatch(rec.Body.String(), -1) {
		names[m[1]] = true
		if m[2] == "histogram" {
			names[m[1]+"_bucket"], names[m[1]+"_sum"], names[m[1]+"_count"] = true, true, true
		}
	}
	return meter.instruments, names
}

// TestObservabilityGuideListsInstruments holds the metric tables to the code in
// both directions: every instrument has a row, and every row states the type,
// the unit and label values the code uses.
func TestObservabilityGuideListsInstruments(t *testing.T) {
	t.Parallel()
	instruments, _ := shippedInstruments(t)
	literals := map[string]bool{}
	sources, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range sources {
		if !strings.HasSuffix(path, "_test.go") {
			for _, m := range regexp.MustCompile(`"([a-z][a-z0-9_]*)"`).FindAllStringSubmatch(readFile(t, path), -1) {
				literals[m[1]] = true
			}
		}
	}

	const guide = "docs/observability.md"
	metricSpan, wordSpan := regexp.MustCompile("`([a-z0-9_.]+)`"), regexp.MustCompile("`([a-z]+(?:_[a-z]+)*)`")
	listed, inTable := map[string]bool{}, false
	for i, line := range strings.Split(readFile(t, filepath.Join("..", "..", guide)), "\n") {
		if !strings.HasPrefix(line, "|") {
			inTable = false
			continue
		}
		cells := strings.Split(strings.Trim(line, "| "), " | ")
		if cells[0] == "Metric" && len(cells) == 4 && cells[1] == "Type" {
			inTable = true
			continue
		}
		if !inTable || len(cells) != 4 {
			continue
		}
		at, full := guide+":"+strconv.Itoa(i+1), ""
		for _, m := range metricSpan.FindAllStringSubmatch(cells[0], -1) {
			// "`a.b.input_tokens`, `.output_tokens`" shortens the second name.
			if full = m[1]; strings.HasPrefix(full, ".") {
				full = "gen_ai.client.inference.usage" + full
			}
			got, ok := instruments[full]
			if !ok {
				t.Errorf("%s lists %s, which is not an instrument", at, full)
				continue
			}
			listed[full] = true
			kind, _, _ := strings.Cut(cells[1], " (")
			if unit := strings.Trim(cells[2], "`"); kind != got.kind || got.unit != "" && unit != got.unit {
				t.Errorf("%s says %s is a %s in %s; it is a %s in %s", at, full, kind, unit, got.kind, got.unit)
			}
		}
		for _, m := range wordSpan.FindAllStringSubmatch(cells[3], -1) {
			if !literals[m[1]] && !notLabels[m[1]] {
				t.Errorf("%s names %q, which this package never emits", at, m[1])
			}
		}
	}
	for name, i := range instruments {
		if !listed[name] {
			t.Errorf("%s has no row for %s (%s, %s)", guide, name, i.kind, i.unit)
		}
	}
}

// TestPrometheusNamesExist refuses an aiplex_ name in a guide, alert rule,
// dashboard or chart value that GET /metrics never serves.
func TestPrometheusNamesExist(t *testing.T) {
	t.Parallel()
	_, names := shippedInstruments(t)
	for _, m := range regexp.MustCompile(`"([a-z]+[a-z0-9_.]+)"`).FindAllStringSubmatch(readFile(t, "semconv.go"), -1) {
		names[strings.ReplaceAll(m[1], ".", "_")] = true // attributes are labels
	}
	name := regexp.MustCompile(`(?:^|[^\w./-])(aiplex_[a-z0-9_]*[a-z0-9])\b`)
	seen := 0
	for _, root := range []string{"docs", "docs-site/docs", "deploy/observability", "deploy/helm/aiplex"} {
		err := filepath.WalkDir(filepath.Join("..", "..", filepath.FromSlash(root)), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "library" || d.Name() == "templates" { // rendered copy of docs/; Kubernetes names
					return filepath.SkipDir
				}
				return nil
			}
			switch filepath.Ext(path) {
			case ".md", ".mdx", ".yaml", ".json":
			default:
				return nil
			}
			for i, line := range strings.Split(readFile(t, path), "\n") {
				for _, m := range name.FindAllStringSubmatch(line, -1) {
					seen++
					if !names[m[1]] && !notMetrics.MatchString(m[1]) {
						t.Errorf("%s:%d names %s, which /metrics never serves", path, i+1, m[1])
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if seen < 50 {
		t.Fatalf("found %d names; the extraction is broken", seen)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
