import { fireEvent, render, screen, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import BillingReconcile, { aiplexCostText, differenceText } from '../pages/BillingReconcile'
import { RequireRole } from '../components/Forbidden'
import { accessFrom, type Access } from '../hooks/useAccess'

let access: Access = accessFrom(['admin'])
vi.mock('../hooks/useAccess', async (orig) => ({ ...(await orig<typeof import('../hooks/useAccess')>()), useAccess: () => access }))

type Reply = { status?: number; body?: unknown; raw?: string }
type Call = { method: string; path: string; body?: unknown }
let routes: Record<string, (body: unknown) => Reply>
let calls: Call[]

const config = { configured: true, billing_account: '012345-6789AB-CDEF01', export_table: 'proj.billing.export', service: 'C7E2-9256-1C43', identity: 'workload', missing: [] }
const row = (over: Record<string, unknown>) => ({
  day: '2026-12-20', access_point: 'team', surface: 'vertex', currency: 'USD', billed: '10.00', billed_gross: '10.00', billed_credits: '0', line_items: 4,
  aiplex_cost: '10.05', aiplex_settled: '0', aiplex_estimated: '10.05', aiplex_records: 12, aiplex_unknown_cost_records: 0, difference: '0.05', status: 'ok', incomplete: false, ...over,
})
// A counter beyond the browser-safe range (unattributed line items) must arrive digit for digit.
const reportText = JSON.stringify({
  table: 'proj.billing.export', job_project: 'proj', service: 'Vertex AI', provider: 'google',
  since: '2026-12-19T00:00:00Z', until: '2026-12-29T00:00:00Z', ledger_records_scanned: 42,
  compare: 'gross', tolerance: '2%', incomplete_from: '2026-12-28',
  rows: [
    row({}),
    row({ day: '2026-12-21', aiplex_cost: '3.00', difference: '-7.00', status: 'unverified', aiplex_unknown_cost_records: 5, note: 'AIPlex has records with unknown cost here; its cost is a lower bound' }),
    row({ day: '2026-12-22', access_point: 'other', currency: '', billed: '0', billed_gross: '0', line_items: 0, aiplex_cost: '0', aiplex_estimated: '0', aiplex_records: 3, aiplex_unknown_cost_records: 3, difference: '0', status: 'unverified' }),
    row({ day: '2026-12-23', billed: '20.00', aiplex_cost: '10.00', difference: '-10.00', status: 'outside_tolerance' }),
    row({ day: '2026-12-24', currency: 'EUR', status: 'currency_mismatch', difference: '10.05', note: 'the other side is in a different currency; amounts are not converted' }),
    row({ day: '2026-12-28', status: 'incomplete', incomplete: true }),
  ],
  unattributed: [{ day: '2026-12-20', currency: 'USD', gross: '1.25', credits: '-0.25', line_items: 'LINE_ITEMS' }],
  totals: [
    { currency: 'EUR', billed: '10.00', aiplex_cost: '10.05', difference: '0.05', aiplex_unknown_cost_records: 0, includes_unknown: false, includes_incomplete: false, unattributed: '0' },
    { currency: 'USD', billed: '60.00', aiplex_cost: '43.10', difference: '-16.90', aiplex_unknown_cost_records: 5, includes_unknown: true, includes_incomplete: true, unattributed: '1.25' },
  ],
  aiplex_unknown_cost_records: 8, failures: 4, ok: false,
  notes: ['The billing export lags 24 to 48 hours: rows from 2026-12-28 on are marked incomplete and never fail the run.', 'Totals in different currencies are kept apart; no amount is converted.'],
}).replace('"LINE_ITEMS"', '9007199254740993')

beforeEach(() => {
  access = accessFrom(['admin'])
  calls = []
  routes = {
    'GET /api/v1/billing/config': () => ({ body: config }),
    'POST /api/v1/billing/reconcile': () => ({ raw: reportText }),
  }
  vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => {
    const url = new URL(input, 'http://localhost')
    const method = init?.method ?? 'GET'
    calls.push({ method, path: url.pathname, body: typeof init?.body === 'string' ? JSON.parse(init.body) : undefined })
    const handler = routes[`${method} ${url.pathname}`]
    if (!handler) return new Response(JSON.stringify({ code: 'NO_ROUTE', message: 'no route' }), { status: 500 })
    const reply = handler(undefined)
    return new Response(reply.raw ?? JSON.stringify(reply.body ?? {}), { status: reply.status ?? 200 })
  }))
})
afterEach(() => vi.unstubAllGlobals())

function show(ui = <BillingReconcile />) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  render(<MemoryRouter><QueryClientProvider client={client}>{ui}</QueryClientProvider></MemoryRouter>)
}
const rowOf = (table: HTMLElement, text: string) => within(table).getAllByRole('row').find((r) => r.textContent?.includes(text))!

describe('Billing reconciliation', () => {
  it('sends the window, tolerance and basis, and shows each row with its status', async () => {
    show()
    const form = await screen.findByRole('form', { name: 'Reconciliation settings' })
    fireEvent.change(within(form).getByLabelText('Window'), { target: { value: '7d' } })
    fireEvent.change(within(form).getByLabelText('Tolerance'), { target: { value: '0.50' } })
    fireEvent.change(within(form).getByLabelText('Compare with'), { target: { value: 'net' } })
    fireEvent.click(within(form).getByRole('button', { name: 'Reconcile' }))
    const table = await screen.findByRole('table', { name: 'Reconciliation rows' })
    expect(calls.find((c) => c.path === '/api/v1/billing/reconcile')!.body).toEqual({ since: '7d', tolerance: '0.50', compare: 'net' })
    expect(within(rowOf(table, '2026-12-20')).getByText('ok')).toBeInTheDocument()
    expect(within(rowOf(table, '2026-12-23')).getByText('outside tolerance')).toBeInTheDocument()
    expect(within(rowOf(table, '2026-12-24')).getByText('currency mismatch')).toBeInTheDocument()
    expect(within(rowOf(table, '2026-12-28')).getByText('incomplete')).toBeInTheDocument()
    expect(screen.getByRole('status')).toHaveTextContent('4 complete row(s) are outside 2%')
    expect(screen.getByText(/rows from 2026-12-28 on are marked incomplete/)).toBeInTheDocument()
    expect(screen.getByText(/against 42 AIPlex record\(s\)/)).toHaveTextContent('proj.billing.export')
  })

  it('shows unknown cost as unknown or a lower bound, never as 0', async () => {
    show()
    fireEvent.click(await screen.findByRole('button', { name: 'Reconcile' }))
    const table = await screen.findByRole('table', { name: 'Reconciliation rows' })
    const partial = rowOf(table, '2026-12-21')
    expect(within(partial).getByText('at least 3.00')).toBeInTheDocument()
    expect(within(partial).getByText('unknown')).toBeInTheDocument()
    expect(within(partial).queryByText('-7.00')).toBeNull()
    const none = rowOf(table, '2026-12-22')
    expect(within(none).getAllByText('unknown').length).toBeGreaterThanOrEqual(3) // currency, cost, difference
    expect(within(none).getByText('no export rows')).toBeInTheDocument()
    expect(within(none).queryByText('0')).toBeNull()
    expect(within(rowOf(table, '2026-12-24')).getByText('unknown')).toBeInTheDocument()

    const totals = screen.getByRole('table', { name: 'Totals per currency' })
    const usd = rowOf(totals, 'USD')
    expect(within(usd).getByText('at least 43.10')).toBeInTheDocument()
    expect(within(usd).getByText('unknown')).toBeInTheDocument()
    expect(within(usd).queryByText('-16.90')).toBeNull()
    expect(within(usd).getByText(/lower bound; includes days the export may not have caught up on/)).toBeInTheDocument()
    expect(within(rowOf(totals, 'EUR')).getByText('0.05')).toBeInTheDocument()
  })

  it('shows the unattributed bucket', async () => {
    show()
    fireEvent.click(await screen.findByRole('button', { name: 'Reconcile' }))
    const table = await screen.findByRole('table', { name: 'Unattributed cost' })
    expect(within(rowOf(table, '2026-12-20')).getByText('1.25')).toBeInTheDocument()
    expect(within(rowOf(table, '2026-12-20')).getByText('-0.25')).toBeInTheDocument()
    expect(within(rowOf(table, '2026-12-20')).getByText('9007199254740993')).toBeInTheDocument()
  })

  it('refuses a malformed tolerance before asking the server', async () => {
    show()
    const form = await screen.findByRole('form', { name: 'Reconciliation settings' })
    fireEvent.change(within(form).getByLabelText('Tolerance'), { target: { value: '150%' } })
    expect(within(form).getByRole('button', { name: 'Reconcile' })).toBeDisabled()
    fireEvent.submit(form)
    expect(calls.some((c) => c.path === '/api/v1/billing/reconcile')).toBe(false)
  })

  it('names the missing settings and offers no reconciliation when billing is not configured', async () => {
    routes['GET /api/v1/billing/config'] = () => ({ body: { ...config, configured: false, billing_account: '', export_table: '', missing: ['AIPLEX_BILLING_ACCOUNT', 'AIPLEX_BILLING_EXPORT_TABLE'] } })
    show()
    expect(await screen.findByText('Missing settings: AIPLEX_BILLING_ACCOUNT, AIPLEX_BILLING_EXPORT_TABLE.')).toBeInTheDocument()
    expect(screen.queryByRole('form', { name: 'Reconciliation settings' })).toBeNull()
  })

  it('runs with only the export table set, and says the billing account is needed only for price sync', async () => {
    routes['GET /api/v1/billing/config'] = () => ({ body: { ...config, configured: false, billing_account: '', missing: ['AIPLEX_BILLING_ACCOUNT'] } })
    show()
    expect(await screen.findByRole('form', { name: 'Reconciliation settings' })).toBeInTheDocument()
    expect(screen.getByText('not set (needed only for price sync)')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('needs the export table even when price sync is configured', async () => {
    routes['GET /api/v1/billing/config'] = () => ({ body: { ...config, configured: false, export_table: '', missing: ['AIPLEX_BILLING_EXPORT_TABLE'] } })
    show()
    expect(await screen.findByText(/export table is not set/)).toBeInTheDocument()
    expect(screen.queryByRole('form', { name: 'Reconciliation settings' })).toBeNull()
  })

  it('shows a BigQuery refusal with the permission it names', async () => {
    routes['POST /api/v1/billing/reconcile'] = () => ({ status: 403, body: { code: 'BILLING_PERMISSION_DENIED', message: 'the server identity lacks bigquery.jobs.create' } })
    show()
    fireEvent.click(await screen.findByRole('button', { name: 'Reconcile' }))
    expect(await screen.findByText(/bigquery.jobs.create/)).toBeInTheDocument()
    expect(screen.queryByRole('table', { name: 'Reconciliation rows' })).toBeNull()
  })

  it('is refused to a caller without the admin role', () => {
    access = accessFrom(['finops_viewer'])
    show(<RequireRole need="admin" what="Billing reconciliation"><BillingReconcile /></RequireRole>)
    expect(screen.queryByRole('heading', { name: 'Billing reconciliation' })).toBeNull()
    expect(calls).toHaveLength(0)
  })
})

describe('reconciliation amounts', () => {
  it('keeps a known amount and marks a partial or missing one', () => {
    expect(aiplexCostText('1.50', 0)).toBe('1.50')
    expect(aiplexCostText('1.50', '2')).toBe('at least 1.50')
    expect(aiplexCostText('0', 2)).toBe('unknown')
    expect(aiplexCostText('0.000', 2)).toBe('unknown')
    expect(differenceText({ difference: '0.10', aiplex_unknown_cost_records: 0, status: 'ok' })).toBe('0.10')
    expect(differenceText({ difference: '0.10', aiplex_unknown_cost_records: 1, status: 'unverified' })).toBe('unknown')
  })
})
