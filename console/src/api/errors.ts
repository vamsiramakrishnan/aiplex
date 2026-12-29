import {
  HTTPError,
  PRECONDITION_REQUIRED,
  REVISION_CONFLICT,
  REVISION_REQUIRED,
  isRevisionConflict as sdkIsRevisionConflict,
  isRevisionRequired as sdkIsRevisionRequired,
} from '@aiplex/sdk/transport'

export { HTTPError, PRECONDITION_REQUIRED, REVISION_CONFLICT, REVISION_REQUIRED }

export const REVISION_CONFLICT_MESSAGE = 'Nothing was saved; load latest'

export interface DescribedApiError {
  code?: string
  status?: number
  title: string
  message: string
  hint?: string
  retryAfter?: string
  retryAfterMs?: number
  requestId?: string
  upstreamRequestId?: string
  traceId?: string
  summary: string
  isRevisionConflict: boolean
  isRevisionRequired: boolean
  isForbidden: boolean
  isUnavailable: boolean
}

export interface ApiErrorFields {
  status?: number
  code?: string
  message: string
  requestId?: string
  upstreamRequestId?: string
  traceId?: string
  attemptId?: string
  etag?: string
  retryAfterMs?: number
  details?: Record<string, unknown>
}

function firstNonEmpty(...values: unknown[]): string | undefined {
  for (const v of values) {
    if (typeof v === 'string') {
      const trimmed = v.trim()
      if (trimmed) return trimmed
    }
  }
  return undefined
}

function positiveMs(value: unknown): number | undefined {
  return typeof value === 'number' && Number.isFinite(value) && value > 0 ? value : undefined
}

export function extractApiErrorFields(err: unknown): ApiErrorFields {
  if (err && typeof err === 'object') {
    const rec = err as Record<string, unknown>
    const details =
      rec.details && typeof rec.details === 'object' && !Array.isArray(rec.details)
        ? (rec.details as Record<string, unknown>)
        : undefined
    const status = typeof rec.status === 'number' && Number.isFinite(rec.status) ? rec.status : undefined
    const rawCode = firstNonEmpty(rec.code, details?.code)
    const code = rawCode && rawCode.toLowerCase() !== 'unknown' ? rawCode : undefined
    const message =
      firstNonEmpty(rec.message) ??
      (err instanceof Error && err.message ? err.message : undefined) ??
      (status ? `HTTP ${status}` : 'Request failed')
    return {
      status,
      code,
      message,
      requestId: firstNonEmpty(rec.requestId, rec.request_id, details?.request_id, details?.requestId),
      upstreamRequestId: firstNonEmpty(
        rec.upstreamRequestId,
        rec.upstream_request_id,
        details?.upstream_request_id,
        details?.upstreamRequestId,
      ),
      traceId: firstNonEmpty(rec.traceId, rec.trace_id, details?.trace_id, details?.traceId),
      attemptId: firstNonEmpty(rec.attemptId, rec.attempt_id),
      etag: firstNonEmpty(rec.etag),
      retryAfterMs: positiveMs(rec.retryAfterMs ?? rec.retry_after_ms),
      details,
    }
  }
  if (typeof err === 'string' && err.trim()) {
    return { message: err.trim() }
  }
  return { message: 'Request failed' }
}

/**
 * Checks whether an error represents an optimistic-concurrency revision conflict
 * via @aiplex/sdk/transport, while also recognizing non-HTTPError test/client shapes
 * that carry HTTP 412 or code REVISION_CONFLICT.
 */
export function isRevisionConflict(err: unknown): boolean {
  if (sdkIsRevisionConflict(err)) return true
  if (err && typeof err === 'object') {
    const rec = err as { status?: unknown; code?: unknown }
    if (rec.code === REVISION_CONFLICT) return true
    if (rec.status === 412 && (!rec.code || rec.code === REVISION_CONFLICT || rec.code === 'PRECONDITION_FAILED')) {
      return true
    }
  }
  return false
}

/**
 * Checks whether an error represents a missing revision precondition (428 /
 * REVISION_REQUIRED / PRECONDITION_REQUIRED) via @aiplex/sdk/transport.
 */
export function isRevisionRequired(err: unknown): boolean {
  if (sdkIsRevisionRequired(err)) return true
  if (err && typeof err === 'object') {
    const rec = err as { status?: unknown; code?: unknown }
    if (rec.code === REVISION_REQUIRED || rec.code === PRECONDITION_REQUIRED) return true
    if (rec.status === 428 && !rec.code) return true
  }
  return false
}

export function formatRetryAfter(retryAfterMs?: number): string | undefined {
  const ms = positiveMs(retryAfterMs)
  if (!ms) return undefined
  if (ms < 1000) return `${Math.round(ms)} ms`
  const secs = Math.ceil(ms / 1000)
  if (secs < 60) return `${secs}s`
  const mins = Math.ceil(secs / 60)
  return `${mins}m`
}

interface CodeGuideEntry {
  title: string
  message: string
  hint?: string
  unavailable?: boolean
  forbidden?: boolean
}

const GENERIC_SERVER_MESSAGES = new Set([
  'forbidden',
  'unauthorized',
  'service unavailable',
  'internal server error',
  'bad request',
  'conflict',
  'precondition failed',
  'precondition required',
  'too many requests',
])

function isGenericMessage(raw: string, status?: number): boolean {
  const norm = raw.trim().toLowerCase()
  if (!norm) return true
  if (GENERIC_SERVER_MESSAGES.has(norm)) return true
  if (status && norm === `http ${status}`) return true
  return false
}

function appendServerDetail(base: string, raw: string, status?: number): string {
  if (isGenericMessage(raw, status)) return base
  const clean = raw.trim()
  const baseLower = base.toLowerCase()
  const cleanLower = clean.toLowerCase()
  if (cleanLower.includes(baseLower) || (clean.length >= 12 && baseLower.includes(cleanLower))) {
    return clean
  }
  const prefix = base.endsWith('.') ? base.slice(0, -1) : base
  return `${prefix}: ${clean}`
}

const EXACT_CODE_GUIDE: Record<string, CodeGuideEntry> = {
  [REVISION_CONFLICT]: {
    title: 'Revision conflict',
    message: REVISION_CONFLICT_MESSAGE,
    hint: 'Another edit landed after this view loaded. Reload the latest version before saving again.',
  },
  [REVISION_REQUIRED]: {
    title: 'Revision required',
    message: `${REVISION_CONFLICT_MESSAGE} (missing expected revision).`,
    hint: 'Reload the latest version so your next change sends the current revision.',
  },
  [PRECONDITION_REQUIRED]: {
    title: 'Revision required',
    message: `${REVISION_CONFLICT_MESSAGE} (revision precondition required).`,
    hint: 'Reload the latest version so your next change includes the expected revision.',
  },
  TENANT_REQUIRED: {
    title: 'Tenant required',
    message: 'A verified tenant identity is required for this request.',
    hint: 'Sign in with a credential bound to a tenant, or check tenant resolution under Home.',
    forbidden: true,
  },
  TENANT_AMBIGUOUS: {
    title: 'Ambiguous tenant binding',
    message: 'Your credentials match multiple tenants and could not resolve a single tenant.',
    hint: 'Use a credential scoped to one tenant grant or domain.',
    forbidden: true,
  },
  TENANT_SUSPENDED: {
    title: 'Tenant suspended',
    message: 'This tenant is suspended; new managed calls and mutations are blocked.',
    forbidden: true,
  },
  TENANT_NOT_FOUND: {
    title: 'Tenant not found',
    message: 'The resolved tenant is not registered in this deployment.',
    forbidden: true,
  },
  TENANT_UNKNOWN: {
    title: 'Tenant unknown',
    message: 'The resolved tenant is unknown in this deployment.',
    forbidden: true,
  },
  TENANT_MISMATCH: {
    title: 'Tenant mismatch',
    message: 'Your verified tenant does not match the target resource tenant.',
    forbidden: true,
  },
  TENANT_VIEW_UNAVAILABLE: {
    title: 'Tenant saved; view unavailable',
    message: 'The tenant change was saved, but its updated view could not be loaded.',
    hint: 'Reload the latest version before making another edit.',
    unavailable: true,
  },
  HOME_TENANT_PROTECTED: {
    title: 'Home tenant protected',
    message: 'The deployment home tenant cannot be deleted.',
  },
  ADMIN_REQUIRED: {
    title: 'Admin role required',
    message: 'You need the admin role for this action.',
    forbidden: true,
  },
  FORBIDDEN: {
    title: 'Permission denied',
    message: 'Your current roles or grants do not permit this action.',
    forbidden: true,
  },
  INSUFFICIENT_SCOPE: {
    title: 'Insufficient grant',
    message: 'Your token lacks the required grant for this action.',
    forbidden: true,
  },
  MISSING_SCOPE: {
    title: 'Missing grant',
    message: 'Your token is missing the required grant for this action.',
    forbidden: true,
  },
  UNAUTHORIZED: {
    title: 'Authentication required',
    message: 'Sign in with a valid credential to continue.',
    forbidden: true,
  },
  AUTH_REQUIRED: {
    title: 'Authentication required',
    message: 'Sign in with a valid credential to continue.',
    forbidden: true,
  },
  TOKEN_EXPIRED: {
    title: 'Token expired',
    message: 'Your session or bearer token has expired.',
    hint: 'Sign in again or refresh your credential.',
    forbidden: true,
  },
  AUTHORIZATION_CHANGED: {
    title: 'Authorization changed',
    message: 'Your roles or grants changed after this page loaded.',
    hint: 'Reload your access state and retry.',
    forbidden: true,
  },
  AUTHORIZATION_UNAVAILABLE: {
    title: 'Authorization unavailable',
    message: 'The authorization policy engine could not verify access (failed closed).',
    unavailable: true,
  },
  AUTH_CONFIG_INVALID: {
    title: 'Authentication configuration invalid',
    message: 'Server authentication configuration failed validation (failed closed).',
    unavailable: true,
  },
  AUDIT_UNAVAILABLE: {
    title: 'Audit log unavailable',
    message: 'The audit store is unavailable (failed closed; history is not empty).',
    unavailable: true,
  },
  USAGE_UNAVAILABLE: {
    title: 'Usage ledger unavailable',
    message: 'The usage ledger is currently unavailable.',
    unavailable: true,
  },
  USAGE_LEDGER_UNAVAILABLE: {
    title: 'Usage ledger unavailable',
    message: 'The usage ledger is currently unavailable.',
    unavailable: true,
  },
  BILLING_NOT_CONFIGURED: {
    title: 'Billing not configured',
    message: 'The server is not configured for this Google Cloud billing action.',
    hint: 'Price sync needs AIPLEX_BILLING_ACCOUNT and reconciliation needs AIPLEX_BILLING_EXPORT_TABLE, set on every API replica, and a Google identity for the server (workload identity or application default credentials). No key is configured in AIPlex.',
    unavailable: true,
  },
  BILLING_PERMISSION_DENIED: {
    title: 'Google refused the server',
    message: "Google refused the server's identity.",
    hint: "Grant the server's Google identity the permission the message names, then try again. Nothing was written.",
  },
  PRICE_MAPPING_UNAVAILABLE: {
    title: 'SKU mapping unreadable',
    message: 'The saved SKU mapping is not valid, so no price plan can be made.',
    hint: 'Save a corrected mapping; nothing was written.',
    unavailable: true,
  },
  DRAFTING_UNAVAILABLE: {
    title: 'Drafting unavailable',
    message: 'This server cannot draft mapping entries through an access point.',
    unavailable: true,
  },
  USAGE_SUMMARY_TRUNCATED: {
    title: 'Window too large',
    message: 'The usage summary for this window was truncated, so AIPlex totals would be low.',
    hint: 'Choose a shorter window and reconcile again.',
  },
  LEDGER_UNAVAILABLE: {
    title: 'Usage ledger unavailable',
    message: 'The usage ledger is currently unavailable.',
    unavailable: true,
  },
  TAPE_UNAVAILABLE: {
    title: 'Tape admin unavailable',
    message: 'Operator actions need Tape; TAPE_URL is not configured or reachable on the API server.',
    unavailable: true,
  },
  TAPE_ERROR: {
    title: 'Tape admin error',
    message: 'The Tape admin server rejected or failed the operation.',
    unavailable: true,
  },
  DEPLOYMENT_UNAVAILABLE: {
    title: 'Deployment adapter unavailable',
    message: 'The cluster deployment adapter is unavailable.',
    unavailable: true,
  },
  ROUTE_APPLY_FAILED: {
    title: 'Route saved; deployment submission failed',
    message: 'The desired route was saved, but submitting it to the cluster failed.',
    hint: 'Inspect the deployment status and retry applying the saved configuration.',
    unavailable: true,
  },
  ROUTE_CLEANUP_FAILED: {
    title: 'Route saved; old backend cleanup failed',
    message: 'The route was submitted, but cleaning up retired backends failed.',
    unavailable: true,
  },
  ROUTE_IN_USE: {
    title: 'Route in use',
    message: 'Remove fallback references before changing or deleting this route.',
  },
  ROUTE_ACTIVATION_PENDING: {
    title: 'Route activation pending',
    message: 'Finish the pending route activation before deleting.',
  },
  BACKEND_OWNERSHIP_CONFLICT: {
    title: 'Backend ownership conflict',
    message: 'Backend names overlap another route inventory.',
  },
  RUN_STORE_UNAVAILABLE: {
    title: 'Run store unavailable',
    message: 'The execution run store is unavailable.',
    unavailable: true,
  },
  TRUST_POLICY_DENIED: {
    title: 'Trust policy denied',
    message: 'Blocked by trust or quarantine policy.',
    forbidden: true,
  },
  SHARE_ACCESS_DENIED: {
    title: 'Shared access denied',
    message: 'Your principal or tenant is not authorized to use this shared asset.',
    forbidden: true,
  },
  ACCESS_POLICY_DENIED: {
    title: 'Access policy denied',
    message: 'Blocked by access point policy.',
    forbidden: true,
  },
  ACCESS_POINT_REQUIRED: {
    title: 'Access point required',
    message: 'This request must be routed through an access point.',
    forbidden: true,
  },
  MODEL_NOT_ALLOWED: {
    title: 'Model not allowed',
    message: 'This model is not permitted by policy or access point configuration.',
    forbidden: true,
  },
  DIGEST_MISMATCH: {
    title: 'Digest mismatch',
    message: 'Artifact digest verification failed; execution was blocked.',
    forbidden: true,
  },
  BUDGET_EXCEEDED: {
    title: 'Budget exceeded',
    message: 'The configured QuotaPlex budget has been exhausted.',
  },
  BUDGET_LOCKED: {
    title: 'Budget locked',
    message: 'This budget is locked and cannot accept new spend.',
  },
  BUDGET_FROZEN: {
    title: 'Budget frozen',
    message: 'This budget is frozen and cannot accept new spend.',
  },
  BUDGET_UNAVAILABLE: {
    title: 'Budget service unavailable',
    message: 'Budget enforcement could not verify available quota (failed closed).',
    unavailable: true,
  },
  QUOTA_EXCEEDED: {
    title: 'Quota exceeded',
    message: 'The configured quota limit has been reached.',
  },
  QUOTA_BUSY: {
    title: 'Quota records busy',
    message: 'Too many calls used the same quota records at once. Nothing was sent or changed; try it again.',
    unavailable: true,
  },
  QUOTA_UNAVAILABLE: {
    title: 'Quota service unavailable',
    message: 'Quota enforcement is currently unavailable (failed closed).',
    unavailable: true,
  },
  RATE_LIMITED: {
    title: 'Rate limited',
    message: 'Too many requests; wait before retrying.',
    unavailable: true,
  },
  IDEMPOTENCY_CONFLICT: {
    title: 'Idempotency conflict',
    message: 'This Idempotency-Key was already used with a different operation or payload.',
  },
  INSTANCE_UNAVAILABLE: {
    title: 'Instance unavailable',
    message: 'The target instance is not running.',
    unavailable: true,
  },
  TEMPLATE_UNAVAILABLE: {
    title: 'Template unavailable',
    message: 'The instance template definition could not be loaded.',
    unavailable: true,
  },
  STORE_ERROR: {
    title: 'Store error',
    message: 'The backing store failed to complete this request.',
    unavailable: true,
  },
}

function guideForCode(code?: string): CodeGuideEntry | undefined {
  if (!code) return undefined
  if (EXACT_CODE_GUIDE[code]) return EXACT_CODE_GUIDE[code]
  if (code.startsWith('TENANT_')) {
    return {
      title: 'Tenant error',
      message: 'The request could not satisfy tenant policy or state.',
      forbidden: true,
    }
  }
  if (code.startsWith('REVISION_')) {
    return {
      title: 'Revision error',
      message: REVISION_CONFLICT_MESSAGE,
      hint: 'Reload the latest version before saving again.',
    }
  }
  if (code.startsWith('BUDGET_')) {
    return {
      title: 'Budget error',
      message: 'The request could not clear budget checks.',
    }
  }
  if (code.startsWith('QUOTA_')) {
    return {
      title: 'Quota error',
      message: 'The request could not clear quota checks.',
    }
  }
  return undefined
}

export function describeApiError(err: unknown, context?: { action?: string }): DescribedApiError {
  const f = extractApiErrorFields(err)
  const revConflict = isRevisionConflict(err)
  const revRequired = !revConflict && isRevisionRequired(err)
  const retryAfter = formatRetryAfter(f.retryAfterMs)

  let title = 'Request failed'
  let message = f.message
  let hint: string | undefined
  let isForbidden = f.status === 401 || f.status === 403
  let isUnavailable = f.status === 429 || (typeof f.status === 'number' && f.status >= 502)

  if (revConflict) {
    const g = EXACT_CODE_GUIDE[REVISION_CONFLICT]
    title = g.title
    message = g.message
    hint = g.hint
  } else if (revRequired) {
    const g = EXACT_CODE_GUIDE[PRECONDITION_REQUIRED]
    title = g.title
    message = g.message
    hint = g.hint
  } else {
    const guided = guideForCode(f.code)
    if (guided) {
      title = guided.title
      message = appendServerDetail(guided.message, f.message, f.status)
      hint = guided.hint
      if (guided.forbidden !== undefined) isForbidden = guided.forbidden
      if (guided.unavailable !== undefined) isUnavailable = guided.unavailable
    } else if (f.status === 401) {
      title = 'Sign-in required'
      message = isGenericMessage(f.message, f.status) ? 'Your credentials could not be verified.' : f.message
    } else if (f.status === 403) {
      title = 'Permission denied'
      message = isGenericMessage(f.message, f.status) ? 'Your roles or grants do not permit this action.' : f.message
    } else if (f.status === 429) {
      title = 'Rate limited'
      message = isGenericMessage(f.message, f.status) ? 'Too many requests; wait before retrying.' : f.message
      isUnavailable = true
    } else if (f.status === 503) {
      title = 'Service unavailable'
      message = isGenericMessage(f.message, f.status) ? 'A required backend service is unavailable.' : f.message
      isUnavailable = true
    }
  }

  if (context?.action && !message.toLowerCase().startsWith(context.action.toLowerCase())) {
    title = `${context.action}: ${title}`
  }

  const meta: string[] = []
  if (f.requestId) {
    meta.push(`Request ID: ${f.requestId}`)
  }
  if (f.upstreamRequestId) {
    meta.push(`Upstream request ID: ${f.upstreamRequestId}`)
  }
  if (retryAfter) {
    meta.push(`Retry after ${retryAfter}`)
  }
  if (f.code && !revConflict && !revRequired && !message.includes(f.code)) {
    meta.push(`Code: ${f.code}`)
  }

  const summary = meta.length > 0 ? `${message} (${meta.join(' · ')})` : message

  return {
    code: f.code,
    status: f.status,
    title,
    message,
    hint,
    retryAfter,
    retryAfterMs: f.retryAfterMs,
    requestId: f.requestId,
    upstreamRequestId: f.upstreamRequestId,
    traceId: f.traceId,
    summary,
    isRevisionConflict: revConflict,
    isRevisionRequired: revRequired,
    isForbidden,
    isUnavailable,
  }
}
