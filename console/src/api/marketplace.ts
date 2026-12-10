import { queryParams } from '@aiplex/sdk/transport'
import { authenticatedRequest } from './client'
import type { CostTotal } from './usage'
import type { Tone } from '../components/StatusBadge'

// Marketplace catalog and usage analytics (pkg/marketplace, internal/api/marketplace.go).
// Missing or nil trust scores, sample counts, and costs stay undefined/null ("unknown"),
// never coerced to 0 or $0.00.

export type MarketplacePlane = 'model' | 'tool' | 'skill' | 'agent' | 'memory'
export type MarketplaceVisibility = 'private' | 'tenant' | 'shared'
export type TrustTier = 'quarantined' | 'unverified' | 'provisional' | 'trusted' | 'verified'

export interface MarketplaceOwner {
  principal_id?: string
  group?: string
  agent_id?: string
}

export interface MarketplaceCatalogEntry {
  id: string
  plane: MarketplacePlane | string
  resource_kind: string
  name: string
  description?: string
  latest_version?: string
  latest_digest?: string
  owner: MarketplaceOwner
  visibility: MarketplaceVisibility | string
  tags?: Record<string, string>
  trust_tier: TrustTier | string
  trust_score?: number | null
  sample_count?: number | null
  distinct_principals?: number | null
  distinct_workforce_users?: number | null
  distinct_groups?: number | null
  capabilities?: string[] | null
}

export interface MarketplaceCatalogPage {
  entries: MarketplaceCatalogEntry[]
  total: number
  limit: number
  offset: number
}

export interface MarketplaceCatalogQuery {
  plane?: MarketplacePlane | ''
  q?: string
  tag?: string
  min_trust_tier?: TrustTier | ''
  visibility?: MarketplaceVisibility | ''
  include_unadmitted?: boolean
  limit?: number
  offset?: number
}

export interface SkillActivationAnalytics {
  reported_activations: number
  corroborated_activations: number
  corroborated_traces: number
  corroborated_principals: number
  trigger_explicit: number
  trigger_proactive: number
  trigger_nested: number
  trigger_unknown: number
  corroborated_explicit: number
  corroborated_proactive: number
  corroborated_nested: number
  corroborated_trigger_unknown: number
  plugin_installed_count?: number
  plugin_loaded_count?: number
  redacted_count?: number
  managed_llm_records?: number
  managed_tokens?: Record<string, number>
  managed_tokens_unknown?: Record<string, number>
  managed_cache_hit_ratio?: number | null
  managed_uncached_input_tokens?: number | null
  managed_cost?: CostTotal[] | null
  managed_unknown_cost_records?: number
}

export interface MarketplaceAnalyticsRow {
  plane: MarketplacePlane | string
  resource_kind: string
  resource_id: string
  version?: string
  digest?: string
  invocations: number
  ok_count: number
  error_count: number
  denied_count: number
  reported_count?: number | null
  reported_unique_principals?: number | null
  success_rate?: number | null
  unique_principals: number
  unique_groups: number
  latency_p50_ms?: number | null
  latency_p95_ms?: number | null
  currency?: string
  total_cost_minor?: string | null
  known_cost_minor?: string | null
  cost?: CostTotal[] | null
  unknown_cost_count: number
  activations?: SkillActivationAnalytics | null
}

export interface MarketplaceVersionDelta {
  asset_id: string
  plane: MarketplacePlane | string
  from_version: string
  from_digest: string
  to_version: string
  to_digest: string
  from_success_rate?: number | null
  to_success_rate?: number | null
  success_rate_delta?: number | null
  from_p95_ms?: number | null
  to_p95_ms?: number | null
  notes?: string
}

export interface MarketplaceAnalyticsReport {
  rows: MarketplaceAnalyticsRow[]
  deltas: MarketplaceVersionDelta[]
  truncated: boolean
}

export interface MarketplaceAnalyticsQuery {
  plane?: MarketplacePlane | ''
  resource_id?: string
  since?: string
  until?: string
  include_reported?: boolean
  limit?: number
}

export async function listMarketplaceCatalog(query: MarketplaceCatalogQuery = {}): Promise<MarketplaceCatalogPage> {
  const params = queryParams({
    plane: query.plane || undefined,
    q: query.q?.trim() || undefined,
    tag: query.tag?.trim() || undefined,
    min_trust_tier: query.min_trust_tier || undefined,
    visibility: query.visibility || undefined,
    include_unadmitted: query.include_unadmitted ? 'true' : undefined,
    limit: query.limit,
    offset: query.offset,
  })
  const qs = params.toString()
  const raw = await authenticatedRequest<Partial<MarketplaceCatalogPage> | null>(
    `/api/v1/marketplace${qs ? `?${qs}` : ''}`,
  )
  return {
    entries: Array.isArray(raw?.entries) ? raw.entries : [],
    total: typeof raw?.total === 'number' ? raw.total : 0,
    limit: typeof raw?.limit === 'number' ? raw.limit : (query.limit ?? 50),
    offset: typeof raw?.offset === 'number' ? raw.offset : (query.offset ?? 0),
  }
}

export async function getMarketplaceAnalytics(query: MarketplaceAnalyticsQuery = {}): Promise<MarketplaceAnalyticsReport> {
  const params = queryParams({
    plane: query.plane || undefined,
    resource_id: query.resource_id?.trim() || undefined,
    since: query.since?.trim() || undefined,
    until: query.until?.trim() || undefined,
    include_reported: query.include_reported ? 'true' : undefined,
    limit: query.limit,
  })
  const qs = params.toString()
  const raw = await authenticatedRequest<Partial<MarketplaceAnalyticsReport> | null>(
    `/api/v1/marketplace/analytics${qs ? `?${qs}` : ''}`,
  )
  return {
    rows: Array.isArray(raw?.rows) ? raw.rows : [],
    deltas: Array.isArray(raw?.deltas) ? raw.deltas : [],
    truncated: Boolean(raw?.truncated),
  }
}

export function trustTierTone(tier: string | undefined): Tone {
  switch (tier) {
    case 'verified':
    case 'trusted':
      return 'ok'
    case 'provisional':
      return 'warning'
    case 'quarantined':
      return 'denied'
    default:
      return 'unknown'
  }
}

export function policyPostureSummary(entry: MarketplaceCatalogEntry, includeUnadmitted: boolean): { label: string; tone: Tone; detail: string } {
  if (entry.trust_tier === 'quarantined') {
    return {
      label: 'quarantined',
      tone: 'denied',
      detail: 'Blocked by trust quarantine; excluded from standard catalog queries unless an operator includes unadmitted entries.',
    }
  }
  if (includeUnadmitted) {
    return {
      label: 'operator view',
      tone: 'warning',
      detail: 'Fetched with include_unadmitted enabled; use Explain policy to evaluate effective access rules for a caller.',
    }
  }
  return {
    label: 'admitted',
    tone: 'ok',
    detail: 'Admitted to your caller context under active sharing and tenant access policies.',
  }
}
