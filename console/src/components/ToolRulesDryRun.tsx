import { useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { errorCode, errorMessage, parseRulesInput, testToolRules, type RulesTestSample } from '../api/toolConnections'
import { notValidJson, splitList } from '../api/toolAuth'
import { Button, Code, Field, Notice, Panel, Section, Table, Td, Th, checkboxClass, inputClass, selectClass, textareaClass } from './ui'
const ANNOTATIONS = ['read_only', 'destructive', 'idempotent', 'open_world'] as const

/**
 * Dry run: the server evaluates the connection's rules (or candidate rules typed
 * here) against a sample call and says which rule matched. Nothing is stored and
 * nothing is evaluated in the browser. Operators only, as the route requires.
 */
export default function ToolRulesDryRun({ connectionId }: { connectionId: string }) {
  const [f, setFRaw] = useState({ tool: '', args: '', kind: '', principal: '', groups: '', groupsUnknown: false, agent: '', client: '', accessPoint: '', time: '', candidate: '' })
  const [ann, setAnnRaw] = useState<Record<string, string>>({})
  const [localError, setLocalError] = useState<string | null>(null)
  const run = useMutation({ mutationFn: (sample: RulesTestSample) => testToolRules(connectionId, sample) })
  // A result answers the input it was run with: any change to the input, or a new attempt, clears it.
  const setF: typeof setFRaw = (v) => { setFRaw(v); run.reset() }
  const setAnn: typeof setAnnRaw = (v) => { setAnnRaw(v); run.reset() }

  const submit = (event: React.FormEvent) => {
    event.preventDefault()
    setLocalError(null)
    run.reset()
    const sample: RulesTestSample = { tool: f.tool.trim(), subject: {} }
    if (!sample.tool) return setLocalError('A tool name is required')
    if (f.args.trim()) {
      try {
        const args: unknown = JSON.parse(f.args)
        if (!args || typeof args !== 'object' || Array.isArray(args)) return setLocalError('The sample arguments must be a JSON object')
        sample.args = args
      } catch { return setLocalError(`The sample arguments: ${notValidJson(f.args)}`) }
    }
    if (f.kind) sample.subject.kind = f.kind
    if (f.principal.trim()) sample.subject.principal = f.principal.trim()
    const groups = splitList(f.groups, /[\s,]+/)
    if (groups.length) sample.subject.groups = groups
    if (f.groupsUnknown) sample.subject.groups_known = false
    if (f.agent.trim()) sample.subject.agent = f.agent.trim()
    if (f.client.trim()) sample.subject.client = f.client.trim()
    if (f.accessPoint.trim()) sample.access_point = f.accessPoint.trim()
    const annotations: NonNullable<RulesTestSample['annotations']> = {}
    for (const name of ANNOTATIONS) if (ann[name] === 'true' || ann[name] === 'false') annotations[name] = ann[name] === 'true'
    if (Object.keys(annotations).length) sample.annotations = annotations
    if (f.time.trim()) sample.time = f.time.trim()
    if (f.candidate.trim()) {
      const parsed = parseRulesInput(f.candidate)
      if (!parsed.ok) return setLocalError(`Candidate rules: ${parsed.error}`)
      sample.rules = parsed.rules
    }
    run.mutate(sample)
  }

  const result = run.data
  const set = <K extends keyof typeof f>(key: K) => (e: { target: { value: string } }) => setF({ ...f, [key]: e.target.value })
  return (
    <form onSubmit={submit} aria-label="Rules dry run" noValidate className="border-t border-line pt-6">
      <Section
        level={3}
        title="Dry run"
        description="The gateway evaluates the rules against a sample call and shows which rule decided. Only rules are evaluated: the tool lists, the caller’s scope, read-only, quota and hooks are not part of it. Nothing is stored or recorded. Use sample values, not real data or credentials."
      >
        <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
          <Field label="Tool name">{(c) => <input {...c} className={inputClass} value={f.tool} onChange={set('tool')} autoComplete="off" spellCheck={false} />}</Field>
          <Field label="Caller kind">
            {(c) => (
              <select {...c} className={selectClass} value={f.kind} onChange={set('kind')}>
                <option value="">Not set</option><option value="user">user</option><option value="agent">agent</option><option value="client">client</option>
              </select>
            )}
          </Field>
        </div>
        <Field label="Sample arguments (JSON object)">{(c) => <textarea {...c} className={textareaClass} rows={3} value={f.args} onChange={set('args')} spellCheck={false} />}</Field>
        <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
          <Field label="Caller principal">{(c) => <input {...c} className={inputClass} value={f.principal} onChange={set('principal')} autoComplete="off" />}</Field>
          <Field label="Caller groups (comma separated)">
            {(c) => <input {...c} className={inputClass} value={f.groups} onChange={set('groups')} autoComplete="off" />}
          </Field>
          <Field label="Caller agent">{(c) => <input {...c} className={inputClass} value={f.agent} onChange={set('agent')} autoComplete="off" />}</Field>
          <Field label="Caller client">{(c) => <input {...c} className={inputClass} value={f.client} onChange={set('client')} autoComplete="off" />}</Field>
          <Field label="Access point (optional)">{(c) => <input {...c} className={inputClass} value={f.accessPoint} onChange={set('accessPoint')} autoComplete="off" />}</Field>
          <Field label="request.time (RFC 3339, default now)">{(c) => <input {...c} className={inputClass} value={f.time} onChange={set('time')} autoComplete="off" placeholder="2026-11-10T12:00:00Z" />}</Field>
        </div>
        <label className="flex items-center gap-2 text-sm text-fg"><input type="checkbox" className={checkboxClass} checked={f.groupsUnknown} onChange={(e) => setF({ ...f, groupsUnknown: e.target.checked })} /> Group membership unknown</label>
        <fieldset className="grid grid-cols-2 gap-4 sm:grid-cols-4">
          <legend className="mb-1.5 text-sm font-medium text-fg">Simulated tool annotations</legend>
          {ANNOTATIONS.map((name) => (
            <Field key={name} label={name}>
              {(c) => (
                <select {...c} className={selectClass} value={ann[name] ?? ''} onChange={(e) => setAnn({ ...ann, [name]: e.target.value })}>
                  <option value="">Not set (use observed)</option><option value="true">true</option><option value="false">false</option>
                </select>
              )}
            </Field>
          ))}
        </fieldset>
        <Field label="Candidate rules instead of the saved ones (optional JSON)" hint="Try rules before saving them. They replace the saved rules for this test only.">
          {(c) => <textarea {...c} className={textareaClass} rows={4} value={f.candidate} onChange={set('candidate')} spellCheck={false} />}
        </Field>
        {localError && <p role="alert" className="text-xs text-status-denied-fg">{localError}</p>}
        <div><Button type="submit" disabled={run.isPending}>{run.isPending ? 'Testing…' : 'Run dry run'}</Button></div>
        {run.isError && (
          <Notice tone="denied" role="alert" className="space-y-1">
            <p className="font-medium">The dry run failed. The server said:</p>
            <pre className="whitespace-pre-wrap font-mono text-xs">{errorMessage(run.error)}</pre>
            {errorCode(run.error) && <p className="text-xs">Code: {errorCode(run.error)}</p>}
          </Notice>
        )}
        {result && (
          <Panel>
            <div aria-label="Dry run result" role="region" className="space-y-3 text-sm">
              <p>Decision: <strong>{result.decision}</strong>
                {result.error_class ? ` (${result.error_class}${result.rule ? `, rule ${result.rule}` : ''}${result.reason ? `, ${result.reason}` : ''})` : ''}</p>
              {!result.error_class && result.rule && <p>Decided by rule <Code>{result.rule}</Code></p>}
              {result.message && <p>Caller sees: {result.message}</p>}
              {result.list_hidden === true && <p>tools/list hides this tool for this caller.</p>}
              {typeof result.list_hidden !== 'boolean' && <p>Whether tools/list hides this tool: not reported.</p>}
              {!Array.isArray(result.trace) ? <p>Rule results: not reported.</p> : result.trace.length === 0 ? <p>No rules to evaluate.</p> : (
                <Table caption="Result of each rule">
                  <thead><tr><Th>Set</Th><Th>Rule</Th><Th>Effect</Th><Th>Result</Th><Th>Error</Th></tr></thead>
                  <tbody>
                    {result.trace.map((t, i) => (
                      <tr key={`${t.set}-${t.id}-${i}`}>
                        <Td>{t.set}</Td><Td mono>{t.id}</Td><Td>{t.effect}</Td>
                        <Td>{t.result}</Td><Td className="whitespace-pre-wrap">{t.error || '-'}</Td>
                      </tr>
                    ))}
                  </tbody>
                </Table>
              )}
              {result.note && <p className="text-xs text-muted">{result.note}</p>}
            </div>
          </Panel>
        )}
      </Section>
    </form>
  )
}
