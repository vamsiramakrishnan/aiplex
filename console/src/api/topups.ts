import { encodeResourceId, queryParams, stringifyJSON } from '@aiplex/sdk/transport'
import { authenticatedRequest } from './client'
import type { TopUpReceipt, TopUpRequest, TopUpRequestList, TopUpStatus } from './me'

export type { TopUpReceipt, TopUpRequest, TopUpRequestList, TopUpStatus }

// Approver / admin quota top-up request queue (internal/api/topup_requests.go).
const base = '/api/v1/top-up-requests'

export interface TopUpListFilter {
  status?: TopUpStatus | ''
  principal_id?: string
  budget_id?: string
  limit?: number
}

export interface DecideTopUpRequestBody {
  decision: 'approve' | 'reject'
  approved_amount?: string
  note?: string
}

export async function listTopUpRequests(filter: TopUpListFilter = {}): Promise<TopUpRequest[]> {
  const qs = queryParams({
    status: filter.status || undefined,
    principal_id: filter.principal_id?.trim() || undefined,
    budget_id: filter.budget_id?.trim() || undefined,
    limit: filter.limit,
  }).toString()
  const res = await authenticatedRequest<TopUpRequestList>(qs ? `${base}?${qs}` : base)
  return Array.isArray(res.top_up_requests) ? res.top_up_requests : []
}

export function getTopUpRequest(id: string): Promise<TopUpRequest> {
  return authenticatedRequest<TopUpRequest>(`${base}/${encodeResourceId(id)}`)
}

export function decideTopUpRequest(id: string, body: DecideTopUpRequestBody): Promise<TopUpRequest> {
  const payload: DecideTopUpRequestBody = {
    decision: body.decision,
    ...(body.decision === 'approve' && body.approved_amount?.trim() ? { approved_amount: body.approved_amount.trim() } : {}),
    ...(body.note?.trim() ? { note: body.note.trim() } : {}),
  }
  return authenticatedRequest<TopUpRequest>(`${base}/${encodeResourceId(id)}/decide`, {
    method: 'POST',
    body: stringifyJSON(payload),
  })
}
