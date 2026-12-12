import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useAccess } from '../hooks/useAccess'
import {
  ROLLBACK_NOTICE, MAX_REASON_LENGTH, decide, gateUnmet, isRevisionConflict, knownRevision, rolloutStatus,
  HOOK_DENIED_LABEL, type ContentPolicy, type Decision, type DecisionAction, type DecisionResult, type FleetRecord, type GateResult, type Rollout, type RolloutReport,
} from '../api/fleet'
import { Button, Code, ConfirmAction, Field, LoadError, Loading, Notice, Panel, StatusBadge, Table, Td, Th, Time, checkboxClass, textareaClass } from '../components/ui'
import FleetDrift from './FleetDrift'
import { CHANGED, ReloadLatest, STALE, UNKNOWN_REVISION, osLabel, refusalLine, revisionText } from './FleetCommon'

const ACTIONS: { action: DecisionAction; label: string; confirm: string }[] = [
  { action: 'promote', label: 'Promote', confirm: 'Confirm promote' },
  { action: 'pause', label: 'Pause', confirm: 'Confirm pause' },
  { action: 'resume', label: 'Resume', confirm: 'Confirm resume' },
  { action: 'rollback', label: 'Roll back', confirm: 'Confirm roll back' },
  { action: 'complete', label: 'Complete', confirm: 'Confirm complete' },
]

/** Why a decision does not apply, following the decision table in docs/fleet-rollouts.md. Undefined when it applies. */
export function actionUnavailable(action: DecisionAction, rollout: Rollout): string | undefined {
  const status = rollout.status
  if (!status) return 'The rollout state is unknown, so no decision can be made.'
  const { state, stage } = status
  if (state === 'preparing') return 'A preparing rollout accepts no decision. Repeat the same create to finish it, or delete it.'
  if (state === 'completed' || state === 'rolled_back') return `A ${state === 'completed' ? 'completed' : 'rolled back'} rollout accepts no decisions.`
  const last = stage >= rollout.rings.length - 1
  switch (action) {
    case 'promote':
      if (state !== 'active') return 'Only an active rollout can be promoted.'
      return last ? 'The rollout is on its last ring. Complete it instead.' : undefined
    case 'pause': return state === 'active' ? undefined : 'Only an active rollout can be paused.'
    case 'resume': return state === 'paused' ? undefined : 'Only a paused rollout can be resumed.'
    case 'rollback':
      if (state !== 'active' && state !== 'paused') return 'Only an active or paused rollout can be rolled back.'
      return rollout.bundles.every((b) => !!b.previous_digest) ? undefined : 'Every bundle needs a previous digest before the rollout can be rolled back.'
    case 'complete':
      if (state === 'rolling_back') return undefined
      if (state !== 'active') return 'Only an active rollout on its last ring, or one rolling back, can be completed.'
      return last ? undefined : 'Complete needs the rollout on its last ring. Promote it first.'
  }
}

export const PREPARING_NOTICE = 'This rollout is preparing: its ring claims are not all verified yet. No device is targeted by it and no gate is evaluated. Repeat the same create to finish it, or delete the rollout.'

/** The rehearsal a rollout's content-policy evidence is judged against: the named rule, or the generic one. */
export function rehearsalText(cp: ContentPolicy | undefined): string {
  return cp
    ? `Named rule ${cp.rule} of hook ${cp.hook} on the ${cp.phase} phase, at policy revision ${cp.policy_revision}`
    : `Generic rehearsal: ${HOOK_DENIED_LABEL}`
}

const DECISION_LABEL: Record<string, string> = {
  create: 'Create', activate: 'Activate', promote: 'Promote', pause: 'Pause', resume: 'Resume', rollback: 'Roll back', complete: 'Complete',
}
const stateText = (s: string | undefined) => (s ? s.replace(/_/g, ' ') : 'none')

function DecisionHistory({ decisions }: { decisions: Decision[] }) {
  if (decisions.length === 0) return <p className="text-xs text-muted">No decision is recorded.</p>
  return <Table compact className="[overflow-wrap:anywhere]" caption="Decision history">
    <thead><tr><Th>When</Th><Th>Decision</Th><Th>State</Th><Th>Reason</Th></tr></thead>
    <tbody>{decisions.map((d, i) => <tr key={i}>
      <Td><Time value={d.at} /></Td>
      <Td>{DECISION_LABEL[d.action] ?? d.action}{d.gate_overridden && <span className="text-xs text-muted"> (gate overridden)</span>}</Td>
      <Td>{stateText(d.from_state)} to {stateText(d.to_state)}</Td>
      <Td>{d.reason || <span className="text-muted">none</span>}</Td>
    </tr>)}</tbody>
  </Table>
}

const GATE_FALLBACK = 'The gate is not met, for example because the report was truncated or a ring is missing from it.'

function gateText(g: GateResult, action: DecisionAction, state: string | undefined): string[] {
  const targeted = g.rings.filter((r) => r.targeted)
  let lines: string[]
  if (action === 'complete' && state === 'rolling_back') {
    lines = targeted.filter((r) => r.counts.files_reported !== r.counts.devices)
      .map((r) => `Ring ${r.ring}: ${count(r.counts.files_reported)} of ${count(r.counts.devices)} devices report the previous bundle`)
    if (targeted.every((r) => r.counts.devices === 0)) lines = ['No targeted ring holds a device, so no device has reported the previous bundle.']
  } else {
    lines = targeted.filter((r) => r.gate_met !== true).map((r) => {
      const c = r.counts
      const need = r.gate ? `needs ${r.gate.min_verified_percent}% verified, at least ${r.gate.min_verified_devices}, at most ${r.gate.max_failed_devices} failed` : 'its gate is unknown'
      return `Ring ${r.ring} ${r.gate_met === false ? 'does not meet its gate' : 'has no gate result'}: ${c.verified} of ${c.devices} devices verified, ${c.failed} failed, ${c.conflict} in conflict, ${c.pending} pending, ${c.stale} stale, ${c.offline} offline, ${c.unknown} unknown; ${need}.`
    })
  }
  const ringLines = lines.filter((l) => l.startsWith('Ring '))
  return ringLines.length === 0 ? [...lines, GATE_FALLBACK] : lines
}

const count = (n: number | undefined) => (typeof n === 'number' ? String(n) : 'unknown')

function resultText(action: DecisionAction, r: DecisionResult): string {
  const stage = r.rollout.status?.stage
  const ring = typeof stage === 'number' ? r.rollout.rings[stage] : undefined
  const head = action === 'promote' ? (ring ? `Promoted to ${ring}` : 'Promoted')
    : action === 'pause' ? 'Paused' : action === 'resume' ? 'Resumed' : action === 'rollback' ? 'Rolling back'
      : r.decision.to_state === 'rolled_back' ? 'Rolled back' : 'Completed'
  return `${head}. Revision ${r.revision}.`
}

export default function RolloutDetail({ record, stale, onChanged, onReload }: { record: FleetRecord<Rollout>; stale: boolean; onChanged: () => void; onReload: () => void }) {
  const access = useAccess()
  const cache = useQueryClient()
  const adminReason = access.reason('admin')
  const status = useQuery({ queryKey: ['fleet', 'status', record.id], queryFn: () => rolloutStatus(record.id) })
  const [intent, setIntent] = useState<{ action: DecisionAction; revision?: number } | null>(null)
  const pending = intent?.action
  const [reason, setReason] = useState('')
  const [override, setOverride] = useState(false)
  const [done, setDone] = useState<{ action: DecisionAction; result: DecisionResult } | null>(null)
  const spec = record.spec
  const revisionKnown = knownRevision(record)
  const run = useMutation({
    mutationFn: ({ action, overrideGate }: { action: DecisionAction; overrideGate: boolean }) => decide(record.id, record.revision as number, { action, reason: reason.trim(), ...(overrideGate ? { override_gate: true } : {}) }),
    onSuccess: (result, { action }) => {
      setDone({ action, result }); setIntent(null); setReason(''); setOverride(false)
      void cache.invalidateQueries({ queryKey: ['fleet', 'status', record.id] })
      onChanged()
    },
    // The override applies to one visible gate refusal only; any new outcome clears it.
    onError: () => setOverride(false),
  })
  const unmet = run.isError ? gateUnmet(run.error) : null
  const outdated = !!status.data && (!revisionKnown || status.data.revision !== record.revision)
  const conflict = (run.isError && isRevisionConflict(run.error)) || (!!intent && (intent.revision !== record.revision || outdated || stale))
  const overrideApplies = override && !!unmet
  const close = () => { setIntent(null); setReason(''); setOverride(false); run.reset() }
  const reload = () => { close(); void status.refetch(); onReload() }
  const chosen = ACTIONS.find((a) => a.action === pending)
  const trimmed = reason.trim()
  const state = spec.status?.state
  const blocked = adminReason ?? (stale ? STALE : !revisionKnown ? UNKNOWN_REVISION : outdated ? 'Reload the current rollout revision first.' : undefined)
  return <div className="space-y-4">
    <div className="space-y-2">
      <p className="break-all text-sm sm:hidden"><Code>{record.id}</Code> · Revision {revisionText(record)} · {spec.access_point} · {spec.bundles.map(b => osLabel(b.os)).join(', ')}</p>
      <div className="flex flex-wrap items-center gap-2">
        {ACTIONS.map((a) => <Button key={a.action} size="sm" variant={a.action === 'rollback' ? 'danger' : 'secondary'}
          disabledReason={blocked ?? actionUnavailable(a.action, spec) ?? (pending && pending !== a.action ? 'Finish or cancel the decision in progress first.' : undefined)}
          onClick={() => { run.reset(); setDone(null); setOverride(false); setIntent({ action: a.action, revision: record.revision }) }}>{a.label}</Button>)}
      </div>
      {!state && <p className="text-xs text-muted">State unknown</p>}
      {state && <p className="text-xs text-muted">State <StatusBadge domain="fleet" status={state} />{spec.status && ` at ring ${spec.rings[spec.status.stage] ?? 'unknown'}, stage ${spec.status.stage + 1} of ${spec.rings.length}`}</p>}
      {done && <>
        <Notice tone="ok" role="status">{resultText(done.action, done.result)}</Notice>
        {(done.result.notices ?? []).map((n) => <Notice key={n} tone="unknown">{n}</Notice>)}
      </>}
    </div>
    {state === 'preparing' && <Notice tone="warning" role="status">{PREPARING_NOTICE}</Notice>}
    {chosen && !conflict && <Panel className="space-y-3">
      <Field label="Reason" hint={`Recorded with the decision. At most ${MAX_REASON_LENGTH} characters.`}>
        {(c) => <textarea {...c} rows={2} maxLength={MAX_REASON_LENGTH} className={textareaClass} value={reason} disabled={run.isPending} onChange={(e) => { setReason(e.target.value); setOverride(false); if (run.isError) run.reset() }} />}
      </Field>
      {(unmet || override) && <label className="flex items-start gap-2 text-sm">
        <input type="checkbox" className={`${checkboxClass} mt-0.5`} checked={override} disabled={run.isPending} onChange={(e) => setOverride(e.target.checked)} />
        <span>Override the gate. The override and these counts are recorded with the decision.</span>
      </label>}
      <ConfirmAction
        message={pending === 'rollback' ? <>Roll back <strong>{record.id}</strong>? {ROLLBACK_NOTICE}</>
          : <>{chosen.label} <strong>{record.id}</strong>? This is recorded with your reason and the revision {record.revision}.</>}
        confirmLabel={chosen.confirm} pendingLabel="Deciding…" pending={run.isPending}
        disabledReason={trimmed === '' ? 'Give a reason first.' : unmet && !overrideApplies ? 'Check the override to proceed past the unmet gate.' : undefined}
        onConfirm={() => run.mutate({ action: chosen.action, overrideGate: overrideApplies })} onCancel={close}
        error={run.isError ? (unmet
          ? <div className="space-y-1"><p>The gate is not met (FLEET_GATE_UNMET). Nothing was changed.</p><ul className="list-disc pl-5">{gateText(unmet, chosen.action, state).map((t) => <li key={t}>{t}</li>)}</ul></div>
          : `Could not decide: ${refusalLine(run.error)}`) : undefined} />
    </Panel>}
    {conflict && <div className="space-y-2"><Notice tone="denied" role="alert">{CHANGED}</Notice><ReloadLatest onReload={reload} /></div>}

    <div className="space-y-2">
      <p className="text-sm font-medium text-fg">Ring progress</p>
      {status.isPending && <Loading label="Loading rollout status" />}
      {status.isError && <div className="space-y-2">
        <LoadError what="rollout status" error={status.error} onRetry={() => void status.refetch()} />
        <Notice tone="unknown">The device counts are unknown: they did not load.</Notice>
      </div>}
      {status.isSuccess && !stale && (outdated
        ? <Notice tone="warning">The report and rollout revisions differ. Reload the rollout to see current device evidence.</Notice>
        : <Report report={status.data} spec={spec} />)}
    </div>

    <div className="space-y-2">
      <p className="text-sm font-medium text-fg">Content-policy rehearsal</p>
      <p className="text-sm">{rehearsalText(spec.content_policy)}.</p>
    </div>
    <div className="space-y-2">
      <p className="text-sm font-medium text-fg">Decision history</p>
      <DecisionHistory decisions={spec.status?.decisions ?? []} />
    </div>
  </div>
}

function Report({ report, spec }: { report: RolloutReport; spec: Rollout }) {
  const notices = [...(report.notices ?? [])]
  return <div className="space-y-3">
    {report.state === 'preparing' && <Notice tone="warning">{PREPARING_NOTICE}</Notice>}
    {report.truncated && <Notice tone="warning">Only the first {report.devices.length} devices are shown; counts cover those devices.</Notice>}
    {notices.map((n) => <Notice key={n} tone="unknown">{n}</Notice>)}
    {report.rings.length > 0 && <Table compact caption={`Ring progress of rollout ${report.rollout_id}`}>
      <thead><tr><Th>Ring</Th><Th>Targeted</Th><Th>Gate</Th><Th align="right">Devices</Th><Th align="right">Verified</Th><Th align="right">Pending</Th><Th align="right">Conflict</Th><Th align="right">Failed</Th><Th align="right">Stale</Th><Th align="right">Offline</Th><Th align="right">Unknown</Th><Th align="right">Received bundle</Th></tr></thead>
      <tbody>{report.rings.map((r) => {
        const c = r.counts
        return <tr key={r.ring}>
          <Td>{r.ring}</Td><Td>{r.targeted ? 'Yes' : 'No'}</Td>
          <Td>{r.gate_met === true ? 'met' : r.gate_met === false ? 'not met' : r.targeted ? 'unknown' : '–'}</Td>
          {[c?.devices, c?.verified, c?.pending, c?.conflict, c?.failed, c?.stale, c?.offline, c?.unknown, c?.files_reported].map((n, i) => <Td key={i} numeric>{count(n)}</Td>)}
        </tr>
      })}</tbody>
    </Table>}
    <FleetDrift report={report} spec={spec} />
  </div>
}
