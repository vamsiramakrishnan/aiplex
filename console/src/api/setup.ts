import { parseJSON } from '@aiplex/sdk/transport'
import { authenticatedRequest } from './client'

// Setup checks (GET /api/v1/setup/checks, sdk/aiplex/setup.go) and the quota
// deployment plan (GET /api/v1/quota/deployment-plan, internal/api/quota_deployment_plan.go).
// Both are admin only; the tenant is the verified identity's.

export type SetupSeverity = 'error' | 'warning' | 'info'
export interface SetupCheck { code: string; severity: SetupSeverity | string; subject?: string; message: string; fix?: string }
export interface SetupReport { tenant_id: string; checks: SetupCheck[]; errors: number; warnings: number }

export async function getSetupChecks(): Promise<SetupReport> {
  const report = await authenticatedRequest<SetupReport>('/api/v1/setup/checks')
  if (!report || typeof report !== 'object' || (report.checks != null && !Array.isArray(report.checks))) throw new Error('Invalid setup check response')
  return { ...report, checks: report.checks ?? [] }
}

/**
 * The `aiplex …` commands in a fix, in order, so each can be copied on its own. A command ends at a comma, a
 * semicolon, a parenthesis or the end of a sentence; the prose around it is not part of it.
 */
export function fixCommands(fix: string | undefined): string[] {
  if (!fix) return []
  return [...fix.matchAll(/\baiplex\s[^,;()]+/g)]
    .map((m) => m[0].split(/\.\s/)[0].replace(/\.$/, '').trim())
    .filter((c) => c.split(/\s+/).length > 1)
}

/** A plan's policy and bindings are kept exactly as the server sent them; integers beyond the safe range stay bigint. */
export interface QuotaDeploymentPlan {
  tenant_id: string
  policy: unknown
  expected_digest?: string
  /** Nanoseconds. */
  max_membership_age: number | bigint
  bindings: unknown[]
  generated: number
  kept: number
  dropped: string[]
  price_books: string[]
  unpriced: { resource: string; model: string; reason: string }[]
  validation: { valid: boolean; validator: string; reference?: { id: string; revision: number | bigint; digest: string }; error?: string }
  warnings: string[]
}

/** concurrency, when positive, caps concurrent calls across the tenant in a first policy. Activates nothing. */
export async function getQuotaDeploymentPlan(concurrency?: number): Promise<QuotaDeploymentPlan> {
  const qs = concurrency && concurrency > 0 ? `?${new URLSearchParams({ concurrency: String(concurrency) })}` : ''
  const plan = await authenticatedRequest<QuotaDeploymentPlan>(`/api/v1/quota/deployment-plan${qs}`, undefined, async (response) => parseJSON(await response.text(), 'bigint') as QuotaDeploymentPlan)
  if (!plan || typeof plan !== 'object' || !plan.validation || !Array.isArray(plan.bindings)) throw new Error('Invalid quota deployment plan response')
  return { ...plan, dropped: plan.dropped ?? [], price_books: plan.price_books ?? [], unpriced: plan.unpriced ?? [], warnings: plan.warnings ?? [] }
}

/** JSON with two-space indentation in which a bigint is written as the exact integer it holds. */
export function prettyJSON(value: unknown, indent = ''): string {
  const next = indent + '  '
  if (typeof value === 'bigint') return value.toString()
  if (value === null || typeof value !== 'object') {
    const text = JSON.stringify(value)
    if (text === undefined) throw new TypeError('a JSON value is required')
    return text
  }
  if (Array.isArray(value)) {
    if (value.length === 0) return '[]'
    return `[\n${value.map((v) => next + prettyJSON(v, next)).join(',\n')}\n${indent}]`
  }
  const entries = Object.entries(value).filter(([, v]) => v !== undefined)
  if (entries.length === 0) return '{}'
  return `{\n${entries.map(([k, v]) => `${next}${JSON.stringify(k)}: ${prettyJSON(v, next)}`).join(',\n')}\n${indent}}`
}

/**
 * A fresh quota file (AIPLEX_QUOTA_FILE) holding only this plan's tenant, in the shape `aiplex quota deployment-file`
 * writes: version v1, host.tenants [{activate, expected_digest, policy}], host.bindings and host.max_membership_age.
 * It does not merge with an existing file; `aiplex quota deployment-file --from` does that, keeping other tenants.
 */
export function quotaFileFromPlan(plan: QuotaDeploymentPlan): string {
  if (!plan.validation.valid) throw new Error(`the planned quota deployment does not validate (${plan.validation.validator}): ${plan.validation.error ?? 'no reason given'}`)
  const tenant: Record<string, unknown> = { activate: true }
  if (plan.expected_digest) tenant.expected_digest = plan.expected_digest
  tenant.policy = plan.policy
  const doc = { host: { bindings: plan.bindings, max_membership_age: plan.max_membership_age, tenants: [tenant] }, version: 'v1' }
  return prettyJSON(doc) + '\n'
}
