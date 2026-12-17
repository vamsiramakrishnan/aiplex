import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import Policies from '../pages/Policies'
import Usage from '../pages/Usage'
import Tenants from '../pages/Tenants'
import { ToastProvider } from '../components/Toast'
import { NAV_SPEC } from '../components/navItems'
import { accessFrom } from '../hooks/useAccess'
import * as api from '../api/policies'

vi.mock('../hooks/useAuth', () => ({ useAuth: () => ({ user: null }), useOptionalAuth: () => null }))
let access = accessFrom(['deployer'])
vi.mock('../hooks/useAccess', async (orig) => ({ ...(await orig<typeof import('../hooks/useAccess')>()), useAccess: () => access }))

const denyOpus: api.AccessPolicyRecord = {
  id: 'interns-no-opus',
  tenant_id: 'default',
  kind: 'access-policy',
  revision: 3,
  spec: {
    id: 'interns-no-opus',
    scope: { kind: 'access_point', id: 'ide' },
    planes: ['model'],
    mode: 'enforce',
    default_effect: 'allow',
    rules: [{
      id: 'deny-opus',
      effect: 'deny',
      subjects: { groups: [{ source: 'okta', id: 'interns' }] },
      targets: { models: ['claude-opus-*'] },
      message: 'Opus requires approval.',
    }],
  },
}

const auditAll: api.AccessPolicyRecord = {
  id: 'audit-all-tools',
  tenant_id: 'default',
  kind: 'access-policy',
  revision: 1,
  spec: {
    id: 'audit-all-tools',
    scope: { kind: 'tenant' },
    mode: 'audit',
    default_effect: 'deny',
  },
}

type Reply = { status?: number; body?: unknown; headers?: Record<string, string> }
type RecordedCall = { method: string; url: URL; headers: Record<string, string>; body: string | undefined }

let routes: Record<string, (url: URL, init?: RequestInit) => Reply>
let calls: RecordedCall[]

function installFetch() {
  vi.stubGlobal('fetch', vi.fn(async (input: string | URL, init?: RequestInit) => {
    const url = new URL(String(input), 'http://localhost')
    const method = (init?.method ?? 'GET').toUpperCase()
    const headers: Record<string, string> = {}
    new Headers(init?.headers).forEach((v, k) => { headers[k.toLowerCase()] = v })
    const bodyText = typeof init?.body === 'string' ? init.body : undefined
    calls.push({ method, url, headers, body: bodyText })

    const exact = routes[`${method} ${url.pathname}`]
    if (exact) {
      const reply = exact(url, init)
      const status = reply.status ?? 200
      return new Response(status === 204 ? null : JSON.stringify(reply.body ?? {}), {
        status,
        headers: { 'Content-Type': 'application/json', ...reply.headers },
      })
    }
    return new Response(JSON.stringify({ message: `unhandled ${method} ${url.pathname}` }), { status: 404 })
  }))
}

function showPolicies() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return render(
    <MemoryRouter initialEntries={['/policies']}>
      <QueryClientProvider client={client}>
        <Policies />
      </QueryClientProvider>
    </MemoryRouter>,
  )
}

beforeEach(() => {
  access = accessFrom(['deployer'])
  calls = []
  localStorage.clear()
  routes = {
    'GET /api/v1/policies/': () => ({ body: [denyOpus, auditAll] }),
  }
  installFetch()
})

afterEach(() => vi.unstubAllGlobals())

describe('Policies API', () => {
  it('url-encodes IDs, validates unsafe path segments, and sends unquoted If-Match revisions', async () => {
    routes['GET /api/v1/policies/team:pol%20c%3Fd'] = () => ({ body: denyOpus })
    routes['PUT /api/v1/policies/team:pol%20c%3Fd'] = () => ({ body: { ...denyOpus, revision: 5 } })
    routes['DELETE /api/v1/policies/team:pol'] = () => ({ status: 204 })
    routes['POST /api/v1/policies/explain'] = () => ({ body: { allowed: true, decision: 'allow', class: 'default', reason: 'default_allow', evaluated: 0 } })
    routes['POST /api/v1/policies/project'] = () => ({ body: { group: { id: 'interns' }, allowed: [], denied: [] } })
    routes['POST /api/v1/policies/team:pol/test'] = () => ({ body: { allowed: false, decision: 'deny', class: 'explicit_deny', reason: 'denied_by_policy' } })

    expect(() => api.getPolicy('..')).toThrow(TypeError)
    expect(() => api.putPolicy('team/other', 4, '{}')).toThrow(TypeError)
    expect(() => api.deletePolicy('team:pol', 0)).toThrow(TypeError)
    expect(calls).toHaveLength(0)

    await api.getPolicy('team:pol c?d')
    expect(calls.at(-1)?.url.pathname).toBe('/api/v1/policies/team:pol%20c%3Fd')

    await api.putPolicy('team:pol c?d', 4, '{"x":1}')
    expect(calls.at(-1)).toMatchObject({ method: 'PUT', body: '{"x":1}' })
    expect(calls.at(-1)?.headers['if-match']).toBe('4')

    await api.deletePolicy('team:pol', 2)
    expect(calls.at(-1)).toMatchObject({ method: 'DELETE' })
    expect(calls.at(-1)?.headers['if-match']).toBe('2')

    await api.explainPolicy({ input: { plane: 'model', caller: { groups_known: true, groups: ['interns'] } } })
    expect(calls.at(-1)).toMatchObject({ method: 'POST' })
    expect(calls.at(-1)?.url.pathname).toBe('/api/v1/policies/explain')

    await api.projectPolicies({ access_point_id: 'ide', group: { id: 'interns' } })
    expect(calls.at(-1)?.url.pathname).toBe('/api/v1/policies/project')

    await api.testPolicy('team:pol', { input: { plane: 'model', caller: { groups_known: false } } })
    expect(calls.at(-1)?.url.pathname).toBe('/api/v1/policies/team:pol/test')
  })

  it('refuses a null or non-array list, and keeps an empty array as empty', async () => {
    routes['GET /api/v1/policies/'] = () => ({ body: null })
    await expect(api.listPolicies()).rejects.toThrow('The server sent no list of access policies')
    routes['GET /api/v1/policies/'] = () => ({ body: {} })
    await expect(api.listPolicies()).rejects.toThrow('The server sent no list of access policies')
    routes['GET /api/v1/policies/'] = () => ({ body: [] })
    expect(await api.listPolicies()).toEqual([])
  })
})

describe('Policies screen: inventory', () => {
  it('lists policies with scope, planes, mode, default effect, rules count and revision', async () => {
    showPolicies()
    expect(screen.getByText('Loading access policies…')).toBeInTheDocument()

    const opusRow = (await screen.findByLabelText('Edit interns-no-opus')).closest('tr')!
    for (const cellText of ['interns-no-opus', 'access_point:ide', 'model', 'enforce', 'allow', '1', '3']) {
      expect(within(opusRow).getByText(cellText)).toBeInTheDocument()
    }

    const auditRow = screen.getByLabelText('Edit audit-all-tools').closest('tr')!
    for (const cellText of ['audit-all-tools', 'tenant', 'all', 'audit', 'deny', '0', '1']) {
      expect(within(auditRow).getByText(cellText)).toBeInTheDocument()
    }
  })

  it('shows empty state when no access policies exist', async () => {
    routes['GET /api/v1/policies/'] = () => ({ body: [] })
    showPolicies()
    expect(await screen.findByText(/No access policies\./)).toBeInTheDocument()
  })

  it('shows initial load error instead of empty state', async () => {
    routes['GET /api/v1/policies/'] = () => ({ status: 503, body: { code: 'STORE_DOWN', message: 'store down' } })
    showPolicies()
    expect(await screen.findByRole('alert')).toHaveTextContent('Could not load access policies: store down')
    expect(screen.queryByText(/No access policies\./)).not.toBeInTheDocument()
  })

  it('marks cached rows stale when reload fails and blocks writes', async () => {
    showPolicies()
    await screen.findByLabelText('Edit interns-no-opus')
    routes['GET /api/v1/policies/'] = () => ({ status: 500, body: { message: 'boom' } })
    fireEvent.click(screen.getByRole('button', { name: 'Reload' }))
    expect(await screen.findByRole('alert')).toHaveTextContent(/may be out of date/)
    expect(screen.getByLabelText('Edit interns-no-opus')).toBeDisabled()
    expect(screen.getByLabelText('Delete interns-no-opus')).toBeDisabled()
  })

  it('renders missing revision and missing spec as unknown and blocks writes', async () => {
    routes['GET /api/v1/policies/'] = () => ({ body: [{ id: 'odd' }] })
    showPolicies()
    const row = (await screen.findByLabelText('Edit odd')).closest('tr')!
    expect(within(row).getAllByText('unknown').length).toBeGreaterThanOrEqual(5)
    expect(within(row).queryByText('0')).not.toBeInTheDocument()
    expect(screen.getByLabelText('Edit odd')).toBeDisabled()
    expect(screen.getByLabelText('Delete odd')).toBeDisabled()
  })

  it('hides access policies from non-operators and makes no API request', () => {
    access = accessFrom(['viewer'])
    showPolicies()
    expect(screen.getByRole('status')).toHaveTextContent(/admin or deployer role/)
    expect(calls).toHaveLength(0)
    expect(screen.queryByText('Add access policy')).not.toBeInTheDocument()
  })
})

describe('Policies screen: create, edit, and delete', () => {
  it('creates an access policy at revision 0 from the starter template or edited JSON', async () => {
    routes['PUT /api/v1/policies/new-pol'] = () => ({ body: { id: 'new-pol', revision: 1, spec: { id: 'new-pol', scope: { kind: 'tenant' }, mode: 'enforce', default_effect: 'deny' } } })
    showPolicies()
    await screen.findByLabelText('Edit interns-no-opus')

    fireEvent.click(screen.getByRole('button', { name: 'Add access policy' }))
    const editor = screen.getByLabelText('Policy document (JSON)') as HTMLTextAreaElement
    expect(JSON.parse(editor.value)).toMatchObject({
      id: 'deny-interns-opus',
      scope: { kind: 'tenant' },
      planes: ['model'],
      mode: 'enforce',
      default_effect: 'allow',
    })

    const doc = '{"id":"new-pol","scope":{"kind":"tenant"},"mode":"enforce","default_effect":"deny"}'
    fireEvent.change(editor, { target: { value: doc } })
    fireEvent.click(screen.getByRole('button', { name: 'Create access policy' }))

    await waitFor(() => {
      const put = calls.find((c) => c.method === 'PUT' && c.url.pathname === '/api/v1/policies/new-pol')
      expect(put).toBeDefined()
      expect(put?.headers['if-match']).toBe('0')
      expect(put?.body).toBe(doc)
    })
  })

  it('edits at the read revision and renders server validation errors beside the editor', async () => {
    const message = 'invalid access policy: rule "deny-opus" has unknown field'
    routes['PUT /api/v1/policies/interns-no-opus'] = () => ({
      status: 400,
      body: { code: 'INVALID_SPEC', message, details: { field: 'rules[0]' } },
    })

    showPolicies()
    await screen.findByLabelText('Edit interns-no-opus')
    fireEvent.click(screen.getByLabelText('Edit interns-no-opus'))
    expect(screen.getByLabelText('Policy document (JSON)')).toHaveValue(JSON.stringify(denyOpus.spec, null, 2))

    fireEvent.click(screen.getByRole('button', { name: 'Save changes' }))
    await waitFor(() => {
      const put = calls.find((c) => c.method === 'PUT' && c.url.pathname === '/api/v1/policies/interns-no-opus')
      expect(put?.headers['if-match']).toBe('3')
    })

    const alert = await screen.findByText(/has unknown field/)
    expect(alert.textContent).toBe(`${message} (field: rules[0])`)
    expect(screen.getByLabelText('Policy document (JSON)')).not.toBeDisabled()
  })

  it('refuses YAML, invalid JSON, and mismatched IDs locally without calling PUT', async () => {
    showPolicies()
    await screen.findByLabelText('Edit interns-no-opus')
    fireEvent.click(screen.getByLabelText('Edit interns-no-opus'))
    const box = screen.getByLabelText('Policy document (JSON)')

    fireEvent.change(box, { target: { value: 'id: interns-no-opus' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save changes' }))
    const yamlAlert = await screen.findByRole('alert')
    expect(yamlAlert).toHaveTextContent('This looks like YAML')
    expect(yamlAlert).toHaveTextContent('aiplex policies apply <id> -f FILE')

    fireEvent.change(box, { target: { value: '{broken SECRET' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save changes' }))
    const jsonAlert = await screen.findByText(/This is not valid JSON/)
    expect(jsonAlert.textContent).not.toContain('SECRET')

    fireEvent.change(box, { target: { value: '{"id":"other-policy"}' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save changes' }))
    expect(await screen.findByRole('alert')).toHaveTextContent(/differs from the policy being edited/)
    expect(calls.some((c) => c.method === 'PUT')).toBe(false)
  })

  it('handles revision conflict on edit by locking editor and offering Reload latest version', async () => {
    routes['PUT /api/v1/policies/interns-no-opus'] = () => ({
      status: 409,
      body: { code: 'REVISION_CONFLICT', message: 'resource revision changed' },
    })

    showPolicies()
    await screen.findByLabelText('Edit interns-no-opus')
    fireEvent.click(screen.getByLabelText('Edit interns-no-opus'))
    fireEvent.click(screen.getByRole('button', { name: 'Save changes' }))

    expect(await screen.findByRole('alert')).toHaveTextContent(/Nothing was saved; load latest/)
    expect(screen.getByLabelText('Policy document (JSON)')).toBeDisabled()

    const fetchesBefore = calls.filter((c) => c.method === 'GET').length
    fireEvent.click(screen.getByRole('button', { name: 'Reload latest version' }))
    await waitFor(() => expect(calls.filter((c) => c.method === 'GET').length).toBeGreaterThan(fetchesBefore))
    expect(screen.queryByLabelText('Policy document (JSON)')).not.toBeInTheDocument()
  })

  it('reports existing ID collision on create while keeping editor editable', async () => {
    routes['PUT /api/v1/policies/interns-no-opus'] = () => ({
      status: 409,
      body: { code: 'REVISION_CONFLICT', message: 'resource revision changed' },
    })

    showPolicies()
    await screen.findByLabelText('Edit interns-no-opus')
    fireEvent.click(screen.getByRole('button', { name: 'Add access policy' }))
    const doc = '{"id":"interns-no-opus","scope":{"kind":"tenant"},"mode":"enforce","default_effect":"deny"}'
    fireEvent.change(screen.getByLabelText('Policy document (JSON)'), { target: { value: doc } })
    fireEvent.click(screen.getByRole('button', { name: 'Create access policy' }))

    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent(/already exists/)
    expect(screen.getByLabelText('Policy document (JSON)')).not.toBeDisabled()
  })

  it('confirms before deleting via ConfirmAction and handles delete conflicts', async () => {
    routes['DELETE /api/v1/policies/interns-no-opus'] = () => ({ status: 204 })

    showPolicies()
    await screen.findByLabelText('Delete interns-no-opus')
    fireEvent.click(screen.getByLabelText('Delete interns-no-opus'))
    expect(screen.getByRole('alertdialog')).toHaveTextContent(/no longer be enforced/)
    expect(calls.some((c) => c.method === 'DELETE')).toBe(false)

    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(calls.some((c) => c.method === 'DELETE')).toBe(false)

    fireEvent.click(screen.getByLabelText('Delete interns-no-opus'))
    fireEvent.click(screen.getByRole('button', { name: 'Confirm delete' }))
    await waitFor(() => {
      const del = calls.find((c) => c.method === 'DELETE' && c.url.pathname === '/api/v1/policies/interns-no-opus')
      expect(del?.headers['if-match']).toBe('3')
    })

    routes['DELETE /api/v1/policies/audit-all-tools'] = () => ({
      status: 409,
      body: { code: 'REVISION_CONFLICT', message: 'resource revision changed' },
    })
    fireEvent.click(screen.getByLabelText('Delete audit-all-tools'))
    fireEvent.click(screen.getByRole('button', { name: 'Confirm delete' }))
    expect(await screen.findByRole('alert')).toHaveTextContent(/Nothing was saved; load latest/)
    expect(screen.getByRole('button', { name: 'Reload latest version' })).toBeInTheDocument()
  })
})

describe('Policies screen: dry run and group projection', () => {
  it('runs explainPolicy against the live tenant stack and renders matched policies and audit hits', async () => {
    routes['POST /api/v1/policies/explain'] = () => ({
      body: {
        allowed: false,
        decision: 'deny',
        class: 'explicit_deny',
        reason: 'denied_by_policy',
        policy_id: 'interns-no-opus',
        rule_id: 'deny-opus',
        scope: { kind: 'access_point', id: 'ide' },
        message: 'Opus requires approval.',
        evaluated: 2,
        matched: [
          {
            allowed: false,
            decision: 'deny',
            class: 'explicit_deny',
            reason: 'denied_by_policy',
            policy_id: 'interns-no-opus',
            rule_id: 'deny-opus',
            mode: 'enforce',
            scope: { kind: 'access_point', id: 'ide' },
            message: 'Opus requires approval.',
          },
        ],
        audit_hits: [
          {
            allowed: false,
            decision: 'deny',
            class: 'default',
            reason: 'default_deny',
            policy_id: 'audit-all-tools',
            rule_id: 'audit-rule',
            mode: 'audit',
            message: 'Would have been denied.',
          },
        ],
      },
    })

    showPolicies()
    await screen.findByLabelText('Edit interns-no-opus')

    const form = screen.getByRole('form', { name: 'Dry run access policy stack' })
    fireEvent.change(within(form).getByLabelText('Plane'), { target: { value: 'model' } })
    fireEvent.change(within(form).getByLabelText('Access point'), { target: { value: 'ide' } })
    fireEvent.change(within(form).getByLabelText('Model ID'), { target: { value: 'claude-opus-4-6' } })
    fireEvent.change(within(form).getByLabelText('Groups'), { target: { value: 'interns, contractors' } })
    fireEvent.change(within(form).getByLabelText('Group source'), { target: { value: 'okta' } })
    fireEvent.click(within(form).getByRole('button', { name: 'Run dry run' }))

    await waitFor(() => {
      const req = calls.find((c) => c.method === 'POST' && c.url.pathname === '/api/v1/policies/explain')
      expect(req).toBeDefined()
      expect(JSON.parse(req!.body!)).toEqual({
        input: {
          plane: 'model',
          access_point: { id: 'ide' },
          model: { id: 'claude-opus-4-6', alias: 'claude-opus-4-6' },
          caller: {
            groups_known: true,
            groups: ['interns', 'contractors'],
            group_refs: [
              { source: 'okta', id: 'interns' },
              { source: 'okta', id: 'contractors' },
            ],
          },
        },
      })
    })

    const result = await screen.findByRole('status', { name: 'Dry run result' })
    expect(result).toHaveTextContent('Denied.')
    expect(result).toHaveTextContent('explicit_deny')
    expect(result).toHaveTextContent('denied_by_policy')
    expect(result).toHaveTextContent('Opus requires approval.')
    expect(within(result).getByRole('table', { name: 'Matched policies' })).toHaveTextContent('interns-no-opus')
    expect(within(result).getByRole('table', { name: 'Audit hits' })).toHaveTextContent('audit-all-tools')
  })

  it('sends groups_known=false when groups are omitted and supports single-policy test via row Test button', async () => {
    routes['POST /api/v1/policies/explain'] = () => ({
      body: {
        allowed: false,
        decision: 'deny',
        class: 'eval_error',
        reason: 'groups_unknown',
        error: 'verified group membership required',
        evaluated: 1,
      },
    })
    routes['POST /api/v1/policies/interns-no-opus/test'] = () => ({
      body: {
        allowed: true,
        decision: 'allow',
        class: 'default',
        reason: 'default_allow',
        policy_id: 'interns-no-opus',
      },
    })

    showPolicies()
    await screen.findByLabelText('Edit interns-no-opus')

    const form = screen.getByRole('form', { name: 'Dry run access policy stack' })
    fireEvent.change(within(form).getByLabelText('Plane'), { target: { value: 'tool' } })
    fireEvent.change(within(form).getByLabelText('Tool name'), { target: { value: 'bash' } })
    fireEvent.click(within(form).getByRole('button', { name: 'Run dry run' }))

    await waitFor(() => {
      const req = calls.find((c) => c.method === 'POST' && c.url.pathname === '/api/v1/policies/explain')
      expect(JSON.parse(req!.body!)).toEqual({
        input: {
          plane: 'tool',
          tool: { name: 'bash' },
          caller: { groups_known: false },
        },
      })
    })
    expect(await screen.findByRole('status', { name: 'Dry run result' })).toHaveTextContent('groups_unknown')

    fireEvent.click(screen.getByLabelText('Test interns-no-opus'))
    expect(within(form).getByLabelText('Policy')).toHaveValue('interns-no-opus')
    fireEvent.click(within(form).getByRole('button', { name: 'Run dry run' }))

    await waitFor(() => {
      const req = calls.find((c) => c.method === 'POST' && c.url.pathname === '/api/v1/policies/interns-no-opus/test')
      expect(req).toBeDefined()
    })
    expect(await screen.findByRole('status', { name: 'Dry run result' })).toHaveTextContent('Allowed.')
  })

  it('projects group models via projectPolicies, separating allowed and denied models and marking conditional rules', async () => {
    routes['POST /api/v1/policies/project'] = () => ({
      body: {
        group: { source: 'okta', id: 'interns' },
        allowed: [
          {
            model: { id: 'gemini-2.5-flash', alias: 'fast-model', provider: 'google', surface_id: 'google-us' },
            allowed: true,
            conditional: true,
            class: 'default',
            reason: 'default_allow',
          },
        ],
        denied: [
          {
            model: { id: 'claude-opus-4-6', alias: 'opus', provider: 'anthropic', surface_id: 'anthropic-us' },
            allowed: false,
            conditional: false,
            class: 'explicit_deny',
            reason: 'denied_by_policy',
            policy_id: 'interns-no-opus',
            rule_id: 'deny-opus',
            message: 'Opus requires approval.',
          },
        ],
      },
    })

    showPolicies()
    await screen.findByLabelText('Edit interns-no-opus')

    const form = screen.getByRole('form', { name: 'Group projection' })
    const submitBtn = within(form).getByRole('button', { name: 'Project models' })
    expect(submitBtn).toBeDisabled()

    fireEvent.change(within(form).getByLabelText('Access point ID'), { target: { value: 'ide' } })
    fireEvent.change(within(form).getByLabelText('Group ID'), { target: { value: 'interns' } })
    fireEvent.change(within(form).getByLabelText('Group source'), { target: { value: 'okta' } })
    expect(submitBtn).toBeEnabled()
    fireEvent.click(submitBtn)

    await waitFor(() => {
      const req = calls.find((c) => c.method === 'POST' && c.url.pathname === '/api/v1/policies/project')
      expect(req).toBeDefined()
      expect(JSON.parse(req!.body!)).toEqual({
        access_point_id: 'ide',
        group: { id: 'interns', source: 'okta' },
      })
    })

    const result = await screen.findByRole('status', { name: 'Group projection result' })
    expect(result).toHaveTextContent('Effective models for okta:interns: 1 allowed, 1 denied.')
    expect(result).toHaveTextContent(/Models marked conditional depend on runtime request attributes/)

    const allowedTable = within(result).getByRole('table', { name: 'Allowed models' })
    expect(allowedTable).toHaveTextContent('fast-model')
    expect(allowedTable).toHaveTextContent('conditional')

    const deniedTable = within(result).getByRole('table', { name: 'Denied models' })
    expect(deniedTable).toHaveTextContent('opus')
    expect(deniedTable).toHaveTextContent('interns-no-opus / deny-opus')
    expect(deniedTable).toHaveTextContent('Opus requires approval.')
  })
})

describe('Usage, Tenants, and Navigation policy integration', () => {
  it('supports policy_id and policy_rule filters, grouping, and audit_policy_rules in Usage', async () => {
    access = accessFrom(['admin'])
    routes['GET /api/v1/usage/summary'] = () => ({
      body: { group_by: ['model_id'], groups: [], records_scanned: 0, truncated: false },
    })
    routes['GET /api/v1/usage/records'] = () => ({
      body: {
        records: [{
          id: 'ul_pol_1',
          tenant_id: 'default',
          started_at: '2026-12-07T10:00:00Z',
          finished_at: '2026-12-07T10:00:01Z',
          latency_ms: 4,
          plane: 'llmplex',
          model_id: 'claude-opus-4-6',
          status: 'denied',
          http_status: 403,
          error_class: 'access_policy_denied',
          policy_id: 'interns-no-opus',
          policy_rule: 'deny-opus',
          audit_policy_rules: ['audit-all-tools/audit-rule'],
          source: 'managed',
          streaming: false,
          requests: 1,
          usage: null,
          cost: { basis: 'unknown' },
        }],
      },
    })
    routes['GET /api/v1/usage/prices/'] = () => ({ body: [] })

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
    render(
      <MemoryRouter initialEntries={['/usage']}>
        <QueryClientProvider client={qc}>
          <Usage />
        </QueryClientProvider>
      </MemoryRouter>,
    )

    fireEvent.click(await screen.findByRole('button', { name: /^Open details for record ul_pol_1 from / }))
    const drawer = screen.getByRole('dialog', { name: 'Usage record detail' })
    const fields = Object.fromEntries(within(drawer).getAllByRole('term').map((t) => [t.textContent, t.nextElementSibling?.textContent]))
    expect(fields).toMatchObject({
      Policy: 'interns-no-opus',
      'Policy rule': 'deny-opus',
      'Audit policy rules': 'audit-all-tools/audit-rule',
    })
    fireEvent.keyDown(window, { key: 'Escape' })

    const groupBy = screen.getByRole('group', { name: 'Group by' })
    fireEvent.click(within(groupBy).getByLabelText('Policy'))
    fireEvent.click(within(groupBy).getByLabelText('Policy rule'))
    await waitFor(() => {
      const lastSummary = calls.filter((c) => c.url.pathname === '/api/v1/usage/summary').at(-1)
      expect(lastSummary?.url.searchParams.get('group_by')).toBe('model_id,policy_id,policy_rule')
    })

    const form = screen.getByRole('form', { name: 'Usage filters' })
    fireEvent.click(within(form).getByRole('button', { name: 'More filters' }))
    fireEvent.change(within(form).getByLabelText('Policy'), { target: { value: 'interns-no-opus' } })
    fireEvent.change(within(form).getByLabelText('Policy rule'), { target: { value: 'deny-opus' } })
    fireEvent.click(within(form).getByRole('button', { name: 'Apply filters' }))

    await waitFor(() => {
      const lastRecords = calls.filter((c) => c.url.pathname === '/api/v1/usage/records').at(-1)
      expect(lastRecords?.url.searchParams.get('policy_id')).toBe('interns-no-opus')
      expect(lastRecords?.url.searchParams.get('policy_rule')).toBe('deny-opus')
    })
  })

  it('displays access_policies count in Tenants inspection and exposes /policies in Governance nav', async () => {
    access = accessFrom(['admin'])
    const tenant = {
      id: 'default',
      revision: 1,
      registered: true,
      is_home: true,
      spec: { id: 'default', display_name: 'Default Org', status: 'active', isolation_tier: 'shared' },
      counts: {
        access_points: 2,
        budgets: 1,
        model_surfaces: 3,
        tool_connections: 1,
        agent_connections: 0,
        hook_policies: 1,
        access_policies: 4,
        alert_webhooks: 0,
      },
    }
    routes['GET /api/v1/tenants'] = () => ({ body: { tenancy_mode: 'multi', home_tenant: 'default', tenants: [tenant] } })
    routes['GET /api/v1/tenants/default/summary'] = () => ({ body: { tenant } })

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <MemoryRouter>
        <QueryClientProvider client={qc}>
          <ToastProvider>
            <Tenants />
          </ToastProvider>
        </QueryClientProvider>
      </MemoryRouter>,
    )

    fireEvent.click(await screen.findByRole('button', { name: 'Default Org' }))
    const inspection = await screen.findByRole('region', { name: 'Tenant inspection' })
    expect(await within(inspection).findByText('Access policies')).toBeInTheDocument()
    expect(within(inspection).getByText('4')).toBeInTheDocument()

    expect(NAV_SPEC).toContainEqual({
      to: '/policies',
      label: 'Access policies',
      purpose: 'Group & plane rules',
      group: 'Governance',
      need: 'operator',
    })
  })
})
