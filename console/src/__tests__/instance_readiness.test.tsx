import { cleanup, render, screen, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import InstanceDetail from '../pages/InstanceDetail'
import { getInstance, getInstanceHistory, undeployInstance } from '../api/client'

vi.mock('../api/client', () => ({ getInstance: vi.fn(), getInstanceHistory: vi.fn(), undeployInstance: vi.fn() }))
vi.mock('../hooks/useAccess', () => ({ useAccess: () => ({ platform: undefined }) }))
vi.mock('../components/Toast', () => ({ useToast: () => ({ success: vi.fn(), error: vi.fn() }) }))

const base = {
  id: 'inst-1',
  plane: 'mcplex',
  template_id: 'tpl',
  owner: 'o',
  namespace: 'mcplex',
  status: 'running',
  deployed_by: 'me',
  deployed_at: '2026-12-10T03:04:05Z',
  updated_at: '2026-12-10T03:04:05Z',
  scopes: ['mcp:tools:ping'],
  replicas: 1,
}

function show() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return render(
    <MemoryRouter initialEntries={['/instances/inst-1']}>
      <QueryClientProvider client={client}>
        <Routes>
          <Route path="/instances/:id" element={<InstanceDetail />} />
        </Routes>
      </QueryClientProvider>
    </MemoryRouter>,
  )
}

const row = (label: string) => screen.getByText(label).nextElementSibling as HTMLElement

describe('InstanceDetail: H10 deployment readiness', () => {
  beforeEach(() => {
    vi.resetAllMocks()
    vi.mocked(getInstanceHistory).mockResolvedValue([])
    vi.mocked(undeployInstance).mockResolvedValue(undefined as never)
  })

  afterEach(() => {
    cleanup()
  })

  it('renders not_checked with unknown tone and never mislabels it as ready', async () => {
    vi.mocked(getInstance).mockResolvedValue({
      ...base,
      readiness: {
        state: 'not_checked',
        detail: 'no-op cluster client; workload readiness not checked',
      },
    } as never)

    show()
    await screen.findByRole('heading', { name: 'inst-1' }, { timeout: 5000 })

    const healthSection = screen.getByRole('region', { name: 'Health' })
    const badge = within(healthSection).getByText('not checked')
    expect(badge.className).toContain('bg-status-unknown-bg')
    expect(badge.className).toContain('text-status-unknown-fg')
    expect(badge.className).not.toContain('status-ok')
    expect(within(healthSection).queryByText('ready')).not.toBeInTheDocument()
    expect(within(row('Readiness checked')).getByText('unknown')).toBeInTheDocument()
    expect(within(healthSection).getByText('no-op cluster client; workload readiness not checked')).toBeInTheDocument()
  })

  it('renders ready with ok tone, checked_at timestamp, and detail', async () => {
    vi.mocked(getInstance).mockResolvedValue({
      ...base,
      readiness: {
        state: 'ready',
        checked_at: '2026-12-10T12:00:00Z',
        detail: 'deployment mcplex/inst-1 has 1/1 ready replicas (generation 2)',
      },
    } as never)

    show()
    await screen.findByRole('heading', { name: 'inst-1' }, { timeout: 5000 })

    const healthSection = screen.getByRole('region', { name: 'Health' })
    const badge = within(healthSection).getByText('ready')
    expect(badge.className).toContain('bg-status-ok-bg')
    expect(badge.className).toContain('text-status-ok-fg')

    const checkedCell = row('Readiness checked')
    const timeEl = checkedCell.querySelector('time')
    expect(timeEl).not.toBeNull()
    expect(timeEl?.getAttribute('dateTime')).toBe('2026-12-10T12:00:00.000Z')
    expect(within(healthSection).getByText('deployment mcplex/inst-1 has 1/1 ready replicas (generation 2)')).toBeInTheDocument()
  })

  it('renders not_ready with denied tone, checked_at timestamp, and detail', async () => {
    vi.mocked(getInstance).mockResolvedValue({
      ...base,
      readiness: {
        state: 'not_ready',
        checked_at: '2026-12-10T12:05:00Z',
        detail: 'deployment mcplex/inst-1 has 0/1 ready replicas',
      },
    } as never)

    show()
    await screen.findByRole('heading', { name: 'inst-1' }, { timeout: 5000 })

    const healthSection = screen.getByRole('region', { name: 'Health' })
    const badge = within(healthSection).getByText('not ready')
    expect(badge.className).toContain('bg-status-denied-bg')
    expect(badge.className).toContain('text-status-denied-fg')
    expect(badge.className).not.toContain('status-ok')

    const checkedCell = row('Readiness checked')
    const timeEl = checkedCell.querySelector('time')
    expect(timeEl).not.toBeNull()
    expect(timeEl?.getAttribute('dateTime')).toBe('2026-12-10T12:05:00.000Z')
    expect(within(healthSection).getByText('deployment mcplex/inst-1 has 0/1 ready replicas')).toBeInTheDocument()
  })

  it('renders unknown cleanly when readiness is absent on older records', async () => {
    vi.mocked(getInstance).mockResolvedValue({
      ...base,
      readiness: undefined,
    } as never)

    show()
    await screen.findByRole('heading', { name: 'inst-1' }, { timeout: 5000 })

    const healthSection = screen.getByRole('region', { name: 'Health' })
    const badge = within(row('Readiness')).getByText('unknown')
    expect(badge.className).toContain('bg-status-unknown-bg')
    expect(badge.className).toContain('text-status-unknown-fg')
    expect(within(healthSection).queryByText('ready')).not.toBeInTheDocument()
  })
})
