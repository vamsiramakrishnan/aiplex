import { encodeResourceId, queryParams, stringifyJSON, type Revision } from '@aiplex/sdk/transport'
import { authenticatedRequest } from './client'

// Just-in-time step-up approvals (pkg/elevation, internal/api/elevations.go).
const base = '/api/v1/approvals'

export type ApprovalStatus = 'pending' | 'approved' | 'denied' | 'expired' | 'consumed' | 'revoked'

export interface ApproverRequirement {
  policy_id?: string
  rule_id?: string
  approver_roles?: string[]
  approver_groups?: string[]
}

export interface ApprovalRequest {
  id: string
  tenant_id: string
  canonical_uri: string
  plane: string
  resource_id?: string
  action?: string
  args_digest?: string
  principal_id?: string
  actor_id?: string
  access_point_id?: string
  policy_id?: string
  rule_id?: string
  policy_context_hash?: string
  approver_roles?: string[]
  approver_groups?: string[]
  approver_requirements?: ApproverRequirement[]
  require_justification?: boolean
  justification?: string
  status: ApprovalStatus | string
  created_at?: string
  expires_at?: string
  grant_ttl_seconds?: number
  grant_expires_at?: string
  max_uses: number
  use_count: number
  decided_by?: string
  decided_at?: string
  decision_reason?: string
  request_id?: string
  revision?: Revision
}

export interface ApprovalListFilter {
  status?: ApprovalStatus | ''
  principal_id?: string
  plane?: string
  limit?: number
}

export interface ApprovalDecisionInput {
  reason?: string
}

export async function listApprovals(filter: ApprovalListFilter = {}): Promise<ApprovalRequest[]> {
  const qs = queryParams({
    status: filter.status || undefined,
    principal_id: filter.principal_id?.trim() || undefined,
    plane: filter.plane || undefined,
    limit: filter.limit,
  })
  const res = await authenticatedRequest<{ approvals: ApprovalRequest[] | null }>(`${base}${qs}`)
  return Array.isArray(res.approvals) ? res.approvals : []
}

export const getApproval = (id: string) =>
  authenticatedRequest<ApprovalRequest>(`${base}/${encodeResourceId(id)}`)

export const approveRequest = (id: string, input: ApprovalDecisionInput = {}) =>
  authenticatedRequest<ApprovalRequest>(`${base}/${encodeResourceId(id)}/approve`, {
    method: 'POST',
    body: stringifyJSON({ reason: input.reason?.trim() || undefined }),
  })

export const denyRequest = (id: string, input: ApprovalDecisionInput = {}) =>
  authenticatedRequest<ApprovalRequest>(`${base}/${encodeResourceId(id)}/deny`, {
    method: 'POST',
    body: stringifyJSON({ reason: input.reason?.trim() || undefined }),
  })

export const revokeApproval = (id: string, input: ApprovalDecisionInput = {}) =>
  authenticatedRequest<ApprovalRequest>(`${base}/${encodeResourceId(id)}/revoke`, {
    method: 'POST',
    body: stringifyJSON({ reason: input.reason?.trim() || undefined }),
  })
