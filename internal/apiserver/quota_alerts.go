package apiserver

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// limitExpiryWarning is how long before its end provider limit evidence counts
// as expiring in logs, metrics, diagnostics and alerts.
const limitExpiryWarning = 7 * 24 * time.Hour

// expiryState is "expired", "expiring", or empty for evidence that is valid for
// longer than limitExpiryWarning.
func (e providerLimitEvidence) expiryState(now time.Time) string {
	switch {
	case !now.Before(e.ExpiresAt):
		return "expired"
	case e.ExpiresAt.Sub(now) <= limitExpiryWarning:
		return "expiring"
	}
	return ""
}

// byExpiry returns the tenant's evidence, the first to expire first.
func (l *declaredProviderLimits) byExpiry(tenant string) []providerLimitEvidence {
	if l == nil {
		return nil
	}
	var out []providerLimitEvidence
	for _, e := range l.entries {
		if e.TenantID == tenant {
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b providerLimitEvidence) int {
		return cmp.Or(a.ExpiresAt.Compare(b.ExpiresAt), strings.Compare(a.BindingID, b.BindingID))
	})
	return out
}

// startQuotaAlerts sends the quota states that last until an operator acts.
// Every replica can read them again, so they are delivered as standing
// conditions: once per webhook for all replicas together.
func startQuotaAlerts(m *quotaRuntime, dispatcher *alerts.Dispatcher, store resources.Store, s *server) {
	if m == nil || dispatcher == nil {
		return
	}
	tenants := map[string]bool{}
	for i := range m.workers {
		tenants[m.workers[i].tenant] = true
	}
	if m.limits != nil { // evidence may name a tenant that has no quota host
		for key := range m.limits.entries {
			tenants[key.tenant] = true
		}
	}
	conditions := alerts.StartConditions(alerts.ConditionConfig{
		Dispatcher: dispatcher,
		Store:      store,
		Tenants:    slices.Sorted(maps.Keys(tenants)),
		Types:      []string{alerts.EventProviderLimitExpiry, alerts.EventQuotaBindingExposure, alerts.EventUnknownExposure},
		Read:       m.alertConditions,
		Changed:    m.conditionChanged,
	})
	s.finish = append(s.finish, func(context.Context) { conditions.Close() })
}

// alertConditions returns the tenant's quota states that deserve an alert now.
func (m *quotaRuntime) alertConditions(ctx context.Context, tenant string) ([]alerts.Condition, error) {
	var out []alerts.Condition
	now := m.now()
	for _, e := range m.limits.byExpiry(tenant) {
		if state := e.expiryState(now); state != "" {
			out = append(out, api.ProviderLimitExpiryCondition(tenant, e.BindingID, state, e.ExpiresAt))
		}
	}
	if unknown, _, _ := m.recoveryFigures(tenant); unknown != nil && m.quotaUnknownAging(unknown) {
		out = append(out, api.UnknownExposureCondition(tenant, *unknown, m.warnAfter))
	}
	quarantines, err := m.host.ListActiveQuarantines(ctx, tenant)
	for _, q := range quarantines {
		out = append(out, api.BindingExposureCondition(tenant, q))
	}
	return out, err
}
