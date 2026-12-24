package tests

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolcredential"
)

func parseDocCount(t *testing.T, raw string) int {
	t.Helper()
	lower := strings.ToLower(strings.TrimSpace(raw))
	if n, err := strconv.Atoi(lower); err == nil {
		return n
	}
	words := map[string]int{
		"zero": 0, "one": 1, "two": 2, "three": 3, "four": 4,
		"five": 5, "six": 6, "seven": 7, "eight": 8, "nine": 9,
		"ten": 10, "eleven": 11, "twelve": 12, "thirteen": 13,
		"fourteen": 14, "fifteen": 15, "sixteen": 16,
	}
	if n, ok := words[lower]; ok {
		return n
	}
	t.Fatalf("unrecognized doc count word %q", raw)
	return -1
}

func TestDocsFactsMatchCode(t *testing.T) {
	t.Parallel()

	repoRoot := filepath.Join("..")

	statusBytes, err := os.ReadFile(filepath.Join(repoRoot, "docs", "project-status.md"))
	if err != nil {
		t.Fatalf("read docs/project-status.md: %v", err)
	}
	statusDoc := string(statusBytes)

	// Guard against regressing the stale suspended-tenant claim.
	if strings.Contains(statusDoc, "does not block its callers") {
		t.Error("docs/project-status.md still claims suspended tenants do not block callers (see pkg/tenants/lifecycle.go and docs/tenant-authority.md)")
	}

	// 1. Provider usage-format coverage matrix counts (generated from code and
	// checked by pkg/modelapi TestUsageCoverageMatrix) vs hand-typed summary
	// sentence in docs/project-status.md.
	covBytes, err := os.ReadFile(filepath.Join(repoRoot, "docs", "reference", "usage-formats", "coverage.md"))
	if err != nil {
		t.Fatalf("read coverage.md: %v", err)
	}
	exactRows, advisoryRows, unsupportedRows := countCoverageMatrixRows(t, string(covBytes))

	reCoverage := regexp.MustCompile(`It has (\d+) exact rows, (\d+) advisory and (\d+) unsupported\.`)
	m := reCoverage.FindStringSubmatch(statusDoc)
	if m == nil {
		t.Fatal("docs/project-status.md is missing the usage-format coverage counts sentence")
	}
	docExact := parseDocCount(t, m[1])
	docAdvisory := parseDocCount(t, m[2])
	docUnsupported := parseDocCount(t, m[3])
	if docExact != exactRows || docAdvisory != advisoryRows || docUnsupported != unsupportedRows {
		t.Errorf("docs/project-status.md coverage counts = (%d exact, %d advisory, %d unsupported), want (%d exact, %d advisory, %d unsupported) from docs/reference/usage-formats/coverage.md",
			docExact, docAdvisory, docUnsupported, exactRows, advisoryRows, unsupportedRows)
	}

	// 2. Every provider registered in modelapi.Providers() is documented in docs/model-providers.md.
	providersBytes, err := os.ReadFile(filepath.Join(repoRoot, "docs", "model-providers.md"))
	if err != nil {
		t.Fatalf("read docs/model-providers.md: %v", err)
	}
	providersDoc := string(providersBytes)
	for _, p := range modelapi.Providers() {
		if !strings.Contains(providersDoc, "`"+p.ID+"`") {
			t.Errorf("provider %q from modelapi.Providers() is not documented in docs/model-providers.md", p.ID)
		}
	}

	// 3. Tool upstream auth-type count in docs/project-status.md and
	// docs/tool-connection-auth.md matches toolcredential.Catalog().
	authCatalog := toolcredential.Catalog()
	wantAuthCount := len(authCatalog)

	reStatusAuth := regexp.MustCompile(`(?i)\b([a-z0-9]+)\s+upstream auth types\b`)
	sm := reStatusAuth.FindStringSubmatch(statusDoc)
	if sm == nil {
		t.Fatal("docs/project-status.md is missing the upstream auth types count")
	}
	if got := parseDocCount(t, sm[1]); got != wantAuthCount {
		t.Errorf("docs/project-status.md states %d upstream auth types, want %d from toolcredential.Catalog()", got, wantAuthCount)
	}

	authDocBytes, err := os.ReadFile(filepath.Join(repoRoot, "docs", "tool-connection-auth.md"))
	if err != nil {
		t.Fatalf("read docs/tool-connection-auth.md: %v", err)
	}
	authDoc := string(authDocBytes)
	reAuthGuide := regexp.MustCompile(`(?i)\b([a-z0-9]+)\s+auth types cover\b`)
	am := reAuthGuide.FindStringSubmatch(authDoc)
	if am == nil {
		t.Fatal("docs/tool-connection-auth.md is missing the auth types count")
	}
	if got := parseDocCount(t, am[1]); got != wantAuthCount {
		t.Errorf("docs/tool-connection-auth.md states %d auth types, want %d from toolcredential.Catalog()", got, wantAuthCount)
	}
	for _, spec := range authCatalog {
		if !strings.Contains(authDoc, "`"+string(spec.Type)+"`") {
			t.Errorf("tool auth type %q from toolcredential.Catalog() is not documented in docs/tool-connection-auth.md", spec.Type)
		}
	}
}

func countCoverageMatrixRows(t *testing.T, md string) (exact, advisory, unsupported int) {
	t.Helper()
	inMatrix := false
	for _, line := range strings.Split(md, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "## Matrix" {
			inMatrix = true
			continue
		}
		if inMatrix && strings.HasPrefix(trimmed, "## ") {
			break
		}
		if !inMatrix || !strings.HasPrefix(trimmed, "|") {
			continue
		}
		parts := strings.Split(trimmed, "|")
		if len(parts) < 6 {
			continue
		}
		status := strings.TrimSpace(parts[4])
		switch status {
		case "exact":
			exact++
		case "advisory":
			advisory++
		case "unsupported":
			unsupported++
		}
	}
	if exact+advisory+unsupported == 0 {
		t.Fatal("found zero matrix rows in docs/reference/usage-formats/coverage.md")
	}
	return exact, advisory, unsupported
}

// Operators size the per-caller limits from these defaults.
func TestDocumentedCallerRateLimitDefaultsMatchCode(t *testing.T) {
	t.Parallel()
	for path, defaults := range map[string][]string{
		"docs/high-availability.md": {
			fmt.Sprintf("| `AIPLEX_CALLER_RATE_LIMIT_RPM` | `%d` (development mode: `%d`) |", config.DefaultProdRateLimitRPM, config.DefaultDevRateLimitRPM),
			fmt.Sprintf("| `AIPLEX_ADMIN_RATE_LIMIT_RPM` | `%d`, or", config.DefaultProdAdminRateLimitRPM),
		},
		"docs/authorization.md": {
			fmt.Sprintf("`AIPLEX_CALLER_RATE_LIMIT_RPM`, default %d requests per minute. %d in development mode.", config.DefaultProdRateLimitRPM, config.DefaultDevRateLimitRPM),
			fmt.Sprintf("`AIPLEX_ADMIN_RATE_LIMIT_RPM`, default %d requests per minute", config.DefaultProdAdminRateLimitRPM),
		},
		"docs-site/docs/operations/configuration.md": {
			fmt.Sprintf("| `AIPLEX_CALLER_RATE_LIMIT_RPM` | `%d` |", config.DefaultProdRateLimitRPM),
			fmt.Sprintf("| `AIPLEX_ADMIN_RATE_LIMIT_RPM` | `%d`, or", config.DefaultProdAdminRateLimitRPM),
		},
	} {
		doc, err := os.ReadFile(filepath.Join("..", filepath.FromSlash(path)))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range defaults {
			if !strings.Contains(string(doc), want) {
				t.Errorf("%s does not say %q", path, want)
			}
		}
		// The limit is applied per replica when the database fails. No
		// version ever answered with this code.
		if strings.Contains(string(doc), "RATE_LIMIT_UNAVAILABLE") {
			t.Errorf("%s names a refusal the API does not have", path)
		}
	}
}

func TestDocsListEveryAlertEvent(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "docs", "alerts.md"))
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, e := range alerts.EventCatalog().EventTypes {
		details := "none"
		if len(e.Details) > 0 {
			details = "`" + strings.Join(e.Details, "`, `") + "`"
		}
		want = append(want, fmt.Sprintf("| `%s` | %s | %s | %s |", e.Type, strings.Join(e.Severities, ", "), e.Description, details))
	}
	_, section, _ := strings.Cut(string(raw), "\n## Events\n")
	section, _, _ = strings.Cut(section, "\n## ")
	var got []string
	for line := range strings.Lines(section) {
		if strings.HasPrefix(line, "| `") {
			got = append(got, strings.TrimSpace(line))
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the event table in docs/alerts.md differs from pkg/alerts/events.go; its rows must be:\n%s", strings.Join(want, "\n"))
	}
}
