import type { ReactNode } from 'react'
import { fireEvent, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, expect, it, vi } from 'vitest'
import { QuotaBudgets, QuotaOrganization, QuotaOverview } from '../pages/QuotaTabs'
import { ToastProvider } from '../components/Toast'
import type { AuthUser } from '../hooks/useAuth'
import { listBudgets } from '../api/budgets'
import * as quota from '../api/quota'

const session = vi.hoisted(() => ({ user: null as AuthUser | null }))
vi.mock('../hooks/useAuth', () => ({ useAuth: () => session, useOptionalAuth: () => session }))
vi.mock('../api/quota', () => ({
  quotaPolicy: vi.fn(), quotaInventory: vi.fn(), quotaAttempt: vi.fn(), getOrganizationAllocation: vi.fn(),
}))
vi.mock('../api/budgets', async (original) => ({
  ...(await original<typeof import('../api/budgets')>()), listBudgets: vi.fn(),
}))

function show(page: ReactNode, user: Partial<AuthUser> = {}) {
  session.user = { sub: 'principal-a', roles: ['deployer'], scopes: [], tenant_id: 'design', ...user }
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(<MemoryRouter><QueryClientProvider client={client}><ToastProvider>{page}</ToastProvider></QueryClientProvider></MemoryRouter>)
}

beforeEach(() => vi.resetAllMocks())

it.each(['deployer', 'admin'])('keeps own attempts available to %s without fetching tenant-wide data', async role => {
  vi.mocked(quota.quotaAttempt).mockResolvedValue({ decision: { state: 'settled' } })
  show(<QuotaOverview />, { roles: [role], scopes: ['aiplex:quota:read:other', 'aiplex:quotas:*'] })
  expect(screen.getByRole('note')).toHaveTextContent('aiplex:quota:read')
  expect(screen.getByRole('link', { name: 'Budgets' })).toHaveAttribute('href', '/quotaplex/budgets')
  expect(screen.queryByRole('link', { name: 'Organization' })).toBeNull()
  expect(screen.queryByLabelText('Inventory')).toBeNull()
  fireEvent.change(screen.getByLabelText('Attempt ID'), { target: { value: ' att-1 ' } })
  fireEvent.click(screen.getByRole('button', { name: 'Inspect attempt' }))
  expect(await screen.findByText('settled')).toBeInTheDocument()
  expect(quota.quotaAttempt).toHaveBeenCalledWith('att-1')
  expect(quota.quotaPolicy).not.toHaveBeenCalled()
  expect(quota.quotaInventory).not.toHaveBeenCalled()
})

it('shows inventory and reconciliation inspection to a deployer with only the read grant', async () => {
  const as_of = '2026-12-01T00:00:00Z'
  vi.mocked(quota.quotaPolicy).mockResolvedValue({
    policy: { id: 'team', revision: 2, tenant_id: 'design' }, active: { digest: 'd' }, reference: { digest: 'd' }, as_of,
  })
  vi.mocked(quota.quotaInventory).mockResolvedValue({ kind: 'budgets', records: [], done: true, as_of })
  show(<QuotaOverview />, { scopes: ['aiplex:quota:read'] })
  expect(await screen.findByText('team · revision 2')).toBeInTheDocument()
  expect(quota.quotaInventory).toHaveBeenCalledWith('budgets', '')
  expect(screen.getByRole('button', { name: 'Load saved plan' })).toBeInTheDocument()
  expect(screen.queryByLabelText('Draft quota policy')).toBeNull()
  expect(screen.queryByLabelText('Lending rule')).toBeNull()
  expect(screen.queryByLabelText('Evidence reference')).toBeNull()
})

it('keeps budgets readable independently of quota scopes', async () => {
  vi.mocked(listBudgets).mockResolvedValue([])
  show(<QuotaBudgets />)
  expect(await screen.findByText(/^No budgets\./)).toBeInTheDocument()
  expect(screen.getByRole('button', { name: 'Add budget' })).toBeDisabled()
  expect(quota.quotaInventory).not.toHaveBeenCalled()
})

it('denies organization access to a deployer even with broad scopes', () => {
  show(<QuotaOrganization />, { scopes: ['aiplex:*'] })
  expect(screen.getByRole('alert', { name: 'Access denied' })).toHaveTextContent('admin role')
  expect(quota.getOrganizationAllocation).not.toHaveBeenCalled()
})

it.each([
  { scopes: ['aiplex:quota:read'], reason: 'aiplex:quota:organization:read' },
  { scopes: ['aiplex:*'], actor_id: 'agent-a', reason: 'Delegated sessions' },
  { scopes: ['aiplex:*'], deployment_scoped: false, reason: 'platform administrators' },
])('avoids organization reads for an admin without access ($reason)', ({ reason, ...user }) => {
  show(<QuotaOrganization />, { roles: ['admin'], ...user })
  expect(screen.getByRole('alert')).toHaveTextContent(reason)
  expect(quota.getOrganizationAllocation).not.toHaveBeenCalled()
})

it('shows organization capacity without a write form to an admin with only organization read', async () => {
  vi.mocked(quota.getOrganizationAllocation).mockResolvedValue({
    tenant_id: 'design', policy: { id: 'org-pool', unit: 'requests', limit: 50, period: { kind: 'calendar' } },
    window: { start: '2026-12-01T00:00:00Z', end: '2027-01-01T00:00:00Z' },
    allocated: 30, unallocated: 20, grant: { revision: 1, requested: 30, amount: 30, state: 'active' },
  })
  show(<QuotaOrganization />, { roles: ['admin'], scopes: ['aiplex:quota:organization:read'] })
  expect(await screen.findByText('org-pool')).toBeInTheDocument()
  expect(screen.getByRole('note')).toHaveTextContent('aiplex:quota:organization:allocate')
  expect(screen.queryByRole('form', { name: /Set organization allocation/ })).toBeNull()
})
