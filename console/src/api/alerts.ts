import { authenticatedRequest, pathId } from './client'

export type AlertFormat = 'generic' | 'slack' | 'pagerduty'

export interface AlertWebhookSpec {
  id: string
  display_name: string
  enabled: boolean
  format: AlertFormat
  url: string
  signing_secret_ref?: string
  events: string[]
  budget_ids?: string[]
  timeout_ms?: number
}

export interface AlertWebhookRecord {
  id: string
  revision: number
  spec: AlertWebhookSpec
}

export interface AlertDeliveryResult {
  webhook_id: string
  event_id: string
  status_code: number
  delivered: boolean
  duration_ms: number
  error?: string
}

export interface AlertEventType {
  type: string
  severities: string[]
  description: string
}

/** event_types is missing when the server is release 2.2 or earlier. */
export const listAlertEventTypes = () =>
  authenticatedRequest<{ events: string[]; event_types?: AlertEventType[]; formats: AlertFormat[] }>('/api/v1/alerts/event-types')

export const listAlertWebhooks = async (): Promise<AlertWebhookRecord[]> => {
  const res = await authenticatedRequest<{ webhooks: AlertWebhookRecord[] }>('/api/v1/alerts/webhooks')
  return res.webhooks ?? []
}

export const putAlertWebhook = (id: string, spec: Omit<AlertWebhookSpec, 'id'> & { id?: string }, revision?: number) => {
  const headers: Record<string, string> = {}
  if (revision !== undefined && revision > 0) {
    headers['If-Match'] = `"${revision}"`
  }
  return authenticatedRequest<AlertWebhookRecord>(`/api/v1/alerts/webhooks/${pathId(id)}`, {
    method: 'PUT',
    headers,
    body: JSON.stringify({ ...spec, id }),
  })
}

export const deleteAlertWebhook = (id: string, revision: number) =>
  authenticatedRequest<void>(`/api/v1/alerts/webhooks/${pathId(id)}`, {
    method: 'DELETE',
    headers: { 'If-Match': `"${revision}"` },
  })

export const testAlertWebhook = (id: string) =>
  authenticatedRequest<AlertDeliveryResult>(`/api/v1/alerts/webhooks/${pathId(id)}/test`, {
    method: 'POST',
  })

export { isRevisionConflict, isRevisionRequired } from './errors'
