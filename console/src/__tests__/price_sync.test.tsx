import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import UsagePrices from '../pages/UsagePrices'
import { accessFrom, type Access } from '../hooks/useAccess'
import { mappingWithDecisions } from '../api/billing'

let access: Access = accessFrom(['admin'])
vi.mock('../hooks/useAccess', async (orig) => ({ ...(await orig<typeof import('../hooks/useAccess')>()), useAccess: () => access }))
vi.mock('../api/accessPoints', async (orig) => ({
  ...(await orig<typeof import('../api/accessPoints')>()),
  listAccessPoints: vi.fn().mockResolvedValue([
    { id: 'team', revision: 1, spec: { id: 'team', display_name: 'Team', caller_kinds: ['user'], subjects: {}, models: [{ name: 'drafter' }, { name: 'other' }] } },
    { id: 'empty', revision: 1, spec: { id: 'empty', caller_kinds: ['user'], subjects: {} } },
  ]),
}))

type Reply = { status?: number; body?: unknown }
type Call = { method: string; path: string; body?: unknown }
let routes: Record<string, (body: unknown) => Reply>
let calls: Call[]

// Price sync needs only the billing account: configured is false while the export table is missing.
const configured = { configured: false, billing_account: '012345-6789AB-CDEF01', export_table: '', service: 'C7E2-9256-1C43', identity: 'workload', missing: ['AIPLEX_BILLING_EXPORT_TABLE'] }
// The API's flat error envelope (models.APIError).
const refusal = (status: number, code: string, message: string): Reply => ({ status, body: { code, message } })
const price = (amount: number) => ({ id: 'gcp-m1', model_id: 'm1', provider: 'google', currency: 'USD', scale: 9, meters: { input_tokens: { numerator: amount, denominator: 1 } } })
const plan = {
  plan_digest: 'sha256:plan1', fetched_at: '2026-12-29T10:00:00Z',
  prices: [
    { model: 'm1', surface: '', price_id: 'gcp-m1', status: 'changed', current: price(100), proposed: price(125), skus: ['SKU-1'] },
    { model: 'm2', surface: '', price_id: 'gcp-m2', status: 'new', current: null, proposed: { ...price(7), id: 'gcp-m2', model_id: 'm2' }, skus: ['SKU-2', 'SKU-3'] },
    { model: 'm3', surface: '', price_id: 'gcp-m3', status: 'unchanged', current: price(5), proposed: price(5), skus: ['SKU-4'] },
    { model: 'm4', surface: '', price_id: 'gcp-m4', status: 'kept_manual', detail: 'a price with this id was not written by a sync; plan with replace to overwrite it', current: price(9), proposed: price(8), skus: ['SKU-5'] },
  ],
  unpriced: [{ model: 'm5', status: 'incomplete', reason: 'no accepted mapping entry for output_tokens' }],
  skipped: [{ sku: 'SKU-9', status: 'invalid', reason: 'tiered price' }],
  warnings: ['2 SKUs changed description since they were reviewed'],
}
const mapping = (digest: string, entries: unknown[] = [{ sku_id: 'SKU-1', sku_description: 'Input tokens', model: 'm1', meter: 'input_tokens', status: 'accepted' }]) =>
  ({ mapping: { version: 1, entries }, revision: digest === 'sha256:m1' ? 3 : 4, digest })
const drafted = {
  proposed: [
    { sku_id: 'SKU-A', sku_description: 'A output', model: 'm2', meter: 'output_tokens', status: 'proposed', note: 'drafted, confidence 0.9' },
    { sku_id: 'SKU-B', sku_description: 'B input', model: 'm2', meter: 'input_tokens', status: 'proposed' },
    { sku_id: 'SKU-C', sku_description: 'C batch', model: 'm2', meter: 'input_tokens', batch: true, status: 'proposed' },
  ],
  warnings: ['one proposal named a SKU that was not asked about and was dropped'],
}

beforeEach(() => {
  access = accessFrom(['admin'])
  calls = []
  routes = {
    'GET /api/v1/usage/prices/': () => ({ body: [] }),
    'GET /api/v1/billing/config': () => ({ body: configured }),
    'GET /api/v1/billing/price-mapping': () => ({ body: mapping('sha256:m1') }),
    'POST /api/v1/billing/prices/plan': () => ({ body: plan }),
  }
  vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => {
    const url = new URL(input, 'http://localhost')
    const method = init?.method ?? 'GET'
    const body = typeof init?.body === 'string' ? JSON.parse(init.body) : undefined
    calls.push({ method, path: url.pathname, body })
    const handler = routes[`${method} ${url.pathname}`]
    if (!handler) return new Response(JSON.stringify({ code: 'NO_ROUTE', message: `no route ${method} ${url.pathname}` }), { status: 500 })
    const reply = handler(body)
    return new Response(JSON.stringify(reply.body ?? {}), { status: reply.status ?? 200 })
  }))
})
afterEach(() => vi.unstubAllGlobals())

function show() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  render(<MemoryRouter><QueryClientProvider client={client}><UsagePrices /></QueryClientProvider></MemoryRouter>)
}
const sync = () => screen.getByRole('group', { name: 'Sync from Google Cloud' })
async function open() {
  show()
  fireEvent.click(screen.getByRole('button', { name: 'Sync from Google Cloud' }))
  await within(sync()).findByText('012345-6789AB-CDEF01')
}
const callsTo = (method: string, path: string) => calls.filter((c) => c.method === method && c.path === path)

describe('Sync from Google Cloud', () => {
  it('is disabled with a reason for a caller without the admin role, and asks Google nothing', async () => {
    access = accessFrom(['deployer'])
    show()
    expect(screen.getByRole('button', { name: 'Sync from Google Cloud' })).toBeDisabled()
    expect(screen.getAllByText('You need the admin role for this.').length).toBeGreaterThan(0)
    expect(calls.some((c) => c.path.startsWith('/api/v1/billing'))).toBe(false)
  })

  it('names the missing settings when the billing account is not set, and stops there', async () => {
    routes['GET /api/v1/billing/config'] = () => ({ body: { configured: false, billing_account: '', export_table: 'proj.billing.export', service: 'C7E2-9256-1C43', identity: 'adc', missing: ['AIPLEX_BILLING_ACCOUNT'] } })
    show()
    fireEvent.click(screen.getByRole('button', { name: 'Sync from Google Cloud' }))
    const alert = await within(sync()).findByRole('alert')
    expect(alert).toHaveTextContent('price sync is not configured on the server: the billing account is not set (AIPLEX_BILLING_ACCOUNT)')
    expect(alert).toHaveTextContent('Missing settings: AIPLEX_BILLING_ACCOUNT.')
    expect(within(sync()).queryByRole('button', { name: 'Check prices' })).toBeNull()
    expect(within(sync()).queryByRole('region', { name: 'SKU mapping' })).toBeNull()
    expect(callsTo('GET', '/api/v1/billing/price-mapping')).toHaveLength(0)
  })

  it('runs with only the billing account set, and says the export table is needed only to reconcile', async () => {
    await open()
    expect(within(sync()).queryByRole('alert')).toBeNull()
    expect(within(sync()).getByText('not set (needed only to reconcile with billing)')).toBeInTheDocument()
    expect(within(sync()).getByRole('button', { name: 'Check prices' })).toBeEnabled()
  })

  it('shows the plan with current and proposed prices and applies only the selected rows', async () => {
    routes['POST /api/v1/billing/prices/apply'] = () => ({ body: { applied: [{ model: 'm2', price_id: 'gcp-m2', revision: 1 }], unchanged: [], refused: [] } })
    await open()
    fireEvent.click(within(sync()).getByRole('button', { name: 'Check prices' }))
    const table = await within(sync()).findByRole('table', { name: 'Price plan' })
    const row = (model: string) => within(table).getAllByRole('row').find((r) => r.textContent?.includes(model))!
    expect(within(row('m1')).getByText('USD at scale 9: input_tokens 100/1')).toBeInTheDocument()
    expect(within(row('m1')).getByText('USD at scale 9: input_tokens 125/1')).toBeInTheDocument()
    expect(within(row('m2')).getByText('none')).toBeInTheDocument()
    expect(within(row('m3')).queryByRole('checkbox')).toBeNull()
    expect(within(row('m4')).queryByRole('checkbox')).toBeNull()
    expect(within(row('m4')).getByText('kept manual')).toBeInTheDocument()
    expect(within(row('m4')).getByText(/not written by a sync; plan with replace to overwrite it/)).toBeInTheDocument()
    expect(within(row('m2')).getByText('gcp-m2')).toBeInTheDocument()
    expect(within(sync()).getByRole('table', { name: 'Unpriced models' })).toHaveTextContent('m5incomplete')
    expect(within(sync()).getByRole('table', { name: 'Skipped SKUs' })).toHaveTextContent('SKU-9invalid')
    expect(within(sync()).getByText('2 SKUs changed description since they were reviewed')).toBeInTheDocument()

    expect(within(sync()).getByRole('button', { name: 'Apply selected (0)' })).toBeDisabled()
    fireEvent.click(within(row('m2')).getByRole('checkbox', { name: 'Select m2' }))
    fireEvent.click(within(sync()).getByRole('button', { name: 'Apply selected (1)' }))
    expect(await within(sync()).findByText(/Applied 1 price\(s\): m2 as gcp-m2 \(revision 1\)/)).toBeInTheDocument()
    expect(callsTo('POST', '/api/v1/billing/prices/apply')[0].body).toEqual({ plan_digest: 'sha256:plan1', models: ['m2'], replace: false })
    expect(callsTo('POST', '/api/v1/billing/prices/plan')[0].body).toEqual({ replace: false })
  })

  it('asks for replace when prices set by hand may be overwritten, and applies with the flag the plan was made with', async () => {
    routes['POST /api/v1/billing/prices/apply'] = () => ({ body: { applied: [], unchanged: ['m1'], refused: [{ model: 'm2', price_id: 'gcp-m2', reason: 'the saved price changed while it was applied; plan again' }] } })
    await open()
    fireEvent.click(within(sync()).getByLabelText('Replace prices set by hand'))
    fireEvent.click(within(sync()).getByRole('button', { name: 'Check prices' }))
    await within(sync()).findByRole('table', { name: 'Price plan' })
    expect(callsTo('POST', '/api/v1/billing/prices/plan')[0].body).toEqual({ replace: true })
    expect(within(sync()).getByText(/replacing prices set by hand/)).toBeInTheDocument()
    fireEvent.click(within(sync()).getByLabelText('Replace prices set by hand'))
    expect(within(sync()).getByText(/changed after this check/)).toBeInTheDocument()
    fireEvent.click(within(sync()).getByRole('button', { name: 'Select all new and changed' }))
    fireEvent.click(within(sync()).getByRole('button', { name: 'Apply selected (2)' }))
    expect(await within(sync()).findByText(/Already matched: m1\./)).toBeInTheDocument()
    expect(within(sync()).getByText('m2 (gcp-m2): the saved price changed while it was applied; plan again')).toBeInTheDocument()
    expect(callsTo('POST', '/api/v1/billing/prices/apply')[0].body).toEqual({ plan_digest: 'sha256:plan1', models: ['m1', 'm2'], replace: true })
  })

  it('applies nothing on a stale plan and asks to check prices again', async () => {
    routes['POST /api/v1/billing/prices/apply'] = () => refusal(409, 'PRICE_PLAN_STALE', 'the price plan changed; check prices again')
    await open()
    fireEvent.click(within(sync()).getByRole('button', { name: 'Check prices' }))
    await within(sync()).findByRole('table', { name: 'Price plan' })
    fireEvent.click(within(sync()).getByRole('button', { name: 'Select all new and changed' }))
    fireEvent.click(within(sync()).getByRole('button', { name: 'Apply selected (2)' }))
    const alert = await within(sync()).findByText('Nothing was applied: the plan is out of date.')
    expect(callsTo('POST', '/api/v1/billing/prices/apply')[0].body).toEqual({ plan_digest: 'sha256:plan1', models: ['m1', 'm2'], replace: false })
    routes['POST /api/v1/billing/prices/plan'] = () => ({ body: { ...plan, plan_digest: 'sha256:plan2' } })
    fireEvent.click(within(alert.closest('[role="alert"]') as HTMLElement).getByRole('button', { name: 'Check prices again' }))
    await waitFor(() => expect(callsTo('POST', '/api/v1/billing/prices/plan')).toHaveLength(2))
    expect(await within(sync()).findByText('sha256:plan2')).toBeInTheDocument()
    expect(within(sync()).queryByText('Nothing was applied: the plan is out of date.')).toBeNull()
  })

  it('lists the SKU mapping with each entry status', async () => {
    await open()
    const table = await within(sync()).findByRole('table', { name: 'SKU mapping entries' })
    expect(within(table).getByText('SKU-1')).toBeInTheDocument()
    expect(within(table).getByText('accepted')).toBeInTheDocument()
  })

  it('saves the decided drafted entries, accepted as accepted and rejected as rejected, against the digest read', async () => {
    routes['POST /api/v1/billing/price-mapping/draft'] = () => ({ body: drafted })
    routes['PUT /api/v1/billing/price-mapping'] = (body) => ({ body: { mapping: (body as { mapping: unknown }).mapping, revision: 4, digest: 'sha256:m2' } })
    await open()
    await within(sync()).findByRole('table', { name: 'SKU mapping entries' })
    fireEvent.click(within(sync()).getByRole('button', { name: 'Draft with a model' }))
    const form = await within(sync()).findByRole('form', { name: 'Draft mapping entries' })
    expect(within(form).getByRole('button', { name: 'Draft entries' })).toBeDisabled()
    await within(form).findByRole('option', { name: 'Team (team)' })
    fireEvent.change(within(form).getByLabelText('Access point'), { target: { value: 'team' } })
    fireEvent.change(within(form).getByLabelText('Model'), { target: { value: 'drafter' } })
    fireEvent.click(within(form).getByRole('button', { name: 'Draft entries' }))
    const proposals = await within(sync()).findByRole('table', { name: 'Drafted mapping entries' })
    expect(callsTo('POST', '/api/v1/billing/price-mapping/draft')[0].body).toEqual({ access_point: 'team', model: 'drafter' })
    expect(within(sync()).getByText('one proposal named a SKU that was not asked about and was dropped')).toBeInTheDocument()

    const save = () => within(sync()).getByRole('button', { name: /Save decisions/ })
    expect(save()).toBeDisabled()
    expect(callsTo('PUT', '/api/v1/billing/price-mapping')).toHaveLength(0)
    fireEvent.click(within(proposals).getByRole('button', { name: 'Accept SKU-A' }))
    fireEvent.click(within(proposals).getByRole('button', { name: 'Reject SKU-B' }))
    expect(within(sync()).getByText('1 accepted, 1 rejected, 1 not decided. Entries you do not decide on are not saved.')).toBeInTheDocument()
    expect(save()).toHaveAccessibleName('Save decisions (2)')
    fireEvent.click(save())
    expect(await within(sync()).findByText(/Saved 1 accepted and 1 rejected entries \(revision 4\)/)).toBeInTheDocument()
    const put = callsTo('PUT', '/api/v1/billing/price-mapping')
    expect(put).toHaveLength(1)
    expect(put[0].body).toEqual({
      expected_digest: 'sha256:m1',
      mapping: { version: 1, entries: [
        { sku_id: 'SKU-1', sku_description: 'Input tokens', model: 'm1', meter: 'input_tokens', status: 'accepted' },
        { ...drafted.proposed[1], status: 'rejected' },
        { ...drafted.proposed[0], status: 'accepted' },
      ] },
    })
  })

  it('saves nothing on a mapping conflict, keeps the decisions, and saves against the reloaded digest', async () => {
    routes['POST /api/v1/billing/price-mapping/draft'] = () => ({ body: drafted })
    let conflict = true
    routes['PUT /api/v1/billing/price-mapping'] = (body) => (conflict
      ? refusal(409, 'PRICE_MAPPING_CONFLICT', 'the mapping changed')
      : { body: { mapping: (body as { mapping: unknown }).mapping, revision: 5, digest: 'sha256:m3' } })
    await open()
    await within(sync()).findByRole('table', { name: 'SKU mapping entries' })
    fireEvent.click(within(sync()).getByRole('button', { name: 'Draft with a model' }))
    const form = await within(sync()).findByRole('form', { name: 'Draft mapping entries' })
    await within(form).findByRole('option', { name: 'Team (team)' })
    fireEvent.change(within(form).getByLabelText('Access point'), { target: { value: 'team' } })
    fireEvent.change(within(form).getByLabelText('Model'), { target: { value: 'drafter' } })
    fireEvent.click(within(form).getByRole('button', { name: 'Draft entries' }))
    const proposals = await within(sync()).findByRole('table', { name: 'Drafted mapping entries' })
    fireEvent.click(within(proposals).getByRole('button', { name: 'Accept SKU-C' }))
    fireEvent.click(within(sync()).getByRole('button', { name: 'Save decisions (1)' }))
    expect(await within(sync()).findByText('Nothing was saved: the SKU mapping changed after it was loaded.')).toBeInTheDocument()

    routes['GET /api/v1/billing/price-mapping'] = () => ({ body: mapping('sha256:m2', [{ sku_id: 'SKU-Z', model: 'm9', meter: 'input_tokens', status: 'accepted' }]) })
    fireEvent.click(within(sync()).getByRole('button', { name: 'Reload latest version' }))
    expect(await within(sync()).findByText('SKU-Z')).toBeInTheDocument()
    expect(within(proposals).getByRole('button', { name: 'Accept SKU-C' })).toHaveAttribute('aria-pressed', 'true')
    conflict = false
    fireEvent.click(within(sync()).getByRole('button', { name: 'Save decisions (1)' }))
    expect(await within(sync()).findByText(/Saved 1 accepted entry \(revision 5\)/)).toBeInTheDocument()
    const put = callsTo('PUT', '/api/v1/billing/price-mapping')
    expect(put.map((c) => (c.body as { expected_digest: string }).expected_digest)).toEqual(['sha256:m1', 'sha256:m2'])
    expect((put[1].body as { mapping: { entries: { sku_id: string; status: string }[] } }).mapping.entries.map((e) => [e.sku_id, e.status])).toEqual([['SKU-Z', 'accepted'], ['SKU-C', 'accepted']])
  })

  it('shows a Google permission refusal with the permission it names', async () => {
    routes['POST /api/v1/billing/prices/plan'] = () => refusal(403, 'BILLING_PERMISSION_DENIED', 'the server identity lacks billing.billingAccounts.get')
    await open()
    fireEvent.click(within(sync()).getByRole('button', { name: 'Check prices' }))
    const alert = await within(sync()).findByRole('alert')
    expect(alert).toHaveTextContent(/billing.billingAccounts.get/)
    expect(alert).toHaveTextContent('Code: BILLING_PERMISSION_DENIED')
  })

  it('reads the code of a flat refusal, such as an unreadable saved mapping', async () => {
    routes['POST /api/v1/billing/prices/plan'] = () => refusal(503, 'PRICE_MAPPING_UNAVAILABLE', 'the saved price mapping is not valid; replace it with PUT /api/v1/billing/price-mapping')
    await open()
    fireEvent.click(within(sync()).getByRole('button', { name: 'Check prices' }))
    expect(await within(sync()).findByText(/SKU mapping is not valid/)).toBeInTheDocument()
  })
})

describe('mappingWithDecisions', () => {
  it('replaces a saved entry for the same SKU and marks each added entry accepted or rejected', () => {
    const saved = { version: 1, entries: [{ sku_id: 'S', model: 'old', status: 'proposed' }, { sku_id: 'T', status: 'accepted' }, { sku_id: 'U', status: 'proposed' }] }
    expect(mappingWithDecisions(saved, [{ sku_id: 'S', model: 'new', status: 'proposed' }], [{ sku_id: 'U', status: 'proposed' }])).toEqual({ version: 1, entries: [
      { sku_id: 'T', status: 'accepted' }, { sku_id: 'U', status: 'rejected' }, { sku_id: 'S', model: 'new', status: 'accepted' },
    ] })
    expect(mappingWithDecisions(undefined, [])).toEqual({ version: 1, entries: [] })
  })
})
