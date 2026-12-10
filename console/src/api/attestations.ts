import { encodeResourceId, queryParams, type Revision } from '@aiplex/sdk/transport'
import { authenticatedRequest } from './client'

// Signed workspace snapshot attestations (pkg/attestation, internal/api/attestations.go).
const base = '/api/v1/attestations'

export interface WorkspaceSnapshot {
  before_tree_hash?: string
  after_tree_hash?: string
  diff_digest?: string
  snapshot_id?: string
  parent_snapshot_id?: string
  changed_files?: number | null
  added_files?: number | null
  modified_files?: number | null
  deleted_files?: number | null
}

export interface SandboxPosture {
  runtime: string
  isolation_level: string
  network_policy: string
  seccomp_enforced?: boolean | null
  read_only_base?: boolean | null
}

export interface WorkspaceAttestation {
  id: string
  tenant_id: string
  run_id?: string
  request_id?: string
  access_point_id?: string
  canonical_uri?: string
  principal_id?: string
  actor_id?: string
  workspace: WorkspaceSnapshot
  sandbox: SandboxPosture
  runner_key_id?: string
  runner_public_key_pem?: string
  runner_signature?: string
  signature_status: 'verified' | 'unverified' | 'invalid' | string
  attestation_hash: string
  created_at: string
  revision: Revision
}

export interface AttestationListFilter {
  run_id?: string
  request_id?: string
  actor_id?: string
  principal_id?: string
  limit?: number
}

export async function listAttestations(filter: AttestationListFilter = {}): Promise<WorkspaceAttestation[]> {
  const qs = queryParams({
    run_id: filter.run_id?.trim() || undefined,
    request_id: filter.request_id?.trim() || undefined,
    actor_id: filter.actor_id?.trim() || undefined,
    principal_id: filter.principal_id?.trim() || undefined,
    limit: filter.limit,
  })
  const res = await authenticatedRequest<{ attestations: WorkspaceAttestation[] | null }>(`${base}${qs}`)
  return Array.isArray(res.attestations) ? res.attestations : []
}

export const getAttestation = (id: string) =>
  authenticatedRequest<WorkspaceAttestation>(`${base}/${encodeResourceId(id)}`)
