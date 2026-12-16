import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, describe, expect, it, vi } from 'vitest'
import App from '../App'
import BudgetAdjustmentsPanel from '../components/BudgetAdjustmentsPanel'
import { ToastProvider } from '../components/Toast'
import { accessFrom } from '../hooks/useAccess'

const grant = 'aiplex:budget:adjust:engineering:weekly'
const target = '/api/v1/budgets/weekly'
const id = 'budget:weekly/' + 'a'.repeat(64)
const allowance = { id: 'grant', mode: 'top_up', unit: 'tokens', amount: '32', granted_by: 'ops', expires_at: '2099-12-01T00:00:00Z' }
const override = { id: 'cap', mode: 'override_limit', unit: 'tokens', amount: '500', reason: 'ticket', created_at: '2026-12-01T00:00:00Z' }
const spec = { id, target_kind: 'budget', target_id: 'weekly', scope_key: 'principal:alice', entries: [allowance, override] }
const record = { id, revision: 7, spec }
const json = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status, headers: { 'Content-Type': 'application/json' } })
const button = (name: string) => screen.getByRole('button', { name })
const fill = (label: string, value: string) => fireEvent.change(screen.getByLabelText(label), { target: { value } })

function show(fetch: (url: string, options: RequestInit) => Promise<Response>, app = false) {
  vi.stubGlobal('fetch', fetch)
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}>
    {app ? <MemoryRouter initialEntries={['/overview']}><App /></MemoryRouter> :
      <ToastProvider><BudgetAdjustmentsPanel targetKind="budget" targetId="weekly" unit="tokens" partition="per_principal" /></ToastProvider>}
  </QueryClientProvider>)
  return client
}

afterEach(() => { vi.unstubAllGlobals() })

describe('Budget adjustments', () => {
  it('admits only direct role holders with literal active-tenant targets', () => {
    const meta = { tenantId: 'engineering' }
    const roles = ['budget_adjuster']
    const scopes = [grant, grant, 'aiplex:budget:adjust:other:foreign', 'aiplex:budget:adjust:engineering:*', 'aiplex:*']
    expect(accessFrom(roles, scopes, meta).adjustmentBudgetIds).toEqual(['weekly'])
    expect(accessFrom(roles, scopes, { ...meta, delegated: true }).adjustmentBudgetIds).toEqual([])
    expect(accessFrom(['deployer'], scopes, meta).adjustmentBudgetIds).toEqual([])
    expect(accessFrom(roles, scopes).adjustmentBudgetIds).toEqual([])
  })

  it('opens a named budget from a fresh session without operator reads and discards the preceding target', async () => {
    const calls: string[] = []
    const read = vi.fn(async (url: string) => {
      if (url === '/api/v1/iam/whoami') return json({
        identity: { principal_id: 'principal-' + 'a'.repeat(64) }, tenant_id: 'engineering', roles: ['budget_adjuster'],
        scopes: [grant, 'aiplex:budget:adjust:engineering:yearly', 'aiplex:budget:adjust:other:other'],
      })
      if (url === '/api/v1/modules') return json([{ name: 'quotaplex', contract_version: 'v1', version: '1', navigation: [{ path: '/quotaplex', title: 'QuotaPlex' }] }])
      if (url.includes('/usage/summary')) return json({ groups: [] })
      if (!url.startsWith('/api/v1/budgets')) return json([])
      calls.push(url)
      if (url === target) return json({ id: 'weekly', tenant_id: 'engineering', revision: 4, spec: {
        id: 'weekly', partition: 'per_principal', window: { kind: 'tumbling', hours: 24 }, limit: { unit: 'tokens', amount: '1000' },
        override_group: 'shared', members: { projects: ['eng'] },
      } })
      if (url === target + '/adjustments') return json([record])
      return json({ code: 'FORBIDDEN', message: 'Grant revoked' }, 403)
    })
    show(read, true)
    fireEvent.click(await screen.findByRole('link', { name: 'Budget adjustments' }, { timeout: 15000 }))
    await screen.findAllByText('principal:alice', {}, { timeout: 15000 })
    expect(button('Grant top-up')).toBeEnabled()
    expect(screen.queryByText('Add budget')).not.toBeInTheDocument()
    expect(within(screen.getByLabelText('Assigned budget')).getAllByRole('option')).toHaveLength(2)
    fill('Scope key', 'principal:alice')
    fill('Assigned budget', 'yearly')
    await screen.findByText(/Could not load budget yearly/i)
    expect(screen.queryByRole('form')).not.toBeInTheDocument()
    expect(screen.queryByText('principal:alice')).not.toBeInTheDocument()
    expect(calls).toEqual([target, target + '/adjustments', '/api/v1/budgets/yearly'])
  })

  it('keeps failed, malformed and revisionless reads distinct from an empty list', async () => {
    const read = vi.fn().mockResolvedValueOnce(json({}, 503)).mockResolvedValueOnce(json({ items: [] }))
      .mockResolvedValueOnce(json([{ ...record, revision: undefined }])).mockResolvedValueOnce(json([]))
    show(read)
    for (const detail of [/Could not load adjustments/, /Invalid budget adjustment list/, /Invalid budget adjustment record/]) {
      await screen.findByText(detail)
      expect(button('Grant top-up')).toBeDisabled()
      expect(screen.queryByText(/No adjustments/)).not.toBeInTheDocument()
      fireEvent.click(button('Reload adjustments'))
    }
    await screen.findByText(/No adjustments/)
    expect(button('Grant top-up')).toBeEnabled()
    expect(read).toHaveBeenCalledTimes(4)
  })

  it('requires expiry and reuses one generated grant ID after a lost top-up reply', async () => {
    const writes: RequestInit[] = []
    show(async (_, init) => {
      if (init.method !== 'POST') return json([record])
      writes.push(init)
      if (writes.length === 1) throw new TypeError('lost reply')
      return json(record)
    })
    await screen.findAllByText('principal:alice')
    fill('Scope key', 'principal:alice')
    fill('Amount (tokens)', '111')
    fireEvent.click(button('Grant top-up'))
    expect(writes).toHaveLength(0)
    fill('Expires at', '2099-01-01T12:00')
    fireEvent.click(button('Grant top-up'))
    await screen.findByText(/Could not save adjustment/)
    const key = JSON.parse(String(writes[0].body)).entry_id
    expect(key).toMatch(/^tu-/)
    expect(screen.getByLabelText('Entry ID (optional)')).toHaveValue(key)
    fireEvent.click(button('Grant top-up'))
    await screen.findByText(/Saved top-up/)
    expect(writes).toHaveLength(2)
    expect(writes[1].body).toEqual(writes[0].body)
    expect(new Headers(writes[1].headers).has('If-Match')).toBe(false)
  })

  it('blocks grant replacement and ambiguous overrides, then edits only the selected amount at the reviewed revision', async () => {
    const writes: RequestInit[] = []
    show(async (_, init) => {
      if (init.method === 'PUT') writes.push(init)
      return json(init.method === 'PUT' ? record : [record])
    })
    await screen.findAllByText('principal:alice')
    fill('Scope key', 'principal:alice')
    fill('Amount (tokens)', '222')
    fill('Adjustment mode', 'override_limit')
    fill('Entry ID (optional)', 'grant')
    fireEvent.click(button('Save limit override'))
    await screen.findByText(/Entry ID already in use/)
    fill('Entry ID (optional)', 'another')
    fireEvent.click(button('Save limit override'))
    await screen.findByText(/active override already/)
    expect(writes).toHaveLength(0)
    fireEvent.click(button('Change amount for cap'))
    fill('New override amount', '222')
    fireEvent.click(button('Save amount'))
    await screen.findByText('Updated limit override.')
    expect(writes).toHaveLength(1)
    expect(new Headers(writes[0].headers).get('If-Match')).toBe('7')
    expect(JSON.parse(String(writes[0].body))).toEqual({ ...spec, entries: [allowance, { ...override, amount: '222' }] })
  })

  it('deletes the record only when voiding its last entry, with the reviewed revision', async () => {
    const requests: [string, RequestInit][] = []
    show(async (url, init) => {
      if (init.method === 'DELETE') {
        requests.push([url, init])
        return new Response(null, { status: 204 })
      }
      return json(requests.length ? [] : [{ ...record, spec: { ...spec, entries: [allowance] } }])
    })
    await screen.findByText('principal:alice')
    fireEvent.click(button('Void entry grant'))
    expect(screen.getByRole('alertdialog')).toHaveTextContent('last entry')
    fireEvent.click(button('Confirm void'))
    await screen.findByText(/No adjustments/)
    expect(requests).toHaveLength(1)
    expect(requests[0][0]).toBe(target + '/adjustments/budget%3Aweekly/' + 'a'.repeat(64))
    expect(new Headers(requests[0][1].headers).get('If-Match')).toBe('7')
  })

  it('never transfers void confirmation to a newer revision and requires a successful conflict reload', async () => {
    let current = record
    let fail = false
    const writes: RequestInit[] = []
    const client = show(async (_, init) => {
      if (init.method === 'PUT') {
        writes.push(init)
        return json({ code: 'REVISION_CONFLICT', message: 'changed' }, 409)
      }
      return fail ? json({}, 503) : json([current])
    })
    await screen.findAllByText('principal:alice')
    fireEvent.click(button('Void entry grant'))
    expect(button('Confirm void')).toBeEnabled()
    current = { ...record, revision: 8 }
    await act(async () => { await client.invalidateQueries() })
    await screen.findByText(/This adjustment changed/)
    expect(screen.queryByText('Confirm void')).not.toBeInTheDocument()
    fireEvent.click(button('Void entry grant'))
    fireEvent.click(button('Confirm void'))
    await screen.findByText('Revision conflict')
    expect(new Headers(writes[0].headers).get('If-Match')).toBe('8')
    expect(JSON.parse(String(writes[0].body))).toEqual({ ...spec, entries: [override] })
    fail = true
    fireEvent.click(button('Reload latest version'))
    await screen.findByText(/Could not load adjustments/)
    expect(screen.queryByRole('button', { name: 'Void entry grant' })).not.toBeInTheDocument()
    expect(button('Grant top-up')).toBeDisabled()
    fail = false
    fireEvent.click(button('Reload latest version'))
    await waitFor(() => expect(button('Void entry grant')).toBeEnabled())
    expect(writes).toHaveLength(1)
  })
})
