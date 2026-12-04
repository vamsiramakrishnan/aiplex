import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { ToastProvider } from '../components/Toast'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import Agents from '../pages/Agents'
import { deleteAgent, listAgents, listInstances, registerAgent } from '../api/client'
vi.mock('../api/client', () => ({ listAgents: vi.fn(), listInstances: vi.fn(), registerAgent: vi.fn(), deleteAgent: vi.fn() }))
function show() { const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } }); return render(<QueryClientProvider client={client}><ToastProvider><Agents /></ToastProvider></QueryClientProvider>) }
function identity() { fireEvent.click(screen.getByText('Register agent')); fireEvent.change(screen.getByPlaceholderText('tutor-agent'), { target: { value: 'my-agent' } }); fireEvent.change(screen.getByPlaceholderText('Tutor Agent'), { target: { value: 'My agent' } }); fireEvent.click(screen.getByText('Next')) }
beforeEach(() => { vi.resetAllMocks(); vi.mocked(listAgents).mockResolvedValue([]); vi.mocked(listInstances).mockResolvedValue([{ id: 'current-instance', scopes: ['llm:model:current-model'] }] as never); vi.mocked(registerAgent).mockResolvedValue({ client_id: 'my-agent', display_name: 'My agent', auth_method: 'client_credentials', grant_types: ['client_credentials'], allowed_scopes: [], status: 'active', registered_at: new Date().toISOString(), client_secret: 'issued-once-fixture' }) })
describe('OAuth agent registration', () => {
  it('requires authorization-code callbacks and sends the selected real scope ceiling', async () => {
    show(); identity(); fireEvent.click(screen.getByText('Authorization code + PKCE')); expect(screen.getByText('Next')).toBeDisabled(); fireEvent.change(screen.getByLabelText('OAuth callback URIs'), { target: { value: 'https://ide.example/callback' } }); fireEvent.click(screen.getByText('Next')); await screen.findByText('current-model'); expect(screen.queryByText('search_curriculum')).toBeNull(); fireEvent.click(screen.getByRole('checkbox')); fireEvent.click(screen.getByRole('button', { name: 'Review' })); fireEvent.click(screen.getByText('Register agent'))
    await waitFor(() => expect(registerAgent).toHaveBeenCalledWith(expect.objectContaining({ auth_method: 'authorization_code', redirect_uris: ['https://ide.example/callback'], allowed_scopes: ['llm:model:current-model'], grant_types: ['authorization_code'] }), expect.anything()))
  })
  it('preserves the issued-once credential only until explicitly dismissed', async () => {
    show(); identity(); fireEvent.click(screen.getByText('Next')); fireEvent.click(screen.getByRole('button', { name: 'Review' })); fireEvent.click(screen.getByText('Register agent')); const field = await screen.findByLabelText('Issued client secret'); expect(field).toHaveValue('issued-once-fixture'); expect(field).toHaveAttribute('type', 'password'); fireEvent.click(screen.getByText('Dismiss credential')); expect(screen.queryByLabelText('Issued client secret')).not.toBeInTheDocument()
  })
  it('shows unknown scopes for an agent without a scope list and a real 0 scopes for an empty one', async () => {
    const agent = (id: string, allowed_scopes: string[] | null) => ({ client_id: id, display_name: id, auth_method: 'client_credentials', grant_types: ['client_credentials'], allowed_scopes, status: 'active', registered_at: '2026-01-01T00:00:00Z' })
    vi.mocked(listAgents).mockResolvedValue([agent('no-field', null), agent('empty', []), agent('two', ['llm:model:a', 'llm:model:b'])] as never)
    show()
    const row = async (id: string) => (await screen.findByRole('button', { name: id })).closest('tr') as HTMLElement
    expect((await row('no-field')).textContent).toContain('unknown scopes')
    expect((await row('empty')).textContent).toContain('0 scopes')
    expect((await row('two')).textContent).toContain('2 scopes')
  })
  it('folds the client ID into the name cell and drops its column, showing it once', async () => {
    const agent = (client_id: string, display_name: string) => ({ client_id, display_name, auth_method: 'client_credentials', grant_types: [], allowed_scopes: [], status: 'active', registered_at: '2026-01-01T00:00:00Z' })
    vi.mocked(listAgents).mockResolvedValue([agent('tutor', 'Tutor agent'), agent('bare', '')] as never)
    show()
    const named = (await screen.findByRole('button', { name: 'Tutor agent' })).closest('td') as HTMLElement
    expect(named).toHaveTextContent('tutor')
    expect(screen.queryByRole('columnheader', { name: 'Client ID' })).toBeNull()
    expect(screen.getAllByText('bare')).toHaveLength(1)
  })
  it('does not misreport a failed list request as an empty registry', async () => {
    vi.mocked(listAgents).mockRejectedValue(new Error('Registry unavailable')); show(); expect(await screen.findByRole('alert')).toHaveTextContent('Registry unavailable'); expect(screen.queryByText(/No agents match/)).toBeNull()
  })
  it('asks inline before deleting an agent, never with window.confirm, and cancel deletes nothing', async () => {
    const native = vi.spyOn(window, 'confirm')
    const agent = { client_id: 'old-agent', display_name: 'Old', auth_method: 'client_credentials', grant_types: [], allowed_scopes: [], status: 'active', registered_at: '2026-01-01T00:00:00Z', revision: 3 }
    vi.mocked(listAgents).mockResolvedValue([agent] as never)
    vi.mocked(deleteAgent).mockResolvedValue(undefined as never)
    show()
    fireEvent.click(await screen.findByRole('button', { name: 'Delete agent old-agent' }))
    expect(screen.getByRole('alertdialog')).toHaveTextContent('Delete agent old-agent?')
    expect(deleteAgent).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(screen.queryByRole('alertdialog')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Delete agent old-agent' }))
    fireEvent.click(screen.getByRole('button', { name: 'Confirm delete' }))
    await waitFor(() => expect(deleteAgent).toHaveBeenCalledWith('old-agent', 3))
    expect(native).not.toHaveBeenCalled()
  })
  it('shows the search box only when there are agents and says what matched nothing', async () => {
    show()
    expect(await screen.findByText(/No agents registered yet/)).toBeInTheDocument()
    expect(screen.queryByLabelText('Search agents')).toBeNull()
  })
})
