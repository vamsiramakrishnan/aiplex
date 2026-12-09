import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { AuthProvider } from '../hooks/useAuth'
import { ToastProvider } from '../components/Toast'
import Dashboard from '../pages/Dashboard'
import Tenants from '../pages/Tenants'
import LLMPlex from '../pages/LLMPlex'
import Runs from '../pages/Runs'
import A2APlex from '../pages/A2APlex'
import SkillsPlex from '../pages/SkillsPlex'
import AuditLog from '../pages/AuditLog'
import Usage from '../pages/Usage'
import { IdentityCard } from '../components/YourAccess'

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

describe('Unit 6A: Page-level consumer cohesion integration checks', () => {
  const calls: { method: string; url: URL; init?: RequestInit }[] = []
  let routes: Record<string, RouteHandler>
  let whoamiIdentity: Record<string, unknown>
  let whoamiExtra: Record<string, unknown>

  beforeEach(() => {
    vi.restoreAllMocks()
    localStorage.clear()
    calls.length = 0
    whoamiIdentity = {
      principal_id: 'principal-' + 'a'.repeat(64),
      subject: 'user-subj-1',
      email: 'alice@example.com',
      display_name: 'Alice',
    }
    whoamiExtra = {
      roles: ['admin'],
      scopes: ['llm:model:*'],
      tenant_id: 'acme',
      tenancy_mode: 'multi',
      deployment_scoped: true,
    }

    routes = {
      'GET /api/v1/iam/whoami': () => ({
        body: { identity: whoamiIdentity, ...whoamiExtra },
      }),
      'GET /api/v1/modules/capabilities': () => ({
        body: {
          mode: 'full',
          capabilities: [
            { id: 'tape', module: 'tape', enabled: true, configured: true, ready: true, simulated: false, state: 'ready' },
            { id: 'tape.actions', module: 'tape', enabled: true, configured: true, ready: true, simulated: false, state: 'ready' },
            { id: 'usage', module: 'usage', enabled: true, configured: true, ready: true, simulated: false, state: 'ready' },
          ],
        },
      }),
    }

    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = new URL(typeof input === 'string' ? input : input.toString(), 'http://localhost')
        const method = (init?.method ?? 'GET').toUpperCase()
        calls.push({ method, url, init })
        const handler = routes[`${method} ${url.pathname}`]
        if (!handler) {
          return makeJSONResponse(200, {})
        }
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

  function mountWithAuth(node: React.ReactNode, initialEntry = '/') {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
    return render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={[initialEntry]}>
          <AuthProvider>
            <ToastProvider>{node}</ToastProvider>
          </AuthProvider>
        </MemoryRouter>
      </QueryClientProvider>,
    )
  }

  it('Dashboard: requests source=managed separately from reported usage and renders H3 exact daily_cost, truncation, and delegations_recorded_total', async () => {
    routes['GET /api/v1/dashboard/stats'] = () => ({
      body: {
        active_planes: { llmplex: 2 },
        daily_requests: 15,
        daily_tokens: 4000,
        daily_cost: [
          { currency: 'USD', basis: 'settled', amount: '1250000', scale: 6, records: 12 },
          { currency: 'USD', basis: 'estimated', amount: '3500', scale: 6, records: 3 },
        ],
        daily_usage_truncated: true,
        delegations_recorded_total: 9,
      },
    })
    routes['GET /api/v1/usage/summary'] = (url) => {
      const source = url.searchParams.get('source')
      if (source === 'reported') {
        return {
          body: {
            group_by: [],
            records_scanned: 4,
            truncated: false,
            groups: [
              {
                key: {},
                records: 4,
                requests: 4,
                denied: 0,
                errors: 0,
                unknown_usage_records: 0,
                unknown_cost_records: 0,
                tokens: { input_tokens: 200, output_tokens: 50, total_tokens: 250 },
                tokens_unknown: {},
                cost: [{ currency: 'USD', basis: 'reported', amount: '500000', scale: 6, records: 4 }],
              },
            ],
          },
        }
      }
      return {
        body: {
          group_by: [],
          records_scanned: 15,
          truncated: false,
          groups: [
            {
              key: {},
              records: 15,
              requests: 15,
              denied: 0,
              errors: 0,
              unknown_usage_records: 0,
              unknown_cost_records: 0,
              tokens: { input_tokens: 3000, output_tokens: 1000, total_tokens: 4000 },
              tokens_unknown: {},
              cost: [{ currency: 'USD', basis: 'settled', amount: '1250000', scale: 6, records: 12 }],
            },
          ],
        },
      }
    }
    routes['GET /api/v1/policies/denials'] = () => ({ body: [] })

    const firstDash = mountWithAuth(<Dashboard />)
    await waitFor(() => {
      const summaryUrls = calls.filter((c) => c.url.pathname === '/api/v1/usage/summary').map((c) => c.url.searchParams.get('source'))
      expect(summaryUrls).toEqual(expect.arrayContaining(['managed', 'reported']))
    })
    expect(await screen.findByText(/USD 1\.250000/)).toBeInTheDocument()
    expect(screen.getByText(/Truncated:/)).toBeInTheDocument()
    expect(screen.getByText('9')).toBeInTheDocument()
    expect(screen.getByText(/Reported usage \(last 24 hours\)/)).toBeInTheDocument()
    expect(screen.getByText(/USD 0\.500000/)).toBeInTheDocument()
    firstDash.unmount()

    // When the usage ledger is unavailable, Dashboard falls back to H3 exact daily_cost totals (settled & estimated)
    routes['GET /api/v1/usage/summary'] = () => ({ status: 503, body: { code: 'USAGE_LEDGER_UNAVAILABLE', message: 'unavailable' } })
    mountWithAuth(<Dashboard />)
    expect(await screen.findByText(/USD 1\.250000/)).toBeInTheDocument()
    expect(screen.getByText(/USD 0\.003500/)).toBeInTheDocument()
  })

  it('Usage: explains early scan stop on empty page with next_cursor and offers Older continuation', async () => {
    routes['GET /api/v1/usage/summary'] = () => ({ body: { group_by: ['model_id'], groups: [], records_scanned: 0, truncated: false } })
    routes['GET /api/v1/usage/config'] = () => ({ body: { trace_url_template: '', feedback: false, feedback_comments: false, tag_keys_allowed: [] } })
    routes['GET /api/v1/usage/prices/'] = () => ({ body: [] })
    routes['GET /api/v1/usage/records'] = (url) => {
      if (url.searchParams.get('cursor') === 'c-next') {
        return {
          body: {
            records: [
              {
                id: 'r1',
                started_at: '2026-12-01T10:00:00Z',
                plane: 'llmplex',
                model_id: 'gpt-5',
                principal_id: 'alice',
                status: 'ok',
                requests: 1,
                usage: { input_tokens: 10, output_tokens: 5 },
                cost: { basis: 'settled', currency: 'USD', amount: '100', scale: 6 },
                latency_ms: 12,
              },
            ],
          },
        }
      }
      return { body: { records: [], scanned: 500, next_cursor: 'c-next' } }
    }

    mountWithAuth(<Usage />)
    expect(await screen.findByText(/scan window stopped early after reading 500 records/i)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Older' }))
    expect(await screen.findByText('gpt-5')).toBeInTheDocument()
  })

  it('Tenants: sends default_budget_usd as exact decimal string, preserves stored tags & unknown fields, labels recorded-only fields, and handles 412 conflict', async () => {
    const storedTenant = {
      id: 'acme',
      revision: 3,
      registered: true,
      is_home: false,
      spec: {
        id: 'acme',
        display_name: 'Acme Corp',
        status: 'active',
        isolation_tier: 'dedicated-db',
        default_budget_usd: '125.50',
        tags: { env: 'prod', cost_center: 'eng-42' },
        future_tenant_flag: 'keep-me',
      },
      counts: { access_points: 1, budgets: 1, model_surfaces: 0, tool_connections: 0, agent_connections: 0, hook_policies: 0, access_policies: 0, alert_webhooks: 0 },
    }
    routes['GET /api/v1/tenants'] = () => ({ body: { tenancy_mode: 'multi', home_tenant: 'default', tenants: [storedTenant] } })
    routes['GET /api/v1/tenants/acme'] = () => ({ body: storedTenant, headers: { ETag: '"3"' } })
    let putCount = 0
    routes['PUT /api/v1/tenants/acme'] = () => {
      putCount++
      if (putCount === 1) {
        return {
          status: 412,
          body: { code: 'REVISION_CONFLICT', message: 'tenant revision changed' },
          headers: { 'X-Aiplex-Request-Id': 'req-ten-412' },
        }
      }
      return { body: { ...storedTenant, revision: 4 } }
    }

    mountWithAuth(<Tenants />)
    fireEvent.click(await screen.findByRole('button', { name: 'Edit acme' }))
    expect(await screen.findByText(/Isolation tier \(recorded metadata only\)/)).toBeInTheDocument()
    expect(screen.getByText(/Default monthly budget hint \(USD, recorded only\)/)).toBeInTheDocument()
    expect(screen.getByText(/Stored tags preserved on save: env=prod, cost_center=eng-42/)).toBeInTheDocument()

    fireEvent.change(screen.getByLabelText(/Default monthly budget hint/), { target: { value: '250.75' } })
    fireEvent.click(screen.getByRole('button', { name: 'Update tenant' }))

    expect(await screen.findByText(/Nothing was saved; load latest/)).toBeInTheDocument()
    expect(screen.getByRole('alert')).toHaveTextContent('Request ID: req-ten-412')

    const firstPut = calls.filter((c) => c.method === 'PUT' && c.url.pathname === '/api/v1/tenants/acme')[0]
    const sentBody = JSON.parse(firstPut.init!.body as string)
    expect(sentBody.default_budget_usd).toBe('250.75')
    expect(typeof sentBody.default_budget_usd).toBe('string')
    expect(sentBody.tags).toEqual({ env: 'prod', cost_center: 'eng-42' })
    expect(sentBody.future_tenant_flag).toBe('keep-me')
  })

  it('LLMPlex: preserves cache_ttl_seconds, rate_limit, owner, monthly/token thresholds, exact max_daily_cost, clears stale exact cost when edited, and renders warning-only & conflict notices', async () => {
    const storedRoute = {
      revision: 6,
      id: 'route-gpt-5',
      model_id: 'gpt-5',
      owner: 'team-platform',
      backends: [{ provider: 'openai', model_id: 'gpt-5-2026', weight: 100, enabled: true }],
      fallbacks: ['gpt-4.1'],
      cache_ttl_seconds: 120,
      rate_limit: { requests_per_minute: 600, tokens_per_minute: 200000, burst_size: 40 },
      retired_backends: ['old-backend'],
      budget: {
        max_daily_cost: { currency: 'USD', basis: 'reported', amount: '12500000', scale: 6 },
        max_daily_cost_usd: 12.5,
        max_monthly_cost: { currency: 'USD', basis: 'reported', amount: '300000000', scale: 6 },
        max_daily_tokens: 500000,
        alert_threshold_pct: 75,
      },
    }
    routes['GET /api/v1/catalog'] = () => ({ body: { templates: [], total: 0, page: 0, page_size: 20 } })
    routes['GET /api/v1/instances'] = () => ({ body: [] })
    routes['GET /api/v1/llm/routes'] = () => ({ body: [storedRoute] })
    let routePutCount = 0
    routes['PUT /api/v1/llm/routes/gpt-5'] = () => {
      routePutCount++
      if (routePutCount === 1) {
        return { status: 412, body: { code: 'REVISION_CONFLICT', message: 'route changed' }, headers: { 'X-Aiplex-Request-Id': 'req-llm-412' } }
      }
      return { body: { ...storedRoute, revision: 7 } }
    }

    mountWithAuth(<LLMPlex />)
    fireEvent.click(await screen.findByRole('tab', { name: 'Routes' }))
    expect(await screen.findByText(/USD 12\.500000\/day, USD 300\.000000\/month, 500,000 tokens\/day \(alert at 75%\) — reporting threshold \(warning only\)/)).toBeInTheDocument()
    expect(screen.getByText(/Cache TTL: 120 s · 600 req\/min, 200,000 tok\/min, burst 40/)).toBeInTheDocument()

    // Edit without changing daily cost -> keeps exact max_daily_cost + all unedited fields
    fireEvent.click(screen.getByRole('button', { name: 'Edit route gpt-5' }))
    expect(screen.getByText(/Existing route settings outside this form/)).toBeInTheDocument()
    fireEvent.change(screen.getByLabelText('Alert threshold (%)'), { target: { value: '90' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save route' }))

    expect(await screen.findByText(/Nothing was saved; load latest/)).toBeInTheDocument()
    const put1 = JSON.parse(calls.find((c) => c.method === 'PUT' && c.url.pathname === '/api/v1/llm/routes/gpt-5')!.init!.body as string)
    expect(put1).toMatchObject({
      owner: 'team-platform',
      cache_ttl_seconds: 120,
      rate_limit: storedRoute.rate_limit,
      retired_backends: ['old-backend'],
      budget: {
        max_daily_cost: storedRoute.budget.max_daily_cost,
        max_monthly_cost: storedRoute.budget.max_monthly_cost,
        max_daily_tokens: 500000,
        alert_threshold_pct: 90,
      },
    })

    // Edit daily cost -> clears stale max_daily_cost so server normalizes from new max_daily_cost_usd
    fireEvent.change(screen.getByLabelText('Max daily cost (USD)'), { target: { value: '25.5' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save route' }))
    await waitFor(() => expect(routePutCount).toBe(2))
    const put2 = JSON.parse(calls.filter((c) => c.method === 'PUT' && c.url.pathname === '/api/v1/llm/routes/gpt-5')[1].init!.body as string)
    expect(put2.budget.max_daily_cost).toBeUndefined()
    expect(put2.budget.max_daily_cost_usd).toBe(25.5)
    expect(put2.budget.max_monthly_cost).toEqual(storedRoute.budget.max_monthly_cost)
    expect(put2.cache_ttl_seconds).toBe(120)
  })

  it('Runs: surfaces H4 {scanned, truncated, next_cursor} notice + Older button, keeps run.completed non-green, shows H13 exact Tape charge, and preserves Idempotency-Key across UI retry', async () => {
    const runItem = {
      run_id: 'run-h4-h13',
      tenant_id: 'acme',
      agent_id: 'agent-1',
      status: 'terminal',
      outcome: 'unknown',
      created_at: '2026-12-01T00:00:00Z',
      updated_at: '2026-12-01T00:01:00Z',
      budget_charged: { currency: 'USD', basis: 'reported', amount: '123456', scale: 6 },
      budget_usd_charged: 0.12,
    }
    routes['GET /api/v1/runs/_health'] = () => ({ body: { tape_enabled: true } })
    routes['GET /api/v1/runs'] = (url) => {
      if (url.searchParams.get('cursor') === 'c-runs-2') {
        return { body: { runs: [runItem], scanned: 50, truncated: false } }
      }
      return { body: { runs: [], scanned: 250, truncated: true, next_cursor: 'c-runs-2' } }
    }
    routes['GET /api/v1/runs/run-h4-h13'] = () => ({ body: runItem })
    routes['GET /api/v1/runs/run-h4-h13/effects'] = () => ({ body: { effects: [] } })
    routes['GET /api/v1/runs/run-h4-h13/obligations'] = () => ({ body: { obligations: [] } })
    routes['GET /api/v1/runs/run-h4-h13/budgets'] = () => ({
      body: { budgets: [{ seq: 1, kind: 'budget.charged', at: '2026-12-01T00:00:10Z', payload_json: '{"cost":{"currency":"USD","basis":"reported","amount":"123456","scale":6}}' }] },
    })
    routes['GET /api/v1/runs/run-h4-h13/operator-audit'] = () => ({ body: { audit: [] } })
    routes['GET /api/v1/runs/run-h4-h13/events'] = () => ({
      body: { events: [{ run_id: 'run-h4-h13', seq: 1, kind: 'run.completed', at: '2026-12-01T00:01:00Z' }] },
    })

    let redriveCount = 0
    routes['POST /api/v1/runs/run-h4-h13/redrive'] = () => {
      redriveCount++
      if (redriveCount === 1) return { status: 503, body: { code: 'TAPE_UNAVAILABLE', message: 'tape busy' } }
      return { body: { accepted: true } }
    }

    mountWithAuth(<Runs />)
    expect(await screen.findByText(/Scanned the newest 250 run\(s\)/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Older' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Run run-h4-h13' }))

    expect(await screen.findByText('Total charged: USD 0.123456')).toBeInTheDocument()
    expect(screen.getAllByText(/reported by Tape, not QuotaPlex settlement/i).length).toBeGreaterThanOrEqual(2)
    const completedBadge = await screen.findByText('completed')
    expect(completedBadge.className).not.toContain('status-ok')
    expect(completedBadge.className).toContain('status-unknown')

    await waitFor(() => {
      expect(screen.queryByText('Checking action availability…')).not.toBeInTheDocument()
      expect(screen.getByRole('button', { name: 'Redrive' })).toBeEnabled()
    })
    fireEvent.click(screen.getByRole('button', { name: 'Redrive' }))
    const retryBtn = await screen.findByRole('button', { name: 'Retry' })
    fireEvent.click(retryBtn)
    await waitFor(() => expect(redriveCount).toBe(2))

    const redriveCalls = calls.filter((c) => c.method === 'POST' && c.url.pathname === '/api/v1/runs/run-h4-h13/redrive')
    expect(redriveCalls).toHaveLength(2)
    const k1 = (redriveCalls[0].init!.headers as Record<string, string>)['Idempotency-Key']
    const k2 = (redriveCalls[1].init!.headers as Record<string, string>)['Idempotency-Key']
    expect(k1).toBe(k2)
  })

  it('A2APlex & SkillsPlex: shows reported history provenance, H15 updated_by/updated_at, H9 unknown badge, and H8 cursor paging', async () => {
    routes['GET /api/v1/catalog'] = () => ({ body: { templates: [], total: 0, page: 0, page_size: 20 } })
    routes['GET /api/v1/a2a/agents'] = () => ({ body: [] })
    routes['GET /api/v1/a2a/delegations'] = (url) => {
      if (url.searchParams.get('cursor') === 'del-2') {
        return {
          body: {
            delegations: [
              { id: 'd2', caller_agent_id: 'agent-b', callee_agent_id: 'agent-c', task_type: 'summarize', status: 'completed', user_id: 'u2', started_at: '2026-12-01T00:00:00Z', reported_by: 'reporter-2', updated_by: 'updater-2', updated_at: '2026-12-01T00:05:00Z' },
            ],
          },
        }
      }
      return {
        body: {
          delegations: [
            { id: 'd1', caller_agent_id: 'agent-a', callee_agent_id: 'agent-b', task_type: 'search', status: 'completed', user_id: 'u1', started_at: '2026-12-01T00:00:00Z', reported_by: 'reporter-1' },
          ],
          next_cursor: 'del-2',
        },
      }
    }

    const a2a = mountWithAuth(<A2APlex />)
    fireEvent.click(await screen.findByRole('tab', { name: 'Delegations' }))
    expect(await screen.findByText(/Reported history/)).toBeInTheDocument()
    expect(screen.getByText('reporter-1')).toBeInTheDocument()
    expect(screen.getByText('not updated')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Older' }))
    expect(await screen.findByText('updater-2')).toBeInTheDocument()
    a2a.unmount()

    routes['GET /api/v1/skills/servers'] = () => ({ body: [] })
    routes['GET /api/v1/skills/invocations'] = (url) => {
      if (url.searchParams.get('cursor') === 'inv-2') {
        return { body: { invocations: [{ id: 'i2', agent_id: 'a2', instance_id: 's1', skill_name: 'sk2', status: 'success', started_at: '2026-12-01T00:00:00Z', reported_by: 'agent-reporter-2' }] } }
      }
      return { body: { invocations: [{ id: 'i1', agent_id: 'a1', instance_id: 's1', skill_name: 'sk1', status: '', started_at: '2026-12-01T00:00:00Z', reported_by: 'agent-reporter-1' }], next_cursor: 'inv-2' } }
    }

    mountWithAuth(<SkillsPlex />)
    fireEvent.click(await screen.findByRole('tab', { name: 'Invocations' }))
    expect(await screen.findByText(/Reported history/)).toBeInTheDocument()
    expect(screen.getByText('agent-reporter-1')).toBeInTheDocument()
    const row1 = screen.getByText('sk1').closest('tr')!
    const statusBadge = within(row1).getByText('unknown', { selector: 'span' })
    expect(statusBadge.className).toContain('status-unknown')
    fireEvent.click(screen.getByRole('button', { name: 'Older' }))
    expect(await screen.findByText('agent-reporter-2')).toBeInTheDocument()
  })

  it('AuditLog: fails closed on 503 AUDIT_UNAVAILABLE and surfaces NDJSON ExportTrailer truncated/error statuses', async () => {
    routes['GET /api/v1/audit'] = () => ({
      status: 503,
      body: { code: 'AUDIT_UNAVAILABLE', message: 'audit store disabled' },
      headers: { 'X-Aiplex-Request-Id': 'req-aud-503' },
    })

    const anchorClick = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
    vi.stubGlobal('URL', Object.assign(URL, { createObjectURL: vi.fn(() => 'blob:mock'), revokeObjectURL: vi.fn() }))

    mountWithAuth(<AuditLog />)
    const errAlert = await screen.findByRole('alert')
    expect(errAlert).toHaveTextContent(/The audit store is unavailable/)
    expect(errAlert).toHaveTextContent(/Request ID: req-aud-503/)
    expect(screen.queryByText(/No control-plane changes/)).toBeNull()

    // Error trailer fails closed without triggering a download
    routes['GET /api/v1/audit/export'] = () => ({
      rawText: '{"id":"e1","timestamp":"2026-12-01T00:00:00Z","tenant_id":"acme","principal_id":"p","method":"PUT","path":"/x","action":"upsert","resource_kind":"budget","status_code":200,"duration_ms":1}\n{"export_status":"error","events":1,"next_cursor":"c-err","error":"disk failure"}\n',
    })
    fireEvent.click(screen.getByRole('button', { name: 'Export SIEM NDJSON' }))
    expect(await screen.findByText(/SIEM audit export failed after 1 event\(s\): disk failure \(resume cursor: c-err\)/)).toBeInTheDocument()
    expect(anchorClick).not.toHaveBeenCalled()

    // Truncated trailer warns user about partial download & resume cursor
    routes['GET /api/v1/audit/export'] = () => ({
      rawText: '{"id":"e1","timestamp":"2026-12-01T00:00:00Z","tenant_id":"acme","principal_id":"p","method":"PUT","path":"/x","action":"upsert","resource_kind":"budget","status_code":200,"duration_ms":1}\n{"export_status":"truncated","events":10000,"next_cursor":"c-10k"}\n',
    })
    fireEvent.click(screen.getByRole('button', { name: 'Export SIEM NDJSON' }))
    expect(await screen.findByText(/SIEM audit export truncated at 10000 event\(s\); the download is partial\. Resume from cursor c-10k\./)).toBeInTheDocument()
    expect(anchorClick).toHaveBeenCalledTimes(1)
  })

  it('IdentityCard: separates Principal, Email, Actor, OAuth client, Tenant, and H14 tenant_unresolved_reason + groups_known rows', async () => {
    whoamiIdentity = {
      principal_id: 'principal-' + 'b'.repeat(64),
      subject: 'opaque-sub-9',
      actor_id: 'spiffe://cluster/agent/tutor',
      actor_subject: 'agent-tutor',
      authorized_party: 'claude-code-oauth',
      groups: [],
      groups_known: false,
    }
    whoamiExtra = {
      roles: [],
      scopes: ['llm:model:m'],
      tenant_unresolved_reason: 'ambiguous_grants',
    }

    mountWithAuth(<IdentityCard />)
    expect(await screen.findByText('principal-' + 'b'.repeat(64))).toBeInTheDocument()
    // Absent email must NEVER show Principal ID or subject under an "Email" label
    expect(screen.queryByText('Email')).not.toBeInTheDocument()
    expect(screen.getByText('spiffe://cluster/agent/tutor')).toBeInTheDocument()
    expect(screen.getByText(/acting for the principal, subject agent-tutor/)).toBeInTheDocument()
    expect(screen.getByText('claude-code-oauth')).toBeInTheDocument()
    expect(screen.getByText(/unknown \(ambiguous grants across multiple tenants\)/)).toBeInTheDocument()
    expect(screen.getByText('unknown (not verified for this token)')).toBeInTheDocument()
  })
})
