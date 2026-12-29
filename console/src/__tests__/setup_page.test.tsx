import { fireEvent, render, screen, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import Setup from '../pages/Setup'
import { RequireRole } from '../components/Forbidden'
import { accessFrom, type Access } from '../hooks/useAccess'
import { fixCommands, prettyJSON, quotaFileFromPlan, type QuotaDeploymentPlan } from '../api/setup'

let access: Access = accessFrom(['admin'])
vi.mock('../hooks/useAccess', async (orig) => ({ ...(await orig<typeof import('../hooks/useAccess')>()), useAccess: () => access }))

type Reply = { status?: number; body?: unknown; raw?: string }
let routes: Record<string, (url: URL) => Reply>
let calls: URL[]

const report = {
  tenant_id: 'default', errors: 2, warnings: 1,
  checks: [
    { code: 'ROLE_BINDING_UNPINNED', severity: 'error', subject: 'rb-1', message: 'role binding "rb-1" does not name both provider and pool_id', fix: 'Run aiplex iam role-bindings get rb-1 -o yaml > binding.yaml, set provider and pool_id to one of the configured sources (a; b), then run aiplex iam role-bindings apply -f binding.yaml' },
    { code: 'SETUP_CHECK_UNAVAILABLE', severity: 'error', subject: 'model price', message: 'the model price check could not read the saved configuration, so its result is unknown', fix: 'Check that the API reaches its store (aiplex health), then run: aiplex doctor --setup' },
    { code: 'MODEL_UNPRICED', severity: 'warning', subject: 'team', message: 'model m on access point team has no price', fix: 'Run aiplex usage prices catalog import --all-for-access-point team, or aiplex usage prices set m --provider p --input-per-mtok <price> --output-per-mtok <price>' },
    { code: 'BUDGET_GROUPS_UNVERIFIED', severity: 'info', message: 'groups cannot be checked' },
  ],
}

// A policy with an integer beyond the browser-safe range: it must reach the file digit for digit.
const planText = `{"tenant_id":"default","policy":{"version":"v1","tenant_id":"default","id":"tenant-quota","revision":2,"budgets":[{"id":"b","limit":9007199254740993}]},
"expected_digest":"sha256:abc","max_membership_age":3600000000000,"bindings":[{"id":"llmplex-s-op","tenant_id":"default","plane":"llmplex"}],
"generated":1,"kept":0,"dropped":[],"price_books":["pb-1"],"unpriced":[{"resource":"surface-a","model":"m2","reason":"no saved price for this model"}],
"validation":{"valid":true,"validator":"compile","reference":{"id":"tenant-quota","revision":2,"digest":"sha256:def"}},
"warnings":["no quota policy is active for this tenant: rendered a first policy"]}`

beforeEach(() => {
  access = accessFrom(['admin'])
  calls = []
  routes = {
    'GET /api/v1/setup/checks': () => ({ body: report }),
    'GET /api/v1/quota/deployment-plan': () => ({ raw: planText }),
  }
  vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => {
    const url = new URL(input, 'http://localhost')
    calls.push(url)
    const handler = routes[`${init?.method ?? 'GET'} ${url.pathname}`]
    if (!handler) return new Response(JSON.stringify({ error: { code: 'NO_ROUTE', message: 'no route' } }), { status: 500 })
    const { status = 200, body, raw } = handler(url)
    return new Response(raw ?? JSON.stringify(body ?? {}), { status })
  }))
})
afterEach(() => { vi.unstubAllGlobals(); vi.restoreAllMocks() })

function show(ui = <Setup />) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return render(<MemoryRouter><QueryClientProvider client={client}>{ui}</QueryClientProvider></MemoryRouter>)
}

describe('fixCommands', () => {
  it('takes each aiplex command out of the prose of a fix', () => {
    expect(fixCommands(report.checks[0].fix)).toEqual(['aiplex iam role-bindings get rb-1 -o yaml > binding.yaml', 'aiplex iam role-bindings apply -f binding.yaml'])
    expect(fixCommands(report.checks[1].fix)).toEqual(['aiplex health', 'aiplex doctor --setup'])
    expect(fixCommands('Run aiplex budgets update b -f budget.yaml. Group sources of the configured identity sources: x')).toEqual(['aiplex budgets update b -f budget.yaml'])
    expect(fixCommands('Set JWT_ISSUER on every replica and restart them')).toEqual([])
    expect(fixCommands(undefined)).toEqual([])
  })
})

describe('Setup page', () => {
  it('groups findings by severity, with each fix and a copy button for each command', async () => {
    show()
    expect(screen.getByText('Running setup checks…')).toBeInTheDocument()
    const errors = await screen.findByRole('region', { name: 'Errors (2)' })
    expect(within(errors).getByText('ROLE_BINDING_UNPINNED')).toBeInTheDocument()
    expect(within(errors).getByRole('button', { name: 'Copy command 1 for ROLE_BINDING_UNPINNED rb-1' })).toBeInTheDocument()
    expect(within(errors).getByRole('button', { name: 'Copy command 2 for ROLE_BINDING_UNPINNED rb-1' })).toBeInTheDocument()
    expect(within(errors).getByText('aiplex doctor --setup')).toBeInTheDocument()
    const warnings = screen.getByRole('region', { name: 'Warnings (1)' })
    expect(within(warnings).getByText('aiplex usage prices set m --provider p --input-per-mtok <price> --output-per-mtok <price>')).toBeInTheDocument()
    const info = screen.getByRole('region', { name: 'Information (1)' })
    expect(within(info).getByText('No fix is needed.')).toBeInTheDocument()
  })

  it('runs the checks again on request', async () => {
    show()
    await screen.findByRole('region', { name: 'Errors (2)' })
    routes['GET /api/v1/setup/checks'] = () => ({ body: { tenant_id: 'default', errors: 0, warnings: 0, checks: [] } })
    fireEvent.click(screen.getByRole('button', { name: 'Run checks again' }))
    expect(await screen.findByText(/found no setup mistakes/)).toBeInTheDocument()
    expect(calls.filter((u) => u.pathname === '/api/v1/setup/checks')).toHaveLength(2)
    expect(screen.queryByRole('region', { name: 'Errors (2)' })).toBeNull()
  })

  it('shows a refusal as an error, never as a clean setup', async () => {
    routes['GET /api/v1/setup/checks'] = () => ({ status: 403, body: { error: { code: 'FORBIDDEN', message: 'setup checks require the admin role' } } })
    show()
    expect(await screen.findByRole('alert')).toHaveTextContent('setup checks require the admin role')
    expect(screen.queryByText(/found no setup mistakes/)).toBeNull()
  })

  it('downloads a quota file built from the plan, with warnings, unpriced models and validation shown', async () => {
    const blobs: Blob[] = []
    vi.spyOn(URL, 'createObjectURL').mockImplementation((b) => { blobs.push(b as Blob); return 'blob:quota' })
    vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {})
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
    show()
    fireEvent.change(screen.getByLabelText('Concurrent calls across the tenant in a first policy'), { target: { value: '32' } })
    fireEvent.click(screen.getByRole('button', { name: 'Download quota file' }))
    expect(await screen.findByText(/Downloaded quota.json/)).toBeInTheDocument()
    expect(calls.find((u) => u.pathname === '/api/v1/quota/deployment-plan')!.searchParams.get('concurrency')).toBe('32')
    expect(click).toHaveBeenCalledTimes(1)
    const text = await blobs[0].text()
    expect(text).toContain('"limit": 9007199254740993')
    const file = JSON.parse(text)
    expect(Object.keys(file)).toEqual(['host', 'version'])
    expect(file.version).toBe('v1')
    expect(file.host.max_membership_age).toBe(3600000000000)
    expect(file.host.bindings).toEqual([{ id: 'llmplex-s-op', tenant_id: 'default', plane: 'llmplex' }])
    expect(file.host.tenants).toHaveLength(1)
    expect(Object.keys(file.host.tenants[0])).toEqual(['activate', 'expected_digest', 'policy'])
    expect(file.host.tenants[0]).toMatchObject({ activate: true, expected_digest: 'sha256:abc', policy: { id: 'tenant-quota', revision: 2 } })
    expect(screen.getByText(/no quota policy is active for this tenant/)).toBeInTheDocument()
    expect(within(screen.getByRole('table', { name: 'Unpriced models' })).getByText('m2')).toBeInTheDocument()
    expect(screen.getByText('valid (compile)')).toBeInTheDocument()
    expect(screen.getByText(/merge the plan into it with the CLI/)).toBeInTheDocument()
  })

  it('downloads nothing when the plan does not validate', async () => {
    const create = vi.spyOn(URL, 'createObjectURL').mockReturnValue('blob:x')
    routes['GET /api/v1/quota/deployment-plan'] = () => ({ raw: planText.replace('"valid":true,"validator":"compile"', '"valid":false,"validator":"engine","error":"meter requests is ambiguous"') })
    show()
    fireEvent.click(screen.getByRole('button', { name: 'Download quota file' }))
    expect(await screen.findByText(/does not validate \(engine\): meter requests is ambiguous. Nothing was downloaded/)).toBeInTheDocument()
    expect(create).not.toHaveBeenCalled()
  })

  it('refuses a concurrency outside the server range before asking', () => {
    show()
    fireEvent.change(screen.getByLabelText('Concurrent calls across the tenant in a first policy'), { target: { value: '0' } })
    expect(screen.getByRole('button', { name: 'Download quota file' })).toBeDisabled()
  })

  it('is refused to a caller without the admin role', () => {
    access = accessFrom(['deployer'])
    show(<RequireRole need="admin" what="Setup checks"><Setup /></RequireRole>)
    expect(screen.queryByRole('heading', { name: 'Setup' })).toBeNull()
    expect(calls).toHaveLength(0)
  })
})

describe('quota file', () => {
  const plan = (over: Partial<QuotaDeploymentPlan> = {}): QuotaDeploymentPlan => ({
    tenant_id: 't', policy: { id: 'p', big: 12345678901234567890n }, max_membership_age: 3600000000000, bindings: [], generated: 0, kept: 0,
    dropped: [], price_books: [], unpriced: [], validation: { valid: true, validator: 'compile' }, warnings: [], ...over,
  })
  it('leaves out expected_digest when the plan has none, and keeps big integers exact', () => {
    const text = quotaFileFromPlan(plan())
    expect(text).toContain('"big": 12345678901234567890')
    expect(Object.keys(JSON.parse(text).host.tenants[0])).toEqual(['activate', 'policy'])
  })
  it('refuses a plan that does not validate', () => {
    expect(() => quotaFileFromPlan(plan({ validation: { valid: false, validator: 'engine', error: 'bad' } }))).toThrow(/does not validate \(engine\): bad/)
  })
  it('prints JSON with two-space indentation', () => {
    expect(prettyJSON({ a: [1, 'x'], b: {}, c: [] })).toBe('{\n  "a": [\n    1,\n    "x"\n  ],\n  "b": {},\n  "c": []\n}')
  })
})

