import { encodeResourceId, queryParams, revisionHeader, stringifyJSON } from '@aiplex/sdk/transport'
import { authenticatedRequest } from './client'

// Shared Skills (/api/v1/skills*), Shared Agents (/api/v1/a2a/shared*), and Trust/Quarantine.
// Contract: internal/api/skills_shared.go, internal/api/agents_shared.go, pkg/trust/trust.go.

export interface SharingOwner {
  principal_id?: string
  group?: string
  agent_id?: string
}

export interface SharedAssetVersionMeta {
  version: string
  digest: string
  created_at?: string
  notes?: string
  provenance?: {
    source?: string
    forked_from_id?: string
    forked_from_version?: string
    forked_from_digest?: string
  }
}

export interface SharedSkill {
  id: string
  tenant_id?: string
  revision: number
  name: string
  description?: string
  visibility: string
  owner?: SharingOwner
  latest_version?: string
  latest_digest?: string
  tags?: Record<string, string>
  versions?: SharedAssetVersionMeta[]
  trust?: TrustSummary
}

export interface SharedAgent {
  id: string
  tenant_id?: string
  revision: number
  name?: string
  description?: string
  visibility: string
  owner?: SharingOwner
  latest_version?: string
  latest_digest?: string
  tags?: Record<string, string>
  versions?: SharedAssetVersionMeta[]
  trust?: TrustSummary
  spec?: {
    name?: string
    description?: string
    model?: string
    access_point_id?: string
    delegate_connection_id?: string
  }
}

export interface TrustSummary {
  tier: string
  digest?: string
  attested: boolean
  attested_by?: string
  quarantined: boolean
  quarantine_reason?: string
  total_managed_uses?: number
  deduplicated_uses?: number
  self_uses?: number
  distinct_principals?: number
  distinct_non_owner_principals?: number
  distinct_workforce_users?: number
  distinct_groups?: number | null
  errors?: number
  denied?: number
  consecutive_errors?: number
  success_rate?: number | null
  wilson_lower_bound?: number | null
  trust_score?: number | null
  positive_feedback_principals?: number
  negative_feedback_principals?: number
  reported_uses_advisory?: number
  prior_lineage_uses?: number
}

export interface TrustGovernanceInput {
  version?: string
  digest?: string
  notes?: string
  reason?: string
  all_versions?: boolean
  expectedRevision?: number
}

export interface GovernanceResult {
  trust?: TrustSummary
  attestation?: Record<string, unknown>
  quarantine?: Record<string, unknown>
}

export type SharedPlane = 'skill' | 'agent'

function assetBase(plane: SharedPlane): string {
  return plane === 'skill' ? '/api/v1/skills' : '/api/v1/a2a/shared'
}

export async function listSharedSkills(options: { q?: string; min_trust_tier?: string; include_unadmitted?: boolean } = {}): Promise<SharedSkill[]> {
  const params = queryParams({
    q: options.q?.trim() || undefined,
    min_trust_tier: options.min_trust_tier || undefined,
    include_unadmitted: options.include_unadmitted ? 'true' : undefined,
  })
  const qs = params.toString()
  const raw = await authenticatedRequest<SharedSkill[] | { shared_skills?: SharedSkill[]; skills?: SharedSkill[] } | null>(
    `/api/v1/skills${qs ? `?${qs}` : ''}`,
  )
  if (Array.isArray(raw)) return raw
  if (raw && Array.isArray(raw.shared_skills)) return raw.shared_skills
  if (raw && Array.isArray(raw.skills)) return raw.skills
  return []
}

export async function listSharedAgents(options: { q?: string; min_trust_tier?: string; include_unadmitted?: boolean } = {}): Promise<SharedAgent[]> {
  const params = queryParams({
    q: options.q?.trim() || undefined,
    min_trust_tier: options.min_trust_tier || undefined,
    include_unadmitted: options.include_unadmitted ? 'true' : undefined,
  })
  const qs = params.toString()
  const raw = await authenticatedRequest<SharedAgent[] | { shared_agents?: SharedAgent[] } | null>(
    `/api/v1/a2a/shared${qs ? `?${qs}` : ''}`,
  )
  if (Array.isArray(raw)) return raw
  if (raw && Array.isArray(raw.shared_agents)) return raw.shared_agents
  return []
}

export function getSharedAssetTrust(plane: SharedPlane, id: string, q?: { version?: string; digest?: string }): Promise<TrustSummary> {
  const params = queryParams({ version: q?.version, digest: q?.digest })
  const qs = params.toString()
  return authenticatedRequest<TrustSummary>(`${assetBase(plane)}/${encodeResourceId(id)}/trust${qs ? `?${qs}` : ''}`)
}

export function attestSharedAsset(plane: SharedPlane, id: string, input: TrustGovernanceInput = {}): Promise<GovernanceResult> {
  const { expectedRevision, ...body } = input
  return authenticatedRequest<GovernanceResult>(`${assetBase(plane)}/${encodeResourceId(id)}/attest`, {
    method: 'POST',
    body: stringifyJSON(body),
    ...(expectedRevision !== undefined ? { headers: { 'If-Match': revisionHeader(expectedRevision, false, true) } } : {}),
  })
}

export function revokeSharedAssetAttestation(plane: SharedPlane, id: string, q?: { version?: string; digest?: string }): Promise<GovernanceResult | TrustSummary> {
  const params = queryParams({ version: q?.version, digest: q?.digest })
  const qs = params.toString()
  return authenticatedRequest<GovernanceResult | TrustSummary>(`${assetBase(plane)}/${encodeResourceId(id)}/attest${qs ? `?${qs}` : ''}`, {
    method: 'DELETE',
  })
}

export function quarantineSharedAsset(plane: SharedPlane, id: string, input: TrustGovernanceInput = {}): Promise<GovernanceResult> {
  const { expectedRevision, ...body } = input
  return authenticatedRequest<GovernanceResult>(`${assetBase(plane)}/${encodeResourceId(id)}/quarantine`, {
    method: 'POST',
    body: stringifyJSON(body),
    ...(expectedRevision !== undefined ? { headers: { 'If-Match': revisionHeader(expectedRevision, false, true) } } : {}),
  })
}

export function clearSharedAssetQuarantine(plane: SharedPlane, id: string, input: TrustGovernanceInput = {}): Promise<GovernanceResult> {
  const { expectedRevision, ...body } = input
  return authenticatedRequest<GovernanceResult>(`${assetBase(plane)}/${encodeResourceId(id)}/quarantine`, {
    method: 'DELETE',
    body: stringifyJSON(body),
    ...(expectedRevision !== undefined ? { headers: { 'If-Match': revisionHeader(expectedRevision, false, true) } } : {}),
  })
}
