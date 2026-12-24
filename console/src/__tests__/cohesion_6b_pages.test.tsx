import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import Login from '../pages/Login'
import UserIdentity from '../pages/UserIdentity'
import SkillsPlex from '../pages/SkillsPlex'
import A2APlex from '../pages/A2APlex'
import Budgets from '../pages/Budgets'
import { QuotaOrganization } from '../pages/QuotaTabs'
import ToolConnectionsPanel from '../components/ToolConnectionsPanel'
import AccessPoints from '../pages/AccessPoints'
import AccessPointForm from '../components/AccessPointForm'
import AccessPointStrip from '../components/AccessPointStrip'
import ClientPlex from '../pages/ClientPlex'
import { ToastProvider } from '../components/Toast'
import { authenticatedRequest } from '../api/client'
import * as clientApi from '../api/client'
import * as userIdentityApi from '../api/userIdentity'
import * as oauthProfilesApi from '../api/oauthProfiles'
import * as sharedAssetsApi from '../api/sharedAssets'
import * as budgetsApi from '../api/budgets'
import * as quotaApi from '../api/quota'
import * as accessPointsApi from '../api/accessPoints'
import * as overviewApi from '../api/overview'
import * as apUsageApi from '../api/accessPointUsage'
import { accessFrom } from '../hooks/useAccess'

const authState = vi.hoisted(() => ({
  roles: ['admin'] as string[],
  tenantId: 'displays',
  login: vi.fn(),
}))

vi.mock('../hooks/useAccess', async (original) => ({
  ...(await original<typeof import('../hooks/useAccess')>()),
  useAccess: () => accessFrom(authState.roles, ['aiplex:quota:organization:*'], { tenantId: authState.tenantId, tenancyMode: 'single', deploymentScoped: true }),
}))

vi.mock('../hooks/useAuth', async (original) => ({
  ...(await original<typeof import('../hooks/useAuth')>()),
  useAuth: () => ({
    isAuthenticated: false,
    user: { sub: 'principal-admin', email: 'admin@example.com', roles: authState.roles, tenant_id: authState.tenantId },
    login: authState.login,
  }),
  useOptionalAuth: () => ({
    isAuthenticated: true,
    user: { sub: 'principal-admin', email: 'admin@example.com', roles: authState.roles, tenant_id: authState.tenantId },
  }),
}))

vi.mock('../api/client', async (original) => ({
  ...(await original<typeof import('../api/client')>()),
  authenticatedRequest: vi.fn(),
  listInstances: vi.fn().mockResolvedValue([]),
  getCatalog: vi.fn().mockResolvedValue({ total: 0, templates: [] }),
  listAgents: vi.fn().mockResolvedValue([]),
  listPolicies: vi.fn().mockResolvedValue([]),
  listTenants: vi.fn().mockResolvedValue({ tenants: [], total: 0 }),
  fetchUsageJSON: vi.fn().mockResolvedValue({ groups: [], records_scanned: 0, truncated: false }),
}))

vi.mock('../api/userIdentity', async (original) => ({
  ...(await original<typeof import('../api/userIdentity')>()),
  discoverLogin: vi.fn(),
  listUserProviderPresets: vi.fn(),
  listUserProviders: vi.fn(),
  putUserProvider: vi.fn(),
  deleteUserProvider: vi.fn(),
  planUserProvider: vi.fn(),
  verifyUserToken: vi.fn(),
  invalidateMembership: vi.fn(),
}))

vi.mock('../api/oauthProfiles', async (original) => ({
  ...(await original<typeof import('../api/oauthProfiles')>()),
  listOAuthProfiles: vi.fn(),
  getOAuthProfile: vi.fn(),
  putOAuthProfile: vi.fn(),
  deleteOAuthProfile: vi.fn(),
  getOAuthSessionStatus: vi.fn(),
  startOAuthAuthorization: vi.fn(),
  completeOAuthCallback: vi.fn(),
  revokeOAuthSession: vi.fn(),
}))

vi.mock('../api/sharedAssets', async (original) => ({
  ...(await original<typeof import('../api/sharedAssets')>()),
  listSharedSkills: vi.fn(),
  listSharedAgents: vi.fn(),
  getSharedAssetTrust: vi.fn(),
  attestSharedAsset: vi.fn(),
  revokeSharedAssetAttestation: vi.fn(),
  quarantineSharedAsset: vi.fn(),
  clearSharedAssetQuarantine: vi.fn(),
}))

vi.mock('../api/budgets', async (original) => ({
  ...(await original<typeof import('../api/budgets')>()),
  listBudgets: vi.fn(),
  getBudgetStatus: vi.fn(),
  putBudget: vi.fn(),
  deleteBudget: vi.fn(),
  listBudgetAdjustments: vi.fn(),
  putBudgetAdjustment: vi.fn(),
  deleteBudgetAdjustment: vi.fn(),
  createBudgetTopUp: vi.fn(),
  listOverrideGroupAdjustments: vi.fn(),
  putOverrideGroupAdjustment: vi.fn(),
  deleteOverrideGroupAdjustment: vi.fn(),
  createOverrideGroupTopUp: vi.fn(),
}))

vi.mock('../api/quota', async (original) => ({
  ...(await original<typeof import('../api/quota')>()),
  getOrganizationAllocation: vi.fn(),
  setOrganizationAllocation: vi.fn(),
}))

vi.mock('../api/accessPoints', async (original) => ({
  ...(await original<typeof import('../api/accessPoints')>()),
  listAccessPoints: vi.fn(),
  getAccessPoint: vi.fn(),
  putAccessPoint: vi.fn(),
  deleteAccessPoint: vi.fn(),
  getAccessPointRouting: vi.fn(),
  listModelSurfaces: vi.fn(),
  listToolConnections: vi.fn(),
  listClientRegistrations: vi.fn(),
  listAgents: vi.fn(),
  listAgentCanonicalIdentities: vi.fn(),
}))

vi.mock('../api/overview', async (original) => ({
  ...(await original<typeof import('../api/overview')>()),
  getConnect: vi.fn(),
  listClientProfiles: vi.fn(),
  listAllOverviewAccessPoints: vi.fn(),
}))

vi.mock('../api/accessPointUsage', async (original) => ({
  ...(await original<typeof import('../api/accessPointUsage')>()),
  accessPointUsageSummary: vi.fn(),
}))

function wrap(ui: React.ReactNode, initialPath = '/') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <ToastProvider>
        <MemoryRouter initialEntries={[initialPath]}>
          {ui}
        </MemoryRouter>
      </ToastProvider>
    </QueryClientProvider>,
  )
}

const CANONICAL_AGENT = 'principal-' + 'a'.repeat(64)
const SHA256_PIN = 'sha256:' + 'b'.repeat(64)

beforeEach(() => {
  vi.resetAllMocks()
  authState.roles = ['admin']
  authState.tenantId = 'displays'
  vi.mocked(userIdentityApi.discoverLogin).mockResolvedValue({
    tenant: 'displays',
    hydra_enabled: true,
    providers: [{
      provider_id: 'corp-oidc',
      display_name: 'Corp OIDC',
      preset: 'generic-oidc',
      issuer: 'https://login.example.com',
      authorization_endpoint: 'https://login.example.com/authorize',
      client_id: 'console-client',
      pkce_required: true,
    }],
  } as unknown as userIdentityApi.LoginDiscovery)
  vi.mocked(userIdentityApi.listUserProviderPresets).mockResolvedValue({ live_authentication: true, presets: [] })
  vi.mocked(userIdentityApi.listUserProviders).mockResolvedValue([])
  vi.mocked(oauthProfilesApi.listOAuthProfiles).mockResolvedValue([])
  vi.mocked(sharedAssetsApi.listSharedSkills).mockResolvedValue([])
  vi.mocked(sharedAssetsApi.listSharedAgents).mockResolvedValue([])
  vi.mocked(budgetsApi.listBudgets).mockResolvedValue([])
  vi.mocked(budgetsApi.listBudgetAdjustments).mockResolvedValue([])
  vi.mocked(budgetsApi.listOverrideGroupAdjustments).mockResolvedValue([])
  vi.mocked(accessPointsApi.listAccessPoints).mockResolvedValue([])
  vi.mocked(accessPointsApi.listModelSurfaces).mockResolvedValue([])
  vi.mocked(accessPointsApi.listToolConnections).mockResolvedValue([])
  vi.mocked(accessPointsApi.listClientRegistrations).mockResolvedValue([])
  vi.mocked(accessPointsApi.listAgents).mockResolvedValue([])
  vi.mocked(accessPointsApi.listAgentCanonicalIdentities).mockResolvedValue([CANONICAL_AGENT])
  vi.mocked(overviewApi.listAllOverviewAccessPoints).mockResolvedValue([])
  vi.mocked(apUsageApi.accessPointUsageSummary).mockResolvedValue({ group_by: [], groups: [], records_scanned: 0, truncated: false })
  vi.mocked(clientApi.listAgents).mockResolvedValue([])
  vi.mocked(clientApi.listInstances).mockResolvedValue([])
  vi.mocked(clientApi.getCatalog).mockResolvedValue({ total: 0, templates: [] })
  vi.mocked(clientApi.listPolicies).mockResolvedValue([])
  vi.mocked(clientApi.listTenants).mockResolvedValue({ tenants: [], total: 0 })
  vi.mocked(clientApi.fetchUsageJSON).mockResolvedValue({ groups: [], records_scanned: 0, truncated: false })
  vi.mocked(authenticatedRequest).mockResolvedValue([] as never)
})

afterEach(() => {
  cleanup()
})

describe('Unit 6B cross-plex screens', () => {
  it('discovers OIDC login methods on Login.tsx and allows tenant lookup while preserving bearer login', async () => {
    wrap(<Login />, '/login')
    await waitFor(() => expect(userIdentityApi.discoverLogin).toHaveBeenCalledWith())
    expect(await screen.findByText('Corp OIDC')).toBeInTheDocument()

    fireEvent.change(screen.getByLabelText(/Organization \/ tenant discovery/i), { target: { value: 'acme' } })
    fireEvent.click(screen.getByRole('button', { name: 'Discover login' }))
    await waitFor(() => expect(userIdentityApi.discoverLogin).toHaveBeenLastCalledWith('acme'))
    expect(screen.getByLabelText('Bearer token')).toBeInTheDocument()
  })

  it('surfaces H12 live_authentication, H17 shadowed_by warning, OAuth profiles CRUD with If-Match, and Agent federation tab', async () => {
    vi.mocked(userIdentityApi.listUserProviders).mockResolvedValue([
      {
        id: 'corp-okta',
        issuer: 'https://okta.example.com',
        source: 'dynamic',
        revision: 2,
        shadowed_by: { source: 'static-config', id: 'corp-static', issuer: 'https://okta.example.com' },
      } as unknown as userIdentityApi.UserProvider,
    ])
    vi.mocked(oauthProfilesApi.listOAuthProfiles).mockResolvedValue([
      {
        id: 'google-ws',
        revision: 3,
        spec: {
          id: 'google-ws',
          display_name: 'Google Workspace',
          issuer: 'https://accounts.google.com',
          authorization_endpoint: 'https://accounts.google.com/o/oauth2/v2/auth',
          token_endpoint: 'https://oauth2.googleapis.com/token',
          client_id: 'client-123',
          client_secret_ref: 'google-client-secret',
          scopes: ['openid'],
          redirect_uris: ['https://console.example.com/callback'],
          pkce_required: true,
        },
      },
    ])
    vi.mocked(oauthProfilesApi.putOAuthProfile).mockResolvedValue({
      id: 'google-ws',
      revision: 4,
      spec: {
        id: 'google-ws',
        issuer: 'https://accounts.google.com',
        authorization_endpoint: 'https://accounts.google.com/o/oauth2/v2/auth',
        token_endpoint: 'https://oauth2.googleapis.com/token',
        client_id: 'client-123',
        scopes: ['openid'],
        redirect_uris: ['https://console.example.com/callback'],
        pkce_required: true,
      },
    })

    wrap(<UserIdentity />)
    expect(await screen.findByText(/live auth active/i)).toBeInTheDocument()
    expect(screen.getAllByText(/shadowed/i).length).toBeGreaterThanOrEqual(1)

    fireEvent.click(screen.getByRole('tab', { name: 'OAuth profiles' }))
    expect(await screen.findByText('google-ws')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Edit OAuth profile google-ws' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save changes' }))
    await waitFor(() => expect(oauthProfilesApi.putOAuthProfile).toHaveBeenCalledWith('google-ws', expect.anything(), 3))

    vi.mocked(oauthProfilesApi.getOAuthSessionStatus).mockResolvedValue({
      profile_id: 'google-ws', connected: false, has_refresh_token: false, reason: 'invalid_rapt',
    })
    fireEvent.click(await screen.findByRole('button', { name: 'Manage session for google-ws' }))
    expect(await screen.findByText('invalid_rapt')).toBeInTheDocument()

    // An unfinished sign-out has ended the session: show the error and the new status.
    vi.mocked(oauthProfilesApi.revokeOAuthSession).mockRejectedValue(
      Object.assign(new Error('signed out in AIPlex, but the provider has not revoked the grant yet; repeat the request'), {
        status: 502, code: 'OAUTH_REVOKE_FAILED',
      }),
    )
    vi.mocked(oauthProfilesApi.getOAuthSessionStatus).mockResolvedValue({
      profile_id: 'google-ws', connected: false, has_refresh_token: false, reason: 'signed_out',
    })
    fireEvent.click(screen.getByRole('button', { name: 'Revoke session' }))
    expect(await screen.findByText('signed_out')).toBeInTheDocument()
    expect(screen.getByRole('alert')).toHaveTextContent('repeat the request')

    fireEvent.click(screen.getByRole('tab', { name: 'Agent federation' }))
    expect(await screen.findByRole('heading', { name: 'Agent federation bindings' })).toBeInTheDocument()
  })

  it('shows Shared skills and Shared agents trust metrics (unknown never 0) and runs Evaluate/Attest/Quarantine controls', async () => {
    vi.mocked(sharedAssetsApi.listSharedSkills).mockResolvedValue([
      {
        id: 'code-audit',
        name: 'code-audit',
        visibility: 'shared',
        admitted: true,
        trust_tier: 'provisional',
        trust_score: null,
        wilson_lower_bound: 0.61,
        success_rate: null,
        distinct_principals: 4,
        latest_version: '1.0.0',
        latest_digest: SHA256_PIN,
      },
    ])
    vi.mocked(sharedAssetsApi.getSharedAssetTrust).mockResolvedValue({
      plane: 'skill',
      id: 'code-audit',
      tier: 'provisional',
      attested: false,
      quarantined: false,
      trust_score: null,
      wilson_lower_bound: 0.61,
      success_rate: null,
      distinct_principals: 4,
    })
    vi.mocked(sharedAssetsApi.quarantineSharedAsset).mockResolvedValue({ ok: true, id: 'code-audit', quarantined: true })

    vi.mocked(sharedAssetsApi.listSharedAgents).mockResolvedValue([
      {
        id: 'ops-agent',
        name: 'ops-agent',
        visibility: 'shared',
        admitted: false,
        denial_reason: 'Quarantined',
        trust_tier: 'quarantined',
        quarantined: true,
        quarantine_reason: 'Suspect behavior',
        trust_score: 0.2,
      },
    ])
    vi.mocked(sharedAssetsApi.clearSharedAssetQuarantine).mockResolvedValue({ ok: true, id: 'ops-agent', quarantined: false })

    wrap(<SkillsPlex />)
    fireEvent.click(screen.getByRole('tab', { name: 'Shared skills' }))
    expect(await screen.findByRole('button', { name: 'Inspect trust for code-audit' })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Inspect trust for code-audit' }))
    expect((await screen.findAllByText('unknown')).length).toBeGreaterThanOrEqual(1)
    fireEvent.click(await screen.findByRole('button', { name: 'Evaluate trust' }))
    await waitFor(() => expect(sharedAssetsApi.getSharedAssetTrust).toHaveBeenCalledWith('skill', 'code-audit', expect.anything()))
    fireEvent.change(screen.getByLabelText('Quarantine or clear reason'), { target: { value: 'Security check' } })
    fireEvent.click(screen.getByRole('button', { name: 'Quarantine' }))
    await waitFor(() => expect(sharedAssetsApi.quarantineSharedAsset).toHaveBeenCalled())

    cleanup()
    vi.mocked(sharedAssetsApi.getSharedAssetTrust).mockResolvedValue({
      plane: 'agent',
      id: 'ops-agent',
      tier: 'quarantined',
      attested: false,
      quarantined: true,
      quarantine_reason: 'Suspect behavior',
      trust_score: 0.2,
    })
    wrap(<A2APlex />)
    fireEvent.click(screen.getByRole('tab', { name: 'Shared agents' }))
    expect(await screen.findByRole('button', { name: 'Inspect trust for ops-agent' })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Inspect trust for ops-agent' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Clear quarantine' }))
    await waitFor(() => expect(sharedAssetsApi.clearSharedAssetQuarantine).toHaveBeenCalledWith('agent', 'ops-agent', expect.anything()))
  })

  it('renders Budget multi-window breakdown, adjustments/top-ups, and Organization Quota allocation with If-Match', async () => {
    const budgetRecord: budgetsApi.BudgetRecord = {
      id: 'eng-monthly',
      revision: 5,
      spec: {
        id: 'eng-monthly',
        partition: 'per_principal',
        override_group: 'eng-overrides',
        windows: [
          { id: 'daily', window: 'day', limit: { unit: 'cost', currency: 'USD', amount: '10' } },
          { id: 'monthly', window: 'month', limit: { unit: 'cost', currency: 'USD', amount: '100' } },
        ],
        members: { access_points: ['ide'] },
      },
    }
    const budgetStatus: budgetsApi.BudgetStatus = {
      budget_id: 'eng-monthly',
      spent: '25.50',
      reserved: '1.00',
      remaining: '73.50',
      over_limit: false,
      windows: [
        { id: 'daily', limit: '10', spent: '2.00', reserved: '0', remaining: '8.00', over_limit: false },
        { id: 'monthly', limit: '100', spent: '25.50', reserved: '1.00', remaining: '73.50', over_limit: false },
      ],
    }
    vi.mocked(budgetsApi.listBudgets).mockResolvedValue([budgetRecord])
    vi.mocked(budgetsApi.getBudgetStatus).mockResolvedValue(budgetStatus)
    vi.mocked(budgetsApi.createBudgetTopUp).mockResolvedValue({
      id: 'adj-1',
      revision: 1,
      spec: { id: 'adj-1', scope_key: `principal:${CANONICAL_AGENT}`, entries: [{ id: 'top1', mode: 'top_up', amount: '20.00' }] },
    })

    wrap(<Budgets />)
    const row = (await screen.findByText('eng-monthly')).closest('tr')!
    expect(row).toHaveTextContent('2 windows')
    fireEvent.click(within(row).getByRole('button', { name: 'Show details of eng-monthly' }))
    expect(await screen.findByRole('table', { name: 'Windows of eng-monthly' })).toBeInTheDocument()

    const form = await screen.findByRole('form', { name: 'Add adjustment for eng-monthly' })
    fireEvent.change(within(form).getByLabelText('Scope key'), { target: { value: `principal:${CANONICAL_AGENT}` } })
    fireEvent.change(within(form).getByLabelText('Amount (USD)'), { target: { value: '20.00' } })
    fireEvent.change(within(form).getByLabelText('Expires at'), { target: { value: '2099-01-01T00:00' } })
    const grant = within(form).getByRole('button', { name: 'Grant top-up' })
    await waitFor(() => expect(grant).toBeEnabled())
    fireEvent.click(grant)
    await waitFor(() => expect(budgetsApi.createBudgetTopUp).toHaveBeenCalled())

    cleanup()
    const orgAlloc: quotaApi.OrganizationAllocation = {
      tenant_id: 'displays',
      window: { start: '2026-12-01T00:00:00Z', end: '2027-01-01T00:00:00Z' },
      policy: { id: 'org-pool', unit: 'money', currency: 'USD', scale: 6, amount: 10000000 } as unknown as quotaApi.OrganizationPolicy,
      allocated: 4000000,
      unallocated: 6000000,
      grant: { tenant_id: 'displays', amount: 4000000, requested: 4000000, revision: 2, state: 'active' } as unknown as quotaApi.OrganizationGrant,
    }
    vi.mocked(quotaApi.getOrganizationAllocation).mockResolvedValue(orgAlloc)
    vi.mocked(quotaApi.setOrganizationAllocation).mockResolvedValue({
      ...orgAlloc,
      grant: { ...orgAlloc.grant, amount: 5000000, requested: 5000000, revision: 3 } as unknown as quotaApi.OrganizationGrant,
    })

    wrap(<QuotaOrganization />)
    expect(await screen.findByText(/6,000,000 minor units/)).toBeInTheDocument()
    fireEvent.change(screen.getByLabelText('New integer allowance (policy units)'), { target: { value: '5000000' } })
    fireEvent.click(screen.getByRole('button', { name: 'Set allocation (rev 2)' }))
    await waitFor(() => expect(quotaApi.setOrganizationAllocation).toHaveBeenCalledWith('displays', '2026-12-01T00:00:00Z', 2, 5000000))
  })

  it('configures/clears MCPlex schema_pin with If-Match and drives Tool OAuth authorization lifecycle', async () => {
    const conn = {
      id: 'search',
      revision: 4,
      spec: {
        id: 'search',
        resource_url: 'https://mcp.example/search',
        execution: { id: 'search', endpoint: 'https://mcp.example/search', credential_mode: 'delegated-oauth', allowed_tools: ['query'] },
        schema_pin: { mode: 'audit', pins: { query: SHA256_PIN } },
      },
    }
    vi.mocked(authenticatedRequest).mockImplementation(async (path, init) => {
      const method = init?.method ?? 'GET'
      if (path === '/api/v1/mcp/auth-types') return { default_type: 'oauth_user', default_behaviour: 'd', secret_references: { pattern: '^[a-z-]+$', namespace: 't/s', note: 'refs' }, tools_policy: [], types: [] }
      if (path === '/api/v1/mcp/connections/') return [conn]
      if (path === '/api/v1/mcp/connections/search' && method === 'PUT') {
        const body = JSON.parse(String(init?.body))
        return { ...conn, revision: 5, spec: body }
      }
      if (path === '/api/v1/mcp/connections/search/authorization' && method === 'GET') {
        throw Object.assign(new Error('not authorized yet'), { status: 404, code: 'TOOL_AUTHORIZATION_REQUIRED' })
      }
      if (path === '/api/v1/mcp/connections/search/authorization' && method === 'POST') {
        return { flow_id: 'flow-1', authorization_url: 'https://auth.example/oauth?state=s1', state: 's1', expires_at: '2026-12-10T00:00:00Z' }
      }
      if (path === '/api/v1/mcp/connections/search/authorization/complete' && method === 'POST') {
        return { binding: { owner: { tenant_id: 't', principal_id: 'p' }, connection_id: 'search', connection_revision: 4, resource: 'r', issuer: 'i', profile_id: 'gp' }, grant_id: 'grant-1', status: 'active', scopes: ['read'], created_at: 't0', expires_at: 't1', access_expires_at: 't2' }
      }
      return []
    })

    wrap(<ToolConnectionsPanel />)
    expect(await screen.findByText('Audit · 1 pin')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Schema pin for search' }))
    fireEvent.change(screen.getByLabelText('Verification mode'), { target: { value: 'enforce' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save schema pin' }))
    await waitFor(() => expect(authenticatedRequest).toHaveBeenCalledWith(
      '/api/v1/mcp/connections/search',
      expect.objectContaining({ method: 'PUT', headers: { 'If-Match': '4' } }),
    ))

    fireEvent.click(screen.getByRole('button', { name: 'OAuth authorization for search' }))
    expect(await screen.findByText('No active OAuth session')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Start OAuth authorization' }))
    expect(await screen.findByText('https://auth.example/oauth?state=s1')).toBeInTheDocument()
    fireEvent.change(screen.getByLabelText('Authorization code'), { target: { value: 'auth-code-1' } })
    fireEvent.click(screen.getByRole('button', { name: 'Complete OAuth authorization' }))
    await waitFor(() => expect(authenticatedRequest).toHaveBeenCalledWith(
      '/api/v1/mcp/connections/search/authorization/complete',
      expect.objectContaining({ method: 'POST' }),
    ))
  })

  it('surfaces AccessPoints bridge/affinity/SEP-2640/H11 warnings and ClientPlex Destinations CRUD', async () => {
    const legacySpec: accessPointsApi.AccessPointSpec = {
      id: 'skills-ap',
      caller_kinds: ['agent'],
      subjects: { agents: ['legacy-agent'] },
      models: [{ name: 'm1', surface_ref: 'v', native_model: 'g', bridge: 'openai-to-anthropic', routing: { affinity: { mode: 'prefix_hash', max_prefix_bytes: 2048 } } }] as unknown as accessPointsApi.AccessPointModel[],
      skills: [{ instance_ref: 'runbooks' }],
    }
    vi.mocked(accessPointsApi.listAccessPoints).mockResolvedValue([{ id: 'skills-ap', revision: 1, spec: legacySpec }])
    vi.mocked(accessPointsApi.getAccessPoint).mockResolvedValue({ id: 'skills-ap', revision: 1, spec: legacySpec })
    vi.mocked(accessPointsApi.getAccessPointRouting).mockResolvedValue({
      access_point_id: 'skills-ap',
      process_local: true,
      models: [{
        name: 'm1',
        strategy: 'priority',
        bridge: 'openai-to-anthropic',
        affinity: { mode: 'prefix_hash', max_prefix_bytes: 2048 },
        backends: [{ surface_ref: 'v', native_model: 'g', bridge: 'backend-bridge', weight: 1, priority: 0 }],
      }],
    })
    vi.mocked(overviewApi.getConnect).mockResolvedValue({
      access_point_id: 'skills-ap',
      client: 'generic',
      base_urls: {},
      mcp_url: 'https://ap.example/ap/skills-ap/mcp',
      skills_url: 'https://ap.example/ap/skills-ap/skills',
      auth: { scheme: 'Bearer', header: 'Authorization', token_env: 'AIPLEX_TOKEN', caller_kinds: [], steps: [] },
      snippets: [],
      notes: [],
    })
    vi.mocked(accessPointsApi.listAgents).mockResolvedValue([{ client_id: 'legacy-agent', display_name: 'Legacy Agent' } as accessPointsApi.Agent])

    const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/access-points/skills-ap']}>
          <Routes>
            <Route path="/access-points/*" element={<AccessPoints />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    )

    expect(await screen.findByText(/never match at runtime/i)).toBeInTheDocument()
    expect(screen.getAllByText('openai-to-anthropic').length).toBeGreaterThanOrEqual(1)
    expect(screen.getAllByText('prefix_hash (2048 B)').length).toBeGreaterThanOrEqual(1)
    expect(await screen.findByRole('group', { name: 'MCP skills (Streamable HTTP · SEP-2640)' })).toBeInTheDocument()
    expect(screen.getByText('https://ap.example/ap/skills-ap/mcp')).toBeInTheDocument()
    expect(screen.getByText('https://ap.example/ap/skills-ap/skills')).toBeInTheDocument()

    cleanup()
    wrap(<AccessPointStrip />)
    expect(await screen.findByText(/never matches at runtime/i)).toBeInTheDocument()

    cleanup()
    const onSubmit = vi.fn()
    wrap(<AccessPointForm initial={legacySpec} saving={false} onSubmit={onSubmit} onCancel={() => {}} />)
    expect(await screen.findByText(/never match at runtime/i)).toBeInTheDocument()
    fireEvent.change(await screen.findByLabelText(/Resolve canonical principal IDs from agent/i), { target: { value: 'legacy-agent' } })
    fireEvent.click(screen.getByRole('button', { name: 'Resolve canonical principal IDs' }))
    await waitFor(() => expect(accessPointsApi.listAgentCanonicalIdentities).toHaveBeenCalledWith('legacy-agent'))
    expect(await screen.findByText(CANONICAL_AGENT)).toBeInTheDocument()

    // ClientPlex Destinations CRUD
    cleanup()
    vi.mocked(authenticatedRequest).mockImplementation(async (path, init) => {
      if (path.startsWith('/api/v1/clients/destinations/') && init?.method === 'PUT') {
        const body = JSON.parse(String(init.body))
        return { id: body.id, revision: 1, spec: body }
      }
      if (path.startsWith('/api/v1/clients/destinations')) {
        return [{ id: 'gcp-gw', revision: 2, spec: { id: 'gcp-gw', provider: 'google-cloud', endpoint: 'https://ap.example/v1', protocols: ['openai-responses'], availability: 'configured' } }]
      }
      return []
    })

    wrap(<ClientPlex />)
    fireEvent.click(screen.getByRole('tab', { name: 'Destinations' }))
    expect(await screen.findByText('gcp-gw')).toBeInTheDocument()
    fireEvent.change(screen.getByLabelText('Destination ID'), { target: { value: 'new-dest' } })
    fireEvent.change(screen.getByLabelText('Endpoint URL'), { target: { value: 'https://ap.example/ap/new/v1' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save destination' }))
    await waitFor(() => expect(authenticatedRequest).toHaveBeenCalledWith(
      '/api/v1/clients/destinations/new-dest',
      expect.objectContaining({ method: 'PUT', headers: { 'If-Match': '"0"' } }),
    ))
  })
})
