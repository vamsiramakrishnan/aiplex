import { Fragment, useEffect, useRef, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useAccess } from '../hooks/useAccess'
import {
  FLEET_OSES, deleteDevice, enrollDevice, errorStatus, getDevice, invalidField, isRevisionConflict, knownRevision, listDevices, listRings, updateDevice,
  type Device, type FleetRecord,
} from '../api/fleet'
import { Button, Code, ConfirmAction, EmptyState, Field, LoadError, Loading, Notice, Panel, ReloadButton, Section, Table, Td, Th, Time, inputClass, selectClass } from '../components/ui'
import DeviceEvidence from './FleetEvidence'
import { ConflictNotice, STALE, UNKNOWN_REVISION, fieldMessage, msg, osLabel, refusalLine, revisionText } from './FleetCommon'

export default function Devices() {
  const access = useAccess()
  const cache = useQueryClient()
  const [enrolling, setEnrolling] = useState(false)
  const [open, setOpen] = useState<string | null>(null)
  const list = useQuery({ queryKey: ['fleet', 'devices'], queryFn: listDevices })
  const rings = useQuery({ queryKey: ['fleet', 'rings'], queryFn: listRings })
  const rows = list.data ? [...list.data].sort((a, b) => a.id.localeCompare(b.id)) : undefined
  const failed = list.isError
  const refresh = () => { void cache.invalidateQueries({ queryKey: ['fleet', 'devices'] }); void cache.invalidateQueries({ queryKey: ['fleet', 'device'] }) }
  const adminReason = access.reason('admin')
  const ringIds = rings.data?.map((r) => r.id)
  return <Section title="Devices" description="An enrolled device is an agent identity binding, pinned at enrollment, bound to a ring and an operating system. Its principal is derived from the binding and the device reports with that binding's credential. It holds no host name, serial number or user name."
    actions={<>
      <Button variant="primary" disabledReason={adminReason ?? (enrolling ? 'The enroll form is already open.' : undefined)} onClick={() => setEnrolling(true)}>Enroll device</Button>
      <ReloadButton onClick={() => { void list.refetch(); void rings.refetch() }} fetching={list.isFetching} />
    </>}>
    {access.isAdmin && enrolling && <EnrollForm rings={ringIds} onClose={() => setEnrolling(false)} onSaved={() => { setEnrolling(false); refresh() }} />}
    {list.isPending && <Loading label="Loading enrolled devices…" />}
    {failed && <LoadError what="enrolled devices" error={`${msg(list.error)}. ${rows ? 'The rows below were read earlier and may be out of date.' : 'This is an error, not an empty list.'}`} onRetry={() => void list.refetch()} />}
    {rows && rows.length === 0 && !failed && <EmptyState>No enrolled devices. Enroll a device by the agent identity binding its credential comes from.</EmptyState>}
    {rows && rows.length > 0 && <Table caption={failed ? 'Enrolled devices (possibly out of date)' : 'Enrolled devices'}>
      <thead><tr><Th>Device</Th><Th>Ring</Th><Th>OS</Th><Th>Enrolled</Th><Th align="right">Revision</Th><Th><span className="sr-only">Actions</span></Th></tr></thead>
      <tbody>{rows.map((r) => <Row key={r.id} record={r} rings={ringIds} stale={failed} adminReason={adminReason} open={open === r.id}
        onToggle={() => setOpen(open === r.id ? null : r.id)} onChanged={refresh} onReload={() => void list.refetch()} />)}</tbody>
    </Table>}
  </Section>
}

function RingInput({ label, rings, value, onChange, disabled, error }: { label: string; rings: string[] | undefined; value: string; onChange: (v: string) => void; disabled?: boolean; error?: string }) {
  return <Field label={label} error={error} hint={rings ? undefined : 'The rings could not be loaded, so type the ring ID.'}>{(c) => rings
    ? <select {...c} className={selectClass} value={value} disabled={disabled} onChange={(e) => onChange(e.target.value)}>
      <option value="">Choose a ring</option>{rings.map((r) => <option key={r} value={r}>{r}</option>)}{value && !rings.includes(value) && <option value={value}>{value}</option>}</select>
    : <input {...c} className={inputClass} value={value} disabled={disabled} onChange={(e) => onChange(e.target.value)} />}</Field>
}

function Row({ record: r, rings, stale, adminReason, open, onToggle, onChanged, onReload }: {
  record: FleetRecord<Device>; rings: string[] | undefined; stale: boolean; adminReason: string | undefined; open: boolean; onToggle: () => void; onChanged: () => void; onReload: () => void
}) {
  const [confirming, setConfirming] = useState(false)
  const [changing, setChanging] = useState(false)
  const remove = useMutation({ mutationFn: () => deleteDevice(r.id, r.revision as number), onSuccess: () => { setConfirming(false); onChanged() } })
  const gone = remove.isError && errorStatus(remove.error) === 404
  const conflict = remove.isError && (isRevisionConflict(remove.error) || gone)
  const why = adminReason ?? (knownRevision(r) ? (stale ? STALE : undefined) : UNKNOWN_REVISION)
  return <Fragment>
    <tr>
      <Td mono><Button variant="link" aria-expanded={open} aria-label={`${open ? 'Hide' : 'Show'} details of ${r.id}`} onClick={onToggle}>{r.id}</Button></Td>
      <Td>{r.spec.ring}</Td><Td>{osLabel(r.spec.os)}</Td>
      <Td><Time value={r.spec.enrolled_at} /></Td>
      <Td numeric>{revisionText(r)}</Td>
      <Td className="whitespace-nowrap"><span className="inline-flex items-center gap-2">
        <Button size="sm" disabled={changing} disabledReason={why} aria-label={`Change ring of ${r.id}`} onClick={() => setChanging(true)}>Change ring</Button>
        <Button variant="danger" size="sm" disabledReason={why} aria-expanded={confirming} aria-label={`Delete ${r.id}`} onClick={() => { remove.reset(); setConfirming(true) }}>Delete</Button>
      </span></Td>
    </tr>
    {changing && <tr><td colSpan={6} className="border-b border-line px-3 py-3"><ChangeRing record={r} rings={rings} onClose={() => setChanging(false)} onSaved={() => { setChanging(false); onChanged() }} onReload={() => { setChanging(false); onReload() }} /></td></tr>}
    {conflict && <tr><Td colSpan={6}><ConflictNotice gone={gone} onReload={() => { setConfirming(false); remove.reset(); onReload() }} /></Td></tr>}
    {confirming && !conflict && <ConfirmAction colSpan={6}
      message={<>Delete the enrolled device <strong>{r.id}</strong> at revision {r.revision}? Its credential can no longer report evidence until it is enrolled again.</>}
      pending={remove.isPending} pendingLabel="Deleting…" onConfirm={() => remove.mutate()} onCancel={() => { setConfirming(false); remove.reset() }}
      error={remove.isError ? `Could not delete: ${refusalLine(remove.error)}` : undefined} />}
    {open && <tr><td colSpan={6} className="border-b border-line px-3 py-3"><DeviceDetailPanel id={r.id} device={r.spec} /></td></tr>}
  </Fragment>
}

function DeviceDetailPanel({ id, device }: { id: string; device: Device }) {
  const q = useQuery({ queryKey: ['fleet', 'device', id], queryFn: () => getDevice(id) })
  if (q.isPending) return <Loading label="Loading device evidence" />
  if (q.isError) return <div className="space-y-2"><LoadError what="device evidence" error={q.error} onRetry={() => void q.refetch()} /><Notice tone="unknown">The evidence is unknown: it did not load.</Notice></div>
  return <div className="space-y-3">
    {device.agent && device.binding && device.enrollment_id
      ? <p className="text-sm">Agent <Code>{device.agent}</Code>, binding <Code>{device.binding}</Code>, enrollment <Code>{device.enrollment_id}</Code>.</p>
      : <Notice tone="warning">This device has no agent, binding or enrollment ID, so it is not enrolled: it cannot report. Delete it and enroll it again.</Notice>}
    <p className="text-sm">Principal (derived from the binding) <Code>{device.principal_id}</Code>. {q.data.rollout_id ? <>Rollout <Code>{q.data.rollout_id}</Code>.</> : 'Not in a rollout.'} Last seen <Time value={q.data.report.last_seen_at} />.</p>
    <DeviceEvidence report={q.data.report} rolloutId={q.data.rollout_id} />
  </div>
}

function ChangeRing({ record, rings, onClose, onSaved, onReload }: { record: FleetRecord<Device>; rings: string[] | undefined; onClose: () => void; onSaved: () => void; onReload: () => void }) {
  const [ring, setRing] = useState(record.spec.ring)
  const save = useMutation({ mutationFn: () => updateDevice(record.id, record.revision as number, { ring: ring.trim(), os: record.spec.os }) })
  const conflict = save.isError && (isRevisionConflict(save.error) || errorStatus(save.error) === 404)
  const field = invalidField(save.error)
  const fe = save.isError ? fieldMessage(save.error, field, 'ring') : undefined
  return <Panel className="space-y-3">
    <RingInput label={`New ring for ${record.id}`} rings={rings} value={ring} disabled={save.isPending || conflict} error={fe} onChange={(v) => { setRing(v); save.reset() }} />
    {conflict && <ConflictNotice gone={errorStatus(save.error) === 404} onReload={onReload} />}
    {save.isError && !conflict && !fe && <Notice tone="denied" role="alert">Could not change the ring: {refusalLine(save.error)}</Notice>}
    <div className="flex gap-2">
      <Button variant="primary" disabled={ring.trim() === '' || ring === record.spec.ring || save.isPending || conflict} onClick={() => save.mutate(undefined, { onSuccess: onSaved })}>{save.isPending ? 'Saving…' : 'Save ring'}</Button>
      <Button disabled={save.isPending} onClick={onClose}>Cancel</Button>
    </div>
  </Panel>
}

function EnrollForm({ rings, onClose, onSaved }: { rings: string[] | undefined; onClose: () => void; onSaved: () => void }) {
  const [agent, setAgent] = useState('')
  const [binding, setBinding] = useState('')
  const [ring, setRing] = useState('')
  const [os, setOs] = useState<string>('macos')
  const first = useRef<HTMLDivElement>(null)
  useEffect(() => { first.current?.querySelector<HTMLElement>('input')?.focus(); first.current?.scrollIntoView?.({ block: 'nearest' }) }, [])
  const save = useMutation({ mutationFn: () => enrollDevice({ agent: agent.trim(), binding: binding.trim(), ring: ring.trim(), os }) })
  const field = invalidField(save.error)
  const fe = (...n: string[]) => (save.isError ? fieldMessage(save.error, field, ...n) : undefined)
  const named = ['agent', 'binding', 'ring', 'os'].some((n) => save.isError && fieldMessage(save.error, field, n))
  const issues = [agent.trim() === '' && 'Give the agent registration\'s client ID.', binding.trim() === '' && 'Give the agent identity binding ID.', ring.trim() === '' && 'Choose a ring.'].filter((x): x is string => !!x)
  const reset = () => save.reset()
  return <Section title="Enroll device" as="div"><Panel className="space-y-4">
    <div ref={first} className="grid grid-cols-1 gap-3 sm:grid-cols-2">
      <Field label="Agent" hint="The agent registration's client ID." error={fe('agent')}>{(c) => <input {...c} className={inputClass} value={agent} disabled={save.isPending} onChange={(e) => { setAgent(e.target.value); reset() }} />}</Field>
      <Field label="Binding" hint="The agent identity binding ID, a lowercase DNS label." error={fe('binding')}>{(c) => <input {...c} className={inputClass} value={binding} disabled={save.isPending} onChange={(e) => { setBinding(e.target.value); reset() }} />}</Field>
      <RingInput label="Ring" rings={rings} value={ring} disabled={save.isPending} error={fe('ring')} onChange={(v) => { setRing(v); reset() }} />
      <Field label="Operating system" error={fe('os')}>{(c) => <select {...c} className={selectClass} value={os} disabled={save.isPending} onChange={(e) => { setOs(e.target.value); reset() }}>{FLEET_OSES.map((o) => <option key={o} value={o}>{osLabel(o)}</option>)}</select>}</Field>
    </div>
    <p className="text-xs text-muted">The device's principal is derived from the binding's issuer and subject; it is never typed. The device must report with that binding's credential, a workload token for the binding's subject. A receipt from any other credential is refused. One binding is one device, and every machine presenting it reports as that one device.</p>
    {save.isError && !named && <Notice tone="denied" role="alert">Could not enroll: {refusalLine(save.error)}</Notice>}
    {issues.length > 0 && <ul className="list-disc pl-5 text-xs text-muted">{issues.map((i) => <li key={i}>{i}</li>)}</ul>}
    <div className="flex gap-2">
      <Button variant="primary" disabled={issues.length > 0 || save.isPending} onClick={() => save.mutate(undefined, { onSuccess: onSaved })}>{save.isPending ? 'Enrolling…' : 'Enroll device'}</Button>
      <Button disabled={save.isPending} onClick={onClose}>Cancel</Button>
    </div>
  </Panel></Section>
}
