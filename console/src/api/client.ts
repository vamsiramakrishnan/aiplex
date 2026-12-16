import { assertLocalPath, encodeResourceId, headersRecord, httpRequest, revisionHeader } from '@aiplex/sdk/transport'
import { parseCapabilityList } from '@aiplex/sdk'
import type { CapabilityAvailability, CapabilityList } from '@aiplex/sdk/wire'
export type { CapabilityAvailability, CapabilityList }

const BASE = '/api/v1'
const TOKEN_KEY = 'aiplex_token'

/** Browser session policy stays here; shared transport never reads session state. */
export type RequestOptions = RequestInit & { plainTextErrors?: boolean }
export async function authenticatedRequest<T>(path: string, options?: RequestOptions, decode?: (response: Response) => Promise<T>): Promise<T> {
  assertLocalPath(path)
  const token = (() => { try { return localStorage.getItem(TOKEN_KEY) } catch { return null } })()
  const headers = headersRecord(options?.headers)
  if (!Object.keys(headers).some(key => key.toLowerCase() === 'content-type')) headers['Content-Type'] = 'application/json'
  return httpRequest<T>(path, {
    ...options, token,
    headers,
    onUnauthorized: () => window.dispatchEvent(new CustomEvent('aiplex:session-invalid', { detail: { token } })),
  }, decode)
}

export async function listCapabilities(signal?: AbortSignal): Promise<CapabilityList> {
  return parseCapabilityList(await authenticatedRequest<unknown>(`${BASE}/modules/capabilities`, { signal }))
}

function request<T>(path: string, init?: RequestOptions): Promise<T> {
  return authenticatedRequest<T>(`${BASE}${path}`, init)
}

/** Free-text lookup fields also exclude query and fragment delimiters. */
export function pathSegment(id: string): string {
  if (/[?#]/.test(id)) throw new TypeError('id must be a single resource path segment without a query or fragment')
  return encodeResourceId(id)
}

/** Preserve the Console adapter name for existing resource clients. */
export const pathId = encodeResourceId

// Types matching Go models
export interface ModuleDescriptor {
  name: string
  version: string
  contract_version: string
  capabilities?: string[]
  navigation?: { path: string; title: string }[]
  commands?: { name: string; description: string }[]
}

export const listModules = async (): Promise<ModuleDescriptor[]> => {
  const result = await request<ModuleDescriptor[]>('/modules')
  if (!Array.isArray(result) || result.some((d) => !d || typeof d.name !== 'string' || typeof d.version !== 'string' || typeof d.contract_version !== 'string' ||
    (d.navigation !== undefined && (!Array.isArray(d.navigation) || d.navigation.some((entry) => !entry || typeof entry.path !== 'string' || typeof entry.title !== 'string'))))) {
    throw new Error('Invalid module discovery response')
  }
  return result
}

export interface Instance {
  id: string
  plane: string
  template_id: string
  owner: string
  namespace: string
  spiffe_id?: string
  scopes: string[]
  config?: Record<string, unknown>
  status: string
  replicas: number
  display_name?: string
  deployed_at: string
  updated_at: string
  deployed_by: string
  health?: { last_check: string; status: string; latency_ms: number }
  readiness?: { state: string; checked_at?: string; detail?: string }
}

export interface Template {
  id: string
  source: string
  plane: string
  name: string
  description: string
  image?: string
  model_id?: string
  provider?: string
  capabilities?: string[]
  category: string
  verified: boolean
  tags?: string[]
  pricing?: { input: number; output: number }
}

export interface Agent {
  revision?: number
  client_id: string
  display_name: string
  description?: string
  auth_method: string
  grant_types: string[]
  allowed_scopes: string[]
  tenant_id?: string
  status: string
  registered_at: string
  redirect_uris?: string[]
  client_secret?: string
}

export interface CatalogPage {
  templates: Template[]
  total: number
  page: number
  page_size: number
  sources_failed?: { source: string; error: string }[]
}

// Catalog
export const getCatalog = (plane?: string, page = 0) =>
  request<CatalogPage>(`/catalog?plane=${plane ?? ''}&page=${page}`)

// Instances
export const listInstances = (plane?: string) =>
  request<Instance[]>(`/instances?plane=${plane ?? ''}`)

export const getInstance = (id: string) =>
  request<Instance>(`/instances/${encodeResourceId(id)}`)

export const deployInstance = (body: {
  plane: string
  template_id: string
  config?: Record<string, unknown>
  display_name?: string
}) => request<Instance>('/instances', { method: 'POST', body: JSON.stringify(body) })

export const undeployInstance = (id: string) =>
  request<void>(`/instances/${encodeResourceId(id)}`, { method: 'DELETE' })

// Agents
export const listAgents = () => request<Agent[]>('/agents')
export const getAgent = (id: string) => request<Agent>(`/agents/${encodeResourceId(id)}`)
export const registerAgent = (body: {
  client_id: string
  display_name: string
  description?: string
  auth_method: string
  grant_types: string[]
  allowed_scopes: string[]
  redirect_uris?: string[]
}) => request<Agent>('/agents', { method: 'POST', body: JSON.stringify(body) })
export const deleteAgent = async (id: string, revision?: number) => {
 const current = revision ?? (await getAgent(id)).revision
 if (!current) throw new Error("Reload the agent before deleting it")
 return request<void>(`/agents/${encodeResourceId(id)}`, { method: "DELETE", headers: { "If-Match": revisionHeader(current, true) } })
}

// LLM Routes
export interface LLMBackend {
  provider: string
  model_id: string
  weight: number
  enabled: boolean
  secret_ref?: string
}

export interface ExactCostLimit {
  currency: string
  amount: string
  scale: number
  basis?: string
}

export interface UsageBudget {
  max_daily_cost_usd?: number
  max_daily_cost?: ExactCostLimit | null
  max_monthly_cost_usd?: number
  max_monthly_cost?: ExactCostLimit | null
  max_daily_tokens?: number
  alert_threshold_pct?: number
  [extra: string]: unknown
}

export interface ModelRateLimit {
  requests_per_minute?: number
  tokens_per_minute?: number
  [extra: string]: unknown
}

export interface LLMRouteConfig {
  revision?: number
  id: string
  model_id: string
  owner?: string
  backends: LLMBackend[]
  fallbacks?: string[]
  cache_ttl_seconds?: number
  budget?: UsageBudget
  rate_limit?: ModelRateLimit
  activation_pending?: boolean
  deletion_pending?: boolean
  retired_backends?: string[]
  backend_naming_version?: number
  created_at?: string
  updated_at?: string
  [extra: string]: unknown
}

export const putLLMRoute = (modelId: string, body: Partial<LLMRouteConfig>) =>
  request<LLMRouteConfig>(`/llm/routes/${pathId(modelId)}`, {
    method: 'PUT', body: JSON.stringify(body), headers: { 'If-Match': String(body.revision ?? 0) }
  })
export const deleteLLMRoute = async (modelId: string, revision?: number) => {
 const current = revision ?? (await request<LLMRouteConfig>(`/llm/routes/${pathId(modelId)}`)).revision
 if (!current) throw new Error("Reload the route before deleting it")
 return request<void>(`/llm/routes/${pathId(modelId)}`, { method: "DELETE", headers: { "If-Match": revisionHeader(current, true) } })
}

// Manifest (apply YAML/JSON from UI)
export interface Manifest {
  version: string
  instances?: Array<{ name: string; plane: string; template: string; config?: Record<string, unknown> }>
  agents?: Array<{
    client_id: string; display_name: string; description?: string
    auth_method: string; grant_types: string[]; allowed_scopes: string[]
    redirect_uris?: string[]
  }>
  routes?: Array<{
    revision?: number
    model_id: string; backends: LLMBackend[]; fallbacks?: string[]
    budget?: UsageBudget
  }>
}

// Apply manifest (applies each resource sequentially)
export async function applyManifest(manifest: Manifest): Promise<{
  applied: number; failed: string[]
}> {
  if (!manifest || typeof manifest !== 'object' || !['v1', '1'].includes(manifest.version)) throw new Error('Manifest version must be v1.')
  for (const key of ['instances', 'agents', 'routes'] as const) if (manifest[key] !== undefined && !Array.isArray(manifest[key])) throw new Error(`Manifest ${key} must be an array.`)
  if (!(manifest.instances?.length || manifest.agents?.length || manifest.routes?.length)) throw new Error('Add at least one resource before applying a manifest.')
  if (manifest.instances?.some((item) => !item || typeof item.name !== 'string' || !item.name || typeof item.template !== 'string' || !item.template || !['mcplex', 'a2aplex', 'llmplex', 'skillsplex'].includes(item.plane))) throw new Error('Every instance requires a name, supported plane and template ID.')
  if (manifest.agents?.some((item) => !item || !item.client_id || !item.display_name || !Array.isArray(item.allowed_scopes) || !Array.isArray(item.grant_types))) throw new Error('Every agent requires its identity, auth method, grant types and scope ceiling.')
  if (manifest.routes?.some((item) => !item || !item.model_id || !Array.isArray(item.backends) || item.backends.length === 0)) throw new Error('Every route requires a model ID and at least one backend.')
  const failed: string[] = []
  let applied = 0

  for (const inst of manifest.instances ?? []) {
    try {
      await deployInstance({ plane: inst.plane, template_id: inst.template, display_name: inst.name, config: inst.config })
      applied++
    } catch (e) {
      failed.push(`instance ${inst.name}: ${(e as Error).message}`)
    }
  }

  for (const agent of manifest.agents ?? []) {
    try {
      await registerAgent(agent)
      applied++
    } catch (e) {
      failed.push(`agent ${agent.client_id}: ${(e as Error).message}`)
    }
  }

  for (const route of manifest.routes ?? []) {
    try {
      await putLLMRoute(route.model_id, route)
      applied++
    } catch (e) {
      failed.push(`route ${route.model_id}: ${(e as Error).message}`)
    }
  }

  return { applied, failed }
}

// Deploy history
/** One deploy history record, as GET /instances/{id}/history returns it (models.DeployHistory). Fields the server may omit are optional. */
export interface HistoryEntry {
  id?: string
  instance_id?: string
  timestamp: string
  action: string
  plane: string
  template_id?: string
  owner: string
  performed_by: string
  config?: Record<string, unknown>
  duration_ms?: number
  success: boolean
  error?: string
}

export const getInstanceHistory = (id: string) =>
  request<HistoryEntry[]>(`/instances/${encodeResourceId(id)}/history`)

// Dashboard stats
export interface DashboardStats {
  total_instances: number
  instances_by_plane: Record<string, number>
  total_agents: number
  total_tool_calls: number
  total_a2a_delegations: number
  total_llm_requests: number
  policy_denials: number
  cost_usd: number
}

export const getDashboardStats = () =>
  request<DashboardStats>('/dashboard/stats')

// Role bindings
export interface RoleBinding {
 revision?: number
  id: string
  group: string
  role: 'admin' | 'deployer' | 'viewer' | 'finops_viewer' | 'budget_adjuster' | 'agent'
  provider?: string
  pool_id?: string
  description?: string
  scopes: string[]
  created_at: string
  created_by: string
}

// Whoami
export type WhoamiResponse = ResolvedAccess

// ── Runs (AIPlex ↔ Tape audit; mirrors models.ExecutionRun + ExecutionEvent) ──
//
// The Console reads from these endpoints. Identity columns and
// counters drive the run-list view; per-run /events feeds the timeline
// panel. Effect / obligation / budget routes are convenience filters
// over /events for the dedicated tabs in the run detail.

export type ExecutionRunStatus =
  | 'runnable' | 'running' | 'waiting' | 'terminal'
  | 'failed' | 'compensating' | 'stuck' | 'cancelled'

export type ExecutionEventKind =
  | 'run.started' | 'run.completed' | 'run.failed' | 'run.compacted'
  | 'decision.recorded'
  | 'effect.begin' | 'effect.confirmed' | 'effect.failed'
  | 'effect.unknown' | 'effect.duplicate'
  | 'obligation.created' | 'gate.waiting' | 'timer.scheduled'
  | 'budget.charged' | 'policy.violation'

export interface ExecutionRun {
  run_id: string
  tenant_id: string
  agent_id: string
  plane: string
  actor: string
  subject: string
  aiplex_instance_id?: string
  status: ExecutionRunStatus
  started_at: string
  ended_at?: string
  decisions_count: number
  effects_count: number
  unknown_effects: number
  obligations: number
  policy_violations: number
  budget_usd_charged: number
  budget_charged?: {
    currency?: string
    amount?: string
    scale?: number
    basis?: string
  } | null
  compacted?: boolean
  compacted_at?: string
  retained_until?: string
}

export interface ExecutionEvent {
  run_id: string
  seq: number
  tenant_id: string
  agent_id: string
  plane: string
  actor: string
  subject: string
  aiplex_instance_id?: string
  kind: ExecutionEventKind
  scope?: string
  tool?: string
  timestamp: string
  payload_json?: string
}

export interface RunsListParams {
  tenant_id?: string
  agent_id?: string
  has_unknown_effects?: boolean
  has_obligations?: boolean
  limit?: number
  cursor?: string
}

export interface RunsPage {
  runs: ExecutionRun[]
  scanned?: number
  truncated?: boolean
  next_cursor?: string
}

export const listRuns = (params: RunsListParams = {}) => {
  const qs = new URLSearchParams()
  if (params.tenant_id) qs.set('tenant_id', params.tenant_id)
  if (params.agent_id) qs.set('agent_id', params.agent_id)
  if (params.has_unknown_effects) qs.set('has_unknown_effects', 'true')
  if (params.has_obligations) qs.set('has_obligations', 'true')
  if (params.limit) qs.set('limit', String(params.limit))
  if (params.cursor) qs.set('cursor', params.cursor)
  const suffix = qs.toString() ? `?${qs}` : ''
  return request<RunsPage>(`/runs${suffix}`)
}

export const getRun = (runID: string) =>
  request<ExecutionRun>(`/runs/${pathId(runID)}`)

export const listRunEvents = (runID: string, fromSeq = 0, limit = 1000) =>
  request<{ events: ExecutionEvent[] }>(
    `/runs/${pathId(runID)}/events?from_seq=${fromSeq}&limit=${limit}`
  )

export const listRunEffects = (runID: string) =>
  request<{ effects: ExecutionEvent[] }>(`/runs/${pathId(runID)}/effects`)

export const listRunObligations = (runID: string) =>
  request<{ obligations: ExecutionEvent[] }>(`/runs/${pathId(runID)}/obligations`)

export const listRunBudgets = (runID: string) =>
  request<{ budgets: ExecutionEvent[] }>(`/runs/${pathId(runID)}/budgets`)

// ── Operator audit + actions ──────────────────────────

export interface OperatorAudit {
  id: string
  run_id: string
  action: 'redrive' | 'reconcile' | 'cancel' | 'signal' | 'compensate'
  actor: string
  at: string
  reason?: string
  gate_name?: string
  resolution?: string
  status: 'accepted' | 'failed'
  error?: string
}

export const listOperatorAudit = (runID: string) =>
  request<{ audit: OperatorAudit[] }>(`/runs/${pathId(runID)}/operator-audit`)

export interface RunActionOptions {
  idempotencyKey?: string
}

export interface RunActionResult {
  accepted: boolean
  action: string
  run_id: string
}

const pendingRunActionKeys = new Map<string, string>()

export function createRunActionIdempotencyKey(runID: string, action: string): string {
  const suffix =
    typeof globalThis.crypto?.randomUUID === 'function'
      ? globalThis.crypto.randomUUID()
      : `${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`
  return `${runID}|${action}|${suffix}`
}

export function isDefinitiveRunActionError(error: unknown): boolean {
  if (!error || typeof error !== 'object') return false
  const status = (error as { status?: unknown }).status
  if (typeof status !== 'number' || !Number.isFinite(status)) return false
  // Deterministic client refusals (4xx except 408 timeout and 429 rate-limit) settle the intent;
  // 408, 429, 5xx, and network errors leave execution uncertain so retries must reuse the same key.
  return status >= 400 && status < 500 && status !== 408 && status !== 429
}

export function clearPendingRunActionKeys(): void {
  pendingRunActionKeys.clear()
}

async function postRunAction(
  runID: string,
  action: string,
  path: string,
  body?: object,
  options?: RunActionOptions,
): Promise<RunActionResult> {
  const serializedBody = body !== undefined ? JSON.stringify(body) : ''
  const intentSlot = `${runID}|${action}|${serializedBody}`
  const explicitKey = options?.idempotencyKey?.trim()
  let key = explicitKey || pendingRunActionKeys.get(intentSlot)
  if (!key) {
    key = createRunActionIdempotencyKey(runID, action)
    pendingRunActionKeys.set(intentSlot, key)
  }

  try {
    const res = await request<RunActionResult>(path, {
      method: 'POST',
      headers: {
        'Idempotency-Key': key,
      },
      body: serializedBody || undefined,
    })
    pendingRunActionKeys.delete(intentSlot)
    return res
  } catch (err) {
    if (isDefinitiveRunActionError(err)) {
      pendingRunActionKeys.delete(intentSlot)
    }
    throw err
  }
}

export const runRedrive = (runID: string, options?: RunActionOptions) =>
  postRunAction(runID, 'redrive', `/runs/${pathId(runID)}/redrive`, undefined, options)

export const runReconcile = (runID: string, options?: RunActionOptions) =>
  postRunAction(runID, 'reconcile', `/runs/${pathId(runID)}/reconcile`, undefined, options)

export const runCancel = (runID: string, reason: string, options?: RunActionOptions) =>
  postRunAction(runID, 'cancel', `/runs/${pathId(runID)}/cancel`, { reason }, options)

export const runSignal = (
  runID: string,
  gateName: string,
  resolutionJson: string,
  options?: RunActionOptions,
) =>
  postRunAction(
    runID,
    'signal',
    `/runs/${pathId(runID)}/signal`,
    { gate_name: gateName, resolution_json: resolutionJson },
    options,
  )

export const runCompensate = (runID: string, options?: RunActionOptions) =>
  postRunAction(runID, 'compensate', `/runs/${pathId(runID)}/compensate`, undefined, options)

// Runs health — drives the empty-state checklist. An absent field is unknown,
// never zero: the API omits a value it could not read, and omits the
// deployment-wide last_ingest_at and tape_instances_count for a caller
// confined to one tenant.

export interface RunsHealth {
  last_ingest_at?: string
  has_runs?: boolean
  tape_instances_count?: number
  /** false when the API has no Tape admin client: operator actions then answer 503 TAPE_UNAVAILABLE. */
  operator_actions_available?: boolean
  now: string
}

export const getRunsHealth = () => request<RunsHealth>('/runs/_health')

export interface PlatformPosture {
  storage_backend: string
  iap_enabled: boolean
  otel_traces_exported: boolean
  otel_metrics_exported: boolean
  otel_logs_exported: boolean
  development_mode: boolean
  /** True when a group role binding missing a provider or pool matches nobody. */
  role_binding_pins_required?: boolean
}

export interface ResolvedAccess {
  identity: {
    principal_id: string
    subject: string
    email: string
    display_name?: string
    groups?: string[]
    groups_known?: boolean | null
    actor_id?: string
    actor_subject?: string
    authorized_party?: string
    access_levels?: string[]
    provider?: string
  }
  /** null for a caller with no role. */
  roles: string[] | null
  scopes: string[]
  group_scopes?: string[]
  manual_scopes?: string[]
  tenant_id?: string
  tenant_unresolved_reason?: string
  home_tenant?: string
  token_expires_at?: string
  deployment_scoped?: boolean
  tenancy_mode?: 'single' | 'multi' | string
  platform?: PlatformPosture
}
