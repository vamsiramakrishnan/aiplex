import { useId, useState, type FormEvent, type ReactNode } from 'react'
import { useQuery } from '@tanstack/react-query'
import {
  CALLER_KINDS, isCanonicalPrincipalId, listAgentCanonicalIdentities, listAgents, listClientRegistrations, listModelSurfaces, listToolConnections, parseFieldPath, parseList, surfaceOptionLabel, surfaceUnroutableReason, wiresForProtocol, WIRES,
  type AccessPointSpec, type AccessPointModel, type AccessPointTool, type CallerKind, type FieldIssue, type GroupRef, type QoSScope,
} from '../api/accessPoints'
import { listInstances } from '../api/client'
import { describeApiError } from '../api/errors'
import { Button, Code, Field, FieldError as ErrorLine, Loading, Notice, Panel, checkboxClass, inputClass, selectClass, textareaClass } from './ui'
const ID_PATTERN = /^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/
const CLASS_PATTERN = /^[a-z][a-z0-9-]{0,62}$/

type ModelRow = Omit<AccessPointModel, 'surface_ref' | 'native_model'> & { surface_ref: string; native_model: string }
const hasBackends = (model: ModelRow) => Array.isArray(model.backends) && model.backends.length > 0
interface ToolRow { connection_ref: string; expose: string; original?: AccessPointTool }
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
    models: (spec.models ?? []).map(m => ({ ...m, surface_ref: m.surface_ref ?? '', native_model: m.native_model ?? '' })),
    tools: (spec.tools ?? []).map(t => ({ connection_ref: t.connection_ref, expose: (t.expose ?? []).join('\n'), original: t })),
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
  set('groups', d.groups.filter(g => g.source.trim() || g.id.trim()).map(g => ({ ...g, source: g.source.trim(), id: g.id.trim() })))
  set('agents', d.agents)
  set('client_registrations', d.registrations)
  const spec: AccessPointSpec = {
    ...original,
    id: d.id.trim(),
    caller_kinds: [...CALLER_KINDS.filter(k => d.caller_kinds.includes(k)), ...(original?.caller_kinds.filter(k => !CALLER_KINDS.includes(k)) ?? [])],
    subjects,
    models: d.models.map(m => {
      const model: AccessPointModel = { ...m, name: m.name.trim(), surface_ref: m.surface_ref, native_model: m.native_model.trim() }
      if (hasBackends(m)) { if (!m.surface_ref) delete model.surface_ref; if (!m.native_model) delete model.native_model }
      if (typeof model.bridge === 'string' && !model.bridge.trim()) delete model.bridge
      if (model.routing) {
        const nextRouting = { ...model.routing }
        if (nextRouting.affinity && !nextRouting.affinity.mode && nextRouting.affinity.max_prefix_bytes == null) {
          delete nextRouting.affinity
        }
        if (Object.keys(nextRouting).length === 0) delete model.routing
        else model.routing = nextRouting
      }
      return model
    }),
    tools: d.tools.map(t => { const expose = parseList(t.expose); const tool = { ...t.original, connection_ref: t.connection_ref }; if (expose.length) tool.expose = expose; else delete tool.expose; return tool }),
    skills: d.skills.map(s => ({ ...original?.skills?.find(skill => skill.instance_ref === s), instance_ref: s })),
  }
  if (d.display_name.trim()) spec.display_name = d.display_name.trim(); else delete spec.display_name
  if (d.qosOn) {
    const limits = { requests_per_minute: num(d.rpm), tokens_per_minute: num(d.tpm), concurrency: num(d.concurrency) }
    const present: Record<string, unknown> = { ...original?.qos?.limits }
    for (const [key, value] of Object.entries(limits)) { if (value === undefined) delete present[key]; else present[key] = value }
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

/** The one inline error line under a control; it reads the same as the error of a `Field`. */
function FieldError({ id, message, className }: { id?: string; message?: string; className?: string }) {
  return message ? <ErrorLine id={id} className={className}>{message}</ErrorLine> : null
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

  const [resolveTarget, setResolveTarget] = useState('')
  const [resolvingAgent, setResolvingAgent] = useState(false)
  const [resolveMessage, setResolveMessage] = useState<string | null>(null)
  const [resolveError, setResolveError] = useState<string | null>(null)
  const [canonicalInput, setCanonicalInput] = useState('')

  const managedConnections = (connections.data ?? []).filter(c => !!c.spec.execution && Object.keys(c.spec.execution).length > 0)

  // The server names the field in details.field (for example models/1/surface_ref); show the
  // message there, and at the form level when it names none.
  const where = parseFieldPath(serverError?.field)
  const rowMsg = (section: string, index: number, leaf?: string) => (where?.section === section && where.index === index && (leaf === undefined || where.leaf === leaf) ? serverError?.message : undefined)
  const sectionMsg = (section: string) => (where?.section === section ? serverError?.message : undefined)
  const wholeSectionMsg = (section: string) => (where?.section === section && where.index === undefined ? serverError?.message : undefined)
  const formLevel = serverError && !where ? serverError.message : undefined

  const idValid = ID_PATTERN.test(d.id)
  const kindsOk = d.caller_kinds.length > 0
  const qosOk = !d.qosOn || CLASS_PATTERN.test(d.qosClass)
  const modelsOk = d.models.every(m => m.name.trim() && (hasBackends(m) || (m.surface_ref && m.native_model.trim() && !(surfaces.data?.some(x => x.id === m.surface_ref && surfaceUnroutableReason(x.spec.surface))))))
  const toolsOk = d.tools.every(t => t.connection_ref)
  const resources = d.models.length + d.tools.length + d.skills.length + (initial?.agents?.length ?? 0) + (initial?.skill_rules?.length ?? 0) + (initial?.agent_rules?.length ?? 0) + (initial?.min_skill_trust_tier ? 1 : 0) + (initial?.min_agent_trust_tier ? 1 : 0)
  const canSave = idValid && kindsOk && qosOk && modelsOk && toolsOk && resources > 0 && !saving && !locked

  const submit = (e: FormEvent) => {
    e.preventDefault()
    if (canSave) onSubmit(specFromDraft(d, initial))
  }
  const surfaceModels = (ref: string) => surfaces.data?.find(s => s.id === ref)?.spec.surface.models ?? []
  const updateModel = (i: number, p: Partial<ModelRow>) => patch({ models: d.models.map((m, j) => (j === i ? { ...m, ...p } : m)) })
  const updateTool = (i: number, p: Partial<ToolRow>) => patch({ tools: d.tools.map((t, j) => (j === i ? { ...t, ...p } : t)) })
  const updateGroup = (i: number, p: Partial<GroupRef>) => patch({ groups: d.groups.map((g, j) => (j === i ? { ...g, ...p } : g)) })

  async function resolveAgentPrincipals(agentId: string) {
    const clean = agentId.trim()
    if (!clean) return
    setResolvingAgent(true)
    setResolveError(null)
    setResolveMessage(null)
    try {
      const principals = await listAgentCanonicalIdentities(clean)
      if (principals.length === 0) {
        setResolveMessage(`No bound canonical principal IDs found for ${clean}. Add a federation binding on Identity first.`)
        return
      }
      const next = Array.from(new Set([...d.agents.filter(a => a !== clean), ...principals]))
      patch({ agents: next })
      setResolveMessage(`Resolved ${principals.length} canonical principal ID${principals.length === 1 ? '' : 's'} for ${clean}.`)
    } catch (err) {
      setResolveError(describeApiError(err).summary)
    } finally {
      setResolvingAgent(false)
    }
  }

  function addCanonicalPrincipal() {
    const clean = canonicalInput.trim()
    setResolveError(null)
    setResolveMessage(null)
    if (!isCanonicalPrincipalId(clean)) {
      setResolveError('Agent selector must be a canonical principal ID (principal- followed by 64 lowercase hex characters).')
      return
    }
    if (!d.agents.includes(clean)) {
      patch({ agents: [...d.agents, clean] })
    }
    setCanonicalInput('')
  }


  const blocker = saving ? undefined
    : locked ? 'reload the latest version before saving.'
    : !idValid ? 'enter a valid access point ID.'
    : !kindsOk ? 'select a caller kind.'
    : !qosOk ? 'enter a valid QoS class.'
    : !modelsOk ? 'complete every model entry and pick an available surface.'
    : !toolsOk ? 'pick a connection for every tool entry.'
    : resources === 0 ? 'add at least one model, tool connection or skill.'
    : undefined
  const blockerText = blocker && (`Cannot save yet: ${blocker}`)
  const blockerId = `${uid}-blocker`

  return (
    <form onSubmit={submit} aria-label={editing ? `Edit access point ${initial!.id}` : 'Create access point'} className="max-w-3xl space-y-6">
      <Panel className="grid gap-4 sm:grid-cols-2">
        <Field label="Access point ID" error={(!!d.id && !idValid ? 'Use letters, digits, dots, hyphens and underscores, starting with a letter or digit.' : undefined) ?? sectionMsg('id')}
          hint={<>Required. Becomes the URL prefix <Code>/ap/{d.id || '{id}'}</Code>. Cannot be changed after creation.</>}>
          {c => <input {...c} value={d.id} required aria-required="true" readOnly={editing} onChange={e => patch({ id: e.target.value })} placeholder="ide-platform-team" className={`${inputClass} font-mono ${editing ? 'opacity-70' : ''}`} />}
        </Field>
        <Field label="Display name" error={sectionMsg('display_name')}>
          {c => <input {...c} value={d.display_name} onChange={e => patch({ display_name: e.target.value })} className={inputClass} />}
        </Field>
      </Panel>

      <FormGroup title="Caller kinds" errorId={`${uid}-kinds-err`} error={sectionMsg('caller_kinds') ?? (!kindsOk ? 'Choose at least one caller kind.' : undefined)}
        hint="Which kinds of caller may use this access point. The kind is derived from the verified identity, never from the request.">
        <div className="flex gap-4">
          {CALLER_KINDS.map(k => (
            <label key={k} className="flex items-center gap-2 text-sm text-fg">
              <input type="checkbox" className={checkboxClass} checked={d.caller_kinds.includes(k)}
                onChange={() => patch({ caller_kinds: d.caller_kinds.includes(k) ? d.caller_kinds.filter(x => x !== k) : [...d.caller_kinds, k] })} /> {k}
            </label>
          ))}
        </div>
      </FormGroup>

      <FormGroup title="Who may call (subject constraints)" errorId={`${uid}-subj-err`}
        error={sectionMsg('subjects')}
        hint={<>Leave everything empty to admit every caller of an allowed kind. <strong>Principals, groups and agents are one identity constraint</strong>: a caller matching any one of them passes it. <strong>Client registrations are a separate constraint</strong>: when both are set, a caller must satisfy <strong>both</strong> (they are AND-ed). A registration identified only by a public OAuth client id is attribution, not a security boundary.</>}>
        <Field label="Principals (one per line)" hint="Canonical principal IDs. There is no directory to pick from, so these are typed.">
          {c => <textarea {...c} rows={2} value={d.principals} onChange={e => patch({ principals: e.target.value })} className={textareaClass} />}
        </Field>
        <div className="space-y-2">
          <p className="text-sm font-medium text-fg">Groups (source and ID)</p>
          {d.groups.map((g, i) => (
            <div key={i} className="flex gap-2">
              <input aria-label={`Group ${i + 1} source`} value={g.source} onChange={e => updateGroup(i, { source: e.target.value })} placeholder="source" className={`${inputClass} font-mono`} />
              <input aria-label={`Group ${i + 1} ID`} value={g.id} onChange={e => updateGroup(i, { id: e.target.value })} placeholder="group id" className={`${inputClass} font-mono`} />
              <Button aria-label={`Remove group ${i + 1}`} onClick={() => patch({ groups: d.groups.filter((_, j) => j !== i) })}>Remove</Button>
            </div>
          ))}
          <Button onClick={() => patch({ groups: [...d.groups, { source: '', id: '' }] })}>Add group</Button>
        </div>
        <div className="space-y-2">
          <p className="text-sm font-medium text-fg">Agents</p>
          <CheckList
            legend="Agents"
            selected={d.agents.filter(a => !isCanonicalPrincipalId(a))}
            onChange={nextLegacy => patch({ agents: Array.from(new Set([...d.agents.filter(isCanonicalPrincipalId), ...nextLegacy])) })}
            loading={agents.isLoading}
            error={agents.error}
            options={(agents.data ?? []).map(a => ({ id: a.client_id, label: a.display_name && a.display_name !== a.client_id ? `${a.display_name} (${a.client_id})` : a.client_id }))}
            empty="No agents are registered."
          />
          {d.agents.some(a => !isCanonicalPrincipalId(a)) && (
            <Notice tone="warning" role="note">
              Non-canonical agent selector{d.agents.filter(a => !isCanonicalPrincipalId(a)).length === 1 ? '' : 's'} ({d.agents.filter(a => !isCanonicalPrincipalId(a)).join(', ')}) never match at runtime. Resolve canonical <Code>principal-...</Code> IDs below.
            </Notice>
          )}
          <div className="space-y-2 pt-1">
            {(agents.data?.length ?? 0) > 0 && (
              <div className="flex flex-wrap items-end gap-2">
                <Field label="Resolve canonical principal IDs from agent">
                  {c => (
                    <select {...c} className={selectClass} value={resolveTarget} onChange={e => setResolveTarget(e.target.value)}>
                      <option value="">Choose an agent…</option>
                      {(agents.data ?? []).map(a => (
                        <option key={a.client_id} value={a.client_id}>
                          {a.display_name && a.display_name !== a.client_id ? `${a.display_name} (${a.client_id})` : a.client_id}
                        </option>
                      ))}
                    </select>
                  )}
                </Field>
                <Button
                  size="sm"
                  disabled={!resolveTarget || resolvingAgent}
                  onClick={() => void resolveAgentPrincipals(resolveTarget)}
                >
                  {resolvingAgent ? 'Resolving…' : 'Resolve canonical principal IDs'}
                </Button>
              </div>
            )}
            <div className="flex flex-wrap items-end gap-2">
              <Field label="Canonical agent principal ID">
                {c => (
                  <input
                    {...c}
                    className={`${inputClass} font-mono`}
                    value={canonicalInput}
                    onChange={e => setCanonicalInput(e.target.value)}
                    placeholder="principal-0123..."
                    autoComplete="off"
                    spellCheck={false}
                  />
                )}
              </Field>
              <Button size="sm" onClick={addCanonicalPrincipal}>Add principal selector</Button>
            </div>
            {resolveError && <Notice tone="denied" role="alert">{resolveError}</Notice>}
            {resolveMessage && <Notice tone="unknown" role="status">{resolveMessage}</Notice>}
            {d.agents.filter(isCanonicalPrincipalId).length > 0 && (
              <div className="flex flex-wrap gap-2">
                {d.agents.filter(isCanonicalPrincipalId).map(pid => (
                  <div key={pid} className="flex items-center gap-1 rounded-md border border-line px-2 py-1 text-xs">
                    <Code>{pid}</Code>
                    <Button
                      size="sm"
                      aria-label={`Remove canonical principal ${pid}`}
                      onClick={() => patch({ agents: d.agents.filter(a => a !== pid) })}
                    >
                      Remove
                    </Button>
                  </div>
                ))}
              </div>
            )}
          </div>
        </div>
        <div className="space-y-2">
          <p className="text-sm font-medium text-fg">Client registrations (AND-ed with the identity constraint above)</p>
          <CheckList legend="Client registrations" selected={d.registrations} onChange={r => patch({ registrations: r })} loading={registrations.isLoading} error={registrations.error}
            options={(registrations.data ?? []).map(r => ({ id: r.id, label: r.spec.profile_id ? `${r.id} (${r.spec.profile_id})` : r.id }))}
            empty="No client registrations exist." />
        </div>
      </FormGroup>

      <FormGroup title="Models" errorId={`${uid}-models-err`} error={wholeSectionMsg('models')}
        hint={`Each entry maps a client-facing model name to a saved model surface and the provider-native model. A model is reachable only through the wire protocols its surface speaks natively. Wires an access point can serve: ${WIRES.map(w => w.label).join(', ')}.`}>
        {surfaces.isLoading && <Loading label="Loading model surfaces" />}
        {surfaces.error && <Notice tone="denied" role="alert">Could not load model surfaces: {(surfaces.error as Error).message}</Notice>}
        {d.models.map((m, i) => {
          const surf = surfaces.data?.find(x => x.id === m.surface_ref)
          const why = surf && surfaceUnroutableReason(surf.spec.surface)
          const affinityMode = m.routing?.affinity?.mode ?? ''
          const affinityBytes = m.routing?.affinity?.max_prefix_bytes
          return (
            <div key={i} role="group" aria-label={`Model ${i + 1}`} className="grid items-end gap-3 sm:grid-cols-4">
              <Field label="Model surface">
                {c => (
                  <select {...c} disabled={hasBackends(m)} aria-invalid={!!rowMsg('models', i, 'surface_ref') || undefined} value={m.surface_ref} onChange={e => updateModel(i, { surface_ref: e.target.value })} className={selectClass}>
                    <option value="">Choose a surface…</option>
                    {(surfaces.data ?? []).map(s => <option key={s.id} value={s.id} disabled={!!surfaceUnroutableReason(s.spec.surface)}>{surfaceOptionLabel(s.spec.surface)}</option>)}
                    {m.surface_ref && !(surfaces.data ?? []).some(s => s.id === m.surface_ref) && <option value={m.surface_ref}>{m.surface_ref} (not found)</option>}
                  </select>
                )}
              </Field>
              <Field label="Native model">
                {c => (
                  <>
                    <input {...c} disabled={hasBackends(m)} aria-invalid={!!rowMsg('models', i, 'native_model') || undefined} list={`${c.id}-list`} value={m.native_model} onChange={e => updateModel(i, { native_model: e.target.value, ...(m.name === '' || m.name === m.native_model ? { name: e.target.value } : {}) })} className={`${inputClass} font-mono`} />
                    <datalist id={`${c.id}-list`}>{surfaceModels(m.surface_ref).filter(x => !x.includes('*')).map(x => <option key={x} value={x} />)}</datalist>
                  </>
                )}
              </Field>
              <Field label="Name clients use">
                {c => <input {...c} aria-invalid={!!rowMsg('models', i, 'name') || undefined} value={m.name} onChange={e => updateModel(i, { name: e.target.value })} className={`${inputClass} font-mono`} />}
              </Field>
              <div><Button aria-label={`Remove model ${i + 1}`} onClick={() => patch({ models: d.models.filter((_, j) => j !== i) })}>Remove</Button></div>
              <div className="grid gap-3 sm:col-span-4 sm:grid-cols-3">
                <Field label="Bridge (optional)">
                  {c => (
                    <input
                      {...c}
                      value={m.bridge ?? ''}
                      onChange={e => updateModel(i, { bridge: e.target.value })}
                      placeholder="none"
                      className={`${inputClass} font-mono`}
                      autoComplete="off"
                      spellCheck={false}
                    />
                  )}
                </Field>
                <Field label="Affinity mode">
                  {c => (
                    <select
                      {...c}
                      className={selectClass}
                      value={affinityMode}
                      onChange={e => {
                        const nextMode = e.target.value
                        if (!nextMode) {
                          const nextRouting = { ...(m.routing ?? {}) }
                          delete nextRouting.affinity
                          updateModel(i, { routing: Object.keys(nextRouting).length ? nextRouting : undefined })
                        } else {
                          updateModel(i, {
                            routing: {
                              ...(m.routing ?? {}),
                              affinity: { ...(m.routing?.affinity ?? {}), mode: nextMode },
                            },
                          })
                        }
                      }}
                    >
                      <option value="">None</option>
                      <option value="prefix_hash">prefix_hash</option>
                    </select>
                  )}
                </Field>
                <Field label="Affinity max prefix bytes (optional)">
                  {c => (
                    <input
                      {...c}
                      type="number"
                      min={1}
                      className={inputClass}
                      value={affinityBytes ?? ''}
                      onChange={e => {
                        const raw = e.target.value.trim()
                        if (!raw) {
                          if (!m.routing?.affinity) return
                          const nextAff = { ...m.routing.affinity }
                          delete nextAff.max_prefix_bytes
                          updateModel(i, { routing: { ...m.routing, affinity: nextAff } })
                        } else {
                          const parsed = Number(raw)
                          updateModel(i, {
                            routing: {
                              ...(m.routing ?? {}),
                              affinity: {
                                mode: m.routing?.affinity?.mode || 'prefix_hash',
                                ...(Number.isFinite(parsed) && parsed > 0 ? { max_prefix_bytes: parsed } : {}),
                              },
                            },
                          })
                        }
                      }}
                    />
                  )}
                </Field>
              </div>
              {surf && !why && <p className="text-xs text-muted sm:col-span-4">Reachable through: {wiresForProtocol(surf.spec.surface.protocol).map(w => w.label).join(', ')}.</p>}
              {why && <FieldError className="sm:col-span-4" message={`Surface ${m.surface_ref} is unavailable for access points: ${why}. Choose another surface.`} />}
              {hasBackends(m) && <p className="text-xs text-muted sm:col-span-4">Saved routing and backend settings are preserved. Change backends through the CLI or API; the client-facing model name can be edited here.</p>}
              <FieldError className="sm:col-span-4" message={rowMsg('models', i)} />
            </div>
          )
        })}
        <Button onClick={() => patch({ models: [...d.models, { name: '', surface_ref: '', native_model: '' }] })}>Add model</Button>
      </FormGroup>

      <FormGroup title="Tools" errorId={`${uid}-tools-err`} error={wholeSectionMsg('tools')}
        hint="Expose saved tool connections (managed execution connections only). Expose patterns narrow the tools: names or prefixes ending in *, one per line. Empty exposes every tool the connection itself permits.">
        {connections.isLoading && <Loading label="Loading tool connections" />}
        {connections.error && <Notice tone="denied" role="alert">Could not load tool connections: {(connections.error as Error).message}</Notice>}
        {d.tools.map((t, i) => {
          const taken = new Set(d.tools.filter((_, j) => j !== i).map(x => x.connection_ref))
          return (
            <div key={i} role="group" aria-label={`Tool ${i + 1}`} className="grid items-end gap-3 sm:grid-cols-4">
              <Field label="Tool connection">
                {c => (
                  <select {...c} aria-invalid={!!rowMsg('tools', i, 'connection_ref') || undefined} value={t.connection_ref} onChange={e => updateTool(i, { connection_ref: e.target.value })} className={selectClass}>
                    <option value="">Choose a connection…</option>
                    {managedConnections.filter(c => !taken.has(c.id)).map(c => <option key={c.id} value={c.id}>{c.id}</option>)}
                    {t.connection_ref && !managedConnections.some(c => c.id === t.connection_ref) && <option value={t.connection_ref}>{t.connection_ref} (not found)</option>}
                  </select>
                )}
              </Field>
              <Field label="Expose patterns (optional)" className="sm:col-span-2">
                {c => <textarea {...c} rows={2} value={t.expose} onChange={e => updateTool(i, { expose: e.target.value })} placeholder="search*" className={textareaClass} />}
              </Field>
              <div><Button aria-label={`Remove tool ${i + 1}`} onClick={() => patch({ tools: d.tools.filter((_, j) => j !== i) })}>Remove</Button></div>
              <FieldError className="sm:col-span-4" message={rowMsg('tools', i)} />
            </div>
          )
        })}
        <Button onClick={() => patch({ tools: [...d.tools, { connection_ref: '', expose: '' }] })}>Add tool connection</Button>
      </FormGroup>

      <FormGroup title="Skills" errorId={`${uid}-skills-err`} error={sectionMsg('skills')} hint="Deployed skill servers. Each must carry the aiplex.tenant label for this tenant.">
        <CheckList legend="Skill instances" selected={d.skills} onChange={s => patch({ skills: s })} loading={skillInstances.isLoading} error={skillInstances.error}
          options={(skillInstances.data ?? []).map(i => ({ id: i.id, label: i.display_name && i.display_name !== i.id ? `${i.display_name} (${i.id})` : i.id }))}
          empty="No skill instances are deployed." />
      </FormGroup>

      <FormGroup title="Quality of service" errorId={`${uid}-qos-err`}
        error={sectionMsg('qos')}
        hint="A QoS block is rendered into a QuotaPlex policy fragment for review. With a QoS block, requests are rejected until a matching quota binding is active.">
        <label className="flex items-center gap-2 text-sm text-fg"><input type="checkbox" className={checkboxClass} checked={d.qosOn} onChange={e => patch({ qosOn: e.target.checked })} /> Set a QoS class for this access point</label>
        {d.qosOn && (
          <div className="grid gap-4 sm:grid-cols-2">
            <Field label="Class" error={d.qosClass && !CLASS_PATTERN.test(d.qosClass) ? 'Lower-case letters, digits and hyphens, starting with a letter.' : undefined}>
              {c => <input {...c} value={d.qosClass} required aria-required="true" onChange={e => patch({ qosClass: e.target.value })} placeholder="interactive" className={`${inputClass} font-mono`} />}
            </Field>
            <Field label="Weight (1-1000)">
              {c => <input {...c} type="number" min={1} max={1000} value={d.qosWeight} onChange={e => patch({ qosWeight: e.target.value })} className={inputClass} />}
            </Field>
            <Field label="Limit scope" hint="Applies to the rate and concurrency limits.">
              {c => (
                <select {...c} value={d.qosScope} onChange={e => patch({ qosScope: e.target.value as '' | QoSScope })} className={selectClass}>
                  <option value="">Server default</option>
                  <option value="principal">Per caller: each principal gets the full limits</option>
                  <option value="access_point">Shared pool: every caller draws from one set of limits</option>
                </select>
              )}
            </Field>
            <Field label="Requests per minute">
              {c => <input {...c} type="number" min={1} value={d.rpm} onChange={e => patch({ rpm: e.target.value })} className={inputClass} />}
            </Field>
            <Field label="Tokens per minute">
              {c => <input {...c} type="number" min={1} value={d.tpm} onChange={e => patch({ tpm: e.target.value })} className={inputClass} />}
            </Field>
            <Field label="Concurrency">
              {c => <input {...c} type="number" min={1} value={d.concurrency} onChange={e => patch({ concurrency: e.target.value })} className={inputClass} />}
            </Field>
            <Field label="Budget references (one per line)" hint="IDs of budgets in the tenant's quota policy; the server checks they exist.">
              {c => <textarea {...c} rows={2} value={d.budgets} onChange={e => patch({ budgets: e.target.value })} className={textareaClass} />}
            </Field>
          </div>
        )}
      </FormGroup>

      {formLevel && <Notice tone="denied" role="alert">{formLevel}</Notice>}
      <div className="flex flex-wrap items-center gap-3">
        <Button type="submit" variant="primary" disabled={!canSave} aria-describedby={blockerText ? blockerId : undefined}>{saving ? 'Saving…' : editing ? 'Save changes' : 'Create access point'}</Button>
        <Button onClick={onCancel}>Cancel</Button>
        {blockerText && <p id={blockerId} className="text-xs text-muted">{blockerText}</p>}
      </div>
    </form>
  )
}
