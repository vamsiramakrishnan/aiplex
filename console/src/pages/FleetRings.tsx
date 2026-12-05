import { Fragment, useEffect, useRef, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useAccess } from '../hooks/useAccess'
import { deleteRing, errorStatus, invalidField, isRevisionConflict, knownRevision, listRings, putRing, type FleetRecord, type Gate, type Ring } from '../api/fleet'
import { Badge, Button, ConfirmAction, EmptyState, Field, LoadError, Loading, Notice, Panel, ReloadButton, Section, Table, Td, Th, inputClass } from '../components/ui'
import { ConflictNotice, STALE, UNKNOWN_REVISION, fieldMessage, msg, refusalLine, revisionText } from './FleetCommon'

export const gateText = (g: Gate | undefined) =>
  g && [g.min_verified_percent, g.min_verified_devices, g.max_failed_devices].every((n) => typeof n === 'number')
    ? `${g.min_verified_percent}% verified, at least ${g.min_verified_devices}, at most ${g.max_failed_devices} failed` : 'unknown'

export const RETIRED_NOTE = 'A retired ring refuses new rollouts, enrollments and device moves. Devices and rollouts already using it keep working. Delete is offered only for a retired ring.'

export default function Rings() {
  const access = useAccess()
  const cache = useQueryClient()
  const [form, setForm] = useState<{ mode: 'create' } | { mode: 'edit'; record: FleetRecord<Ring> } | null>(null)
  const list = useQuery({ queryKey: ['fleet', 'rings'], queryFn: listRings })
  const rows = list.data ? [...list.data].sort((a, b) => a.id.localeCompare(b.id)) : undefined
  const failed = list.isError
  const refresh = () => { void cache.invalidateQueries({ queryKey: ['fleet', 'rings'] }) }
  const adminReason = access.reason('admin')
  return <Section title="Rings" description={`A ring is a named cohort of enrolled devices and the gate a rollout must meet before it moves past the ring. ${RETIRED_NOTE}`}
    actions={<>
      <Button variant="primary" disabledReason={adminReason ?? (form ? 'The ring form is already open.' : undefined)} onClick={() => setForm({ mode: 'create' })}>Add ring</Button>
      <ReloadButton onClick={() => void list.refetch()} fetching={list.isFetching} />
    </>}>
    {access.isAdmin && form && <RingForm key={form.mode === 'edit' ? `${form.record.id}@${form.record.revision ?? '?'}` : 'create'} form={form}
      onClose={() => setForm(null)} onSaved={() => { setForm(null); refresh() }} onReload={() => { setForm(null); void list.refetch() }} />}
    {list.isPending && <Loading label="Loading rings…" />}
    {failed && <LoadError what="rings" error={`${msg(list.error)}. ${rows ? 'The rows below were read earlier and may be out of date.' : 'This is an error, not an empty list.'}`} onRetry={() => void list.refetch()} />}
    {rows && rows.length === 0 && !failed && <EmptyState>No rings. A rollout needs rings to move through.</EmptyState>}
    {rows && rows.length > 0 && <Table caption={failed ? 'Rings (possibly out of date)' : 'Rings'}>
      <thead><tr><Th>ID</Th><Th>Display name</Th><Th>Gate</Th><Th align="right">Revision</Th><Th><span className="sr-only">Actions</span></Th></tr></thead>
      <tbody>{rows.map((r) => <Row key={r.id} record={r} stale={failed} adminReason={adminReason} editing={form?.mode === 'edit' && form.record.id === r.id}
        onEdit={() => setForm({ mode: 'edit', record: r })} onChanged={refresh} onReload={() => void list.refetch()} />)}</tbody>
    </Table>}
  </Section>
}

function Row({ record: r, stale, adminReason, editing, onEdit, onChanged, onReload }: {
  record: FleetRecord<Ring>; stale: boolean; adminReason: string | undefined; editing: boolean; onEdit: () => void; onChanged: () => void; onReload: () => void
}) {
  const [confirming, setConfirming] = useState(false)
  const retired = r.spec.retired === true
  const toggle = useMutation({ mutationFn: () => putRing({ ...r.spec, retired: !retired }, r.revision as number), onSuccess: onChanged })
  const remove = useMutation({ mutationFn: () => deleteRing(r.id, r.revision as number), onSuccess: () => { setConfirming(false); onChanged() } })
  const gone = (remove.isError && errorStatus(remove.error) === 404) || (toggle.isError && errorStatus(toggle.error) === 404)
  const conflict = (remove.isError && isRevisionConflict(remove.error)) || (toggle.isError && isRevisionConflict(toggle.error)) || gone
  const why = adminReason ?? (knownRevision(r) ? (stale ? STALE : undefined) : UNKNOWN_REVISION)
  return <Fragment>
    <tr>
      <Td mono>{r.id}{retired && <> <Badge title="Retired: refuses new references">retired</Badge></>}</Td>
      <Td>{r.spec.display_name || <span className="text-muted">none</span>}</Td>
      <Td>{gateText(r.spec.gate)}</Td>
      <Td numeric>{revisionText(r)}</Td>
      <Td className="whitespace-nowrap"><span className="inline-flex items-center gap-2">
        <Button size="sm" disabled={editing} disabledReason={why} aria-label={`Edit ${r.id}`} onClick={onEdit}>Edit</Button>
        <Button size="sm" disabled={toggle.isPending} disabledReason={why} aria-label={`${retired ? 'Reinstate' : 'Retire'} ${r.id}`} onClick={() => { toggle.reset(); setConfirming(false); toggle.mutate() }}>{retired ? 'Reinstate' : 'Retire'}</Button>
        {retired && <Button variant="danger" size="sm" disabledReason={why} aria-expanded={confirming} aria-label={`Delete ${r.id}`} onClick={() => { remove.reset(); setConfirming(true) }}>Delete</Button>}
      </span></Td>
    </tr>
    {toggle.isError && !conflict && <tr><Td colSpan={5}><Notice tone="denied" role="alert">Could not {retired ? 'reinstate' : 'retire'} the ring: {refusalLine(toggle.error)}</Notice></Td></tr>}
    {conflict && <tr><Td colSpan={5}><ConflictNotice gone={gone} onReload={() => { setConfirming(false); remove.reset(); toggle.reset(); onReload() }} /></Td></tr>}
    {confirming && !conflict && <ConfirmAction colSpan={5}
      message={<>Delete the ring <strong>{r.id}</strong> at revision {r.revision}? A ring that any device is in or any rollout lists, in any state, cannot be deleted.</>}
      pending={remove.isPending} pendingLabel="Deleting…" onConfirm={() => remove.mutate()} onCancel={() => { setConfirming(false); remove.reset() }}
      error={remove.isError ? `Could not delete: ${refusalLine(remove.error)}` : undefined} />}
  </Fragment>
}

function RingForm({ form, onClose, onSaved, onReload }: {
  form: { mode: 'create' } | { mode: 'edit'; record: FleetRecord<Ring> }; onClose: () => void; onSaved: () => void; onReload: () => void
}) {
  const editing = form.mode === 'edit' ? form.record : null
  const [id, setId] = useState(editing?.id ?? '')
  const [displayName, setDisplayName] = useState(editing?.spec.display_name ?? '')
  const [description, setDescription] = useState(editing?.spec.description ?? '')
  const [percent, setPercent] = useState(String(editing?.spec.gate?.min_verified_percent ?? 100))
  const [devices, setDevices] = useState(String(editing?.spec.gate?.min_verified_devices ?? 1))
  const [failed, setFailed] = useState(String(editing?.spec.gate?.max_failed_devices ?? 0))
  const first = useRef<HTMLDivElement>(null)
  useEffect(() => { first.current?.querySelector<HTMLElement>('input:not([disabled])')?.focus(); first.current?.scrollIntoView?.({ block: 'nearest' }) }, [])
  const whole = (v: string) => v.trim() !== '' && Number.isInteger(Number(v))
  const issues = [
    id.trim() === '' && 'Give the ring an ID.',
    !(whole(percent) && Number(percent) >= 1 && Number(percent) <= 100) && 'The verified percent is a whole number from 1 to 100.',
    !(whole(devices) && Number(devices) >= 1) && 'The least verified devices is a whole number, at least 1, so an empty ring never passes.',
    !(whole(failed) && Number(failed) >= 0) && 'The most failed devices is a whole number, 0 or more.',
  ].filter((x): x is string => !!x)
  const save = useMutation({
    mutationFn: () => putRing({
      id: id.trim(), ...(displayName.trim() ? { display_name: displayName.trim() } : {}), ...(description.trim() ? { description: description.trim() } : {}),
      gate: { min_verified_percent: Number(percent), min_verified_devices: Number(devices), max_failed_devices: Number(failed) },
      ...(editing?.spec.retired ? { retired: true } : {}),
    }, editing ? (editing.revision as number) : 0),
  })
  const run = () => save.mutate(undefined, { onSuccess: onSaved })
  const field = invalidField(save.error)
  const fe = (...n: string[]) => (save.isError ? fieldMessage(save.error, field, ...n) : undefined)
  const named = ['id', 'display_name', 'description', 'gate', 'min_verified_percent', 'min_verified_devices', 'max_failed_devices'].some((n) => save.isError && fieldMessage(save.error, field, n))
  const conflict = save.isError && editing !== null && (isRevisionConflict(save.error) || errorStatus(save.error) === 404)
  const exists = save.isError && !editing && isRevisionConflict(save.error)
  const locked = save.isPending || conflict
  const edit = (set: (v: string) => void) => (e: { target: { value: string } }) => { set(e.target.value); save.reset() }
  return <Section title={editing ? `Edit ring ${editing.id}` : 'Add ring'} as="div"><Panel className="space-y-4">
    <div ref={first} className="grid grid-cols-1 gap-3 sm:grid-cols-2">
      <Field label="Ring ID" error={fe('id')}>{(c) => <input {...c} className={inputClass} value={id} disabled={locked || !!editing} placeholder="For example canary" onChange={edit(setId)} />}</Field>
      <Field label="Display name, optional" error={fe('display_name')}>{(c) => <input {...c} className={inputClass} value={displayName} disabled={locked} onChange={edit(setDisplayName)} />}</Field>
      <Field label="Description, optional" error={fe('description')} className="sm:col-span-2">{(c) => <input {...c} className={inputClass} value={description} disabled={locked} onChange={edit(setDescription)} />}</Field>
    </div>
    <fieldset className="grid grid-cols-1 gap-3 sm:grid-cols-3" disabled={locked}>
      <legend className="mb-2 text-sm font-medium text-fg">Gate</legend>
      <Field label="Verified percent" hint="Offline, stale, unknown and pending devices count against it." error={fe('min_verified_percent', 'gate')}>{(c) => <input {...c} type="number" className={inputClass} value={percent} onChange={edit(setPercent)} />}</Field>
      <Field label="Least verified devices" error={fe('min_verified_devices')}>{(c) => <input {...c} type="number" className={inputClass} value={devices} onChange={edit(setDevices)} />}</Field>
      <Field label="Most failed devices" hint="Devices in conflict or failed." error={fe('max_failed_devices')}>{(c) => <input {...c} type="number" className={inputClass} value={failed} onChange={edit(setFailed)} />}</Field>
    </fieldset>
    {conflict && <ConflictNotice gone={errorStatus(save.error) === 404} onReload={onReload} />}
    {exists && <Notice tone="denied" role="alert">A ring with this ID already exists. Edit that one instead.</Notice>}
    {save.isError && !conflict && !exists && !named && <Notice tone="denied" role="alert">Could not save: {refusalLine(save.error)}</Notice>}
    {issues.length > 0 && <ul className="list-disc pl-5 text-xs text-muted">{issues.map((i) => <li key={i}>{i}</li>)}</ul>}
    <div className="flex gap-2">
      <Button variant="primary" disabled={issues.length > 0 || locked} onClick={run}>{save.isPending ? 'Saving…' : editing ? 'Save changes' : 'Create ring'}</Button>
      <Button disabled={save.isPending} onClick={onClose}>Cancel</Button>
    </div>
  </Panel></Section>
}
