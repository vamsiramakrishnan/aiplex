import { queryParams, stringifyJSON } from '@aiplex/sdk/transport'
import { authenticatedRequest } from './client'
import {
  parseUsageJSON,
  type Bucket,
  type Count,
  type SummaryGroup,
  type UsageCompleteness,
} from './usage'

// Self-service developer budgets, usage, and top-up requests (internal/api/me.go).

const base = '/api/v1/me'

export type TierCategory = '1p_pool' | '1p_payg' | '3p_payg' | 'shared' | 'unknown' | (string & {})

export interface MeActiveTopUp {
  id: string
  amount: string
  unit: string
  currency?: string
  window_id?: string
  model?: string
  expires_at?: string
  reason?: string
  granted_by?: string
  created_at?: string
}

export interface MeBudgetWindow {
  id?: string
  limit?: string | null
  spent?: string | null
  held?: string | null
  unknown_held?: string | null
  unknown_attempts?: number
  /** Requests in `spent` that ended without a complete usage report and were settled with an estimate. */
  estimated_requests?: number
  remaining?: string | null
  over_limit?: boolean
  window_start?: string
  window_end?: string
}

export interface MeBudget {
  id: string
  display_name?: string
  tier_category: TierCategory
  partition?: string
  scope_key?: string
  override_group?: string
  unit: string
  currency?: string
  counters: 'available' | 'unavailable' | (string & {})
  limit?: string | null
  spent?: string | null
  held?: string | null
  unknown_held?: string | null
  unknown_attempts?: number
  /** Requests in `spent` that ended without a complete usage report and were settled with an estimate. */
  estimated_requests?: number
  remaining?: string | null
  over_limit?: boolean
  window_id?: string
  window_start?: string
  window_end?: string
  windows?: MeBudgetWindow[]
  active_top_ups?: MeActiveTopUp[]
  can_request_top_up: boolean
}

export interface MeBudgetCategoryRollup {
  tier_category: TierCategory
  unit: string
  currency?: string
  budget_count: number
  limit?: string | null
  spent?: string | null
  held?: string | null
  remaining?: string | null
  has_unknown: boolean
}

export interface TopUpSurveyQuestion {
  key: string
  prompt: string
  required?: boolean
  allowed_values?: string[]
}

export interface MeBudgetsResponse {
  principal_id: string
  principal_display?: string
  as_of: string
  budgets: MeBudget[]
  summary: MeBudgetCategoryRollup[]
  survey_questions?: TopUpSurveyQuestion[]
  top_up_url?: string
  /** Set when `unknown_held` and `unknown_attempts` are lower bounds. */
  unknown_incomplete?: boolean
}

export interface MeUsageFilter {
  principal_id?: string
  since?: string
  until?: string
  bucket?: Bucket
  model_id?: string
  provider?: string
  billing_tier?: string
  workflow_loop?: string
  source?: string
  merge_sources?: boolean | string
}

export interface MeUsageResponse {
  principal_id: string
  principal_display?: string
  bucket: string
  since?: string
  until?: string
  by_model: SummaryGroup[]
  by_billing_tier: SummaryGroup[]
  by_workflow_loop: SummaryGroup[]
  by_window: SummaryGroup[]
  totals: SummaryGroup
  completeness?: UsageCompleteness | string
  records_scanned: Count
  truncated: boolean
}

export type TopUpStatus = 'pending' | 'approving' | 'approved' | 'rejected' | 'expired' | 'canceled'

export interface TopUpReceipt {
  key_id?: string
  payload_sha256?: string
  signature?: string
  signed: boolean
  recorded_at: string
}

export interface TopUpRequest {
  id: string
  tenant_id: string
  budget_id: string
  override_group?: string
  scope_key: string
  principal_id: string
  principal_display?: string
  window_id?: string
  window_start?: string
  window_end?: string
  unit: string
  currency?: string
  requested_amount: string
  approved_amount?: string
  justification: string
  survey_responses?: Record<string, string>
  approver_groups?: string[]
  approver_roles?: string[]
  status: TopUpStatus | (string & {})
  pending_decision?: string
  created_at: string
  updated_at: string
  expires_at: string
  decided_by?: string
  decided_at?: string
  approver_note?: string
  adjustment_id?: string
  adjustment_entry_id?: string
  receipt?: TopUpReceipt
  revision?: number
}

export interface TopUpRequestList {
  top_up_requests: TopUpRequest[] | null
}

export interface CreateTopUpRequestBody {
  budget_id: string
  window_id?: string
  requested_amount: string
  justification: string
  survey_responses?: Record<string, string>
}

export interface MeTopUpListFilter {
  status?: TopUpStatus | ''
  budget_id?: string
  limit?: number
}

function buildPath(path: string, filter: Record<string, unknown> = {}): string {
  const qs = queryParams(filter).toString()
  return qs ? `${path}?${qs}` : path
}

export async function getMeBudgets(principalId?: string): Promise<MeBudgetsResponse> {
  const path = buildPath(`${base}/budgets`, { principal_id: principalId?.trim() || undefined })
  const res = await authenticatedRequest<MeBudgetsResponse>(path)
  return {
    ...res,
    budgets: Array.isArray(res.budgets) ? res.budgets : [],
    summary: Array.isArray(res.summary) ? res.summary : [],
    survey_questions: Array.isArray(res.survey_questions) ? res.survey_questions : undefined,
  }
}

export async function getMeUsage(filter: MeUsageFilter = {}): Promise<MeUsageResponse> {
  const path = buildPath(`${base}/usage`, {
    principal_id: filter.principal_id?.trim() || undefined,
    since: filter.since || undefined,
    until: filter.until || undefined,
    bucket: filter.bucket || undefined,
    model_id: filter.model_id?.trim() || undefined,
    provider: filter.provider?.trim() || undefined,
    billing_tier: filter.billing_tier || undefined,
    workflow_loop: filter.workflow_loop || undefined,
    source: filter.source || undefined,
    merge_sources: filter.merge_sources !== undefined && filter.merge_sources !== '' ? String(filter.merge_sources) : undefined,
  })
  const res = await authenticatedRequest<MeUsageResponse>(
    path,
    undefined,
    async (response) => parseUsageJSON(await response.text()) as MeUsageResponse,
  )
  return {
    ...res,
    by_model: Array.isArray(res.by_model) ? res.by_model : [],
    by_billing_tier: Array.isArray(res.by_billing_tier) ? res.by_billing_tier : [],
    by_workflow_loop: Array.isArray(res.by_workflow_loop) ? res.by_workflow_loop : [],
    by_window: Array.isArray(res.by_window) ? res.by_window : [],
  }
}

export async function listMeTopUpRequests(filter: MeTopUpListFilter = {}): Promise<TopUpRequest[]> {
  const path = buildPath(`${base}/top-up-requests`, {
    status: filter.status || undefined,
    budget_id: filter.budget_id?.trim() || undefined,
    limit: filter.limit,
  })
  const res = await authenticatedRequest<TopUpRequestList>(path)
  return Array.isArray(res.top_up_requests) ? res.top_up_requests : []
}

export function createMeTopUpRequest(body: CreateTopUpRequestBody): Promise<TopUpRequest> {
  const payload: CreateTopUpRequestBody = {
    budget_id: body.budget_id.trim(),
    requested_amount: body.requested_amount.trim(),
    justification: body.justification.trim(),
    ...(body.window_id?.trim() ? { window_id: body.window_id.trim() } : {}),
    ...(body.survey_responses && Object.keys(body.survey_responses).length > 0 ? { survey_responses: body.survey_responses } : {}),
  }
  return authenticatedRequest<TopUpRequest>(`${base}/top-up-requests`, {
    method: 'POST',
    body: stringifyJSON(payload),
  })
}
