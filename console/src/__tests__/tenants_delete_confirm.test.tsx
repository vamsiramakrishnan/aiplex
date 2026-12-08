import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import Tenants from '../pages/Tenants'
import { ToastProvider } from '../components/Toast'
import * as api from '../api/tenants'

vi.mock('../api/tenants', () => ({ listTenants: vi.fn(), getTenant: vi.fn(), getTenantSummary: vi.fn(), putTenant: vi.fn(), deleteTenant: vi.fn() }))

const tenant = (id: string, registered: boolean, status: string) => ({
  id, revision: 1, registered, is_home: false,
  spec: { id, display_name: id, status, isolation_tier: 'shared' },
  counts: { access_points: 0, budgets: 0, model_surfaces: 0, tool_connections: 0, agent_connections: 0, hook_policies: 0, access_policies: 0, alert_webhooks: 0 },
})
function show() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(<QueryClientProvider client={qc}><MemoryRouter><ToastProvider><Tenants /></ToastProvider></MemoryRouter></QueryClientProvider>)
}
beforeEach(() => {
  vi.resetAllMocks()
  vi.mocked(api.listTenants).mockResolvedValue({ tenancy_mode: 'multi', home_tenant: 'default', tenants: [tenant('payments-org', true, 'suspended'), tenant('ghost', false, 'active')] } as never)
  vi.mocked(api.deleteTenant).mockResolvedValue(undefined as never)
})

describe('Tenants', () => {
  it('asks before deleting a tenant, and cancel keeps it', async () => {
    show()
    fireEvent.click(await screen.findByRole('button', { name: 'Delete payments-org' }))
    expect(api.deleteTenant).not.toHaveBeenCalled()
    expect(screen.getByRole('alertdialog')).toHaveTextContent('Its registration is removed')
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Delete payments-org' }))
    fireEvent.click(screen.getByRole('button', { name: 'Confirm delete' }))
    await waitFor(() => expect(api.deleteTenant).toHaveBeenCalledWith('payments-org', 1))
  })

  it('explains the effect of suspension and identifies an unregistered tenant', async () => {
    show()
    expect(await screen.findByText('New managed calls blocked')).toBeInTheDocument()
    expect(screen.getByText('not registered')).toBeInTheDocument()
  })

  it('keeps the confirm open and shows the failure when the delete is refused', async () => {
    vi.mocked(api.deleteTenant).mockRejectedValue(new Error('revision conflict'))
    show()
    fireEvent.click(await screen.findByRole('button', { name: 'Delete payments-org' }))
    fireEvent.click(screen.getByRole('button', { name: 'Confirm delete' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('revision conflict')
    expect(screen.getByRole('alertdialog')).toBeInTheDocument()
  })

  it('opens the tenant inspection from the name, with no separate Inspect button', async () => {
    vi.mocked(api.getTenantSummary).mockResolvedValue({ tenant: tenant('payments-org', true, 'active') } as never)
    show()
    expect(await screen.findByText('payments-org', { selector: 'button' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Inspect/ })).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'payments-org' }))
    expect(await screen.findByText('Tenant inspection')).toBeInTheDocument()
    expect(api.getTenantSummary).toHaveBeenCalledWith('payments-org')
  })
})
