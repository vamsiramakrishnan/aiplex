import { encodeResourceId, queryParams, revisionHeader, stringifyJSON, type Revision } from '@aiplex/sdk/transport'
import { authenticatedRequest } from './client'

// Governed MemPlex namespaces and entries (pkg/memplex, internal/api/memplex.go).
const base = '/api/v1/memory'

export type MemoryVisibility = 'private' | 'shared' | 'tenant'

export interface MemoryOwner {
  principal_id?: string
  group?: string
  agent_id?: string
}

export interface MemoryShareGrant {
  id?: string
  subject_kind: 'principal' | 'group' | 'agent' | string
  subject: string
  verbs: string[]
  pinned_version?: string
  pinned_digest?: string
  min_trust_tier?: string
  expires_at?: string
  granted_by?: string
  granted_at?: string
}

export interface MemoryNamespace {
  id: string
  tenant_id?: string
  display_name?: string
  description?: string
  visibility: MemoryVisibility | string
  owner?: MemoryOwner
  grants?: MemoryShareGrant[]
  max_entries?: number
  max_value_bytes?: number
  default_ttl_seconds?: number
  max_ttl_seconds?: number
  tags?: Record<string, string>
  enable_hooks?: boolean | null
  revision: Revision
  created_at?: string
  updated_at?: string
}

export interface CreateMemoryNamespaceInput {
  id: string
  display_name?: string
  description?: string
  visibility?: MemoryVisibility
  owner?: MemoryOwner
  grants?: MemoryShareGrant[]
  max_entries?: number
  max_value_bytes?: number
  default_ttl_seconds?: number
  max_ttl_seconds?: number
  tags?: Record<string, string>
  enable_hooks?: boolean
}

export interface UpdateMemoryNamespaceInput {
  display_name?: string
  description?: string
  max_entries?: number
  max_value_bytes?: number
  default_ttl_seconds?: number
  max_ttl_seconds?: number
  tags?: Record<string, string>
  clear_tags?: boolean
  enable_hooks?: boolean
  expected_revision?: Revision
}

export interface UpdateMemorySharesInput {
  expected_revision?: Revision
  visibility: MemoryVisibility
  grants?: MemoryShareGrant[]
  owner?: MemoryOwner
}

export interface MemoryEntry {
  tenant_id?: string
  namespace: string
  key: string
  value?: unknown
  text?: string
  tags?: Record<string, string>
  content_digest?: string
  written_by_principal?: string
  written_by_actor?: string
  written_by_kind?: string
  source_request_id?: string
  created_at?: string
  updated_at?: string
  expires_at?: string
  revision: Revision
}

export interface MemoryEntriesPage {
  entries: MemoryEntry[]
  next_cursor?: string
}

export interface MemoryEntryInput {
  value?: unknown
  text?: string
  tags?: Record<string, string>
  ttl_seconds?: number
  expires_at?: string
  expected_revision?: Revision
}

export interface MemorySearchRequest {
  query?: string
  prefix?: string
  tag?: string
  tags?: Record<string, string>
  limit?: number
}

export interface MemorySearchHit {
  score: number
  entry: MemoryEntry
}

export interface ListMemoryNamespacesFilter {
  owner_principal_id?: string
  owner_group?: string
  visibility?: MemoryVisibility | ''
  tags?: Record<string, string>
  q?: string
}

export interface ListMemoryEntriesFilter {
  prefix?: string
  tag?: string
  tags?: Record<string, string>
  limit?: number
  cursor?: string
}

/** Validates and encodes a MemPlex entry key path while preserving hierarchical `/` segments. */
export function encodeMemoryKeyPath(key: string): string {
  if (
    typeof key !== 'string' ||
    key === '' ||
    key.startsWith('/') ||
    key.endsWith('/') ||
    /[\\\u0000-\u001f\u007f]/.test(key)
  ) {
    throw new TypeError('Memory key must be a relative path without leading/trailing slashes or control characters.')
  }
  return key.split('/').map((part) => {
    if (part === '' || part === '.' || part === '..') {
      throw new TypeError('Memory key contains an invalid or traversal segment.')
    }
    return encodeResourceId(part)
  }).join('/')
}

export function formatMemoryTagsQuery(tags?: Record<string, string>): string | undefined {
  if (!tags) return undefined
  const keys = Object.keys(tags).sort()
  if (keys.length === 0) return undefined
  return keys.map((k) => `${k.trim()}=${tags[k].trim()}`).join(',')
}

function appendTagsQuery(params: URLSearchParams, tags?: Record<string, string>): string {
  const formatted = formatMemoryTagsQuery(tags)
  if (formatted) params.set('tags', formatted)
  const qs = params.toString()
  return qs ? `?${qs}` : ''
}

export async function listMemoryNamespaces(filter: ListMemoryNamespacesFilter = {}): Promise<MemoryNamespace[]> {
  const qs = appendTagsQuery(
    queryParams({
      owner_principal_id: filter.owner_principal_id?.trim() || undefined,
      owner_group: filter.owner_group?.trim() || undefined,
      visibility: filter.visibility || undefined,
      q: filter.q?.trim() || undefined,
    }),
    filter.tags,
  )
  const res = await authenticatedRequest<{ namespaces: MemoryNamespace[] | null }>(`${base}/namespaces${qs}`)
  return Array.isArray(res.namespaces) ? res.namespaces : []
}

export const createMemoryNamespace = (input: CreateMemoryNamespaceInput) =>
  authenticatedRequest<MemoryNamespace>(`${base}/namespaces`, {
    method: 'POST',
    body: stringifyJSON(input),
  })

export const getMemoryNamespace = (id: string) =>
  authenticatedRequest<MemoryNamespace>(`${base}/namespaces/${encodeResourceId(id)}`)

export const updateMemoryNamespace = (id: string, revision: Revision, input: UpdateMemoryNamespaceInput) =>
  authenticatedRequest<MemoryNamespace>(`${base}/namespaces/${encodeResourceId(id)}`, {
    method: 'PUT',
    headers: { 'If-Match': revisionHeader(revision, true, false) },
    body: stringifyJSON({ ...input, expected_revision: input.expected_revision ?? revision }),
  })

export const updateMemoryNamespaceShares = (id: string, revision: Revision, input: UpdateMemorySharesInput) =>
  authenticatedRequest<MemoryNamespace>(`${base}/namespaces/${encodeResourceId(id)}/shares`, {
    method: 'PUT',
    headers: { 'If-Match': revisionHeader(revision, true, false) },
    body: stringifyJSON({ ...input, expected_revision: input.expected_revision ?? revision }),
  })

export const deleteMemoryNamespace = (id: string, revision: Revision) =>
  authenticatedRequest<void>(`${base}/namespaces/${encodeResourceId(id)}`, {
    method: 'DELETE',
    headers: { 'If-Match': revisionHeader(revision, true, false) },
  })

export async function listMemoryEntries(namespace: string, filter: ListMemoryEntriesFilter = {}): Promise<MemoryEntriesPage> {
  const qs = appendTagsQuery(
    queryParams({
      prefix: filter.prefix?.trim() || undefined,
      tag: filter.tag?.trim() || undefined,
      limit: filter.limit,
      cursor: filter.cursor || undefined,
    }),
    filter.tags,
  )
  const res = await authenticatedRequest<MemoryEntriesPage>(`${base}/namespaces/${encodeResourceId(namespace)}/entries${qs}`)
  return { entries: Array.isArray(res.entries) ? res.entries : [], next_cursor: res.next_cursor }
}

export const getMemoryEntry = (namespace: string, key: string) =>
  authenticatedRequest<MemoryEntry>(`${base}/namespaces/${encodeResourceId(namespace)}/entries/${encodeMemoryKeyPath(key)}`)

export const putMemoryEntry = (namespace: string, key: string, input: MemoryEntryInput, expectedRevision?: Revision) => {
  const headers = expectedRevision !== undefined ? { 'If-Match': revisionHeader(expectedRevision, false, false) } : undefined
  return authenticatedRequest<MemoryEntry>(`${base}/namespaces/${encodeResourceId(namespace)}/entries/${encodeMemoryKeyPath(key)}`, {
    method: 'PUT',
    ...(headers ? { headers } : {}),
    body: stringifyJSON({
      ...input,
      ...(expectedRevision !== undefined && input.expected_revision === undefined ? { expected_revision: expectedRevision } : {}),
    }),
  })
}

export const deleteMemoryEntry = (namespace: string, key: string, expectedRevision?: Revision) => {
  const headers = expectedRevision !== undefined ? { 'If-Match': revisionHeader(expectedRevision, true, false) } : undefined
  return authenticatedRequest<void>(`${base}/namespaces/${encodeResourceId(namespace)}/entries/${encodeMemoryKeyPath(key)}`, {
    method: 'DELETE',
    ...(headers ? { headers } : {}),
  })
}

export async function searchMemoryNamespace(namespace: string, req: MemorySearchRequest): Promise<MemorySearchHit[]> {
  const res = await authenticatedRequest<{ results: MemorySearchHit[] | null }>(`${base}/namespaces/${encodeResourceId(namespace)}/search`, {
    method: 'POST',
    body: stringifyJSON(req),
  })
  return Array.isArray(res.results) ? res.results : []
}
