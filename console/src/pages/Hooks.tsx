import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { OPERATOR_REASON, useAccess } from '../hooks/useAccess'
import { describeApiError } from '../api/errors'
import { errorStatus, isRevisionConflict, isRevisionRequired } from '../api/roleBindings'
import {
  deleteHookPolicy, listHookPolicies, putHookPolicy, testHookPolicy, validationMessage,
  type HookPhase, type HookPlane, type HookPolicyRecord, type HookResult, type HookTestResult,
} from '../api/hooks'
import { RevisionConflictNotice } from '../components/RevisionConflictNotice'
import {
  Button, Code, CodeBlock, ConfirmAction, EmptyState, Field, LoadError, Loading, Notice, Page, PageHeader, Panel,
  Section, Table, Td, Th, selectClass, textareaClass,
  ReloadButton,
} from '../components/ui'

const msg = (e: unknown) => describeApiError(e).summary

const DESCRIPTION = 'Hooks that redact, limit or inspect the traffic of a tenant, access point, model surface or tool connection.'
const STARTER = JSON.stringify({
  id: 'pii-guard', description: 'Mask email addresses.', scope: { kind: 'tenant' },
  hooks: [{ id: 'redact', type: 'redact', phases: ['request'], redact: { rules: [{ id: 'email', builtin: 'email', action: 'mask' }] } }],
}, null, 2)

// The stored spec is the policy document. Any part of it may be absent, and a null list is a missing list.
const obj = (v: unknown): Record<string, unknown> | null => (v && typeof v === 'object' && !Array.isArray(v) ? (v as Record<string, unknown>) : null)
const str = (v: unknown): string | undefined => (typeof v === 'string' && v !== '' ? v : undefined)
function scopeLabel(spec: unknown): string {
  const scope = obj(obj(spec)?.scope)
  const kind = str(scope?.kind)
  if (!kind) return 'unknown'
  const id = str(scope?.id)
  return id ? `${kind}:${id}` : kind
}
// A policy without a mode enforces. A mode that cannot be read is unknown, never assumed to enforce.
function modeLabel(spec: unknown): string {
  const doc = obj(spec)
  if (!doc) return 'unknown'
  if (doc.mode === undefined || doc.mode === '') return 'enforce'
  return str(doc.mode) ?? 'unknown'
}
function hookSummaries(spec: unknown): { key: string; text: string }[] | null {
  const hooks = obj(spec)?.hooks
  if (!Array.isArray(hooks)) return null
  return hooks.map((h, i) => {
    const hook = obj(h)
    const phases = Array.isArray(hook?.phases) ? hook.phases.filter((p): p is string => typeof p === 'string').join('+') : ''
    return { key: `${i}`, text: `${str(hook?.id) ?? 'unknown'} (${str(hook?.type) ?? 'unknown'}: ${phases || 'unknown'})` }
  })
}

type Editor = { mode: 'create' } | { mode: 'edit'; record: HookPolicyRecord }

/** Request-hook policies: list, edit as a JSON document, delete, and dry-run. Operators only, as on the server. */
export default function Hooks() {
  const access = useAccess()
  const cache = useQueryClient()
  const [editor, setEditor] = useState<Editor | null>(null)
  const [dryId, setDryId] = useState<string | null>(null)
  const policies = useQuery({ queryKey: ['hook-policies'], queryFn: listHookPolicies, enabled: access.isOperator })
  if (!access.isOperator) {
    return (
      <Page>
        <PageHeader title="Hooks" description={DESCRIPTION} />
        <p role="status" className="text-sm text-muted">{OPERATOR_REASON} Hook policies are visible to operators only.</p>
      </Page>
    )
  }
  const refresh = () => cache.invalidateQueries({ queryKey: ['hook-policies'] })
  const rows = policies.data
  const loadFailed = policies.isError
  const dryTarget = dryId !== null && rows?.some((p) => p.id === dryId) ? dryId : null
  return (
    <Page>
      <PageHeader
        title="Hooks"
        description={DESCRIPTION}
        actions={<>
          <Button
            variant="primary"
            disabled={!!editor}
            disabledReason={editor ? 'Save or cancel the open editor first.' : undefined}
            onClick={() => setEditor({ mode: 'create' })}
          >
            Add hook policy
          </Button>
          <ReloadButton onClick={() => void policies.refetch()} fetching={policies.isFetching} />
        </>}
      />

      {editor && <PolicyEditor key={editor.mode === 'edit' ? `${editor.record.id}@${editor.record.revision ?? '?'}` : 'create'} editor={editor}
        onClose={() => setEditor(null)} onSaved={() => { setEditor(null); void refresh() }} onReload={() => { setEditor(null); void policies.refetch() }} />}

      <Section title="Limits">
        <ul className="list-disc space-y-1 pl-5 text-sm text-muted">
          <li>Scopes add hooks and never remove them: a narrower policy (access point, model surface, tool connection) runs after the tenant policy and cannot turn it off.</li>
          <li>Streaming: when a response hook applies and the request streams, the policy&apos;s <Code>streaming</Code> setting decides. <Code>deny</Code> (the default) refuses the request before it is sent, with a message asking for a non-streaming request. <Code>buffer</Code> reads the whole response (up to 8 MiB) before re-emitting it, so time to first token becomes the time to the whole response, and only OpenAI Chat, Anthropic Messages, OpenAI Responses and Gemini streams are accepted: any other streamed format is refused. <Code>passthrough_uninspected</Code> relays the stream unchanged and uninspected. <Code>incremental</Code> forwards the stream as it arrives and holds back the newest <Code>hold_back_bytes</Code> of text (default 1024, 256 to 8192) while deny hooks check it; only local hooks that can deny are allowed, and a refusal after part of the answer reached the caller is recorded as <Code>partial_delivery</Code>, not withheld. It is a bound, not a proof: a match longer than <Code>hold_back_bytes</Code> can reach the caller.</li>
          <li>Shadow mode: a policy with <Code>mode: shadow</Code> runs beside enforcing policies, records what it would decide and never changes a request or response, and Fleet refuses a rollout that names one.</li>
          <li>Hook decisions are not part of QuotaPlex replay: a retried request with the same idempotency key runs the hooks again.</li>
          <li>Redaction is pattern matching, not a guarantee that personal data or secrets are removed.</li>
        </ul>
      </Section>

      <Section title="Policies">
        {policies.isPending && <Loading label="Loading hook policies" />}
        {loadFailed && !rows && <LoadError what="hook policies" error={policies.error} onRetry={() => void policies.refetch()} />}
        {loadFailed && rows && <Notice tone="denied" role="alert">
          Could not refresh hook policies: {msg(policies.error)}. The rows below were read earlier and may be out of date.{' '}
          <Button variant="link" onClick={() => void policies.refetch()}>Retry</Button>
        </Notice>}
        {rows && rows.length === 0 && !loadFailed && <EmptyState>No hook policies. No traffic is inspected by hooks until one is added.</EmptyState>}
        {rows && rows.length > 0 && (
          <Table caption={loadFailed ? 'Hook policies (possibly out of date)' : 'Hook policies'}>
            <thead>
              <tr>
                <Th>ID</Th>
                <Th>Scope</Th>
                <Th>Mode</Th>
                <Th>Hooks</Th>
                <Th align="right">Revision</Th>
                <Th><span className="sr-only">Actions</span></Th>
              </tr>
            </thead>
            <tbody>{rows.map((p) => <Row key={p.id} record={p} stale={loadFailed} editing={editor?.mode === 'edit' && editor.record.id === p.id}
              onEdit={() => setEditor({ mode: 'edit', record: p })} onTest={() => setDryId(p.id)} onChanged={() => void refresh()} onReload={() => void policies.refetch()} />)}</tbody>
          </Table>
        )}
      </Section>

      {rows && rows.length > 0 && (
        <Section title="Dry run" description="The sample is sent only to this policy's test route and the server does not store or log it. The Console keeps it in memory only, and clears it when you leave this screen or choose another policy. An http hook sends the sample to its sidecar.">
          <Field label="Policy">
            {(control) => (
              <select {...control} className={selectClass} value={dryTarget ?? ''} onChange={(e) => setDryId(e.target.value || null)}>
                <option value="">Choose a policy…</option>
                {rows.map((p) => <option key={p.id} value={p.id}>{p.id}</option>)}
              </select>
            )}
          </Field>
          {dryTarget ? <DryRun key={dryTarget} id={dryTarget} /> : <p className="text-sm text-muted">Choose a policy to try it on a sample.</p>}
        </Section>
      )}
    </Page>
  )
}

function Row({ record: p, stale, editing, onEdit, onTest, onChanged, onReload }: { record: HookPolicyRecord; stale: boolean; editing: boolean; onEdit: () => void; onTest: () => void; onChanged: () => void; onReload: () => void }) {
  const [confirming, setConfirming] = useState(false)
  const known = typeof p.revision === 'number'
  const remove = useMutation({
    mutationFn: () => deleteHookPolicy(p.id, p.revision as number),
    onSuccess: () => { setConfirming(false); onChanged() },
  })
  const conflict = remove.isError && (isRevisionConflict(remove.error) || isRevisionRequired(remove.error) || errorStatus(remove.error) === 404)
  const why = known ? undefined : 'The revision is unknown, so a change cannot be checked against it. Reload first.'
  const staleWhy = stale ? 'Reload first: the list may be out of date.' : undefined
  const editWhy = !known ? why : stale ? staleWhy : editing ? 'This policy is open in the editor.' : undefined
  const deleteWhy = !known ? why : stale ? staleWhy : confirming ? 'Confirm or cancel the delete first.' : undefined
  const hooks = hookSummaries(p.spec)
  return <>
    <tr className="align-top">
      <Td mono wrap>{p.id}</Td>
      <Td mono wrap>{scopeLabel(p.spec)}</Td>
      <Td>{modeLabel(p.spec)}</Td>
      <Td>{hooks === null ? 'unknown' : hooks.length === 0 ? 'none' : <ul className="space-y-0.5">{hooks.map((h) => <li key={h.key}>{h.text}</li>)}</ul>}</Td>
      <Td numeric>{known ? p.revision : 'unknown'}</Td>
      <Td className="whitespace-nowrap">
        <div className="flex gap-2">
          <Button size="sm" variant="secondary" aria-label={`Test ${p.id}`} onClick={onTest}>Test</Button>
          <Button size="sm" variant="secondary" aria-label={`Edit ${p.id}`} disabled={!!editWhy} disabledReason={editWhy} onClick={onEdit}>Edit</Button>
          <Button size="sm" variant="danger" aria-label={`Delete ${p.id}`} disabled={!!deleteWhy} disabledReason={deleteWhy}
            onClick={() => { remove.reset(); setConfirming(true) }}>Delete</Button>
        </div>
      </Td>
    </tr>
    {confirming && !conflict && (
      <ConfirmAction
        colSpan={6}
        message={<>Delete hook policy <strong>{p.id}</strong>? Traffic it covers is no longer inspected by its hooks.</>}
        pending={remove.isPending}
        pendingLabel="Deleting…"
        error={remove.isError ? `Could not delete: ${msg(remove.error)}` : undefined}
        onConfirm={() => remove.mutate()}
        onCancel={() => { setConfirming(false); remove.reset() }}
      />
    )}
    {conflict && <tr>
      <Td colSpan={6}>
        {errorStatus(remove.error) === 404 ? (
          <Notice tone="denied" role="alert">
            <p>This hook policy no longer exists. Nothing was deleted.</p>
            <div className="mt-2"><Button size="sm" variant="secondary" onClick={() => { setConfirming(false); remove.reset(); onReload() }}>Reload latest version</Button></div>
          </Notice>
        ) : (
          <RevisionConflictNotice error={remove.error} onReload={() => { setConfirming(false); remove.reset(); onReload() }} resource={`hook policy ${p.id}`} />
        )}
      </Td>
    </tr>}
  </>
}

/** Parse the document locally only to learn its id; the text itself is what is sent, so the server sees every field. */
const YAML_HINT = 'To apply a YAML file, use aiplex hooks policies set -f FILE.'
function documentId(text: string): { id: string } | { problem: string } {
  let parsed: unknown
  // The parser's own message can quote the text, so it is never shown.
  try { parsed = JSON.parse(text) } catch {
    const first = text.split('\n').find((l) => l.trim() !== '') ?? ''
    const yaml = /^\s*[A-Za-z_][\w-]*\s*:(\s|$)/.test(first)
    return { problem: `${yaml ? 'This looks like YAML, but the' : 'This is not valid JSON. The'} Console editor takes JSON only. ${YAML_HINT}` }
  }
  const id = str(obj(parsed)?.id)
  return id ? { id } : { problem: 'The document must be a JSON object with a string "id".' }
}

function PolicyEditor({ editor, onClose, onSaved, onReload }: { editor: Editor; onClose: () => void; onSaved: () => void; onReload: () => void }) {
  const record = editor.mode === 'edit' ? editor.record : null
  const [text, setText] = useState(record ? (record.spec === undefined ? '' : JSON.stringify(record.spec, null, 2)) : STARTER)
  const [local, setLocal] = useState<string | null>(null)
  const [conflict, setConflict] = useState(false)
  const save = useMutation({
    mutationFn: (v: { id: string; revision: number }) => putHookPolicy(v.id, v.revision, text),
    onSuccess: onSaved,
    // For a create the server answers 409 REVISION_CONFLICT when the id exists (store.go Put, expected 0 against a live record).
    // That is not a stale edit: the text stays editable so the id can be changed.
    onError: (e) => { setConflict(record !== null && (isRevisionConflict(e) || isRevisionRequired(e) || errorStatus(e) === 404)) },
  })
  const known = record === null || typeof record.revision === 'number'
  const locked = save.isPending || conflict
  const saveWhy = !known ? 'The revision is unknown. Reload first.'
    : conflict ? 'Reload the latest version first.'
    : text.trim() === '' ? 'Write the policy document first.'
    : undefined
  const submit = () => {
    setConflict(false); save.reset()
    const doc = documentId(text)
    if ('problem' in doc) { setLocal(doc.problem); return }
    if (record && doc.id !== record.id) { setLocal(`The document id "${doc.id}" differs from the policy being edited ("${record.id}"). Change it back, or add a new policy instead.`); return }
    setLocal(null)
    save.mutate({ id: doc.id, revision: record ? (record.revision as number) : 0 })
  }
  const exists = save.isError && record === null && isRevisionConflict(save.error)
  const refused = save.isError && !conflict && !exists && errorStatus(save.error) === 400
  return (
    <Section title={record ? `Edit hook policy ${record.id}` : 'New hook policy'}>
      <Panel className="space-y-4">
        {record && record.spec === undefined && <Notice tone="denied" role="alert">The stored document is unknown. Write the complete policy below; nothing is kept implicitly.</Notice>}
        <div className="grid grid-cols-1 gap-6 lg:grid-cols-2">
          <Field label="Policy document (JSON)"
            hint={<>The same document <Code>aiplex hooks policies set -f</Code> takes, as JSON. That command also takes YAML. The server checks it when you save.</>}>
            {(control) => (
              <textarea {...control} className={textareaClass} rows={18} spellCheck={false} value={text} disabled={locked}
                onChange={(e) => { setText(e.target.value); setLocal(null); if (save.isError) save.reset() }} />
            )}
          </Field>
          <div aria-live="polite">
            <Section level={3} title="Server validation">
              {!local && !refused && !exists && !conflict && !(save.isError && !conflict && !refused && !exists) && <p className="text-sm text-muted">Nothing yet. The server&apos;s answer appears here when you save.</p>}
              {local && <Notice tone="denied" role="alert"><span className="block whitespace-pre-wrap break-words">{local}</span></Notice>}
              {refused && <Notice tone="denied" role="alert"><span className="block whitespace-pre-wrap break-words">{validationMessage(save.error)}</span></Notice>}
              {exists && <Notice tone="denied" role="alert">A hook policy with this id already exists. Nothing was saved. Change the id here, or edit the existing policy from the list.</Notice>}
              {save.isError && !conflict && !refused && !exists && <Notice tone="denied" role="alert">Could not save: {msg(save.error)}</Notice>}
              {conflict && (errorStatus(save.error) === 404 ? (
                <Notice tone="denied" role="alert">
                  <p>This hook policy no longer exists. Nothing was saved.</p>
                  <div className="mt-2"><Button size="sm" variant="secondary" onClick={onReload}>Reload latest version</Button></div>
                </Notice>
              ) : (
                <RevisionConflictNotice error={save.error} onReload={onReload} resource={record ? `hook policy ${record.id}` : undefined} />
              ))}
            </Section>
          </div>
        </div>
        <div className="flex gap-2">
          <Button variant="primary" disabled={!!saveWhy || save.isPending} disabledReason={saveWhy}
            onClick={submit}>{save.isPending ? 'Saving…' : record ? 'Save changes' : 'Create hook policy'}</Button>
          <Button variant="secondary" disabled={save.isPending} onClick={onClose}>Cancel</Button>
        </div>
      </Panel>
    </Section>
  )
}

const count = (n: number | undefined) => (typeof n === 'number' ? String(n) : 'unknown')
const hookName = (r: HookResult) => r.id || 'unknown hook'
/**
 * The sample can be a real prompt or a secret someone is testing redaction on. It lives in this
 * component's state and in the mutation's own state, nowhere else: not storage, not the URL, not
 * the query cache, not the log. Both are cleared when the component unmounts, which happens on
 * leaving the screen and, because the parent keys it by policy id, on choosing another policy.
 */
function DryRun({ id }: { id: string }) {
  const [text, setText] = useState('')
  const [phase, setPhase] = useState<HookPhase>('request')
  const [plane, setPlane] = useState<HookPlane>('llmplex')
  // gcTime 0: the mutation (and the sample in its variables) is dropped as soon as nothing observes it.
  const test = useMutation({ mutationFn: (v: { texts: string[]; phase: HookPhase; plane: HookPlane }) => testHookPolicy(id, v), gcTime: 0 })
  const { reset } = test
  useEffect(() => () => reset(), [reset])
  const result: HookTestResult | undefined = test.data
  return (
    <div className="space-y-4">
      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
        <Field label="Phase">
          {(control) => (
            <select {...control} className={selectClass} value={phase} onChange={(e) => { setPhase(e.target.value as HookPhase); reset() }}>
              <option value="request">request</option>
              <option value="response">response</option>
            </select>
          )}
        </Field>
        <Field label="Plane" hint="The plane is passed to http sidecar hooks; the test route accepts exactly these two values whether or not the module is enabled.">
          {(control) => (
            <select {...control} className={selectClass} value={plane} onChange={(e) => { setPlane(e.target.value as HookPlane); reset() }}>
              <option value="llmplex">llmplex</option>
              <option value="mcplex">mcplex</option>
            </select>
          )}
        </Field>
      </div>
      <Field label="Sample text">
        {(control) => (
          <textarea {...control} className={textareaClass} rows={5} spellCheck={false} autoComplete="off" value={text}
            onChange={(e) => { setText(e.target.value); reset() }} />
        )}
      </Field>
      <Button variant="primary" disabled={test.isPending || text === ''} disabledReason={text === '' ? 'Write a sample first.' : undefined}
        onClick={() => test.mutate({ texts: [text], phase, plane })}>{test.isPending ? 'Running…' : 'Run test'}</Button>
      {test.isError && <Notice tone="denied" role="alert">Test failed: {msg(test.error)}</Notice>}
      {result && <Decision result={result} />}
    </div>
  )
}

function Decision({ result }: { result: HookTestResult }) {
  const decision = result.decision
  const hookResults = result.results ?? []
  const failedOpen = hookResults.filter((r) => r.fail_open_used)
  const outputs = result.texts ?? []
  const names = failedOpen.map(hookName).join(', ')
  return (
    <div role="status" aria-label="Dry run result">
      <Panel className="space-y-4 text-sm">
        <p className="text-muted">Policy {result.policy || 'unknown'}, phase {result.phase || 'unknown'}.</p>
        {decision === 'allow' && failedOpen.length === 0 && <p><strong>Allowed.</strong> The sample passed unchanged.</p>}
        {decision === 'allow' && failedOpen.length > 0 && <p><strong>Allowed only because a hook failed open: {names}.</strong> That hook could not decide, so its check did not apply to this sample. Do not treat this policy as working until it is fixed.</p>}
        {decision === 'transform' && <p><strong>Redacted.</strong> The policy changed the sample.</p>}
        {decision === 'deny' && <p><strong>Refused.</strong></p>}
        {decision !== 'allow' && decision !== 'transform' && decision !== 'deny' && <p><strong>Decision: {decision || 'unknown'}.</strong></p>}
        {decision !== 'allow' && failedOpen.length > 0 && <Notice tone="denied" role="alert">A hook failed open on this sample and its check did not apply: {names}.</Notice>}
        {decision === 'deny' && <p>Reason: {result.message || 'unknown'}{result.code ? ` (${result.code})` : ''}</p>}
        {decision !== 'deny' && (outputs.length > 0
          ? <Section level={3} title="Output text">{outputs.map((t, i) => <CodeBlock key={i}>{t}</CodeBlock>)}</Section>
          : <p>Output text: unknown</p>)}
        <Section level={3} title="Hooks that ran">
          {hookResults.length === 0 ? <p className="text-muted">None reported.</p> : (
            <Table>
              <thead>
                <tr>
                  <Th>Hook</Th><Th>Revision</Th><Th>Type</Th><Th>Phase</Th><Th>Decision</Th><Th align="right">Time</Th><Th>Rule matches</Th><Th>Note</Th>
                </tr>
              </thead>
              <tbody>
                {hookResults.map((r, i) => (
                  <tr key={i}>
                    <Td mono>{r.id || 'unknown'}</Td><Td>{r.policy_revision ?? 'unknown'}</Td>
                    <Td>{r.type || 'unknown'}</Td>
                    <Td>{r.phase || 'unknown'}</Td>
                    <Td>{r.decision || 'unknown'}</Td>
                    <Td numeric>{typeof r.duration_ms === 'number' ? `${r.duration_ms} ms` : 'unknown'}</Td>
                    <Td mono>{(r.rules ?? []).length === 0 ? 'none' : (r.rules ?? []).map((rule, j) => <span key={j} className="block">{rule.id}: {count(rule.count)}</span>)}</Td>
                    <Td muted>{r.fail_open_used ? 'Failed open: its decision was not applied.' : r.decision === 'error' ? 'This hook could not decide (error or timeout).' : r.decision === 'skipped' ? 'This hook did not run.' : ''}</Td>
                  </tr>
                ))}
              </tbody>
            </Table>
          )}
        </Section>
        <p>Parts not inspected: {count(result.uninspected_parts)}</p>
      </Panel>
    </div>
  )
}
