import { revisionHeader } from '@aiplex/sdk/transport'
import { authenticatedRequest } from './client'

export interface ClientDestination {
  id: string
  provider: string
  endpoint: string
  protocols: string[]
  project_id?: string
  location?: string
  availability: 'configured' | 'unverified' | 'unavailable' | string
  model_ids?: string[]
  [key: string]: unknown
}

export interface ClientDestinationRecord {
  id: string
  revision: number
  tenant_id?: string
  kind?: string
  spec: ClientDestination
}

const base = '/api/v1/clients/destinations'

export async function listClientDestinations(): Promise<ClientDestinationRecord[]> {
  const out = await authenticatedRequest<ClientDestinationRecord[] | null>(`${base}/`)
  return Array.isArray(out) ? out : []
}

export async function getClientDestination(id: string): Promise<ClientDestinationRecord> {
  return authenticatedRequest<ClientDestinationRecord>(`${base}/${encodeURIComponent(id)}`)
}

export async function putClientDestination(spec: ClientDestination, revision: number): Promise<ClientDestinationRecord> {
  return authenticatedRequest<ClientDestinationRecord>(`${base}/${encodeURIComponent(spec.id)}`, {
    method: 'PUT',
    headers: { 'If-Match': revisionHeader(revision, false, true) },
    body: JSON.stringify(spec),
  })
}

export async function deleteClientDestination(id: string, revision: number): Promise<void> {
  await authenticatedRequest<unknown>(`${base}/${encodeURIComponent(id)}`, {
    method: 'DELETE',
    headers: { 'If-Match': revisionHeader(revision, true, true) },
  })
}
