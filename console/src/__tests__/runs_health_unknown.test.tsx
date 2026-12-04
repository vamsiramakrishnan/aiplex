import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import Runs from '../pages/Runs'
import { runRedrive, getRunsHealth, listCapabilities, listOperatorAudit, listRunBudgets, listRunEffects, listRunObligations, listRuns, type ExecutionRun } from '../api/client'

vi.mock('../hooks/useRunTimelineSSE', () => ({ useRunTimelineSSE: () => ({ events: [], live: false }) }))
vi.mock('../api/client', () => ({
  listCapabilities: vi.fn(), listRuns: vi.fn(), listOperatorAudit: vi.fn(), listRunEffects: vi.fn(), listRunObligations: vi.fn(), listRunBudgets: vi.fn(), getRunsHealth: vi.fn(),
  runRedrive: vi.fn(), runReconcile: vi.fn(), runSignal: vi.fn(), runCancel: vi.fn(), runCompensate: vi.fn(),
}))

const run: ExecutionRun = {
  run_id: 'run-0b19e6d4-aaaa-bbbb-cccc', tenant_id: 'acme', agent_id: 'treasury', plane: 'a2aplex', actor: 'x', subject: 'u@example.com',
  status: 'terminal', started_at: '2026-05-01T10:00:00Z', decisions_count: 1, effects_count: 3, unknown_effects: 1,
  obligations: 2, policy_violations: 1, budget_usd_charged: 0.17, compacted: false,
}
function show() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(<QueryClientProvider client={client}><Runs /></QueryClientProvider>)
}
beforeEach(() => {
  vi.resetAllMocks()
  vi.mocked(listCapabilities).mockResolvedValue({ capabilities: [] })
  vi.mocked(getRunsHealth).mockResolvedValue({ now: '2026-05-01T10:00:00Z' })
  vi.mocked(listRunBudgets).mockResolvedValue({ budgets: [] })
  vi.mocked(listOperatorAudit).mockResolvedValue({ audit: [] })
  vi.mocked(listRunEffects).mockResolvedValue({ effects: [] })
  vi.mocked(listRunObligations).mockResolvedValue({ obligations: [] })
})

describe('Runs: unknown health and filters', () => {
  it('shows omitted health fields as unknown, never as missing', async () => {
    vi.mocked(listRuns).mockResolvedValue({ runs: [] })
    vi.mocked(getRunsHealth).mockResolvedValue({ now: '2026-05-01T10:00:00Z' })
    show()
    expect(await screen.findByText(/number of Tape-backed instances is not available/)).toBeInTheDocument()
    expect(screen.queryByText('missing')).not.toBeInTheDocument()
    expect(screen.getAllByText('unknown').length).toBeGreaterThanOrEqual(2)
  })

  it('shows an error, not missing rows, when the health read fails', async () => {
    vi.mocked(listRuns).mockResolvedValue({ runs: [] })
    vi.mocked(getRunsHealth).mockRejectedValue(new Error('503'))
    show()
    expect(await screen.findByText(/Could not load Tape health: 503/)).toBeInTheDocument()
    expect(screen.queryByText('missing')).not.toBeInTheDocument()
  })

  it('offers to clear filters instead of the setup checklist when filters hide every run', async () => {
    vi.mocked(listRuns).mockResolvedValue({ runs: [] })
    vi.mocked(getRunsHealth).mockResolvedValue({ now: 'x', has_runs: true, tape_instances_count: 1, last_ingest_at: new Date().toISOString() })
    show()
    await screen.findByText('No runs yet')
    fireEvent.change(screen.getByLabelText('Agent ID'), { target: { value: 'nobody' } })
    expect(await screen.findByText('No runs match these filters.')).toBeInTheDocument()
    expect(screen.queryByText('No runs yet')).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Clear filters' }))
    expect(await screen.findByText('No runs yet')).toBeInTheDocument()
  })

  it('lists obligations and denials, and says the budget is a lower bound when a charge is unknown', async () => {
    vi.mocked(listRuns).mockResolvedValue({ runs: [run] })
    vi.mocked(listRunBudgets).mockResolvedValue({ budgets: [
      { seq: 1, payload_json: '{"usd_charged":0.17}' }, { seq: 2, payload_json: '{}' },
    ] as never })
    show()
    const link = await screen.findByRole('button', { name: `Run ${run.run_id}` })
    const row = link.closest('tr') as HTMLElement
    expect(within(row).getByText('2')).toBeInTheDocument()
    fireEvent.click(link)
    await waitFor(() => expect(screen.getByText('at least USD 0.17 (1 charge(s) unknown)')).toBeInTheDocument())
  })
})

describe('Runs: failed operator action', () => {
  it('refreshes the operator audit when an action fails', async () => {
    vi.mocked(listRuns).mockResolvedValue({ runs: [run] })
    vi.mocked(getRunsHealth).mockResolvedValue({ now: 'x', operator_actions_available: true })
    vi.mocked(listCapabilities).mockResolvedValue({ capabilities: [{
      id: 'tape.actions', module: 'platform', enabled: true, configured: true, ready: true, simulated: false, state: 'ready',
    }] })
    vi.mocked(runRedrive).mockRejectedValue(new Error('Bad Gateway'))
    show()
    fireEvent.click(await screen.findByRole('button', { name: `Run ${run.run_id}` }))
    await waitFor(() => expect(listOperatorAudit).toHaveBeenCalledTimes(1))
    const redrive = await screen.findByRole('button', { name: 'Redrive' })
    await waitFor(() => expect(redrive).toBeEnabled())
    fireEvent.click(redrive)
    expect(await screen.findByText(/Redrive failed: Bad Gateway/)).toBeInTheDocument()
    await waitFor(() => expect(vi.mocked(listOperatorAudit).mock.calls.length).toBeGreaterThan(1))
  })
})
