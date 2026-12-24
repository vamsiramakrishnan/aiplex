import { readFileSync } from 'node:fs'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import Alerts from '../pages/Alerts'
import AuditLog, { ACTIONS, RESOURCE_KINDS } from '../pages/AuditLog'
import Networking from '../pages/Networking'
import Platform from '../pages/Platform'
import IntegrationsHub, { OTEL_QUICKSTART } from '../pages/IntegrationsHub'
import { ToastProvider } from '../components/Toast'
import * as alertsApi from '../api/alerts'
import * as auditApi from '../api/audit'
import * as networkingApi from '../api/networking'
import * as integrationsApi from '../api/integrations'
import * as accessPointsApi from '../api/accessPoints'

vi.mock('../api/alerts', () => ({
  listAlertEventTypes: vi.fn(), listAlertWebhooks: vi.fn(), putAlertWebhook: vi.fn(), deleteAlertWebhook: vi.fn(), testAlertWebhook: vi.fn(),
}))
vi.mock('../api/audit', () => ({ listAuditEvents: vi.fn(), getAuditCheckpoint: vi.fn(), exportAuditNDJSON: vi.fn() }))
vi.mock('../api/networking', () => ({ listNetworkProfiles: vi.fn(), listDeploymentIntents: vi.fn(), listNetworkPlans: vi.fn() }))
vi.mock('../api/integrations', () => ({
  getPlatformPosture: vi.fn(), getMDMCatalog: vi.fn(), renderMDMBundle: vi.fn(), renderEnvoyLiteBundle: vi.fn(), discoverOIDC: vi.fn(),
}))
vi.mock('../api/accessPoints', () => ({ listAccessPoints: vi.fn() }))

function mount(node: React.ReactNode, entry = '/') {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}><MemoryRouter initialEntries={[entry]}><ToastProvider>{node}</ToastProvider></MemoryRouter></QueryClientProvider>,
  )
}

const hook = {
  id: 'finops-slack', revision: 3,
  spec: { id: 'finops-slack', display_name: 'FinOps Slack', enabled: false, format: 'slack' as const, url: 'https://hooks.slack.com/services/T00/B00/SECRETSECRET', events: ['budget.exhausted'] },
}

beforeEach(() => {
  vi.resetAllMocks()
  vi.mocked(accessPointsApi.listAccessPoints).mockResolvedValue([])
  vi.mocked(alertsApi.listAlertEventTypes).mockResolvedValue({ events: ['budget.exhausted'], formats: ['slack'] })
  vi.mocked(integrationsApi.getPlatformPosture).mockResolvedValue({
    posture: { storage_backend: 'firestore', iap_enabled: false, otel_traces_exported: false, otel_metrics_exported: false, otel_logs_exported: false, development_mode: false },
    tenancy_mode: 'single', enabled_modules: [], iap_audience_hint: '', public_url: '', license: 'Apache-2.0',
    probes: [{ name: 'audit', healthy: true, detail: 'memory' }],
  } as never)
})

describe('Alerts', () => {
  it('omits the stale non-delivery notice, and says when the events cannot be loaded instead of guessing them', async () => {
    vi.mocked(alertsApi.listAlertWebhooks).mockResolvedValue([])
    vi.mocked(alertsApi.listAlertEventTypes).mockRejectedValueOnce(new Error('unavailable')).mockResolvedValue({
      events: ['policy.denial'],
      event_types: [{ type: 'policy.denial', severities: ['warning'], description: 'A policy refused a request.' }],
      formats: ['slack'],
    })
    mount(<Alerts />)
    expect(await screen.findByText(/No alert webhooks yet/)).toBeInTheDocument()
    expect(screen.queryByText(/Nothing sends these events yet/)).not.toBeInTheDocument()
    expect(screen.queryByText(/budgets approach exhaustion/)).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Add webhook' }))
    expect(screen.getByText(/Could not load alert events: unavailable/)).toBeInTheDocument()
    expect(screen.getByLabelText('budget.exhausted')).toBeChecked()
    expect(screen.queryByLabelText('trust.quarantined')).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(await screen.findByLabelText('policy.denial')).toHaveAccessibleDescription('A policy refused a request.')
    expect(screen.getByLabelText('budget.exhausted')).toBeChecked()
  })

  it('shows a load error without the empty state', async () => {
    vi.mocked(alertsApi.listAlertWebhooks).mockRejectedValue(new Error('boom'))
    mount(<Alerts />)
    expect(await screen.findByText(/Could not load alert webhooks: boom/)).toBeInTheDocument()
    expect(screen.queryByText(/No alert webhooks yet/)).not.toBeInTheDocument()
  })

  it('asks before deleting, shortens the URL and shows paused as a status', async () => {
    vi.mocked(alertsApi.listAlertWebhooks).mockResolvedValue([hook])
    vi.mocked(alertsApi.deleteAlertWebhook).mockResolvedValue(undefined as never)
    mount(<Alerts />)
    expect(await screen.findByText('hooks.slack.com/services/…')).toBeInTheDocument()
    expect(screen.queryByText(/SECRETSECRET/)).not.toBeInTheDocument()
    expect(screen.getByText('paused')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Delete webhook finops-slack' }))
    expect(alertsApi.deleteAlertWebhook).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: 'Confirm delete' }))
    await waitFor(() => expect(alertsApi.deleteAlertWebhook).toHaveBeenCalledWith('finops-slack', 3))
  })

  it('says the webhook changed on a 412', async () => {
    vi.mocked(alertsApi.listAlertWebhooks).mockResolvedValue([hook])
    vi.mocked(alertsApi.deleteAlertWebhook).mockRejectedValue(Object.assign(new Error('conflict'), { status: 412 }))
    mount(<Alerts />)
    fireEvent.click(await screen.findByRole('button', { name: 'Delete webhook finops-slack' }))
    fireEvent.click(screen.getByRole('button', { name: 'Confirm delete' }))
    expect(await screen.findByText(/Nothing was saved; load latest/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Reload latest version' })).toBeInTheDocument()
  })
})

describe('Audit log', () => {
  it('filters only by kinds and actions the server records', () => {
    const src = readFileSync('../pkg/audit/audit.go', 'utf8')
    const serverKinds = new Set([...src.matchAll(/\{"\/[^"]+", "([a-z_]+)"\}/g)].map((m) => m[1]))
    for (const k of ['agent_identity', 'tool_authorization', 'tool_oauth_registration']) serverKinds.add(k)
    expect(RESOURCE_KINDS.filter((k) => !serverKinds.has(k))).toEqual([])
    const serverActions = new Set([...src.matchAll(/"([a-z]+)"/g)].map((m) => m[1]))
    expect(ACTIONS.filter((a) => !serverActions.has(a))).toEqual([])
    expect(RESOURCE_KINDS.every((k) => !k.includes('-'))).toBe(true)
  })

  it('shows a load error, not the empty state', async () => {
    vi.mocked(auditApi.listAuditEvents).mockRejectedValue(new Error('down'))
    mount(<AuditLog />)
    expect(await screen.findByText(/Could not load audit events: down/)).toBeInTheDocument()
    expect(screen.queryByText(/No control-plane changes/)).not.toBeInTheDocument()
    expect(screen.queryByText(/events on this page/)).not.toBeInTheDocument()
  })
})

describe('Audit log pagination and time', () => {
  const event = (id: string, timestamp: string) => ({ id, timestamp, tenant_id: 'default', principal_id: 'p', method: 'PUT', path: '/x', action: 'upsert', resource_kind: 'budget', resource_id: id, status_code: 200, duration_ms: 3 })

  it('pages with Newer and Older, disabled at the ends with a reason, and shows time with its UTC value in the title', async () => {
    vi.mocked(auditApi.listAuditEvents).mockResolvedValue({ events: [event('a1', '2026-12-02T22:00:00Z'), event('a2', 'not a date')], next_cursor: 'c2' } as never)
    mount(<AuditLog />)
    const pager = await screen.findByRole('navigation', { name: 'Pagination' })
    expect(within(pager).getByText('Page 1')).toBeInTheDocument()
    expect(within(pager).getByRole('button', { name: 'Newer' })).toBeDisabled()
    expect(within(pager).getByRole('button', { name: 'Older' })).toBeEnabled()
    expect(screen.getByRole('columnheader', { name: 'Time' })).toBeInTheDocument()
    expect(document.querySelector('time[title="2026-12-02T22:00:00.000Z"]')).not.toBeNull()
    expect(screen.getByText('unknown')).toBeInTheDocument()
    fireEvent.click(within(pager).getByRole('button', { name: 'Older' }))
    await waitFor(() => expect(auditApi.listAuditEvents).toHaveBeenLastCalledWith(expect.objectContaining({ cursor: 'c2' })))
    expect(await screen.findByText('Page 2')).toBeInTheDocument()
  })
})

describe('Audit log long identifiers', () => {
  it('shortens a long resource ID on one line, keeps it whole in the title and in the details', async () => {
    const long = 'principal-' + 'ab12'.repeat(16)
    vi.mocked(auditApi.listAuditEvents).mockResolvedValue({ events: [{ id: 'a1', timestamp: '2026-12-02T22:00:00Z', tenant_id: 'default', principal_id: 'p', method: 'PUT', path: '/x', action: 'upsert', resource_kind: 'user_scopes', resource_id: long, status_code: 200, duration_ms: 3 }] } as never)
    mount(<AuditLog />)
    const short = await screen.findByTitle(long)
    expect(short).toHaveClass('whitespace-nowrap')
    expect(short).toHaveTextContent(long)
    fireEvent.click(screen.getByRole('button', { name: 'user_scopes' }))
    expect(screen.getByText('Resource ID')).toBeInTheDocument()
  })
})

describe('Audit log actions', () => {
  it('reports a failed SIEM export in a notice next to the control', async () => {
    vi.mocked(auditApi.listAuditEvents).mockResolvedValue({ events: [] } as never)
    vi.mocked(auditApi.exportAuditNDJSON).mockRejectedValue(new Error('SIEM sink down'))
    mount(<AuditLog />)
    const button = await screen.findByRole('button', { name: 'Export SIEM NDJSON' })
    fireEvent.click(button)
    expect(await screen.findByRole('alert')).toHaveTextContent('SIEM sink down')
  })

  it('draws the pager under an empty page that carries a cursor, and none when there is neither cursor nor previous page', async () => {
    vi.mocked(auditApi.listAuditEvents).mockResolvedValue({ events: [], next_cursor: 'c2' } as never)
    const first = mount(<AuditLog />)
    await screen.findByText('No events matched in the part of the log searched so far; choose Older to keep searching.')
    const pager = screen.getByRole('navigation', { name: 'Pagination' })
    expect(within(pager).getByRole('button', { name: 'Older' })).toBeEnabled()
    expect(within(pager).getByRole('button', { name: 'Newer' })).toBeDisabled()
    first.unmount()
    vi.mocked(auditApi.listAuditEvents).mockResolvedValue({ events: [] } as never)
    mount(<AuditLog />)
    await screen.findByText('No control-plane changes are recorded for this filter.')
    expect(screen.queryByRole('navigation', { name: 'Pagination' })).toBeNull()
  })
})

describe('Networking', () => {
  it('reads the stored record shape and offers no actions the server rejects', async () => {
    vi.mocked(networkingApi.listNetworkProfiles).mockResolvedValue([{ id: 'egress', revision: 2, spec: { kind: 'kubernetes-egress' } }])
    vi.mocked(networkingApi.listDeploymentIntents).mockResolvedValue([{ id: 'web', revision: 1, spec: {} }])
    vi.mocked(networkingApi.listNetworkPlans).mockResolvedValue([{ id: 'a'.repeat(64), revision: 1, spec: { intent_id: 'web', plan: { state: 'planned' } } }] as never)
    mount(<Networking />)
    expect(await screen.findByText('kubernetes-egress')).toBeInTheDocument()
    expect(await screen.findByText('planned')).toBeInTheDocument()
    const plans = screen.getByRole('table', { name: 'Execution plans' })
    expect(within(plans).getByText('web')).toBeInTheDocument()
    expect(within(plans).queryByText('unknown')).not.toBeInTheDocument()
    for (const name of ['Approve', 'Execute', 'Observe', 'Generate plan']) expect(screen.queryByRole('button', { name })).not.toBeInTheDocument()
    expect(screen.getByText(/aiplex infra approve <plan-id>/)).toBeInTheDocument()
  })

  it('retries a failed list', async () => {
    vi.mocked(networkingApi.listNetworkProfiles).mockRejectedValue(new Error('nope'))
    vi.mocked(networkingApi.listDeploymentIntents).mockResolvedValue([])
    vi.mocked(networkingApi.listNetworkPlans).mockResolvedValue([])
    mount(<Networking />)
    expect(await screen.findByText(/Could not load network profiles: nope/)).toBeInTheDocument()
    expect(screen.getAllByRole('button', { name: 'Retry' })).toHaveLength(1)
  })
})

describe('Integrations', () => {
  it('copies a quickstart the CLI accepts: --with-telemetry needs --write', () => {
    expect(OTEL_QUICKSTART).toMatch(/aiplex connect local .*--write .*--with-telemetry/)
    const src = readFileSync('../cmd/aiplex-cli/cmd_connect_write.go', 'utf8')
    expect(src).toMatch(/rejectWriteOnly[\s\S]*"with-telemetry"[\s\S]*only applies with --write/)
  })

  it('does not copy an invented IAP audience', async () => {
    mount(<IntegrationsHub />)
    expect(await screen.findByText(/Enter the IAP audience first/)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Copy IAP Helm values/ })).not.toBeInTheDocument()
    expect(screen.getByText(/<IAP audience>/)).toBeInTheDocument()
  })

  it('lists generated files in one select with a count', async () => {
    vi.mocked(integrationsApi.getMDMCatalog).mockResolvedValue({ mdm_targets: [{ id: 'jamf', label: 'Jamf Pro', description: '' }], oses: [], clients: [{ id: 'claude-code', label: 'Claude Code', description: '' }] })
    vi.mocked(integrationsApi.renderMDMBundle).mockResolvedValue({
      access_point_id: 'local', mdm_target: 'jamf', os: 'macos', clients: ['claude-code'], warnings: [],
      artifacts: [1, 2, 3].map((n) => ({ path: `dir/file-${n}.json`, format: 'json', description: '', content: `content-${n}` })),
    })
    mount(<IntegrationsHub />, '/integrations?tab=mdm')
    fireEvent.click(await screen.findByRole('button', { name: 'Generate MDM bundle' }))
    const select = await screen.findByLabelText('File (1 of 3)')
    fireEvent.change(select, { target: { value: '2' } })
    expect(await screen.findByText('content-3')).toBeInTheDocument()
    expect(screen.getByLabelText('File (3 of 3)')).toBeInTheDocument()
  })
})

describe('Platform', () => {
  it('does not claim Postgres live validation and shows durable Firestore audit persistence', async () => {
    mount(<Platform />)
    expect(await screen.findByText('in memory')).toBeInTheDocument()
    expect(screen.queryByText(/Litestream/)).not.toBeInTheDocument()
    expect(screen.getByText(/not yet validated against live instances/)).toBeInTheDocument()
    expect(screen.getByText(/durable hash-chained audit log/)).toBeInTheDocument()
    expect(screen.queryByText(/the audit log stays in memory/)).not.toBeInTheDocument()
  })

  it('shows not_checked otel and iap probes as receiver only and off instead of degraded', async () => {
    vi.mocked(integrationsApi.getPlatformPosture).mockResolvedValue({
      posture: { storage_backend: 'sqlite', iap_enabled: false, otel_traces_exported: false, otel_metrics_exported: false, otel_logs_exported: false, development_mode: false },
      tenancy_mode: 'single', enabled_modules: [], iap_audience_hint: '', public_url: '', license: 'Apache-2.0',
      probes: [
        { name: 'storage', healthy: true, status: 'healthy', detail: 'sqlite' },
        { name: 'otel', healthy: false, status: 'not_checked', detail: 'otlp receiver only (connectivity not probed)' },
        { name: 'iap', healthy: false, status: 'not_checked', detail: 'disabled (edge assertion not probed)' },
      ],
    } as never)
    mount(<Platform />)
    expect(await screen.findByText('receiver only')).toBeInTheDocument()
    expect(screen.getByText('off')).toBeInTheDocument()
    expect(screen.getByText('ready')).toBeInTheDocument()
    expect(screen.queryByText('degraded')).not.toBeInTheDocument()
  })
})
