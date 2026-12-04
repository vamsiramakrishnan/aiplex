import { authenticatedRequest } from './client'

/** Same shape as ResourceRecord; kept for existing callers. */
export interface ResourceItem<T = Record<string, unknown>> {
  id: string
  revision: number
  spec: T
}

/** A stored resource, as the server returns it (resources.Record): the spec is the saved object. */
export interface ResourceRecord<T = Record<string, unknown>> {
  tenant_id?: string
  kind?: string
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

export const listNetworkProfiles = async (): Promise<ResourceRecord[]> => {
  const res = await authenticatedRequest<{ items?: ResourceRecord[]; profiles?: ResourceRecord[] } | ResourceRecord[]>('/api/v1/network/profiles')
  if (Array.isArray(res)) return res
  return res.items ?? res.profiles ?? []
}

export const listDeploymentIntents = async (): Promise<ResourceItem[]> => {
  const res = await authenticatedRequest<{ items?: ResourceItem[]; intents?: ResourceItem[] } | ResourceItem[]>('/api/v1/network/deployment-intents')
  if (Array.isArray(res)) return res
  return res.items ?? res.intents ?? []
}

export const listNetworkPlans = async (): Promise<ResourceRecord[]> => {
  const res = await authenticatedRequest<{ items?: ResourceRecord[]; plans?: ResourceRecord[] } | ResourceRecord[]>('/api/v1/network/plans')
  if (Array.isArray(res)) return res
  return res.items ?? res.plans ?? []
}

// Plans are generated, approved, executed and observed with the CLI (aiplex resources plan, aiplex infra); the
// Console only lists them. The approve and execute routes need a body the Console cannot build (the reviewed
// digest and the provider attestation), so no Console function calls them.
