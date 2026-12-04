import { Fragment, useEffect, useRef, useState, type FormEvent } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  deleteAgentIdentity, identityErrorCode, listAgentIdentities, listIdentityPresets, planAgentIdentity, putAgentIdentity,
  verifyAgentIdentityToken,
  type IdentityBindingRequest,
  type IdentityBinding, type IdentityPlan, type IdentityPreset, type IdentityStep, type IdentityVerifyResult,
} from '../api/agentIdentity'

import { overlapConflict } from '../api/userIdentity'
import { useToast } from './Toast'
import { Button, Code, CodeBlock, ConfirmAction, DescriptionList, EmptyState, Field, Loading, Notice, Panel, Section, StatusBadge, Table, Td, Th, inputClass, selectClass, textareaClass } from './ui'
import type { Tone } from './ui'

const mono = inputClass + ' font-mono text-xs'
const BINDING_ID = /^[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?$/

function describeError(error: unknown, action: string): string {
  const message = error instanceof Error ? error.message : 'Unexpected error'
  switch (identityErrorCode(error)) {
    case 'REVISION_CONFLICT':
      return `${action}: this binding already exists or was changed by someone else. Refresh the list and try again.`
    case 'SUBJECT_ALREADY_BOUND':
      return `${action}: that external identity is already bound. ${message}`
    case 'AGENT_NOT_ACTIVE':
      return `${action}: the agent registration is not active. Activate it before binding an identity.`
    case 'IDENTITY_OVERLAPS_USER_PROVIDER':
      return `${action}: ${message}`
    case 'AGENT_NOT_FOUND':
      return `${action}: the agent is not registered.`
    default:
      return `${action}: ${message}`
  }
}

export default function AgentIdentities({ agentId }: { agentId: string }) {
  const queryClient = useQueryClient()
  const presets = useQuery({ queryKey: ['agent-identity-presets'], queryFn: listIdentityPresets })
  const bindings = useQuery({ queryKey: ['agent-identities', agentId], queryFn: () => listAgentIdentities(agentId) })
  const [adding, setAdding] = useState(false)
  const [plan, setPlan] = useState<IdentityPlan | null>(null)
  const [testing, setTesting] = useState<string | null>(null) // '' = any binding, otherwise a binding id
  const [warning, setWarning] = useState('')
  const [confirming, setConfirming] = useState<string | null>(null)
  const toast = useToast()
  const refresh = () => queryClient.invalidateQueries({ queryKey: ['agent-identities', agentId] })

  const planMutation = useMutation({
    mutationFn: (id: string) => planAgentIdentity(agentId, id),
    onSuccess: setPlan,
  })
  const remove = useMutation({
    mutationFn: (b: IdentityBinding) => deleteAgentIdentity(agentId, b.id, b.revision),
    onSuccess: (_data, b) => { toast.success(`Removed identity ${b.id}.`); setConfirming(null); if (plan?.binding.id === b.id) setPlan(null); refresh() },
    onError: () => refresh(),
  })

  const catalog = presets.data
  const presetFor = (id: string) => catalog?.presets.find(p => p.id === id)

  return (
    <Section
      level={3}
      title={`Identities for ${agentId}`}
      description="Let this agent authenticate from another cloud with its native workload identity instead of a stored secret."
      actions={
        <>
          <Button onClick={() => setTesting(testing === null ? '' : null)}>
            {testing === null ? 'Test a token' : 'Close token test'}
          </Button>
          <Button disabledReason={catalog ? undefined : presets.error ? 'The identity presets could not be loaded.' : 'The identity presets have not loaded.'} onClick={() => setAdding(!adding)}>
            {adding ? 'Cancel' : 'Add identity'}
          </Button>
        </>
      }
      className="mt-4 border-t border-line pt-4"
    >
      {catalog && !catalog.live_authentication && (
        <Notice tone="warning" role="status">
          Live authentication is not enabled on this server. You can create bindings and test tokens against them, but they do not yet authenticate real requests.
        </Notice>
      )}
      {presets.isLoading && <Loading label="Loading identity presets" />}
      {presets.error && <Notice tone="denied" role="alert">Could not load identity presets: {presets.error.message}</Notice>}
      {warning && <Notice tone="warning" role="status">{warning}</Notice>}

      {adding && catalog && (
        <AddIdentityForm
          agentId={agentId}
          presets={catalog.presets}
          onDone={(binding) => { setAdding(false); toast.success(`Added identity ${binding.id}.`); setWarning(binding.warnings?.length ? 'Warning: ' + binding.warnings.join(' ') : ''); refresh() }}
        />
      )}

      {bindings.isLoading && <Loading label="Loading identities" />}
      {bindings.error && <Notice tone="denied" role="alert">Could not load identities: {bindings.error.message}</Notice>}
      {planMutation.error && <Notice tone="denied" role="alert">{describeError(planMutation.error, 'Could not build the setup plan')}</Notice>}
      {!bindings.isLoading && !bindings.error && bindings.data?.length === 0 && (
        <EmptyState>No identities bound yet. Add one to let this agent authenticate from GCP, AWS, Azure, GitHub Actions, Kubernetes or any OIDC issuer.</EmptyState>
      )}
      {!!bindings.data?.length && (
        <Table caption={`Identities for ${agentId}`}>
          <thead>
            <tr>
              <Th>Binding</Th><Th>Preset</Th><Th>Cloud</Th><Th>Issuer</Th><Th>Subject</Th><Th>State</Th><Th><span className="sr-only">Actions</span></Th>
            </tr>
          </thead>
          <tbody>
            {bindings.data.map(b => {
              const preset = presetFor(b.preset)
              return (
                <Fragment key={b.id}>
                <tr>
                  <Td>{b.display_name ? <><span className="font-medium">{b.display_name}</span><div><Code>{b.id}</Code></div></> : <Code>{b.id}</Code>}</Td>
                  <Td>{preset?.display_name ?? b.preset}</Td>
                  <Td>{preset?.cloud ?? 'unknown'}</Td>
                  <Td mono className="break-all">{b.issuer}</Td>
                  <Td mono className="break-all">{b.subject}</Td>
                  <Td><StatusBadge status={b.disabled ? 'disabled' : 'enabled'} /></Td>
                  <Td>
                    <div className="flex flex-wrap items-center gap-2">
                      <Button size="sm" aria-label={`Show setup plan for ${b.id}`} onClick={() => planMutation.mutate(b.id)}>Plan</Button>
                      <Button size="sm" aria-label={`Test a token against ${b.id}`} onClick={() => setTesting(b.id)}>Test</Button>
                      <Button
                        variant="danger"
                        size="sm"
                        aria-label={`Remove identity ${b.id}`}
                        onClick={() => { remove.reset(); setConfirming(b.id) }}
                      >Remove</Button>
                    </div>
                  </Td>
                </tr>
                {confirming === b.id && (
                  <ConfirmAction
                    colSpan={7}
                    message={`Remove identity ${b.id} from ${agentId}? The agent can no longer authenticate with it.`}
                    confirmLabel="Confirm remove"
                    pendingLabel="Removing…"
                    pending={remove.isPending}
                    error={remove.error ? describeError(remove.error, 'Could not remove identity') : undefined}
                    onConfirm={() => remove.mutate(b)}
                    onCancel={() => { remove.reset(); setConfirming(null) }}
                  />
                )}
                </Fragment>
              )
            })}
          </tbody>
        </Table>
      )}

      {plan && <PlanView plan={plan} onClose={() => setPlan(null)} />}
      {testing !== null && <TokenTest agentId={agentId} bindings={bindings.data ?? []} initialBinding={testing} />}
    </Section>
  )
}

function AddIdentityForm({ agentId, presets, onDone }: { agentId: string; presets: IdentityPreset[]; onDone: (b: IdentityBinding) => void }) {
  const [presetId, setPresetId] = useState('')
  const [bindingId, setBindingId] = useState('')
  const [displayName, setDisplayName] = useState('')
  const [inputs, setInputs] = useState<Record<string, string>>({})
  const [claims, setClaims] = useState('')
  const [error, setError] = useState('')
  // A 409 overlap names the user identity provider that trusts the same issuer
  // and audience. Saving anyway is an explicit second step that sends
  // acknowledge_overlap for this one request only.
  const [overlap, setOverlap] = useState<ReturnType<typeof overlapConflict>>()
  const [pending, setPending] = useState<IdentityBindingRequest | null>(null)
  const preset = presets.find(p => p.id === presetId)

  const choose = (id: string) => {
    setPresetId(id)
    const next: Record<string, string> = {}
    for (const f of presets.find(p => p.id === id)?.inputs ?? []) if (f.default) next[f.name] = f.default
    setInputs(next)
    setClaims('')
    setError('')
  }

  const save = useMutation({
    mutationFn: (body: Parameters<typeof putAgentIdentity>[2]) => putAgentIdentity(agentId, bindingId, body),
    onSuccess: onDone,
    onError: (e) => {
      const o = overlapConflict(e)
      if (o && o.code === 'IDENTITY_OVERLAPS_USER_PROVIDER') { setOverlap(o); setError(''); return }
      setOverlap(undefined)
      setError(describeError(e, 'Could not add identity'))
    },
  })

  const missing = preset?.inputs.filter(f => f.required && !(inputs[f.name] ?? '').trim()) ?? []
  const idValid = BINDING_ID.test(bindingId)

  const submit = (e: FormEvent) => {
    e.preventDefault()
    if (!preset) return
    const requiredClaims: Record<string, string> = {}
    for (const line of claims.split('\n').map(l => l.trim()).filter(Boolean)) {
      const [k, ...rest] = line.split('=')
      if (!k.trim() || rest.length === 0) { setError(`Required claim "${line}" must be written key=value.`); return }
      requiredClaims[k.trim()] = rest.join('=')
    }
    const clean: Record<string, string> = {}
    for (const [k, v] of Object.entries(inputs)) if (v.trim()) clean[k] = v.trim()
    setError('')
    setOverlap(undefined)
    const body: IdentityBindingRequest = {
      preset: preset.id,
      inputs: clean,
      ...(Object.keys(requiredClaims).length ? { required_claims: requiredClaims } : {}),
      ...(displayName.trim() ? { display_name: displayName.trim() } : {}),
    }
    setPending(body)
    save.mutate(body)
  }

  return (
    <form onSubmit={submit} aria-label="Add identity" className="space-y-4 rounded-md border border-line bg-canvas p-4">
      <Field label="Identity preset">
        {(c) => (
          <select {...c} value={presetId} onChange={e => choose(e.target.value)} className={selectClass}>
            <option value="">Choose where the agent runs…</option>
            {presets.map(p => <option key={p.id} value={p.id}>{p.display_name} ({p.cloud})</option>)}
          </select>
        )}
      </Field>
      {preset && (
        <>
          <div className="space-y-1 text-sm text-muted">
            <p>{preset.description}</p>
            <p>Subject: <Code>{preset.subject_shape}</Code> · Issuer: <Code>{preset.issuer_shape}</Code></p>
          </div>
          {preset.notes?.map(n => <Notice key={n} tone="warning">{n}</Notice>)}
          <Field label="Binding ID (required)" error={bindingId && !idValid ? 'Use lower-case letters, digits and hyphens (a DNS label, at most 64 characters).' : undefined}>
            {(c) => <input {...c} value={bindingId} required aria-required="true" onChange={e => setBindingId(e.target.value)} placeholder="github-ci" className={mono} />}
          </Field>
          <Field label="Display name (optional)">
            {(c) => <input {...c} value={displayName} onChange={e => setDisplayName(e.target.value)} className={inputClass} />}
          </Field>
          {preset.inputs.map(f => (
            <Field key={f.name} label={f.required ? `${f.label} (required)` : f.label} hint={f.description || undefined}>
              {(c) => f.enum?.length ? (
                <select {...c} required={f.required} aria-required={f.required} value={inputs[f.name] ?? ''} onChange={e => setInputs({ ...inputs, [f.name]: e.target.value })} className={selectClass}>
                  <option value="">{f.required ? 'Select…' : 'Not set'}</option>
                  {f.enum.map(v => <option key={v} value={v}>{v}</option>)}
                </select>
              ) : (
                <input {...c} required={f.required} aria-required={f.required} value={inputs[f.name] ?? ''} placeholder={f.example} onChange={e => setInputs({ ...inputs, [f.name]: e.target.value })} className={mono} />
              )}
            </Field>
          ))}
          {preset.allows_required_claims && (
            <Field label="Extra required claims (optional, one key=value per line)">
              {(c) => <textarea {...c} rows={2} value={claims} onChange={e => setClaims(e.target.value)} className={textareaClass} />}
            </Field>
          )}
          {error && <Notice tone="denied" role="alert">{error}</Notice>}
          {overlap && (
            <Notice tone="warning" role="alert" className="space-y-2">
              <p>{overlap.message}</p>
              {overlap.conflict.id && <p>Conflicting {overlap.conflict.kind ?? 'resource'}: <Code>{overlap.conflict.id}</Code>{overlap.conflict.issuer && <> (issuer <Code>{overlap.conflict.issuer}</Code>)</>}</p>}
              <p>Live authentication rejects tokens claimed by both an agent identity binding and a user identity provider. You can save anyway, knowing those tokens will be rejected.</p>
              <Button disabled={save.isPending || !pending} onClick={() => pending && save.mutate({ ...pending, acknowledge_overlap: true })}>Save anyway (acknowledge overlap)</Button>
            </Notice>
          )}
          <Button type="submit" variant="primary" disabled={!idValid || missing.length > 0 || save.isPending}>
            {save.isPending ? 'Saving…' : 'Save identity'}
          </Button>
          {missing.length > 0 && <p className="text-sm text-muted">Still required: {missing.map(f => f.label).join(', ')}</p>}
        </>
      )}
    </form>
  )
}

function StepList({ steps, numbered }: { steps: IdentityStep[]; numbered?: boolean }) {
  return (
    <ol className={`space-y-3 ${numbered ? 'list-decimal pl-5' : 'list-none'}`}>
      {steps.map((s, i) => (
        <li key={`${i}-${s.title}`} className="space-y-1">
          <div className="text-sm font-medium text-fg">{s.title}</div>
          {s.description && <p className="text-sm text-muted">{s.description}</p>}
          {s.content && <CodeBlock copyText={s.content} copyLabel={`code for ${s.title}`}>{s.content}</CodeBlock>}
        </li>
      ))}
    </ol>
  )
}

function PlanView({ plan, onClose }: { plan: IdentityPlan; onClose: () => void }) {
  return (
    <Panel className="space-y-4">
      <div role="region" aria-label={`Setup plan for ${plan.binding.id}`} className="space-y-4">
      <Section
        level={3}
        title={`Setup plan: ${plan.binding.id} (${plan.cloud})`}
        actions={<Button size="sm" onClick={onClose}>Close plan</Button>}
      >
        <DescriptionList items={[
          { term: 'Issuer', detail: <Code>{plan.issuer}</Code> },
          { term: 'Subject', detail: <Code>{plan.subject}</Code> },
          { term: 'Audience', detail: <Code>{plan.audience}</Code> },
        ]} />
      </Section>
      <Section level={3} title="In the other cloud"><StepList steps={plan.steps} numbered /></Section>
      {plan.token_snippet?.title && <Section level={3} title="Getting a token"><StepList steps={[plan.token_snippet]} /></Section>}
      {!!plan.aiplex_steps?.length && <Section level={3} title="In AIPlex"><StepList steps={plan.aiplex_steps} numbered /></Section>}
      {!!plan.notes?.length && <ul className="list-disc space-y-1 pl-5 text-sm text-muted">{plan.notes.map(n => <li key={n}>{n}</li>)}</ul>}
      </div>
    </Panel>
  )
}

const CHECK_TONE: Record<string, Tone> = { pass: 'ok', fail: 'denied', skipped: 'unknown' }

function TokenTest({ agentId, bindings, initialBinding }: { agentId: string; bindings: IdentityBinding[]; initialBinding: string }) {
  // The token lives only in this state and the request body: never in storage,
  // the URL, query/mutation caches, or logs. It is cleared as soon as it is sent.
  const [token, setToken] = useState('')
  const [binding, setBinding] = useState(initialBinding)
  const [result, setResult] = useState<IdentityVerifyResult | null>(null)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const run = useRef(0)
  useEffect(() => setBinding(initialBinding), [initialBinding])
  useEffect(() => () => { run.current++ }, [])

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    const submitted = token.trim()
    if (!submitted || busy) return
    setToken('')
    setResult(null)
    setError('')
    setBusy(true)
    const id = ++run.current
    try {
      const res = await verifyAgentIdentityToken(submitted, binding ? { client_id: agentId, binding_id: binding } : undefined)
      if (id === run.current) setResult(res)
    } catch (err) {
      if (id === run.current) setError(describeError(err, 'Could not test the token'))
    } finally {
      if (id === run.current) setBusy(false)
    }
  }

  return (
    <Panel>
      <Section level={3} title="Test a token" description="Paste a token acquired in the other cloud to see which checks pass. It is sent once for this test, never stored, and the box is cleared on submit.">
        <form onSubmit={submit} className="space-y-3">
          <Field label="Check against">
            {(c) => (
              <select {...c} value={binding} onChange={e => setBinding(e.target.value)} className={selectClass}>
                <option value="">Any binding</option>
                {bindings.map(b => <option key={b.id} value={b.id}>{b.id}</option>)}
              </select>
            )}
          </Field>
          <Field label="Workload token">
            {(c) => (
              <textarea
                {...c}
                rows={3}
                value={token}
                onChange={e => setToken(e.target.value)}
                autoComplete="off"
                autoCorrect="off"
                autoCapitalize="off"
                spellCheck={false}
                className={textareaClass}
              />
            )}
          </Field>
          <Button type="submit" variant="primary" disabled={!token.trim() || busy}>
            {busy ? 'Testing…' : 'Test token'}
          </Button>
        </form>
        {error && <Notice tone="denied" role="alert">{error}</Notice>}
        {result && (
          <div aria-label="Token test result" className="space-y-3">
            <Notice tone={result.valid ? 'ok' : 'denied'}>
              {result.valid ? 'Token is valid for this identity.' : 'Token is not valid.'}
            </Notice>
            <ul className="space-y-1 text-sm">
              {result.checks.map((c, i) => (
                <li key={`${i}-${c.name}`} className="flex flex-wrap items-center gap-2">
                  <StatusBadge status={c.status} tone={CHECK_TONE[c.status] ?? 'unknown'} />
                  <Code>{c.name}</Code>
                  <span className="text-muted">{c.reason}</span>
                </li>
              ))}
            </ul>
            {result.valid && result.principal_id && <p className="text-sm text-muted">Authenticates as <Code>{result.principal_id}</Code>{result.actor_id && <> acting for <Code>{result.actor_id}</Code></>}.</p>}
            {!result.live_authentication && <Notice tone="warning">Live authentication is off: this is a dry run and the token would not yet authenticate real requests.</Notice>}
          </div>
        )}
      </Section>
    </Panel>
  )
}
