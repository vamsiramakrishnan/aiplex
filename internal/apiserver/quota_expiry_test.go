package apiserver

import (
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

func sampleProviderLimit(now time.Time) providerLimitEvidence {
	return providerLimitEvidence{ID: "attestation", TenantID: "tenant", BindingID: "generate", Provider: modelapi.ProviderBusinessAICode, Model: "experience", ModelVersion: "v1", BillingAccount: "private-account", Region: "global", InputCeiling: 100, CombinedOutputCeiling: 20, SourceRef: "private-source", IssuedAt: now.Add(-24 * time.Hour), ExpiresAt: now.Add(9 * 24 * time.Hour)}
}

func TestExpiredAttestationIsBindingLocalAtRestart(t *testing.T) {
	now := time.Now().UTC()
	good := sampleProviderLimit(now)
	expired := good
	expired.BindingID = "stream"
	expired.ExpiresAt = now
	entries := []providerLimitEvidence{good, expired}
	before, err := newDeclaredProviderLimits(entries, now.Add(-time.Second))
	if err != nil {
		t.Fatal(err)
	}
	after, err := newDeclaredProviderLimits(entries, now)
	if err != nil {
		t.Fatal("one expired binding stopped restart", err)
	}
	if before.ConfigurationDigest() != after.ConfigurationDigest() {
		t.Fatal("wall clock changed provider manifest")
	}
	req := api.QuotaBoundsRequest{TenantID: "tenant", BindingID: "generate", Model: good.Model, RequestedOutput: 5, At: now, Target: quotaplex.Target{Provider: good.Provider, ModelVersion: good.ModelVersion, BillingAccount: good.BillingAccount, Region: good.Region}}
	if _, err = after.Bounds(t.Context(), req); err != nil {
		t.Fatal("healthy sibling unavailable", err)
	}
	req.BindingID = "stream"
	if _, err = after.Bounds(t.Context(), req); err == nil {
		t.Fatal("used expired evidence")
	}
	spec := quotaStartupSpec(now)
	spec.ProviderLimits = entries
	cfg := config.Config{DevelopmentMode: true, QuotaFile: quotaStartupFile(t, spec), EnabledModules: []string{"mcplex", "quotaplex"}}
	rt, err := configureQuota(t.Context(), &cfg, registry.NewMemoryStore(), api.NewConnectedHandler(nil, nil, nil, nil, true))
	if err != nil {
		t.Fatal(err)
	}
	if err = rt.host.Ready(t.Context()); err != nil {
		t.Fatal(err)
	}
	logs := captureLog(t)
	rt.clock = func() time.Time { return now }
	rt.pass(t.Context())
	rt.pass(t.Context())
	if s := logs.String(); strings.Count(s, "provider limit evidence expired") != 1 || !strings.Contains(s, "stream") || strings.Contains(s, "private-") || strings.Contains(s, "generate") {
		t.Fatalf("invalid expiry warning %s", s)
	}
	now = good.ExpiresAt.Add(-7 * 24 * time.Hour)
	rt.pass(t.Context())
	rt.pass(t.Context())
	if s := logs.String(); strings.Count(s, "provider limit evidence expires soon") != 1 || !strings.Contains(s, "generate") {
		t.Fatalf("missing renewal warning %s", s)
	}
	now = good.ExpiresAt
	rt.pass(t.Context())
	if s := logs.String(); strings.Count(s, "provider limit evidence expired") != 2 {
		t.Fatalf("expiry transition missing %s", s)
	}
	for _, bad := range []func(*providerLimitEvidence){func(e *providerLimitEvidence) { e.ExpiresAt = e.IssuedAt }, func(e *providerLimitEvidence) { e.InputCeiling = 0 }, func(e *providerLimitEvidence) { e.IssuedAt = now.Add(time.Hour); e.ExpiresAt = now.Add(2 * time.Hour) }} {
		malformed := expired
		bad(&malformed)
		if _, err = newDeclaredProviderLimits([]providerLimitEvidence{malformed}, now); err == nil {
			t.Fatal("accepted malformed evidence")
		}
	}
}

// On a busy tenant the figures differ in every scan. They are in the metrics; the
// log says once an hour that the state lasts.
func TestUnknownAttemptsAreLoggedOnceAnHour(t *testing.T) {
	logs := captureLog(t)
	clock := time.Date(2026, 11, 9, 14, 0, 0, 0, time.UTC)
	fake := &scriptedRecovery{}
	m := scriptedRuntime(fake, &clock)
	scan := func(attempts, unreadable int) {
		t.Helper()
		oldest := clock.Add(-2 * time.Hour)
		found := unknownSummary(clock, attempts, &oldest)
		found.Unreadable = unreadable
		fake.attempts(scriptedPage{report: quotaplex.RecoveryReport{Done: true, Unknown: found}})
		m.pass(t.Context())
		if !m.workers[0].completedAt.Equal(clock) {
			t.Fatal("stopped publishing metrics")
		}
	}
	lines := func(want int, why string) {
		t.Helper()
		if got := strings.Count(logs.String(), "still hold budget"); got != want {
			t.Fatalf("%s: %d warnings, want %d: %s", why, got, want, logs)
		}
	}
	for n := range 12 {
		scan(n+1, 0)
		clock = clock.Add(5 * time.Second)
	}
	lines(1, "a minute with more attempts and another oldest one in every pass")
	clock = clock.Add(time.Hour)
	scan(12, 0)
	lines(2, "an hour later")
	scan(12, 1)
	lines(3, "a record that cannot be read")
	scan(0, 0)
	scan(1, 0)
	lines(4, "a new occurrence")
}

func TestProviderOverrunFallbackRequiresIndependentEvidence(t *testing.T) {
	now := time.Now().UTC()
	e := sampleProviderLimit(now)
	e.OverrunFallback = &providerOverrunFallback{InputCeiling: 125, CombinedOutputCeiling: 40, SourceRef: "full-limit"}
	e.CombinedTokenBounds = true
	a, err := newDeclaredProviderLimits([]providerLimitEvidence{e}, now)
	if err != nil {
		t.Fatal(err)
	}
	req := api.QuotaBoundsRequest{TenantID: e.TenantID, BindingID: e.BindingID, Model: e.Model, RequestedOutput: 2, At: now, Target: quotaplex.Target{Provider: e.Provider, ModelVersion: e.ModelVersion, BillingAccount: e.BillingAccount, Region: e.Region}}
	b := api.QuotaBinding{ID: e.BindingID, TenantID: e.TenantID, Model: e.Model, ModelVersion: e.ModelVersion, Provider: e.Provider, BillingAccount: e.BillingAccount, Region: e.Region}
	if !a.CoversBinding(b, now) || a.CoversBinding(b, e.ExpiresAt) {
		t.Fatal("simulation used stale proof or blocked a valid pin")
	}
	for _, target := range [][2]string{{"other", e.Region}, {e.BillingAccount, "other"}, {"", e.Region}, {e.BillingAccount, ""}} {
		b.BillingAccount, b.Region = target[0], target[1]
		if a.CoversBinding(b, now) {
			t.Fatalf("simulation accepted mismatched provider evidence for %q", target)
		}
	}
	e.OverrunFallback.InputCeiling = 1
	p, err := a.Bounds(t.Context(), req)
	if err != nil || p.FallbackInput != 125 || p.FallbackOutput != 40 || !p.CombinedTokenBounds || p.NativeBounds["output_tokens"] != 2 {
		t.Fatal(p, err)
	}
	for _, invalid := range []providerOverrunFallback{{1, 20, "independent"}, {110, 5, "independent"}, {110, 21, ""}, {110, 21, e.SourceRef}} {
		e.OverrunFallback = &invalid
		if _, err := newDeclaredProviderLimits([]providerLimitEvidence{e}, now); err == nil {
			t.Fatal("invalid fallback accepted", invalid)
		}
	}
}
