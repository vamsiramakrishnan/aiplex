import { fireEvent, render, screen, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import Runs from '../pages/Runs'
import {
  getRunsHealth, listCapabilities, listOperatorAudit, listRunBudgets, listRunEffects, listRunObligations, listRuns,
  type ExecutionEvent, type ExecutionRun,
} from '../api/client'

const PAYLOAD = '{"tool":"local-tools__echo","args":{"text":"a long payload that cannot fit in one line of the timeline"}}'
const timeline = vi.hoisted(() => ({ events: [] as unknown[] }))
vi.mock('../hooks/useRunTimelineSSE', () => ({ useRunTimelineSSE: () => ({ events: timeline.events, live: true }) }))
vi.mock('../api/client', () => ({
  listRuns: vi.fn(), listOperatorAudit: vi.fn(), listRunEffects: vi.fn(), listRunObligations: vi.fn(), listRunBudgets: vi.fn(),
  listCapabilities: vi.fn(), getRunsHealth: vi.fn(), runRedrive: vi.fn(), runReconcile: vi.fn(), runSignal: vi.fn(), runCancel: vi.fn(), runCompensate: vi.fn(),
}))

const run: ExecutionRun = {
  run_id: 'run-1', tenant_id: 'acme', agent_id: 'treasury', plane: 'a2aplex', actor: 'x', subject: 'u@example.com',
  status: 'running', started_at: '2026-05-01T10:00:00Z', decisions_count: 1, effects_count: 1, unknown_effects: 0,
  obligations: 0, policy_violations: 0, budget_usd_charged: 0, compacted: false,
}

function show() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(<QueryClientProvider client={client}><Runs /></QueryClientProvider>)
}

beforeEach(() => {
  vi.clearAllMocks()
  vi.mocked(listCapabilities).mockResolvedValue({ capabilities: [] })
  timeline.events = [{ run_id: 'run-1', seq: 1, kind: 'effect.confirmed', tool: 'local-tools__echo', scope: 'mcp:tools:local-tools__echo', payload_json: PAYLOAD, timestamp: '2026-05-01T10:00:00Z' } as ExecutionEvent]
  vi.mocked(listRuns).mockResolvedValue({ runs: [run] })
  vi.mocked(listOperatorAudit).mockResolvedValue({ audit: [] })
  vi.mocked(listRunEffects).mockResolvedValue({ effects: [] })
  vi.mocked(listRunObligations).mockResolvedValue({ obligations: [] })
  vi.mocked(listRunBudgets).mockResolvedValue({ budgets: [] })
  vi.mocked(getRunsHealth).mockResolvedValue({ now: '2026-05-01T10:00:00Z' })
})

describe('Runs layout', () => {
  it('stacks the run detail under the list at full width and keeps the selected row marked', async () => {
    show()
    const pick = await screen.findByRole('button', { name: 'Run run-1' })
    fireEvent.click(pick)
    const detail = (await screen.findByRole('heading', { name: 'Timeline' })).closest('section') as HTMLElement
    const list = screen.getByRole('table', { name: 'Runs' })
    expect(list.compareDocumentPosition(detail) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    expect(document.querySelector('[class*="lg:col-span"]')).toBeNull()
    expect(pick).toHaveAttribute('aria-pressed', 'true')
    expect(pick.closest('tr')).toHaveClass('bg-surface')
  })

  it('shows a payload on one truncated line with the full JSON in title, and reads it whole on request', async () => {
    show()
    fireEvent.click(await screen.findByRole('button', { name: 'Run run-1' }))
    const table = await screen.findByRole('table', { name: 'Run timeline' })
    const cell = within(table).getByTitle(PAYLOAD)
    expect(cell).toHaveClass('truncate', 'block')
    expect(cell.closest('td')).toHaveClass('max-w-0')
    expect(within(table).getByText('local-tools__echo · mcp:tools:local-tools__echo')).toHaveClass('whitespace-nowrap')
    fireEvent.click(within(table).getByRole('button', { name: 'View payload of event 1' }))
    expect(within(table).getByLabelText('Payload of event 1')).toHaveTextContent('"text": "a long payload')
    fireEvent.click(within(table).getByRole('button', { name: 'Hide payload of event 1' }))
    expect(within(table).queryByLabelText('Payload of event 1')).not.toBeInTheDocument()
  })
})

describe('Runs operator actions without Tape', () => {
  it('disables the action buttons with the reason when the API says it has no Tape admin client', async () => {
    vi.mocked(getRunsHealth).mockResolvedValue({ now: 'x', operator_actions_available: false } as never)
    show()
    fireEvent.click(await screen.findByRole('button', { name: 'Run run-1' }))
    const redrive = await screen.findByRole('button', { name: /^Redrive/ })
    await vi.waitFor(() => expect(redrive).toHaveAttribute('title', expect.stringContaining('TAPE_URL is not set')))
    expect(redrive).toBeDisabled()
    // The reason is also on screen once, not only in a tooltip.
    expect(screen.getByText('Operator actions need Tape; TAPE_URL is not set on the API server.', { selector: 'p' })).toBeVisible()
  })

  it('keeps the buttons disabled when Tape health is positive but capability is unknown', async () => {
    vi.mocked(getRunsHealth).mockResolvedValue({ now: 'x', operator_actions_available: true })
    show()
    fireEvent.click(await screen.findByRole('button', { name: 'Run run-1' }))
    expect(screen.queryByText(/TAPE_URL is not set/, { selector: 'p' })).not.toBeInTheDocument()
    const redrive = await screen.findByRole('button', { name: 'Redrive' })
    await vi.waitFor(() => expect(redrive).toHaveAttribute('title', 'This action is unavailable on this server.'))
    expect(redrive).toBeDisabled()
  })
})
