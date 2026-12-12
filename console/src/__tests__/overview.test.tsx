import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import Overview from '../pages/Overview'
import * as access from '../hooks/useAccess'
import ConnectWizard from '../components/ConnectWizard'
import { accessLabel } from '../components/SubjectDetailPanel'
import * as api from '../api/overview'
import * as aps from '../api/accessPoints'
import * as usageApi from '../api/usage'
import { connectErrorMessage } from '../api/overview'

vi.mock('../api/overview', async (original) => ({
  ...(await original<typeof import('../api/overview')>()),
  listSubjects: vi.fn(), getSubject: vi.fn(), getAccessPointOverview: vi.fn(), listAllOverviewAccessPoints: vi.fn(), getConnect: vi.fn(), listClientProfiles: vi.fn(),
}))
vi.mock('../api/usage', async (original) => ({ ...(await original<typeof import('../api/usage')>()), usageSummary: vi.fn(), listUsageRecords: vi.fn() }))
vi.mock('../api/accessPoints', async (original) => ({ ...(await original<typeof import('../api/accessPoints')>()), listAccessPoints: vi.fn() }))

const usage = (over: Partial<api.OverviewUsage> = {}): api.OverviewUsage => ({
  requests: 10, records: 10, errors: 0, denied: 0, tokens: { input_tokens: 100, output_tokens: 50 }, tokens_unknown: {}, cost: [{ currency: 'USD', basis: 'settled', amount: '1500', scale: 6 }], unknown_cost_records: 0, ...over,
})
const subject = (over: Partial<api.OverviewSubject> = {}): api.OverviewSubject => ({
  kind: 'agent', id: 'tutor-agent', display_name: 'Tutor', identity: { source: 'workload identity', detail: 'github-actions binding' },
  access_points: ['ide-team'], last_seen: '2026-11-09T10:00:00Z', usage: usage(), known_from: ['registry'], ...over,
})
const page = (over: Partial<api.SubjectPage> = {}): api.SubjectPage => ({
  kind: 'agent', since: '2026-11-08T00:00:00Z', subjects: [subject()], usage_available: true, usage_truncated: false, derived_from: [], limitations: [], ...over,
})
const coverage = (state: api.QuotaCoverage['state'], detail = 'detail text'): api.AccessPointOverview['quota'] => ({ access_point_id: 'x', coverage: { state, detail }, allocations: null })
const apOverview = (id: string, state: api.QuotaCoverage['state'], detail?: string) => ({ quota: { ...coverage(state, detail), access_point_id: id } }) as unknown as api.AccessPointOverview
const listRow = (id: string, state: api.QuotaCoverage['state'], detail: string): api.AccessPointListRow => ({ id, caller_kinds: ['user'], counts: { models: 1, tools: 0, skills: 0 }, quota_coverage: { state, detail } })
const detail = (over: Partial<api.SubjectDetail> = {}): api.SubjectDetail => ({
  kind: 'agent', id: 'tutor-agent', display_name: 'Tutor', identity: { source: 'workload identity', detail: 'binding gh' },
  access_points: [{ id: 'ide-team', admits: 'unknown', reason: 'admitted if a member of a listed group' }],
  access: {
    models: [
      { kind: 'model', name: 'sure-model', access_point_id: 'ide-team', state: 'granted', reasons: [{ type: 'scope', detail: 'has llm:model:sure-model' }] },
      { kind: 'model', name: 'maybe-model', access_point_id: 'ide-team', state: 'unknown', reasons: [{ type: 'role-binding', detail: 'depends on group membership, which is not stored' }] },
      { kind: 'model', name: 'cond-model', access_point_id: 'ide-team', state: 'granted', reasons: [{ type: 'role-binding', ref: 'rb1', detail: 'if member of platform-eng', conditional: true }] },
      { kind: 'model', name: 'no-model', access_point_id: 'ide-team', state: 'not_granted', reasons: [{ type: 'agent-ceiling', detail: 'outside the agent scope ceiling' }] },
    ],
    tools: [], skills: null, scopes_known: false, scopes_note: 'No registered agent resolves this identity.', truncated: false,
  },
  quota: { access_points: [{ access_point_id: 'ide-team', qos_class: 'interactive', coverage: { state: 'uncovered', detail: 'no active binding' }, allocations: { budgets: [], rates: [{ id: 'r1' }], concurrency: null } }], balance: { available: false, reason: 'balances are not tracked per subject' } },
  since: 'x', last_seen: null, usage: usage({ tokens: {}, cost: [] }), usage_by_model: [{ key: { model_id: 'gemini' }, usage: usage({ tokens: {}, cost: [] }) }], usage_by_tool: [], notes: ['a server note'], known_from: [], ...over,
})

let client: QueryClient
function show() {
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(<QueryClientProvider client={client}><MemoryRouter><Overview /></MemoryRouter></QueryClientProvider>)
}
const apiError = (message: string, status: number, code?: string) => Object.assign(new Error(message), { status, code })
const ap = (id: string): aps.AccessPointRecord => ({ id, revision: 1, spec: { id, caller_kinds: ['user'], subjects: {}, models: [{ name: 'm', surface_ref: 's', native_model: 'm' }], qos: { class: 'interactive' } } })

beforeEach(() => {
  vi.resetAllMocks()
  // Only agents have rows, so the Overview opens on the Agents tab.
  vi.mocked(api.listSubjects).mockImplementation(async (kind) => (kind === 'agent' ? page() : page({ kind, subjects: [] })))
  vi.mocked(api.getSubject).mockResolvedValue(detail())
  vi.mocked(aps.listAccessPoints).mockResolvedValue([ap('ide-team'), ap('batch')])
  vi.mocked(api.listAllOverviewAccessPoints).mockResolvedValue([listRow('ide-team', 'uncovered', 'no active quota binding matches'), listRow('batch', 'covered', 'bound')])
  vi.mocked(api.listClientProfiles).mockResolvedValue([{ id: 'codex', name: 'Codex', surface: 'cli', modes: ['gateway'], protocols: ['openai-responses'] }])
  Object.defineProperty(navigator, 'clipboard', { value: { writeText: vi.fn().mockResolvedValue(undefined) }, configurable: true })
})

describe('client setup', () => {
  const empty = { group_by: [], groups: [], records_scanned: 0, truncated: false }
  const record: usageApi.UsageRecord = {
    id: 'ul-1', request_id: 'req-9', tenant_id: 't', access_point_id: 'batch', source: 'managed', plane: 'llmplex',
    model_id: 'mock-gpt', status: 'denied', started_at: '2026-11-08T00:00:00Z', finished_at: '2026-11-08T00:00:01Z',
    latency_ms: 1000, streaming: false, usage: null, requests: 1, cost: { basis: 'unknown' },
  }

  it('starts with a covered access point on an empty ledger and opens the selected client dialog', async () => {
    vi.mocked(usageApi.usageSummary).mockResolvedValue(empty)
    show()
    const setup = within(await screen.findByRole('region', { name: 'Client setup' }))
    const select = setup.getByRole('combobox', { name: 'Access point' })
    expect(select).toHaveValue('batch')
    expect(setup.getByText('Quota covered')).toBeInTheDocument()
    expect(usageApi.listUsageRecords).not.toHaveBeenCalled()
    expect(api.getConnect).not.toHaveBeenCalled()
    expect(api.listAllOverviewAccessPoints).toHaveBeenCalledTimes(1)
    fireEvent.change(select, { target: { value: 'ide-team' } })
    expect(setup.getByText(/Add a matching quota binding/)).toBeInTheDocument()
    expect(setup.getByRole('link', { name: 'Review settings' })).toHaveAttribute('href', '/access-points/ide-team')
    fireEvent.click(setup.getByRole('button', { name: 'Choose client' }))
    expect(await screen.findByRole('dialog', { name: 'Connect a client to ide-team' })).toBeInTheDocument()
  })

  it('checks only managed traffic on demand, keeps denied status and clears the result when the selection changes', async () => {
    vi.mocked(usageApi.usageSummary).mockResolvedValue(empty)
    vi.mocked(usageApi.listUsageRecords).mockResolvedValue({ records: [record] })
    show()
    const setup = within(await screen.findByRole('region', { name: 'Client setup' }))
    fireEvent.click(setup.getByRole('button', { name: 'Check latest request' }))
    expect(await setup.findByText('req-9')).toBeInTheDocument()
    expect(setup.getByText('denied')).toHaveAttribute('data-status-outcome', 'denied')
    expect(usageApi.listUsageRecords).toHaveBeenCalledWith({ access_point_id: 'batch', source: 'managed', since: expect.any(String) }, 1)
    fireEvent.change(setup.getByLabelText('Access point'), { target: { value: 'ide-team' } })
    expect(setup.queryByText('req-9')).toBeNull()
    fireEvent.change(screen.getByLabelText('Time range'), { target: { value: '7d' } })
    expect(setup.getByRole('link', { name: 'View managed requests' })).toHaveAttribute('href', '/usage?access_point_id=ide-team&source=managed&since=7d')
    fireEvent.click(setup.getByRole('button', { name: 'Check latest request' }))
    expect(await setup.findByText(/returned record does not match/)).toBeInTheDocument()
    expect(setup.queryByText('req-9')).toBeNull()
  })

  it('looks up a specific managed request, rejects mismatched results and clears stale evidence', async () => {
    vi.mocked(usageApi.usageSummary).mockResolvedValue(empty)
    vi.mocked(usageApi.listUsageRecords).mockResolvedValue({ records: [record] })
    show()
    const setup = within(await screen.findByRole('region', { name: 'Client setup' }))
    const input = setup.getByLabelText('Request ID (optional)')
    fireEvent.change(input, { target: { value: 'Bearer not-an-id' } })
    expect(setup.getByRole('button', { name: 'Check request ID' })).toBeDisabled()
    expect(setup.queryByRole('link', { name: 'View managed requests' })).toBeNull()
    fireEvent.change(input, { target: { value: 'req-7' } })
    expect(usageApi.listUsageRecords).not.toHaveBeenCalled()
    fireEvent.click(setup.getByRole('button', { name: 'Check request ID' }))
    expect(await setup.findByText(/returned record does not match/)).toBeInTheDocument()
    expect(setup.queryByText('req-9')).toBeNull()
    fireEvent.change(input, { target: { value: ' req-9 ' } })
    fireEvent.click(setup.getByRole('button', { name: 'Check request ID' }))
    expect(await setup.findByText('req-9')).toBeInTheDocument()
    expect(usageApi.listUsageRecords).toHaveBeenLastCalledWith(expect.objectContaining({ request_id: 'req-9' }), 1)
    expect(setup.getByRole('link', { name: 'View managed requests' }).getAttribute('href')).toContain('request_id=req-9')
    fireEvent.change(input, { target: { value: 'req-8' } })
    expect(setup.queryByText('req-9')).toBeNull()
    fireEvent.change(setup.getByLabelText('Access point'), { target: { value: 'ide-team' } })
    expect(setup.getByLabelText('Request ID (optional)')).toHaveValue('')
  })

  it('distinguishes a failed ledger scan, a partial page and an empty result', async () => {
    vi.mocked(usageApi.usageSummary).mockRejectedValue(apiError('ledger unavailable', 503))
    vi.mocked(usageApi.listUsageRecords)
      .mockRejectedValueOnce(apiError('ledger unavailable', 503))
      .mockResolvedValueOnce({ records: [], next_cursor: 'older' })
      .mockResolvedValueOnce({ records: [] })
    show()
    fireEvent.click(await screen.findByRole('button', { name: 'Set up a client' }))
    const setup = within(screen.getByRole('region', { name: 'Client setup' }))
    fireEvent.click(setup.getByRole('button', { name: 'Check latest request' }))
    expect(await setup.findByRole('alert')).toHaveTextContent('ledger unavailable')
    fireEvent.click(setup.getByRole('button', { name: 'Retry' }))
    expect(await setup.findByText(/No match on this page/)).toBeInTheDocument()
    fireEvent.click(setup.getByRole('button', { name: 'Check latest request' }))
    expect(await setup.findByText(/No matching record yet/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Hide setup' }))
    expect(screen.queryByRole('region', { name: 'Client setup' })).toBeNull()
  })

  it('offers the test command only on the local access point in verified development mode', async () => {
    const posture = { storage_backend: 'memory', iap_enabled: false, otel_traces_exported: false, otel_metrics_exported: false, otel_logs_exported: false, development_mode: true }
    const session = vi.spyOn(access, 'useAccess').mockReturnValue(access.accessFrom(['admin'], [], { platform: posture }))
    try {
      vi.mocked(api.listAllOverviewAccessPoints).mockResolvedValue([listRow('batch', 'covered', ''), listRow('local', 'not_required', '')])
      vi.mocked(usageApi.usageSummary).mockResolvedValue(empty)
      show()
      const setup = within(await screen.findByRole('region', { name: 'Client setup' }))
      expect(setup.getByLabelText('Access point')).toHaveValue('local')
      fireEvent.click(setup.getByRole('button', { name: 'Copy local test command' }))
      expect(navigator.clipboard.writeText).toHaveBeenCalledWith('aiplex dev try')
      fireEvent.change(setup.getByLabelText('Access point'), { target: { value: 'batch' } })
      expect(setup.queryByText('aiplex dev try')).toBeNull()
      session.mockReturnValue(access.accessFrom(['admin']))
      fireEvent.change(screen.getByLabelText('Time range'), { target: { value: '7d' } })
      fireEvent.change(setup.getByLabelText('Access point'), { target: { value: 'local' } })
      expect(setup.queryByText('aiplex dev try')).toBeNull()
    } finally { session.mockRestore() }
  })

  it.each(['admin', 'deployer'])('shows the first access point action for a %s with the correct permissions', async role => {
    const session = vi.spyOn(access, 'useAccess').mockReturnValue(access.accessFrom([role]))
    try {
      vi.mocked(api.listAllOverviewAccessPoints).mockResolvedValue([])
      vi.mocked(aps.listAccessPoints).mockResolvedValue([])
      vi.mocked(usageApi.usageSummary).mockResolvedValue(empty)
      show()
      const action = await screen.findByRole(role === 'admin' ? 'link' : 'button', { name: 'Create access point' })
      if (role === 'admin') expect(action).toHaveAttribute('href', '/access-points/new')
      else expect(action).toBeDisabled()
      expect(screen.queryByRole('region', { name: 'Client setup' })).toBeNull()
    } finally { session.mockRestore() }
  })
})

describe('subject tabs', () => {
  it('shows who, how they authenticate, access points, last seen, requests, tokens and cost', async () => {
    show()
    const row = (await screen.findByText('Tutor')).closest('tr')!
    expect(within(row).getByText('workload identity')).toBeInTheDocument()
    expect(within(row).getByTitle(/github-actions binding/)).toBeInTheDocument()  // the long explanation is the tooltip
    expect(within(row).getByText('ide-team')).toBeInTheDocument()
    expect(within(row).getByText('10')).toBeInTheDocument()
    expect(within(row).getByText('100 in · 50 out')).toBeInTheDocument()
    expect(within(row).getByText(/tutor-agent/)).toBeInTheDocument()  // the ID sits under the name, with the kind
    expect(within(row).getByText('USD 0.001500')).toBeInTheDocument()
    expect(api.listSubjects).toHaveBeenCalledWith('agent', '24h', '')
  })

  it('never shows tokens, cost or usage that was not reported as zero', async () => {
    vi.mocked(api.listSubjects).mockResolvedValue(page({ subjects: [
      subject({ id: 'a', display_name: undefined, usage: usage({ tokens: {}, cost: [], unknown_cost_records: 0 }) }),
      subject({ id: 'b', display_name: undefined, usage: usage({ tokens: { input_tokens: 0, output_tokens: 0 }, tokens_unknown: { output_tokens: 3 }, requests: 0, records: 4 }) }),
      subject({ id: 'c', display_name: undefined, usage: null }),
    ] }))
    show()
    const a = (await screen.findByText('a')).closest('tr')!
    expect(within(a).getAllByText('unknown')).toHaveLength(2)    // tokens and cost; requests were reported
    const b = screen.getByText('b').closest('tr')!
    expect(b).toHaveTextContent('0 in · 0 out')
    expect(b).toHaveTextContent('Output +3 records unreported')  // reported zero stays 0, missing is flagged
    const c = screen.getByText('c').closest('tr')!
    expect(within(c).getAllByText('unknown').length).toBeGreaterThanOrEqual(3)
  })

  it('treats a ledger that is not configured as unknown, and shows server limitations and truncation', async () => {
    vi.mocked(api.listSubjects).mockResolvedValue(page({
      kind: 'user', usage_available: false, usage_truncated: true,
      limitations: ['Users are derived from access points and usage; there is no user directory.'],
      subjects: [subject({ kind: 'user', id: 'u1', display_name: undefined, last_seen: null })],
    }))
    show()
    fireEvent.click(await screen.findByRole('tab', { name: 'Users' }))
    expect(await screen.findByText(/there is no user directory/)).toBeInTheDocument()
    expect(screen.getByText(/Usage is truncated/)).toBeInTheDocument()
    expect(screen.getByText(/ledger is not configured/)).toBeInTheDocument()
    const row = screen.getByText('u1').closest('tr')!
    expect(row).not.toHaveTextContent('never seen')       // unknown, not "never"
    expect(row).toHaveTextContent('unknown')
    expect(api.listSubjects).toHaveBeenCalledWith('user', '24h', '')
  })

  it('does not fold costs of different currencies together', async () => {
    vi.mocked(api.listSubjects).mockImplementation(async (kind) => kind !== 'agent' ? page({ kind, subjects: [] }) : page({ subjects: [subject({ usage: usage({ cost: [
      { currency: 'USD', basis: 'settled', amount: '100', scale: 2 }, { currency: 'EUR', basis: 'estimated', amount: '5', scale: 2 },
    ], unknown_cost_records: 2 }) })] }))
    show()
    const row = (await screen.findByText('Tutor')).closest('tr')!
    expect(row).toHaveTextContent('USD 1.00')
    expect(row).toHaveTextContent('EUR 0.05')
    expect(row).toHaveTextContent('+2 records unpriced')
  })

  it('pages with the server cursor and passes the chosen range', async () => {
    vi.mocked(api.listSubjects).mockImplementation(async (kind, _since, cursor) => kind !== 'agent' ? page({ kind, subjects: [] }) : cursor === 'abc' ? page({ subjects: [subject({ id: 'second', display_name: undefined })] }) : page({ next_cursor: 'abc' }))
    show()
    await screen.findByText('Tutor')
    fireEvent.click(screen.getByRole('button', { name: 'Next' }))
    expect(await screen.findByText('second')).toBeInTheDocument()
    expect(api.listSubjects).toHaveBeenLastCalledWith('agent', '24h', 'abc')
    fireEvent.click(screen.getByRole('button', { name: 'Previous' }))
    await screen.findByText('Tutor')
    fireEvent.change(screen.getByLabelText('Time range'), { target: { value: '7d' } })
    await waitFor(() => expect(api.listSubjects).toHaveBeenLastCalledWith('agent', '7d', ''))
  })

  it('shows a forbidden state for viewers', async () => {
    vi.mocked(api.listSubjects).mockRejectedValue(apiError('forbidden', 403))
    show()
    expect(await screen.findByText(/administrators and deployers only/)).toBeInTheDocument()
  })

  it('explains an empty tab', async () => {
    vi.mocked(api.listSubjects).mockImplementation(async (kind) => page({ kind, subjects: [] }))
    show()
    // Nothing has rows anywhere: the Overview opens on Users.
    expect(await screen.findByText(/No users found/)).toBeInTheDocument()
  })
})

describe('subject detail', () => {
  const open = async () => {
    show()
    fireEvent.click(await screen.findByRole('button', { name: 'Details for tutor-agent' }))
    return screen.findByRole('complementary', { name: 'Details for tutor-agent' })
  }

  it('renders unknown and conditional access honestly, never as granted', async () => {
    const panel = await open()
    const models = await within(panel).findByRole('table', { name: 'Models' })
    const state = (name: string) => within(within(models).getByText(name).closest('tr')!)
    expect(state('sure-model').getByText('Granted')).toBeInTheDocument()
    expect(state('maybe-model').getByText('Unknown')).toBeInTheDocument()
    expect(state('maybe-model').queryByText('Granted')).toBeNull()
    expect(state('maybe-model').getByText(/depends on group membership/)).toBeInTheDocument()
    expect(state('cond-model').getByText('Conditional')).toBeInTheDocument()
    expect(state('cond-model').queryByText('Granted')).toBeNull()
    expect(state('cond-model').getByText('conditional')).toBeInTheDocument()
    expect(state('cond-model').getByText(/if member of platform-eng/)).toBeInTheDocument()
    expect(state('no-model').getByText('Not granted')).toBeInTheDocument()
    // admission is unknown too
    // the row's access badge and the admission badge
    expect(within(panel).getAllByText('Unknown')).toHaveLength(2)
    expect(within(panel).getByText(/shown as unknown, not as granted/)).toBeInTheDocument()
  })

  it('shows quota coverage, allocations and the reason a balance is unavailable', async () => {
    const panel = await open()
    const quota = await within(panel).findByRole('region', { name: 'Quota' })
    expect(within(quota).getByText(/uncovered/)).toBeInTheDocument()
    expect(within(quota).getByText(/0 budgets, 1 rate limit, 0 concurrency limits/)).toBeInTheDocument()
    expect(within(quota).getByText(/Balance unavailable: balances are not tracked per subject/)).toBeInTheDocument()
  })

  it('says allocations are unknown, not zero, when no quota policy is visible', async () => {
    vi.mocked(api.getSubject).mockResolvedValue(detail({ quota: { access_points: [{ access_point_id: 'ide-team', qos_class: 'interactive', coverage: { state: 'unknown', detail: 'no policy' }, allocations: { budgets: [], rates: [], concurrency: [] } }], balance: { available: false, reason: 'x' } } }))
    const panel = await open()
    const quota = await within(panel).findByRole('region', { name: 'Quota' })
    expect(within(quota).getByText(/Allocations: unknown \(no quota policy is visible to this server\)/)).toBeInTheDocument()
    expect(within(quota).queryByText(/0 budgets/)).toBeNull()
  })

  it('shows unknown usage as unknown in the detail too, plus identity and notes', async () => {
    const panel = await open()
    const u = await within(panel).findByRole('region', { name: 'Usage' })
    expect(within(u).getAllByText('unknown').length).toBeGreaterThanOrEqual(2)  // tokens and cost
    const byModel = within(u).getByRole('table', { name: 'Usage by model' })
    expect(within(byModel).getByText('gemini').closest('tr')).toHaveTextContent('unknown')
    expect(within(panel).getByText('a server note')).toBeInTheDocument()
    expect(within(panel).getByText(/never seen in ledger/)).toBeInTheDocument()
    expect(api.getSubject).toHaveBeenCalledWith('agent', 'tutor-agent', '24h')
  })

  it('accessLabel guards the granted label', () => {
    expect(accessLabel({ state: 'granted', reasons: [] }).text).toBe('Granted')
    expect(accessLabel({ state: 'granted', reasons: [{ type: 'a', conditional: true }, { type: 'b', conditional: true }] }).text).toBe('Conditional')
    expect(accessLabel({ state: 'granted', reasons: [{ type: 'a', conditional: true }, { type: 'b' }] }).text).toBe('Granted')
    expect(accessLabel({ state: 'unknown', reasons: [{ type: 'a' }] }).text).toBe('Unknown')
    expect(accessLabel({ state: 'unknown', reasons: null }).text).toBe('Unknown')
  })

  it('shows a detail error', async () => {
    vi.mocked(api.getSubject).mockRejectedValue(apiError('boom', 500))
    show()
    fireEvent.click(await screen.findByRole('button', { name: 'Details for tutor-agent' }))
    expect(await screen.findByText(/Could not load details: boom/)).toBeInTheDocument()
  })
})

describe('summary figures', () => {
  const group = (over: Partial<usageApi.SummaryGroup> = {}): usageApi.SummaryGroup => ({
    key: {}, records: 12, requests: 10, errors: 1, denied: 2, unknown_status: 0, tokens: {}, tokens_unknown: {}, unknown_usage_records: 0, cost: [], unknown_cost_records: 3, ...over,
  })
  it('preserves unknown caller totals and marks incomplete request and pricing counts', async () => {
    vi.mocked(api.listSubjects).mockImplementation(async kind => {
      if (kind === 'client') throw apiError('service unavailable', 503)
      return page({ kind })
    })
    vi.mocked(usageApi.usageSummary).mockResolvedValue({
      group_by: [], records_scanned: 20, truncated: false,
      groups: [group({ unknown_cost_records: 0 }), group({ requests: undefined, unknown_cost_records: undefined })],
    })
    show()
    const totals = within(screen.getByRole('region', { name: 'Summary' }))
    expect(await totals.findByText('10+')).toBeInTheDocument()
    expect(totals.getByText('Tracked callers').closest('div')).toHaveTextContent('Tracked callersunknown')
    expect(totals.getByText('Unpriced records').closest('div')).toHaveTextContent('Some pricing counts are unknown')
    expect(screen.queryByRole('region', { name: 'Client setup' })).toBeNull()
  })

  it('shows a retryable breakdown error instead of reporting an empty ledger', async () => {
    vi.mocked(usageApi.usageSummary).mockImplementation(async (_, fields) => {
      if (fields.includes('billing_tier')) throw apiError('billing data unavailable', 503)
      return { group_by: [], groups: [group()], records_scanned: 12, truncated: false }
    })
    show()
    fireEvent.click(screen.getByRole('button', { name: 'Show FinOps breakdown' }))
    const breakdown = within(screen.getByRole('region', { name: 'FinOps breakdown' }))
    expect(await breakdown.findByRole('alert')).toHaveTextContent('billing data unavailable')
    expect(breakdown.getByRole('button', { name: 'Retry' })).toBeInTheDocument()
    expect(breakdown.queryByText(/No usage recorded/)).toBeNull()
  })

  it('takes traffic, denials and unpriced records from one ledger summary, not from the caller lists', async () => {
    vi.mocked(usageApi.usageSummary).mockResolvedValue({ group_by: [], groups: [group()], records_scanned: 12, truncated: false })
    // Every list reports the same request: summing the lists would triple it.
    vi.mocked(api.listSubjects).mockImplementation(async (kind) => page({ kind, subjects: [subject({ id: `${kind}-1` })] }))
    show()
    const traffic = (await screen.findByText(/Requests \(24h\)/)).closest('div')!
    await waitFor(() => expect(traffic).toHaveTextContent(/^Requests \(24h\)10/))
    expect(traffic).toHaveTextContent('2 denied · 1 error')
    const unpriced = screen.getByText('Unpriced records').closest('div')!
    expect(unpriced).toHaveTextContent('3')
    expect(unpriced).toHaveTextContent('of 12 records. Import prices')
    expect(screen.getByRole('link', { name: 'Import prices' })).toHaveAttribute('href', '/usage#model-prices')
    expect(usageApi.usageSummary).toHaveBeenCalledWith(expect.objectContaining({ since: expect.any(String) }), [])
  })

  it('shows unknown with the reason when the usage summary cannot be loaded', async () => {
    vi.mocked(usageApi.usageSummary).mockRejectedValue(new Error('503 Service Unavailable'))
    show()
    const traffic = (await screen.findByText(/Requests \(24h\)/)).closest('div')!
    await waitFor(() => expect(traffic).toHaveTextContent('Could not load usage: 503 Service Unavailable'))
    expect(traffic).toHaveTextContent('unknown')
  })
})

describe('denied requests', () => {
  it('links the denied banner to the usage records filtered to denied requests, not to the audit log', async () => {
    vi.mocked(usageApi.usageSummary).mockResolvedValue({ group_by: [], groups: [{ key: {}, records: 12, requests: 10, errors: 1, denied: 2, unknown_status: 0, tokens: {}, tokens_unknown: {}, unknown_usage_records: 0, cost: [], unknown_cost_records: 0 }], records_scanned: 12, truncated: false })
    show()
    const link = await screen.findByRole('link', { name: 'Show denied requests' })
    expect(link).toHaveAttribute('href', '/usage?status=denied&since=24h')
    expect(link.closest('[class*="status-denied"]')).toHaveTextContent('2 requests denied in this window.')
    expect(screen.queryByRole('link', { name: 'Inspect audit log' })).toBeNull()
  })

  it('says where users come from in plain words and shows an unrecognised source as received', async () => {
    vi.mocked(api.listSubjects).mockResolvedValue(page({
      kind: 'user', derived_from: ['access-point subjects.principals', 'usage ledger (caller_kind=user) within the window', 'some future source'],
      subjects: [subject({ kind: 'user', id: 'u1', display_name: undefined })],
    }))
    show()
    fireEvent.click(await screen.findByRole('tab', { name: 'Users' }))
    fireEvent.click(await screen.findByText('Which users appear here?'))
    expect(screen.getByText(/This list uses/)).toHaveTextContent('This list uses access point principals, usage records of user callers in this range, some future source.')
  })
})

describe('access point strip', () => {
  it('flags uncovered access points prominently and shows each one coverage', async () => {
    show()
    const alert = await screen.findByText(/reject/, { selector: 'strong' })
    expect(alert.closest('[role="alert"]')).toHaveTextContent(/ide-team/)
    expect(alert.closest('[role="alert"]')).not.toHaveTextContent(/batch/)
    const ideCoverage = await screen.findByLabelText('Quota coverage for ide-team')
    expect(ideCoverage).toHaveTextContent('Quota uncovered: requests are rejected')
    expect(ideCoverage).toHaveTextContent('no active quota binding matches')
    expect(await screen.findByLabelText('Quota coverage for batch')).toHaveTextContent('Quota covered')
    // A covered access point carries its sentence in the badge's title, not under it.
    expect(screen.getByLabelText('Quota coverage for batch').querySelector('p')).toBeNull()
    expect(ideCoverage.querySelector('p')).not.toBeNull()
    // One list call for the whole strip, never one detail call per access point.
    expect(api.listAllOverviewAccessPoints).toHaveBeenCalledTimes(1)
    expect(api.getAccessPointOverview).not.toHaveBeenCalled()
  })

  it('does not call an access point covered when the overview list call fails', async () => {
    vi.mocked(api.listAllOverviewAccessPoints).mockRejectedValue(apiError('nope', 500))
    show()
    expect(await screen.findAllByText(/Quota coverage unknown/)).toHaveLength(2)
    expect(screen.queryByText('Quota covered')).toBeNull()
    expect(screen.queryByText(/uncovered/)).toBeNull()
  })

  it('opens the connect wizard from a card', async () => {
    show()
    fireEvent.click(await screen.findByRole('button', { name: 'Connect a client to batch' }))
    expect(await screen.findByRole('dialog', { name: 'Connect a client to batch' })).toBeInTheDocument()
  })
})

const connect: api.ConnectInfo = {
  access_point_id: 'ide-team', client: 'codex',
  base_urls: { openai: 'https://aiplex.example.com/ap/ide-team/v1' }, models: [{ name: 'gpt', protocols: ['openai-responses'] }],
  mcp_url: 'https://aiplex.example.com/ap/ide-team/mcp', mcp_catalog_url: 'https://aiplex.example.com/ap/ide-team/v0.1/servers',
  auth: { scheme: 'Bearer', header: 'Authorization', token_env: 'AIPLEX_TOKEN', caller_kinds: ['user'], steps: ['Sign in with your organisation account'] },
  snippets: [{ title: 'Codex config', language: 'toml', content: 'model_provider = "aiplex"' }], notes: ['Snippets read the token from $AIPLEX_TOKEN'],
}

describe('connect wizard', () => {
  const wizard = () => render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><ConnectWizard accessPointId="ide-team" onClose={() => {}} /></QueryClientProvider>)

  it('picks a profile, then shows URLs, auth steps, snippets and notes with copy buttons', async () => {
    vi.mocked(api.getConnect).mockResolvedValue(connect)
    wizard()
    const select = await screen.findByRole('combobox', { name: 'Harness or client' })
    await waitFor(() => expect(within(select).getAllByRole('option').map(o => o.textContent)).toEqual(['Generic API or MCP client', 'Branchyard (model gateway)', 'Codex']))
    fireEvent.change(select, { target: { value: 'codex' } })
    fireEvent.click(screen.getByRole('button', { name: 'Show connection details' }))
    const details = await screen.findByLabelText('Connection details')
    expect(api.getConnect).toHaveBeenCalledWith('ide-team', 'codex')
    expect(within(details).getByText('https://aiplex.example.com/ap/ide-team/v1')).toBeInTheDocument()
    expect(within(details).getByText('https://aiplex.example.com/ap/ide-team/mcp')).toBeInTheDocument()
    expect(within(details).getByText('https://aiplex.example.com/ap/ide-team/v0.1/servers')).toBeInTheDocument()
    expect(within(details).getByText('Sign in with your organisation account')).toBeInTheDocument()
    expect(within(details).getByText('model_provider = "aiplex"')).toBeInTheDocument()
    expect(within(details).getByText('Authorization', { selector: 'code' })).toBeInTheDocument()
    expect(within(details).getByText('$AIPLEX_TOKEN', { selector: 'code' })).toBeInTheDocument()
    expect(within(details).getByText(/Snippets read the token/)).toBeInTheDocument()
    fireEvent.click(within(details).getByRole('button', { name: 'Copy code for Codex config' }))
    await waitFor(() => expect(navigator.clipboard.writeText).toHaveBeenCalledWith('model_provider = "aiplex"'))
    fireEvent.click(within(details).getByRole('button', { name: 'Copy MCP URL' }))
    await waitFor(() => expect(navigator.clipboard.writeText).toHaveBeenCalledWith(connect.mcp_url))
  })

  it.each([
    [422, 'CLIENT_NOT_APPLICABLE', 'no model reaches this client', /cannot be connected to this access point: no model reaches this client/],
    [404, 'UNKNOWN_CLIENT', 'client must be one of: generic, codex', /Not found: client must be one of/],
    [409, 'PUBLIC_URL_REQUIRED', 'public URL is not set', /no public URL configured.*public URL is not set/],
    [403, 'FORBIDDEN', 'nope', /do not have access to connection details for this access point/],
  ])('explains a %i error with the server message', async (status, code, message, expected) => {
    vi.mocked(api.getConnect).mockRejectedValue(apiError(message, status, code))
    wizard()
    fireEvent.click(await screen.findByRole('button', { name: 'Show connection details' }))
    expect(await screen.findByRole('alert')).toHaveTextContent(expected)
    expect(connectErrorMessage(apiError(message, status, code))).toMatch(expected)
  })

  it('lists the Bedrock and WebSocket endpoints the connect response provides', async () => {
    vi.mocked(api.getConnect).mockResolvedValue({
      ...connect, client: 'generic',
      endpoints: [
        { protocol: 'bedrock-converse', transport: 'http', url: 'https://aiplex.example.com/ap/ide-team/model/{model}/converse', label: 'Converse', models: ['claude'] },
        { protocol: 'openai-realtime', transport: 'websocket', url: 'wss://aiplex.example.com/ap/ide-team/v1/realtime', label: 'OpenAI Realtime', query: ['model'], models: ['voice'] },
      ],
    })
    wizard()
    fireEvent.click(await screen.findByRole('button', { name: 'Show connection details' }))
    const details = await screen.findByLabelText('Connection details')
    expect(within(details).getByText('https://aiplex.example.com/ap/ide-team/model/{model}/converse')).toBeInTheDocument()
    const ws = 'wss://aiplex.example.com/ap/ide-team/v1/realtime?model={model}'
    expect(within(details).getByText(ws)).toBeInTheDocument()
    fireEvent.click(within(details).getByRole('button', { name: 'Copy OpenAI Realtime (websocket) URL' }))
    await waitFor(() => expect(navigator.clipboard.writeText).toHaveBeenCalledWith(ws))
  })

  it('still offers generic when profiles cannot be loaded', async () => {
    vi.mocked(api.listClientProfiles).mockRejectedValue(apiError('boom', 500))
    vi.mocked(api.getConnect).mockResolvedValue({ ...connect, client: 'generic' })
    wizard()
    expect(await screen.findByText(/Could not load client profiles/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Show connection details' }))
    expect(await screen.findByLabelText('Connection details')).toBeInTheDocument()
    expect(api.getConnect).toHaveBeenCalledWith('ide-team', 'generic')
  })
})

describe('opening a caller', () => {
  it('opens the details through the caller name, with no separate Details column', async () => {
    show()
    const open = await screen.findByRole('button', { name: 'Details for tutor-agent' })
    expect(open).toHaveTextContent('Tutor')
    expect(within(open.closest('table')!).queryByRole('columnheader', { name: 'Actions' })).toBeNull()
    fireEvent.click(open)
    expect(await screen.findByRole('complementary', { name: 'Details for tutor-agent' })).toBeInTheDocument()
  })
})
