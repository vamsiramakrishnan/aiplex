import { useEffect, useState, type FormEvent } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { OPERATOR_REASON, useAccess } from '../hooks/useAccess'
import { describeApiError } from '../api/errors'
import {
  deletePolicy, errorStatus, explainPolicy, isRevisionConflict, isRevisionRequired, listPolicies, projectPolicies, putPolicy,
  testPolicy, validationMessage,
  type AccessPolicyDecision, type AccessPolicyExplainRequest, type AccessPolicyGroupProjection,
  type AccessPolicyProjectRequest, type AccessPolicyRecord, type AccessPolicyStackDecision,
} from '../api/policies'
import { RevisionConflictNotice } from '../components/RevisionConflictNotice'
import {
  Badge, Button, Code, ConfirmAction, DescriptionList, EmptyState, Field, LoadError, Loading, Notice,
  Page, PageHeader, Panel, ReloadButton, Section, StatusBadge, Table, Td, Th,
  inputClass, selectClass, textareaClass,
} from '../components/ui'

type Plane = 'model' | 'tool' | 'skill' | 'agent' | 'memory'
type Editor = { mode: 'create' } | { mode: 'edit'; record: AccessPolicyRecord }
type DryRunResult =
  | { kind: 'stack'; data: AccessPolicyStackDecision }
  | { kind: 'single'; policyId: string; data: AccessPolicyDecision }

const msg = (e: unknown) => describeApiError(e).summary

const DESCRIPTION = 'Group and context rules governing which models, tools, skills and agents callers may reach.'
const STARTER = JSON.stringify({
  id: 'deny-interns-opus',
  description: 'Deny frontier Opus models for interns.',
  scope: { kind: 'tenant' },
  planes: ['model'],
  mode: 'enforce',
  default_effect: 'allow',
  rules: [{
    id: 'deny-opus',
    effect: 'deny',
    subjects: { groups: [{ id: 'interns' }] },
    targets: { models: ['claude-opus-*'] },
    message: 'Opus models require senior engineering approval.',
  }],
}, null, 2)

const obj = (v: unknown): Record<string, unknown> | null => (v && typeof v === 'object' && !Array.isArray(v) ? (v as Record<string, unknown>) : null)
const str = (v: unknown): string | undefined => (typeof v === 'string' && v !== '' ? v : undefined)

function scopeText(scope: unknown): string {
  const s = obj(scope)
  const kind = str(s?.kind)
  if (!kind) return 'unknown'
  const id = str(s?.id)
  return id ? `${kind}:${id}` : kind
}

function planesText(spec: unknown): string {
  const s = obj(spec)
  if (!s) return 'unknown'
  if (s.planes === undefined || s.planes === null) return 'all'
  if (!Array.isArray(s.planes)) return 'unknown'
  const items = s.planes.filter((p): p is string => typeof p === 'string' && p !== '')
  return items.length === 0 ? 'all' : items.join(', ')
}

function modeText(spec: unknown): string {
  const s = obj(spec)
  if (!s) return 'unknown'
  return str(s.mode) ?? 'unknown'
}

function defaultEffectText(spec: unknown): string {
  const s = obj(spec)
  if (!s) return 'unknown'
  return str(s.default_effect) ?? 'allow'
}

function rulesCountText(spec: unknown): string {
  const s = obj(spec)
  if (!s) return 'unknown'
  if (Array.isArray(s.rules)) return String(s.rules.length)
  if (s.rules === undefined || s.rules === null) return '0'
  return 'unknown'
}

/** Tenant access policies: inventory, JSON editor, stack explain dry run, and per-group model projection. */
export default function Policies() {
  const access = useAccess()
  const cache = useQueryClient()
  const [editor, setEditor] = useState<Editor | null>(null)
  const [dryId, setDryId] = useState<string>('')

  const policies = useQuery({ queryKey: ['access-policies'], queryFn: listPolicies, enabled: access.isOperator })

  if (!access.isOperator) {
    return (
      <Page>
        <PageHeader title="Access policies" description={DESCRIPTION} />
        <p role="status" className="text-sm text-muted">{OPERATOR_REASON} Access policies are visible to operators only.</p>
      </Page>
    )
  }

  const refresh = () => cache.invalidateQueries({ queryKey: ['access-policies'] })
  const rows = policies.data
  const loadFailed = policies.isError
  const dryTarget = dryId !== '' && rows?.some((p) => p.id === dryId) ? dryId : ''

  return (
    <Page>
      <PageHeader
        title="Access policies"
        description={DESCRIPTION}
        actions={
          <Button
            variant="primary"
            disabled={!!editor}
            disabledReason={editor ? 'Save or cancel the open editor first.' : undefined}
            onClick={() => setEditor({ mode: 'create' })}
          >
            Add access policy
          </Button>
        }
      />

      {editor && (
        <PolicyEditor
          key={editor.mode === 'edit' ? `${editor.record.id}@${String(editor.record.revision ?? '?')}` : 'create'}
          editor={editor}
          onClose={() => setEditor(null)}
          onSaved={() => { setEditor(null); void refresh() }}
          onReload={() => { setEditor(null); void policies.refetch() }}
        />
      )}

      <Section title="Limits">
        <ul className="list-disc space-y-1 pl-5 text-sm text-muted">
          <li>Scopes compose monotonically (<Code>tenant</Code> → <Code>access_point</Code> → <Code>model_surface</Code> / <Code>tool_connection</Code>): narrower policies add restrictions and never override broader denials.</li>
          <li>Policies in <Code>audit</Code> mode record matching rules in usage records (<Code>audit_policy_rules</Code>) without blocking execution.</li>
          <li>Group rules fail closed (<Code>503 ACCESS_POLICY_UNAVAILABLE</Code>) when the caller&apos;s verified group membership is unknown.</li>
        </ul>
      </Section>

      <Section
        title="Access policies"
        actions={<ReloadButton onClick={() => void policies.refetch()} fetching={policies.isFetching} />}
      >
        {policies.isPending && <Loading label="Loading access policies" />}
        {loadFailed && !rows && <LoadError what="access policies" error={policies.error} onRetry={() => void policies.refetch()} />}
        {loadFailed && rows && (
          <Notice tone="denied" role="alert">
            Could not refresh access policies: {msg(policies.error)}. The rows below were read earlier and may be out of date.{' '}
            <Button variant="link" onClick={() => void policies.refetch()}>Retry</Button>
          </Notice>
        )}
        {rows && rows.length === 0 && !loadFailed && (
          <EmptyState>No access policies. Requests across models, tools, skills and agents are not restricted by access policies until one is added.</EmptyState>
        )}
        {rows && rows.length > 0 && (
          <Table caption={loadFailed ? 'Access policies (possibly out of date)' : 'Access policies'}>
            <thead>
              <tr>
                <Th>ID</Th>
                <Th>Scope</Th>
                <Th>Planes</Th>
                <Th>Mode</Th>
                <Th>Default effect</Th>
                <Th align="right">Rules</Th>
                <Th align="right">Revision</Th>
                <Th><span className="sr-only">Actions</span></Th>
              </tr>
            </thead>
            <tbody>
              {rows.map((p) => (
                <Row
                  key={p.id}
                  record={p}
                  stale={loadFailed}
                  editing={editor?.mode === 'edit' && editor.record.id === p.id}
                  onEdit={() => setEditor({ mode: 'edit', record: p })}
                  onTest={() => setDryId(p.id)}
                  onChanged={() => void refresh()}
                  onReload={() => void policies.refetch()}
                />
              ))}
            </tbody>
          </Table>
        )}
      </Section>

      <DryRun policies={rows ?? []} selectedPolicyId={dryTarget} onSelectPolicy={setDryId} />

      <GroupProjectionPanel />
    </Page>
  )
}

function Row({
  record: p,
  stale,
  editing,
  onEdit,
  onTest,
  onChanged,
  onReload,
}: {
  record: AccessPolicyRecord
  stale: boolean
  editing: boolean
  onEdit: () => void
  onTest: () => void
  onChanged: () => void
  onReload: () => void
}) {
  const [confirming, setConfirming] = useState(false)
  const known = typeof p.revision === 'number' || typeof p.revision === 'bigint'
  const remove = useMutation({
    mutationFn: () => deletePolicy(p.id, p.revision!),
    onSuccess: () => { setConfirming(false); onChanged() },
  })
  const conflict = remove.isError && (isRevisionConflict(remove.error) || isRevisionRequired(remove.error) || errorStatus(remove.error) === 404)
  const why = known ? undefined : 'The revision is unknown, so a change cannot be checked against it. Reload first.'
  const staleWhy = stale ? 'Reload first: the list may be out of date.' : undefined
  const editWhy = !known ? why : stale ? staleWhy : editing ? 'This policy is open in the editor.' : undefined
  const deleteWhy = !known ? why : stale ? staleWhy : confirming ? 'Confirm or cancel the delete first.' : undefined

  return (
    <>
      <tr>
        <Td mono wrap>{p.id}</Td>
        <Td mono wrap>{scopeText(obj(p.spec)?.scope)}</Td>
        <Td>{planesText(p.spec)}</Td>
        <Td>{modeText(p.spec)}</Td>
        <Td>{defaultEffectText(p.spec)}</Td>
        <Td numeric>{rulesCountText(p.spec)}</Td>
        <Td numeric>{known ? String(p.revision) : 'unknown'}</Td>
        <Td className="whitespace-nowrap">
          <div className="flex gap-2">
            <Button size="sm" variant="secondary" aria-label={`Test ${p.id}`} onClick={onTest}>Test</Button>
            <Button size="sm" variant="secondary" aria-label={`Edit ${p.id}`} disabled={!!editWhy} disabledReason={editWhy} onClick={onEdit}>Edit</Button>
            <Button
              size="sm"
              variant="danger"
              aria-label={`Delete ${p.id}`}
              disabled={!!deleteWhy}
              disabledReason={deleteWhy}
              onClick={() => { remove.reset(); setConfirming(true) }}
            >
              Delete
            </Button>
          </div>
        </Td>
      </tr>
      {confirming && !conflict && (
        <ConfirmAction
          colSpan={8}
          message={<>Delete access policy <strong>{p.id}</strong>? Its rules will no longer be enforced.</>}
          pending={remove.isPending}
          pendingLabel="Deleting…"
          error={remove.isError ? `Could not delete: ${msg(remove.error)}` : undefined}
          onConfirm={() => remove.mutate()}
          onCancel={() => { setConfirming(false); remove.reset() }}
        />
      )}
      {conflict && (
        <tr>
          <Td colSpan={8}>
            {errorStatus(remove.error) === 404 ? (
              <Notice tone="denied" role="alert">
                <p>This access policy no longer exists. Nothing was deleted.</p>
                <div className="mt-2">
                  <Button size="sm" variant="secondary" onClick={() => { setConfirming(false); remove.reset(); onReload() }}>
                    Reload latest version
                  </Button>
                </div>
              </Notice>
            ) : (
              <RevisionConflictNotice error={remove.error} onReload={() => { setConfirming(false); remove.reset(); onReload() }} resource={`access policy ${p.id}`} />
            )}
          </Td>
        </tr>
      )}
    </>
  )
}

const YAML_HINT = 'To apply a YAML file, use aiplex policies apply <id> -f FILE.'
function documentId(text: string, fallbackId?: string): { id: string } | { problem: string } {
  let parsed: unknown
  // The parser's own message can quote the text, so it is never shown.
  try { parsed = JSON.parse(text) } catch {
    const first = text.split('\n').find((l) => l.trim() !== '') ?? ''
    const yaml = /^\s*[A-Za-z_][\w-]*\s*:(\s|$)/.test(first)
    return { problem: `${yaml ? 'This looks like YAML, but the' : 'This is not valid JSON. The'} Console editor takes JSON only. ${YAML_HINT}` }
  }
  const parsedObj = obj(parsed)
  if (!parsedObj) return { problem: 'The document must be a JSON object.' }
  if (parsedObj.id === undefined) {
    return fallbackId ? { id: fallbackId } : { problem: 'The document must be a JSON object with a string "id".' }
  }
  const id = str(parsedObj.id)
  return id ? { id } : { problem: 'The document "id" must be a non-empty string.' }
}

function PolicyEditor({
  editor,
  onClose,
  onSaved,
  onReload,
}: {
  editor: Editor
  onClose: () => void
  onSaved: () => void
  onReload: () => void
}) {
  const record = editor.mode === 'edit' ? editor.record : null
  const [text, setText] = useState(record ? (record.spec === undefined ? '' : JSON.stringify(record.spec, null, 2)) : STARTER)
  const [local, setLocal] = useState<string | null>(null)
  const [conflict, setConflict] = useState(false)

  const save = useMutation({
    mutationFn: (v: { id: string; revision: number | bigint }) => putPolicy(v.id, v.revision, text),
    onSuccess: onSaved,
    onError: (e) => { setConflict(record !== null && (isRevisionConflict(e) || isRevisionRequired(e) || errorStatus(e) === 404)) },
  })

  const known = record === null || typeof record.revision === 'number' || typeof record.revision === 'bigint'
  const locked = save.isPending || conflict
  const saveWhy = !known
    ? 'The revision is unknown. Reload first.'
    : conflict
      ? 'Reload the latest version first.'
      : text.trim() === ''
        ? 'Write the policy document first.'
        : undefined

  const submit = () => {
    setConflict(false)
    save.reset()
    const doc = documentId(text, record?.id)
    if ('problem' in doc) { setLocal(doc.problem); return }
    if (record && doc.id !== record.id) {
      setLocal(`The document id "${doc.id}" differs from the policy being edited ("${record.id}"). Change it back, or add a new policy instead.`)
      return
    }
    setLocal(null)
    save.mutate({ id: doc.id, revision: record ? record.revision! : 0 })
  }

  const exists = save.isError && record === null && isRevisionConflict(save.error)
  const refused = save.isError && !conflict && !exists && errorStatus(save.error) === 400

  return (
    <Section title={record ? `Edit access policy ${record.id}` : 'New access policy'}>
      <Panel className="space-y-4">
        {record && record.spec === undefined && (
          <Notice tone="denied" role="alert">The stored document is unknown. Write the complete policy below; nothing is kept implicitly.</Notice>
        )}
        <div className="grid grid-cols-1 gap-6 lg:grid-cols-2">
          <Field
            label="Policy document (JSON)"
            hint={<>The same document <Code>aiplex policies apply &lt;id&gt; -f</Code> takes, as JSON. That command also takes YAML. The server checks it when you save.</>}
          >
            {(control) => (
              <textarea
                {...control}
                className={textareaClass}
                rows={18}
                spellCheck={false}
                value={text}
                disabled={locked}
                onChange={(e) => { setText(e.target.value); setLocal(null); if (save.isError) save.reset() }}
              />
            )}
          </Field>
          <div aria-live="polite">
            <Section level={3} title="Server validation">
              {!local && !refused && !exists && !conflict && !(save.isError && !conflict && !refused && !exists) && (
                <p className="text-sm text-muted">Nothing yet. The server&apos;s answer appears here when you save.</p>
              )}
              {local && <Notice tone="denied" role="alert"><span className="block whitespace-pre-wrap break-words">{local}</span></Notice>}
              {refused && <Notice tone="denied" role="alert"><span className="block whitespace-pre-wrap break-words">{validationMessage(save.error)}</span></Notice>}
              {exists && (
                <Notice tone="denied" role="alert">
                  An access policy with this id already exists. Nothing was saved. Change the id here, or edit the existing policy from the list.
                </Notice>
              )}
              {save.isError && !conflict && !refused && !exists && (
                <Notice tone="denied" role="alert">Could not save: {msg(save.error)}</Notice>
              )}
              {conflict && (errorStatus(save.error) === 404 ? (
                <Notice tone="denied" role="alert">
                  <p>This access policy no longer exists. Nothing was saved.</p>
                  <div className="mt-2"><Button size="sm" variant="secondary" onClick={onReload}>Reload latest version</Button></div>
                </Notice>
              ) : (
                <RevisionConflictNotice error={save.error} onReload={onReload} resource={record ? `access policy ${record.id}` : undefined} />
              ))}
            </Section>
          </div>
        </div>
        <div className="flex gap-2">
          <Button variant="primary" disabled={!!saveWhy || save.isPending} disabledReason={saveWhy} onClick={submit}>
            {save.isPending ? 'Saving…' : record ? 'Save changes' : 'Create access policy'}
          </Button>
          <Button variant="secondary" disabled={save.isPending} onClick={onClose}>Cancel</Button>
        </div>
      </Panel>
    </Section>
  )
}

const TARGET_LABEL: Record<Plane, { label: string; placeholder: string; hint: string }> = {
  model: { label: 'Model ID', placeholder: 'e.g. claude-opus-4-6', hint: 'Optional canonical model ID or alias.' },
  tool: { label: 'Tool name', placeholder: 'e.g. search_files', hint: 'Optional MCP tool name.' },
  skill: { label: 'Skill ID', placeholder: 'e.g. code-review', hint: 'Optional shared skill ID.' },
  agent: { label: 'Agent ID', placeholder: 'e.g. research-agent', hint: 'Optional A2A agent ID.' },
  memory: { label: 'Memory namespace', placeholder: 'e.g. team-notes', hint: 'Optional MemPlex namespace ID.' },
}

function DryRun({
  policies,
  selectedPolicyId,
  onSelectPolicy,
}: {
  policies: readonly AccessPolicyRecord[]
  selectedPolicyId: string
  onSelectPolicy: (id: string) => void
}) {
  const [plane, setPlane] = useState<Plane>('model')
  const [accessPointId, setAccessPointId] = useState('')
  const [targetId, setTargetId] = useState('')
  const [groupsText, setGroupsText] = useState('')
  const [groupSource, setGroupSource] = useState('')

  const explain = useMutation({
    gcTime: 0,
    mutationFn: async (v: { policyId: string; input: AccessPolicyExplainRequest['input'] }): Promise<DryRunResult> => {
      if (v.policyId) {
        return { kind: 'single', policyId: v.policyId, data: await testPolicy(v.policyId, { input: v.input }) }
      }
      return { kind: 'stack', data: await explainPolicy({ input: v.input }) }
    },
  })

  const { reset } = explain
  useEffect(() => () => reset(), [reset, selectedPolicyId])

  const buildInput = (): AccessPolicyExplainRequest['input'] => {
    const groups = groupsText.split(',').map((g) => g.trim()).filter(Boolean)
    const source = groupSource.trim()
    const target = targetId.trim()
    const ap = accessPointId.trim()
    return {
      plane,
      caller: {
        groups_known: groups.length > 0,
        ...(groups.length > 0
          ? {
              groups,
              group_refs: groups.map((id) => (source ? { source, id } : { id })),
            }
          : {}),
      },
      ...(ap ? { access_point: { id: ap } } : {}),
      ...(plane === 'model' && target ? { model: { id: target, alias: target } } : {}),
      ...(plane === 'tool' && target ? { tool: { name: target } } : {}),
      ...(plane === 'skill' && target ? { skill: { id: target, name: target } } : {}),
      ...(plane === 'agent' && target ? { agent: { id: target, name: target } } : {}),
      ...(plane === 'memory' && target ? { memory: { namespace: target } } : {}),
    }
  }

  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    explain.mutate({ policyId: selectedPolicyId, input: buildInput() })
  }

  const targetMeta = TARGET_LABEL[plane]

  return (
    <Section
      title="Dry run"
      description="Evaluate the live tenant access-policy stack (or one saved policy) against synthetic request facts. No store or ledger records are written."
    >
      <Panel className="space-y-4">
        <form onSubmit={onSubmit} aria-label="Dry run access policy stack" className="space-y-4">
          <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-3">
            <Field label="Policy">
              {(control) => (
                <select
                  {...control}
                  className={selectClass}
                  value={selectedPolicyId}
                  onChange={(e) => { onSelectPolicy(e.target.value); reset() }}
                >
                  <option value="">All tenant policies (live stack)</option>
                  {policies.map((p) => <option key={p.id} value={p.id}>{p.id}</option>)}
                </select>
              )}
            </Field>
            <Field label="Plane">
              {(control) => (
                <select
                  {...control}
                  className={selectClass}
                  value={plane}
                  onChange={(e) => { setPlane(e.target.value as Plane); reset() }}
                >
                  <option value="model">model</option>
                  <option value="tool">tool</option>
                  <option value="skill">skill</option>
                  <option value="agent">agent</option>
                  <option value="memory">memory</option>
                </select>
              )}
            </Field>
            <Field label="Access point" hint="Optional.">
              {(control) => (
                <input
                  {...control}
                  type="text"
                  className={inputClass + ' font-mono text-xs'}
                  value={accessPointId}
                  onChange={(e) => { setAccessPointId(e.target.value); reset() }}
                  placeholder="e.g. ide"
                />
              )}
            </Field>
            <Field label={targetMeta.label} hint={targetMeta.hint}>
              {(control) => (
                <input
                  {...control}
                  type="text"
                  className={inputClass + ' font-mono text-xs'}
                  value={targetId}
                  onChange={(e) => { setTargetId(e.target.value); reset() }}
                  placeholder={targetMeta.placeholder}
                />
              )}
            </Field>
            <Field label="Groups" hint="Comma-separated group IDs. Leave blank to simulate unknown groups.">
              {(control) => (
                <input
                  {...control}
                  type="text"
                  className={inputClass + ' font-mono text-xs'}
                  value={groupsText}
                  onChange={(e) => { setGroupsText(e.target.value); reset() }}
                  placeholder="e.g. interns, contractors"
                />
              )}
            </Field>
            <Field label="Group source" hint="Optional identity provider source.">
              {(control) => (
                <input
                  {...control}
                  type="text"
                  className={inputClass + ' font-mono text-xs'}
                  value={groupSource}
                  onChange={(e) => { setGroupSource(e.target.value); reset() }}
                  placeholder="e.g. okta"
                />
              )}
            </Field>
          </div>
          <Button type="submit" variant="primary" disabled={explain.isPending}>
            {explain.isPending ? 'Running…' : 'Run dry run'}
          </Button>
        </form>

        {explain.isError && <Notice tone="denied" role="alert">Dry run failed: {msg(explain.error)}</Notice>}
        {explain.data && <DryRunDecision result={explain.data} />}
      </Panel>
    </Section>
  )
}

function DryRunDecision({ result }: { result: DryRunResult }) {
  const dec = result.data
  const decisionLabel = dec.decision || (dec.allowed ? 'allow' : 'deny')
  const matched = result.kind === 'stack' ? (result.data.matched ?? []) : []
  const auditHits = result.kind === 'stack' ? (result.data.audit_hits ?? []) : []

  return (
    <div role="status" aria-label="Dry run result" className="space-y-4 border-t border-line pt-4 text-sm">
      <div className="flex flex-wrap items-center gap-2">
        <StatusBadge status={decisionLabel} tone={dec.allowed ? 'ok' : dec.requires_approval ? 'warning' : 'denied'} />
        <span>
          {result.kind === 'single' ? <>Policy <Code>{result.policyId}</Code>: </> : null}
          {dec.allowed ? 'Allowed.' : dec.requires_approval ? 'Requires step-up approval.' : 'Denied.'}
        </span>
      </div>

      <DescriptionList
        items={[
          { term: 'Decision', detail: decisionLabel },
          ...(dec.requires_approval ? [{ term: 'Requires approval', detail: 'yes' }] : []),
          { term: 'Class', detail: <Code>{dec.class || 'unknown'}</Code> },
          { term: 'Reason', detail: <Code>{dec.reason || 'unknown'}</Code> },
          { term: 'Policy', detail: dec.policy_id ? <Code>{dec.policy_id}</Code> : '—' },
          { term: 'Rule', detail: dec.rule_id ? <Code>{dec.rule_id}</Code> : '—' },
          { term: 'Scope', detail: dec.scope ? <Code>{scopeText(dec.scope)}</Code> : '—' },
          ...(result.kind === 'stack' ? [{ term: 'Evaluated', detail: typeof result.data.evaluated === 'number' ? String(result.data.evaluated) : 'unknown' }] : []),
          ...(dec.message ? [{ term: 'Message', detail: dec.message }] : []),
          ...(dec.error ? [{ term: 'Error', detail: dec.error }] : []),
        ]}
      />

      {matched.length > 0 && (
        <Section level={3} title="Matched policies">
          <Table caption="Matched policies">
            <thead>
              <tr>
                <Th>Policy</Th>
                <Th>Rule</Th>
                <Th>Mode</Th>
                <Th>Scope</Th>
                <Th>Decision</Th>
                <Th>Reason</Th>
              </tr>
            </thead>
            <tbody>
              {matched.map((m, i) => (
                <tr key={`${m.policy_id ?? 'policy'}-${m.rule_id ?? 'rule'}-${i}`}>
                  <Td mono wrap>{m.policy_id || '—'}</Td>
                  <Td mono wrap>{m.rule_id || '—'}</Td>
                  <Td>{m.mode || '—'}</Td>
                  <Td mono wrap>{m.scope ? scopeText(m.scope) : '—'}</Td>
                  <Td><StatusBadge status={m.decision || (m.allowed ? 'allow' : 'deny')} tone={m.allowed ? 'ok' : 'denied'} /></Td>
                  <Td>{m.message || m.reason || '—'}</Td>
                </tr>
              ))}
            </tbody>
          </Table>
        </Section>
      )}

      {auditHits.length > 0 && (
        <Section level={3} title="Audit hits">
          <Table caption="Audit hits">
            <thead>
              <tr>
                <Th>Policy</Th>
                <Th>Rule</Th>
                <Th>Reason</Th>
                <Th>Message</Th>
              </tr>
            </thead>
            <tbody>
              {auditHits.map((hit, i) => (
                <tr key={`${hit.policy_id ?? 'audit'}-${hit.rule_id ?? 'rule'}-${i}`}>
                  <Td mono wrap>{hit.policy_id || '—'}</Td>
                  <Td mono wrap>{hit.rule_id || '—'}</Td>
                  <Td mono>{hit.reason || '—'}</Td>
                  <Td>{hit.message || '—'}</Td>
                </tr>
              ))}
            </tbody>
          </Table>
        </Section>
      )}
    </div>
  )
}

function GroupProjectionPanel() {
  const [accessPointId, setAccessPointId] = useState('')
  const [groupId, setGroupId] = useState('')
  const [groupSource, setGroupSource] = useState('')

  const project = useMutation({
    gcTime: 0,
    mutationFn: (req: AccessPolicyProjectRequest) => projectPolicies(req),
  })

  const { reset } = project
  useEffect(() => () => reset(), [reset])

  const ap = accessPointId.trim()
  const grp = groupId.trim()
  const src = groupSource.trim()
  const runWhy = !ap || !grp ? 'Enter an access point ID and group ID first.' : undefined

  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    if (runWhy) return
    project.mutate({
      access_point_id: ap,
      group: src ? { id: grp, source: src } : { id: grp },
    })
  }

  return (
    <Section
      title="Group projection"
      description="Simulate effective allowed and denied models on an access point for a single caller group."
    >
      <Panel className="space-y-4">
        <form onSubmit={onSubmit} aria-label="Group projection" className="space-y-4">
          <div className="grid grid-cols-1 gap-4 sm:grid-cols-3">
            <Field label="Access point ID">
              {(control) => (
                <input
                  {...control}
                  type="text"
                  className={inputClass + ' font-mono text-xs'}
                  value={accessPointId}
                  onChange={(e) => { setAccessPointId(e.target.value); reset() }}
                  placeholder="e.g. ide"
                />
              )}
            </Field>
            <Field label="Group ID">
              {(control) => (
                <input
                  {...control}
                  type="text"
                  className={inputClass + ' font-mono text-xs'}
                  value={groupId}
                  onChange={(e) => { setGroupId(e.target.value); reset() }}
                  placeholder="e.g. interns"
                />
              )}
            </Field>
            <Field label="Group source" hint="Optional identity provider source.">
              {(control) => (
                <input
                  {...control}
                  type="text"
                  className={inputClass + ' font-mono text-xs'}
                  value={groupSource}
                  onChange={(e) => { setGroupSource(e.target.value); reset() }}
                  placeholder="e.g. okta"
                />
              )}
            </Field>
          </div>
          <Button type="submit" variant="primary" disabled={project.isPending || !!runWhy} disabledReason={runWhy}>
            {project.isPending ? 'Projecting…' : 'Project models'}
          </Button>
        </form>

        {project.isError && <Notice tone="denied" role="alert">Group projection failed: {msg(project.error)}</Notice>}
        {project.data && <ProjectionResult projection={project.data} />}
      </Panel>
    </Section>
  )
}

type ProjectedModel = NonNullable<AccessPolicyGroupProjection['allowed']>[number]

function ProjectionResult({ projection }: { projection: AccessPolicyGroupProjection }) {
  const allowed = projection.allowed ?? []
  const denied = projection.denied ?? []
  const hasConditional = allowed.some((m) => m.conditional) || denied.some((m) => m.conditional)
  const groupLabel = projection.group?.source ? `${projection.group.source}:${projection.group.id}` : projection.group?.id || 'unknown'

  return (
    <div role="status" aria-label="Group projection result" className="space-y-4 border-t border-line pt-4 text-sm">
      <p>
        Effective models for <Code>{groupLabel}</Code>: {allowed.length} allowed, {denied.length} denied.
      </p>
      {hasConditional && (
        <Notice tone="warning" role="note">
          Models marked conditional depend on runtime request attributes (such as operation, principal, workload, or CEL conditions) in addition to group membership.
        </Notice>
      )}
      <ProjectedModelsSection title="Allowed models" emptyText="No allowed models on this access point for this group." rows={allowed} allowed />
      <ProjectedModelsSection title="Denied models" emptyText="No denied models on this access point for this group." rows={denied} allowed={false} />
    </div>
  )
}

function ProjectedModelsSection({
  title,
  emptyText,
  rows,
  allowed,
}: {
  title: string
  emptyText: string
  rows: readonly ProjectedModel[]
  allowed: boolean
}) {
  return (
    <Section level={3} title={title}>
      {rows.length === 0 ? (
        <p className="text-muted">{emptyText}</p>
      ) : (
        <Table caption={title}>
          <thead>
            <tr>
              <Th>Model</Th>
              <Th>Provider</Th>
              <Th>Status</Th>
              <Th>Policy / rule</Th>
              <Th>Reason</Th>
            </tr>
          </thead>
          <tbody>
            {rows.map((m, i) => {
              const name = m.model.alias || m.model.id || m.model.native_model || 'unknown'
              const ruleText = m.policy_id && m.rule_id ? `${m.policy_id} / ${m.rule_id}` : m.policy_id || m.rule_id || '—'
              return (
                <tr key={`${name}-${m.model.surface_id ?? ''}-${i}`}>
                  <Td mono wrap>
                    <div>{name}</div>
                    {m.model.id && m.model.id !== name && <div className="text-muted">{m.model.id}</div>}
                  </Td>
                  <Td>{m.model.provider || 'unknown'}</Td>
                  <Td>
                    <div className="flex flex-wrap items-center gap-1.5">
                      <StatusBadge status={allowed ? 'allowed' : 'denied'} tone={allowed ? 'ok' : 'denied'} />
                      {m.conditional && <Badge title="Depends on runtime attributes beyond group membership">conditional</Badge>}
                    </div>
                  </Td>
                  <Td mono wrap>{ruleText}</Td>
                  <Td>{m.message || m.reason || '—'}</Td>
                </tr>
              )
            })}
          </tbody>
        </Table>
      )}
    </Section>
  )
}
