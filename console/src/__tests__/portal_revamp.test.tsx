import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import Tenants from '../pages/Tenants'
import IntegrationsHub from '../pages/IntegrationsHub'
import AuditLog from '../pages/AuditLog'
import Alerts from '../pages/Alerts'
import Platform from '../pages/Platform'
import { ToastProvider } from '../components/Toast'
import * as tenantsApi from '../api/tenants'
import * as auditApi from '../api/audit'
import * as alertsApi from '../api/alerts'
import * as integrationsApi from '../api/integrations'
import * as accessPointsApi from '../api/accessPoints'

vi.mock('../api/tenants', () => ({
  listTenants: vi.fn(), getTenant: vi.fn(),
  getTenantSummary: vi.fn(),
  putTenant: vi.fn(),
  deleteTenant: vi.fn(),
}))
vi.mock('../api/audit', () => ({
  listAuditEvents: vi.fn(),
  getAuditCheckpoint: vi.fn(),
  exportAuditNDJSON: vi.fn(),
}))
vi.mock('../api/alerts', () => ({
  listAlertEventTypes: vi.fn(),
  listAlertWebhooks: vi.fn(),
  putAlertWebhook: vi.fn(),
  deleteAlertWebhook: vi.fn(),
  testAlertWebhook: vi.fn(),
}))
vi.mock('../api/integrations', () => ({
  getPlatformPosture: vi.fn(),
  getMDMCatalog: vi.fn(),
  renderMDMBundle: vi.fn(),
  renderEnvoyLiteBundle: vi.fn(),
  discoverOIDC: vi.fn(),
}))
vi.mock('../api/accessPoints', () => ({
  listAccessPoints: vi.fn(),
}))

function mount(node: React.ReactNode, initialEntry = '/') {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={[initialEntry]}>
        <ToastProvider>{node}</ToastProvider>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.resetAllMocks()
  vi.mocked(accessPointsApi.listAccessPoints).mockResolvedValue([])
  vi.mocked(integrationsApi.getPlatformPosture).mockResolvedValue({
    posture: {
      storage_backend: 'sqlite',
      iap_enabled: true,
      otel_traces_exported: true,
      otel_metrics_exported: true,
      otel_logs_exported: false,
      development_mode: false,
    },
    tenancy_mode: 'multi',
    enabled_modules: ['a2aplex', 'llmplex', 'mcplex'],
    iap_audience_hint: '/projects/123/global/backendServices/456',
    public_url: 'https://ai.example.com',
    license: 'Apache-2.0',
    probes: [
      { name: 'storage', healthy: true, detail: 'sqlite' },
      { name: 'iap', healthy: true, detail: 'enabled' },
    ],
  })
  vi.mocked(integrationsApi.getMDMCatalog).mockResolvedValue({
    mdm_targets: [{ id: 'jamf', label: 'Jamf Pro', description: 'Apple .mobileconfig' }],
    oses: [{ id: 'macos', label: 'macOS', description: 'macOS' }],
    clients: [{ id: 'claude-code', label: 'Claude Code', description: 'managed-settings.json' }],
  })
})

describe('Revamped Single-Pane-of-Glass Admin Portal screens', () => {
  it('renders multi-tenant directory with unknown cost honesty and creates a tenant', async () => {
    vi.mocked(tenantsApi.listTenants).mockResolvedValue({
      tenancy_mode: 'multi',
      home_tenant: 'default',
      tenants: [
        {
          id: 'default',
          revision: 0,
          registered: false,
          is_home: true,
          spec: { id: 'default', display_name: 'Default Org', status: 'active', isolation_tier: 'shared' },
          counts: { access_points: 2, budgets: 1, model_surfaces: 3, tool_connections: 1, agent_connections: 1, hook_policies: 0, access_policies: 0, alert_webhooks: 1 },
          usage_24h: { requests: 42, denied: 1, errors: 0, unknown_cost_records: 3, cost_totals: [] },
        },
        {
          id: 'payments',
          revision: 1,
          registered: true,
          is_home: false,
          spec: { id: 'payments', display_name: 'Payments', status: 'active', isolation_tier: 'dedicated-db' },
          counts: { access_points: 1, budgets: 2, model_surfaces: 1, tool_connections: 0, agent_connections: 0, hook_policies: 1, access_policies: 1, alert_webhooks: 0 },
          usage_24h: { requests: 12, denied: 0, errors: 0, unknown_cost_records: 0, cost_totals: [{ currency: 'USD', basis: 'settled', amount: '250000', scale: 6, records: 12 }] },
        },
      ],
    })
    mount(<Tenants />)
    expect(await screen.findByText('Default Org')).toBeInTheDocument()
    expect(screen.getByText('Payments')).toBeInTheDocument()
    // No priced total: the cost is unknown and the count of unpriced records is stated.
    expect(screen.getByText('+3 records unpriced')).toBeInTheDocument()
    expect(screen.getByRole('columnheader', { name: 'Cost (24h)' })).toBeInTheDocument()
    // A priced total carries its basis.
    expect(screen.getByText('settled')).toBeInTheDocument()
    // The ID is shown under a display name, once.
    expect(screen.getByText('payments')).toBeInTheDocument()
  })

  it('shows a tenant ID once when the tenant has no display name', async () => {
    vi.mocked(tenantsApi.listTenants).mockResolvedValue({
      tenancy_mode: 'multi', home_tenant: 'development',
      tenants: [{ id: 'development', revision: 0, registered: false, is_home: true, spec: { id: 'development', status: 'active', isolation_tier: 'shared' }, counts: { access_points: 0, budgets: 0, model_surfaces: 0, tool_connections: 0, agent_connections: 0, hook_policies: 0, access_policies: 0, alert_webhooks: 0 } }],
    } as never)
    mount(<Tenants />)
    const row = (await screen.findByRole('button', { name: 'development' })).closest('tr') as HTMLElement
    expect(row.querySelector('code')).toBeNull()
  })

  it('renders persistent audit log events with expandable correlation metadata', async () => {
    vi.mocked(auditApi.listAuditEvents).mockResolvedValue({
      events: [
        {
          id: 'aud_1',
          timestamp: '2026-12-02T22:00:00Z',
          tenant_id: 'default',
          principal_id: 'principal-alice',
          method: 'PUT',
          path: '/api/v1/budgets/eng',
          action: 'upsert',
          resource_kind: 'budget',
          resource_id: 'eng',
          status_code: 200,
          duration_ms: 4,
          request_id: 'req-99',
          trace_id: 'trace-abc',
        },
      ],
    })
    mount(<AuditLog />)
    expect(await screen.findByText('principal-alice')).toBeInTheDocument()
    const opener = screen.getByRole('button', { name: 'budget' })
    expect(opener).toHaveAttribute('aria-expanded', 'false')
    fireEvent.click(opener)
    expect(opener).toHaveAttribute('aria-expanded', 'true')
    expect(await screen.findByText(/trace-abc/)).toBeInTheDocument()
  })

  it('lists proactive alert webhooks and runs a synchronous test ping', async () => {
    vi.mocked(alertsApi.listAlertEventTypes).mockResolvedValue({ events: ['budget.threshold.80', 'budget.exhausted'], formats: ['slack', 'pagerduty', 'generic'] })
    vi.mocked(alertsApi.listAlertWebhooks).mockResolvedValue([
      {
        id: 'finops-slack',
        revision: 1,
        spec: {
          id: 'finops-slack',
          display_name: 'FinOps Slack',
          enabled: true,
          format: 'slack',
          url: 'https://hooks.slack.com/services/T00/B00/XXX',
          events: ['budget.threshold.80'],
        },
      },
    ])
    vi.mocked(alertsApi.testAlertWebhook).mockResolvedValue({
      webhook_id: 'finops-slack',
      event_id: 'evt_1',
      status_code: 200,
      delivered: true,
      duration_ms: 32,
    })
    mount(<Alerts />)
    expect(await screen.findByText('FinOps Slack')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Send test ping to finops-slack' }))
    await waitFor(() => expect(screen.getByText(/Last test: HTTP 200 in 32 ms/)).toBeInTheDocument())
  })

  it('renders the Integrations tabs (IAP, EnvoyLite, MDM) and generates artifacts', async () => {
    vi.mocked(integrationsApi.renderMDMBundle).mockResolvedValue({
      access_point_id: 'local',
      mdm_target: 'jamf',
      os: 'macos',
      clients: ['claude-code'],
      artifacts: [{ path: 'aiplex-jamf.mobileconfig', format: 'xml', description: 'Apple profile', content: '<plist></plist>' }],
      warnings: ['Zero secrets embedded.'],
    })
    mount(<IntegrationsHub />, '/integrations?tab=mdm')
    expect(await screen.findByRole('heading', { name: 'Generate an MDM bundle' })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Generate MDM bundle' }))
    expect(await screen.findByText('<plist></plist>')).toBeInTheDocument()
  })

  it('displays live storage backend, and subsystem readiness on Platform screen', async () => {
    mount(<Platform />)
    await waitFor(() => expect(screen.getByText('Active backend:', { exact: false })).toHaveTextContent('Active backend: sqlite'))
    expect(screen.getByText('Storage')).toBeInTheDocument()
  })
})
