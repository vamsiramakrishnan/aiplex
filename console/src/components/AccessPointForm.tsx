import { useId, useState, type FormEvent, type ReactNode } from 'react'
import { useQuery } from '@tanstack/react-query'
import {
  CALLER_KINDS, parseFieldPath, surfaceOptionLabel, surfaceUnroutableReason, wiresForProtocol, WIRES, listAgents, listClientRegistrations, listModelSurfaces, listToolConnections, parseList,
  type AccessPointSpec, type CallerKind, type FieldIssue, type GroupRef, type QoSScope,
} from '../api/accessPoints'
import { listInstances } from '../api/client'
import { Button, Code, Field, Loading, Notice, Panel, checkboxClass, inputClass, selectClass, textareaClass } from './ui'
const ID_PATTERN = /^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/
const CLASS_PATTERN = /^[a-z][a-z0-9-]{0,62}$/

interface ModelRow { name: string; surface_ref: string; native_model: string }
interface ToolRow { connection_ref: string; expose: string }
interface Draft {
  id: string
  display_name: string
  caller_kinds: CallerKind[]
  principals: string
  groups: GroupRef[]
  agents: string[]
  registrations: string[]
  models: ModelRow[]
  tools: ToolRow[]
  skills: string[]
  qosOn: boolean
  qosClass: string
  qosWeight: string
  qosScope: '' | QoSScope
  rpm: string
  tpm: string
  concurrency: string
  budgets: string
}

export function draftFromSpec(spec: AccessPointSpec): Draft {
  return {
    id: spec.id,
    display_name: spec.display_name ?? '',
    caller_kinds: [...spec.caller_kinds],
    principals: (spec.subjects.principals ?? []).join('\n'),
    groups: (spec.subjects.groups ?? []).map(g => ({ ...g })),
    agents: [...(spec.subjects.agents ?? [])],
    registrations: [...(spec.subjects.client_registrations ?? [])],
    models: (spec.models ?? []).map(m => ({ ...m })),
    tools: (spec.tools ?? []).map(t => ({ connection_ref: t.connection_ref, expose: (t.expose ?? []).join('\n') })),
    skills: (spec.skills ?? []).map(s => s.instance_ref),
    qosOn: !!spec.qos,
    qosClass: spec.qos?.class ?? '',
    qosWeight: spec.qos?.weight ? String(spec.qos.weight) : '',
    qosScope: spec.qos?.scope ?? '',
    rpm: spec.qos?.limits?.requests_per_minute ? String(spec.qos.limits.requests_per_minute) : '',
    tpm: spec.qos?.limits?.tokens_per_minute ? String(spec.qos.limits.tokens_per_minute) : '',
    concurrency: spec.qos?.limits?.concurrency ? String(spec.qos.limits.concurrency) : '',
    budgets: (spec.qos?.budget_refs ?? []).join('\n'),
  }
}

const num = (s: string) => (s.trim() ? Number(s) : undefined)

/** Applies the draft over the original spec so fields this form does not know are preserved. */
export function specFromDraft(d: Draft, original?: AccessPointSpec): AccessPointSpec {
  const subjects: AccessPointSpec['subjects'] = { ...(original?.subjects ?? {}) }
  const set = <K extends keyof AccessPointSpec['subjects']>(key: K, value: AccessPointSpec['subjects'][K]) => {
    if (value && (value as unknown[]).length) subjects[key] = value
    else delete subjects[key]
  }
  set('principals', parseList(d.principals))
  set('groups', d.groups.filter(g => g.source.trim() || g.id.trim()).map(g => ({ source: g.source.trim(), id: g.id.trim() })))
  set('agents', d.agents)
  set('client_registrations', d.registrations)
  const spec: AccessPointSpec = {
    ...original,
    id: d.id.trim(),
    caller_kinds: CALLER_KINDS.filter(k => d.caller_kinds.includes(k)),
    subjects,
    models: d.models.map(m => ({ name: m.name.trim(), surface_ref: m.surface_ref, native_model: m.native_model.trim() })),
    tools: d.tools.map(t => { const expose = parseList(t.expose); return { connection_ref: t.connection_ref, ...(expose.length ? { expose } : {}) } }),
    skills: d.skills.map(s => ({ instance_ref: s })),
  }
  if (d.display_name.trim()) spec.display_name = d.display_name.trim(); else delete spec.display_name
  if (d.qosOn) {
    const limits = { requests_per_minute: num(d.rpm), tokens_per_minute: num(d.tpm), concurrency: num(d.concurrency) }
    const present = Object.fromEntries(Object.entries(limits).filter(([, v]) => v !== undefined))
    const budgets = parseList(d.budgets)
    spec.qos = {
      ...original?.qos,
      class: d.qosClass.trim(),
      ...(num(d.qosWeight) !== undefined ? { weight: num(d.qosWeight) } : {}),
      ...(d.qosScope ? { scope: d.qosScope } : {}),
      ...(Object.keys(present).length ? { limits: present } : {}),
      ...(budgets.length ? { budget_refs: budgets } : {}),
    }
    if (num(d.qosWeight) === undefined) delete spec.qos.weight
    if (!d.qosScope) delete spec.qos.scope
    if (!Object.keys(present).length) delete spec.qos.limits
    if (!budgets.length) delete spec.qos.budget_refs
  } else {
    delete spec.qos
  }
  return spec
}

function FieldError({ id, message }: { id: string; message?: string }) {
  return message ? <p id={id} role="alert" className="text-xs text-status-denied-fg">{message}</p> : null
}

/** A group of related controls: a bordered fieldset with a legend, an optional hint and one group-level error. */
function FormGroup({ title, hint, error, errorId, children }: { title: string; hint?: ReactNode; error?: string; errorId: string; children: ReactNode }) {
  return (
    <Panel>
      <fieldset className="space-y-3" aria-describedby={error ? errorId : undefined}>
        <legend className="text-sm font-semibold text-fg">{title}</legend>
        {hint && <p className="text-xs text-muted">{hint}</p>}
        {children}
        <FieldError id={errorId} message={error} />
      </fieldset>
    </Panel>
  )
}

/** Checkbox list of picker options; ids that no longer exist stay checked and are labelled so. */
function CheckList({ legend, options, selected, onChange, loading, error, empty }: {
  legend: string
  options: { id: string; label: string }[]
  selected: string[]
  onChange: (next: string[]) => void
  loading: boolean
  error?: Error | null
  empty: string
}) {
  if (loading) return <Loading label={`Loading ${legend.toLowerCase()}`} />
  if (error) return <Notice tone="denied" role="alert">Could not load {legend.toLowerCase()}: {error.message}</Notice>
  const known = new Set(options.map(o => o.id))
  const all = [...options, ...selected.filter(s => !known.has(s)).map(s => ({ id: s, label: `${s} (not found)` }))]
  if (all.length === 0) return <p className="text-sm text-muted">{empty}</p>
  const toggle = (id: string) => onChange(selected.includes(id) ? selected.filter(s => s !== id) : [...selected, id])
  return (
    <div role="group" aria-label={legend} className="flex flex-wrap gap-x-4 gap-y-1">
      {all.map(o => (
        <label key={o.id} className="flex items-center gap-2 text-sm text-fg">
          <input type="checkbox" className={checkboxClass} checked={selected.includes(o.id)} onChange={() => toggle(o.id)} /> {o.label}
        </label>
      ))}
    </div>
  )
}

export interface AccessPointFormProps {
  /** Existing spec when editing; omitted to create. */
  initial?: AccessPointSpec
  saving: boolean
  /** Server error for the last save attempt (non-conflict): its message and the field it names. */
  serverError?: FieldIssue
  /** Disables saving while a revision conflict is unresolved. */
  locked?: boolean
  onSubmit: (spec: AccessPointSpec) => void
  onCancel: () => void
}

export default function AccessPointForm({ initial, saving, serverError, locked, onSubmit, onCancel }: AccessPointFormProps) {
  const uid = useId()
  const editing = !!initial
  const [d, setD] = useState<Draft>(() => draftFromSpec(initial ?? { id: '', caller_kinds: ['user'], subjects: {} }))
  const patch = (p: Partial<Draft>) => setD(cur => ({ ...cur, ...p }))

  const surfaces = useQuery({ queryKey: ['ref-model-surfaces'], queryFn: listModelSurfaces })
  const connections = useQuery({ queryKey: ['ref-tool-connections'], queryFn: listToolConnections })
  const registrations = useQuery({ queryKey: ['ref-client-registrations'], queryFn: listClientRegistrations })
  const agents = useQuery({ queryKey: ['agents'], queryFn: listAgents })
  const skillInstances = useQuery({ queryKey: ['ref-skill-instances'], queryFn: () => listInstances('skillsplex') })

  const managedConnections = (connections.data ?? []).filter(c => !!c.spec.execution && Object.keys(c.spec.execution).length > 0)

  // The server names the field in details.field (for example models/1/surface_ref); show the
  // message there, and at the form level when it names none.
  const where = parseFieldPath(serverError?.field)
  const rowMsg = (section: string, index: number, leaf?: string) => (where?.section === section && where.index === index && (leaf === undefined || where.leaf === leaf) ? serverError?.message : undefined)
  const sectionMsg = (section: string) => (where?.section === section ? serverError?.message : undefined)
  const wholeSectionMsg = (section: string) => (where?.section === section && where.index === undefined ? serverError?.message : undefined)
  const serverField = where?.section
  const formLevel = serverError && !where ? serverError.message : undefined

  const idValid = ID_PATTERN.test(d.id)
  const kindsOk = d.caller_kinds.length > 0
  const qosOk = !d.qosOn || CLASS_PATTERN.test(d.qosClass)
  const modelsOk = d.models.every(m => m.name.trim() && m.surface_ref && m.native_model.trim() && !(surfaces.data?.some(x => x.id === m.surface_ref && surfaceUnroutableReason(x.spec.surface))))
  const toolsOk = d.tools.every(t => t.connection_ref)
  const resources = d.models.length + d.tools.length + d.skills.length
  const canSave = idValid && kindsOk && qosOk && modelsOk && toolsOk && resources > 0 && !saving && !locked

  const submit = (e: FormEvent) => {
    e.preventDefault()
    if (canSave) onSubmit(specFromDraft(d, initial))
  }
  const surfaceModels = (ref: string) => surfaces.data?.find(s => s.id === ref)?.spec.surface.models ?? []
  const updateModel = (i: number, p: Partial<ModelRow>) => patch({ models: d.models.map((m, j) => (j === i ? { ...m, ...p } : m)) })
  const updateTool = (i: number, p: Partial<ToolRow>) => patch({ tools: d.tools.map((t, j) => (j === i ? { ...t, ...p } : t)) })
  const updateGroup = (i: number, p: Partial<GroupRef>) => patch({ groups: d.groups.map((g, j) => (j === i ? { ...g, ...p } : g)) })

