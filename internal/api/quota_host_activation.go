package api

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

const quotaHostConfigurationKind = "quota-host-config"
const quotaDigestHint = "review GET /api/v1/quota/policy with aiplex:quota:read and set expected_digest to active.digest"

type quotaHostConfiguration struct {
	Policy              quotaplex.PolicyRef `json:"policy"`
	ConfigurationDigest string              `json:"configuration_digest"`
	ConfiguredAt        time.Time           `json:"configured_at"`
	// Only legacy heads whose deployment-wide digest differs from the
	// tenant pin need this field. ConfigurationDigest remains the generation
	// used to fence old replicas and locate existing quarantine records.
	TenantConfigurationDigest string `json:"tenant_configuration_digest,omitempty"`
}

func (c quotaHostConfiguration) sameGeneration(other quotaHostConfiguration) bool {
	return c.Policy == other.Policy && c.ConfigurationDigest == other.ConfigurationDigest && c.TenantConfigurationDigest == other.TenantConfigurationDigest
}

// A legacy head may adopt a tenant pin only after verifying the exact old
// configuration. Once recorded, the scoped digest is authoritative.
func (c quotaHostConfiguration) matchesManifest(scoped, legacy string) bool {
	if c.TenantConfigurationDigest != "" {
		return c.TenantConfigurationDigest == scoped
	}
	return c.ConfigurationDigest == scoped || c.ConfigurationDigest == legacy
}

func quotaCanonicalDigest(value string) bool {
	data, err := hex.DecodeString(value)
	return err == nil && len(data) == 32 && hex.EncodeToString(data) == value
}

func (h *QuotaHost) hostDigests(tenant QuotaTenantConfig, authorityDigest string, needsBounds bool) (scoped, legacy string, err error) {
	id := tenant.Policy.TenantID
	bindings := []QuotaBinding{}
	for _, binding := range h.bindings {
		if binding.TenantID == id {
			bindings = append(bindings, binding)
		}
	}
	sort.Slice(bindings, func(i, j int) bool { return bindings[i].ID < bindings[j].ID })
	membershipAuthority := ""
	if h.membership != nil {
		membershipAuthority = h.membership.ConfigurationDigest()
	}
	admissionController := ""
	if h.admission != nil {
		admissionController = h.admission.ConfigurationDigest()
	}
	manifest := struct {
		Bindings            []QuotaBinding
		MembershipAge       time.Duration
		BoundsAuthority     string
		MembershipAuthority string           `json:",omitempty"`
		AdmissionController string           `json:",omitempty"`
		BusinessAICode      *BAICSpendPolicy `json:",omitempty"`
	}{bindings, h.maxMembershipAge, authorityDigest, membershipAuthority, admissionController, tenant.BusinessAICode}

	legacy, err = quotaDigest(manifest)
	if err != nil {
		return "", "", err
	}
	// Embedded authorities without a tenant-specific proof keep their
	// deployment-wide pin. A request-only tenant consumes no provider limits.
	if a, ok := h.bounds.(interface{ TenantConfigurationDigest(string) string }); ok {
		manifest.BoundsAuthority = ""
		if needsBounds {
			manifest.BoundsAuthority = a.TenantConfigurationDigest(id)
			if !quotaCanonicalDigest(manifest.BoundsAuthority) {
				return "", "", fmt.Errorf("trusted token bound authority tenant digest is invalid")
			}
		}
	}
	if manifest.BoundsAuthority == authorityDigest {
		return legacy, legacy, nil
	}
	scoped, err = quotaDigest(manifest)
	return scoped, legacy, err
}

func (h *QuotaHost) configureHeads(ctx context.Context, cfg QuotaHostConfig) error {
	authorityDigest := ""
	needsBounds := map[string]bool{}
	for _, binding := range h.bindings {
		if quotaStrictProfile(binding.Profile) && binding.Profile != quotaProfileLiveAllowance {
			needsBounds[binding.TenantID] = true
		}
	}
	if len(needsBounds) > 0 {
		authority, ok := h.bounds.(interface{ ConfigurationDigest() string })
		if !ok {
			return fmt.Errorf("trusted token bound authority requires an immutable configuration digest")
		}
		authorityDigest = authority.ConfigurationDigest()
		if !quotaCanonicalDigest(authorityDigest) {
			return fmt.Errorf("trusted token bound authority configuration digest is invalid")
		}
	}
	previous := map[string]*quotaHostConfiguration{}
	for _, tenant := range cfg.Tenants {
		id := tenant.Policy.TenantID
		digest, legacy, err := h.hostDigests(tenant, authorityDigest, needsBounds[id])
		if err != nil {
			return err
		}
		h.configurationDigests[id] = digest
		reference := h.tenants[id].policy.Reference()
		err = h.store.View(ctx, id, func(tx quotaplex.Tx) error {
			var head quotaHostConfiguration
			err := tx.Get(quotaHostConfigurationKind, "active", &head)
			if errors.Is(err, quotaplex.ErrNotFound) {
				if !tenant.Activate {
					return fmt.Errorf("explicit quota host activation is required")
				}
				previous[id] = nil
				return nil
			}
			if err != nil {
				return err
			}
			if !quotaCanonicalDigest(head.ConfigurationDigest) || (head.TenantConfigurationDigest != "" && !quotaCanonicalDigest(head.TenantConfigurationDigest)) || head.Policy.ID == "" || head.Policy.Revision == 0 || !quotaCanonicalDigest(head.Policy.Digest) {
				return fmt.Errorf("persisted quota host head is invalid")
			}
			if head.Policy == reference {
				if !head.matchesManifest(digest, legacy) {
					return fmt.Errorf("quota binding changes require a new policy revision: %w", quotaplex.ErrConflict)
				}
			} else if !tenant.Activate || head.Policy.ID != reference.ID || reference.Revision <= head.Policy.Revision {
				return fmt.Errorf("quota host activation requires activate=true, the existing policy ID and a higher revision: %w", quotaplex.ErrConflict)
			} else if head.Policy.Digest != tenant.ExpectedDigest {
				return fmt.Errorf("%s: %w", quotaDigestHint, quotaplex.ErrPolicyDigestConflict)
			}
			previous[id] = &head
			return nil
		})
		if err != nil {
			return err
		}
	}
	for _, tenant := range cfg.Tenants {
		id := tenant.Policy.TenantID
		value := h.tenants[id]
		var err error
		if tenant.Activate {
			err = value.engine.Activate(ctx, tenant.ExpectedDigest)
		} else {
			err = value.engine.Ready(ctx)
		}
		if err != nil {
			return err
		}
		wanted := quotaHostConfiguration{Policy: value.policy.Reference(), ConfigurationDigest: h.configurationDigests[id], ConfiguredAt: h.clock().UTC()}
		old := previous[id]
		if old != nil && old.Policy == wanted.Policy && old.ConfigurationDigest != wanted.ConfigurationDigest {
			wanted.TenantConfigurationDigest = wanted.ConfigurationDigest
			wanted.ConfigurationDigest = old.ConfigurationDigest
			wanted.ConfiguredAt = old.ConfiguredAt
			h.configurationDigests[id] = old.ConfigurationDigest
		}
		if wanted.ConfiguredAt.IsZero() {
			return fmt.Errorf("quota host clock is invalid")
		}
		err = h.store.Update(ctx, id, func(tx quotaplex.Tx) error {
			var current quotaHostConfiguration
			err := tx.Get(quotaHostConfigurationKind, "active", &current)
			if err == nil && current.sameGeneration(wanted) {
				return nil
			}
			if old == nil {
				if !errors.Is(err, quotaplex.ErrNotFound) {
					if err != nil {
						return err
					}
					return quotaplex.ErrConflict
				}
				return tx.Create(quotaHostConfigurationKind, "active", wanted)
			}
			if err != nil {
				return err
			}
			if !current.sameGeneration(*old) {
				return quotaplex.ErrConflict
			}
			return tx.Put(quotaHostConfigurationKind, "active", wanted)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (h *QuotaHost) assertActive(ctx context.Context, tenant string) error {
	value, ok := h.tenants[tenant]
	if !ok {
		return fmt.Errorf("quota tenant is unavailable")
	}
	if err := value.engine.Ready(ctx); err != nil {
		return err
	}
	return h.store.View(ctx, tenant, func(tx quotaplex.Tx) error { return h.checkGeneration(tx, tenant, value) })
}

// checkGeneration checks that the bindings of this replica are the active ones, or that
// their policy is being handed over. A policy revision has only one set of bindings, so
// the handover of the policy covers them.
func (h *QuotaHost) checkGeneration(tx quotaplex.Tx, tenant string, value quotaTenant) error {
	var head quotaHostConfiguration
	if err := tx.Get(quotaHostConfigurationKind, "active", &head); err != nil {
		return err
	}
	if head.Policy == value.policy.Reference() && head.ConfigurationDigest == h.configurationDigests[tenant] {
		return nil
	}
	if ok, err := value.engine.HandingOver(tx); err != nil || ok {
		return err
	}
	return fmt.Errorf("quota host binding revision changed: %w", quotaplex.ErrConflict)
}
