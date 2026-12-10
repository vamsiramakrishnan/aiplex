import { authenticatedRequest } from './client'

export interface AuditEvent {
  id: string
  timestamp: string
  tenant_id: string
  principal_id: string
  actor_id?: string
  method: string
  path: string
  action: string
  resource_kind: string
  resource_id?: string
  status_code: number
  duration_ms: number
  request_id?: string
  trace_id?: string
  canonical_uri?: string
  chain_seq?: number
  prev_hash?: string
  entry_hash?: string
}

export interface AuditCheckpoint {
  tenant_id: string
  key_id: string
  algorithm: string
  chain_seq: number
  head_hash: string
  public_key_pem: string
  event_count: number
  generated_at: string
  signature: string
}

export interface AuditPage {
  events: AuditEvent[]
  next_cursor?: string
}

export interface AuditFilter {
  resource_kind?: string
  resource_id?: string
  action?: string
  principal_id?: string
  status_code?: number
  q?: string
  cursor?: string
  limit?: number
}

function buildParams(filter: AuditFilter): string {
  const params = new URLSearchParams()
  if (filter.resource_kind) params.set('resource_kind', filter.resource_kind)
  if (filter.resource_id) params.set('resource_id', filter.resource_id)
  if (filter.action) params.set('action', filter.action)
  if (filter.principal_id) params.set('principal_id', filter.principal_id)
  if (filter.status_code) params.set('status_code', String(filter.status_code))
  if (filter.q) params.set('q', filter.q)
  if (filter.cursor) params.set('cursor', filter.cursor)
  if (filter.limit) params.set('limit', String(filter.limit))
  const qs = params.toString()
  return qs ? `?${qs}` : ''
}

export const listAuditEvents = (filter: AuditFilter = {}) =>
  authenticatedRequest<AuditPage>(`/api/v1/audit${buildParams(filter)}`)

export const getAuditCheckpoint = () =>
  authenticatedRequest<AuditCheckpoint>('/api/v1/audit/checkpoint')

export const exportAuditNDJSON = (filter: AuditFilter = {}) =>
  authenticatedRequest<string>(
    `/api/v1/audit/export${buildParams(filter)}`,
    { headers: { Accept: 'application/x-ndjson' } },
    (res) => res.text(),
  )
