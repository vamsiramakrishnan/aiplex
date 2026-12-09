import { HTTPError, parseJSON, revisionHeader, stringifyJSON, type Revision } from '@aiplex/sdk/transport'
import { authenticatedRequest, pathId } from './client'
import type { CostTotal } from './usage'

export type IsolationTier = 'shared' | 'dedicated-schema' | 'dedicated-db'
export type TenantStatus = 'active' | 'suspended'

export interface TenantSpec {
  id: string
  display_name: string
  description?: string
  status: TenantStatus
  isolation_tier: IsolationTier
  allowed_domains?: string[]
  default_budget_usd?: string
  contact_email?: string
  tags?: Record<string, string>
  created_at?: string
  updated_at?: string
}

export interface TenantCounts {
  access_points: number
  budgets: number
  model_surfaces: number
  tool_connections: number
  agent_connections: number
  hook_policies: number
  access_policies: number
  alert_webhooks: number
}

export interface TenantUsage24h {
  requests: number
  denied: number
  errors: number
  unknown_cost_records: number
  cost_totals: CostTotal[]
}

export interface TenantView {
  id: string
  revision: Revision
  registered: boolean
  is_home: boolean
  spec: TenantSpec
  counts: TenantCounts
  usage_24h?: TenantUsage24h
}

export interface CurrentTenantResponse {
  tenant: TenantView
  tenancy_mode: 'single' | 'multi'
  home_tenant: string
}

export interface ListTenantsResponse {
  tenancy_mode: 'single' | 'multi'
  home_tenant: string
  tenants: TenantView[]
}

export interface TenantSummaryResponse {
  tenant: TenantView
  recent_audit_events?: Array<{
    id: string
    timestamp: string
    principal_id: string
    action: string
    resource_kind: string
    resource_id: string
    status_code: number
  }>
}

export const getCurrentTenant = () =>
  authenticatedRequest<CurrentTenantResponse>('/api/v1/tenant')

export const listTenants = () =>
  authenticatedRequest<ListTenantsResponse>('/api/v1/tenants')

// A read that cannot be trusted for editing fails as a decode_error, so the page
// shows why. A plain Error would be reported as a network failure.
function untrustedTenant(message: string): HTTPError {
  return new HTTPError(message, null, 'decode_error')
}

export const getTenant = (id: string) =>
  authenticatedRequest<TenantView>(`/api/v1/tenants/${pathId(id)}`, undefined, async response => {
    // A failure while reading the body is a transport failure and stays one.
    const text = await response.text()
    let view: TenantView
    try {
      view = parseJSON(text) as TenantView
    } catch {
      throw untrustedTenant('response body is not valid JSON')
    }
    if (!view || view.id !== id || typeof view.registered !== 'boolean' || view.spec?.id !== id) {
      throw untrustedTenant('The API returned an incomplete tenant record.')
    }
    if (view.registered) {
      let expected: string
      try {
        expected = revisionHeader(view.revision, true, true)
      } catch {
        throw untrustedTenant('The API returned a tenant record without a valid revision.')
      }
      if (response.headers.get('ETag') !== expected) {
        throw untrustedTenant('The tenant revision could not be verified: the response ETag is missing or does not match the record, so the form was not opened. If this repeats, a proxy between the Console and the API may be removing or changing ETag headers.')
      }
    }
    return view
  })

export const getTenantSummary = (id: string) =>
  authenticatedRequest<TenantSummaryResponse>(`/api/v1/tenants/${pathId(id)}/summary`)

export const putTenant = (id: string, spec: Partial<TenantSpec>, revision?: Revision) => {
  const headers: Record<string, string> = {}
  if (revision !== undefined) {
    headers['If-Match'] = revisionHeader(revision, false, true)
  }
  return authenticatedRequest<TenantView>(`/api/v1/tenants/${pathId(id)}`, {
    method: 'PUT',
    headers,
    body: stringifyJSON(spec),
  })
}

export const deleteTenant = (id: string, revision: Revision) =>
  authenticatedRequest<void>(`/api/v1/tenants/${pathId(id)}`, {
    method: 'DELETE',
    headers: { 'If-Match': revisionHeader(revision, true, true) },
  })

export { isRevisionConflict, isRevisionRequired } from './errors'
