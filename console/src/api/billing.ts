import { stringifyJSON } from '@aiplex/sdk/transport'
import { authenticatedRequest } from './client'
import { parseUsageJSON, type Count, type ModelPrice } from './usage'

// Google Cloud billing for administrators: price sync from the Cloud Billing
// Pricing API, the SKU mapping it applies, and reconciliation of the usage
// ledger with the Cloud Billing export. Every route is admin only and runs with
// the server's own Google identity; the Console never holds a Google key.
// Counters decode exactly (int64 values beyond the browser-safe range arrive as
// decimal strings); amounts are exact decimal strings and are never added up here.
const base = '/api/v1/billing'

function billingRequest<T>(path: string, init?: RequestInit): Promise<T> {
  return authenticatedRequest<T>(`${base}${path}`, init, async (response) => parseUsageJSON(await response.text()) as T)
}
const post = <T>(path: string, body: unknown) => billingRequest<T>(path, { method: 'POST', body: stringifyJSON(body) })

/** Error codes of the billing routes. */
export const BILLING_NOT_CONFIGURED = 'BILLING_NOT_CONFIGURED'
export const BILLING_PERMISSION_DENIED = 'BILLING_PERMISSION_DENIED'
export const PRICE_PLAN_STALE = 'PRICE_PLAN_STALE'
export const PRICE_MAPPING_CONFLICT = 'PRICE_MAPPING_CONFLICT'

const errorCode = (err: unknown) => (err && typeof err === 'object' ? (err as { code?: unknown }).code : undefined)
const errorStatusOf = (err: unknown) => (err && typeof err === 'object' ? (err as { status?: unknown }).status : undefined)
/** The plan the admin reviewed no longer matches what the server computes now (409). */
export const isPricePlanStale = (err: unknown) => errorCode(err) === PRICE_PLAN_STALE
/** Someone saved the SKU mapping after it was read (409). */
export const isPriceMappingConflict = (err: unknown) => errorCode(err) === PRICE_MAPPING_CONFLICT
export const isBillingNotConfigured = (err: unknown) => errorCode(err) === BILLING_NOT_CONFIGURED && errorStatusOf(err) === 503

/** Which Google identity the server uses for billing calls. */
export type BillingIdentity = 'workload' | 'adc' | 'unavailable'
export interface BillingConfig {
  configured: boolean
  billing_account: string
  /** The Cloud Billing export table (`project.dataset.table`), or '' when it is not set. */
  export_table: string
  service: string
  identity: BillingIdentity | string
  /** The settings that are absent, by environment variable name. */
  missing: string[]
}
export const getBillingConfig = () => billingRequest<BillingConfig>('/config')

// ---- SKU mapping ------------------------------------------------------------

/** proposed (drafted, never applied), accepted (applied) or a reviewed status such as ignored. */
export type MappingStatus = 'proposed' | 'accepted' | 'rejected' | 'ignored' | string
export interface MappingEntry {
  sku_id: string
  sku_description?: string
  model?: string
  provider?: string
  meter?: string
  batch?: boolean
  status: MappingStatus
  note?: string
}
export interface PriceMappingDocument { version: number; entries: MappingEntry[] }
export interface PriceMapping { mapping: PriceMappingDocument; revision: Count; digest: string }
export interface PriceMappingDraft { proposed: MappingEntry[]; warnings: string[] }

export const getPriceMapping = () => billingRequest<PriceMapping>('/price-mapping')
/** expected_digest is the digest the mapping was read at; '' creates the first mapping. A stale digest is 409 PRICE_MAPPING_CONFLICT. */
export const putPriceMapping = (mapping: PriceMappingDocument, expectedDigest: string) =>
  billingRequest<PriceMapping>('/price-mapping', { method: 'PUT', body: stringifyJSON({ mapping, expected_digest: expectedDigest }) })
/** A model drafts entries for SKUs the mapping does not cover. Nothing is stored. */
export const draftPriceMapping = (accessPoint: string, model: string) =>
  post<PriceMappingDraft>('/price-mapping/draft', { access_point: accessPoint, model })

/**
 * The saved mapping with the drafted entries the admin accepted, each saved as accepted. Entries that were not
 * accepted are left out, so nothing drafted is saved without a per-entry accept. An accepted entry replaces a saved
 * entry for the same SKU.
 */
export function mappingWithAccepted(saved: PriceMappingDocument | undefined, accepted: readonly MappingEntry[]): PriceMappingDocument {
  const bySku = new Map(accepted.map((e) => [e.sku_id, { ...e, status: 'accepted' as const }]))
  const kept = (saved?.entries ?? []).filter((e) => !bySku.has(e.sku_id))
  return { version: saved?.version ?? 1, entries: [...kept, ...bySku.values()] }
}

// ---- Price plan and apply -------------------------------------------------

export type PricePlanStatus = 'new' | 'changed' | 'unchanged' | 'kept_manual'
export interface PricePlanRow {
  model: string
  surface: string
  status: PricePlanStatus | string
  current: ModelPrice | null
  proposed: ModelPrice
  skus: string[]
}
export interface PricePlan {
  plan_digest: string
  fetched_at: string
  prices: PricePlanRow[]
  unpriced: { model: string; reason: string }[]
  skipped: { sku: string; reason: string }[]
  warnings: string[]
}
export interface PriceApplyResult {
  applied: { model: string; revision: Count }[]
  unchanged: (string | { model: string })[]
  refused: { model: string; reason: string }[]
}
/** Reads the Pricing API with the server's identity and applies the accepted mapping entries. Writes nothing. */
export const planPrices = (replace = false) => post<PricePlan>('/prices/plan', replace ? { replace: true } : {})
/** Writes only the listed models' prices; 409 PRICE_PLAN_STALE when plan_digest no longer matches. */
export const applyPrices = (planDigest: string, models: readonly string[]) =>
  post<PriceApplyResult>('/prices/apply', { plan_digest: planDigest, models: [...models] })
/** Only new and changed rows can be applied. */
export const applicable = (row: PricePlanRow) => row.status === 'new' || row.status === 'changed'

// ---- Reconciliation -------------------------------------------------------

export type ReconcileStatus = 'ok' | 'outside_tolerance' | 'unverified' | 'currency_mismatch' | 'incomplete'
export type Compare = 'gross' | 'net'
export interface ReconcileRow {
  day: string
  access_point: string
  surface: string
  /** '' when the row has only records of unknown cost and no export rows. */
  currency: string
  billed: string
  billed_gross: string
  billed_credits: string
  line_items: Count
  aiplex_cost: string
  aiplex_settled: string
  aiplex_estimated: string
  aiplex_records: Count
  /** Records whose cost AIPlex does not know; they are not in aiplex_cost. */
  aiplex_unknown_cost_records: Count
  difference: string
  status: ReconcileStatus | string
  incomplete: boolean
  note?: string
}
export interface ReconcileUnattributed { day: string; currency: string; gross: string; credits: string; line_items: Count }
export interface ReconcileTotal {
  currency: string
  billed: string
  aiplex_cost: string
  difference: string
  aiplex_unknown_cost_records: Count
  /** Some records have unknown cost: aiplex_cost is a lower bound. */
  includes_unknown: boolean
  includes_incomplete: boolean
  unattributed: string
}
export interface ReconcileReport {
  compare: Compare | string
  tolerance: string
  incomplete_from: string
  rows: ReconcileRow[]
  unattributed: ReconcileUnattributed[]
  totals: ReconcileTotal[]
  aiplex_unknown_cost_records: Count
  failures: number
  ok: boolean
  notes: string[]
}
export interface ReconcileRequest { since: string; tolerance: string; compare: Compare }
export const reconcileBilling = (req: ReconcileRequest) => post<ReconcileReport>('/reconcile', req)

/** True when a counter decoded as a number or decimal string is above zero. */
export const positive = (n: Count | null | undefined) => n != null && /^\d+$/.test(String(n)) && BigInt(String(n)) > 0n
