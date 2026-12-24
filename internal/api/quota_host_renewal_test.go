package api

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

type scopedTestLimits struct {
	*quotaHostTestBounds
	global  string
	tenants map[string]string
}

func (a scopedTestLimits) ConfigurationDigest() string                    { return a.global }
func (a scopedTestLimits) TenantConfigurationDigest(tenant string) string { return a.tenants[tenant] }

func TestQuotaHostProviderRenewalFencesOnlyChangedTenant(t *testing.T) {
	for _, test := range []struct {
		name                 string
		legacy, secondStrict bool
	}{
		{"fresh", false, true}, {"upgrade", true, true}, {"request-only-neighbor", true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			now := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
			store := quotaplex.NewMemoryStore()
			cfg := quotaHostTestConfig(now)
			neighbor := quotaHostTestConfig(now)
			neighbor.Tenants[0].Policy.TenantID = "neighbor"
			neighbor.Bindings[0].TenantID = "neighbor"
			cfg.Tenants = append(cfg.Tenants, neighbor.Tenants[0])
			cfg.Bindings = append(cfg.Bindings, neighbor.Bindings[0])
			for i := range cfg.Bindings {
				if i == 1 && !test.secondStrict {
					continue
				}
				cfg.Bindings[i].Profile = quotaProfileGemini
				for _, meter := range []string{"uncached_input_tokens", "cached_tokens", "output_tokens", "thought_tokens"} {
					cfg.Tenants[i].Policy.Meters[meter] = quotaplex.Meter{ID: meter, Unit: "tokens"}
					cfg.Bindings[i].Meters[meter] = meter
				}
			}
			start := func(authority TrustedBoundsAuthority) (*QuotaHost, error) {
				return NewQuotaHost(ctx, cfg, store, func() time.Time { return now }, nil, authority)
			}
			base := &quotaHostTestBounds{input: 100, expiry: now.Add(time.Hour)}
			limits := scopedTestLimits{base, base.ConfigurationDigest(), map[string]string{
				"tenant": strings.Repeat("a", 64), "neighbor": strings.Repeat("b", 64),
			}}
			var initial TrustedBoundsAuthority = limits
			if test.legacy {
				initial = base // Old binaries pin only the deployment-wide digest.
			}
			first, err := start(initial)
			if err != nil {
				t.Fatal(err)
			}
			b := cfg.Bindings[1]
			if err := first.quarantineBinding(ctx, b, b.ModelVersion, "model_version_mismatch"); err != nil {
				t.Fatal(err)
			}
			if test.legacy {
				changed := limits
				changed.global = strings.Repeat("e", 64)
				if _, err := start(changed); !errors.Is(err, quotaplex.ErrConflict) {
					t.Fatalf("adopted unverified legacy manifest: %v", err)
				}
			}
			cfg.Tenants[1].Activate = false
			upgraded, err := start(limits)
			if err != nil {
				t.Fatal("unchanged restart", err)
			}
			if err := first.Ready(ctx); err != nil {
				t.Fatal("upgrade invalidated old replica", err)
			}
			limits.global, limits.tenants["tenant"] = strings.Repeat("c", 64), strings.Repeat("d", 64)
			if _, err := start(limits); !errors.Is(err, quotaplex.ErrConflict) {
				t.Fatalf("renewed without revision: %v", err)
			}
			cfg.Tenants[0].Policy.Revision++
			cfg.Tenants[0].ExpectedDigest = strings.Repeat("0", 64)
			if _, err := start(limits); !errors.Is(err, quotaplex.ErrPolicyDigestConflict) {
				t.Fatalf("stale CAS accepted: %v", err)
			}
			cfg.Tenants[0].ExpectedDigest = upgraded.tenants["tenant"].policy.Reference().Digest
			for range 2 {
				h, err := start(limits)
				if err != nil {
					t.Fatalf("renewal failed to isolate tenants: %v", err)
				}
				if err := h.Ready(ctx); err != nil {
					t.Fatal(err)
				}
				if _, err := h.bindingFallback(ctx, b.TenantID, b.ID); err == nil || h.quarantineKey(b.TenantID, b.ID) != first.quarantineKey(b.TenantID, b.ID) {
					t.Fatal("renewal reopened unrelated quarantine")
				}
			}
			if upgraded.assertActive(ctx, "tenant") == nil || upgraded.assertActive(ctx, "neighbor") != nil {
				t.Fatal("stale replica must be fenced only on changed tenant")
			}
			if test.secondStrict {
				limits.tenants["neighbor"] = strings.Repeat("e", 64)
				if _, err := start(limits); !errors.Is(err, quotaplex.ErrConflict) {
					t.Fatalf("same-revision neighbor evidence changed: %v", err)
				}
			}
		})
	}
}
