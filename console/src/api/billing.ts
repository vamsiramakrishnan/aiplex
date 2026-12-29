import { stringifyJSON } from '@aiplex/sdk/transport'
import { authenticatedRequest } from './client'
import { parseUsageJSON, type Count, type ModelPrice } from './usage'

// Google Cloud billing for administrators: price sync from the Cloud Billing
// Pricing API, the SKU mapping it applies, and reconciliation of the usage
// ledger with the Cloud Billing export. Every route is admin only and runs with
// the server's own Google identity; the Console never holds a Google key.
// Counters decode exactly (int64 values beyond the browser-safe range arrive as
// decimal strings); amounts are exact decimal strings and are never added up here.
// The server is internal/api/billing*.go. A refusal is the flat API envelope
// {"code", "message"}; authenticatedRequest throws it as an HTTPError whose code
// and status are the response's.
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

/** Setting names of GET /api/v1/billing/config `missing`. */
export const BILLING_ACCOUNT_SETTING = 'AIPLEX_BILLING_ACCOUNT'
export const BILLING_EXPORT_TABLE_SETTING = 'AIPLEX_BILLING_EXPORT_TABLE'

/** Which Google identity the server uses for billing calls. */
export type BillingIdentity = 'workload' | 'adc' | 'unavailable'
export interface BillingConfig {
  /** True only when both the billing account and the export table are set. Each route needs only its own setting. */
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
/** What a billing screen needs: price sync the billing account, reconciliation the export table. */
export type BillingNeed = 'prices' | 'reconcile'
export const settingFor = (need: BillingNeed) => (need === 'prices' ? BILLING_ACCOUNT_SETTING : BILLING_EXPORT_TABLE_SETTING)
/** Whether the server has the setting the screen's routes need. */
export const canRun = (config: BillingConfig, need: BillingNeed) => (need === 'prices' ? !!config.billing_account : !!config.export_table)

// ---- SKU mapping ------------------------------------------------------------

/**
 * proposed (drafted, never applied), accepted (applied), ignored (a person marked the SKU as not a token price) or
 * rejected (a reviewer turned the drafted entry down). Ignored and rejected entries are never priced, and the server
 * does not draft entries for SKUs the mapping already names.
 */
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
 * The saved mapping with the admin's decisions on drafted entries: accepted entries are saved as accepted, rejected
 * ones as rejected, so the server never prices them and does not draft them again. Undecided entries are left out, so
 * nothing drafted is saved without a per-entry decision. A decided entry replaces a saved entry for the same SKU.
 */
export function mappingWithDecisions(saved: PriceMappingDocument | undefined, accepted: readonly MappingEntry[], rejected: readonly MappingEntry[] = []): PriceMappingDocument {
  const bySku = new Map<string, MappingEntry>()
  for (const e of rejected) bySku.set(e.sku_id, { ...e, status: 'rejected' })
  for (const e of accepted) bySku.set(e.sku_id, { ...e, status: 'accepted' })
  const kept = (saved?.entries ?? []).filter((e) => !bySku.has(e.sku_id))
  return { version: saved?.version ?? 1, entries: [...kept, ...bySku.values()] }
}

// ---- Price plan and apply -------------------------------------------------

export type PricePlanStatus = 'new' | 'changed' | 'unchanged' | 'kept_manual'
export interface PricePlanRow {
  model: string
  /** Always '' today: a synced price applies on every surface of the model. */
  surface: string
  /** The model-price id the row writes, or keeps. */
  price_id: string
  status: PricePlanStatus | string
  /** Why a kept_manual row is kept. */
  detail?: string
  current: ModelPrice | null
  proposed: ModelPrice
  skus: string[]
}
export interface PricePlan {
  plan_digest: string
  fetched_at: string
  prices: PricePlanRow[]
  /** status is the mapping status that left the model unpriced (for example incomplete or conflict). */
  unpriced: { model: string; status: string; reason: string }[]
  /** status is the SKU's mapping status (for example unmapped, proposed, ignored, rejected or invalid). */
  skipped: { sku: string; status: string; reason: string }[]
  warnings: string[]
}
export interface PriceApplyResult {
  applied: { model: string; price_id: string; revision: Count }[]
  /** Model ids whose saved price already matched. */
  unchanged: string[]
  refused: { model: string; price_id?: string; reason: string }[]
}
/** A plan with the replace flag it was made with: apply must send the same flag. */
export interface ReviewedPricePlan extends PricePlan { replace: boolean }
/** Reads the Pricing API with the server's identity and applies the accepted mapping entries. Writes nothing. */
export const planPrices = async (replace = false): Promise<ReviewedPricePlan> =>
  ({ ...(await post<PricePlan>('/prices/plan', { replace })), replace })
/**
 * Writes only the listed models' prices. replace must be the flag the plan was made with: the server recomputes the
 * plan with it and answers 409 PRICE_PLAN_STALE when the digest no longer matches.
 */
export const applyPrices = (planDigest: string, models: readonly string[], replace: boolean) =>
  post<PriceApplyResult>('/prices/apply', { plan_digest: planDigest, models: [...models], replace })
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
  /** The export table, job project, unattributed service and ledger provider the server compared. */
  table: string
  job_project: string
  service: string
  provider: string
  /** RFC 3339 times of the window [since, until). */
  since: string
  until: string
  ledger_records_scanned: Count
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
/** since and until are durations ago (72h, 7d) or RFC 3339 times; until defaults to now. */
export interface ReconcileRequest { since: string; until?: string; tolerance: string; compare: Compare }
export const reconcileBilling = (req: ReconcileRequest) => post<ReconcileReport>('/reconcile', req)

/** True when a counter decoded as a number or decimal string is above zero. */
export const positive = (n: Count | null | undefined) => n != null && /^\d+$/.test(String(n)) && BigInt(String(n)) > 0n
