import { useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import type { Simulation, SimulationCandidate, SimulationRequest } from '@aiplex/sdk'
import { parseJSON } from '@aiplex/sdk/transport'
import { ACCESS_POINT_ID, type AccessPointModel } from '../api/accessPoints'
import { simulateAccessPoint } from '../api/simulation'
import { ErrorNotice } from './Forbidden'
import {
  Button, Code, CopyButton, Field, Notice, Panel, Section, StatusBadge, checkboxClass, selectClass, textareaClass,
} from './ui'

function examplePolicy(id: string, model: string) {
  return `{
  "id": "preview-model-block",
  "scope": { "kind": "access_point", "id": ${JSON.stringify(id)} },
  "mode": "enforce", "planes": ["model"], "default_effect": "allow",
  "rules": [{
    "id": "block-model", "effect": "deny", "subjects": { "any": true },
    "targets": { "models": [${JSON.stringify(model)}] }
  }]
}`
}

const tone = (decision: string) => decision === 'eligible' ? 'ok' : decision === 'blocked' ? 'denied' : 'warning'

function Backend({ backend: b }: { backend: SimulationCandidate }) {
  const price = b.price_known ? `${b.price_currency} ${b.price_amount}` : 'unknown'
  const budgets = b.budget_known ? b.budget_ids.join(', ') || 'none matched' : 'unknown'
  return (
    <li className="space-y-1.5 py-3 first:pt-0 last:pb-0">
      <div className="flex flex-wrap items-center gap-2">
        <StatusBadge status={b.decision} tone={tone(b.decision)} />
        <Code>{b.surface_ref}/{b.native_model}</Code>
        {b.operation && <span className="text-xs text-muted">{b.operation}</span>}
      </div>
      <p>{b.explanation}</p>
      {b.code && <p>A call gets the error code <Code>{b.code}</Code>.</p>}
      {b.policy_id && <p>Policy <Code>{b.policy_id}</Code>{b.rule_id && <> · Rule <Code>{b.rule_id}</Code></>}</p>}
      <p className="text-xs text-muted">Breaker {b.breaker || 'unknown'} · Comparison price {price} · Budgets {budgets}</p>
    </li>
  )
}

function Result({ label, result, shared }: { label: string; result: Simulation; shared: string[] }) {
  return (
    <Panel className="min-w-0 space-y-3 break-words">
      <Section level={3} title={<>{label} <StatusBadge status={result.outcome} tone={tone(result.outcome)} /></>}
        description={result.strategy ? `Routing strategy · ${result.strategy}` : undefined}>
        {result.candidates.length > 0 && (
          <ul className="divide-y divide-line">
            {result.candidates.map((backend, i) => <Backend key={i} backend={backend} />)}
          </ul>
        )}
        {result.notes.filter(note => !shared.includes(note)).map(note => <p key={note} className="text-xs text-muted">{note}</p>)}
      </Section>
    </Panel>
  )
}

// Only suggest the stronger CI assertion when every backend reports one
// identical, shell-safe denial. A blocked access point may have no backends.
function expectedRule(result: Simulation) {
  const first = result.candidates[0]
  const valid = /^[a-z0-9][a-z0-9._-]{0,63}$/
  if (result.outcome !== 'blocked' || !valid.test(first?.policy_id ?? '') || !valid.test(first?.rule_id ?? '')) return ''
  return result.candidates.every(b => b.policy_id === first.policy_id && b.rule_id === first.rule_id)
    ? ` --expect-rule ${first.policy_id}/${first.rule_id}` : ''
}

function Results({ current, proposed }: { current: Simulation; proposed?: Simulation }) {
  const result = proposed ?? current
  const shared = current.notes.filter(note => proposed?.notes.includes(note))
  // Only emit a copyable shell command for canonical, literal arguments.
  const canCopy = ACCESS_POINT_ID.test(result.access_point_id) && /^[A-Za-z0-9._@][A-Za-z0-9._@:/-]*$/.test(result.model)
  const command = `aiplex access-points simulate ${result.access_point_id} --model ${result.model}${proposed ? ' --candidate draft.json' : ''} --expect ${result.outcome}${expectedRule(result)}`
  return (
    <div className="space-y-3">
      <div role="status" aria-label="Dry run result">
        <Notice tone={tone(result.outcome)}>
          <strong>{proposed ? `Current policy · ${current.outcome}. With draft · ${proposed.outcome}.` : `Current policy · ${current.outcome}.`}</strong>{' '}
          {result.outcome === 'eligible' ? 'Live requests still need quota and a working provider.'
            : result.outcome === 'blocked' ? 'Review the blocking checks below.'
              : 'AIPlex could not establish eligibility. Resolve the unknown checks before relying on this route.'}
        </Notice>
      </div>
      <div className={proposed ? 'grid gap-3 lg:grid-cols-2' : ''}>
        <Result label="Current policy" result={current} shared={shared} />
        {proposed && <Result label="With draft" result={proposed} shared={shared} />}
      </div>
      {shared.length > 0 && <p className="text-xs text-muted">{shared.join(' ')}</p>}
      {canCopy && (
        <div className="space-y-1.5">
          <p className="text-xs text-muted">Repeat this check as the same admin.{proposed && ' Save the draft as draft.json first.'}</p>
          <Code copyText={command} copyLabel="simulation command">{command}</Code>
        </div>
      )}
    </div>
  )
}

export default function ModelSimulation({ id, models, revision }: { id: string; models: AccessPointModel[]; revision: number }) {
  const [choice, setModel] = useState(models[0].name)
  const model = models.some(m => m.name === choice) ? choice : models[0].name
  const [compare, setCompare] = useState(false)
  const [edited, setEdited] = useState<string>()
  const draft = edited ?? examplePolicy(id, model)
  const [invalid, setInvalid] = useState('')
  const check = useMutation({
    // A background refresh can change the access point mid-edit. Retain the draft
    // but drop all decisions for the previous revision.
    mutationKey: ['ap-simulation', id, revision], gcTime: 0, retry: false,
    mutationFn: async (request: SimulationRequest) => {
      const [current, proposed] = await Promise.all([
        simulateAccessPoint(id, { model: request.model }),
        request.candidate ? simulateAccessPoint(id, request) : undefined,
      ])
      return { current, proposed }
    },
  })

  // Detach from pending checks on edit. A late response must never describe a different request.
  function reset() {
    check.reset()
    setInvalid('')
  }

  function run() {
    const request: SimulationRequest = { model }
    if (compare) {
      try {
        const value = parseJSON(draft, 'safe-integer')
        if (!value || typeof value !== 'object' || Array.isArray(value)) throw new TypeError()
        request.candidate = value as SimulationRequest['candidate']
      } catch {
        setInvalid('Enter one JSON policy object with unique keys and whole numbers.')
        return
      }
    }
    check.mutate(request)
  }

  return (
    <Section title="Model simulation" description="Preview routes for your signed-in identity without calling a provider, reserving quota or saving a policy.">
      <form className="space-y-3" onSubmit={e => { e.preventDefault(); run() }}>
        <div className="flex flex-wrap items-end gap-3">
          <Field label="Model to simulate" className="min-w-0 flex-auto sm:max-w-sm">
            {control => (
              <select {...control} className={selectClass} value={model} onChange={e => { reset(); setModel(e.target.value) }}>
                {models.map(m => <option key={m.name} value={m.name}>{m.name}</option>)}
              </select>
            )}
          </Field>
          <label className="flex min-h-9 items-center gap-2">
            <input type="checkbox" className={checkboxClass} checked={compare} onChange={e => { reset(); setCompare(e.target.checked) }} />
            Compare a draft policy
          </label>
        </div>
        {compare && (
          <div className="space-y-2">
            <Field label="Draft policy JSON" hint="This draft replaces a policy with the same ID for this check only. Each comparison uses two independent reads." error={invalid}>
              {control => <textarea {...control} className={textareaClass} rows={9} value={draft} spellCheck={false} onChange={e => { reset(); setEdited(e.target.value) }} />}
            </Field>
            <div className="flex flex-wrap items-center gap-3">
              <CopyButton text={draft} label="draft policy" />
              {edited === undefined
                ? <p className="text-xs text-muted">The example denies the selected model. Edit it or paste your policy.</p>
                : <p className="text-xs text-muted">Check that the draft targets match the model you selected.</p>}
            </div>
          </div>
        )}
        <Button variant="primary" type="submit" disabled={check.isPending}>{check.isPending ? 'Simulating…' : compare ? 'Compare policies' : 'Simulate request'}</Button>
      </form>
      {check.isError && <ErrorNotice need="admin" what="the model simulation" error={check.error} />}
      {check.data && <Results {...check.data} />}
    </Section>
  )
}
