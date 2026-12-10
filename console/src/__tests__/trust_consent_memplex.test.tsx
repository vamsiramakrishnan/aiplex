import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { AuthProvider } from '../hooks/useAuth'
import { ToastProvider } from '../components/Toast'
import Approvals from '../pages/Approvals'
import Memory from '../pages/Memory'
import AuditLog from '../pages/AuditLog'
import { RequestExplanation } from '../components/RequestExplanation'
import { NAV_SPEC } from '../components/navItems'

type RouteHandler = (url: URL, init?: RequestInit) => {
  status?: number
  body?: unknown
  rawText?: string
  headers?: Record<string, string>
}

function makeJSONResponse(status: number, body: unknown, headers: Record<string, string> = {}) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json', ...headers },
  })
}

describe('Trust ledger, JIT consent, MemPlex v2, and attestations UI', () => {
  const calls: { method: string; url: URL; init?: RequestInit }[] = []
  let routes: Record<string, RouteHandler>

  beforeEach(() => {
    vi.restoreAllMocks()
    localStorage.clear()
    calls.length = 0
    routes = {
      'GET /api/v1/iam/whoami': () => ({
        body: {
          identity: {
            principal_id: 'alice@acme.test',
            subject: 'alice-sub',
            email: 'alice@acme.test',
            display_name: 'Alice',
          },
          roles: ['admin'],
          scopes: ['*'],
          tenant_id: 'acme',
          tenancy_mode: 'multi',
          deployment_scoped: true,
        },
      }),
      'GET /api/v1/modules/capabilities': () => ({
        body: { mode: 'full', capabilities: [] },
      }),
    }

    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = new URL(typeof input === 'string' ? input : input.toString(), 'http://localhost')
        const method = (init?.method ?? 'GET').toUpperCase()
        calls.push({ method, url, init })
        const handler = routes[`${method} ${url.pathname}`]
        if (!handler) return makeJSONResponse(200, {})
        const res = handler(url, init)
        if (res.rawText !== undefined) {
          return new Response(res.rawText, {
            status: res.status ?? 200,
            headers: { 'Content-Type': 'application/x-ndjson', ...(res.headers ?? {}) },
          })
        }
        return makeJSONResponse(res.status ?? 200, res.body ?? {}, res.headers)
      }),
    )
  })

  afterEach(() => {
    cleanup()
    vi.unstubAllGlobals()
  })

  function mountWithAuth(node: React.ReactNode) {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
    return render(
      <QueryClientProvider client={qc}>
        <MemoryRouter>
          <AuthProvider>
            <ToastProvider>{node}</ToastProvider>
          </AuthProvider>
        </MemoryRouter>
      </QueryClientProvider>,
    )
  }

  it('registers Memory and Approvals in NAV_SPEC', () => {
    expect(NAV_SPEC.some((item) => 'to' in item && item.to === '/memory')).toBe(true)
    expect(NAV_SPEC.some((item) => 'to' in item && item.to === '/approvals')).toBe(true)
  })

  it('Approvals: lists requests, enforces required justification locally, and posts /approve with reason', async () => {
    const pendingItem = {
      id: 'elev_0123456789abcdef01234567',
      tenant_id: 'acme',
      canonical_uri: 'aiplex://acme/tool/github/delete',
      plane: 'tool',
      principal_id: 'bob@acme.test',
      args_digest: 'sha256:abcd',
      policy_id: 'pol-1',
      rule_id: 'rule-1',
      approver_roles: ['admin'],
      approver_requirements: [{ policy_id: 'pol-1', rule_id: 'rule-1', approver_roles: ['admin'], approver_groups: ['secops'] }],
      require_justification: true,
      status: 'pending',
      max_uses: 1,
      use_count: 0,
      expires_at: '2026-12-10T05:00:00Z',
    }
    routes['GET /api/v1/approvals'] = () => ({ body: { approvals: [pendingItem] } })
    routes['POST /api/v1/approvals/elev_0123456789abcdef01234567/approve'] = () => ({
      body: { ...pendingItem, status: 'approved', decision_reason: 'INC-42' },
    })

    mountWithAuth(<Approvals />)
    expect((await screen.findAllByText('aiplex://acme/tool/github/delete')).length).toBeGreaterThanOrEqual(1)
    expect(screen.getByText(/pol-1\/rule-1 \(roles: admin; groups: secops\)/)).toBeInTheDocument()

    // Trying to approve without a justification when require_justification=true fails closed before network call.
    fireEvent.click(screen.getByRole('button', { name: 'Approve request' }))
    expect(await screen.findByText(/justification reason is required/i)).toBeInTheDocument()
    expect(calls.some((c) => c.method === 'POST')).toBe(false)

    fireEvent.change(screen.getByLabelText(/^Reason/i), { target: { value: 'INC-42' } })
    fireEvent.click(screen.getByRole('button', { name: 'Approve request' }))

    await waitFor(() => {
      const post = calls.find((c) => c.method === 'POST' && c.url.pathname.endsWith('/approve'))
      expect(post).toBeDefined()
      expect(JSON.parse(String(post!.init?.body))).toEqual({ reason: 'INC-42' })
    })
  })

  it('Memory: lists namespaces, puts an entry, and runs hybrid search', async () => {
    routes['GET /api/v1/memory/namespaces'] = () => ({
      body: {
        namespaces: [{
          id: 'team-notes',
          visibility: 'tenant',
          max_entries: 100,
          max_ttl_seconds: 3600,
          enable_hooks: true,
          revision: 2,
        }],
      },
    })
    routes['GET /api/v1/memory/namespaces/team-notes/entries'] = () => ({
      body: { entries: [] },
    })
    routes['PUT /api/v1/memory/namespaces/team-notes/entries/runbook/deploy'] = () => ({
      body: { namespace: 'team-notes', key: 'runbook/deploy', text: 'Use canary ring', revision: 1 },
    })
    routes['POST /api/v1/memory/namespaces/team-notes/search'] = () => ({
      body: {
        results: [{
          score: 0.88,
          entry: { namespace: 'team-notes', key: 'runbook/deploy', text: 'Use canary ring', revision: 1 },
        }],
      },
    })

    mountWithAuth(<Memory />)
    expect(await screen.findByText('Namespace team-notes')).toBeInTheDocument()

    fireEvent.change(screen.getByLabelText(/^Entry key/i), { target: { value: 'runbook/deploy' } })
    fireEvent.change(screen.getByLabelText(/^Content/i), { target: { value: 'Use canary ring' } })
    fireEvent.click(screen.getByRole('button', { name: 'Put entry' }))

    await waitFor(() => {
      const putCall = calls.find((c) => c.method === 'PUT' && c.url.pathname.endsWith('/entries/runbook/deploy'))
      expect(putCall).toBeDefined()
      expect(JSON.parse(String(putCall!.init?.body))).toEqual({ text: 'Use canary ring' })
    })

    fireEvent.click(screen.getByRole('tab', { name: 'Search' }))
    fireEvent.change(screen.getByLabelText(/^Search query/i), { target: { value: 'canary' } })
    fireEvent.click(screen.getByRole('button', { name: 'Run search' }))

    expect(await screen.findByText('0.880')).toBeInTheDocument()
    expect(screen.getByText('runbook/deploy')).toBeInTheDocument()
  })

  it('AuditLog: renders Signed checkpoint details when available', async () => {
    routes['GET /api/v1/audit/checkpoint'] = () => ({
      body: {
        tenant_id: 'acme',
        key_id: 'audit-k1',
        algorithm: 'ed25519',
        chain_seq: 42,
        head_hash: 'sha256:' + 'f'.repeat(64),
        public_key_pem: '-----BEGIN PUBLIC KEY-----\nMCowBQYDK2VwAyEA\n-----END PUBLIC KEY-----\n',
        event_count: 42,
        generated_at: '2026-12-09T12:00:00Z',
        signature: 'sig-base64',
      },
    })
    routes['GET /api/v1/audit'] = () => ({ body: { events: [] } })

    mountWithAuth(<AuditLog />)
    expect(await screen.findByText('sha256:' + 'f'.repeat(64))).toBeInTheDocument()
    expect(screen.getByText('audit-k1')).toBeInTheDocument()
  })

  it('RequestExplanation: renders approval_id and workspace attestations preserving unknown counts and booleans as em-dash', async () => {
    routes['GET /api/v1/usage/requests/req-1/explanation'] = () => ({
      body: {
        request_id: 'req-1',
        truncated: false,
        exchanges: [{
          record_id: 'rec-1',
          request_id: 'req-1',
          plane: 'tool',
          operation: 'tools/call',
          status: 'ok',
          dispatch: 'dispatched',
          delivery: 'complete',
          usage_bound: 'none',
          quota_state: 'settled',
          approval_id: 'elev_999',
        }],
        attestations: [{
          id: 'att_1',
          tenant_id: 'acme',
          request_id: 'req-1',
          canonical_uri: 'aiplex://acme/workspace/run-1',
          signature_status: 'verified',
          attestation_hash: 'sha256:' + 'a'.repeat(64),
          created_at: '2026-12-09T12:00:00Z',
          revision: 1,
          workspace: {
            before_tree_hash: 'sha256:' + '1'.repeat(64),
            diff_digest: 'sha256:' + '2'.repeat(64),
            changed_files: null,
          },
          sandbox: {
            runtime: 'bwrap',
            isolation_level: 'kernel',
            network_policy: 'deny_all',
            seccomp_enforced: null,
          },
        }],
      },
    })

    mountWithAuth(<RequestExplanation requestId="req-1" />)
    expect(await screen.findByText('elev_999')).toBeInTheDocument()
    const attTable = await screen.findByRole('table', { name: 'Workspace attestations for req-1' })
    expect(within(attTable).getByText('att_1')).toBeInTheDocument()
    expect(within(attTable).getByText('verified')).toBeInTheDocument()
    expect(within(attTable).getByText('aiplex://acme/workspace/run-1')).toBeInTheDocument()
    // changed_files=null and seccomp_enforced=null must render as '—', never '0' or 'false'
    expect(within(attTable).queryByText('false')).toBeNull()
    expect(within(attTable).getAllByText('—').length).toBeGreaterThanOrEqual(2)
  })
})
