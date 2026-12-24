import { assertCanonicalSpecification } from '@aiplex/sdk'
import type { BudgetWire } from '@aiplex/sdk/wire'
import { encodeResourceId, revisionHeader, stringifyJSON } from '@aiplex/sdk/transport'
import { authenticatedRequest } from './client'

// Budgets: team and project limits above per-caller quota, enforced by QuotaPlex.
// Shapes mirror pkg/budgets (the specification), internal/api/budgets.go (the
// status and preview answers) and sdk/aiplex/budgets.go. The server holds at most 128 budgets per tenant (pkg/budgets/budgets.go:34),
// and the page asks for one status per listed budget. Operators read; admins write.
const base = '/api/v1/budgets'

export interface GroupRef { source: string; id: string }

export type BudgetWindow = NonNullable<BudgetWire['window']> & {
  anchor?: string
  [extra: string]: unknown
}
export type BudgetMembers = NonNullable<BudgetWire['members']> & {
  providers?: string[] | null
  surfaces?: string[] | null
  models?: string[] | null
  model_prefixes?: string[] | null
  [extra: string]: unknown
}
/** The form keeps its legacy single-window row API; all server wire fields are retained. */
export type BudgetSpec = Omit<BudgetWire, 'limit' | 'window' | 'members'> & {
  limit: NonNullable<BudgetWire['limit']> & { [extra: string]: unknown }
  window: BudgetWindow
  members?: BudgetMembers | null
  metering_basis?: 'net' | 'gross' | (string & {})
  [extra: string]: unknown
}

export interface BudgetRecord {
  id: string
  tenant_id?: string
  kind?: string
  /** Absent means unknown. Never treated as 0: a write needs a revision the server sent. */
  revision?: number
  spec: BudgetSpec
}

export interface BudgetWindowStatus {
  id: string
  limit?: string
  spent?: string
  reserved?: string
  remaining?: string
  over_limit?: boolean
  window?: { start?: string; end?: string }
}

export interface BudgetStatus {
  id: string
  display_name?: string
  parent?: string
  unit?: string
  currency?: string
  limit?: string
  spent?: string
  reserved?: string
  remaining?: string
  over_limit?: boolean
  window?: { start?: string; end?: string }
  windows?: BudgetWindowStatus[] | null
  partition?: string
  scope_key?: string
  override_group?: string
  precedence?: number
  include_tool_calls?: boolean
  include_agent_calls?: boolean
  include_skill_calls?: boolean
  /** Cost budgets only, operators only. Absent is unknown, 0 is a real zero. */
  unknown_cost_requests?: number
  /** Operators only. Requests in `spent` that ended without a complete usage report and were settled with an estimate. */
  estimated_requests?: number
  on_unknown_cost?: string
  thresholds?: number[] | null
  threshold_events?: { percent: number; at?: string; consumed?: string }[] | null
  children?: { id: string; display_name?: string; unit?: string; currency?: string; limit?: string; spent?: string; reserved?: string; remaining?: string }[] | null
  /** Empty: nobody has spent. Absent: not known, or not asked for. */
  top_spenders?: { principal_id: string; display?: string; requests?: number; unknown_cost_records?: number; tokens?: Record<string, number> | null; cost?: { currency?: string; basis?: string; amount?: string; amount_decimal?: string; records?: number }[] | null }[] | null
  notes?: string[] | null
}

export interface PreviewSubject { principal?: string; groups?: GroupRef[]; actor_groups?: GroupRef[]; agent?: string; client?: string }
export interface BudgetPreviewRequest {
  subject: PreviewSubject
  access_point?: string
  plane?: string
  provider?: string
  surface?: string
  model?: string
  draft?: BudgetSpec
}
export type PreviewRequest = BudgetPreviewRequest

export interface BudgetPreviewResolvedWindow {
  window_id?: string
  window_start: string
  window_end: string
  unit: string
  currency?: string
  limit: string
}

export interface BudgetPreviewDraw {
  id: string
  display_name?: string
  parent?: string
  direct?: boolean
  reasons?: string[] | null
  via_child?: string
  unit?: string
  currency?: string
  limit?: string
  window?: BudgetSpec['window']
  windows?: { id: string; limit: BudgetSpec['limit']; window: BudgetSpec['window'] }[] | null
  window_start?: string | null
  window_end?: string | null
  resolved_windows?: BudgetPreviewResolvedWindow[] | null
  partition?: string
  override_group?: string
  counter_scope?: string
  precedence?: number
  draft?: boolean
  include_tool_calls?: boolean
  include_agent_calls?: boolean
  include_skill_calls?: boolean
}
export type PreviewDraw = BudgetPreviewDraw

export interface BudgetPreviewSuperseded {
  id: string
  display_name?: string
  override_group: string
  precedence: number
  winner_id: string
  winner_precedence: number
  reasons?: string[] | null
}

export interface BudgetPreviewConflict {
  override_group: string
  precedence: number
  budget_ids: string[] | null
  message: string
}

export interface BudgetPreviewOverrideGroup {
  override_group: string
  winner_id?: string
  winner_precedence?: number
  superseded?: BudgetPreviewSuperseded[] | null
  conflict?: BudgetPreviewConflict | null
}

export interface BudgetPreview {
  hypothetical?: boolean
  plane?: string
  access_point?: string
  project?: string
  surface?: string
  draws?: BudgetPreviewDraw[] | null
  skipped?: { id: string; reason: string }[] | null
  superseded?: BudgetPreviewSuperseded[] | null
  override_groups?: BudgetPreviewOverrideGroup[] | null
  conflicts?: BudgetPreviewConflict[] | null
  draft?: { valid: boolean; field?: string; error?: string }
  notes?: string[] | null
}

export const PLANES = ['llmplex', 'mcplex', 'a2aplex'] as const

const ifMatch = (revision: number, deletion = false) => ({ 'If-Match': revisionHeader(revision, deletion) })
const path = (id: string) => `${base}/${encodeResourceId(id)}`

export async function listBudgets(): Promise<BudgetRecord[]> {
  const rows = await authenticatedRequest<BudgetRecord[] | null>(base)
  if (rows == null) return []
  if (!Array.isArray(rows) || rows.some((r) => !r || typeof r.id !== 'string' || !r.spec || typeof r.spec !== 'object')) throw new Error('Invalid budget list response')
  for (const record of rows) assertCanonicalSpecification('Budget', record.spec)
  return rows
}

export async function getBudget(id: string, tenantId?: string): Promise<BudgetRecord> {
  const record = await authenticatedRequest<BudgetRecord>(path(id))
  if (record?.id !== id || record.spec?.id !== id || (record.tenant_id && record.tenant_id !== tenantId)) {
    throw new Error('Unexpected budget or tenant in response')
  }
  assertCanonicalSpecification('Budget', record.spec)
  return record
}

/**
 * Reads a budget's counters. The server sums top spenders from the usage ledger only when an administrator asks for
 * them, and that takes longer the more calls the window holds.
 */
export async function getBudgetStatus(id: string, options?: { topSpenders?: boolean }): Promise<BudgetStatus> {
  const s = await authenticatedRequest<BudgetStatus>(`${path(id)}/status${options?.topSpenders ? '?include_top_spenders=true' : ''}`)
  if (!s || typeof s !== 'object') throw new Error('Invalid budget status response')
  return s
}

/** Create (expectedRevision 0) or replace (the revision the page read). The server refuses a stale one with REVISION_CONFLICT. */
export const putBudget = (spec: BudgetSpec, expectedRevision: number) => {
  assertCanonicalSpecification('Budget', spec)
  return authenticatedRequest<BudgetRecord>(path(spec.id), { method: 'PUT', headers: ifMatch(expectedRevision), body: stringifyJSON(spec) })
}

export const deleteBudget = (id: string, revision: number) =>
  authenticatedRequest<void>(path(id), { method: 'DELETE', headers: ifMatch(revision, true) })

export const previewBudgets = (req: BudgetPreviewRequest) => {
  if (req.draft) assertCanonicalSpecification('Budget', req.draft)
  const surface = typeof req.surface === 'string' ? req.surface.trim() : ''
  const payload: BudgetPreviewRequest = { ...req }
  if (surface) payload.surface = surface
  else delete payload.surface
  return authenticatedRequest<BudgetPreview>(`${base}/preview`, { method: 'POST', body: stringifyJSON(payload) })
}

// ── adjustments & top-ups (per-principal / per-actor partitioned budgets) ──

export type AdjustmentTargetKind = 'budget' | 'override_group'
export type AdjustmentMode = 'top_up' | 'override_limit'

export interface AdjustmentEntry {
  id: string
  mode: AdjustmentMode
  unit: string
  currency?: string
  amount: string
  window_id?: string
  model?: string
  window_start?: string
  expires_at?: string
  reason?: string
  granted_by?: string
  created_at?: string
}

export interface BudgetAdjustment {
  id: string
  target_kind: AdjustmentTargetKind
  target_id: string
  scope_key: string
  principal_id?: string
  entries: AdjustmentEntry[]
}

export interface BudgetAdjustmentRecord {
  id: string
  tenant_id?: string
  kind?: string
  revision: number
  spec?: BudgetAdjustment
  adjustment?: BudgetAdjustment
}

export interface BudgetTopUpRequest {
  scope_key: string
  entry_id?: string
  amount: string
  unit?: string
  currency?: string
  model?: string
  window_id?: string
  window_start?: string
  expires_at?: string
  expires_in_seconds?: number
  reason?: string
}

export function normalizeAdjustmentRecord(raw: BudgetAdjustmentRecord): BudgetAdjustmentRecord & { spec: BudgetAdjustment } {
  const spec = raw?.adjustment ?? raw?.spec
  if (!spec || !raw.id || spec.id !== raw.id || !Number.isSafeInteger(raw.revision) || raw.revision <= 0 ||
    typeof spec.scope_key !== 'string' || !spec.scope_key.trim() || !Array.isArray(spec.entries) ||
    spec.entries.some(e => !e || typeof e.id !== 'string' || !e.id || !['top_up', 'override_limit'].includes(e.mode) ||
      typeof e.amount !== 'string' || typeof e.unit !== 'string') ||
    new Set(spec.entries.map(e => e.id)).size !== spec.entries.length) {
    throw new Error('Invalid budget adjustment record or revision')
  }
  return { ...raw, spec, adjustment: spec }
}

function adjustmentList(rows: BudgetAdjustmentRecord[] | null, kind: AdjustmentTargetKind, id: string) {
  if (!Array.isArray(rows)) throw new Error('Invalid budget adjustment list')
  const records = rows.map(normalizeAdjustmentRecord)
  if (records.some(r => r.spec.target_kind !== kind || r.spec.target_id !== id) ||
    new Set(records.map(r => r.spec.scope_key)).size !== records.length ||
    new Set(records.map(r => r.id)).size !== records.length) {
    throw new Error('Unexpected or duplicate budget adjustment')
  }
  return records
}

export async function canonicalAdjustmentId(targetKind: AdjustmentTargetKind, targetId: string, scopeKey: string): Promise<string> {
  const digestBuf = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(scopeKey))
  const digestHex = Array.from(new Uint8Array(digestBuf), (b) => b.toString(16).padStart(2, '0')).join('')
  return `${targetKind}:${targetId}/${digestHex}`
}

export function encodeAdjustmentPathSegment(adjId: string): string {
  return adjId.split('/').map((part) => encodeURIComponent(part)).join('/')
}

export async function listBudgetAdjustments(budgetId: string, scopeKey?: string): Promise<(BudgetAdjustmentRecord & { spec: BudgetAdjustment })[]> {
  const qs = scopeKey?.trim() ? `?${new URLSearchParams({ scope_key: scopeKey.trim() })}` : ''
  const rows = await authenticatedRequest<BudgetAdjustmentRecord[] | null>(`${path(budgetId)}/adjustments${qs}`)
  return adjustmentList(rows, 'budget', budgetId)
}

export async function putBudgetAdjustment(budgetId: string, adjustment: BudgetAdjustment, revision: number): Promise<BudgetAdjustmentRecord & { spec: BudgetAdjustment }> {
  const rec = await authenticatedRequest<BudgetAdjustmentRecord>(`${path(budgetId)}/adjustments`, {
    method: 'PUT',
    headers: ifMatch(revision),
    body: stringifyJSON(adjustment),
  })
  return normalizeAdjustmentRecord(rec)
}

export const deleteBudgetAdjustment = (budgetId: string, adjId: string, revision: number) =>
  authenticatedRequest<void>(`${path(budgetId)}/adjustments/${encodeAdjustmentPathSegment(adjId)}`, {
    method: 'DELETE',
    headers: ifMatch(revision, true),
  })

export async function createBudgetTopUp(budgetId: string, req: BudgetTopUpRequest, revision?: number): Promise<BudgetAdjustmentRecord & { spec: BudgetAdjustment }> {
  const rec = await authenticatedRequest<BudgetAdjustmentRecord>(`${path(budgetId)}/top-ups`, {
    method: 'POST',
    ...(revision !== undefined ? { headers: ifMatch(revision) } : {}),
    body: stringifyJSON(req),
  })
  return normalizeAdjustmentRecord(rec)
}

export async function listOverrideGroupAdjustments(group: string, scopeKey?: string): Promise<(BudgetAdjustmentRecord & { spec: BudgetAdjustment })[]> {
  const qs = scopeKey?.trim() ? `?${new URLSearchParams({ scope_key: scopeKey.trim() })}` : ''
  const rows = await authenticatedRequest<BudgetAdjustmentRecord[] | null>(`${base}/override-groups/${encodeResourceId(group)}/adjustments${qs}`)
  return adjustmentList(rows, 'override_group', group)
}

export async function putOverrideGroupAdjustment(group: string, adjustment: BudgetAdjustment, revision: number): Promise<BudgetAdjustmentRecord & { spec: BudgetAdjustment }> {
  const rec = await authenticatedRequest<BudgetAdjustmentRecord>(`${base}/override-groups/${encodeResourceId(group)}/adjustments`, {
    method: 'PUT',
    headers: ifMatch(revision),
    body: stringifyJSON(adjustment),
  })
  return normalizeAdjustmentRecord(rec)
}

export const deleteOverrideGroupAdjustment = (group: string, adjId: string, revision: number) =>
  authenticatedRequest<void>(`${base}/override-groups/${encodeResourceId(group)}/adjustments/${encodeAdjustmentPathSegment(adjId)}`, {
    method: 'DELETE',
    headers: ifMatch(revision, true),
  })

export async function createOverrideGroupTopUp(group: string, req: BudgetTopUpRequest, revision?: number): Promise<BudgetAdjustmentRecord & { spec: BudgetAdjustment }> {
  const rec = await authenticatedRequest<BudgetAdjustmentRecord>(`${base}/override-groups/${encodeResourceId(group)}/top-ups`, {
    method: 'POST',
    ...(revision !== undefined ? { headers: ifMatch(revision) } : {}),
    body: stringifyJSON(req),
  })
  return normalizeAdjustmentRecord(rec)
}

export function errorStatus(error: unknown): number | undefined {
  const s = (error as { status?: unknown } | null)?.status
  return typeof s === 'number' ? s : undefined
}
export function errorCode(error: unknown): string | undefined {
  const c = (error as { code?: unknown } | null)?.code
  return typeof c === 'string' ? c : undefined
}
/** Budgets are enforced by QuotaPlex; without it the API answers 409 QUOTAPLEX_REQUIRED. */
export const isQuotaplexRequired = (error: unknown) => errorStatus(error) === 409 && errorCode(error) === 'QUOTAPLEX_REQUIRED'
/**
 * Re-export SDK-backed optimistic concurrency predicates (@aiplex/sdk/transport):
 * handles both 409 REVISION_CONFLICT / 412 revision conflicts and 428 REVISION_REQUIRED / PRECONDITION_REQUIRED.
 */
export { isRevisionConflict, isRevisionRequired } from './errors'
/** The field a rejected specification names, when the server said which. */
export function invalidField(error: unknown): string | undefined {
  const d = (error as { details?: unknown } | null)?.details as { field?: unknown } | undefined
  return d && typeof d.field === 'string' ? d.field : undefined
}
