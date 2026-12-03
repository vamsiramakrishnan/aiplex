import { authenticatedRequest } from './client'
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
  default_budget_usd?: number
  contact_email?: string
  labels?: Record<string, string>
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
  revision: number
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

export const getTenant = (id: string) =>
  authenticatedRequest<TenantView>(`/api/v1/tenants/${encodeURIComponent(id)}`)

export const getTenantSummary = (id: string) =>
  authenticatedRequest<TenantSummaryResponse>(`/api/v1/tenants/${encodeURIComponent(id)}/summary`)

export const putTenant = (id: string, spec: Partial<TenantSpec>, revision?: number) => {
  const headers: Record<string, string> = {}
  if (revision !== undefined && revision > 0) {
    headers['If-Match'] = `"${revision}"`
  }
  return authenticatedRequest<TenantView>(`/api/v1/tenants/${encodeURIComponent(id)}`, {
    method: 'PUT',
    headers,
    body: JSON.stringify(spec),
  })
}

export const deleteTenant = (id: string, revision: number) =>
  authenticatedRequest<void>(`/api/v1/tenants/${encodeURIComponent(id)}`, {
    method: 'DELETE',
    headers: { 'If-Match': `"${revision}"` },
  })
