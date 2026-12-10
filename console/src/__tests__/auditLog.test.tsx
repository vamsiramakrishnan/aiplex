import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import AuditLog from '../pages/AuditLog'
import * as auditApi from '../api/audit'

vi.mock('../hooks/useAuth', () => { const session = { user: { sub: 'principal-a', roles: ['admin'], scopes: [] } }; return { useAuth: () => session, useOptionalAuth: () => session } })
vi.mock('../api/audit', () => ({ listAuditEvents: vi.fn(), getAuditCheckpoint: vi.fn(), exportAuditNDJSON: vi.fn() }))

const event = { id: 'a1', timestamp: '2026-12-02T22:00:00Z', tenant_id: 'default', principal_id: 'p', method: 'PUT', path: '/x', action: 'upsert', resource_kind: 'budget', status_code: 200, duration_ms: 3 }

function mount() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(<QueryClientProvider client={qc}><MemoryRouter><AuditLog /></MemoryRouter></QueryClientProvider>)
}

beforeEach(() => vi.mocked(auditApi.listAuditEvents).mockReset())

describe('Audit log sparse scans', () => {
  it('draws the pager under an empty page with a cursor and does not claim nothing is recorded', async () => {
    vi.mocked(auditApi.listAuditEvents).mockImplementation(async (f) => (f?.cursor ? { events: [event] } : { events: [], next_cursor: 'C' }) as never)
    mount()
    expect(await screen.findByText('No events matched in the part of the log searched so far; choose Older to keep searching.')).toBeInTheDocument()
    expect(screen.queryByText(/No control-plane changes are recorded/)).toBeNull()
    expect(screen.getByRole('button', { name: 'Newer' })).toBeDisabled()
    fireEvent.click(screen.getByRole('button', { name: 'Older' }))
    await waitFor(() => expect(auditApi.listAuditEvents).toHaveBeenLastCalledWith(expect.objectContaining({ cursor: 'C' })))
    expect(await screen.findByRole('table')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Newer' })).toBeEnabled()
  })

  it('keeps Newer on a later empty page, ends plainly without a cursor, and Newer returns', async () => {
    vi.mocked(auditApi.listAuditEvents).mockImplementation(async (f) => (f?.cursor === 'C' ? { events: [] } : { events: [], next_cursor: 'C' }) as never)
    mount()
    fireEvent.click(await screen.findByRole('button', { name: 'Older' }))
    expect(await screen.findByText('No older events match this filter.')).toBeInTheDocument()
    expect(screen.queryByText(/No control-plane changes are recorded/)).toBeNull()
    expect(screen.getByRole('button', { name: 'Older' })).toBeDisabled()
    fireEvent.click(screen.getByRole('button', { name: 'Newer' }))
    expect(await screen.findByText(/choose Older to keep searching/)).toBeInTheDocument()
  })

  it('shows the plain empty state and no pager when there is no cursor and no earlier page', async () => {
    vi.mocked(auditApi.listAuditEvents).mockResolvedValue({ events: [] } as never)
    mount()
    expect(await screen.findByText('No control-plane changes are recorded for this filter.')).toBeInTheDocument()
    expect(screen.queryByRole('navigation', { name: 'Pagination' })).toBeNull()
  })
})
