package tests

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestPrometheusRulesCoverQuotaHealth(t *testing.T) {
	t.Parallel()

	path := filepath.Join("..", "deploy", "observability", "prometheus-rules.yaml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}

	var doc struct {
		APIVersion string `yaml:"apiVersion"`
		Kind       string `yaml:"kind"`
		Spec       struct {
			Groups []struct {
				Name  string `yaml:"name"`
				Rules []struct {
					Alert       string            `yaml:"alert"`
					Expr        string            `yaml:"expr"`
					For         string            `yaml:"for"`
					Labels      map[string]string `yaml:"labels"`
					Annotations map[string]string `yaml:"annotations"`
				} `yaml:"rules"`
			} `yaml:"groups"`
		} `yaml:"spec"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	if doc.APIVersion != "monitoring.coreos.com/v1" || doc.Kind != "PrometheusRule" {
		t.Fatalf("unexpected PrometheusRule header: apiVersion=%q kind=%q", doc.APIVersion, doc.Kind)
	}

	byAlert := map[string]struct {
		Expr        string
		For         string
		Severity    string
		Summary     string
		Description string
	}{}
	for _, g := range doc.Spec.Groups {
		if strings.TrimSpace(g.Name) == "" {
			t.Fatal("PrometheusRule group missing name")
		}
		for _, r := range g.Rules {
			if r.Alert == "" {
				continue
			}
			if strings.TrimSpace(r.Expr) == "" || strings.TrimSpace(r.For) == "" {
				t.Errorf("alert %s missing expr or for", r.Alert)
			}
			if strings.TrimSpace(r.Labels["severity"]) == "" {
				t.Errorf("alert %s missing severity label", r.Alert)
			}
			if strings.TrimSpace(r.Annotations["summary"]) == "" || strings.TrimSpace(r.Annotations["description"]) == "" {
				t.Errorf("alert %s missing summary or description annotation", r.Alert)
			}
			byAlert[r.Alert] = struct {
				Expr        string
				For         string
				Severity    string
				Summary     string
				Description string
			}{
				Expr:        r.Expr,
				For:         r.For,
				Severity:    r.Labels["severity"],
				Summary:     r.Annotations["summary"],
				Description: r.Annotations["description"],
			}
		}
	}

	// 1. Stale scan age alert with an explicit upper bound.
	stale, ok := byAlert["AIPlexQuotaUnknownScanStale"]
	if !ok {
		t.Fatal("missing AIPlexQuotaUnknownScanStale alert in deploy/observability/prometheus-rules.yaml")
	}
	reScanAgeBound := regexp.MustCompile(`aiplex_quota_unknown_scan_age_seconds\s*>\s*[1-9][0-9]*`)
	if !reScanAgeBound.MatchString(stale.Expr) {
		t.Errorf("AIPlexQuotaUnknownScanStale expr %q must bound aiplex_quota_unknown_scan_age_seconds > N", stale.Expr)
	}

	// 2. Absent gauge-family alert gated on API being up.
	absentRule, ok := byAlert["AIPlexQuotaUnknownMetricsAbsent"]
	if !ok {
		t.Fatal("missing AIPlexQuotaUnknownMetricsAbsent alert in deploy/observability/prometheus-rules.yaml")
	}
	if !strings.Contains(absentRule.Expr, "absent(aiplex_quota_unknown_") {
		t.Errorf("AIPlexQuotaUnknownMetricsAbsent expr %q must check absent(aiplex_quota_unknown_...)", absentRule.Expr)
	}
	if !strings.Contains(absentRule.Expr, "up{") {
		t.Errorf("AIPlexQuotaUnknownMetricsAbsent expr %q must guard absent() with API up status", absentRule.Expr)
	}

	// 3. Late bookings, also when it is unknown how late they are.
	backlog, ok := byAlert["AIPlexQuotaSettlementBacklog"]
	if !ok {
		t.Fatal("missing AIPlexQuotaSettlementBacklog alert in deploy/observability/prometheus-rules.yaml")
	}
	for _, want := range []string{"aiplex_quota_settlement_oldest_age_seconds > ", "aiplex_quota_settlement_backlog > 0 unless aiplex_quota_settlement_oldest_age_seconds"} {
		if !strings.Contains(backlog.Expr, want) {
			t.Errorf("AIPlexQuotaSettlementBacklog expr %q must contain %q", backlog.Expr, want)
		}
	}

	// 4. Lost alerts. increase() alone misses the first loss of a new series.
	delivery, ok := byAlert["AIPlexAlertDeliveryFailed"]
	if !ok {
		t.Fatal("missing AIPlexAlertDeliveryFailed alert in deploy/observability/prometheus-rules.yaml")
	}
	for _, part := range []string{`increase(aiplex_alerts_deliveries_total{aiplex_alert_outcome=~"failed|dropped"}[30m])`, "unless", "offset 30m"} {
		if !strings.Contains(delivery.Expr, part) {
			t.Errorf("AIPlexAlertDeliveryFailed expr %q must contain %q", delivery.Expr, part)
		}
	}

	// 5. An outage in which no opening of a breaker lasts as long as the alert waits.
	breaker := byAlert["AIPlexCircuitBreakerOpen"]
	for _, part := range []string{`max(aiplex_routing_breakers{aiplex_routing_breaker_state="open"}) > 0`, `increase(aiplex_routing_breaker_transitions_total{aiplex_routing_breaker_state="open"}[5m])`} {
		if !strings.Contains(breaker.Expr, part) {
			t.Errorf("AIPlexCircuitBreakerOpen expr %q must contain %q", breaker.Expr, part)
		}
	}
}
