import { render, screen } from '@testing-library/react'
import { MemoryRouter, Outlet } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import App from '../App'

vi.mock('../hooks/useAuth', () => ({
  AuthProvider: ({ children }: { children: React.ReactNode }) => <>{children}</>,
  useAuth: () => ({ isAuthenticated: true, verifying: false, user: { sub: 'p', roles: ['admin'] } }),
}))
vi.mock('../hooks/useModules', () => ({
  ModuleProvider: ({ children }: { children: React.ReactNode }) => <>{children}</>,
  RequireModule: ({ children }: { children: React.ReactNode }) => <>{children}</>,
}))
vi.mock('../components/Toast', () => ({ ToastProvider: ({ children }: { children: React.ReactNode }) => <>{children}</> }))
vi.mock('../components/Layout', () => ({ default: () => <Outlet /> }))
vi.mock('../components/CommandPalette', () => ({ default: () => null }))
vi.mock('../pages/Usage', () => ({ default: () => <p>Usage screen</p> }))

describe('/quotaplex/usage', () => {
  it('redirects to the Usage screen, so the ledger has one home', async () => {
    render(<MemoryRouter initialEntries={['/quotaplex/usage']}><App /></MemoryRouter>)
    expect(await screen.findByText('Usage screen')).toBeInTheDocument()
  })
})
