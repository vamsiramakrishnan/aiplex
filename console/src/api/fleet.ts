import { encodeResourceId, revisionHeader, stringifyJSON } from '@aiplex/sdk/transport'
import { authenticatedRequest } from './client'

// Fleet rollouts and device evidence. Shapes mirror pkg/fleet/types.go (the JSON tags are authoritative) and the
// routes in docs/fleet-rollouts.md. Operators read; admins write and decide.
const base = '/api/v1/fleet'

export type EvidenceKind = 'files' | 'sign_in' | 'inference' | 'content_policy' | 'network'
/** Display order, as pkg/fleet EvidenceKinds. */
export const EVIDENCE_KINDS: readonly EvidenceKind[] = ['files', 'sign_in', 'inference', 'content_policy', 'network']
export type FleetOS = 'macos' | 'linux' | 'windows'
export const FLEET_OSES: readonly FleetOS[] = ['macos', 'linux', 'windows']
export type RolloutState = 'preparing' | 'active' | 'paused' | 'rolling_back' | 'rolled_back' | 'completed'
export type FleetState = 'verified' | 'reported' | 'pending' | 'conflict' | 'failed' | 'stale' | 'offline' | 'unknown'
export type DecisionAction = 'promote' | 'pause' | 'resume' | 'rollback' | 'complete' | 'activate'
export type Verification = 'aiplex' | 'reporter'
/** The exact label of the generic content-policy claim: it names no policy, rule or reason. */
export const HOOK_DENIED_LABEL = 'a managed hook denied the exchange'
export const MAX_BUNDLES = 3
export const MAX_REASON_LENGTH = 512

/** Identical to RollbackNotice in pkg/fleet/types.go. */
export const ROLLBACK_NOTICE = 'Rollback restores the previous approved endpoint policy files on devices that apply the previous bundle. Network policies administered independently, such as mandatory egress routing or provider allowlists, are not changed by this rollback and may still be active.'

export interface Gate { min_verified_percent: number; min_verified_devices: number; max_failed_devices: number }
/** A retired ring refuses new references (rollout create, enroll, device move) but keeps resolving for what already uses it. */
export interface Ring { id: string; display_name?: string; description?: string; gate: Gate; retired?: boolean }
export interface Bundle { os: string; digest: string; previous_digest?: string }
export interface Freshness { stale_after_seconds: number; offline_after_seconds: number }
export interface Decision {
  action: string; from_state?: string; to_state: string; from_stage: number; to_stage: number; from_revision: number
  principal_id: string; actor_id?: string; at: string; reason: string; gate_overridden?: boolean; gate?: GateResult
}
/** A named content-policy rule a rollout's rehearsal must match (pkg/fleet ContentPolicyRule). Absent means the generic rehearsal. */
export interface ContentPolicy { hook: string; policy_revision: number; phase: string; rule: string }
export interface RolloutStatusSpec { state: RolloutState; stage: number; decisions: Decision[] }
export interface Rollout {
  id: string; display_name?: string; access_point: string; bundles: Bundle[]; rings: string[]
  required_evidence: EvidenceKind[]; freshness: Freshness; content_policy?: ContentPolicy; status?: RolloutStatusSpec
}
/** What the form sends: a rollout's status is written only by decisions. */
export type RolloutInput = Omit<Rollout, 'status'>
/** agent and binding are pinned at enrollment; the principal is derived from the binding, never supplied. A device without them is not enrolled. */
export interface Device {
  id: string; principal_id: string; agent?: string; binding?: string; enrollment_id?: string; ring: string; os: string; enrolled_at: string; enrolled_by: string
}
export interface EnrollRequest { agent: string; binding: string; ring: string; os: string }
export interface DeviceUpdate { ring: string; os: string }
export interface DecisionRequest { action: DecisionAction; reason: string; override_gate?: boolean }

export interface Counts {
  devices: number; verified: number; pending: number; conflict: number; failed: number; stale: number; offline: number; unknown: number
  files_reported: number
}
export interface RingReport { ring: string; targeted: boolean; gate?: Gate; gate_met?: boolean | null; counts: Counts }
export interface GateResult { met: boolean; rings: RingReport[] }
export type ContentPolicyClaim = 'hook_denied' | 'rule_matched'
export interface EvidenceStatus {
  kind: EvidenceKind; required: boolean; state: string; outcome?: string; reason?: string; observed_at?: string | null
  verification?: Verification | ''; claim?: ContentPolicyClaim; hook?: string; digest?: string; request_id?: string; record_id?: string; harness?: string; principal_id?: string; provider?: string
}
export interface DeviceReport {
  device_id: string; ring: string; os: string; targeted: boolean; expected_digest?: string; state: string; reason?: string
  last_seen_at?: string | null; evidence: EvidenceStatus[]
  next_action?: string; baseline_digest?: string
}
export interface RolloutReport {
  rollout_id: string; revision: number; state: RolloutState; stage: number; access_point: string; generated_at: string
  rings: RingReport[]; devices: DeviceReport[]; truncated: boolean; notices?: string[]
}
export interface DecisionResult { decision: Decision; revision: number; rollout: Rollout; notices?: string[] }

/** A stored record. A revision that is absent or not a positive safe integer is unknown, never 0: a write needs one the server sent. */
export interface FleetRecord<T> { id: string; tenant_id?: string; kind?: string; revision?: number; spec: T }
export interface DeviceDetail { device: FleetRecord<Device>; rollout_id?: string; report: DeviceReport }

export const knownRevision = (r: { revision?: number } | null | undefined): r is { revision: number } =>
  !!r && typeof r.revision === 'number' && Number.isSafeInteger(r.revision) && r.revision > 0

const ifMatch = (revision: number, deletion = false) => ({ 'If-Match': revisionHeader(revision, deletion) })
const path = (kind: 'rings' | 'rollouts' | 'devices', id: string) => `${base}/${kind}/${encodeResourceId(id)}`

function record<T>(r: FleetRecord<T>, what: string): FleetRecord<T> {
  if (!r || typeof r !== 'object' || typeof r.id !== 'string' || !r.spec || typeof r.spec !== 'object') throw new Error(`Invalid ${what} response`)
  return knownRevision(r) ? r : { ...r, revision: undefined }
}
async function list<T>(url: string, what: string): Promise<FleetRecord<T>[]> {
  const rows = await authenticatedRequest<FleetRecord<T>[] | null>(url)
  if (rows == null) return []
  if (!Array.isArray(rows)) throw new Error(`Invalid ${what} list response`)
  return rows.map((r) => record(r, what))
}
const one = async <T>(url: string, what: string) => record(await authenticatedRequest<FleetRecord<T>>(url), what)

export const listRings = () => list<Ring>(`${base}/rings`, 'ring')
export const getRing = (id: string) => one<Ring>(path('rings', id), 'ring')
/** Create (expectedRevision 0) or replace (the revision the page read). A stale one is refused with REVISION_CONFLICT. */
export const putRing = async (spec: Ring, expectedRevision: number) =>
  record(await authenticatedRequest<FleetRecord<Ring>>(path('rings', spec.id), { method: 'PUT', headers: ifMatch(expectedRevision), body: stringifyJSON(spec) }), 'ring')
export const deleteRing = (id: string, revision: number) =>
  authenticatedRequest<void>(path('rings', id), { method: 'DELETE', headers: ifMatch(revision, true) })

export const listRollouts = () => list<Rollout>(`${base}/rollouts`, 'rollout')
export const getRollout = (id: string) => one<Rollout>(path('rollouts', id), 'rollout')
export const putRollout = async (spec: RolloutInput, expectedRevision: number) =>
  record(await authenticatedRequest<FleetRecord<Rollout>>(path('rollouts', spec.id), { method: 'PUT', headers: ifMatch(expectedRevision), body: stringifyJSON(spec) }), 'rollout')
export const deleteRollout = (id: string, revision: number) =>
  authenticatedRequest<void>(path('rollouts', id), { method: 'DELETE', headers: ifMatch(revision, true) })
export async function rolloutStatus(id: string): Promise<RolloutReport> {
  const r = await authenticatedRequest<RolloutReport>(`${path('rollouts', id)}/status`)
  if (!knownRevision(r) || r.rollout_id !== id || typeof r.truncated !== 'boolean' || !Number.isFinite(Date.parse(r.generated_at))
    || !Array.isArray(r.rings) || !Array.isArray(r.devices) || !Number.isInteger(r.stage)
    || r.stage < 0 || r.stage >= r.rings.length || typeof r.state !== 'string') throw new Error('Invalid rollout status response')
  // Never claim the rollout is clear if the response omitted or duplicated a target.
  const remaining = new Map<string, Pick<Counts, 'devices' | 'verified'> & { targeted: boolean }>()
  for (const [i, ring] of r.rings.entries()) {
    const targeted = !!r.state && r.state !== 'preparing' && i <= r.stage
    if (!ring?.counts || typeof ring.ring !== 'string' || !ring.ring || remaining.has(ring.ring) || ring.targeted !== targeted ||
      !Number.isSafeInteger(ring.counts.devices) || !Number.isSafeInteger(ring.counts.verified)) throw new Error('Invalid rollout ring')
    remaining.set(ring.ring, { ...ring.counts, targeted: ring.targeted })
  }
  const seen = new Set<string>()
  for (const d of r.devices) {
    const ring = remaining.get(d?.ring)
    if (!ring || d.targeted !== ring.targeted || typeof d.device_id !== 'string' || !DEVICE_ID.test(d.device_id) || seen.has(d.device_id)
      || typeof d.state !== 'string' || typeof d.os !== 'string' || (d.reason != null && typeof d.reason !== 'string')
      || (d.next_action != null && typeof d.next_action !== 'string')
      || !Array.isArray(d.evidence) || d.evidence.some(e => !e || typeof e.state !== 'string')) throw new Error('Invalid rollout device')
    seen.add(d.device_id)
    ring.devices--
    if (d.state === 'verified') ring.verified--
  }
  for (const c of remaining.values()) {
    if (c.devices !== 0 || c.verified !== 0) throw new Error('Rollout counts do not match the devices in this report')
  }
  return r
}
/** The decision is made against the revision the page read; the server refuses a stale one with REVISION_CONFLICT. */
export const decide = (id: string, revision: number, req: DecisionRequest) =>
  authenticatedRequest<DecisionResult>(`${path('rollouts', id)}/decisions`, { method: 'POST', headers: ifMatch(revision), body: stringifyJSON(req) })

export const DEVICE_ID = /^dev-[0-9a-f]{24}$/
export async function listDevices(cursor: string) {
  const query = new URLSearchParams({ limit: '25' })
  if (cursor) query.set('cursor', cursor)
  const page = await authenticatedRequest<{ records: FleetRecord<Device>[]; next_cursor?: string }>(`${base}/devices?${query}`)
  if (!page || !Array.isArray(page.records) || page.records.length > 25 ||
    (page.next_cursor != null && typeof page.next_cursor !== 'string')) throw new Error('Invalid enrolled devices page')
  return { records: page.records.map(r => record(r, 'device')), next_cursor: page.next_cursor }
}
export async function getDevice(id: string): Promise<DeviceDetail> {
  const d = await authenticatedRequest<DeviceDetail>(path('devices', id))
  if (!d || d.device?.id !== id || d.report?.device_id !== id) throw new Error('Invalid device response')
  return { ...d, device: record(d.device, 'device') }
}
export const enrollDevice = async (req: EnrollRequest) =>
  record(await authenticatedRequest<FleetRecord<Device>>(`${base}/devices`, { method: 'POST', body: stringifyJSON(req) }), 'device')
export const updateDevice = async (id: string, revision: number, upd: DeviceUpdate) =>
  record(await authenticatedRequest<FleetRecord<Device>>(path('devices', id), { method: 'PUT', headers: ifMatch(revision), body: stringifyJSON(upd) }), 'device')
export const deleteDevice = (id: string, revision: number) =>
  authenticatedRequest<void>(path('devices', id), { method: 'DELETE', headers: ifMatch(revision, true) })

// ── errors ──
export function errorStatus(error: unknown): number | undefined {
  const s = (error as { status?: unknown } | null)?.status
  return typeof s === 'number' ? s : undefined
}
/** The refusal code the server sent, such as FLEET_GATE_UNMET. Shown unchanged. */
export function fleetCode(error: unknown): string | undefined {
  const c = (error as { code?: unknown } | null)?.code
  return typeof c === 'string' ? c : undefined
}
const details = (error: unknown) => (error as { details?: unknown } | null)?.details as Record<string, unknown> | undefined
export { isRevisionConflict, isRevisionRequired } from './errors'
/** The gate result a FLEET_GATE_UNMET refusal carries, or null for any other error. */
export function gateUnmet(error: unknown): GateResult | null {
  if (fleetCode(error) !== 'FLEET_GATE_UNMET') return null
  const g = details(error)?.gate as GateResult | undefined
  return g && typeof g === 'object' && Array.isArray(g.rings) ? g : null
}
/** The field a rejected body names, when the server said which. */
export function invalidField(error: unknown): string | undefined {
  const f = details(error)?.field
  return typeof f === 'string' ? f : undefined
}
