import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import InstanceDetail from '../pages/InstanceDetail'
import { getInstance, getInstanceHistory, undeployInstance } from '../api/client'

vi.mock('../api/client', () => ({ getInstance: vi.fn(), getInstanceHistory: vi.fn(), undeployInstance: vi.fn() }))
vi.mock('../components/Toast', () => ({ useToast: () => ({ success: vi.fn(), error: vi.fn() }) }))

const base = { id: 'inst-1', plane: 'mcplex', template_id: 'tpl', owner: 'o', namespace: 'ns', status: 'running', deployed_by: 'me', deployed_at: '2026-01-02T03:04:05Z', updated_at: '2026-01-02T03:04:05Z', scopes: ['mcp:tool:x'], replicas: 2 }

function show() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return render(<MemoryRouter initialEntries={['/instances/inst-1']}><QueryClientProvider client={client}><Routes><Route path="/instances/:id" element={<InstanceDetail />} /></Routes></QueryClientProvider></MemoryRouter>)
}
const row = (label: string) => screen.getByText(label).nextElementSibling as HTMLElement

beforeEach(() => {
  vi.resetAllMocks()
  vi.mocked(getInstanceHistory).mockResolvedValue([])
  vi.mocked(undeployInstance).mockResolvedValue(undefined as never)
})

describe('InstanceDetail: unknown is never zero', () => {
  it('shows unknown for replicas, dates, scopes and health numbers the server did not send', async () => {
    vi.mocked(getInstance).mockResolvedValue({ ...base, replicas: null, deployed_at: undefined, updated_at: null, scopes: null, health: { status: 'ok', last_check: undefined, latency_ms: null } } as never)
    show()
    await screen.findByRole('heading', { name: 'inst-1' })
    expect(within(row('Replicas')).getByText('unknown')).toBeInTheDocument()
    expect(within(row('Deployed at')).getByText('unknown')).toBeInTheDocument()
    expect(within(row('Updated at')).getByText('unknown')).toBeInTheDocument()
    expect(within(row('Latency')).getByText('unknown')).toBeInTheDocument()
    expect(within(row('Last check')).getByText('unknown')).toBeInTheDocument()
    expect(screen.getByText('Scopes not reported.')).toBeInTheDocument()
    expect(screen.queryByText('No scopes registered.')).not.toBeInTheDocument()
    expect(screen.queryByText(/Invalid Date/)).not.toBeInTheDocument()
  })

  it('shows a real zero replica count, zero latency and an empty scope list as such', async () => {
    vi.mocked(getInstance).mockResolvedValue({ ...base, replicas: 0, scopes: [], health: { status: 'ok', last_check: '2026-01-02T03:04:05Z', latency_ms: 0 } } as never)
    show()
    await screen.findByRole('heading', { name: 'inst-1' })
    expect(within(row('Replicas')).getByText('0')).toBeInTheDocument()
    expect(within(row('Latency')).getByText('0 ms')).toBeInTheDocument()
    expect(screen.getByText('No scopes registered.')).toBeInTheDocument()
    expect(screen.queryByText('Scopes not reported.')).not.toBeInTheDocument()
  })
})

describe('InstanceDetail: undeploy asks first', () => {
  beforeEach(() => { vi.mocked(getInstance).mockResolvedValue(base as never) })

  it('does not undeploy on the first click, and does after confirmation', async () => {
    show()
    fireEvent.click(await screen.findByRole('button', { name: 'Undeploy' }))
    expect(undeployInstance).not.toHaveBeenCalled()
    expect(screen.getByText(/Undeploy inst-1\?/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Confirm undeploy' }))
    await waitFor(() => expect(undeployInstance).toHaveBeenCalledWith('inst-1'))
  })

  it('keeps the confirm open and shows the failure in it when the undeploy fails', async () => {
    vi.mocked(undeployInstance).mockRejectedValue(new Error('cluster unreachable'))
    show()
    const opener = await screen.findByRole('button', { name: 'Undeploy' })
    expect(opener).toHaveAttribute('aria-expanded', 'false')
    fireEvent.click(opener)
    expect(opener).toHaveAttribute('aria-expanded', 'true')
    expect(opener).toBeEnabled()
    fireEvent.click(screen.getByRole('button', { name: 'Confirm undeploy' }))
    const dialog = screen.getByRole('alertdialog')
    expect(await within(dialog).findByText('Undeploy failed: cluster unreachable')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Confirm undeploy' })).toBeInTheDocument()
  })

  it('cancel leaves the instance deployed', async () => {
    show()
    fireEvent.click(await screen.findByRole('button', { name: 'Undeploy' }))
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(undeployInstance).not.toHaveBeenCalled()
    expect(screen.getByRole('button', { name: 'Undeploy' })).toBeInTheDocument()
  })
})

describe('InstanceDetail: history', () => {
  it('shows the API fields, and unknown for what the server did not send', async () => {
    vi.mocked(getInstance).mockResolvedValue(base as never)
    vi.mocked(getInstanceHistory).mockResolvedValue([
      { action: 'deploy', performed_by: 'alice' },
      { action: 'scale', performed_by: 'bob', timestamp: '2026-01-02T03:04:05Z', success: true, duration_ms: 0 },
      { action: 'noop', performed_by: 'carol', timestamp: '2026-01-02T03:04:05Z', success: false, duration_ms: 12 },
    ] as never)
    show()
    const rowOf = async (action: string) => (await screen.findByText(action)).closest('tr') as HTMLElement
    const missing = await rowOf('deploy')
    expect(missing.textContent).not.toMatch(/Invalid Date/)
    expect(missing.textContent).toContain('alice')
    // time, outcome and duration are all unknown
    expect(within(missing).getAllByText('unknown')).toHaveLength(3)
    const full = await rowOf('scale')
    expect(within(full).queryByText('unknown')).not.toBeInTheDocument()
    expect(within(full).getByText('succeeded')).toBeInTheDocument()
    expect(full.textContent).toContain('bob')
    expect(full.textContent).toContain('0 ms')
    const failed = await rowOf('noop')
    expect(within(failed).getByText('failed')).toBeInTheDocument()
    expect(failed.textContent).toContain('12 ms')
  })
})

describe('InstanceDetail: the way back', () => {
  it('links back to the module page that lists the instance', async () => {
    vi.mocked(getInstance).mockResolvedValue(base as never)
    show()
    await screen.findByRole('heading', { name: 'inst-1' })
    expect(screen.getByRole('link', { name: /MCPlex/ })).toHaveAttribute('href', '/mcplex')
  })
})

describe('InstanceDetail: way back', () => {
  it('links back to the dashboard when the instance cannot be loaded', async () => {
    vi.mocked(getInstance).mockRejectedValue(new Error('not found'))
    show()
    const link = await screen.findByRole('link', { name: /Dashboard/ })
    expect(link).toHaveAttribute('href', '/dashboard')
  })
})
