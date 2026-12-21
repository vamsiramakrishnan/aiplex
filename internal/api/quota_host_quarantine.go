package api

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/rs/zerolog/log"
	"github.com/vamsiramakrishnan/aiplex/pkg/accounting"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
)

const quotaBindingQuarantineKind = "quota-binding-quarantine"

type quotaBindingQuarantine struct {
	BindingID, PolicyDigest, ConfigurationDigest, ObservedModelVersion string
	Reason                                                             string
	At                                                                 time.Time
}

// ActiveBindingQuarantine summarizes a currently active quarantine or
// fallback-to-full-provider-limits state for operator diagnostics.
type ActiveBindingQuarantine struct {
	BindingID            string    `json:"binding_id"`
	State                string    `json:"state"`
	Reason               string    `json:"reason"`
	ObservedModelVersion string    `json:"observed_model_version,omitempty"`
	At                   time.Time `json:"at"`
}

func (h *QuotaHost) quarantineKey(tenant, bindingID string) string {
	key, _ := quotaDigest([]string{h.tenants[tenant].policy.Reference().Digest, h.configurationDigests[tenant], bindingID})
	return key
}

func (h *QuotaHost) quarantineBinding(ctx context.Context, binding QuotaBinding, modelVersion, reason string) error {
	key := h.quarantineKey(binding.TenantID, binding.ID)
	value := quotaBindingQuarantine{BindingID: binding.ID, PolicyDigest: h.tenants[binding.TenantID].policy.Reference().Digest, ConfigurationDigest: h.configurationDigests[binding.TenantID], ObservedModelVersion: modelVersion, Reason: reason, At: h.clock().UTC()}
	changed := false
	err := h.store.Update(ctx, binding.TenantID, func(tx quotaplex.Tx) error {
		changed = false
		var old quotaBindingQuarantine
		if err := tx.Get(quotaBindingQuarantineKind, key, &old); err == nil {
			// A terminal violation on any in-flight stream always wins over a
			// concurrent or delayed observation covered by the wider attestation.
			if old.Reason != accounting.RequireFallback || reason == accounting.RequireFallback {
				return nil
			}
			changed = true
			return tx.Put(quotaBindingQuarantineKind, key, value)
		} else if !errors.Is(err, quotaplex.ErrNotFound) {
			return err
		}
		changed = true
		return tx.Create(quotaBindingQuarantineKind, key, value)
	})
	if err == nil && changed {
		state := "quarantined"
		if reason == accounting.RequireFallback {
			state = "using_full_provider_limits"
		}
		telemetry.Metrics().RecordQuotaBindingExposureChange(ctx, state, reason)
		EmitQuotaBindingExposureAlert(h.alertSink, binding.TenantID, binding.ID, state, reason)
		log.Warn().Str("tenant", binding.TenantID).Str("binding", binding.ID).Str("state", state).Str("reason", reason).
			Str("action", "Verify provider evidence and activate corrected limits in a new policy revision.").Msg("quota binding exposure changed")
	}
	return err
}

// ListActiveQuarantines returns active quarantined or fallback bindings for
// tenant under the current active policy and host configuration digest.
func (h *QuotaHost) ListActiveQuarantines(ctx context.Context, tenant string) ([]ActiveBindingQuarantine, error) {
	if h == nil || h.store == nil {
		return nil, nil
	}
	value, ok := h.tenants[tenant]
	if !ok {
		return nil, nil
	}
	policyDigest := value.policy.Reference().Digest
	cfgDigest := h.configurationDigests[tenant]
	seen := map[string]struct{}{}
	var keys []quotaplex.Key
	for coord, b := range h.bindings {
		if coord.tenant != tenant {
			continue
		}
		if _, dup := seen[b.ID]; dup {
			continue
		}
		seen[b.ID] = struct{}{}
		keys = append(keys, quotaplex.Key{Kind: quotaBindingQuarantineKind, ID: h.quarantineKey(tenant, b.ID)})
	}
	if len(keys) == 0 {
		return nil, nil
	}
	var out []ActiveBindingQuarantine
	err := h.store.View(ctx, tenant, func(tx quotaplex.Tx) error {
		if err := tx.Prefetch(keys); err != nil {
			return err
		}
		for _, k := range keys {
			var q quotaBindingQuarantine
			if err := tx.Get(k.Kind, k.ID, &q); errors.Is(err, quotaplex.ErrNotFound) {
				continue
			} else if err != nil {
				return err
			}
			if q.PolicyDigest != policyDigest || q.ConfigurationDigest != cfgDigest {
				continue
			}
			state := "quarantined"
			if q.Reason == accounting.RequireFallback {
				state = "using_full_provider_limits"
			}
			out = append(out, ActiveBindingQuarantine{
				BindingID:            q.BindingID,
				State:                state,
				Reason:               q.Reason,
				ObservedModelVersion: q.ObservedModelVersion,
				At:                   q.At,
			})
		}
		return nil
	})
	return out, err
}

func (h *QuotaHost) assertBindingActive(ctx context.Context, tenant, bindingID string) error {
	_, err := h.bindingFallback(ctx, tenant, bindingID)
	return err
}

// Read the active generation and its exposure mode together, both at
// admission and before dispatch. Never grant a timed reprieve.
func (h *QuotaHost) bindingFallback(ctx context.Context, tenant, bindingID string) (bool, error) {
	value, ok := h.tenants[tenant]
	if !ok {
		return false, fmt.Errorf("quota tenant unavailable")
	}
	fallback := false
	err := h.store.View(ctx, tenant, func(tx quotaplex.Tx) error {
		fallback = false
		key := h.quarantineKey(tenant, bindingID)
		if err := tx.Prefetch([]quotaplex.Key{
			value.engine.ReadyKey(),
			{Kind: quotaHostConfigurationKind, ID: "active"},
			{Kind: quotaBindingQuarantineKind, ID: key},
		}); err != nil {
			return err
		}
		if err := value.engine.CheckReadyTx(tx); err != nil {
			return err
		}
		var head quotaHostConfiguration
		if err := tx.Get(quotaHostConfigurationKind, "active", &head); err != nil {
			return err
		}
		if head.Policy != value.policy.Reference() || head.ConfigurationDigest != h.configurationDigests[tenant] {
			return quotaplex.ErrConflict
		}
		var quarantine quotaBindingQuarantine
		if err := tx.Get(quotaBindingQuarantineKind, key, &quarantine); errors.Is(err, quotaplex.ErrNotFound) {
			return nil
		} else if err != nil {
			return err
		}
		if quarantine.Reason == accounting.RequireFallback && quarantine.BindingID == bindingID && quarantine.ConfigurationDigest == head.ConfigurationDigest && quarantine.PolicyDigest == head.Policy.Digest {
			fallback = true
			return nil
		}
		return fmt.Errorf("quota binding generation is quarantined")
	})
	return fallback, err
}
