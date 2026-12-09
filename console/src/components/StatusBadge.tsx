import type { ReactNode } from 'react'

/** The four status tones of the brand tokens (--aiplex-color-status-*). */
export type Tone = 'ok' | 'warning' | 'denied' | 'unknown'

const TONE_CLASS: Record<Tone, string> = {
  ok: 'bg-status-ok-bg text-status-ok-fg',
  warning: 'bg-status-warning-bg text-status-warning-fg',
  denied: 'bg-status-denied-bg text-status-denied-fg',
  unknown: 'bg-status-unknown-bg text-status-unknown-fg',
}
const TEXT_CLASS: Record<Tone, string> = { ok: 'text-status-ok-fg', warning: 'text-status-warning-fg', denied: 'text-status-denied-fg', unknown: 'text-status-unknown-fg' }

export type StatusDomain = 'generic' | 'delegation' | 'skill-invocation' | 'run' | 'instance' | 'usage' | 'accounting' | 'fleet'
export interface StatusPresentation {
  phase: 'pending' | 'active' | 'waiting' | 'terminal' | 'unknown'
  outcome: 'success' | 'failure' | 'denied' | 'cancelled' | 'unknown'
  tone: Tone
}

const unknown: StatusPresentation = { phase: 'unknown', outcome: 'unknown', tone: 'unknown' }
const pending: StatusPresentation = { phase: 'pending', outcome: 'unknown', tone: 'warning' }
const active: StatusPresentation = { phase: 'active', outcome: 'unknown', tone: 'ok' }
const waiting: StatusPresentation = { phase: 'waiting', outcome: 'unknown', tone: 'warning' }
const success: StatusPresentation = { phase: 'terminal', outcome: 'success', tone: 'ok' }
const failure: StatusPresentation = { phase: 'terminal', outcome: 'failure', tone: 'denied' }
const terminal: StatusPresentation = { phase: 'terminal', outcome: 'unknown', tone: 'unknown' }

// Fleet rollout, device and evidence states (pkg/fleet). A state not listed here is unknown, never ok.
const fleetOk: StatusPresentation = { phase: 'terminal', outcome: 'success', tone: 'ok' }
const fleetWarn: StatusPresentation = { phase: 'waiting', outcome: 'unknown', tone: 'warning' }
const fleetDenied: StatusPresentation = { phase: 'terminal', outcome: 'failure', tone: 'denied' }
const FLEET: Record<string, StatusPresentation> = {
  verified: fleetOk, reported: fleetOk, active: { ...fleetOk, phase: 'active' }, completed: fleetOk,
  pending: { ...fleetWarn, phase: 'pending' }, preparing: { ...fleetWarn, phase: 'pending' }, stale: fleetWarn, paused: fleetWarn, rolling_back: { ...fleetWarn, phase: 'active' },
  conflict: fleetDenied, failed: fleetDenied,
  offline: terminal, unknown, rolled_back: terminal,
}
// State machines remain domain-owned. Presentation never infers execution
// success from an accounting settlement or a Tape terminal phase.
const STATES: Record<Exclude<StatusDomain, 'generic'>, Record<string, StatusPresentation>> = {
  fleet: FLEET,
  delegation: { pending, running: active, completed: success, failed: failure },
  'skill-invocation': { success, failed: failure, unknown },
  run: { runnable: pending, running: active, waiting, terminal, failed: failure,
    compensating: { ...active, tone: 'warning' }, stuck: { ...waiting, tone: 'denied' },
    cancelled: { ...terminal, outcome: 'cancelled' } },
  instance: { provisioning: pending, running: active, active, degraded: { ...active, tone: 'warning' },
    failed: failure, suspended: { ...waiting, tone: 'denied' }, stopped: terminal, terminated: terminal },
  usage: { ok: success, error: failure, denied: { ...failure, outcome: 'denied' }, unknown: terminal },
  accounting: { open: pending, reserved: pending, settled: { ...terminal, tone: 'ok' },
    unknown: terminal, aborted: { ...terminal, outcome: 'cancelled' } },
}

/** The label of a fleet state: sentence case, underscores as spaces ("rolling back"). */
export const fleetStateLabel = (state: string) => state.replace(/_/g, ' ')

export function statusPresentation(status: string, domain: StatusDomain = 'generic'): StatusPresentation {
  if (domain !== 'generic') return Object.hasOwn(STATES[domain], status) ? STATES[domain][status] : unknown
  // Compatibility for callers whose domain has no presentation contract yet.
  switch (status) {
    case 'completed': case 'success': case 'succeeded': case 'ok': case 'pass': return success
    case 'running': case 'active': case 'enabled': case 'valid': return active
    case 'settled': return STATES.accounting.settled
    case 'provisioning': case 'open': return pending
    case 'degraded': case 'estimated': case 'skipped': return { ...unknown, tone: 'warning' }
    case 'failed': case 'error': case 'fail': case 'invalid': return failure
    case 'suspended': case 'denied': return { ...failure, outcome: 'denied' }
    default: return unknown
  }
}

export function statusTone(status: string, domain: StatusDomain = 'generic'): Tone {
  return statusPresentation(status, domain).tone
}
export const toneText = (tone: Tone) => TEXT_CLASS[tone]

/** A domain state and its presentation, preserving the original state label. */
export default function StatusBadge({ status, tone, domain = 'generic' }: { status: string; tone?: Tone; domain?: StatusDomain }) {
  const presentation = statusPresentation(status, domain)
  return <span data-status-domain={domain} data-status-phase={presentation.phase} data-status-outcome={presentation.outcome}
    className={`inline-flex items-center whitespace-nowrap rounded-md px-1.5 py-0.5 text-xs font-medium ${TONE_CLASS[tone ?? presentation.tone]}`}>{domain === 'fleet' ? fleetStateLabel(status) : status}</span>
}

/** A callout in a status tone, for warnings and notices that need more than a word. */
export function Notice({ tone, role, children, className = '' }: { tone: Tone; role?: 'alert' | 'status' | 'note'; children: ReactNode; className?: string }) {
  return <div role={role} className={`rounded-md border border-current p-3 text-sm ${TONE_CLASS[tone]} ${className}`}>{children}</div>
}
