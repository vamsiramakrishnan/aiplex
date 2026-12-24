import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { AuthProvider } from '../hooks/useAuth'
import { ToastProvider } from '../components/Toast'
import Approvals from '../pages/Approvals'
import Me from '../pages/Me'
import { NAV_SPEC } from '../components/navItems'

type RouteHandler = (url: URL, init?: RequestInit) => {
  status?: number
  body?: unknown
  headers?: Record<string, string>
}

const CALLER_PRINCIPAL = 'principal-' + 'a'.repeat(64)
const OTHER_PRINCIPAL = 'principal-' + 'b'.repeat(64)

function jsonResp(status: number, body: unknown, headers: Record<string, string> = {}) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json', ...headers },
  })
}

describe('Self-service /me budgets, usage & top-up workflow', () => {
  const calls: { method: string; url: URL; init?: RequestInit }[] = []
  let routes: Record<string, RouteHandler>

  beforeEach(() => {
    vi.restoreAllMocks()
    localStorage.clear()
    calls.length = 0
    routes = {
      'GET /api/v1/iam/whoami': () => ({
        body: {
          identity: {
            principal_id: CALLER_PRINCIPAL,
            subject: 'dev-alice',
            email: 'alice@example.test',
            display_name: 'Alice Dev',
          },
          roles: ['viewer'],
          scopes: ['llm:model:gemini'],
          tenant_id: 'acme',
          tenancy_mode: 'multi',
        },
      }),
      'GET /api/v1/me/budgets': () => ({
        body: {
          principal_id: CALLER_PRINCIPAL,
          principal_display: 'Alice Dev',
          as_of: '2026-12-10T12:00:00Z',
          summary: [
            {
              tier_category: '1p_pool',
              unit: 'requests',
              budget_count: 1,
              limit: '1000',
              spent: '250',
              held: '10',
              remaining: '740',
              has_unknown: false,
            },
            {
              tier_category: '3p_payg',
              unit: 'cost',
              currency: 'USD',
              budget_count: 2,
              limit: '50.00',
              spent: null,
              held: null,
              remaining: null,
              has_unknown: true,
            },
          ],
          budgets: [
            {
              id: 'pool-monthly',
              display_name: '1P Included Pool',
              tier_category: '1p_pool',
              unit: 'requests',
              counters: 'available',
              limit: '1000',
              spent: '250',
              held: '10',
              remaining: '740',
              window_id: '2026-12',
              window_start: '2026-12-01T00:00:00Z',
              window_end: '2027-01-01T00:00:00Z',
              can_request_top_up: false,
            },
            {
              id: 'eng-payg-daily',
              display_name: '3P PAYG Daily',
              tier_category: '3p_payg',
              override_group: 'payg-tier',
              unit: 'cost',
              currency: 'USD',
              counters: 'unavailable',
              limit: '50.00',
              spent: null,
              held: null,
              remaining: null,
              window_id: 'w-today',
              window_start: '2026-12-10T00:00:00Z',
              window_end: '2026-12-11T00:00:00Z',
              active_top_ups: [
                {
                  id: 'adj-1',
                  amount: '10.00',
                  unit: 'cost',
                  currency: 'USD',
                  expires_at: '2026-12-11T00:00:00Z',
                  reason: 'Incident burst',
                },
              ],
              can_request_top_up: true,
            },
          ],
          survey_questions: [
            {
              key: 'project_code',
              prompt: 'Project or cost center',
              required: true,
              allowed_values: ['core-ai', 'platform'],
            },
            {
              key: 'ticket',
              prompt: 'Tracking issue URL',
              required: false,
            },
          ],
        },
      }),
      'GET /api/v1/me/top-up-requests': () => ({
        body: {
          top_up_requests: [
            {
              id: 'tu-hist-1',
              tenant_id: 'acme',
              budget_id: 'eng-payg-daily',
              scope_key: CALLER_PRINCIPAL,
              principal_id: CALLER_PRINCIPAL,
              principal_display: 'Alice Dev',
              unit: 'cost',
              currency: 'USD',
              requested_amount: '20.00',
              approved_amount: '15.00',
              justification: 'Sprint deadline',
              status: 'approved',
              created_at: '2026-12-09T10:00:00Z',
              updated_at: '2026-12-09T10:05:00Z',
              expires_at: '2026-12-10T10:00:00Z',
              approver_note: 'Partial boost approved',
              receipt: { signed: true, key_id: 'k1', recorded_at: '2026-12-09T10:05:00Z' },
            },
          ],
        },
      }),
      'GET /api/v1/me/usage': () => ({
        body: {
          principal_id: CALLER_PRINCIPAL,
          principal_display: 'Alice Dev',
          bucket: '',
          by_model: [
            {
              key: { model_id: 'claude-sonnet-4' },
              records: 4,
              requests: 4,
              errors: 0,
              denied: 0,
              unknown_status: 0,
              tokens: { input_tokens: 1200, output_tokens: 300 },
              tokens_unknown: {},
              unknown_usage_records: 0,
              cost: [{ currency: 'USD', basis: 'settled', amount: '150000', scale: 6, records: 4 }],
              unknown_cost_records: 0,
              gross_cost_usd: '0.20',
              net_cost_usd: '0.15',
            },
          ],
          by_billing_tier: [
            {
              key: { billing_tier: '3p_payg' },
              records: 4,
              requests: 4,
              errors: 0,
              denied: 0,
              unknown_status: 0,
              tokens: { input_tokens: 1200 },
              tokens_unknown: { output_tokens: 4 },
              unknown_usage_records: 0,
              cost: [],
              unknown_cost_records: 4,
            },
          ],
          by_workflow_loop: [
            {
              key: { workflow_loop: 'inner_loop' },
              records: 4,
              requests: 4,
              errors: 0,
              denied: 0,
              unknown_status: 0,
              tokens: {},
              tokens_unknown: {},
              unknown_usage_records: 4,
              cost: [],
              unknown_cost_records: 4,
            },
          ],
          by_window: [],
          totals: {
            key: {},
            records: 4,
            requests: 4,
            errors: 0,
            denied: 0,
            unknown_status: 0,
            tokens: { input_tokens: 1200 },
            tokens_unknown: { output_tokens: 4 },
            unknown_usage_records: 0,
            cost: [{ currency: 'USD', basis: 'settled', amount: '150000', scale: 6, records: 4 }],
            unknown_cost_records: 0,
            gross_cost_usd: '0.20',
            net_cost_usd: '0.15',
            productivity: {
              tool_calls_accepted: 8,
              tool_calls_modified: 2,
              tool_calls_rejected: 1,
              pr_correlated_events: 1,
              tool_acceptance_rate: 0.8,
            },
          },
          records_scanned: 4,
          truncated: false,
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
        if (!handler) return jsonResp(200, {})
        const res = handler(url, init)
        return jsonResp(res.status ?? 200, res.body ?? {}, res.headers)
      }),
    )
  })

  afterEach(() => {
    cleanup()
    vi.unstubAllGlobals()
  })

  function mount(ui: React.ReactNode, initialEntry = '/me') {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
    return render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={[initialEntry]}>
          <AuthProvider>
            <ToastProvider>{ui}</ToastProvider>
          </AuthProvider>
        </MemoryRouter>
      </QueryClientProvider>,
    )
  }

  it('registers /me ("My quotas") in NAV_SPEC for all authenticated callers', () => {
    const entry = NAV_SPEC.find((item) => 'to' in item && item.to === '/me')
    expect(entry).toMatchObject({ to: '/me', label: 'My quotas', group: 'Workspace' })
    expect(entry && 'need' in entry ? entry.need : undefined).toBeUndefined()
  })

  it('renders tier rollups and preserves unknown counters as unknown instead of zero', async () => {
    mount(<Me />)
    const rollupTable = await screen.findByRole('table', { name: 'Tier rollup summary' })
    expect(within(rollupTable).getByText('1P pool')).toBeInTheDocument()
    expect(within(rollupTable).getByText('3P PAYG')).toBeInTheDocument()
    const paygRow = within(rollupTable).getByText('3P PAYG').closest('tr')!
    expect(within(paygRow).getAllByText('unknown').length).toBeGreaterThanOrEqual(4)
    expect(within(paygRow).queryByText('$0.00')).toBeNull()
    expect(within(paygRow).queryByText('USD 0')).toBeNull()
    expect(await screen.findByText(/Incident burst/)).toBeInTheDocument()

    fireEvent.click(screen.getByRole('tab', { name: 'Personal usage' }))
    expect(await screen.findByText('8 accepted')).toBeInTheDocument()
    const modelTable = await screen.findByRole('table', { name: 'Personal spend by model' })
    expect(within(modelTable).getByText('USD 0.20 / USD 0.15')).toBeInTheDocument()
    const tierUsageTable = screen.getByRole('table', { name: 'Personal spend by billing tier' })
    expect(within(tierUsageTable).getAllByText('unknown').length).toBeGreaterThanOrEqual(1)
  })

  it('says which part of the spend is an estimate and that held figures can be incomplete', async () => {
    const reported = routes['GET /api/v1/me/budgets']
    mount(<Me />)
    expect(await screen.findByText('1P Included Pool')).toBeInTheDocument()
    expect(screen.queryByText(/estimated request/)).toBeNull()
    expect(screen.queryByText(/Not every unresolved request/)).toBeNull()
    cleanup()

    routes['GET /api/v1/me/budgets'] = (url) => {
      const body = reported(url).body as { budgets: object[] }
      return { body: { ...body, unknown_incomplete: true, budgets: [{ ...body.budgets[0], estimated_requests: 3 }] } }
    }
    mount(<Me />)
    expect(await screen.findByText('3 estimated requests')).toBeInTheDocument()
    expect(screen.getByText(/Not every unresolved request could be read/)).toBeInTheDocument()
  })

  it('keeps a deep-linked top-up closed when budget metadata is unavailable', async () => {
    const budgets = routes['GET /api/v1/me/budgets']
    routes['GET /api/v1/me/budgets'] = () => ({ status: 503, body: { code: 'BUDGETS_UNAVAILABLE' } })
    mount(<Me />, '/me/budgets?request_topup=1&budget_id=eng-payg-daily')
    const panel = within(screen.getByRole('region', { name: 'Personal budgets' }))
    expect(await panel.findByRole('alert')).toHaveTextContent(/load personal budgets/i)
    expect(screen.queryByRole('button', { name: 'Submit top-up request' })).not.toBeInTheDocument()
    routes['GET /api/v1/me/budgets'] = budgets
    fireEvent.click(panel.getByRole('button', { name: 'Retry' }))
    expect(await screen.findByLabelText('Budget')).toHaveValue('eng-payg-daily')
    expect(screen.getByLabelText('Project or cost center (required)')).toBeInTheDocument()
  })

  it('supports ?request_topup=1&budget_id=... deep-linking and submits survey questions cleanly', async () => {
    routes['POST /api/v1/me/top-up-requests'] = (_url, init) => ({
      status: 201,
      body: {
        id: 'tu-created-9',
        tenant_id: 'acme',
        budget_id: 'eng-payg-daily',
        scope_key: CALLER_PRINCIPAL,
        principal_id: CALLER_PRINCIPAL,
        unit: 'cost',
        currency: 'USD',
        requested_amount: '25.00',
        justification: JSON.parse(String(init?.body ?? '{}')).justification ?? 'Sprint release',
        status: 'pending',
        created_at: '2026-12-10T12:01:00Z',
        updated_at: '2026-12-10T12:01:00Z',
        expires_at: '2026-12-11T00:00:00Z',
      },
    })

    mount(<Me />, '/me/budgets?request_topup=1&budget_id=eng-payg-daily')

    const budgetSelect = await screen.findByLabelText('Budget')
    await waitFor(() => expect(budgetSelect).toHaveValue('eng-payg-daily'))
    const project = await screen.findByLabelText('Project or cost center (required)')

    fireEvent.change(screen.getByLabelText('Requested amount'), { target: { value: '25.00' } })
    fireEvent.change(screen.getByLabelText('Justification'), { target: { value: 'Release QA burst' } })

    // Missing required survey answer blocks submit with validation error.
    fireEvent.click(screen.getByRole('button', { name: 'Submit top-up request' }))
    expect(await screen.findByRole('alert')).toHaveTextContent(/Project or cost center/)
    expect(calls.some((c) => c.method === 'POST' && c.url.pathname === '/api/v1/me/top-up-requests')).toBe(false)

    fireEvent.change(project, { target: { value: 'core-ai' } })
    fireEvent.change(screen.getByLabelText('Tracking issue URL'), { target: { value: 'https://issues.example/42' } })
    fireEvent.click(screen.getByRole('button', { name: 'Submit top-up request' }))

    await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.url.pathname === '/api/v1/me/top-up-requests')).toBe(true))
    const post = calls.find((c) => c.method === 'POST' && c.url.pathname === '/api/v1/me/top-up-requests')!
    expect(JSON.parse(String(post.init?.body))).toEqual({
      budget_id: 'eng-payg-daily',
      window_id: 'w-today',
      requested_amount: '25.00',
      justification: 'Release QA burst',
      survey_responses: {
        project_code: 'core-ai',
        ticket: 'https://issues.example/42',
      },
    })
  })

  it('Approvals: Top-up requests tab supports approve override, reject, and enforces self-approval guard', async () => {
    const teamReq = {
      id: 'tu-peer-1',
      tenant_id: 'acme',
      budget_id: 'eng-payg-daily',
      override_group: 'payg-tier',
      scope_key: OTHER_PRINCIPAL,
      principal_id: OTHER_PRINCIPAL,
      principal_display: 'Bob Engineer',
      unit: 'cost',
      currency: 'USD',
      requested_amount: '30.00',
      justification: 'Migration backfill',
      survey_responses: { project_code: 'platform' },
      status: 'pending',
      created_at: '2026-12-10T11:00:00Z',
      updated_at: '2026-12-10T11:00:00Z',
      expires_at: '2026-12-11T00:00:00Z',
      window_end: '2026-12-11T00:00:00Z',
      receipt: { signed: true, key_id: 'sig-1', recorded_at: '2026-12-10T11:00:00Z' },
    }
    const selfReq = {
      ...teamReq,
      id: 'tu-self-2',
      scope_key: CALLER_PRINCIPAL,
      principal_id: CALLER_PRINCIPAL,
      principal_display: 'Alice Dev',
      requested_amount: '50.00',
      justification: 'My own request',
    }
    routes['GET /api/v1/approvals'] = () => ({ body: { approvals: [] } })
    routes['GET /api/v1/top-up-requests'] = () => ({ body: { top_up_requests: [teamReq, selfReq] } })
    routes['POST /api/v1/top-up-requests/tu-peer-1/decide'] = (_url, init) => {
      const payload = JSON.parse(String(init?.body ?? '{}'))
      return {
        body: {
          ...teamReq,
          status: payload.decision === 'approve' ? 'approved' : 'rejected',
          approved_amount: payload.approved_amount ?? teamReq.requested_amount,
          approver_note: payload.note,
        },
      }
    }

    mount(<Approvals />, '/approvals')
    fireEvent.click(screen.getByRole('tab', { name: 'Top-up requests' }))

    const table = await screen.findByRole('table', { name: 'Quota top-up requests' })
    expect(within(table).getByText(/Bob Engineer/)).toBeInTheDocument()
    expect(within(table).getByText('Migration backfill')).toBeInTheDocument()

    // Approve peer request with partial amount override + note
    fireEvent.change(screen.getByLabelText('Approved amount override (optional)'), { target: { value: '20.00' } })
    fireEvent.change(screen.getByLabelText('Decision note (optional)'), { target: { value: 'Approved for phase 1' } })
    fireEvent.click(screen.getByRole('button', { name: 'Approve top-up' }))

    await waitFor(() =>
      expect(calls.some((c) => c.method === 'POST' && c.url.pathname === '/api/v1/top-up-requests/tu-peer-1/decide')).toBe(true),
    )
    const approveCall = calls.find((c) => c.url.pathname === '/api/v1/top-up-requests/tu-peer-1/decide')!
    expect(JSON.parse(String(approveCall.init?.body))).toEqual({
      decision: 'approve',
      approved_amount: '20.00',
      note: 'Approved for phase 1',
    })

    // Reject path
    fireEvent.change(screen.getByLabelText('Decision note (optional)'), { target: { value: 'Exceeds sprint budget' } })
    fireEvent.click(screen.getByRole('button', { name: 'Reject top-up' }))
    await waitFor(() =>
      expect(calls.filter((c) => c.url.pathname === '/api/v1/top-up-requests/tu-peer-1/decide')).toHaveLength(2),
    )
    const rejectCall = calls.filter((c) => c.url.pathname === '/api/v1/top-up-requests/tu-peer-1/decide')[1]!
    expect(JSON.parse(String(rejectCall.init?.body))).toEqual({
      decision: 'reject',
      note: 'Exceeds sprint budget',
    })

    // Inspect self request -> buttons disabled with self-approval reason
    const selfRow = within(table).getByText('My own request').closest('tr')!
    fireEvent.click(within(selfRow).getByRole('button', { name: 'Inspect' }))
    expect(await screen.findByText(/self-approval is forbidden/i)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Approve top-up' })).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Reject top-up' })).toBeDisabled()
  })

  it('surfaces unknown contracted gross/net USD record counts in /me usage stats and tables', async () => {
    routes['GET /api/v1/me/usage'] = () => ({
      body: {
        principal_id: CALLER_PRINCIPAL,
        principal_display: 'Alice Dev',
        bucket: '',
        by_model: [
          {
            key: { model_id: 'claude-sonnet-4' },
            records: 6,
            requests: 6,
            errors: 0,
            denied: 0,
            unknown_status: 0,
            tokens: { input_tokens: 1200, output_tokens: 300 },
            tokens_unknown: {},
            unknown_usage_records: 0,
            cost: [{ currency: 'USD', basis: 'settled', amount: '150000', scale: 6, records: 4 }],
            unknown_cost_records: 2,
            gross_cost_usd: '0.20',
            net_cost_usd: '0.15',
            unknown_gross_cost_records: 2,
            unknown_net_cost_records: 2,
          },
        ],
        by_billing_tier: [],
        by_workflow_loop: [],
        by_window: [],
        totals: {
          key: {},
          records: 6,
          requests: 6,
          errors: 0,
          denied: 0,
          unknown_status: 0,
          tokens: { input_tokens: 1200, output_tokens: 300 },
          tokens_unknown: {},
          unknown_usage_records: 0,
          cost: [{ currency: 'USD', basis: 'settled', amount: '150000', scale: 6, records: 4 }],
          unknown_cost_records: 2,
          gross_cost_usd: '0.20',
          net_cost_usd: '0.15',
          unknown_gross_cost_records: 2,
          unknown_net_cost_records: 2,
        },
        records_scanned: 6,
        truncated: false,
      },
    })

    mount(<Me />)
    fireEvent.click(screen.getByRole('tab', { name: 'Personal usage' }))

    const modelTable = await screen.findByRole('table', { name: 'Personal spend by model' })
    expect(within(modelTable).getByText('USD 0.20 / USD 0.15 (+ 2 unknown)')).toBeInTheDocument()
    expect(screen.getByText('Gross: USD 0.20 · Net: USD 0.15 · + 2 unknown')).toBeInTheDocument()
  })
})
