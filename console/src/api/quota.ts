import { authenticatedRequest, pathSegment } from './client'
import { HTTPError, parseJSON, revisionHeader } from '@aiplex/sdk/transport'

const base = '/api/v1/quota'
/** A policy meter: what its counters count. Money is in minor units at `scale` decimal places of `currency`. */
export interface QuotaMeter { id?: string; unit: string; currency?: string; scale?: number }
export interface QuotaPolicy { policy: { tenant_id: string; id: string; revision: number; meters?: Record<string, QuotaMeter>; budgets?: unknown[]; rates?: unknown[]; concurrency?: unknown[]; sharing?: { id: string }[] }; reference: { digest: string }; active: { digest: string }; as_of: string }
export interface Inventory {
  kind: string
  records: { id: string; kind: string; value: unknown }[]
  next_after_id?: string
  done: boolean
  as_of: string
  /** Set on a page of open attempts until the first audit after an upgrade is done. Some may be missing until then. */
  unaudited?: boolean
}
export interface Reconciliation { id: string; digest: string; attempt_id: string; reason: string; evidence_ref: string; independent_approval: boolean; expires_at: string; settlement: unknown }
export interface Inspection { plan: Reconciliation; receipt?: unknown }

export interface OrganizationPolicy {
  id: string
  unit: string
  currency?: string
  scale?: number
  limit: number
  period: { kind: string; anchor?: string; unit?: string; time_zone?: string; hours?: number }
}

export interface OrganizationGrant {
  revision: number
  amount: number
  requested: number
  state: string
  principal?: string
}

export interface OrganizationAllocation {
  policy: OrganizationPolicy
  tenant_id: string
  window: { start: string; end: string }
  allocated: number
  unallocated: number
  grant: OrganizationGrant
}

function quotaRequest<T>(path: string, init?: RequestInit): Promise<T> { return authenticatedRequest<T>(path, init, async response => safeQuotaJSON(await response.text()) as T) }
export const quotaPolicy = () => quotaRequest<QuotaPolicy>(`${base}/policy`)
/** With `open`, lists the attempts that still hold budget or permits in one state, at least `olderThan` old. */
export const quotaInventory = (kind: string, after = '', open?: { state: string; olderThan: string }) =>
  quotaRequest<Inventory>(`${base}/inventory?${new URLSearchParams({ kind, after, limit: '20', ...(open && { state: open.state, older_than: open.olderThan }) })}`)
export const quotaAttempt = (id: string) => quotaRequest<unknown>(`${base}/attempts/${pathSegment(id)}`)
export const quotaReconciliation = (id: string) => quotaRequest<Inspection>(`${base}/reconciliations/${pathSegment(id)}`)
export const getOrganizationAllocation = (tenant: string, windowStart?: string) => {
  const qs = windowStart?.trim() ? `?${new URLSearchParams({ window_start: windowStart.trim() })}` : ''
  return quotaRequest<OrganizationAllocation>(`${base}/organization/allocations/${pathSegment(tenant)}${qs}`)
}
export const setOrganizationAllocation = (tenant: string, windowStart: string, expectedRevision: number, amount: number) =>
  quotaRequest<OrganizationAllocation>(
    `${base}/organization/allocations/${pathSegment(tenant)}?${new URLSearchParams({ window_start: windowStart })}`,
    {
      method: 'PUT',
      headers: { 'If-Match': revisionHeader(expectedRevision, false, true) },
      body: JSON.stringify({ amount }),
    },
  )
export function quotaMutation<T>(path: string, body: unknown, key: string): Promise<T> {
  return quotaRequest<T>(`${base}${path}`, { method: 'POST', headers: { 'Idempotency-Key': key }, body: JSON.stringify(body) })
}
export const validateQuotaPolicy = (policy: unknown, expected_digest: string) => quotaMutation<unknown>('/policy/validate', { policy, expected_digest }, crypto.randomUUID())
// Persist only a hash and opaque operation ID. Reloading after a lost response
// must not create another loan or reconciliation from the same reviewed form.
export async function quotaOperationKey(scope: string, action: string, payload: unknown): Promise<string> {
  const bytes = new TextEncoder().encode(JSON.stringify([scope, action, payload]))
  const hash = Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256', bytes)), n => n.toString(16).padStart(2, '0')).join('')
  const name = `aiplex-quota-operation:${hash}`
  const prior = sessionStorage.getItem(name)
  if (prior && /^[0-9a-f-]{36}$/.test(prior)) return prior
  const id = crypto.randomUUID()
  sessionStorage.setItem(name, id)
  return id
}
export function safeQuotaJSON(text: string): unknown {
  try {
    return parseJSON(text, 'safe-integer')
  } catch {
    // A typed decoder refusal stays actionable through the shared transport;
    // never propagate a JSON parser exception that can echo the response body.
    throw new HTTPError('Quota values must be valid JSON with exact browser-safe decimal integers. Use the CLI for larger values.', null, 'decode_error')
  }
}
