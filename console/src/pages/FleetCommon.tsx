import { Button, Notice, StatusBadge } from '../components/ui'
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
