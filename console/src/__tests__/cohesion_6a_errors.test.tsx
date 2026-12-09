import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { describeApiError, extractApiErrorFields, formatRetryAfter, REVISION_CONFLICT_MESSAGE } from '../api/errors'
import * as accessPointsApi from '../api/accessPoints'
import * as toolAuthApi from '../api/toolAuth'
import * as roleBindingsApi from '../api/roleBindings'
import * as budgetsApi from '../api/budgets'
import * as tenantsApi from '../api/tenants'
import * as alertsApi from '../api/alerts'
import {
  clearPendingRunActionKeys,
  createRunActionIdempotencyKey,
  isDefinitiveRunActionError,
  runCancel,
  runCompensate,
  runRedrive,
  runSignal,
} from '../api/client'
import { parseAuditExportNDJSON } from '../api/auditExport'
import { formatCost, sumKnownCounts, type UsageCost } from '../api/usage'
import { RevisionConflictNotice } from '../components/RevisionConflictNotice'
import { UsageTruncationNotice } from '../components/UsageTruncationNotice'
import { ErrorPanel } from '../components/UsageError'
import { ErrorNotice } from '../components/Forbidden'
import { CostText, LastSeen, RequestsText } from '../components/OverviewUsageCells'
import { priceFromDraft, blankDraft, draftFromPrice } from '../pages/UsagePrices'

describe('Unit 6A: describeApiError & shared error/revision helpers', () => {
  it('maps operational, authority, tenant, trust, share, and budget error codes without guessing generic 403/503 messages', () => {
    const cases: { code: string; status: number; expected: RegExp }[] = [
      { code: 'TENANT_REQUIRED', status: 403, expected: /verified tenant identity is required/i },
      { code: 'TENANT_AMBIGUOUS', status: 403, expected: /multiple tenants/i },
      { code: 'TENANT_SUSPENDED', status: 403, expected: /suspended/i },
      { code: 'TENANT_VIEW_UNAVAILABLE', status: 503, expected: /saved.*updated view could not be loaded/i },
      { code: 'REVISION_CONFLICT', status: 409, expected: new RegExp(REVISION_CONFLICT_MESSAGE) },
      { code: 'REVISION_REQUIRED', status: 428, expected: new RegExp(REVISION_CONFLICT_MESSAGE) },
      { code: 'PRECONDITION_REQUIRED', status: 428, expected: new RegExp(REVISION_CONFLICT_MESSAGE) },
      { code: 'FORBIDDEN', status: 403, expected: /roles or grants do not permit/i },
      { code: 'ADMIN_REQUIRED', status: 403, expected: /admin role/i },
      { code: 'AUDIT_UNAVAILABLE', status: 503, expected: /audit store is unavailable/i },
      { code: 'USAGE_UNAVAILABLE', status: 503, expected: /usage ledger is currently unavailable/i },
      { code: 'USAGE_LEDGER_UNAVAILABLE', status: 503, expected: /usage ledger is currently unavailable/i },
      { code: 'TRUST_POLICY_DENIED', status: 403, expected: /trust or quarantine policy/i },
      { code: 'SHARE_ACCESS_DENIED', status: 403, expected: /shared asset/i },
      { code: 'MODEL_NOT_ALLOWED', status: 403, expected: /model is not permitted/i },
      { code: 'BUDGET_EXCEEDED', status: 429, expected: /QuotaPlex budget/i },
      { code: 'BUDGET_UNAVAILABLE', status: 503, expected: /failed closed/i },
    ]
    for (const tc of cases) {
      const err = Object.assign(new Error(tc.code), {
        status: tc.status,
        code: tc.code,
        requestId: 'req-aiplex-1',
        upstreamRequestId: 'up-99',
        retryAfterMs: 4500,
      })
      const d = describeApiError(err, { action: 'save change' })
      expect(d.message).toMatch(tc.expected)
      expect(d.requestId).toBe('req-aiplex-1')
      expect(d.upstreamRequestId).toBe('up-99')
      expect(d.retryAfter).toBe('5s')
      expect(d.summary).toContain('Request ID: req-aiplex-1')
      expect(d.summary).toContain('Upstream request ID: up-99')
      expect(d.summary).toContain('Retry after 5s')
    }
  })

  it('strips sentinel code "unknown" and formats Retry-After spans cleanly', () => {
    const f = extractApiErrorFields({ status: 503, code: 'unknown', message: 'custom upstream detail', retryAfterMs: 65_000 })
    expect(f.code).toBeUndefined()
    expect(formatRetryAfter(450)).toBe('450 ms')
    expect(formatRetryAfter(3200)).toBe('4s')
    expect(formatRetryAfter(65_000)).toBe('2m')
    const d = describeApiError({ status: 503, code: 'unknown', message: 'custom upstream detail' })
    expect(d.summary).toBe('custom upstream detail')
  })

  it('unifies isRevisionConflict and isRevisionRequired from @aiplex/sdk/transport across all resource API modules', () => {
    const modules = [accessPointsApi, toolAuthApi, roleBindingsApi, budgetsApi, tenantsApi, alertsApi]
    const conflict409 = { status: 409, code: 'REVISION_CONFLICT', message: 'stale' }
    const conflict412 = { status: 412, code: 'REVISION_CONFLICT', message: 'stale' }
    const conflict412Uncoded = { status: 412, message: 'precondition failed' }
    const nonConflict409 = { status: 409, code: 'ALREADY_EXISTS', message: 'exists' }
    const req428 = { status: 428, code: 'REVISION_REQUIRED', message: 'missing' }
    const precond428 = { status: 428, code: 'PRECONDITION_REQUIRED', message: 'missing' }

    for (const m of modules) {
      expect(m.isRevisionConflict(conflict409)).toBe(true)
      expect(m.isRevisionConflict(conflict412)).toBe(true)
      expect(m.isRevisionConflict(conflict412Uncoded)).toBe(true)
      expect(m.isRevisionConflict(nonConflict409)).toBe(false)
      expect(m.isRevisionRequired(req428)).toBe(true)
      expect(m.isRevisionRequired(precond428)).toBe(true)
    }
  })

  it('renders RevisionConflictNotice, ErrorPanel, and ErrorNotice with correlation metadata and reload callback', () => {
    const onReload = vi.fn()
    const conflictErr = Object.assign(new Error('stale revision'), {
      status: 412,
      code: 'REVISION_CONFLICT',
      requestId: 'req-c1',
      upstreamRequestId: 'up-c1',
    })
    const { rerender } = render(<RevisionConflictNotice error={conflictErr} onReload={onReload} resource="tenant acme" />)
    const alert = screen.getByRole('alert')
    expect(alert).toHaveTextContent('Nothing was saved; load latest')
    expect(alert).toHaveTextContent('Request ID: req-c1')
    expect(alert).toHaveTextContent('Upstream request ID: up-c1')
    fireEvent.click(screen.getByRole('button', { name: 'Reload latest version' }))
    expect(onReload).toHaveBeenCalledTimes(1)

    rerender(
      <ErrorPanel
        error={Object.assign(new Error('audit disabled'), { status: 503, code: 'AUDIT_UNAVAILABLE', requestId: 'req-aud', retryAfterMs: 3000 })}
        what="audit events"
      />,
    )
    expect(screen.getByRole('alert')).toHaveTextContent(/The audit store is unavailable.*Request ID: req-aud.*Retry after 3s.*Code: AUDIT_UNAVAILABLE/)

    rerender(
      <ErrorNotice
        error={Object.assign(new Error('blocked'), { status: 403, code: 'TRUST_POLICY_DENIED', requestId: 'req-tr', upstreamRequestId: 'up-tr' })}
        need="admin"
      />,
    )
    const notice = screen.getByRole('alert')
    expect(notice).toHaveTextContent(/Blocked by trust or quarantine policy: blocked/)
    expect(notice).toHaveTextContent(/Request ID: req-tr/)
    expect(notice).toHaveTextContent(/Upstream request ID: up-tr/)
    expect(notice).not.toHaveTextContent(/admin role/)
  })
})

describe('Unit 6A: Run action Idempotency-Key persistence across retries', () => {
  const mockFetch = vi.fn()
  const originalFetch = global.fetch

  beforeEach(() => {
    clearPendingRunActionKeys()
    global.fetch = mockFetch
    mockFetch.mockReset()
  })

  afterEach(() => {
    clearPendingRunActionKeys()
    global.fetch = originalFetch
  })

  it('reuses the exact same Idempotency-Key across transient 503/network retries and clears after a definitive response', async () => {
    expect(isDefinitiveRunActionError({ status: 503 })).toBe(false)
    expect(isDefinitiveRunActionError({ status: 429 })).toBe(false)
    expect(isDefinitiveRunActionError(new TypeError('network down'))).toBe(false)
    expect(isDefinitiveRunActionError({ status: 409 })).toBe(true)
    expect(isDefinitiveRunActionError({ status: 400 })).toBe(true)

    mockFetch
      .mockResolvedValueOnce({ ok: false, status: 503, statusText: 'Unavailable', headers: new Headers(), json: async () => ({ code: 'TAPE_UNAVAILABLE', message: 'tape restarting' }) })
      .mockResolvedValueOnce({ ok: false, status: 503, statusText: 'Unavailable', headers: new Headers(), json: async () => ({ code: 'TAPE_UNAVAILABLE', message: 'still restarting' }) })
      .mockResolvedValueOnce({ ok: true, status: 200, headers: new Headers(), json: async () => ({ accepted: true }) })
      .mockResolvedValueOnce({ ok: true, status: 200, headers: new Headers(), json: async () => ({ accepted: true }) })

    // First intent fails twice transiently, succeeds on 3rd try with same key
    await expect(runRedrive('run-9')).rejects.toThrow()
    await expect(runRedrive('run-9')).rejects.toThrow()
    await expect(runRedrive('run-9')).resolves.toEqual({ accepted: true })
    // New user intent after definitive answer rotates to a new key
    await expect(runRedrive('run-9')).resolves.toEqual({ accepted: true })

    const keys = mockFetch.mock.calls.map(([, init]) => (init.headers as Record<string, string>)['Idempotency-Key'])
    expect(keys[0]).toMatch(/^run-9\|redrive\|/)
    expect(keys[1]).toBe(keys[0])
    expect(keys[2]).toBe(keys[0])
    expect(keys[3]).not.toBe(keys[0])
  })

  it('keeps explicit per-intent keys across cancel, compensate, and signal calls', async () => {
    const key = createRunActionIdempotencyKey('run-10', 'cancel')
    mockFetch.mockResolvedValue({ ok: true, status: 200, headers: new Headers(), json: async () => ({}) })

    await runCancel('run-10', 'stop', { idempotencyKey: key })
    await runCompensate('run-10', { idempotencyKey: 'custom-comp' })
    await runSignal('run-10', 'gate', '{"ok":true}', { idempotencyKey: 'custom-sig' })

    const sent = mockFetch.mock.calls.map(([, init]) => (init.headers as Record<string, string>)['Idempotency-Key'])
    expect(sent).toEqual([key, 'custom-comp', 'custom-sig'])
  })
})

describe('Unit 6A: NDJSON ExportTrailer, cached cost, null!=0, H6 last_seen_state, and PriceDraft preservation', () => {
  it('parses complete, truncated, error, and unverified NDJSON audit exports (H5)', () => {
    const ev = '{"id":"a1","timestamp":"2026-12-01T00:00:00Z","tenant_id":"default","principal_id":"p1","method":"PUT","path":"/x","action":"upsert","resource_kind":"budget","status_code":200,"duration_ms":2}'
    const complete = parseAuditExportNDJSON(`${ev}\n{"export_status":"complete","events":1}\n`)
    expect(complete.status).toBe('complete')
    expect(complete.events).toHaveLength(1)

    const truncated = parseAuditExportNDJSON(`${ev}\n{"export_status":"truncated","events":1,"next_cursor":"cur-2"}\n`)
    expect(truncated.status).toBe('truncated')
    expect(truncated.trailer?.next_cursor).toBe('cur-2')

    const failed = parseAuditExportNDJSON(`${ev}\n{"export_status":"error","events":1,"next_cursor":"cur-1","error":"store timeout"}\n`)
    expect(failed.status).toBe('error')
    expect(failed.trailer?.error).toBe('store timeout')

    const missingTrailer = parseAuditExportNDJSON(`${ev}\n`)
    expect(missingTrailer.status).toBe('unverified')
    expect(missingTrailer.trailer).toBeNull()
  })

  it('formats basis: "cached" costs honestly and never turns all-null counts into 0', () => {
    const cached: UsageCost = { basis: 'cached', currency: 'USD', amount: '125000', scale: 6 }
    expect(formatCost(cached)).toBe('USD 0.125000 (cached)')
    expect(formatCost({ basis: 'cached' })).toBe('cached (no new charge)')
    expect(formatCost({ basis: 'unknown' })).toBe('unknown')

    expect(sumKnownCounts([null, undefined])).toEqual({ total: 0n, known: false, partial: true })
    expect(sumKnownCounts([0, null])).toEqual({ total: 0n, known: true, partial: true })

    const { rerender } = render(
      <>
        <span><RequestsText usage={{ requests: null, records: 0, denied: null, errors: null, tokens: null, tokens_unknown: null, unknown_cost_records: 0, cost: [] }} /></span>
        <CostText usage={{ requests: 1, records: 1, denied: 0, errors: 0, tokens: null, tokens_unknown: null, unknown_cost_records: 0, cost: [{ currency: 'USD', basis: 'cached', amount: '42000', scale: 6 }] }} />
        <LastSeen value={null} state="not_found" />
      </>,
    )
    expect(screen.getByText('unknown')).toBeInTheDocument()
    expect(screen.getByText((_, el) => el?.tagName === 'DIV' && el.textContent === 'USD 0.042000 cached')).toBeInTheDocument()
    expect(screen.getByText('cached')).toBeInTheDocument()
    expect(screen.getByText('never seen in ledger')).toBeInTheDocument()

    rerender(
      <>
        <LastSeen value={null} state="unknown" />
        <UsageTruncationNotice completeness={{ complete: false, known_write_failures: 3 }} excludedCorrelatedReported={1} />
      </>,
    )
    expect(screen.getByText('unknown')).toBeInTheDocument()
    expect(screen.getByRole('alert')).toHaveTextContent('3 write failure(s) recorded')
    expect(screen.getByRole('alert')).toHaveTextContent('1 reported record has been left out')
  })

  it('preserves service_tier, tiers, unlisted meters, and source in UsagePrices priceFromDraft', () => {
    const stored = {
      id: 'pr-1',
      model_id: 'gpt-5',
      provider: 'openai',
      currency: 'USD',
      scale: 6,
      service_tier: 'priority',
      tiers: [{ above_input_tokens: 128000, meters: { input_tokens: { numerator: 5, denominator: 1000 } } }],
      meters: {
        input_tokens: { numerator: 2, denominator: 1000 },
        custom_audio_frames: { numerator: 7, denominator: 100 },
      },
      source: { catalog: 'litellm', commit: 'abc123' },
      future_extra: 'keep-me',
    }
    const draft = {
      ...blankDraft(),
      ...draftFromPrice(stored),
      provider: 'azure-openai',
    }
    const result = priceFromDraft(draft, stored)
    expect(result.errors).toEqual([])
    expect(result.price).toMatchObject({
      id: 'pr-1',
      model_id: 'gpt-5',
      provider: 'azure-openai',
      service_tier: 'priority',
      tiers: stored.tiers,
      source: stored.source,
      future_extra: 'keep-me',
      meters: {
        input_tokens: { numerator: 2, denominator: 1000 },
        custom_audio_frames: { numerator: 7, denominator: 100 },
      },
    })
  })
})
