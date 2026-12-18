import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import Usage, { GROUP_LABELS, keyText } from '../pages/Usage'
import Overview from '../pages/Overview'
import { ROLE_DESCRIPTIONS, ROLES } from '../api/roleBindings'
import { accessFrom } from '../hooks/useAccess'
import { visibleTo } from '../components/navigation'
import { NAV_SPEC, type NavItem } from '../components/navItems'

let mockAccess = accessFrom(['admin'])
vi.mock('../hooks/useAccess', async (orig) => ({
  ...(await orig<typeof import('../hooks/useAccess')>()),
  useAccess: () => mockAccess,
}))

vi.mock('../hooks/useAuth', () => {
  const session = { user: { sub: 'principal-finops', roles: ['finops_viewer'], scopes: [] } }
  return { useAuth: () => session, useOptionalAuth: () => session }
})

type FetchRouteResult = {
  status?: number
  body?: unknown
  rawText?: string
  headers?: Record<string, string>
}

describe('Usage FinOps dimensions, finops_viewer access, and CSV export', () => {
  let routes: Record<string, (url: URL, init?: RequestInit) => FetchRouteResult>
  const calls: { method: string; url: URL; init?: RequestInit }[] = []

  beforeEach(() => {
    vi.restoreAllMocks()
    mockAccess = accessFrom(['admin'])
    calls.length = 0
    routes = {
      'GET /api/v1/usage/summary': (url) => {
        const groupBy = url.searchParams.get('group_by') ?? 'model_id'
        if (groupBy === 'billing_tier') {
          return {
            body: {
              group_by: ['billing_tier'],
              records_scanned: 10,
              truncated: false,
              groups: [
                {
                  key: { billing_tier: 'included_pool' },
                  records: 6,
                  requests: 6,
                  errors: 0,
                  denied: 0,
                  unknown_status: 0,
                  tokens: { input_tokens: 600, output_tokens: 150 },
                  tokens_unknown: {},
                  unknown_usage_records: 0,
                  cost: [],
                  unknown_cost_records: 0,
                  gross_cost_usd: '1.20',
                  net_cost_usd: '0.00',
                  productivity: { tool_calls_accepted: 5, tool_calls_modified: 1, tool_calls_rejected: 0, pr_correlated_events: 2, tool_acceptance_rate: 0.833 },
                },
                {
                  key: { billing_tier: '3p_payg' },
                  records: 4,
                  requests: 4,
                  errors: 0,
                  denied: 0,
                  unknown_status: 0,
                  tokens: { input_tokens: 400, output_tokens: 100 },
                  tokens_unknown: {},
                  unknown_usage_records: 0,
                  cost: [{ currency: 'USD', basis: 'settled', amount: '800000', scale: 6, records: 4 }],
                  unknown_cost_records: 0,
                  gross_cost_usd: '1.00',
                  net_cost_usd: '0.80',
                  unknown_gross_cost_records: 1,
                },
              ],
            },
          }
        }
        return {
          body: {
            group_by: groupBy.split(',').filter(Boolean),
            records_scanned: 10,
            truncated: false,
            groups: [
              {
                key: { model_id: 'gemini-2.5-flash' },
                records: 10,
                requests: 10,
                errors: 0,
                denied: 0,
                unknown_status: 0,
                tokens: { input_tokens: 1000, output_tokens: 250 },
                tokens_unknown: {},
                unknown_usage_records: 0,
                cost: [{ currency: 'USD', basis: 'estimated', amount: '250000', scale: 6, records: 10 }],
                unknown_cost_records: 0,
                gross_cost_usd: '0.30',
                net_cost_usd: '0.25',
                productivity: { tool_calls_accepted: 9, tool_calls_modified: 1, tool_calls_rejected: 2, pr_correlated_events: 3, tool_acceptance_rate: 0.75 },
              },
            ],
          },
        }
      },
      'GET /api/v1/usage/records': () => ({
        body: {
          records: [
            {
              id: 'ul_egress_1',
              tenant_id: 'acme',
              started_at: '2026-12-10T09:00:00Z',
              finished_at: '2026-12-10T09:00:01Z',
              latency_ms: 42,
              plane: 'llmplex',
              model_id: 'claude-sonnet-4',
              status: 'ok',
              source: 'egress_callout',
              billing_tier: '3p_payg',
              workflow_loop: 'outer_loop',
              actor_origin: 'agent',
              gross_cost_usd: '0.50',
              net_cost_usd: '0.40',
              discount_id: 'anthropic-20',
              discount_pct: '20',
              productivity: { tool_calls_accepted: 3, tool_calls_modified: 0, tool_calls_rejected: 1, pr_correlation_id: 'PR-91', pr_state: 'merged' },
              streaming: false,
              requests: 1,
              usage: { input_tokens: 200, output_tokens: 50, cache_read_tokens: null, cache_write_tokens: null, reasoning_tokens: null, total_tokens: 250 },
              cost: { basis: 'settled', currency: 'USD', amount: '400000', scale: 6 },
            },
          ],
        },
      }),
      'GET /api/v1/usage/prices/': () => ({ body: [] }),
      'GET /api/v1/usage/discounts/': () => ({
        body: [
          {
            id: 'anthropic-20',
            revision: 1,
            spec: { id: 'anthropic-20', provider: 'anthropic', effective_from: '2026-01-01T00:00:00Z', discount_pct: '20' },
          },
        ],
      }),
      'GET /api/v1/usage/export': () => ({
        status: 200,
        rawText: 'record_id,gross_cost_usd,net_cost_usd\nul_1,1.00,0.80\n',
        headers: {
          'Content-Type': 'text/csv; charset=utf-8',
          'X-Aiplex-Export-Status': 'truncated',
          'X-Aiplex-Zero-Usage-Seats': 'roster_unconfigured',
        },
      }),
    }

    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = new URL(typeof input === 'string' ? input : input.toString(), 'http://localhost')
        const method = (init?.method ?? 'GET').toUpperCase()
        calls.push({ method, url, init })
        const handler = routes[`${method} ${url.pathname}`]
        if (!handler) return new Response(JSON.stringify({ message: `unmocked ${method} ${url.pathname}` }), { status: 500 })
        const res = handler(url, init)
        if (res.rawText !== undefined) {
          return new Response(res.rawText, {
            status: res.status ?? 200,
            headers: res.headers,
          })
        }
        return new Response(JSON.stringify(res.body ?? {}), {
          status: res.status ?? 200,
          headers: { 'Content-Type': 'application/json', ...(res.headers ?? {}) },
        })
      }),
    )
  })

  afterEach(() => {
    cleanup()
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
  })

  function mount(ui: React.ReactNode, route = '/usage') {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
    return render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={[route]}>
          <UsageWrapper>{ui}</UsageWrapper>
        </MemoryRouter>
      </QueryClientProvider>,
    )
  }

  function UsageWrapper({ children }: { children: React.ReactNode }) {
    return <>{children}</>
  }

  it('includes FinOps dimensions and egress_callout in GROUP_LABELS, keyText, and roleBindings', () => {
    expect(GROUP_LABELS.egress_callout).toBe('Egress callout')
    expect(GROUP_LABELS.billing_tier).toBe('Billing tier')
    expect(GROUP_LABELS.workflow_loop).toBe('Workflow loop')
    expect(GROUP_LABELS.actor_origin).toBe('Actor origin')
    expect(keyText('billing_tier', 'included_pool')).toBe('1P included pool')
    expect(keyText('billing_tier', '1p_payg')).toBe('1P PAYG')
    expect(keyText('billing_tier', '3p_payg')).toBe('3P PAYG')
    expect(keyText('workflow_loop', 'inner_loop')).toBe('Inner loop')
    expect(keyText('workflow_loop', 'outer_loop')).toBe('Outer loop')
    expect(keyText('actor_origin', 'human')).toBe('Human')
    expect(keyText('source', 'egress_callout')).toContain('egress callout')
    expect(ROLES).toContain('finops_viewer')
    expect(ROLE_DESCRIPTIONS.finops_viewer).toContain('Read-only masked tenant usage')
  })

  it('computes finops_viewer access flags and keeps /usage, /overview, /me visible while hiding operator-only items', () => {
    const finops = accessFrom(['finops_viewer'])
    expect(finops.isAdmin).toBe(false)
    expect(finops.isOperator).toBe(false)
    expect(finops.isFinOpsViewer).toBe(true)
    expect(finops.canReadTenantUsage).toBe(true)

    const items = NAV_SPEC.filter((item): item is NavItem => !('modules' in item))
    const visiblePaths = items.filter((item) => visibleTo(item, finops)).map((item) => item.to)
    expect(visiblePaths).toContain('/overview')
    expect(visiblePaths).toContain('/usage')
    expect(visiblePaths).toContain('/me')
    expect(visiblePaths).not.toContain('/policies')
    expect(visiblePaths).not.toContain('/audit')
  })

  it('renders masked FinOps cost attribution, productivity counters and billing tiers', async () => {
    mockAccess = accessFrom(['finops_viewer'])
    mount(<Usage />)

    // Masked description & gross/net + productivity stats in Headline
    expect(await screen.findByText(/Masked tenant usage, FinOps cost attribution and CSV exports/)).toBeInTheDocument()
    const totals = await screen.findByRole('region', { name: 'Usage totals' })
    expect(totals).toHaveTextContent('Gross: USD 0.30')
    expect(totals).toHaveTextContent('Net: USD 0.25')
    expect(totals).toHaveTextContent('9 accepted')
    expect(totals).toHaveTextContent('3 PR events')

    // Switch to Billing tier quick dimension
    fireEvent.click(screen.getByRole('button', { name: 'Billing tier' }))
    const dist = await screen.findByRole('region', { name: 'FinOps distribution' })
    expect(within(dist).getByText('1P included pool')).toBeInTheDocument()
    expect(within(dist).getByText('3P PAYG')).toBeInTheDocument()
  })

  it('shows the egress callout source and FinOps details while masking identity filters', async () => {
    mockAccess = accessFrom(['finops_viewer'])
    mount(<Usage />)

    const filters = within(screen.getByRole('form', { name: 'Usage filters' }))
    fireEvent.click(filters.getByRole('button', { name: 'More filters' }))
    expect(filters.getByRole('textbox', { name: 'Agent' })).toBeDisabled()
    expect(filters.getByRole('textbox', { name: 'Principal' })).toBeDisabled()

    // Opening the modal traps focus, so check the filter controls first.
    const recordsTable = await screen.findByRole('table', { name: 'Usage records, newest first' })
    expect(within(recordsTable).getByText('egress callout')).toBeInTheDocument()
    fireEvent.click(within(recordsTable).getByRole('button', { name: /^Open details for record ul_egress_1 from / }))
    const drawer = await screen.findByRole('dialog', { name: 'Usage record detail' })
    expect(drawer).toHaveTextContent('3p_payg')
    expect(drawer).toHaveTextContent('outer_loop')
    expect(drawer).toHaveTextContent('PR-91')
  })

  it('exports CSV with a zero-usage seats notice and loads the contract discounts', async () => {
    mockAccess = accessFrom(['finops_viewer'])
    mount(<Usage />)
    const panel = within(screen.getByRole('region', { name: 'FinOps export & attribution' }))
    // Vitest cannot convert jsdom 31 Blobs to Node object URLs. Capture the
    // download and its cleanup at the browser boundary.
    const create = vi.spyOn(URL, 'createObjectURL').mockReturnValue('blob:csv')
    const revoke = vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {})
    let filename = ''
    vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) {
      filename = this.download
    })

    // Trigger CSV export with include_zero_usage_seats enabled
    fireEvent.click(panel.getByLabelText('Include zero-usage seats'))
    fireEvent.click(panel.getByRole('button', { name: 'Export CSV' }))

    await waitFor(() => expect(calls.some((c) => c.url.pathname === '/api/v1/usage/export')).toBe(true))
    const exportCall = calls.find((c) => c.url.pathname === '/api/v1/usage/export')!
    expect(exportCall.url.searchParams.get('format')).toBe('csv')
    expect(exportCall.url.searchParams.get('include_zero_usage_seats')).toBe('true')
    expect(await panel.findByText(/roster_unconfigured/)).toBeInTheDocument()
    expect(panel.getByText(/Exported CSV \(truncated\)/)).toBeInTheDocument()
    expect(filename).toBe('aiplex-usage-export.csv')
    expect(create).toHaveBeenCalledWith(expect.objectContaining({ type: 'text/csv;charset=utf-8' }))
    expect(revoke).toHaveBeenCalledWith('blob:csv')

    // Load FinOps breakdown & contract discounts on demand
    fireEvent.click(panel.getByRole('button', { name: 'Load FinOps breakdown & discounts' }))
    const discountsTable = await panel.findByRole('table', { name: 'Contract discounts' })
    expect(within(discountsTable).getByText('anthropic-20')).toBeInTheDocument()
    expect(within(discountsTable).getByText('20%')).toBeInTheDocument()
  })

  it('renders FinOpsOverview cleanly for finops_viewer without querying operator-only overview endpoints', async () => {
    mockAccess = accessFrom(['finops_viewer'])
    mount(<Overview />, '/overview')

    expect(await screen.findByRole('heading', { level: 1, name: 'Overview' })).toBeInTheDocument()
    const summaryRegion = await screen.findByRole('region', { name: 'FinOps summary' })
    expect(summaryRegion).toHaveTextContent('USD 0.30')
    expect(summaryRegion).toHaveTextContent('USD 0.25')
    expect(calls.some((c) => c.url.pathname.startsWith('/api/v1/overview/'))).toBe(false)
    expect(screen.getByRole('link', { name: 'Open FinOps usage & export' })).toHaveAttribute('href', '/usage')
  })

  it('surfaces unknown contracted gross/net USD record counts on FinOpsOverview and OperatorOverview', async () => {
    const baseSummary = routes['GET /api/v1/usage/summary']
    routes['GET /api/v1/usage/summary'] = (url) => {
      const groupBy = url.searchParams.get('group_by') ?? ''
      if (groupBy === '') {
        return {
          body: {
            group_by: [],
            records_scanned: 10,
            truncated: false,
            groups: [
              {
                key: {},
                records: 10,
                requests: 10,
                errors: 0,
                denied: 0,
                unknown_status: 0,
                tokens: { input_tokens: 1000, output_tokens: 250 },
                tokens_unknown: {},
                unknown_usage_records: 0,
                cost: [{ currency: 'USD', basis: 'estimated', amount: '250000', scale: 6, records: 7 }],
                unknown_cost_records: 3,
                gross_cost_usd: '0.30',
                net_cost_usd: '0.25',
                unknown_gross_cost_records: 2,
                unknown_net_cost_records: 3,
              },
            ],
          },
        }
      }
      return baseSummary(url, undefined)
    }
    routes['GET /api/v1/overview/subjects'] = (url) => ({
      body: { kind: url.searchParams.get('kind') ?? 'user', since: '24h', subjects: [], usage_available: true, usage_truncated: false, derived_from: [] },
    })
    routes['GET /api/v1/overview/access-points'] = () => ({ body: { access_points: [] } })

    mockAccess = accessFrom(['finops_viewer'])
    mount(<Overview />, '/overview')

    const finopsSummary = await screen.findByRole('region', { name: 'FinOps summary' })
    expect(await within(finopsSummary).findByText('2 records unknown')).toBeInTheDocument()
    expect(finopsSummary).toHaveTextContent('3 records unknown')
    const tierTable = await screen.findByRole('table', { name: 'Spend by billing tier' })
    expect(within(tierTable).getByText('USD 1.00 / USD 0.80 (+ 1 unknown)')).toBeInTheDocument()

    cleanup()
    mockAccess = accessFrom(['admin'])
    mount(<Overview />, '/overview')

    const opFinopsSummary = await screen.findByRole('region', { name: 'FinOps summary' })
    expect(opFinopsSummary).toHaveTextContent('3 records with unknown contracted USD cost')
    fireEvent.click(screen.getByRole('button', { name: 'Show FinOps breakdown' }))
    const opTierTable = await screen.findByRole('table', { name: 'Billing tiers' })
    expect(within(opTierTable).getByText('USD 1.00 / USD 0.80 (+ 1 unknown)')).toBeInTheDocument()
  })
})
