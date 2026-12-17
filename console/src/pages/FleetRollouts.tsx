import { Fragment, useEffect, useRef, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import ShortId from '../components/ShortId'
import { useAccess } from '../hooks/useAccess'
import {
  EVIDENCE_KINDS, FLEET_OSES, MAX_BUNDLES, deleteRollout, errorStatus, invalidField, isRevisionConflict, knownRevision, listRollouts, putRollout,
  type Bundle, type ContentPolicy, type EvidenceKind, type FleetRecord, type Rollout, type RolloutInput,
} from '../api/fleet'
import {
  Button, ConfirmAction, EmptyState, Field, FieldError, LoadError, Loading, Notice, Panel, ReloadButton, Section, StatusBadge, Table, Td, Th,
  checkboxClass, inputClass, selectClass,
} from '../components/ui'
import RolloutDetail, { PREPARING_NOTICE } from './FleetRolloutDetail'
import { ConflictNotice, KIND_LABEL, STALE, UNKNOWN_REVISION, fieldMessage, msg, osLabel, refusalLine, revisionText } from './FleetCommon'

const nameOf = (r: FleetRecord<Rollout>) => r.spec.display_name || r.id

function stageText(r: Rollout): string {
  const s = r.status
  if (!s || !Array.isArray(r.rings) || r.rings.length === 0) return 'unknown'
  return `${r.rings[s.stage] ?? 'unknown'} · ${s.stage + 1} of ${r.rings.length}`
}

export default function Rollouts() {
  const access = useAccess()
  const cache = useQueryClient()
  const [creating, setCreating] = useState(false)
  const [open, setOpen] = useState<string | null>(null)
  const list = useQuery({ queryKey: ['fleet', 'rollouts'], queryFn: listRollouts })
  const rows = list.data ? [...list.data].sort((a, b) => a.id.localeCompare(b.id)) : undefined
  const failed = list.isError
  const reload = () => { void list.refetch(); void cache.invalidateQueries({ queryKey: ['fleet', 'status'] }) }
  const refresh = () => { void cache.invalidateQueries({ queryKey: ['fleet', 'rollouts'] }); void cache.invalidateQueries({ queryKey: ['fleet', 'status'] }) }
  const adminReason = access.reason('admin')
  return <Section title="Rollouts" description="Open a rollout to review drift, inspect device evidence and decide whether to advance."
    actions={<>
      <Button variant="primary" disabledReason={adminReason ?? (creating ? 'The rollout form is already open.' : undefined)} onClick={() => setCreating(true)}>Add rollout</Button>
      <ReloadButton onClick={reload} fetching={list.isFetching} />
    </>}>
    {access.isAdmin && creating && <RolloutForm onClose={() => setCreating(false)} onSaved={() => { setCreating(false); refresh() }} />}
    {list.isPending && <Loading label="Loading rollouts…" />}
    {failed && <LoadError what="fleet rollouts" error={`${msg(list.error)}. ${rows ? 'The rows below were read earlier and may be out of date.' : 'This is an error, not an empty list.'}`} onRetry={() => void list.refetch()} />}
    {rows && rows.length === 0 && !failed && <EmptyState>No fleet rollouts. No bundle is staged across rings.</EmptyState>}
    {rows && rows.length > 0 && <Table compact caption={failed ? 'Fleet rollouts (possibly out of date)' : 'Fleet rollouts'}>
      <thead><tr><Th>ID</Th><Th>State</Th><Th className="hidden sm:table-cell">Stage</Th><Th className="hidden sm:table-cell">Access point</Th><Th className="hidden sm:table-cell">Bundles</Th><Th className="hidden sm:table-cell" align="right">Revision</Th><Th><span className="sr-only">Actions</span></Th></tr></thead>
      <tbody>{rows.map((r) => <Row key={r.id} record={r} stale={failed} adminReason={adminReason} open={open === r.id}
        onToggle={() => setOpen(open === r.id ? null : r.id)} onChanged={refresh} onReload={reload} />)}</tbody>
    </Table>}
  </Section>
}

function Row({ record: r, stale, adminReason, open, onToggle, onChanged, onReload }: {
  record: FleetRecord<Rollout>; stale: boolean; adminReason: string | undefined; open: boolean; onToggle: () => void; onChanged: () => void; onReload: () => void
}) {
  const [confirming, setConfirming] = useState(false)
  const remove = useMutation({ mutationFn: () => deleteRollout(r.id, r.revision as number), onSuccess: () => { setConfirming(false); onChanged() } })
  const gone = remove.isError && errorStatus(remove.error) === 404
  const conflict = remove.isError && (isRevisionConflict(remove.error) || gone)
  const why = adminReason ?? (knownRevision(r) ? (stale ? STALE : undefined) : UNKNOWN_REVISION)
  const state = r.spec.status?.state
  return <Fragment>
    <tr>
      <Td><Button variant="link" aria-expanded={open} onClick={onToggle}><span className="sr-only">{open ? 'Hide' : 'Show'} details of</span>{' '}<ShortId value={r.id} head={9} /></Button>
        {nameOf(r) !== r.id && <div className="break-all text-xs text-muted">{nameOf(r)}</div>}</Td>
      <Td>{state ? <StatusBadge domain="fleet" status={state} /> : <StatusBadge domain="fleet" status="unknown" />}</Td>
      <Td className="hidden sm:table-cell">{stageText(r.spec)}</Td>
      <Td className="hidden sm:table-cell"><ShortId value={r.spec.access_point} /></Td>
      <Td className="hidden sm:table-cell">{r.spec.bundles?.length ? r.spec.bundles.map((b) => osLabel(b.os)).join(', ') : 'unknown'}</Td>
      <Td numeric className="hidden sm:table-cell">{revisionText(r)}</Td>
      <Td className="whitespace-nowrap">
        <Button variant="danger" size="sm" disabledReason={why} aria-expanded={confirming} aria-label={`Delete ${r.id}`} onClick={() => { remove.reset(); setConfirming(true) }}>Delete</Button>
      </Td>
    </tr>
    {state === 'preparing' && <tr><Td colSpan={7}><Notice tone="warning">{PREPARING_NOTICE}</Notice></Td></tr>}
    {conflict && <tr><Td colSpan={7}><ConflictNotice gone={gone} onReload={() => { setConfirming(false); remove.reset(); onReload() }} /></Td></tr>}
    {confirming && !conflict && <ConfirmAction colSpan={7}
      message={<>Delete the fleet rollout <strong>{r.id}</strong> at revision {r.revision}? Its decision history is deleted with it. Only a preparing, completed or rolled back rollout can be deleted.{state === 'preparing' && ' Deleting a preparing rollout releases the ring claims it took.'}</>}
      pending={remove.isPending} pendingLabel="Deleting…" onConfirm={() => remove.mutate()} onCancel={() => { setConfirming(false); remove.reset() }}
      error={remove.isError ? `Could not delete: ${refusalLine(remove.error)}` : undefined} />}
    {open && <tr><td colSpan={7} className="max-w-0 border-b border-line px-3 py-3"><RolloutDetail record={r} stale={stale} onChanged={onChanged} onReload={onReload} /></td></tr>}
  </Fragment>
}

interface BundleRow { os: string; digest: string; previous: string }
const HOURS = 3600

function RolloutForm({ onClose, onSaved }: { onClose: () => void; onSaved: () => void }) {
  const [id, setId] = useState('')
  const [displayName, setDisplayName] = useState('')
  const [accessPoint, setAccessPoint] = useState('')
  const [bundles, setBundles] = useState<BundleRow[]>([{ os: 'macos', digest: '', previous: '' }])
  const [rings, setRings] = useState('')
  const [evidence, setEvidence] = useState<EvidenceKind[]>(['files'])
  const [staleHours, setStaleHours] = useState('24')
  const [offlineHours, setOfflineHours] = useState('72')
  const [cpHook, setCpHook] = useState('')
  const [cpRevision, setCpRevision] = useState('')
  const [cpPhase, setCpPhase] = useState('request')
  const [cpRule, setCpRule] = useState('')
  const first = useRef<HTMLDivElement>(null)
  useEffect(() => { first.current?.querySelector<HTMLElement>('input')?.focus(); first.current?.scrollIntoView?.({ block: 'nearest' }) }, [])
  const ringIds = rings.split(',').map((x) => x.trim()).filter(Boolean)
  const stale = Number(staleHours), offline = Number(offlineHours)
  const cpAny = cpHook.trim() !== '' || cpRevision.trim() !== '' || cpRule.trim() !== ''
  const cpRev = Number(cpRevision)
  const issues = [
    id.trim() === '' && 'Give the rollout an ID.',
    accessPoint.trim() === '' && 'Give the access point that evidence must use.',
    bundles.some((b) => b.digest.trim() === '') && 'Every bundle needs a digest.',
    new Set(bundles.map((b) => b.os)).size !== bundles.length && 'Each operating system can have one bundle.',
    ringIds.length === 0 && 'List at least one ring.',
    (!(stale > 0) || !(offline > 0)) && 'The stale and offline hours must be positive numbers.',
    cpAny && (cpHook.trim() === '' || cpRule.trim() === '' || !(Number.isInteger(cpRev) && cpRev > 0)) && 'A named content-policy rule needs the hook (policy/hook), a policy revision above 0 and the rule. Clear all three for the generic rehearsal.',
  ].filter((x): x is string => !!x)
  const save = useMutation({
    mutationFn: () => {
      const spec: RolloutInput = {
        id: id.trim(), ...(displayName.trim() ? { display_name: displayName.trim() } : {}), access_point: accessPoint.trim(),
        bundles: bundles.map((b): Bundle => ({ os: b.os, digest: b.digest.trim(), ...(b.previous.trim() ? { previous_digest: b.previous.trim() } : {}) })),
        rings: ringIds, required_evidence: EVIDENCE_KINDS.filter((k) => k === 'files' || evidence.includes(k)),
        freshness: { stale_after_seconds: Math.round(stale * HOURS), offline_after_seconds: Math.round(offline * HOURS) },
        ...(cpAny ? { content_policy: { hook: cpHook.trim(), policy_revision: cpRev, phase: cpPhase, rule: cpRule.trim() } satisfies ContentPolicy } : {}),
      }
      return putRollout(spec, 0)
    },
    onSuccess: onSaved,
  })
  const field = invalidField(save.error)
  const fe = (...names: string[]) => (save.isError ? fieldMessage(save.error, field, ...names) : undefined)
  const named = save.isError && !!field && ['id', 'display_name', 'access_point', 'bundles', 'rings', 'required_evidence', 'freshness', 'stale_after_seconds', 'offline_after_seconds', 'digest', 'previous_digest', 'os', 'content_policy', 'hook', 'policy_revision', 'phase', 'rule']
    .some((n) => fieldMessage(save.error, field, n))
  const setBundle = (i: number, patch: Partial<BundleRow>) => { setBundles((p) => p.map((b, j) => (j === i ? { ...b, ...patch } : b))); save.reset() }
  const changed = <T,>(set: (v: T) => void) => (v: T) => { set(v); save.reset() }
  const exists = save.isError && isRevisionConflict(save.error)
  const code = (save.error as { code?: string } | null)?.code
  const interrupted = save.isError && code === 'FLEET_ROLLOUT_INTERRUPTED'
  return <Section title="Add rollout" as="div"><Panel className="space-y-4">
    <div ref={first} className="grid grid-cols-1 gap-3 sm:grid-cols-2">
      <Field label="Rollout ID" error={fe('id')}>{(c) => <input {...c} className={inputClass} value={id} disabled={save.isPending} placeholder="For example claude-code-2026-12" onChange={(e) => changed(setId)(e.target.value)} />}</Field>
      <Field label="Display name, optional" error={fe('display_name')}>{(c) => <input {...c} className={inputClass} value={displayName} disabled={save.isPending} onChange={(e) => changed(setDisplayName)(e.target.value)} />}</Field>
      <Field label="Access point" hint="A managed model turn must use it to count as evidence." error={fe('access_point')}>{(c) => <input {...c} className={inputClass} value={accessPoint} disabled={save.isPending} onChange={(e) => changed(setAccessPoint)(e.target.value)} />}</Field>
      <Field label="Rings" hint="Comma-separated ring IDs in promotion order." error={fe('rings')}>{(c) => <input {...c} className={inputClass} value={rings} disabled={save.isPending} placeholder="canary, early, broad" onChange={(e) => changed(setRings)(e.target.value)} />}</Field>
    </div>
    <fieldset className="space-y-3" disabled={save.isPending}>
      <legend className="mb-2 text-sm font-medium text-fg">Bundles (one per operating system, digest from aiplex mdm plan)</legend>
      {fe('bundles', 'os', 'digest', 'previous_digest') && <FieldError>{fe('bundles', 'os', 'digest', 'previous_digest')}</FieldError>}
      {bundles.map((b, i) => <div key={i} className="grid grid-cols-1 gap-3 sm:grid-cols-4">
        <Field label={`Bundle ${i + 1} operating system`}>{(c) => <select {...c} className={selectClass} value={b.os} onChange={(e) => setBundle(i, { os: e.target.value })}>{FLEET_OSES.map((o) => <option key={o} value={o}>{osLabel(o)}</option>)}</select>}</Field>
        <Field label={`Bundle ${i + 1} digest`} className="sm:col-span-2">{(c) => <input {...c} className={inputClass} value={b.digest} onChange={(e) => setBundle(i, { digest: e.target.value })} />}</Field>
        <Field label={`Bundle ${i + 1} previous digest, optional`}>{(c) => <input {...c} className={inputClass} value={b.previous} onChange={(e) => setBundle(i, { previous: e.target.value })} />}</Field>
      </div>)}
      <div className="flex gap-2">
        <Button size="sm" disabledReason={bundles.length >= MAX_BUNDLES ? `A rollout has at most ${MAX_BUNDLES} bundles, one per operating system.` : undefined} onClick={() => setBundles((p) => [...p, { os: FLEET_OSES.find((o) => !p.some((b) => b.os === o)) ?? 'linux', digest: '', previous: '' }])}>Add bundle</Button>
        <Button size="sm" disabledReason={bundles.length <= 1 ? 'A rollout needs at least one bundle.' : undefined} onClick={() => setBundles((p) => p.slice(0, -1))}>Remove last bundle</Button>
      </div>
    </fieldset>
    <fieldset className="space-y-2" disabled={save.isPending}>
      <legend className="mb-1 text-sm font-medium text-fg">Required evidence</legend>
      {EVIDENCE_KINDS.map((k) => <label key={k} className="flex items-center gap-2 text-sm">
        <input type="checkbox" className={checkboxClass} checked={k === 'files' || evidence.includes(k)} disabled={k === 'files' || save.isPending}
          onChange={(e) => { setEvidence((p) => (e.target.checked ? [...p, k] : p.filter((x) => x !== k))); save.reset() }} />
        <span>{KIND_LABEL[k]}{k === 'files' && ' (always required)'}</span>
      </label>)}
      {fe('required_evidence') && <FieldError>{fe('required_evidence')}</FieldError>}
    </fieldset>
    <fieldset className="grid grid-cols-1 gap-3 sm:grid-cols-4" disabled={save.isPending}>
      <legend className="mb-2 text-sm font-medium text-fg">Content-policy rule, optional (empty means the generic rehearsal: a managed hook denied the exchange)</legend>
      <Field label="Content-policy hook" hint="The ledger hook ID, policy/hook." error={fe('content_policy', 'hook')}>{(c) => <input {...c} className={inputClass} value={cpHook} onChange={(e) => changed(setCpHook)(e.target.value)} />}</Field>
      <Field label="Content-policy revision" error={fe('policy_revision')}>{(c) => <input {...c} type="number" min={1} className={inputClass} value={cpRevision} onChange={(e) => changed(setCpRevision)(e.target.value)} />}</Field>
      <Field label="Content-policy phase" error={fe('phase')}>{(c) => <select {...c} className={selectClass} value={cpPhase} onChange={(e) => changed(setCpPhase)(e.target.value)}><option value="request">request</option><option value="response">response</option></select>}</Field>
      <Field label="Content-policy rule" error={fe('rule')}>{(c) => <input {...c} className={inputClass} value={cpRule} onChange={(e) => changed(setCpRule)(e.target.value)} />}</Field>
    </fieldset>
    <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
      <Field label="Stale after, hours" hint="An observation older than this is stale." error={fe('freshness', 'stale_after_seconds')}>{(c) => <input {...c} type="number" min={0} step="any" className={inputClass} value={staleHours} disabled={save.isPending} onChange={(e) => changed(setStaleHours)(e.target.value)} />}</Field>
      <Field label="Offline after, hours" hint="A device with no device receipt for this long is offline." error={fe('offline_after_seconds')}>{(c) => <input {...c} type="number" min={0} step="any" className={inputClass} value={offlineHours} disabled={save.isPending} onChange={(e) => changed(setOfflineHours)(e.target.value)} />}</Field>
    </div>
    {exists && <Notice tone="denied" role="alert">A rollout with this ID already exists. Choose another ID.</Notice>}
    {save.isError && !exists && !named && <Notice tone="denied" role="alert">Could not save: {refusalLine(save.error)}</Notice>}
    {interrupted && <Notice tone="warning">The rollout is stored as preparing. Press Create rollout again with the same contents to finish it.</Notice>}
    {issues.length > 0 && <ul className="list-disc pl-5 text-xs text-muted">{issues.map((i) => <li key={i}>{i}</li>)}</ul>}
    <div className="flex gap-2">
      <Button variant="primary" disabled={issues.length > 0 || save.isPending} onClick={() => save.mutate()}>{save.isPending ? 'Saving…' : 'Create rollout'}</Button>
      <Button disabled={save.isPending} onClick={onClose}>Cancel</Button>
    </div>
  </Panel></Section>
}
