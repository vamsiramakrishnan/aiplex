import type { components } from '@aiplex/sdk/wire'
import { encodeResourceId, revisionHeader, stringifyJSON, type Revision } from '@aiplex/sdk/transport'
import { authenticatedRequest } from './client'
import { isRevisionConflict, isRevisionRequired } from './errors'
import { validationMessage } from './hooks'
import { errorStatus } from './roleBindings'

// Access policies (pkg/accesspolicy, internal/api/access_policies.go). Operators only on the server,
// reads included. A record is { id, tenant_id, kind, revision, spec }; absent fields stay unknown.
const base = '/api/v1/policies'

export type AccessPolicy = components['schemas']['AccessPolicy']
export type AccessPolicyDecision = components['schemas']['AccessPolicyDecision']
export type AccessPolicyStackDecision = components['schemas']['AccessPolicyStackDecision']
export type AccessPolicyGroupProjection = components['schemas']['AccessPolicyGroupProjection']
export type AccessPolicyExplainRequest = components['schemas']['AccessPolicyExplainRequest']
export type AccessPolicyProjectRequest = components['schemas']['AccessPolicyProjectRequest']
export type AccessPolicyTestRequest = components['schemas']['AccessPolicyTestRequest']

export interface AccessPolicyRecord {
  id: string
  tenant_id?: string
  kind?: string
  /** Absent means unknown. Never treated as 0. */
  revision?: Revision
  spec?: AccessPolicy
}

export { errorStatus, isRevisionConflict, isRevisionRequired, validationMessage }

export async function listPolicies(): Promise<AccessPolicyRecord[]> {
  const rows = await authenticatedRequest<AccessPolicyRecord[] | null>(`${base}/`)
  // The server always sends an array, empty when there are no policies (pkg/resources/store.go List).
  // null or a missing list is not an answer, so it is an error.
  if (!Array.isArray(rows)) throw new Error('The server sent no list of access policies')
  return rows
}

export const getPolicy = (id: string) =>
  authenticatedRequest<AccessPolicyRecord>(`${base}/${encodeResourceId(id)}`)

/**
 * Create (revision 0) or replace (the revision the page read). A string body is sent untouched
 * so the server sees unknown fields and refuses them; a typed spec is serialized via stringifyJSON.
 */
export const putPolicy = (id: string, revision: Revision, bodyTextOrSpec: string | AccessPolicy) =>
  authenticatedRequest<AccessPolicyRecord>(`${base}/${encodeResourceId(id)}`, {
    method: 'PUT',
    headers: { 'If-Match': revisionHeader(revision, false, false) },
    body: typeof bodyTextOrSpec === 'string' ? bodyTextOrSpec : stringifyJSON(bodyTextOrSpec),
  })

export const deletePolicy = (id: string, revision: Revision) =>
  authenticatedRequest<void>(`${base}/${encodeResourceId(id)}`, {
    method: 'DELETE',
    headers: { 'If-Match': revisionHeader(revision, true, false) },
  })

/** Dry-run the full hierarchical access-policy stack without modifying store or ledger state. */
export const explainPolicy = (req: AccessPolicyExplainRequest) =>
  authenticatedRequest<AccessPolicyStackDecision>(`${base}/explain`, {
    method: 'POST',
    body: stringifyJSON(req),
  })

/** Simulate effective allowed vs denied models for a single group on an access point. */
export const projectPolicies = (req: AccessPolicyProjectRequest) =>
  authenticatedRequest<AccessPolicyGroupProjection>(`${base}/project`, {
    method: 'POST',
    body: stringifyJSON(req),
  })

/** Dry-run a single saved or inline access policy against synthetic request facts. */
export const testPolicy = (id: string, req: AccessPolicyTestRequest) =>
  authenticatedRequest<AccessPolicyDecision>(`${base}/${encodeResourceId(id)}/test`, {
    method: 'POST',
    body: stringifyJSON(req),
  })
