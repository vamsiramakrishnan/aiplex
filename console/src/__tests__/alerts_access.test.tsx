import { render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import Alerts from '../pages/Alerts'
import { ToastProvider } from '../components/Toast'
import { accessFrom } from '../hooks/useAccess'
import * as alertsApi from '../api/alerts'

vi.mock('../hooks/useAccess', async (original) => ({ ...(await original<typeof import('../hooks/useAccess')>()), useAccess: () => accessFrom(['deployer']) }))
vi.mock('../api/alerts', () => ({ listAlertEventTypes: vi.fn(), listAlertWebhooks: vi.fn(), putAlertWebhook: vi.fn(), deleteAlertWebhook: vi.fn(), testAlertWebhook: vi.fn() }))

describe('Alerts for a caller who is not an admin', () => {
  it('shows Add webhook disabled, with the reason, instead of hiding it', async () => {
    vi.mocked(alertsApi.listAlertEventTypes).mockResolvedValue({ events: [], formats: [] })
    vi.mocked(alertsApi.listAlertWebhooks).mockResolvedValue([])
    render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><MemoryRouter><ToastProvider><Alerts /></ToastProvider></MemoryRouter></QueryClientProvider>)
    const add = await screen.findByRole('button', { name: /Add webhook/ })
    expect(add).toBeDisabled()
    expect(add).toHaveAttribute('title', 'You need the admin role for this.')
  })

  it('shows the row actions disabled, with the reason, aligned left', async () => {
    vi.mocked(alertsApi.listAlertEventTypes).mockResolvedValue({ events: [], formats: [] })
    vi.mocked(alertsApi.listAlertWebhooks).mockResolvedValue([{ id: 'ops', revision: 1, spec: { display_name: 'Ops', enabled: true, format: 'generic', url: 'https://hooks.example.com/x', events: ['quota.exceeded'], timeout_ms: 5000 } }] as never)
    render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><MemoryRouter><ToastProvider><Alerts /></ToastProvider></MemoryRouter></QueryClientProvider>)
    for (const name of ['Send test ping to ops', 'Edit webhook ops', 'Delete webhook ops']) {
      const b = await screen.findByRole('button', { name })
      expect(b).toBeDisabled()
      expect(b).toHaveAttribute('title', 'You need the admin role for this.')
    }
    expect(screen.getByRole('button', { name: 'Edit webhook ops' }).parentElement).not.toHaveClass('justify-end')
  })
})
