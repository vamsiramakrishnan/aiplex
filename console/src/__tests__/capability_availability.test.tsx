import { act, fireEvent, render, renderHook, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { ReactNode } from 'react'
import Deploy from '../pages/Deploy'
import Runs from '../pages/Runs'
import { capabilityDecision, useCapability } from '../hooks/useCapability'
import {
  listCapabilities, getCatalog, deployInstance, applyManifest, listRuns, getRunsHealth,
  listOperatorAudit, listRunEffects, listRunObligations, listRunBudgets,
  runCancel, runCompensate, runRedrive, type CapabilityAvailability,
} from '../api/client'

vi.mock('../api/client', () => ({
  listCapabilities: vi.fn(), getCatalog: vi.fn(), deployInstance: vi.fn(), applyManifest: vi.fn(),
  listRuns: vi.fn(), listOperatorAudit: vi.fn(), listRunEffects: vi.fn(),
  listRunObligations: vi.fn(), listRunBudgets: vi.fn(), getRunsHealth: vi.fn(),
  runRedrive: vi.fn(), runReconcile: vi.fn(), runSignal: vi.fn(), runCancel: vi.fn(), runCompensate: vi.fn(),
}))
vi.mock('../hooks/useModules', () => ({ useModules: () => ({ enabled: [{ name: 'llmplex' }], loading: false, error: null }) }))
vi.mock('../hooks/useRunTimelineSSE', () => ({ useRunTimelineSSE: () => ({ events: [], live: false }) }))

const live = (id: string): CapabilityAvailability => ({ id, module: 'platform', enabled: true, configured: true, ready: true, simulated: false, state: 'ready' })
const unavailable = (id: string): CapabilityAvailability => ({ ...live(id), configured: false, ready: false, state: 'unavailable', reason: 'The backend is not configured.' })
const simulated = (id: string): CapabilityAvailability => ({ ...unavailable(id), simulated: true, state: 'simulated', reason: 'Development simulation; no live backend action.' })

function harness() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  const Wrapper = ({ children }: { children: ReactNode }) => <MemoryRouter initialEntries={['/deploy?plane=llmplex&template=t1']}><QueryClientProvider client={client}>{children}</QueryClientProvider></MemoryRouter>
  return { client, Wrapper }
}

beforeEach(() => {
  vi.resetAllMocks()
  vi.mocked(listCapabilities).mockResolvedValue({ capabilities: [] })
  vi.mocked(getCatalog).mockResolvedValue({ templates: [{ id: 't1', name: 'Template', plane: 'llmplex', source: 'test', description: 'test' }], total: 1, page: 0, page_size: 20 } as never)
  vi.mocked(deployInstance).mockResolvedValue({ id: 'instance-1', status: 'provisioning' } as never)
  vi.mocked(applyManifest).mockResolvedValue({ applied: 1, failed: [] })
  vi.mocked(listRuns).mockResolvedValue({ runs: [{ run_id: 'run-1', status: 'terminal', tenant_id: 'acme', agent_id: 'agent-1', started_at: '2026-12-04T00:00:00Z' }] } as never)
  vi.mocked(getRunsHealth).mockResolvedValue({ now: '2026-12-04T00:00:00Z', operator_actions_available: true })
  vi.mocked(listOperatorAudit).mockResolvedValue({ audit: [] })
  vi.mocked(listRunEffects).mockResolvedValue({ effects: [] })
  vi.mocked(listRunObligations).mockResolvedValue({ obligations: [] })
  vi.mocked(listRunBudgets).mockResolvedValue({ budgets: [] })
})

describe('capability availability', () => {
  it('keeps unknown or contradictory states closed while distinguishing development simulation', () => {
    expect(capabilityDecision(undefined).allowed).toBe(false)
    expect(capabilityDecision({ ...live('x'), enabled: false }).allowed).toBe(false)
    expect(capabilityDecision({ ...live('x'), configured: false }).allowed).toBe(false)
    expect(capabilityDecision({ ...live('x'), simulated: true }).allowed).toBe(false)
    expect(capabilityDecision(simulated('x'))).toMatchObject({ allowed: true, simulated: true })
  })

  it('fails closed on discovery errors and cancels discovery when its consumer unmounts', async () => {
    vi.mocked(listCapabilities).mockRejectedValueOnce(new Error('offline'))
    const { Wrapper } = harness()
    const first = renderHook(() => useCapability('deployment.instances'), { wrapper: Wrapper })
    await waitFor(() => expect(first.result.current.reason).toMatch(/could not be verified/))
    expect(first.result.current.allowed).toBe(false)
    first.unmount()

    let received: AbortSignal | undefined
    vi.mocked(listCapabilities).mockImplementation((signal) => { received = signal; return new Promise(() => {}) })
    const next = harness()
    const second = renderHook(() => useCapability('tape.actions'), { wrapper: next.Wrapper })
    await waitFor(() => expect(received).toBeDefined())
    expect(second.result.current).toMatchObject({ allowed: false, loading: true })
    second.unmount()
    expect(received?.aborted).toBe(true)
  })

  it('explains unavailable deployment before submission and keeps the mutation disabled', async () => {
    vi.mocked(listCapabilities).mockResolvedValue({ capabilities: [unavailable('deployment.instances')] })
    const { Wrapper } = harness()
    render(<Deploy />, { wrapper: Wrapper })
    expect(await screen.findByText('The backend is not configured.')).toBeInTheDocument()
    fireEvent.click(await screen.findByRole('button', { name: 'Review' }))
    const button = await screen.findByRole('button', { name: 'Deploy' })
    expect(button).toBeDisabled()
    fireEvent.click(button)
    expect(deployInstance).not.toHaveBeenCalled()
  })

  it('labels simulation explicitly and permits the development deployment request', async () => {
    vi.mocked(listCapabilities).mockResolvedValue({ capabilities: [simulated('deployment.instances')] })
    const { Wrapper } = harness()
    render(<Deploy />, { wrapper: Wrapper })
    expect(await screen.findByText('Development simulation; no live backend action.')).toBeInTheDocument()
    fireEvent.click(await screen.findByRole('button', { name: 'Review' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Deploy' }))
    expect(await screen.findByRole('link', { name: 'instance-1' })).toBeInTheDocument()
    expect(deployInstance).toHaveBeenCalledTimes(1)
  })

  it('does not block public-client registration just because deployment is unavailable', async () => {
    vi.mocked(listCapabilities).mockResolvedValue({ capabilities: [unavailable('deployment.instances')] })
    const { Wrapper } = harness()
    render(<Deploy />, { wrapper: Wrapper })
    await screen.findByText('The backend is not configured.')
    fireEvent.click(screen.getByRole('tab', { name: 'JSON manifest' }))
    const input = screen.getByRole('textbox', { name: 'Deployment manifest' })
    fireEvent.change(input, { target: { value: JSON.stringify({ version: 'v1', agents: [{ client_id: 'public-client', auth_method: 'authorization_code' }] }) } })
    fireEvent.click(screen.getByRole('button', { name: 'Apply manifest' }))
    await screen.findByText('Applied 1 resource(s)')
    expect(applyManifest).toHaveBeenCalledTimes(1)
    fireEvent.change(input, { target: { value: JSON.stringify({ version: 'v1', instances: [{ plane: 'llmplex', template_id: 't1' }] }) } })
    expect(screen.getByRole('button', { name: 'Apply manifest' })).toBeDisabled()
  })

  it('disables Tape controls when unavailable and rechecks an already-open confirmation', async () => {
    vi.mocked(listCapabilities).mockResolvedValue({ capabilities: [live('tape.actions')] })
    const { Wrapper, client } = harness()
    render(<Runs />, { wrapper: Wrapper })
    fireEvent.click(await screen.findByRole('button', { name: 'Run run-1' }))
    const cancel = await screen.findByRole('button', { name: 'Cancel run' })
    await waitFor(() => expect(cancel).toBeEnabled())
    fireEvent.click(cancel)
    const send = screen.getByRole('button', { name: 'Send cancel' })
    expect(send).toBeEnabled()
    await act(async () => { client.setQueryData(['capabilities', 'ambient', '', ''], { capabilities: [unavailable('tape.actions')] }) })
    await waitFor(() => expect(send).toBeDisabled())
    expect(screen.getByRole('button', { name: 'Redrive' })).toBeDisabled()
    fireEvent.click(send)
    fireEvent.click(screen.getByRole('button', { name: 'Redrive' }))
    expect(runCancel).not.toHaveBeenCalled()
    expect(runRedrive).not.toHaveBeenCalled()
    const keep = screen.getByRole('button', { name: 'Keep run' })
    expect(keep).toBeEnabled()
    fireEvent.keyDown(keep, { key: 'Escape' })
    expect(screen.queryByRole('button', { name: 'Send cancel' })).not.toBeInTheDocument()
  })

  it('keeps compensation dismissible when Tape health changes during confirmation', async () => {
    vi.mocked(listCapabilities).mockResolvedValue({ capabilities: [live('tape.actions')] })
    const { Wrapper, client } = harness()
    render(<Runs />, { wrapper: Wrapper })
    fireEvent.click(await screen.findByRole('button', { name: 'Run run-1' }))
    const compensate = await screen.findByRole('button', { name: 'Compensate' })
    await waitFor(() => expect(compensate).toBeEnabled())
    fireEvent.click(compensate)
    const confirm = screen.getByRole('button', { name: 'Confirm compensate' })
    await act(async () => { client.setQueryData(['runs-health'], { now: 'x', operator_actions_available: false }) })
    await waitFor(() => expect(confirm).toBeDisabled())
    expect(confirm).toHaveAccessibleDescription(/TAPE_URL is not set/)
    fireEvent.click(confirm)
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
    expect(runCompensate).not.toHaveBeenCalled()
  })
})
