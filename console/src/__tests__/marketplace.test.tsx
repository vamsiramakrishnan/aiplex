import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import Marketplace from '../pages/Marketplace'
import * as api from '../api/marketplace'
import * as policies from '../api/policies'
import { accessFrom } from '../hooks/useAccess'

const who = vi.hoisted(() => ({ roles: ['admin'] as string[] }))

vi.mock('../hooks/useAccess', async (original) => ({
  ...(await original<typeof import('../hooks/useAccess')>()),
  useAccess: () => accessFrom(who.roles),
}))

vi.mock('../hooks/useAuth', async (original) => ({
  ...(await original<typeof import('../hooks/useAuth')>()),
  useAuth: () => ({
    isAuthenticated: true,
    user: { sub: 'principal-admin', email: 'admin@example.com', groups: ['eng'], roles: who.roles },
  }),
}))

vi.mock('../api/marketplace', async (original) => ({
  ...(await original<typeof import('../api/marketplace')>()),
  listMarketplaceCatalog: vi.fn(),
  getMarketplaceAnalytics: vi.fn(),
}))

vi.mock('../api/policies', async (original) => ({
  ...(await original<typeof import('../api/policies')>()),
  explainPolicy: vi.fn(),
}))

function renderMarketplace() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <Marketplace />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

const catalogPage: api.MarketplaceCatalogPage = {
  entries: [
    {
      plane: 'model',
      id: 'gemini-2.5-pro',
      resource_kind: 'model',
      name: 'Gemini 2.5 Pro',
      owner: { principal_id: 'principal-1' },
      visibility: 'tenant',
      trust_tier: 'verified',
      trust_score: 0.94,
      sample_count: 42,
      distinct_principals: 11,
      distinct_workforce_users: 9,
      tags: { tier: 'reasoning' },
      latest_version: '2.5.0',
    },
    {
      plane: 'tool',
      id: 'search-mcp',
      resource_kind: 'tool-connection',
      name: 'Enterprise Search',
      owner: { principal_id: 'principal-2' },
      visibility: 'shared',
      trust_tier: 'trusted',
      trust_score: null,
      sample_count: 5,
      distinct_principals: null,
      distinct_workforce_users: null,
      tags: { domain: 'search' },
    },
    {
      plane: 'skill',
      id: 'code-review',
      resource_kind: 'skill',
      name: 'Code Review',
      owner: { principal_id: 'principal-3' },
      visibility: 'shared',
      trust_tier: 'provisional',
      trust_score: 0.72,
      sample_count: 15,
      distinct_principals: 6,
      distinct_workforce_users: 4,
      tags: { domain: 'dev' },
    },
    {
      plane: 'agent',
      id: 'triage-bot',
      resource_kind: 'agent',
      name: 'Triage Bot',
      owner: { agent_id: 'agent-triage' },
      visibility: 'shared',
      trust_tier: 'quarantined',
      trust_score: 0.25,
      sample_count: 3,
      distinct_principals: 2,
      distinct_workforce_users: 2,
    },
  ],
  total: 4,
  limit: 50,
  offset: 0,
}

const analyticsReport: api.MarketplaceAnalyticsReport = {
  since: '2026-12-01T00:00:00Z',
  until: '2026-12-08T00:00:00Z',
  truncated: true,
  rows: [
    {
      plane: 'skill',
      resource_kind: 'skill',
      resource_id: 'code-review',
      version: '1.2.0',
      invocations: 20,
      ok_count: 19,
      error_count: 1,
      denied_count: 0,
      unique_principals: 5,
      unique_groups: 2,
      reported_unique_principals: 8,
      latency_p50_ms: 140,
      latency_p95_ms: 480,
      cost: [{ currency: 'USD', basis: 'settled', amount: '1250000', scale: 6, records: 20 }],
      unknown_cost_count: 0,
      activations: {
        reported_activations: 12,
        corroborated_activations: 10,
        corroborated_traces: 9,
        corroborated_principals: 4,
        trigger_explicit: 7,
        trigger_proactive: 4,
        trigger_nested: 1,
        trigger_unknown: 0,
        corroborated_explicit: 6,
        corroborated_proactive: 4,
        corroborated_nested: 0,
        managed_llm_records: 10,
        managed_cost: [{ currency: 'USD', basis: 'estimated', amount: '250000', scale: 6, records: 10 }],
        managed_unknown_cost_records: 0,
      },
    },
    {
      plane: 'model',
      resource_kind: 'model',
      resource_id: 'unpriced-model',
      invocations: 7,
      ok_count: 7,
      error_count: 0,
      denied_count: 0,
      unique_principals: 2,
      unique_groups: 1,
      reported_unique_principals: 0,
      latency_p50_ms: null,
      latency_p95_ms: null,
      cost: [],
      unknown_cost_count: 7,
    },
  ],
  deltas: [
    {
      plane: 'skill',
      asset_id: 'code-review',
      from_version: '1.1.0',
      from_digest: 'sha256:' + 'a'.repeat(64),
      to_version: '1.2.0',
      to_digest: 'sha256:' + 'b'.repeat(64),
      invocations_delta: 8,
      success_rate_delta: 0.05,
      from_p95_ms: 520,
      to_p95_ms: 480,
      notes: 'Lower p95 after caching prompt prefix',
    },
  ],
} as unknown as api.MarketplaceAnalyticsReport

beforeEach(() => {
  vi.resetAllMocks()
  who.roles = ['admin']
  vi.mocked(api.listMarketplaceCatalog).mockResolvedValue(catalogPage)
  vi.mocked(api.getMarketplaceAnalytics).mockResolvedValue(analyticsReport)
  vi.mocked(policies.explainPolicy).mockResolvedValue({
    allowed: false,
    decision: 'deny',
    reason: 'trust_tier_below_minimum',
    message: 'Minimum tier trusted required',
    policy_id: 'pol-1',
    rule_id: 'rule-trust',
  } as unknown as policies.AccessPolicyStackDecision)
})

describe('Marketplace page', () => {
  it('renders catalog across model, tool, skill, and agent planes with unknown adoption counts kept as unknown', async () => {
    renderMarketplace()

    const table = await screen.findByRole('table', { name: 'Marketplace catalog' })
    expect(within(table).getByText('Gemini 2.5 Pro')).toBeInTheDocument()
    expect(within(table).getByText('Enterprise Search')).toBeInTheDocument()
    expect(within(table).getByText('Code Review')).toBeInTheDocument()
    expect(within(table).getByText('Triage Bot')).toBeInTheDocument()

    // Enterprise Search has missing trust_score and distinct_principals -> renders 'unknown', never 0.
    const searchRow = within(table).getByText('Enterprise Search').closest('tr')!
    expect(within(searchRow).getAllByText('unknown').length).toBeGreaterThanOrEqual(2)
    expect(within(searchRow).queryByText('0 principals')).toBeNull()

    // Filter by plane and search query + operator include_unadmitted toggle.
    fireEvent.change(screen.getByLabelText('Plane'), { target: { value: 'skill' } })
    fireEvent.change(screen.getByLabelText('Search'), { target: { value: 'review' } })
    fireEvent.click(screen.getByLabelText('Include unadmitted entries'))
    fireEvent.click(screen.getByRole('button', { name: 'Apply filters' }))

    await waitFor(() => expect(api.listMarketplaceCatalog).toHaveBeenLastCalledWith(expect.objectContaining({
      plane: 'skill',
      q: 'review',
      include_unadmitted: true,
    })))
  })

  it('opens entry details and explains access policy for the entry', async () => {
    renderMarketplace()

    await screen.findByText('Enterprise Search')
    fireEvent.click(screen.getByRole('button', { name: 'Inspect search-mcp' }))
    expect(await screen.findByText(/Admitted to your caller context/)).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Explain policy' }))
    await waitFor(() => expect(policies.explainPolicy).toHaveBeenCalled())
    expect(await screen.findByText(/Policy decision: deny \(trust_tier_below_minimum\)/)).toBeInTheDocument()
    expect(screen.getByText(/Matched rule: pol-1 \/ rule-trust/)).toBeInTheDocument()
  })

  it('shows exact H13 analytics cost totals, corroborated activations, deltas, and truncation without $0.00', async () => {
    renderMarketplace()

    fireEvent.click(screen.getByRole('tab', { name: 'Analytics' }))

    const table = await screen.findByRole('table', { name: 'Marketplace usage analytics' })
    expect(within(table).getByText(/USD 1\.250000 \(settled, 20 records\)/)).toBeInTheDocument()
    expect(within(table).getByText('5 managed')).toBeInTheDocument()
    expect(within(table).getByText('8 reported')).toBeInTheDocument()
    expect(within(table).getByText(/corroborated/)).toBeInTheDocument()
    expect(within(table).getByText(/Attributed LLM cost/)).toBeInTheDocument()

    // Invocations > 0 with unpriced records renders 'unknown', never '$0.00'.
    const unpricedRow = within(table).getByText('unpriced-model').closest('tr')!
    expect(within(unpricedRow).getByText(/unknown \(7 unpriced\)/)).toBeInTheDocument()
    expect(table.textContent).not.toContain('$0.00')

    // Truncated notice and version deltas render cleanly.
    expect(screen.getByText(/truncated/i)).toBeInTheDocument()
    const deltas = screen.getByRole('table', { name: 'Version deltas' })
    expect(within(deltas).getByText('1.1.0')).toBeInTheDocument()
    expect(within(deltas).getByText('1.2.0')).toBeInTheDocument()
    expect(within(deltas).getByText('520 ms → 480 ms')).toBeInTheDocument()
  })

  it('gates analytics tab cleanly for non-operator callers without calling analytics endpoint', async () => {
    who.roles = []
    renderMarketplace()

    await screen.findByText('Gemini 2.5 Pro')
    fireEvent.click(screen.getByRole('tab', { name: 'Analytics' }))
    expect(await screen.findByText(/Marketplace analytics require an operator role/)).toBeInTheDocument()
    expect(api.getMarketplaceAnalytics).not.toHaveBeenCalled()
  })
})
