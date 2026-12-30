import { Button, Code, Notice, StatusBadge } from '../components/ui'
import { knownRevision, type DeviceReport, type EvidenceKind, type EvidenceStatus, type FleetRecord } from '../api/fleet'

export const msg = (e: unknown) => (e instanceof Error ? e.message : String(e))
export const CHANGED = 'This record changed since this page read it. Nothing was saved or deleted. Reload to see the current version, then try again.'
export const GONE = 'This record no longer exists. Nothing was saved or deleted.'
export const UNKNOWN_REVISION = 'The revision is unknown, so a change cannot be checked against it. Reload first.'
export const STALE = 'Reload first: the list may be out of date.'

export const KIND_LABEL: Record<EvidenceKind, string> = {
  files: 'Files', sign_in: 'Sign-in', inference: 'Inference', content_policy: 'Content policy', network: 'Network',
}
export const OS_LABEL: Record<string, string> = { macos: 'macOS', linux: 'Linux', windows: 'Windows' }
export const osLabel = (os: string | undefined) => (os ? (OS_LABEL[os] ?? os) : 'unknown')

/** A revision cell: "unknown" when the server sent none that can be used. */
export const revisionText = (r: FleetRecord<unknown>) => (knownRevision(r) ? String(r.revision) : 'unknown')

/** The field a rejected body names, shown beside that field. A field matches by its full name or its last segment. */
export function fieldMessage(error: unknown, field: string | undefined, ...names: string[]): string | undefined {
  if (!error || !field) return undefined
  const last = field.split('.').pop()
  return names.includes(field) || (last !== undefined && names.includes(last)) ? msg(error) : undefined
}

/** One kind's badge: the state, with the reason as accessible text. A kind the report omits is unknown. */
export function KindBadge({ status }: { status: EvidenceStatus | undefined }) {
  if (!status) return <StatusBadge domain="fleet" status="unknown" />
  return <span className="inline-flex flex-wrap items-center gap-1">
    <StatusBadge domain="fleet" status={status.state} />
    {status.reason && <span className="sr-only">{`reason ${status.reason}`}</span>}
  </span>
}

export const evidenceOf = (report: DeviceReport, kind: EvidenceKind) => (report.evidence ?? []).filter((e) => e.kind === kind)

/** Who established an observation: AIPlex checked it, or a reporter stated it. */
export function establishedBy(e: EvidenceStatus): string {
  if (e.verification === 'aiplex') return 'Checked by AIPlex'
  if (e.verification === 'reporter') return e.kind === 'files' || e.kind === 'network' ? 'Reported by the device' : 'Reported by the developer'
  return 'unknown'
}

export function ConflictNotice({ gone, onReload }: { gone: boolean; onReload: () => void }) {
  return <div className="space-y-2">
    <Notice tone="denied" role="alert">{gone ? GONE : CHANGED}</Notice>
    <ReloadLatest onReload={onReload} />
  </div>
}
export const ReloadLatest = ({ onReload }: { onReload: () => void }) => <Button onClick={onReload}>Reload latest version</Button>

/** Plain explanations of every reason code (pkg/fleet Reason*). A code not listed here is shown as the code alone. */
export const REASON_TEXT: Record<string, string> = {
  OS_MISMATCH: 'The bundle is for another operating system than the device.',
  BUNDLE_INVALID: 'The device could not accept the bundle.',
  UNTRUSTED_PATH: 'A managed file is in a location the device does not trust.',
  CHECK_FAILED: 'The device could not finish its check.',
  PROBE_FAILED: 'The device could not complete the network probe, so reachability is unknown.',
  CONTEXT_SHADOWED: 'A named context on the device differs from the bundle and shadows it.',
  CONTEXT_NOT_ACTIVE: 'The effective context or URL on the device differs from the bundle.',
  EXCHANGE_NOT_FOUND: 'No usage ledger record is visible for this request ID.',
  EXCHANGE_NOT_MANAGED: 'Only a record the client sent about itself exists, not one AIPlex recorded.',
  WRONG_PLANE: 'The managed record is not a model call, for example a tool call.',
  WRONG_ACCESS_POINT: 'The managed model call used another access point than the rollout names.',
  EXCHANGE_NOT_COMPLETED: 'The managed exchange was refused or failed, so it shows nothing.',
  POLICY_NOT_ENFORCED: 'The named hook ran at the named revision and let the exchange through, or no hook denied it.',
  HOOK_RESULT_MISSING: 'The record has no result from the named hook on the named phase, and nothing else denied.',
  UNRELATED_DENY: 'Another hook, phase or rule, or a built-in check, denied the exchange, not the one the rollout names.',
  POLICY_REVISION_UNKNOWN: 'The named hook result does not say which policy revision it ran from, so it cannot match.',
  POLICY_REVISION_MISMATCH: 'The named hook ran from another policy revision than the rollout names.',
  RULE_NOT_REHEARSED: 'The stored rehearsal was judged against another content-policy rule, or none, than this rollout names. Rehearse this rollout\'s rule again.',
  HOOK_NOT_DECIDED: 'The named hook errored or was skipped, so it made no decision.',
  MULTIPLE_ATTEMPTS: 'Several attempts ran. The hook result cannot identify which attempt answered.',
  PARTIAL_DELIVERY: 'The hook refused the response after part of it had already reached the caller, so the response was not withheld.',
  EXCHANGE_AMBIGUOUS: 'More than one managed record matches this request ID, so none is taken as the rehearsal.',
  DIRECT_EGRESS_REACHABLE: 'A provider was reachable directly, outside the managed route.',
  DIGEST_PENDING: 'The device is on the previous bundle and waiting for the expected one.',
  UNEXPECTED_DIGEST: 'The device converged on a bundle this rollout does not name.',
  STALE: 'The last observation is older than the rollout allows.',
  BEFORE_CONVERGENCE: 'The exchange happened before the device converged on the expected bundle.',
  NO_ROLLOUT: 'No rollout covers this device\'s ring and operating system.',
  DEVELOPER_CHANGED: 'A different developer than the current sign-in made the observation.',
  NOT_TARGETED: 'The rollout has not been promoted to this device\'s ring.',
  NO_DEVICE_RECEIPT: 'The device has never reported.',
  OFFLINE: 'The device has not reported within the offline window.',
}
export const reasonText = (code: string | undefined) => (code ? REASON_TEXT[code] : undefined)

/** A reason code with its plain explanation. */
export function ReasonCell({ code }: { code: string | undefined }) {
  if (!code) return <span className="text-muted">none</span>
  const text = reasonText(code)
  return <span className="inline-flex flex-col gap-0.5"><Code>{code}</Code>{text && <span className="text-xs text-muted">{text}</span>}</span>
}

const CONTENT_POLICY_REASON: Record<string, string> = {
  policy_not_found: 'The tenant has no hook policy with this ID.',
  revision_mismatch: 'The policy is now at another revision than the one named.',
  hook_not_found: 'The policy has no hook with this ID.',
  phase_not_configured: 'The hook does not run on this phase.',
}

/** Plain messages for the refusals of the fleet routes. The code is still shown beside them. */
export const REFUSAL_TEXT: Record<string, string> = {
  FLEET_RING_RETIRED: 'This ring is retired, so no new rollout, enrollment or device move can use it. Reinstate the ring or choose another. A rollout left preparing by an earlier attempt keeps its claims until its create is repeated or it is deleted.',
  FLEET_RING_NOT_RETIRED: 'Only a retired ring can be deleted. Retire it first.',
  FLEET_RING_IN_USE: 'The ring cannot be deleted while any device is in it or any rollout lists it, in any state, completed and rolled back included. Delete or move those first.',
  FLEET_ROLLOUT_EXISTS: 'A rollout with this ID already exists with different contents, or has already moved on. Nothing was changed. Choose another ID.',
  FLEET_ROLLOUT_INTERRUPTED: 'The create could not finish, so the rollout is stored as preparing. Repeat the same create to finish it, or delete the rollout.',
  FLEET_ROLLOUT_PREPARING: 'This rollout is still preparing and cannot be changed. Repeat the same create to finish it, or delete it.',
  FLEET_ROLLOUT_OVERLAP: 'Another rollout already covers one of these rings for the same operating system. Nothing was stored.',
  FLEET_ROLLOUT_ACTIVE: 'Only a preparing, completed or rolled back rollout can be deleted.',
  FLEET_ROLLOUT_IMMUTABLE: 'The content policy of a rollout cannot be added, changed or removed after it is created.',
  FLEET_TRANSITION_INVALID: 'The rollout is not in a state that accepts this decision. A preparing rollout accepts none.',
  FLEET_BINDING_NOT_FOUND: 'No agent identity binding with this agent and binding exists in this tenant.',
  FLEET_BINDING_DISABLED: 'The agent identity binding is disabled. Enable it, then enroll.',
  FLEET_BINDING_UNSUITABLE: 'The binding has no issuer or subject, so it cannot name one principal.',
  FLEET_DEVICE_ALREADY_ENROLLED: 'This binding is already enrolled as a device. Nothing was changed.',
  FLEET_DEVICE_CREDENTIAL_REQUIRED: 'Device receipts need the credential of the device\'s agent identity binding.',
  FLEET_DEVICE_BINDING_MISMATCH: 'The credential\'s agent, binding or principal differs from the ones pinned when the device was enrolled.',
  FLEET_DEVICE_NOT_ENROLLED: 'The device is not enrolled, or was deleted or enrolled again. Enroll it again.',
}

/** The plain message for a fleet refusal, or the server's own message for a code not listed. */
export function refusalText(error: unknown): string {
  const code = (error as { code?: unknown } | null)?.code
  if (code === 'FLEET_CONTENT_POLICY_UNKNOWN') {
    const reason = (error as { details?: { reason?: unknown } } | null)?.details?.reason
    const why = typeof reason === 'string' ? CONTENT_POLICY_REASON[reason] : undefined
    return `The content policy does not match this tenant's hook policies. ${why ?? msg(error)} Nothing new was stored. A rollout left preparing by an earlier attempt keeps its claims until its create is repeated or it is deleted.`
  }
  return (typeof code === 'string' && REFUSAL_TEXT[code]) || msg(error)
}
/** "plain message (CODE)", as every refusal is shown. */
export function refusalLine(error: unknown): string {
  const code = (error as { code?: unknown } | null)?.code
  return `${refusalText(error)}${typeof code === 'string' ? ` (${code})` : ''}`
}
