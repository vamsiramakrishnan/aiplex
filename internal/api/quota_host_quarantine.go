package api

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/rs/zerolog/log"
	"github.com/vamsiramakrishnan/aiplex/pkg/accounting"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

const quotaBindingQuarantineKind = "quota-binding-quarantine"

type quotaBindingQuarantine struct {
	BindingID, PolicyDigest, ConfigurationDigest, ObservedModelVersion string
	Reason                                                             string
	At                                                                 time.Time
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
		log.Warn().Str("tenant", binding.TenantID).Str("binding", binding.ID).Str("state", state).Str("reason", reason).
			Str("action", "Verify provider evidence and activate corrected limits in a new policy revision.").Msg("quota binding exposure changed")
	}
	return err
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
	if err := value.engine.Ready(ctx); err != nil {
		return false, err
	}
	fallback := false
	err := h.store.View(ctx, tenant, func(tx quotaplex.Tx) error {
		fallback = false
		key := h.quarantineKey(tenant, bindingID)
		if err := tx.Prefetch([]quotaplex.Key{{Kind: quotaHostConfigurationKind, ID: "active"}, {Kind: quotaBindingQuarantineKind, ID: key}}); err != nil {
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
