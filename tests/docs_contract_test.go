package tests

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/testutil/guides"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"gopkg.in/yaml.v3"
)

// The tests in this file hold hand-written statements to the product: the
// names of settings and error codes, defaults, limits, and the values the Helm
// chart ships. Metric names are checked in pkg/telemetry, which owns the
// instruments. A failure means one side is wrong: fix that side, and list only
// what differs on purpose.

const configurationPage = "docs-site/docs/operations/configuration.md"

// foreignNames are upper-case names in the guides that belong to other
// software, or that a guide says the product does not read.
var foreignNames = []string{
	// docs/helm-identity-config.md says this one is not read.
	"AIPLEX_PORT",
	// Shell variable in an example.
	"AIPLEX_ADMIN_TOKEN",
	// Switches of tests, named where the guide explains how to run the test.
	"AIPLEX_ROUTE_TABLE", "AIPLEX_RESILIENCE_SCALE", "AIPLEX_UPDATE_FLEET_FIXTURE",
	// Antigravity, Claude Code, Branchyard, Anvil and Gemini settings.
	"AGY_LLM_GATEWAY_CA_CERT", "AGY_LLM_GATEWAY_HEADERS", "AGY_LLM_GATEWAY_MODELS", "AGY_LLM_GATEWAY_PROXY_URL",
	"CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST", "CODE_ASSIST_ENDPOINT",
	"BRANCHYARD_SANDBOXPLEX_STORAGE_MIB", "ANVIL_INBOUND_ISSUERS_FILE", "GOOGLE_CLOUD_LOCATION",
	// Settings of proxies, TLS libraries and the OpenTelemetry SDK.
	"HTTP_PROXY", "NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE", "STRICT_DNS", "ENVOY_AUTHZ_TOKEN",
	"OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", "OTEL_TRACES_EXPORTER", "OTEL_TRACES_SAMPLER_ARG", "AGGREGATION_TEMPORALITY_DELTA",
	// Provider enum values and placeholders.
	"NO_MATCH_FOUND", "THINKING_LEVEL_UNSPECIFIED", "USER_PRINCIPAL", "PREVIOUS_REVISION",
	// A setting of HTTP/2, and codes of 2.2.0 that the upgrade notes replace.
	"SETTINGS_MAX_CONCURRENT_STREAMS", "A2A_STREAM_TIMEOUT", "INVALID_TASK", "TASK_EXPIRED",
}

// internalSettings are variables that the code reads and no operator sets.
var internalSettings = []string{
	"AIPLEX_EXIT_WITH_PARENT", // from `aiplex dev` to the API that it starts
	"AIPLEX_GCP_METADATA_URL", // for tests
	"KUBERNETES_SERVICE_PORT", // from Kubernetes, with KUBERNETES_SERVICE_HOST
	// Older names of GCP_PROJECT and FIRESTORE_DATABASE.
	"GCP_PROJECT_ID", "FIRESTORE_PROJECT_ID", "FIRESTORE_DATABASE_ID",
}

var (
	readSetting  = regexp.MustCompile(`(?:Getenv|LookupEnv|parseFloatEnv|parseIntEnv)\("([A-Z][A-Z0-9]*(?:_[A-Z0-9]+)+)"`)
	codeSpan     = regexp.MustCompile("`([^`\n]+)`")
	upperName    = regexp.MustCompile(`^(?:HTTP )?(?:[1-5]\d\d )?([A-Z][A-Z0-9]*(?:_[A-Z0-9]+)+)$`)
	aiplexName   = regexp.MustCompile(`\bAIPLEX_[A-Z0-9_]+`)
	settingName  = regexp.MustCompile("`([A-Z][A-Z0-9_]+)`")
	proseDefault = regexp.MustCompile("`([A-Z][A-Z0-9_]+)` \\(default `([^`]+)`")
)

// handWritten returns the guides and the commented values of the chart, by path.
func handWritten(t *testing.T) map[string]string {
	t.Helper()
	pages := guides.Pages(t)
	walk(t, "deploy/helm/aiplex", func(string) bool { return false }, func(rel, text string) {
		if strings.HasPrefix(filepath.Base(rel), "values") && filepath.Ext(rel) == ".yaml" {
			pages[rel] = text
		}
	})
	return pages
}

// productWords returns every snake_case word in the shipped sources: Go, the
// Rust authorizer, SDKs, Console, scripts and the chart, tests and chart
// values excluded.
func productWords(t *testing.T) map[string]bool {
	t.Helper()
	source := []string{".go", ".rs", ".ts", ".tsx", ".py", ".rego", ".sh", ".tpl", ".yaml", ".yml", ".toml", ".json", ".js", ".mjs"}
	skip := []string{"node_modules", "testdata", "target", "__tests__", "dist"}
	words := map[string]bool{}
	for _, root := range []string{"cmd", "internal", "pkg", "sdk", "authz", "policies", "deploy", "console/src", "schemas", "tools", "integrations", "examples"} {
		walk(t, root, func(rel string) bool { return slices.Contains(skip, filepath.Base(rel)) }, func(rel, text string) {
			if !slices.Contains(source, filepath.Ext(rel)) || strings.HasSuffix(rel, "_test.go") || strings.HasPrefix(filepath.Base(rel), "values") {
				return
			}
			for _, w := range strings.FieldsFunc(text, func(r rune) bool { return r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
				if strings.Contains(w, "_") {
					words[w] = true
				}
			}
		})
	}
	return words
}

// walk calls visit with every file under root, a path in the repository.
func walk(t *testing.T, root string, skip func(rel string) bool, visit func(rel, text string)) {
	t.Helper()
	err := filepath.WalkDir(filepath.Join("..", filepath.FromSlash(root)), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(filepath.ToSlash(path), "../")
		if d.IsDir() {
			if d.Name() == "node_modules" || skip(rel) {
				return filepath.SkipDir
			}
			return nil
		}
		raw, err := os.ReadFile(path)
		visit(rel, string(raw))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestDocumentedNamesExist refuses a setting or error code the product does not
// have. AIPLEX_ names are read from anywhere, other upper-case names from code
// spans that hold nothing else; an error code may follow its HTTP status.
func TestDocumentedNamesExist(t *testing.T) {
	t.Parallel()
	where := map[string][]string{}
	for page, text := range handWritten(t) {
		fenced := false
		for i, line := range strings.Split(text, "\n") {
			at := page + ":" + strconv.Itoa(i+1)
			for _, name := range aiplexName.FindAllString(line, -1) {
				where[name] = append(where[name], at)
			}
			if strings.HasPrefix(strings.TrimSpace(line), "```") {
				fenced = !fenced
			}
			if fenced {
				continue
			}
			for _, span := range codeSpan.FindAllStringSubmatch(line, -1) {
				if m := upperName.FindStringSubmatch(span[1]); m != nil && !strings.HasPrefix(m[1], "AIPLEX_") {
					where[m[1]] = append(where[m[1]], at)
				}
			}
		}
	}
	if len(where) < 400 {
		t.Fatalf("found %d names in the documentation; the extraction is broken", len(where))
	}
	words := productWords(t)
	for _, reason := range quotaplex.AllDenialReasons() {
		words[reason.WireCode] = true // put together from the reason, so no source has it in one piece
	}
	exists := func(name string) bool {
		if strings.HasSuffix(name, "_") { // AIPLEX_BIGQUERY_* names a family
			for w := range words {
				if strings.HasPrefix(w, name) {
					return true
				}
			}
		}
		// AIPLEX_TOOL_SECRET_<REF> is read by prefix; AIPLEX_TEST_* only by tests.
		return words[name] || words[strings.ToLower(name)] ||
			strings.HasPrefix(name, "AIPLEX_TOOL_SECRET_") || strings.HasPrefix(name, "AIPLEX_TEST_")
	}
	for name, at := range where {
		if !exists(name) && !slices.Contains(foreignNames, name) {
			t.Errorf("%s is documented at %s, but the product has no such setting or code", name, strings.Join(at, ", "))
		}
	}
	for _, name := range foreignNames {
		if where[name] == nil || words[name] {
			t.Errorf("foreignNames lists %s, which no page mentions any more or the product now has; remove it", name)
		}
	}
}

// TestSettingsAreDocumented refuses a variable that the code reads by its name and no
// guide has. TestDocumentedDefaults asks more of the settings in internal/config.
func TestSettingsAreDocumented(t *testing.T) {
	t.Parallel()
	documented := map[string]bool{}
	for _, text := range handWritten(t) {
		for _, name := range strings.FieldsFunc(text, func(r rune) bool { return r != '_' && !unicode.IsUpper(r) && !unicode.IsDigit(r) }) {
			documented[name] = true
		}
	}
	readAt := map[string]string{}
	for _, root := range []string{"cmd", "internal", "pkg"} {
		walk(t, root, func(string) bool { return false }, func(rel, text string) {
			if filepath.Ext(rel) != ".go" || strings.HasSuffix(rel, "_test.go") {
				return
			}
			for _, m := range readSetting.FindAllStringSubmatch(text, -1) {
				readAt[m[1]] = rel
			}
		})
	}
	if len(readAt) < 40 {
		t.Fatalf("found %d variables that the code reads; the extraction is broken", len(readAt))
	}
	for name, file := range readAt {
		if !documented[name] && !slices.Contains(internalSettings, name) {
			t.Errorf("%s reads %s, which no guide has", file, name)
		}
	}
	for _, name := range internalSettings {
		if documented[name] || readAt[name] == "" {
			t.Errorf("internalSettings lists %s, which a guide has or the code does not read; remove it", name)
		}
	}
}

// productDefaults returns the default of every setting in internal/config, as
// its struct tag spells it.
func productDefaults(t *testing.T) map[string]string {
	t.Helper()
	defaults := map[string]string{}
	typ := reflect.TypeFor[config.Config]()
	for i := range typ.NumField() {
		if name, value, ok := strings.Cut(typ.Field(i).Tag.Get("env"), ",default="); ok {
			defaults[name] = value
		}
	}
	if len(defaults) < 80 {
		t.Fatalf("found %d settings in config.Config; the struct tags changed", len(defaults))
	}
	// 0 in these tags means "derive"; compare with what the server then applies.
	var production *config.Config
	defaults["AIPLEX_CALLER_RATE_LIMIT_RPM"] = strconv.Itoa(production.EffectiveCallerRateLimitRPM())
	defaults["AIPLEX_ADMIN_RATE_LIMIT_RPM"] = strconv.Itoa(production.EffectiveAdminRateLimitRPM())
	return defaults
}

// TestDocumentedDefaults compares every table with a Default column, and every
// "`NAME` (default `value`" in a sentence, with the product. The configuration
// page must have a row for every setting. Of the settings read outside internal/config
// only the names are checked, in TestSettingsAreDocumented.
func TestDocumentedDefaults(t *testing.T) {
	t.Parallel()
	defaults := productDefaults(t)
	listed, compared := map[string]bool{}, 0
	check := func(at, name, got string) {
		want, ok := defaults[name]
		if !ok {
			return
		}
		compared++
		if !sameDefault(got, want) {
			t.Errorf("%s says %s defaults to %q; the product uses %q", at, name, got, want)
		}
	}
	for page, text := range handWritten(t) {
		column := -1 // of the defaults, in the table the line belongs to
		for i, line := range strings.Split(text, "\n") {
			at := page + ":" + strconv.Itoa(i+1)
			for _, m := range proseDefault.FindAllStringSubmatch(line, -1) {
				check(at, m[1], m[2])
			}
			cells := tableCells(line)
			if cells == nil {
				column = -1
				continue
			}
			if column < 0 {
				if column = slices.IndexFunc(cells, func(c string) bool { return strings.EqualFold(c, "default") }); column < 0 {
					column = len(cells)
				}
				continue
			}
			if column >= len(cells) {
				continue
			}
			names := settingName.FindAllStringSubmatch(cells[0], -1)
			for n, name := range names {
				listed[name[1]] = listed[name[1]] || page == configurationPage
				check(at, name[1], documentedDefault(cells[column], n, len(names)))
			}
		}
	}
	if compared < 90 {
		t.Fatalf("compared %d defaults; the extraction is broken", compared)
	}
	for name, value := range defaults {
		if !listed[name] {
			t.Errorf("%s has no row for %s (default %q)", configurationPage, name, value)
		}
	}
}

// tableCells splits a Markdown table row; nil when the line is not one.
func tableCells(line string) []string {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "|") {
		return nil
	}
	cells := strings.Split(strings.Trim(line, "|"), "|")
	for i := range cells {
		cells[i] = strings.TrimSpace(cells[i])
	}
	return cells
}

// documentedDefault returns the n-th of count defaults in a cell that has one
// for each setting ("`64`, `256`") or one for all of them ("empty").
func documentedDefault(cell string, n, count int) string {
	if spans := codeSpan.FindAllStringSubmatch(cell, -1); len(spans) >= count {
		return spans[n][1]
	}
	return strings.Trim(cell, "`")
}

func sameDefault(doc, product string) bool {
	switch doc {
	case product:
		return true
	case "empty", "unset":
		return product == ""
	case "off":
		return product == "" || product == "false"
	}
	a, errA := time.ParseDuration(doc)
	b, errB := time.ParseDuration(product)
	return errA == nil && errB == nil && a == b
}

// TestDocumentedLimits holds limits that callers and operators design around to
// the constants the code enforces. Each text must appear on its page with the
// number in place of %s.
func TestDocumentedLimits(t *testing.T) {
	t.Parallel()
	pages := handWritten(t)
	for _, limit := range []struct {
		page, text string
		value      int
	}{
		{"docs/budgets.md", "| `refusal_message` | Optional text on one line, up to %s characters in any script", budgets.MaxRefusalMessageLength},
		{"docs/budgets.md", "| `display_name` | Optional text on one line, up to %s characters in any script", budgets.MaxDisplayNameLength},
		{"docs/budgets.md", "The tree has at most %s levels", budgets.MaxDepth},
		{"docs/budgets.md", "at most %s budgets per tenant", budgets.MaxPerTenant},
		{"docs/access-points.md", "Up to %s trusted experiment tags", usageledger.MaxTags},
		{"docs-site/docs/api/access-points.md", "Up to %s trusted experiment tags", usageledger.MaxTags},
	} {
		if want := fmt.Sprintf(limit.text, strconv.Itoa(limit.value)); !strings.Contains(pages[limit.page], want) {
			t.Errorf("%s does not say %q; the product enforces %d", limit.page, want, limit.value)
		}
	}
}

// chartSettings maps the chart values that restate a product default to the
// setting they become.
var chartSettings = map[string]string{
	"api.drainTimeout":                 "AIPLEX_DRAIN_TIMEOUT",
	"api.rollout.policyHandover":       "AIPLEX_QUOTA_POLICY_HANDOVER",
	"api.concurrency.maxInFlight":      "AIPLEX_MAX_IN_FLIGHT",
	"api.concurrency.maxQueued":        "AIPLEX_MAX_QUEUED",
	"api.concurrency.adminMaxInFlight": "AIPLEX_ADMIN_MAX_IN_FLIGHT",
	"api.concurrency.adminMaxQueued":   "AIPLEX_ADMIN_MAX_QUEUED",
	"api.concurrency.queueTimeout":     "AIPLEX_QUEUE_TIMEOUT",
	"api.storage.backend":              "AIPLEX_STORAGE_BACKEND",
	"api.storage.pool.maxOpenConns":    "AIPLEX_DB_MAX_OPEN_CONNS",
	"api.storage.pool.maxIdleConns":    "AIPLEX_DB_MAX_IDLE_CONNS",
	"api.storage.pool.connMaxLifetime": "AIPLEX_DB_CONN_MAX_LIFETIME",
	"api.storage.pool.connMaxIdleTime": "AIPLEX_DB_CONN_MAX_IDLE_TIME",
	"api.requireAccessPoint":           "AIPLEX_REQUIRE_ACCESS_POINT",
	"api.requireRegisteredTenant":      "AIPLEX_REQUIRE_REGISTERED_TENANT",
	"api.iap.enabled":                  "AIPLEX_IAP_ENABLED",
	"api.iap.required":                 "AIPLEX_IAP_REQUIRED",
}

// TestChartValuesMatchProductDefaults keeps the chart from changing a default
// by restating it. An overlay may differ where deliberate says why.
func TestChartValuesMatchProductDefaults(t *testing.T) {
	t.Parallel()
	defaults := productDefaults(t)
	deliberate := map[string]string{
		"values-ha.yaml api.drainTimeout":             "55s, so that a rollout waits longer for streams",
		"values-ha.yaml api.rollout.policyHandover":   "10m, so that a changed quota policy interrupts no call",
		"values-portable.yaml api.storage.backend":    "the portable package runs on PostgreSQL",
		"values-portable.yaml api.requireAccessPoint": "the portable package closes the direct routes",
	}
	files, err := filepath.Glob(filepath.Join("..", "deploy", "helm", "aiplex", "values*.yaml"))
	if err != nil || len(files) < 2 {
		t.Fatalf("found chart values %v, %v", files, err)
	}
	for _, path := range files {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var values map[string]any
		if err := yaml.Unmarshal(raw, &values); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		for key, setting := range chartSettings {
			value, at := lookup(values, key), filepath.Base(path)+" "+key
			if value == nil {
				if filepath.Base(path) == "values.yaml" {
					t.Errorf("values.yaml no longer has %s; update chartSettings", key)
				}
				continue
			}
			if deliberate[at] != "" {
				delete(deliberate, at)
			} else if !sameDefault(fmt.Sprint(value), defaults[setting]) {
				t.Errorf("%s is %v; %s defaults to %q", at, value, setting, defaults[setting])
			}
		}
	}
	for at := range deliberate {
		t.Errorf("%s is not set any more; remove the exception", at)
	}
}

func lookup(values map[string]any, path string) any {
	key, rest, nested := strings.Cut(path, ".")
	if !nested {
		return values[key]
	}
	next, _ := values[key].(map[string]any)
	return lookup(next, rest)
}
