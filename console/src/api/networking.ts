import { authenticatedRequest } from './client'

export interface ResourceItem<T = Record<string, unknown>> {
  id: string
  revision: number
  spec: T
}

export interface NetworkPlan {
  id: string
  intent_id?: string
  provider?: string
  state?: string
  summary?: string
  created_at?: string
  approved_by?: string
  executed_at?: string
  steps?: Array<{ kind?: string; target?: string; action?: string; detail?: string }>
  [key: string]: unknown
}

export const listNetworkProfiles = async (): Promise<ResourceItem[]> => {
  const res = await authenticatedRequest<{ items?: ResourceItem[]; profiles?: ResourceItem[] } | ResourceItem[]>('/api/v1/network/profiles')
  if (Array.isArray(res)) return res
  return res.items ?? res.profiles ?? []
}

export const listDeploymentIntents = async (): Promise<ResourceItem[]> => {
  const res = await authenticatedRequest<{ items?: ResourceItem[]; intents?: ResourceItem[] } | ResourceItem[]>('/api/v1/network/deployment-intents')
  if (Array.isArray(res)) return res
  return res.items ?? res.intents ?? []
}

export const listNetworkPlans = async (): Promise<NetworkPlan[]> => {
  const res = await authenticatedRequest<{ items?: NetworkPlan[]; plans?: NetworkPlan[] } | NetworkPlan[]>('/api/v1/network/plans')
  if (Array.isArray(res)) return res
  return res.items ?? res.plans ?? []
}

export const planDeploymentIntent = (id: string) =>
  authenticatedRequest<NetworkPlan>(`/api/v1/network/deployment-intents/${encodeURIComponent(id)}/plan`, { method: 'POST' })

export const approveNetworkPlan = (id: string) =>
  authenticatedRequest<NetworkPlan>(`/api/v1/network/plans/${encodeURIComponent(id)}/approve`, { method: 'POST' })

export const executeNetworkPlan = (id: string) =>
  authenticatedRequest<NetworkPlan>(`/api/v1/network/plans/${encodeURIComponent(id)}/execute`, { method: 'POST' })

export const observeNetworkPlan = (id: string) =>
  authenticatedRequest<Record<string, unknown>>(`/api/v1/network/plans/${encodeURIComponent(id)}/observe`, { method: 'POST' })
