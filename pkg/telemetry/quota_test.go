package telemetry

import (
	"strings"
	"testing"
	"time"
)

func metricLines(text, prefix string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, prefix) {
			out = append(out, line)
		}
	}
	return out
}

// The unknown-attempt gauges report nothing before a complete scan, never a
// zero; an exposure that could not be computed is labelled incomplete and
// its uncomputed attempts are counted; no tenant or attempt identifier is a
// label.
func TestQuotaUnknownGaugesKeepUnknownsVisible(t *testing.T) {
	tel := setup(t, nil)
	ready := false
	snapshot := QuotaUnknown{
		Attempts: 3, OldestAge: 90 * time.Minute, OldestAgeKnown: true,
		Exposure: []QuotaExposure{
			{Meter: "tokens", Unit: "tokens", KnownPart: 30, KnownAttempts: 2, Complete: true},
			{Meter: "usd", Unit: "money", Currency: "USD", Scale: 6, KnownPart: 150, KnownAttempts: 1, Uncomputed: 1},
			{Unit: "weird-unit", Uncomputed: 1},
		},
	}
	Metrics().ObserveQuotaUnknown(func() (QuotaUnknown, bool) { return snapshot, ready })
	if text := prometheusText(t, tel); strings.Contains(text, "aiplex_quota_unknown") {
		t.Fatalf("no scan yet must report nothing, not zero:\n%s", text)
	}
	ready = true
	text := prometheusText(t, tel)
	attempts := metricLines(text, "aiplex_quota_unknown_attempts")
	if len(attempts) != 1 || !strings.HasSuffix(attempts[0], " 3") {
		t.Fatalf("attempts %v\n%s", attempts, text)
	}
	age := metricLines(text, "aiplex_quota_unknown_oldest_age_seconds")
	if len(age) != 1 || !strings.HasSuffix(age[0], " 5400") {
		t.Fatalf("age %v\n%s", age, text)
	}
	exposure := strings.Join(metricLines(text, "aiplex_quota_unknown_exposure{"), "\n")
	for _, want := range []string{`aiplex_quota_meter="tokens"`, `aiplex_quota_exposure_complete="true"`, `aiplex_quota_currency="USD"`, `aiplex_quota_scale="6"`, `aiplex_quota_exposure_complete="false"`} {
		if !strings.Contains(exposure, want) {
			t.Errorf("exposure lacks %s:\n%s", want, exposure)
		}
	}
	// No known amount at all: no exposure series (not a 0), only the count
	// of uncomputed attempts.
	if strings.Contains(exposure, `aiplex_quota_meter="unknown"`) {
		t.Fatalf("an exposure with no known part was observed:\n%s", exposure)
	}
	uncomputed := strings.Join(metricLines(text, "aiplex_quota_unknown_exposure_uncomputed"), "\n")
	for _, want := range []string{`aiplex_quota_meter="usd"`, `aiplex_quota_meter="unknown"`, `aiplex_quota_unit="other"`, "} 1"} {
		if !strings.Contains(uncomputed, want) {
			t.Fatalf("uncomputed lacks %s: %s", want, uncomputed)
		}
	}
	if strings.Contains(text, `tenant="`) || strings.Contains(text, `tenant_id="`) {
		t.Fatal("a tenant label leaked into the metrics")
	}

	// An undated attempt makes the age unknown: it is not reported.
	snapshot = QuotaUnknown{Attempts: 1, Undated: 1}
	text = prometheusText(t, tel)
	if len(metricLines(text, "aiplex_quota_unknown_oldest_age")) != 0 || len(metricLines(text, "aiplex_quota_unknown_undated")) != 1 {
		t.Fatalf("undated:\n%s", text)
	}
	// The age of the figures is exported.
	snapshot = QuotaUnknown{Attempts: 1, ScanAge: 90 * time.Second}
	if lines := metricLines(prometheusText(t, tel), "aiplex_quota_unknown_scan_age_seconds"); len(lines) != 1 || !strings.HasSuffix(lines[0], " 90") {
		t.Fatalf("scan age %v", lines)
	}
	// Two entries that differ only by non-standard units share one label
	// set: one observation carries their sum, and incompleteness wins.
	snapshot = QuotaUnknown{Attempts: 2, Exposure: []QuotaExposure{
		{Meter: "media", Unit: "pages", KnownPart: 4, KnownAttempts: 1, Complete: true},
		{Meter: "media", Unit: "images", KnownPart: 6, KnownAttempts: 1, Uncomputed: 1},
	}}
	text = prometheusText(t, tel)
	media := metricLines(text, `aiplex_quota_unknown_exposure{`)
	if len(media) != 1 || !strings.Contains(media[0], `aiplex_quota_unit="other"`) || !strings.Contains(media[0], `aiplex_quota_exposure_complete="false"`) || !strings.HasSuffix(media[0], " 10") {
		t.Fatalf("collapsed labels must be summed into one observation: %v", media)
	}
	if lines := metricLines(text, "aiplex_quota_unknown_exposure_uncomputed"); len(lines) != 1 || !strings.HasSuffix(lines[0], " 1") {
		t.Fatalf("uncomputed %v", lines)
	}
	// A later source replaces the earlier one without a second registration.
	Metrics().ObserveQuotaUnknown(func() (QuotaUnknown, bool) { return QuotaUnknown{Attempts: 7}, true })
	if attempts := metricLines(prometheusText(t, tel), "aiplex_quota_unknown_attempts"); len(attempts) != 1 || !strings.HasSuffix(attempts[0], " 7") {
		t.Fatal(attempts)
	}
}

func TestQuotaObservabilityCountersAndHealthGauges(t *testing.T) {
	// Nil receiver must be safe no-ops.
	var nilInst *Instruments
	nilInst.RecordQuotaBindingExposureChange(t.Context(), "quarantined", "model_version_mismatch")
	nilInst.RecordQuotaUnavailableError(t.Context(), "pool_timeout")
	nilInst.RecordQuotaAutoReconciled(t.Context(), "client_disconnected")
	nilInst.ObserveQuotaHealth(func() (QuotaHealth, bool) { return QuotaHealth{}, true })

	tel := setup(t, nil)
	ctx := t.Context()

	Metrics().RecordQuotaBindingExposureChange(ctx, "quarantined", "model_version_mismatch")
	Metrics().RecordQuotaBindingExposureChange(ctx, "unexpected-state", "unexpected-reason")
	Metrics().RecordQuotaUnavailableError(ctx, "pool_timeout")
	Metrics().RecordQuotaUnavailableError(ctx, "unlisted-error")
	Metrics().RecordQuotaAutoReconciled(ctx, "client_disconnected")
	Metrics().RecordQuotaAutoReconciled(ctx, "unknown_expired")

	ready := false
	health := QuotaHealth{
		ExpiredProviderLimits:   2,
		ExpiringProviderLimits:  3,
		PendingRecoveryFailures: 1,
	}
	Metrics().ObserveQuotaHealth(func() (QuotaHealth, bool) { return health, ready })
	if text := prometheusText(t, tel); strings.Contains(text, "aiplex_quota_provider_limit_expired") {
		t.Fatalf("health gauges must report nothing before first scan:\n%s", text)
	}

	ready = true
	text := prometheusText(t, tel)
	for _, want := range []string{
		`aiplex_quota_exposure_state="quarantined"`,
		`aiplex_quota_reason="model_version_mismatch"`,
		`aiplex_quota_exposure_state="other"`,
		`aiplex_quota_reason="pool_timeout"`,
		`aiplex_quota_reason="client_disconnected"`,
		`aiplex_quota_reason="unknown_expired"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("prometheus output missing %s:\n%s", want, text)
		}
	}
	if lines := metricLines(text, "aiplex_quota_provider_limit_expired"); len(lines) != 1 || !strings.HasSuffix(lines[0], " 2") {
		t.Fatalf("expired gauge: %v\n%s", lines, text)
	}
	if lines := metricLines(text, "aiplex_quota_provider_limit_expiring"); len(lines) != 1 || !strings.HasSuffix(lines[0], " 3") {
		t.Fatalf("expiring gauge: %v\n%s", lines, text)
	}
	if lines := metricLines(text, "aiplex_quota_recovery_pending_failures"); len(lines) != 1 || !strings.HasSuffix(lines[0], " 1") {
		t.Fatalf("recovery pending failures gauge: %v\n%s", lines, text)
	}
	// The names are those that deploy/observability/prometheus-rules.yaml uses.
	const waiting, longest = "aiplex_quota_settlement_backlog ", "aiplex_quota_settlement_oldest_age_seconds "
	for _, test := range []struct {
		backlog              *QuotaBacklog
		wantEvents, wantWait string
	}{
		{nil, "", ""}, // unknown is not zero
		{&QuotaBacklog{OldestAgeKnown: true}, " 0", ""},
		{&QuotaBacklog{Events: 4}, " 4", ""},
		{&QuotaBacklog{Events: 4, OldestAge: 90 * time.Second, OldestAgeKnown: true}, " 4", " 90"},
	} {
		health.Backlog = test.backlog
		text := prometheusText(t, tel)
		for name, want := range map[string]string{waiting: test.wantEvents, longest: test.wantWait} {
			lines := metricLines(text, name)
			if (want == "" && len(lines) != 0) || (want != "" && (len(lines) != 1 || !strings.HasSuffix(lines[0], want))) {
				t.Errorf("%+v: %s is %v, want %q", test.backlog, name, lines, want)
			}
		}
	}
}
