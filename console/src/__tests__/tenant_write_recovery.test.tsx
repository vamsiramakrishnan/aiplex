import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, expect, it, vi } from 'vitest'
import { ToastProvider } from '../components/Toast'
import Tenants from '../pages/Tenants'

afterEach(() => vi.unstubAllGlobals())

it('preserves the complete tenant spec, reloads a committed write, and uses the exact new revision', async () => {
  let revision = 9007199254740993n
  let spec = {
    id: 'lab', display_name: 'Lab', status: 'active', isolation_tier: 'shared',
    tags: { department: 'research' }, default_budget_usd: '123456789012345.006701',
    contact_email: 'billing@example.org',
  }
  const view = () => ({ id: 'lab', revision: 'revision-placeholder', registered: true, is_home: true, spec,
    counts: { access_points: 0, budgets: 0, model_surfaces: 0, tool_connections: 0, agent_connections: 0, hook_policies: 0, access_policies: 0, alert_webhooks: 0 } })
  const json = (body: unknown) => new Response(JSON.stringify(body).replace('"revision-placeholder"', String(revision)), { headers: { 'Content-Type': 'application/json', ETag: `"${revision}"` } })
  let writes = 0
  let detailFails = false
  const route = vi.fn(async (url: string, init: RequestInit) => {
    if (url === '/api/v1/tenants') return json({ tenants: [view()], tenancy_mode: 'single', home_tenant: 'lab' })
    if (url !== '/api/v1/tenants/lab') throw new Error(`unexpected request ${url}`)
    if (init.method !== 'PUT') {
      if (detailFails) return new Response('{"code":"TENANT_UNAVAILABLE","message":"directory unavailable"}', {status:503})
      return json(view())
    }
    expect(new Headers(init.headers).get('If-Match')).toBe(`"${revision}"`)
    const patch = JSON.parse(String(init.body))
    expect(patch).toEqual({ ...spec, status: writes === 0 ? 'suspended' : 'active' })
    spec = patch
    writes++
    revision++
    if (writes === 1) {
      detailFails = true
      return new Response('{"code":"TENANT_VIEW_UNAVAILABLE","message":"projection unavailable"}', {status:503, headers:{ ETag: `"${revision}"` }})
    }
    return json(view())
  })
  vi.stubGlobal('fetch', route)
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}><MemoryRouter><ToastProvider><Tenants /></ToastProvider></MemoryRouter></QueryClientProvider>)
  fireEvent.click(await screen.findByRole('button', {name:'Edit lab'}))
  fireEvent.change(await screen.findByLabelText('Status'), {target:{value:'suspended'}})
  fireEvent.click(screen.getByRole('button', {name:'Update tenant'}))
  expect(await screen.findByText(/Tenant lab saved at revision "9007199254740994"/)).toBeInTheDocument()
  expect(screen.queryByRole('button',{name:'Update tenant'})).toBeNull()
  fireEvent.click(screen.getByRole('button',{name:'Reload latest version'}))
  expect(await screen.findByText(/directory unavailable/)).toBeInTheDocument()
  expect(writes).toBe(1)
  detailFails = false
  fireEvent.click(screen.getByRole('button',{name:'Reload latest version'}))
  const status = await screen.findByLabelText('Status')
  expect(status).toHaveValue('suspended')
  fireEvent.change(status, {target:{value:'active'}})
  fireEvent.click(screen.getByRole('button',{name:'Update tenant'}))
  await waitFor(() => expect(writes).toBe(2))
  expect(await screen.findByText('Tenant "lab" saved.')).toBeInTheDocument()
})

// A detail read the Console cannot trust for editing says why. It is not
// reported as a network failure, and the form does not open.
it.each([
  ['a missing ETag', { ETag: '' }, /ETag is missing or does not match/],
  ['a weakened ETag', { ETag: 'W/"7"' }, /ETag is missing or does not match/],
  ['an incomplete record', { ETag: '"7"', incomplete: true }, /incomplete tenant record/],
])('explains %s on Edit without blaming the network', async (_name, opts: { ETag: string; incomplete?: boolean }, reason) => {
  const spec = { id: 'lab', display_name: 'Lab', status: 'active', isolation_tier: 'shared' }
  const view = { id: 'lab', revision: 7, registered: true, is_home: true, spec: opts.incomplete ? { ...spec, id: 'other' } : spec,
    counts: { access_points: 0, budgets: 0, model_surfaces: 0, tool_connections: 0, agent_connections: 0, hook_policies: 0, access_policies: 0, alert_webhooks: 0 } }
  vi.stubGlobal('fetch', vi.fn(async (url: string) => {
    if (url === '/api/v1/tenants') return new Response(JSON.stringify({ tenants: [view], tenancy_mode: 'single', home_tenant: 'lab' }), { headers: { 'Content-Type': 'application/json' } })
    const headers: Record<string, string> = { 'Content-Type': 'application/json' }
    if (opts.ETag) headers.ETag = opts.ETag
    return new Response(JSON.stringify(view), { headers })
  }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}><MemoryRouter><ToastProvider><Tenants /></ToastProvider></MemoryRouter></QueryClientProvider>)
  fireEvent.click(await screen.findByRole('button', { name: 'Edit lab' }))
  expect(await screen.findByText(reason)).toBeInTheDocument()
  expect(screen.queryByText(/Check the network connection/)).toBeNull()
  expect(screen.queryByLabelText('Status')).toBeNull()
})

// A body that fails while it is read is a transport failure, not an invalid record.
it('keeps a failed body read a network failure', async () => {
  const view = { id: 'lab', revision: 7, registered: true, is_home: true, spec: { id: 'lab', display_name: 'Lab', status: 'active', isolation_tier: 'shared' },
    counts: { access_points: 0, budgets: 0, model_surfaces: 0, tool_connections: 0, agent_connections: 0, hook_policies: 0, access_policies: 0, alert_webhooks: 0 } }
  vi.stubGlobal('fetch', vi.fn(async (url: string) => {
    if (url === '/api/v1/tenants') return new Response(JSON.stringify({ tenants: [view], tenancy_mode: 'single', home_tenant: 'lab' }), { headers: { 'Content-Type': 'application/json' } })
    const broken = new ReadableStream({ pull(controller) { controller.error(new TypeError('connection reset')) } })
    return new Response(broken, { headers: { 'Content-Type': 'application/json', ETag: '"7"' } })
  }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}><MemoryRouter><ToastProvider><Tenants /></ToastProvider></MemoryRouter></QueryClientProvider>)
  fireEvent.click(await screen.findByRole('button', { name: 'Edit lab' }))
  expect(await screen.findByText(/Check the network connection/)).toBeInTheDocument()
  expect(screen.queryByText(/not valid JSON/)).toBeNull()
})
