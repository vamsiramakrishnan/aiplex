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

export type BudgetMembers = NonNullable<BudgetWire['members']> & { [extra: string]: unknown }
/** The form keeps its legacy single-window row API; all server wire fields are retained. */
export type BudgetSpec = Omit<BudgetWire, 'limit' | 'window' | 'members'> & {
  limit: NonNullable<BudgetWire['limit']> & { [extra: string]: unknown }
  window: NonNullable<BudgetWire['window']> & { [extra: string]: unknown }
  members?: BudgetMembers | null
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
  include_tool_calls?: boolean
  /** Cost budgets only, operators only. Absent is unknown, 0 is a real zero. */
  unknown_cost_requests?: number
  on_unknown_cost?: string
  thresholds?: number[] | null
  threshold_events?: { percent: number; at?: string; consumed?: string }[] | null
  children?: { id: string; display_name?: string; unit?: string; currency?: string; limit?: string; spent?: string; reserved?: string; remaining?: string }[] | null
  top_spenders?: { principal_id: string; display?: string; requests?: number; unknown_cost_records?: number; tokens?: Record<string, number> | null; cost?: { currency?: string; basis?: string; amount?: string; amount_decimal?: string; records?: number }[] | null }[] | null
  notes?: string[] | null
}

export interface PreviewSubject { principal?: string; groups?: GroupRef[]; agent?: string; client?: string }
export interface PreviewRequest { subject: PreviewSubject; access_point?: string; plane?: string; draft?: BudgetSpec }
export interface PreviewDraw {
  id: string; display_name?: string; parent?: string; direct?: boolean; reasons?: string[] | null; via_child?: string
  unit?: string; currency?: string; limit?: string; window?: BudgetSpec['window']; draft?: boolean; include_tool_calls?: boolean
}
export interface BudgetPreview {
  hypothetical?: boolean
  plane?: string
  access_point?: string
  project?: string
  draws?: PreviewDraw[] | null
  skipped?: { id: string; reason: string }[] | null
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

export async function getBudgetStatus(id: string): Promise<BudgetStatus> {
  const s = await authenticatedRequest<BudgetStatus>(`${path(id)}/status`)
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

export const previewBudgets = (req: PreviewRequest) => {
  if (req.draft) assertCanonicalSpecification('Budget', req.draft)
  return authenticatedRequest<BudgetPreview>(`${base}/preview`, { method: 'POST', body: stringifyJSON(req) })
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
 * What the budget handlers send for a stale If-Match, on PUT and on DELETE alike: 409 REVISION_CONFLICT
 * (internal/api/budgets.go budgetStoreError, line 65). They never send 412; a missing revision on delete is 428 REVISION_REQUIRED.
 */
export const isRevisionConflict = (error: unknown) => errorStatus(error) === 409 && errorCode(error) === 'REVISION_CONFLICT'
/** The field a rejected specification names, when the server said which. */
export function invalidField(error: unknown): string | undefined {
  const d = (error as { details?: unknown } | null)?.details as { field?: unknown } | undefined
  return d && typeof d.field === 'string' ? d.field : undefined
}
