package sqlstore

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

const quotaTable = "quota_records"

// quotaDecisions selects the quota records that say what is allowed: the
// activated policies with their host configuration, the bindings quarantined
// after an overrun, and the allocations of the organization. They mean the
// same without the counters. Without them an API refuses to start, or
// refuses every call of a tenant that draws from the organization.
const quotaDecisions = `(tenant_id = '__org_quota__' OR kind IN ('policy', 'policy-head', 'price-book', 'lineage', 'quota-host-config', 'quota-binding-quarantine', 'org-enrollment', 'org-local'))`

// notConfiguredQuota is what scope config leaves of the quota records. Loans
// and schedulers are decisions too, but each is half a counter.
var notConfiguredQuota = []MigrateExclusion{
	{What: "quota_records of counters, attempts and MCP tasks", Reason: "not configuration. Every budget and allocation starts its current window at zero. Use --scope all"},
	{What: "quota_records of loans", Reason: "a loan moves allowance between two counters. Grant it again with aiplex quota loan-grant"},
	{What: "quota_records of schedulers", Reason: "their queues hold calls of the source. The first start creates them. Remove scheduling[].expected_digest from the quota file for it"},
}

// targetQuotaKept reports the quota decisions that ownQuotaConfiguration kept
// out of a copy.
var targetQuotaKept = MigrateExclusion{
	What:   "quota_records of policies and allocations",
	Reason: "the target has an active quota configuration of its own and keeps its decisions. Set allocations there with aiplex quota organization set",
}

// ownQuotaConfiguration reports whether a quota policy or host configuration
// is active in the target that is not active in the source. An API starts only
// on the one that its quota file names, so the target's has to stay.
func ownQuotaConfiguration(ctx context.Context, snap querier, dst *Store, view querier) (bool, error) {
	ok, err := dst.hasTable(ctx, view, quotaTable)
	if err != nil || !ok {
		return false, err
	}
	target, err := quotaHeads(ctx, view)
	if err != nil {
		return false, err
	}
	source, err := quotaHeads(ctx, snap)
	if err != nil {
		return false, err
	}
	for head := range target {
		if !source[head] {
			return true, nil
		}
	}
	return false, nil
}

// quotaHead is what a quota file decides about the active record of a tenant.
// The time of the activation is not part of it.
type quotaHead struct {
	tenant, kind        string
	quotaplex.PolicyRef                     // a policy-head is only the reference
	Policy              quotaplex.PolicyRef `json:"policy"`
	Configuration       string              `json:"configuration_digest"`
	TenantConfiguration string              `json:"tenant_configuration_digest"`
}

// quotaHeads reads what is active. A handover keeps the policies that it replaced in a
// second policy-head, which says nothing about the active one.
func quotaHeads(ctx context.Context, q querier) (map[quotaHead]bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT tenant_id, kind, value_json FROM quota_records WHERE kind IN ('policy-head', 'quota-host-config') AND id = 'active'`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	heads := map[quotaHead]bool{}
	for rows.Next() {
		var head quotaHead
		var raw []byte
		if err := rows.Scan(&head.tenant, &head.kind, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &head); err != nil {
			return nil, fmt.Errorf("%s of tenant %s: %w", head.kind, head.tenant, err)
		}
		heads[head] = true
	}
	return heads, rows.Err()
}
